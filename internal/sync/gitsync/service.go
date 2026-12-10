package gitsync

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"connectrpc.com/connect"
	peerv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/peer/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
)

// packChunk is the size of the pieces a pack is sent in.
const packChunk = 512 << 10

// maxHaves bounds the commits a FetchPack request may name.
const maxHaves = 20000

func keyFromProto(r *peerv1.RepoRef) RepoKey {
	return RepoKey{
		FolderID: r.GetFolderId(),
		Project:  r.GetProject(),
		GitDir:   r.GetGitDir(),
	}
}

func keyToProto(k RepoKey) *peerv1.RepoRef {
	return &peerv1.RepoRef{FolderId: k.FolderID, Project: k.Project, GitDir: k.GitDir}
}

// served resolves a repository a peer asked for. Only repositories the
// index knows are served: a peer cannot make git open a directory of
// its choosing.
//
// The calls below read the repository with the daemon's own access on a
// peer's behalf. That is safe here, and it is the whole of what is
// granted: the caller passed the peer listener's approval check, an
// approved peer of a parent folder is trusted with all of it, and the
// repository is one of the folder's own, found by this machine's scan.
func (e *Engine) served(ctx context.Context, ref *peerv1.RepoRef) (repo, int64, localRepo, error) {
	k := keyFromProto(ref)

	e.mu.Lock()
	state, ok := e.local[k]
	e.mu.Unlock()

	if !ok {
		return repo{}, 0, state, connect.NewError(connect.CodeNotFound,
			fmt.Errorf("no repository %s", k))
	}

	r, project, err := e.resolve(ctx, k)
	if err != nil {
		return repo{}, 0, state, connect.NewError(connect.CodeNotFound, err)
	}

	return r, project, state, nil
}

func (e *Engine) caller(ctx context.Context) (string, error) {
	caller, ok := peering.CallerFromContext(ctx)
	if !ok {
		return "", connect.NewError(connect.CodeUnauthenticated, errors.New("no caller identity"))
	}

	return caller.ID, nil
}

// WatchRepos implements the peer API: it sends the state of every
// repository in the folders the caller shares, and again on each change.
func (e *Engine) WatchRepos(
	ctx context.Context, req *peerv1.WatchReposRequest,
	stream *connect.ServerStream[peerv1.WatchReposResponse],
) error {
	peer, err := e.caller(ctx)
	if err != nil {
		return err
	}

	if !e.enter() {
		return connect.NewError(connect.CodeUnavailable, errors.New("shutting down"))
	}

	defer e.wg.Done()

	// Approval is checked when the call starts; a peer that is
	// forgotten later has its stream ended through this.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	e.mu.Lock()

	if e.watchers[peer] == nil {
		e.watchers[peer] = make(map[*context.CancelFunc]struct{})
	}

	e.watchers[peer][&cancel] = struct{}{}
	e.mu.Unlock()

	defer func() {
		e.mu.Lock()
		delete(e.watchers[peer], &cancel)
		e.mu.Unlock()
	}()

	shared := make(map[string]bool)
	for _, id := range req.GetFolderIds() {
		shared[id] = true
	}

	for {
		e.mu.Lock()

		changed := e.changed

		var res peerv1.WatchReposResponse

		for k, st := range e.local {
			if !shared[k.FolderID] {
				continue
			}

			res.Repos = append(res.Repos, &peerv1.RepoState{
				Repo: keyToProto(k), Digest: st.digest, Unsupported: st.unsupported,
			})
		}

		e.mu.Unlock()

		slices.SortFunc(res.Repos, func(a, b *peerv1.RepoState) int {
			return compareKeys(keyFromProto(a.GetRepo()), keyFromProto(b.GetRepo()))
		})

		err := stream.Send(&res)
		if err != nil {
			return fmt.Errorf("send repository states: %w", err)
		}

		select {
		case <-changed:
		case <-ctx.Done():
			return nil
		case <-e.ctx.Done():
			return nil
		}
	}
}

// GetRefs implements the peer API: the refs of one repository.
func (e *Engine) GetRefs(ctx context.Context, req *peerv1.GetRefsRequest) (*peerv1.GetRefsResponse, error) {
	_, err := e.caller(ctx)
	if err != nil {
		return nil, err
	}

	r, project, state, err := e.served(ctx, req.GetRepo())
	if err != nil {
		return nil, err
	}

	e.stats.RefsRead.Add(1)

	if state.unsupported != "" {
		return &peerv1.GetRefsResponse{Unsupported: state.unsupported}, nil
	}

	// Before the refs: the working tree the refs belong to is then
	// covered by the sequence number.
	seq, err := e.st.projectSeq(ctx, project)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	format, err := r.objectFormat(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, err)
	}

	snap, err := r.readSnapshot(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, err)
	}

	res := peerv1.GetRefsResponse{
		ObjectFormat: format,
		Stash:        stashLines(snap.stash),
		IndexSeq:     uint64(seq), //nolint:gosec // sequence numbers start at zero and only grow
		Digest:       digest(snap),
	}

	for name, value := range snap.refs {
		res.Refs = append(res.Refs, &peerv1.GitRef{Name: name, Value: value})
	}

	slices.SortFunc(res.Refs, func(a, b *peerv1.GitRef) int {
		if a.GetName() < b.GetName() {
			return -1
		}

		return 1
	})

	return &res, nil
}

// chunkWriter sends what is written to it as FetchPackResponse messages.
type chunkWriter struct {
	stream *connect.ServerStream[peerv1.FetchPackResponse]
	buf    []byte
}

func (w *chunkWriter) Write(p []byte) (int, error) {
	n := len(p)

	for len(p) > 0 {
		room := packChunk - len(w.buf)
		take := min(room, len(p))
		w.buf = append(w.buf, p[:take]...)
		p = p[take:]

		if len(w.buf) == packChunk {
			err := w.flush()
			if err != nil {
				return 0, err
			}
		}
	}

	return n, nil
}

func (w *chunkWriter) flush() error {
	if len(w.buf) == 0 {
		return nil
	}

	err := w.stream.Send(&peerv1.FetchPackResponse{Data: w.buf})
	w.buf = w.buf[:0]

	if err != nil {
		return fmt.Errorf("send pack data: %w", err)
	}

	return nil
}

// FetchPack implements the peer API: a thin pack with the objects the
// caller wants, built by git against the commits both sides have.
func (e *Engine) FetchPack(
	ctx context.Context, req *peerv1.FetchPackRequest,
	stream *connect.ServerStream[peerv1.FetchPackResponse],
) error {
	_, err := e.caller(ctx)
	if err != nil {
		return err
	}

	if !e.enter() {
		return connect.NewError(connect.CodeUnavailable, errors.New("shutting down"))
	}

	defer e.wg.Done()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	defer context.AfterFunc(e.ctx, cancel)()

	r, _, state, err := e.served(ctx, req.GetRepo())
	if err != nil {
		return err
	}

	if state.unsupported != "" {
		return connect.NewError(connect.CodeFailedPrecondition,
			fmt.Errorf("repository is not replicated: %s", state.unsupported))
	}

	wants := req.GetWants()
	haves := req.GetHaves()

	if len(wants) == 0 {
		return connect.NewError(connect.CodeInvalidArgument, errors.New("nothing wanted"))
	}

	if len(haves) > maxHaves {
		haves = haves[:maxHaves]
	}

	// These go to git's standard input, one to a line.
	for _, oid := range slices.Concat(wants, haves) {
		if !isOID(oid) {
			return connect.NewError(connect.CodeInvalidArgument,
				fmt.Errorf("not an object ID: %q", oid))
		}
	}

	gone, err := r.missing(ctx, wants)
	if err != nil {
		return connect.NewError(connect.CodeUnavailable, err)
	}

	if len(gone) > 0 {
		// The refs moved on since the caller read them. It reads them
		// again.
		return connect.NewError(connect.CodeNotFound,
			fmt.Errorf("%d wanted objects are not here, such as %s", len(gone), gone[0]))
	}

	// A have this machine lacks says nothing about what to leave out.
	unknown, err := r.missing(ctx, haves)
	if err != nil {
		return connect.NewError(connect.CodeUnavailable, err)
	}

	if len(unknown) > 0 {
		skip := make(map[string]bool, len(unknown))
		for _, oid := range unknown {
			skip[oid] = true
		}

		haves = slices.DeleteFunc(slices.Clone(haves), func(oid string) bool { return skip[oid] })
	}

	e.stats.PacksServed.Add(1)

	w := chunkWriter{stream: stream, buf: make([]byte, 0, packChunk)}

	err = r.packObjects(ctx, wants, haves, &w)
	if err != nil {
		return connect.NewError(connect.CodeUnavailable, err)
	}

	return w.flush()
}
