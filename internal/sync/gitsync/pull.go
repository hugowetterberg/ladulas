package gitsync

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"sync"

	"connectrpc.com/connect"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1/peerv1connect"
)

// errDeferred is returned for a repository that cannot be synced yet:
// its .git directory, its config or its working tree has not arrived.
// It is tried again.
var errDeferred = errors.New("put off")

// errPaused is returned for a repository of a project this machine
// paused. It is tried again, and merged once the project resumes.
var errPaused = errors.New("project is paused")

// remoteRepo is a peer's repository as its watch stream announced it.
type remoteRepo struct {
	digest      []byte
	unsupported string
}

// link is the watch stream to one peer, and what is known through it.
type link struct {
	peer    string
	folders []string
	ctx     context.Context
	cancel  context.CancelFunc
	wake    chan struct{}

	mu     sync.Mutex
	client peerv1connect.GitServiceClient
	remote map[RepoKey]remoteRepo
	// synced is, per repository, the digest of the peer's refs that
	// have been merged into the local ones.
	synced map[RepoKey][]byte
}

func (l *link) poke() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

func (e *Engine) wakeLinks() {
	e.mu.Lock()
	defer e.mu.Unlock()

	for _, l := range e.links {
		l.poke()
	}
}

// sharedFolders lists the shared IDs of this machine's parent folders.
func (e *Engine) sharedFolders(ctx context.Context) ([]string, error) {
	folders, err := e.ix.Folders(ctx)
	if err != nil {
		return nil, fmt.Errorf("list parent folders: %w", err)
	}

	ids := make([]string, 0, len(folders))
	for _, f := range folders {
		ids = append(ids, f.FolderID)
	}

	slices.Sort(ids)

	return ids, nil
}

// dialPeers opens a watch stream to every paired peer that has none, and
// reopens the streams that were opened for another set of folders.
func (e *Engine) dialPeers() {
	peers, err := e.peers.Store().List(e.ctx)
	if err != nil {
		if e.ctx.Err() == nil {
			e.log.Warn("list peers", "err", err)
		}

		return
	}

	folders, err := e.sharedFolders(e.ctx)
	if err != nil {
		if e.ctx.Err() == nil {
			e.log.Warn("list parent folders", "err", err)
		}

		return
	}

	for _, p := range peers {
		if p.State() != peering.StatePaired || p.ProtocolVersion < MinProtocol {
			continue
		}

		e.mu.Lock()

		l := e.links[p.ID]
		if l != nil && !slices.Equal(l.folders, folders) {
			// The stream covers the folders it was opened with.
			l.cancel()

			l = nil
		}

		if l == nil && !e.closed {
			l = &link{
				peer:    p.ID,
				folders: folders,
				wake:    make(chan struct{}, 1),
				remote:  make(map[RepoKey]remoteRepo),
				synced:  make(map[RepoKey][]byte),
			}
			l.ctx, l.cancel = context.WithCancel(e.ctx)
			e.links[p.ID] = l

			e.wg.Add(1)

			go func() {
				defer e.wg.Done()

				e.runLink(l, p)
			}()
		}

		e.mu.Unlock()
	}
}

// runLink keeps a watch stream to a peer on the first address that
// works, until the stream ends.
func (e *Engine) runLink(l *link, p peering.Peer) {
	defer func() {
		l.cancel()

		e.mu.Lock()
		if e.links[p.ID] == l {
			delete(e.links, p.ID)
		}
		e.mu.Unlock()
	}()

	for _, addr := range p.DialOrder() {
		hc := e.peers.StreamClient(p.ID)
		client := peerv1connect.NewGitServiceClient(hc, peering.BaseURL(addr),
			connect.WithReadMaxBytes(peering.MaxMessageBytes))

		established, err := e.watch(l, client)

		hc.CloseIdleConnections()

		if l.ctx.Err() != nil {
			return
		}

		level := slog.LevelDebug
		if established {
			level = slog.LevelInfo
		}

		e.log.Log(e.ctx, level, "git watch stream closed",
			"peer", p.ID, "address", addr, "err", err)

		if established {
			return
		}
	}
}

// watch reads a peer's repository states and syncs what changed, until
// the stream ends.
func (e *Engine) watch(l *link, client peerv1connect.GitServiceClient) (established bool, _ error) {
	stream, err := client.WatchRepos(l.ctx, &peerv1.WatchReposRequest{FolderIds: l.folders})
	if err != nil {
		return false, fmt.Errorf("watch repositories: %w", err)
	}

	defer func() { _ = stream.Close() }()

	var worker sync.WaitGroup

	defer worker.Wait()

	ctx, cancel := context.WithCancel(l.ctx)
	defer cancel()

	for stream.Receive() {
		remote := make(map[RepoKey]remoteRepo)

		for _, st := range stream.Msg().GetRepos() {
			k := keyFromProto(st.GetRepo())
			if checkKey(k) != nil {
				continue
			}

			remote[k] = remoteRepo{digest: st.GetDigest(), unsupported: st.GetUnsupported()}
		}

		l.mu.Lock()
		gone := make([]RepoKey, 0)

		for k := range l.remote {
			if _, ok := remote[k]; !ok {
				gone = append(gone, k)
				delete(l.synced, k)
			}
		}

		l.remote = remote
		l.client = client
		l.mu.Unlock()

		// A repository the peer no longer has: whatever it makes at
		// that path later starts from nothing.
		for _, k := range gone {
			project, _, ok, err := e.st.project(ctx, k.FolderID, k.Project)
			if err == nil && ok {
				_ = e.st.dropBase(ctx, l.peer, project, k.GitDir)
			}
		}

		if !established {
			established = true

			e.log.Info("git watch stream open", "peer", l.peer)

			worker.Go(func() { e.syncLoop(ctx, l) })
		}

		l.poke()
	}

	err = stream.Err()
	if err != nil {
		return established, fmt.Errorf("read repository states: %w", err)
	}

	return established, nil
}

// syncLoop syncs the peer's repositories whenever the link is poked: the
// peer announced a change, or it is time to try again.
func (e *Engine) syncLoop(ctx context.Context, l *link) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.wake:
		}

		e.syncPeer(ctx, l)
	}
}

// syncPeer syncs every repository of a peer whose state has not been
// merged yet.
func (e *Engine) syncPeer(ctx context.Context, l *link) {
	l.mu.Lock()
	remote := maps.Clone(l.remote)
	client := l.client
	l.mu.Unlock()

	for _, k := range slices.SortedFunc(maps.Keys(remote), compareKeys) {
		if ctx.Err() != nil {
			return
		}

		st := remote[k]

		l.mu.Lock()
		done := bytes.Equal(l.synced[k], st.digest) && l.synced[k] != nil
		l.mu.Unlock()

		if done {
			continue
		}

		handled, err := e.syncRepo(ctx, l.peer, client, k, st)
		if err != nil {
			if ctx.Err() != nil {
				return
			}

			level := slog.LevelWarn
			if errors.Is(err, errDeferred) || errors.Is(err, errAbsent) ||
				errors.Is(err, errLocked) || errors.Is(err, errPaused) {
				level = slog.LevelDebug
			}

			e.log.Log(ctx, level, "git sync; will try again",
				"peer", l.peer, "project", k.Project, "git_dir", k.GitDir, "err", err)

			continue
		}

		l.mu.Lock()
		l.synced[k] = handled
		l.mu.Unlock()
	}
}

// validRefName reports whether a ref name from a peer is one ladulas-sync
// replicates and safe to hand to git: names go to git's standard input,
// one command to a line.
func validRefName(name string) bool {
	if name != headRef && !strings.HasPrefix(name, "refs/") {
		return false
	}

	if !replicated(name) || strings.Contains(name, "..") || strings.HasSuffix(name, ".lock") {
		return false
	}

	for _, c := range []byte(name) {
		if c <= ' ' || c == 0x7f || strings.IndexByte("~^:?*[\\", c) >= 0 {
			return false
		}
	}

	return true
}

func validRefValue(v string) bool {
	if target, ok := strings.CutPrefix(v, symrefPrefix); ok {
		return target != headRef && validRefName(target)
	}

	return isOID(v)
}

// remoteState is a peer's answer to GetRefs, checked.
type remoteState struct {
	refs   map[string]string
	stash  []stashEntry
	format string
	seq    int64
	digest []byte
}

func checkRemote(res *peerv1.GetRefsResponse) (*remoteState, error) {
	seq := res.GetIndexSeq()
	if seq > math.MaxInt64 {
		return nil, fmt.Errorf("peer sent an out-of-range sequence number %d", seq)
	}

	rs := remoteState{
		refs:   make(map[string]string),
		format: res.GetObjectFormat(),
		seq:    int64(seq),
		digest: res.GetDigest(),
	}

	if rs.format != "sha1" && rs.format != "sha256" {
		return nil, fmt.Errorf("peer sent an unknown object format %q", rs.format)
	}

	for _, ref := range res.GetRefs() {
		if !validRefName(ref.GetName()) || !validRefValue(ref.GetValue()) {
			return nil, fmt.Errorf("peer sent an invalid ref %q = %q", ref.GetName(), ref.GetValue())
		}

		rs.refs[ref.GetName()] = ref.GetValue()
	}

	if rs.refs[headRef] == "" {
		return nil, errors.New("peer sent no HEAD")
	}

	for _, line := range res.GetStash() {
		if strings.ContainsAny(line, "\n\r\x00") {
			return nil, errors.New("peer sent an invalid stash entry")
		}
	}

	rs.stash = parseStash(res.GetStash())
	if len(rs.stash) != len(res.GetStash()) {
		return nil, errors.New("peer sent an invalid stash entry")
	}

	return &rs, nil
}

// resolveHead is the commit HEAD stands for in a set of refs; empty for
// an unborn branch.
func resolveHead(refs map[string]string) string {
	v := refs[headRef]

	for range 5 {
		target, ok := strings.CutPrefix(v, symrefPrefix)
		if !ok {
			return v
		}

		v = refs[target]
	}

	return ""
}

// syncRepo merges a peer's state of one repository into the local one.
// It returns the digest of the peer's state that was merged.
func (e *Engine) syncRepo(
	ctx context.Context, peer string, client peerv1connect.GitServiceClient,
	k RepoKey, announced remoteRepo,
) ([]byte, error) {
	if announced.unsupported != "" {
		return announced.digest, nil
	}

	// The .git directory itself is file sync's to create and to delete:
	// its existence is versioned like that of any directory.
	r, project, err := e.resolve(ctx, k)
	if err != nil {
		return nil, err
	}

	lock := e.repoLock(k)

	lock.Lock()
	defer lock.Unlock()

	if r.paused {
		// Not merged: the peer's state is taken once the project
		// resumes.
		return nil, errPaused
	}

	if r.unsupported() != "" {
		return announced.digest, nil
	}

	e.mu.Lock()
	known, isKnown := e.local[k]
	e.mu.Unlock()

	if isKnown && r.isRepo() && bytes.Equal(known.digest, announced.digest) {
		// Probably the same on both sides, as after the peer took this
		// machine's change. No need to ask.
		snap, err := r.readSnapshot(ctx)
		if err != nil {
			return nil, err
		}

		if bytes.Equal(digest(snap), announced.digest) {
			return announced.digest, e.st.setBase(ctx, peer, project, k.GitDir,
				snap.refs, stashSet(snap.stash))
		}
	}

	callCtx, cancel := context.WithTimeout(ctx, e.opts.CallTimeout)

	res, err := client.GetRefs(callCtx, &peerv1.GetRefsRequest{Repo: keyToProto(k)})

	cancel()

	if err != nil {
		return nil, fmt.Errorf("read peer's refs: %w", err)
	}

	e.stats.Rounds.Add(1)

	if res.GetUnsupported() != "" {
		return announced.digest, nil
	}

	rs, err := checkRemote(res)
	if err != nil {
		return nil, err
	}

	if !r.isRepo() {
		err := r.initSkeleton(rs.refs[headRef])
		if err != nil {
			return nil, err
		}
	}

	format, err := r.objectFormat(ctx)
	if err != nil {
		return nil, err
	}

	if format != rs.format {
		// The format is set in the config, which is synced as a file
		// and may not be here yet.
		return nil, fmt.Errorf("%w: repository is %s here and %s on the peer",
			errDeferred, format, rs.format)
	}

	snap, err := r.readSnapshot(ctx)
	if err != nil {
		return nil, err
	}

	baseRefs, baseStash, err := e.st.base(ctx, peer, project, k.GitDir)
	if err != nil {
		return nil, err
	}

	// Objects first: a ref is only written once what it points to is
	// here, and the merge needs the peer's commits to compare them.
	var need []string

	for name, v := range rs.refs {
		if isOID(v) && v != snap.refs[name] && v != baseRefs[name] {
			need = append(need, v)
		}
	}

	stash, stashChanged := mergeStash(baseStash, snap.stash, rs.stash)
	localStash := stashSet(snap.stash)

	for _, s := range stash {
		if !localStash[s.oid] {
			need = append(need, s.oid)
		}
	}

	slices.Sort(need)
	need = slices.Compact(need)

	keeps, err := e.obtain(ctx, client, k, r, snap, need)

	defer func() {
		for _, keep := range keeps {
			_ = os.Remove(keep)
		}
	}()

	if err != nil {
		return nil, err
	}

	p, err := mergeRefs(ctx, repoHistory{r}, e.self, peer, baseRefs, snap.refs, rs.refs)
	if err != nil {
		return nil, err
	}

	after := maps.Clone(snap.refs)

	for _, u := range p.updates {
		if u.new == "" {
			delete(after, u.name)
		} else {
			after[u.name] = u.new
		}
	}

	moved := resolveHead(after) != resolveHead(snap.refs)

	if moved {
		// The files first, then the ref: a "git commit -a" in between
		// must not commit the old files on top of the new commit.
		err := e.waitWorktree(ctx, peer, k, rs.seq)
		if err != nil {
			return nil, err
		}

		// Recorded before the ref moves, so that a crash in between
		// leaves the rebuild to the next start.
		err = e.st.setIndexPending(ctx, project, k.GitDir)
		if err != nil {
			return nil, err
		}
	}

	err = e.applyUpdates(ctx, r, format, p.updates)
	if err != nil {
		if errors.Is(err, errLocked) {
			e.reportStale(k, r)
		}

		if moved {
			// Some of it may have been written. The rebuild is
			// harmless if not.
			e.rebuildIndex(ctx, k, r, project)
			e.refreshLocal(ctx, k)
		}

		return nil, err
	}

	stashDeferred := false

	if stashChanged {
		err := e.applyStash(ctx, r, snap.stash, stash)
		if err != nil {
			if errors.Is(err, errLocked) {
				e.reportStale(k, r)
			}

			// The refs are in place; the base says so, and the stash
			// is merged in the next round.
			stash = snap.stash
			stashChanged = false
			stashDeferred = true

			e.log.Debug("merge stash; will try again",
				"project", k.Project, "git_dir", k.GitDir, "err", err)
		}
	}

	if moved {
		e.rebuildIndex(ctx, k, r, project)
	}

	// What both sides now have of the stash.
	remoteStash := stashSet(rs.stash)
	agreed := make(map[string]bool)

	for _, s := range stash {
		if remoteStash[s.oid] {
			agreed[s.oid] = true
		}
	}

	err = e.st.setBase(ctx, peer, project, k.GitDir, p.base, agreed)
	if err != nil {
		return nil, err
	}

	for _, c := range p.conflicts {
		e.stats.Conflicts.Add(1)

		e.log.Info("git ref conflict: both machines moved the ref",
			"folder_id", k.FolderID, "project", k.Project, "git_dir", k.GitDir,
			"ref", c.Ref, "winner", c.Winner, "loser", c.Loser,
			"kept_as", conflictRef(c.LoserPeer, c.Ref))
	}

	if len(p.updates) > 0 || stashChanged {
		e.stats.RefUpdates.Add(int64(len(p.updates)))

		e.log.Debug("merged peer's git refs",
			"peer", peer, "project", k.Project, "git_dir", k.GitDir,
			"updates", len(p.updates), "stash", stashChanged, "head_moved", moved)

		e.refreshLocal(ctx, k)

		if e.opts.OnApplied != nil {
			e.opts.OnApplied(k.FolderID, k.Project)
		}
	}

	if stashDeferred {
		// Not everything is merged: the round is run again.
		return nil, fmt.Errorf("%w: the stash could not be written", errDeferred)
	}

	return rs.digest, nil
}

// repoHistory answers a merge's questions from a repository.
type repoHistory struct{ r repo }

func (h repoHistory) commitOf(ctx context.Context, oid string) (string, bool, error) {
	return h.r.commitOf(ctx, oid)
}

func (h repoHistory) isAncestor(ctx context.Context, a, b string) (bool, error) {
	return h.r.isAncestor(ctx, a, b)
}

func (h repoHistory) commitTime(ctx context.Context, commit string) (int64, error) {
	return h.r.commitTime(ctx, commit)
}

// waitWorktree waits for file sync to have the peer's working tree in
// place.
func (e *Engine) waitWorktree(ctx context.Context, peer string, k RepoKey, seq int64) error {
	if e.opts.WaitWorktree == nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, e.opts.WorktreeTimeout)
	defer cancel()

	err := e.opts.WaitWorktree(ctx, peer, k.FolderID, k.Project, seq)
	if err != nil {
		e.mu.Lock()
		seen := e.warned["worktree "+peer+k.String()]
		e.warned["worktree "+peer+k.String()] = true
		e.mu.Unlock()

		if !seen && ctx.Err() == nil {
			e.log.Info("a peer moved the checked-out branch; waiting for its files before moving it here",
				"peer", peer, "folder_id", k.FolderID, "project", k.Project, "git_dir", k.GitDir)
		}

		return fmt.Errorf("%w: the peer's working tree is not in place yet: %w", errDeferred, err)
	}

	return nil
}

// obtain makes sure the objects, and everything reachable from them, are
// in the repository, fetching a pack from the peer for what is missing.
// It returns the .keep files of the packs it installed.
func (e *Engine) obtain(
	ctx context.Context, client peerv1connect.GitServiceClient,
	k RepoKey, r repo, snap *snapshot, need []string,
) (keeps []string, _ error) {
	if len(need) == 0 {
		return nil, nil
	}

	missing, err := r.missing(ctx, need)
	if err != nil {
		return nil, err
	}

	if len(missing) > 0 {
		keep, err := e.fetch(ctx, client, k, r, snap, missing)
		if keep != "" {
			keeps = append(keeps, keep)
		}

		if err != nil {
			return keeps, err
		}
	}

	ok, err := r.connected(ctx, need)
	if err != nil {
		return keeps, err
	}

	if ok {
		return keeps, nil
	}

	// An object is here without what it refers to, as a gc can leave
	// an unreachable commit whose parents it pruned. Ask for all of it.
	keep, err := e.fetch(ctx, client, k, r, snap, need)
	if keep != "" {
		keeps = append(keeps, keep)
	}

	if err != nil {
		return keeps, err
	}

	ok, err = r.connected(ctx, need)
	if err != nil {
		return keeps, err
	}

	if !ok {
		return keeps, errors.New("the peer's pack does not hold everything its refs reach")
	}

	return keeps, nil
}

// fetch asks the peer for a pack with the wanted objects and installs it
// with git index-pack.
func (e *Engine) fetch(
	ctx context.Context, client peerv1connect.GitServiceClient,
	k RepoKey, r repo, snap *snapshot, wants []string,
) (keep string, _ error) {
	haves, err := r.haves(ctx, snap)
	if err != nil {
		return "", err
	}

	if len(haves) > maxHaves {
		haves = haves[:maxHaves]
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	stream, err := client.FetchPack(ctx, &peerv1.FetchPackRequest{
		Repo: keyToProto(k), Wants: wants, Haves: haves,
	})
	if err != nil {
		return "", fmt.Errorf("fetch pack: %w", err)
	}

	pr, pw := io.Pipe()
	done := make(chan struct{})

	var size int64

	go func() {
		defer close(done)

		for stream.Receive() {
			data := stream.Msg().GetData()
			size += int64(len(data))

			_, err := pw.Write(data)
			if err != nil {
				break
			}
		}

		err := stream.Err()
		if err == nil && size == 0 {
			err = errors.New("the peer sent an empty pack")
		}

		_ = pw.CloseWithError(err)
		_ = stream.Close()
	}()

	keep, err = r.indexPack(ctx, pr)

	_ = pr.Close()

	cancel()
	<-done

	if err != nil {
		return keep, fmt.Errorf("install pack: %w", err)
	}

	e.stats.PacksFetched.Add(1)
	e.stats.PackBytes.Add(size)

	e.log.Debug("installed pack from peer",
		"project", k.Project, "git_dir", k.GitDir, "wants", len(wants),
		"haves", len(haves), "bytes", size)

	return keep, nil
}

// applyUpdates writes ref updates: regular refs in one transaction of
// git's, then symbolic refs, which git updates one at a time.
func (e *Engine) applyUpdates(ctx context.Context, r repo, format string, updates []refUpdate) error {
	var regular, symbolic []refUpdate

	for _, u := range updates {
		if isSymref(u.old) || isSymref(u.new) {
			symbolic = append(symbolic, u)
		} else {
			regular = append(regular, u)
		}
	}

	err := r.updateRefs(ctx, format, regular)
	if err != nil {
		return err
	}

	for _, u := range symbolic {
		err := r.updateSymbolic(ctx, format, u)
		if err != nil {
			return err
		}
	}

	return nil
}

// updateSymbolic applies an update in which the old or the new value is
// a symbolic ref.
func (r repo) updateSymbolic(ctx context.Context, format string, u refUpdate) error {
	// git has no compare-and-swap for symbolic refs outside a
	// transaction; check, then write.
	var (
		cur string
		err error
	)

	if u.name == headRef {
		cur, err = r.readHead()
	} else {
		cur, err = r.rawRef(u.name)
		if target, ok := strings.CutPrefix(cur, "ref:"); ok {
			cur = symrefPrefix + strings.TrimSpace(target)
		}
	}

	if err != nil {
		return err
	}

	if cur != u.old {
		return fmt.Errorf("%w: %s changed while it was merged", errLocked, u.name)
	}

	if target, ok := strings.CutPrefix(u.new, symrefPrefix); ok {
		return r.setSymref(ctx, u.name, target)
	}

	// From a symbolic ref to a regular one, or to nothing.
	if u.name != headRef {
		err := r.setSymref(ctx, u.name, "")
		if err != nil {
			return err
		}
	}

	if u.new == "" {
		return nil
	}

	if u.name == headRef {
		// Detach: HEAD itself is written, not the branch it names.
		_, err := r.run(ctx, nil, "update-ref", "--no-deref",
			"-m", "ladulas-sync: update from peer", headRef, u.new)

		return err
	}

	return r.updateRefs(ctx, format, []refUpdate{{name: u.name, new: u.new}})
}

// applyStash writes the merged stash.
func (e *Engine) applyStash(ctx context.Context, r repo, old, merged []stashEntry) error {
	if len(merged) > 0 {
		return r.writeStash(old, merged)
	}

	if len(old) == 0 {
		return nil
	}

	// Every stash was dropped. git removes the reflog with the ref.
	_, err := r.run(ctx, nil, "update-ref", "-d", stashRef, old[len(old)-1].oid)

	return err
}

// peerForgotten ends the streams with a peer that was forgotten. Its
// base rows went with its peer row.
func (e *Engine) peerForgotten(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if l := e.links[id]; l != nil {
		l.cancel()
	}

	for cancel := range e.watchers[id] {
		(*cancel)()
	}
}
