package filesync

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
	"github.com/hugowetterberg/ladulas/pkg/replica"
)

const (
	// indexBatch is how many entries go into one IndexUpdate, which is
	// also the unit the receiver applies and flushes.
	indexBatch = 1000
	// window is how many IndexUpdates a peer may have outstanding. The
	// sender waits for Progress before sending more, so a receiver never
	// has to queue a whole index.
	window = 4
	// maxVersionPeers bounds a version vector a peer can make this
	// machine store.
	maxVersionPeers = 256
)

// errReplaced ends a session that a newer stream with the same peer took
// the place of.
var errReplaced = errors.New("replaced by another stream with the peer")

// stream is one side of the symmetric sync stream.
type stream interface {
	Send(m *peerv1.SyncMessage) error
	Receive() (*peerv1.SyncMessage, error)
	Close()
}

type clientStream struct {
	s *connect.BidiStreamForClientSimple[peerv1.SyncRequest, peerv1.SyncResponse]
}

func (c clientStream) Send(m *peerv1.SyncMessage) error {
	return c.s.Send(&peerv1.SyncRequest{Message: m}) //nolint:wrapcheck // wrapped by the session
}

func (c clientStream) Receive() (*peerv1.SyncMessage, error) {
	res, err := c.s.Receive()
	if err != nil {
		return nil, err //nolint:wrapcheck // wrapped by the session
	}

	return res.GetMessage(), nil
}

func (c clientStream) Close() {
	_ = c.s.CloseRequest()
	_ = c.s.CloseResponse()
}

type serverStream struct {
	s *connect.BidiStream[peerv1.SyncRequest, peerv1.SyncResponse]
}

func (c serverStream) Send(m *peerv1.SyncMessage) error {
	return c.s.Send(&peerv1.SyncResponse{Message: m}) //nolint:wrapcheck // wrapped by the session
}

func (c serverStream) Receive() (*peerv1.SyncMessage, error) {
	req, err := c.s.Receive()
	if err != nil {
		return nil, err //nolint:wrapcheck // wrapped by the session
	}

	return req.GetMessage(), nil
}

func (c serverStream) Close() {}

// session is one sync stream with a peer.
type session struct {
	e      *Engine
	peer   string
	dialed bool
	stream stream

	ctx    context.Context
	cancel context.CancelCauseFunc
	out    chan *peerv1.SyncMessage
	notify chan struct{}
	wg     sync.WaitGroup

	// established is set once both hellos have been exchanged.
	established atomic.Bool

	remoteIndexID string
	// remote is what the peer's hello said about each project, by
	// folder ID and project name.
	remoteFolders map[string]bool
	remote        map[projectKey]*peerv1.ProjectState
	// remoteFirstScan holds the parent folders the peer's hello said it
	// is still scanning for the first time.
	remoteFirstScan map[string]bool
	// remoteSeeding holds the parent folders the peer's hello said it is
	// seeding: it announces nothing for them, and is sent the paths held
	// back and a RoundDone. remoteServesSeeds: the peer sends those to a
	// machine seeding from it.
	remoteSeeding     map[string]bool
	remoteServesSeeds bool
	// remoteLabels is what the peer calls each folder it listed.
	remoteLabels map[string]string
	// remoteRoot holds the folders whose root project the peer's hello
	// listed (FolderState.root): it takes part in it and has scanned it.
	remoteRoot map[string]bool
	// replica is what the peer's hello asked for as a read-only replica
	// (a phone, decision BL), or nil for an ordinary peer. A replica is
	// announced and served only what its filter matches, and may send no
	// index update.
	replica *peerv1.Replica
	// keepalive is how often the peer's hello promised to send
	// something, or zero for a peer that promised nothing. A peer that
	// promised is sent keepalives too, and its stream is ended when it
	// stays silent for keepaliveMisses of its intervals.
	keepalive time.Duration

	mu      sync.Mutex
	closing bool
	// helloFolders are the parent folders this machine's hello listed:
	// those that had had their first scan. Nil until the hello is made.
	helloFolders map[string]bool
	// helloRoot are the folders whose root project this machine's hello
	// listed: those whose root project it had scanned.
	helloRoot map[string]bool
	// acks is how far the peer has applied this machine's index, by
	// project.
	acks map[int64]int64
	// outstanding lists, per project, the IndexUpdates the peer has not
	// acknowledged yet.
	outstanding map[int64][]int64
	// timed lists, per project, this machine's own changes in each
	// IndexUpdate the peer has not acknowledged yet, for the time to
	// reconcile.
	timed       map[int64][]sentChanges
	windowFree  chan struct{}
	pending     map[uint64]chan *peerv1.SyncMessage
	nextRequest uint64
	workers     map[int64]*projectWorker
	serveQueue  []*peerv1.SyncMessage
	serveSignal chan struct{}

	// seedWithheld collects, for a folder this machine is seeding, the
	// paths the peer said it holds back, by project. Under mu.
	seedWithheld map[projectKey]map[string]bool

	// Sender state, owned by the announcer.
	cursor   int64
	sent     map[int64]int64
	prepared map[int64]bool
	// roundDone: the first round of announcements is out, and a seeding
	// peer has been told.
	roundDone bool
}

type projectKey struct {
	folderID string
	name     string
}

func (e *Engine) newSession(peer string, dialed bool) *session {
	ctx, cancel := context.WithCancelCause(e.ctx)

	return &session{
		e:           e,
		peer:        peer,
		dialed:      dialed,
		ctx:         ctx,
		cancel:      cancel,
		out:         make(chan *peerv1.SyncMessage, 16),
		notify:      make(chan struct{}, 1),
		acks:        make(map[int64]int64),
		outstanding: make(map[int64][]int64),
		timed:       make(map[int64][]sentChanges),
		windowFree:  make(chan struct{}, 1),
		pending:     make(map[uint64]chan *peerv1.SyncMessage),
		workers:     make(map[int64]*projectWorker),
		serveSignal: make(chan struct{}, 1),
		sent:        make(map[int64]int64),
		prepared:    make(map[int64]bool),

		seedWithheld: make(map[projectKey]map[string]bool),
	}
}

func (s *session) fail(err error) {
	s.cancel(err)
}

// send queues a message for the stream.
func (s *session) send(m *peerv1.SyncMessage) error {
	select {
	case s.out <- m:
		return nil
	case <-s.ctx.Done():
		return context.Cause(s.ctx)
	}
}

// spawn starts a goroutine that run waits for, unless the session is
// already ending.
func (s *session) spawn(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.spawnLocked(fn)
}

func (s *session) spawnLocked(fn func()) {
	if !s.closing {
		s.wg.Go(fn)
	}
}

// run serves the stream until it ends, and returns why it did.
func (s *session) run() error {
	s.spawn(s.writer)

	hello, err := s.hello()
	if err == nil {
		err = s.send(&peerv1.SyncMessage{Message: &peerv1.SyncMessage_Hello{Hello: hello}})
	}

	if err == nil {
		// Receive cannot be interrupted on the accepting side of a
		// stream other than by returning from the handler, so the
		// reader runs on its own, and the engine waits for it rather
		// than the session.
		s.e.wg.Go(s.reader)

		<-s.ctx.Done()

		err = context.Cause(s.ctx)
	}

	s.cancel(err)
	s.stream.Close()

	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()

	s.wg.Wait()

	return err
}

func (s *session) reader() {
	// A peer that never says hello must not hold the stream forever.
	timer := time.AfterFunc(s.e.opts.FetchTimeout, func() {
		s.fail(errors.New("no hello from peer"))
	})

	first, err := s.stream.Receive()

	timer.Stop()

	if err != nil {
		s.fail(s.cause(err))

		return
	}

	if first.GetHello() == nil {
		s.fail(errors.New("peer did not start with a hello"))

		return
	}

	err = s.onHello(first.GetHello())
	if err != nil {
		s.fail(err)

		return
	}

	s.established.Store(true)

	s.e.log.Info("sync stream open", "peer", s.peer, "dialed", s.dialed)

	s.spawn(s.announcer)
	s.spawn(s.server)

	// A stream can end on one side without the other hearing of it: the
	// end is lost on one of the hops between the two sync processes, and
	// the side that missed it waits on a stream nobody writes to. Where
	// that side dialed, it also refuses the peer's dials as a duplicate,
	// so nothing short of a restart recovered it until the keepalive.
	// The deadline runs only while Receive waits, so that a slow
	// dispatch, which also stops the peer's sends by flow control, does
	// not count against the peer.
	var (
		deadline *time.Timer
		limit    time.Duration
	)

	if s.keepalive > 0 {
		s.spawn(s.keepaliver)

		limit = keepaliveMisses * s.keepalive
		deadline = time.AfterFunc(limit, func() {
			s.fail(fmt.Errorf("nothing from the peer in %s; the stream is taken for dead", limit))
		})

		defer deadline.Stop()
	}

	for {
		if deadline != nil {
			deadline.Reset(limit)
		}

		m, err := s.stream.Receive()

		if deadline != nil {
			deadline.Stop()
		}

		if err != nil {
			s.fail(s.cause(err))

			return
		}

		err = s.dispatch(m)
		if err != nil {
			s.fail(err)

			return
		}
	}
}

// cause prefers the reason the session was cancelled over the stream
// error that followed from it.
func (s *session) cause(err error) error {
	if c := context.Cause(s.ctx); c != nil && !errors.Is(c, context.Canceled) {
		return c
	}

	return err
}

// keepaliver sends a Keepalive every keepalive interval, so that a peer
// that promised to time the stream out hears something even when this
// machine has nothing to say. A full queue is skipped rather than waited
// on: messages are already on their way, and any of them will do.
func (s *session) keepaliver() {
	ticker := time.NewTicker(s.e.opts.KeepaliveInterval)
	defer ticker.Stop()

	msg := &peerv1.SyncMessage{
		Message: &peerv1.SyncMessage_Keepalive{Keepalive: &peerv1.Keepalive{}},
	}

	for {
		select {
		case <-ticker.C:
		case <-s.ctx.Done():
			return
		}

		select {
		case s.out <- msg:
		default:
		}
	}
}

func (s *session) writer() {
	for {
		select {
		case m := <-s.out:
			err := s.stream.Send(m)
			if err != nil {
				s.fail(fmt.Errorf("send: %w", err))

				return
			}
		case <-s.ctx.Done():
			return
		}
	}
}

// hello describes where this machine is with the peer's index.
func (s *session) hello() (*peerv1.SyncHello, error) {
	e := s.e

	folders, err := e.ix.Folders(s.ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // already descriptive
	}

	seeding, err := e.st.seedingFolders(s.ctx)
	if err != nil {
		return nil, err
	}

	hello := peerv1.SyncHello{
		IndexId:     e.indexID,
		KeepaliveMs: keepaliveMillis(e.opts.KeepaliveInterval),
		ServesSeeds: true,
	}
	listed := make(map[string]bool)
	rootListed := make(map[string]bool)

	for _, f := range folders {
		// A folder that has not had its first scan is left out, so
		// that the peer sends nothing for it (see firstsync.go).
		ready, err := e.ready(s.ctx, f.ID)
		if err != nil {
			return nil, err
		}

		if !ready {
			// Named, so that the peer can tell a first scan
			// from a folder this machine does not have.
			hello.FirstScanFolders = append(hello.FirstScanFolders, f.FolderID)

			continue
		}

		listed[f.FolderID] = true
		fs := peerv1.FolderState{FolderId: f.FolderID, Label: filepath.Base(f.Path), Seeding: seeding[f.ID]}

		projects, err := e.ix.Projects(s.ctx, f.ID)
		if err != nil {
			return nil, err //nolint:wrapcheck // already descriptive
		}

		for _, p := range projects {
			root := pathsafe.IsRoot(p.Name)
			if root && p.Scanned.IsZero() {
				// Not indexed yet: its files would meet the peer's
				// unmerged, so it waits for its first scan.
				continue
			}

			ps := peerv1.ProjectState{Name: p.Name}

			ps.OptedOut, _, err = e.st.optedOut(s.ctx, p.ID)
			if err != nil {
				return nil, err
			}

			ps.Paused, err = e.st.paused(s.ctx, p.ID)
			if err != nil {
				return nil, err
			}

			pp, _, err := e.st.peerProject(s.ctx, s.peer, p.ID)
			if err != nil {
				return nil, err
			}

			ps.ResumeIndexId = pp.RecvIndexID
			ps.ResumeSeq = counter(pp.RecvSeq)

			if root {
				fs.Root = &ps
				rootListed[f.FolderID] = true

				continue
			}

			fs.Projects = append(fs.Projects, &ps)
		}

		hello.Folders = append(hello.Folders, &fs)
	}

	s.mu.Lock()
	s.helloFolders = listed
	s.helloRoot = rootListed
	s.mu.Unlock()

	return &hello, nil
}

// keepaliveMillis is an interval as a hello carries it, at least a
// millisecond so that a positive interval is never read as none.
func keepaliveMillis(d time.Duration) uint32 {
	return uint32(max(min(d, maxKeepalive).Milliseconds(), 1))
}

// replicaFilter is what a replica peer is sent of a project. Only meaningful
// when the peer is a replica: an ordinary peer is sent everything, .git
// included, which a replica's filter never matches.
func (s *session) replicaFilter(folderID, project string) replica.Filter {
	return replica.FilterFor(s.replica, s.remote[projectKey{folderID, project}])
}

// listed reports whether this machine's hello listed a parent folder.
// Only such a folder is announced to the peer or taken from it.
func (s *session) listed(folderID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.helloFolders[folderID]
}

// rootShared reports whether a folder's root project is synced with the
// peer: both hellos listed it, so both take part in it and have scanned it.
// The peer's side is set before anything that asks.
func (s *session) rootShared(folderID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.helloRoot[folderID] && s.remoteRoot[folderID]
}

func (s *session) onHello(h *peerv1.SyncHello) error {
	s.remoteIndexID = h.GetIndexId()
	if s.remoteIndexID == "" {
		return errors.New("peer sent no index ID")
	}

	s.remoteFolders = make(map[string]bool)
	s.remote = make(map[projectKey]*peerv1.ProjectState)
	s.remoteFirstScan = make(map[string]bool)
	s.remoteSeeding = make(map[string]bool)
	s.remoteLabels = make(map[string]string)
	s.remoteRoot = make(map[string]bool)
	s.remoteServesSeeds = h.GetServesSeeds()
	s.replica = h.GetReplica()
	s.keepalive = min(time.Duration(h.GetKeepaliveMs())*time.Millisecond, maxKeepalive)

	if s.replica != nil {
		s.e.log.Info("peer syncs as a read-only replica", "peer", s.peer)
	}

	for _, id := range h.GetFirstScanFolders() {
		s.remoteFirstScan[id] = true
	}

	for _, f := range h.GetFolders() {
		s.remoteFolders[f.GetFolderId()] = true
		s.remoteLabels[f.GetFolderId()] = f.GetLabel()

		if f.GetSeeding() {
			s.remoteSeeding[f.GetFolderId()] = true
		}

		for _, p := range f.GetProjects() {
			// A project named like the root project in projects is not
			// the root project: that comes only in root.
			if pathsafe.IsRoot(p.GetName()) {
				continue
			}

			s.remote[projectKey{f.GetFolderId(), p.GetName()}] = p
		}

		if r := f.GetRoot(); r != nil {
			s.remoteRoot[f.GetFolderId()] = true
			s.remote[projectKey{f.GetFolderId(), pathsafe.RootProject}] = r
		}
	}

	// Every project is set up before the first message is handled: an
	// index update of the peer's is judged by what the peer has
	// acknowledged of this machine's index.
	folders, err := s.e.ix.Folders(s.ctx)
	if err != nil {
		return err //nolint:wrapcheck // already descriptive
	}

	for _, f := range folders {
		if !s.remoteFolders[f.FolderID] || !s.listed(f.FolderID) {
			continue
		}

		projects, err := s.e.ix.Projects(s.ctx, f.ID)
		if err != nil {
			return err //nolint:wrapcheck // already descriptive
		}

		for _, p := range projects {
			if pathsafe.IsRoot(p.Name) && !s.rootShared(f.FolderID) {
				continue
			}

			s.prepared[p.ID], err = s.prepare(f, p)
			if err != nil {
				return err
			}
		}
	}

	return nil
}

// prepare sets a project up for sending, the first time the announcer
// meets it: where to resume, and whether the peer takes part at all.
func (s *session) prepare(f index.Folder, p index.Project) (send bool, _ error) {
	e := s.e
	state := s.remote[projectKey{f.FolderID, p.Name}]

	out, _, err := e.st.optedOut(s.ctx, p.ID)
	if err != nil {
		return false, err
	}

	if out {
		return false, nil
	}

	if state.GetOptedOut() {
		// The peer neither stores nor serves the project, and nothing
		// waits for it.
		return false, e.st.dropPeerProject(s.ctx, s.peer, p.ID)
	}

	paused, err := e.st.paused(s.ctx, p.ID)
	if err != nil {
		return false, err
	}

	if paused || state.GetPaused() {
		// Nothing is sent until the project resumes, on whichever side
		// paused it. What the peer acknowledged stands: it still holds
		// its copy, so tombstones wait for it, and the stream after the
		// resume picks up where this one would have.
		return false, nil
	}

	err = e.st.ensurePeerProject(s.ctx, s.peer, p.ID)
	if err != nil {
		return false, err
	}

	if state != nil && state.GetResumeIndexId() == e.indexID {
		resume := localSeq(state.GetResumeSeq())
		s.sent[p.ID] = resume

		// What the peer resumes after, it has made durable, whether or
		// not its acknowledgement made it here before the last stream
		// ended. It is also all it is known to hold: what it applied
		// beyond it may have been undone by a power loss before its
		// commit, and is sent again.
		err := e.st.resumeAcks(s.ctx, s.peer, p.ID, resume)
		if err != nil {
			return false, err
		}

		s.mu.Lock()
		s.acks[p.ID] = resume
		s.mu.Unlock()

		return true, nil
	}

	// The peer has nothing of this index: it never saw the project, or
	// lost its state. Whatever it acknowledged before no longer holds.
	return true, e.st.resetAcks(s.ctx, s.peer, p.ID)
}

// announcer sends the peer every index entry it has not been sent,
// whenever the index changes.
func (s *session) announcer() {
	for {
		announced, err := s.announce()
		if err == nil && !s.roundDone {
			s.roundDone = true
			err = s.sendRoundDone(announced)
		}

		if err != nil {
			if s.ctx.Err() == nil {
				s.fail(fmt.Errorf("announce: %w", err))
			}

			return
		}

		select {
		case <-s.notify:
		case <-s.ctx.Done():
			return
		}
	}
}

// announce sends what the peer has not been sent of every folder both
// sides list, and returns the folders it went through whole: those it
// held back from (an unmounted disk) or that this machine is seeding are
// left out.
func (s *session) announce() ([]string, error) {
	e := s.e
	ctx := s.ctx

	current, err := e.st.currentSeq(ctx)
	if err != nil {
		return nil, err
	}

	changed, err := e.st.changedProjects(ctx, s.cursor)
	if err != nil {
		return nil, err
	}

	folders, err := e.ix.Folders(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // already descriptive
	}

	seeding, err := e.st.seedingFolders(ctx)
	if err != nil {
		return nil, err
	}

	// held: a folder's changes were left for a later round, so the
	// cursor stays where it is.
	held := false

	var announced []string

	for _, f := range folders {
		if !s.remoteFolders[f.FolderID] || !s.listed(f.FolderID) {
			continue
		}

		// A seeding folder announces nothing until its seed ends (see
		// seed.go); the streams are reopened then, and its changes are
		// sent from the start.
		if seeding[f.ID] {
			held = true

			continue
		}

		// Nothing is announced from a folder that is not there, as on
		// an unmounted disk: its files cannot be served, and a peer
		// that asked for one would not be told again once the disk is
		// back. The changes wait until the folder returns.
		if !pathsafe.FolderPresent(f.Path) {
			held = true

			continue
		}

		projects, err := e.ix.Projects(ctx, f.ID)
		if err != nil {
			return nil, err //nolint:wrapcheck // already descriptive
		}

		for _, p := range projects {
			maxSeq, ok := changed[p.ID]
			if !ok {
				continue
			}

			// The root project goes only to a peer that listed it, and
			// only once this machine listed it: an older build would
			// end the stream over its name.
			if pathsafe.IsRoot(p.Name) && !s.rootShared(f.FolderID) {
				continue
			}

			send, done := s.prepared[p.ID]
			if !done {
				send, err = s.prepare(f, p)
				if err != nil {
					return nil, err
				}

				s.prepared[p.ID] = send
			}

			if !send {
				// The peer does not take part, so it holds no
				// tombstone back either.
				err := e.stampProject(ctx, p.ID)
				if err == nil {
					err = e.st.releaseTombstones(ctx, p.ID)
				}

				if err != nil {
					return nil, err
				}

				continue
			}

			err = s.announceProject(f, p, maxSeq)
			if err != nil {
				return nil, err
			}
		}

		announced = append(announced, f.FolderID)
	}

	if !held {
		s.cursor = current
	}

	return announced, nil
}

func (s *session) announceProject(f index.Folder, p index.Project, maxSeq int64) error {
	e := s.e
	after := s.sent[p.ID]

	if maxSeq <= after {
		return nil
	}

	err := e.stampProject(s.ctx, p.ID)
	if err != nil {
		return err
	}

	// A project whose directory is gone was deleted as a whole. The
	// receiver then moves its own to the trash in one piece, instead of
	// file by file. The folder is there (the caller checks): on an
	// unmounted disk every project would look gone.
	_, statErr := os.Lstat(filepath.Join(f.Path, p.Name))
	gone := errors.Is(statErr, fs.ErrNotExist)

	stalled := false

	for {
		entries, last, more, err := e.st.entriesAfter(s.ctx, p.ID, after, indexBatch)
		if err != nil {
			return err
		}

		if more && last == after {
			// Stopped at an entry that changed after the project was
			// stamped. Stamp again; if that does not help, the next
			// round will.
			if stalled {
				break
			}

			stalled = true

			err := e.stampProject(s.ctx, p.ID)
			if err != nil {
				return err
			}

			continue
		}

		stalled = false
		upTo := last

		if !more {
			upTo = max(last, maxSeq)
		}

		u := peerv1.IndexUpdate{
			FolderId: f.FolderID,
			Project:  p.Name,
			UpToSeq:  counter(upTo),

			ProjectGone: gone,
		}

		// Loaded after the entries: an approval committed in between
		// gives the files it releases a sequence number after them, so
		// they are sent next round, never skipped.
		gate, err := e.rules.LargeFileGate(s.ctx, f.FolderID, p.Name)
		if err != nil {
			return err //nolint:wrapcheck // already descriptive
		}

		// This machine's own recent changes among what is sent, timed
		// until the peer acknowledges them.
		recent := time.Now().Add(-reconcileWindow).UnixNano()
		own := sentChanges{upTo: upTo, base: recent}
		filter := s.replicaFilter(f.FolderID, p.Name)
		seedingPeer := s.remoteSeeding[f.FolderID]

		for _, en := range entries {
			if gitLocal(en.Path, en.Kind) {
				continue
			}

			// A large file without an approval is held back; an
			// approval gives it a new sequence number.
			if en.Kind == index.File && !en.Deleted && gate.Withheld(en.Path, en.Size) {
				// A seeding peer is told the name, so that it does
				// not take the file's absence for a deletion.
				if seedingPeer {
					u.Withheld = append(u.Withheld, en.Path)
				}

				continue
			}

			pe := entryToProto(en)

			// A replica is told only of what it takes; the update
			// still covers the sequence numbers it skipped, so its
			// acknowledgement releases them.
			if s.replica != nil && !filter.Sends(pe) {
				continue
			}

			u.Entries = append(u.Entries, pe)

			if en.ModifiedBy == e.self && en.IndexedNS >= recent {
				own.changes++
				own.offsetSum += en.IndexedNS - recent
			}
		}

		if s.replica == nil {
			lead, err := s.deletedGitDirs(p.ID, entries, last)
			if err != nil {
				return err
			}

			u.Entries = append(lead, u.Entries...)
		}

		err = s.waitWindow(p.ID, upTo)
		if err != nil {
			return err
		}

		if own.changes > 0 {
			s.mu.Lock()
			s.timed[p.ID] = append(s.timed[p.ID], own)
			s.mu.Unlock()
		}

		err = s.send(&peerv1.SyncMessage{
			Message: &peerv1.SyncMessage_IndexUpdate{IndexUpdate: &u},
		})
		if err != nil {
			return err
		}

		after = upTo

		if !more {
			break
		}
	}

	s.sent[p.ID] = after

	return nil
}

// deletedGitDirs returns the tombstones of the .git directories that
// deleted entries of a batch lay in, when those tombstones have a
// sequence number beyond the batch and would only follow in a later one.
// Sent ahead, in the same update as the first of its files, the
// tombstone lets the receiver move the repository to the trash whole,
// before the files in it that are synced are deleted one by one. It is
// sent again in its turn, which changes nothing.
func (s *session) deletedGitDirs(project int64, entries []Entry, last int64) ([]*peerv1.Entry, error) {
	var (
		out  []*peerv1.Entry
		seen map[string]bool
	)

	for _, en := range entries {
		if !en.Deleted || gitLocal(en.Path, en.Kind) {
			continue
		}

		i := strings.Index("/"+en.Path+"/", "/.git/")
		if i < 0 || isGitDir(en.Path) {
			continue
		}

		dir := en.Path[:i+len(".git")]
		if seen[dir] {
			continue
		}

		if seen == nil {
			seen = make(map[string]bool)
		}

		seen[dir] = true

		git, stamped, err := s.e.st.localEntry(s.ctx, project, dir)
		if err != nil {
			return nil, err
		}

		if git != nil && stamped && git.Deleted && git.Kind == index.Dir && git.Seq > last {
			out = append(out, entryToProto(*git))
		}
	}

	return out, nil
}

// waitWindow blocks while the peer has too many unacknowledged updates,
// and then counts one more.
func (s *session) waitWindow(project, upTo int64) error {
	for {
		s.mu.Lock()

		n := 0
		for _, o := range s.outstanding {
			n += len(o)
		}

		if n < window {
			s.outstanding[project] = append(s.outstanding[project], upTo)
			s.mu.Unlock()

			return nil
		}

		s.mu.Unlock()

		select {
		case <-s.windowFree:
		case <-s.ctx.Done():
			return context.Cause(s.ctx)
		}
	}
}

// dispatch handles one message from the peer. It never blocks on work:
// index updates and requests are queued, and answers are handed to
// whoever waits for them.
func (s *session) dispatch(m *peerv1.SyncMessage) error {
	switch msg := m.GetMessage().(type) {
	case *peerv1.SyncMessage_IndexUpdate:
		if s.replica != nil {
			// A replica receives and never sends: whatever it
			// holds came from here, and nothing it says is applied.
			return errors.New("a read-only replica sent an index update")
		}

		return s.onIndexUpdate(msg.IndexUpdate)
	case *peerv1.SyncMessage_Progress:
		return s.onProgress(msg.Progress)
	case *peerv1.SyncMessage_GetFiles, *peerv1.SyncMessage_GetChunkList,
		*peerv1.SyncMessage_GetRanges:
		s.mu.Lock()
		s.serveQueue = append(s.serveQueue, m)
		s.mu.Unlock()

		select {
		case s.serveSignal <- struct{}{}:
		default:
		}

		return nil
	case *peerv1.SyncMessage_FileBatch:
		return s.deliver(msg.FileBatch.GetRequestId(), m)
	case *peerv1.SyncMessage_Chunks:
		return s.deliver(m.GetChunks().GetRequestId(), m)
	case *peerv1.SyncMessage_ReconcileReport:
		return s.onReconcileReport(msg.ReconcileReport)
	case *peerv1.SyncMessage_RoundDone:
		return s.onRoundDone(msg.RoundDone)
	case *peerv1.SyncMessage_Keepalive:
		// Its arrival is the whole message: the reader's deadline
		// has been put back already.
		return nil
	case *peerv1.SyncMessage_Hello:
		return errors.New("second hello from peer")
	default:
		// A message from a newer protocol version; additive changes
		// are ignored by older peers.
		return nil
	}
}

// deliver hands an answer to the request waiting for it. An answer to a
// request that has given up is dropped.
func (s *session) deliver(id uint64, m *peerv1.SyncMessage) error {
	s.mu.Lock()
	ch := s.pending[id]
	s.mu.Unlock()

	if ch == nil {
		return nil
	}

	select {
	case ch <- m:
		return nil
	case <-s.ctx.Done():
		return context.Cause(s.ctx)
	}
}

// request registers a request and returns its ID, the channel its
// answers arrive on, and the function that ends it.
func (s *session) request() (uint64, chan *peerv1.SyncMessage, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.nextRequest++
	id := s.nextRequest
	ch := make(chan *peerv1.SyncMessage, 4)
	s.pending[id] = ch

	return id, ch, func() {
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
	}
}

// await waits for the next answer to a request.
func (s *session) await(ctx context.Context, ch chan *peerv1.SyncMessage) (*peerv1.SyncMessage, error) {
	timer := time.NewTimer(s.e.opts.FetchTimeout)
	defer timer.Stop()

	select {
	case m := <-ch:
		return m, nil
	case <-timer.C:
		return nil, errors.New("peer stopped answering a request")
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	case <-s.ctx.Done():
		return nil, context.Cause(s.ctx)
	}
}

func (s *session) onProgress(p *peerv1.Progress) error {
	e := s.e

	ref, ok, err := e.lookup(s.ctx, p.GetFolderId(), p.GetProject())
	if err != nil || !ok {
		return err
	}

	id := ref.Project.ID
	applied, durable := localSeq(p.GetAppliedSeq()), localSeq(p.GetDurableSeq())

	s.mu.Lock()

	// The peer cannot have applied what it was never sent.
	sentUpTo := int64(0)
	for _, o := range s.outstanding[id] {
		sentUpTo = max(sentUpTo, o)
	}

	if applied > max(sentUpTo, s.acks[id]) {
		s.mu.Unlock()

		return fmt.Errorf("peer acknowledged %d of %s, beyond what it was sent", applied, ref.Project.Name)
	}

	durable = min(durable, applied)
	s.acks[id] = max(s.acks[id], applied)

	o := s.outstanding[id]
	for len(o) > 0 && o[0] <= applied {
		o = o[1:]
	}

	s.outstanding[id] = o
	s.mu.Unlock()

	select {
	case s.windowFree <- struct{}{}:
	default:
	}

	err = e.st.recordAck(s.ctx, s.peer, id, applied, durable)
	if err != nil {
		return err
	}

	err = s.noteReconciled(ref, applied)
	if err != nil {
		return err
	}

	if durable > 0 {
		err = e.st.releaseTombstones(s.ctx, id)
		if err != nil {
			return err
		}
	}

	e.progressed()

	return nil
}

func (s *session) onIndexUpdate(u *peerv1.IndexUpdate) error {
	e := s.e

	folder, ok, err := e.folder(s.ctx, u.GetFolderId())
	if err != nil {
		return err
	}

	if !ok {
		return fmt.Errorf("peer sent an index for unknown folder %q", u.GetFolderId())
	}

	if !s.listed(folder.FolderID) {
		return fmt.Errorf("peer sent an index for folder %q, which this machine's hello left out",
			folder.FolderID)
	}

	err = pathsafe.CheckProjectRef(u.GetProject())
	if errors.Is(err, pathsafe.ErrReserved) {
		// A name reserved since the peer's build (.git, 2026-12-13): not
		// a project here. Acknowledged, so that the peer does not wait on
		// it, and dropped.
		return s.send(&peerv1.SyncMessage{Message: &peerv1.SyncMessage_Progress{
			Progress: &peerv1.Progress{
				FolderId: u.GetFolderId(), Project: u.GetProject(),
				AppliedSeq: u.GetUpToSeq(), DurableSeq: u.GetUpToSeq(),
			},
		}})
	}

	if err != nil {
		return fmt.Errorf("peer sent an index for a bad project name: %w", err)
	}

	if pathsafe.IsRoot(u.GetProject()) && !s.rootShared(folder.FolderID) {
		return fmt.Errorf("peer sent the root project of folder %q, which the hellos did not both list",
			folder.FolderID)
	}

	project, err := e.ix.Project(s.ctx, folder.ID, u.GetProject())
	if err != nil {
		return err //nolint:wrapcheck // already descriptive
	}

	out, _, err := e.st.optedOut(s.ctx, project.ID)
	if err != nil {
		return err
	}

	paused, err := e.st.paused(s.ctx, project.ID)
	if err != nil {
		return err
	}

	b := batch{
		ref:     projectRef{Folder: folder, Project: project},
		peer:    s.peer,
		indexID: s.remoteIndexID,
		upTo:    localSeq(u.GetUpToSeq()),

		projectGone: u.GetProjectGone(),
	}

	if !out && !paused {
		b.entries = make([]Entry, 0, len(u.GetEntries()))

		for _, pe := range u.GetEntries() {
			en, err := entryFromProto(pe)
			if err != nil {
				return fmt.Errorf("peer sent a bad entry: %w", err)
			}

			b.entries = append(b.entries, en)
		}
	}

	s.mu.Lock()
	b.ackSnapshot = s.acks[project.ID]

	if len(u.GetWithheld()) > 0 {
		key := projectKey{folder.FolderID, project.Name}

		w := s.seedWithheld[key]
		if w == nil {
			w = make(map[string]bool)
			s.seedWithheld[key] = w
		}

		for _, p := range u.GetWithheld() {
			w[p] = true
		}
	}

	w := s.workers[project.ID]
	if w == nil {
		w = &projectWorker{s: s, signal: make(chan struct{}, 1), optedOut: out, paused: paused}
		s.workers[project.ID] = w

		s.spawnLocked(w.run)
	}

	w.queue = append(w.queue, &b)
	s.mu.Unlock()

	select {
	case w.signal <- struct{}{}:
	default:
	}

	return nil
}

// projectWorker applies a peer's index updates for one project, in the
// order they arrive.
type projectWorker struct {
	s        *session
	signal   chan struct{}
	queue    []*batch
	optedOut bool
	// paused: this machine paused the project. Pausing closes the
	// streams, so this is fixed for the worker's session.
	paused  bool
	durable int64
}

func (w *projectWorker) run() {
	s := w.s

	for {
		s.mu.Lock()

		var b *batch

		if len(w.queue) > 0 {
			b = w.queue[0]
			w.queue = w.queue[1:]
		}

		s.mu.Unlock()

		if b == nil {
			select {
			case <-w.signal:
				continue
			case <-s.ctx.Done():
				return
			}
		}

		if b.barrier != nil {
			b.barrier()

			continue
		}

		err := w.apply(b)
		if err != nil {
			if s.ctx.Err() == nil {
				s.e.log.Warn("applying a peer's changes failed",
					"peer", s.peer, "project", b.ref.Project.Name, "err", err)
			}

			s.fail(err)

			return
		}
	}
}

func (w *projectWorker) apply(b *batch) error {
	s := w.s
	e := s.e

	progress := func(durable bool) {
		if durable {
			w.durable = b.upTo
		}

		_ = s.send(&peerv1.SyncMessage{Message: &peerv1.SyncMessage_Progress{
			Progress: &peerv1.Progress{
				FolderId:   b.ref.Folder.FolderID,
				Project:    b.ref.Project.Name,
				AppliedSeq: counter(b.upTo),
				DurableSeq: counter(w.durable),
			},
		}})
	}

	if w.paused {
		// Not taken until the project resumes, and not acknowledged
		// either: the peer sends it again on the stream after the
		// resume, which resumes where this machine had got to. Only a
		// peer that predates pausing sends anything for a paused
		// project.
		return nil
	}

	if w.optedOut {
		// Not ours to store. The peer learns of the opt-out from the
		// hello of the next stream; until then its updates are dropped,
		// and acknowledged so that it does not stall.
		progress(false)

		return nil
	}

	if e.opts.BeforeApply != nil {
		e.opts.BeforeApply(s.peer, b.ref.Folder.FolderID, b.ref.Project.Name)
	}

	lock := e.projectLock(b.ref.Project.ID)

	lock.Lock()
	defer lock.Unlock()

	err := s.ctx.Err()
	if err != nil {
		return context.Cause(s.ctx)
	}

	return e.applyBatch(s.ctx, b, s,
		func() { progress(false) }, func() { progress(true) })
}

func kindToProto(k index.Kind) peerv1.EntryKind {
	switch k {
	case index.File:
		return peerv1.EntryKind_ENTRY_KIND_FILE
	case index.Dir:
		return peerv1.EntryKind_ENTRY_KIND_DIR
	case index.Symlink:
		return peerv1.EntryKind_ENTRY_KIND_SYMLINK
	default:
		return peerv1.EntryKind_ENTRY_KIND_UNSPECIFIED
	}
}

func entryToProto(e Entry) *peerv1.Entry {
	return &peerv1.Entry{
		Path:       e.Path,
		Kind:       kindToProto(e.Kind),
		Deleted:    e.Deleted,
		Hash:       e.Hash,
		Target:     e.Target,
		Exec:       e.Exec,
		Size:       e.Size,
		MtimeNs:    e.MtimeNS,
		Version:    e.Version,
		ModifiedBy: e.ModifiedBy,
		Seq:        counter(e.Seq),
	}
}

// entryFromProto validates what a peer sent as far as its shape goes.
// The path is checked when the entry is applied, and an unsafe one is
// skipped rather than failing the stream.
func entryFromProto(p *peerv1.Entry) (Entry, error) {
	e := Entry{
		Path:       p.GetPath(),
		Deleted:    p.GetDeleted(),
		Hash:       p.GetHash(),
		Target:     p.GetTarget(),
		Exec:       p.GetExec(),
		Size:       p.GetSize(),
		MtimeNS:    p.GetMtimeNs(),
		Version:    p.GetVersion(),
		ModifiedBy: p.GetModifiedBy(),
		Seq:        localSeq(p.GetSeq()),
	}

	switch p.GetKind() {
	case peerv1.EntryKind_ENTRY_KIND_FILE:
		e.Kind = index.File
	case peerv1.EntryKind_ENTRY_KIND_DIR:
		e.Kind = index.Dir
	case peerv1.EntryKind_ENTRY_KIND_SYMLINK:
		e.Kind = index.Symlink
	case peerv1.EntryKind_ENTRY_KIND_UNSPECIFIED:
		return Entry{}, fmt.Errorf("%q has no kind", e.Path)
	default:
		return Entry{}, fmt.Errorf("%q has no kind", e.Path)
	}

	switch {
	case len(e.Version) == 0 || len(e.Version) > maxVersionPeers:
		return Entry{}, fmt.Errorf("%q has a version of %d peers", e.Path, len(e.Version))
	case e.ModifiedBy == "":
		return Entry{}, fmt.Errorf("%q does not say who made it", e.Path)
	case e.Size < 0:
		return Entry{}, fmt.Errorf("%q has a negative size", e.Path)
	}

	if e.Deleted {
		e.Hash, e.Target, e.Exec, e.Size = nil, "", false, 0

		return e, nil
	}

	switch e.Kind {
	case index.File:
		if len(e.Hash) != hashSize {
			return Entry{}, fmt.Errorf("%q has a hash of %d bytes", e.Path, len(e.Hash))
		}

		e.Target = ""
	case index.Symlink:
		if e.Target == "" {
			return Entry{}, fmt.Errorf("%q is a symlink without a target", e.Path)
		}

		e.Hash, e.Exec = nil, false
	case index.Dir:
		e.Hash, e.Target, e.Exec, e.Size = nil, "", false, 0
	}

	return e, nil
}
