package replica

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"
	"time"

	"connectrpc.com/connect"
	"lukechampine.com/blake3"

	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
)

const (
	// batchFiles and batchBytes bound one GetFiles request.
	batchFiles = 128
	batchBytes = 8 << 20
	// rangeBytes is how much of a large file one GetRanges asks for. The
	// source refuses a range over 64 MiB.
	rangeBytes = 32 << 20
)

type projectKey struct {
	folderID string
	name     string
}

// session is one stream to a source.
type session struct {
	r         *Replica
	stream    *connect.BidiStreamForClientSimple[peerv1.SyncRequest, peerv1.SyncResponse]
	ctx       context.Context
	cancel    context.CancelCauseFunc
	allowFull bool

	out     chan *peerv1.SyncMessage
	updates chan *peerv1.IndexUpdate
	hello   chan *peerv1.SyncHello

	// source is the source's index ID, from its hello.
	source string
	// filters is what this stream asked for, by project. A project the
	// hello did not name is under the include patterns.
	filters map[projectKey]Filter

	mu      sync.Mutex
	pending map[uint64]chan *peerv1.SyncMessage
	next    uint64
}

func (s *session) fail(err error) {
	s.cancel(err)
}

func (s *session) send(m *peerv1.SyncMessage) error {
	select {
	case s.out <- m:
		return nil
	case <-s.ctx.Done():
		return context.Cause(s.ctx)
	}
}

// run serves the stream until it ends, and returns why it did.
func (s *session) run() error {
	s.hello = make(chan *peerv1.SyncHello, 1)

	var wg sync.WaitGroup

	wg.Go(s.reader)
	wg.Go(s.writer)

	defer wg.Wait()

	// Receive is not reliably interrupted by the context alone, so the
	// stream is closed under the reader before it is waited for.
	defer func() {
		_ = s.stream.CloseRequest()
		_ = s.stream.CloseResponse()
	}()
	defer s.cancel(nil)

	timer := time.NewTimer(s.r.opts.FetchTimeout)
	defer timer.Stop()

	var theirs *peerv1.SyncHello

	select {
	case theirs = <-s.hello:
	case <-timer.C:
		return errors.New("replica: no hello from the source")
	case <-s.ctx.Done():
		return context.Cause(s.ctx)
	}

	ours, err := s.answer(theirs)
	if err != nil {
		return err
	}

	err = s.send(&peerv1.SyncMessage{Message: &peerv1.SyncMessage_Hello{Hello: ours}})
	if err != nil {
		return err
	}

	s.r.log.Info("replica stream open", "source", s.source, "full", s.allowFull)

	for {
		select {
		case u := <-s.updates:
			err := s.apply(u)
			if err != nil {
				return err
			}
		case <-s.ctx.Done():
			return context.Cause(s.ctx)
		}
	}
}

// answer is the replica's hello: every folder the source has, and for each
// project it holds, the filter and where to resume.
func (s *session) answer(theirs *peerv1.SyncHello) (*peerv1.SyncHello, error) {
	s.source = theirs.GetIndexId()
	if s.source == "" {
		return nil, errors.New("replica: the source sent no index ID")
	}

	held, err := s.r.st.projects(s.ctx)
	if err != nil {
		return nil, err
	}

	rows := make(map[projectKey]projectRow, len(held))
	for _, p := range held {
		rows[projectKey{p.FolderID, p.Name}] = p
	}

	ours := &peerv1.SyncHello{
		IndexId: s.r.st.indexID,
		Replica: &peerv1.Replica{Include: s.r.opts.Include},
	}

	for _, f := range theirs.GetFolders() {
		if checkName("folder ID", f.GetFolderId()) != nil {
			continue
		}

		err := s.r.st.setFolder(s.ctx, f.GetFolderId(), f.GetLabel())
		if err != nil {
			return nil, err
		}

		fs := &peerv1.FolderState{FolderId: f.GetFolderId()}

		for _, p := range f.GetProjects() {
			if checkName("project name", p.GetName()) != nil {
				continue
			}

			key := projectKey{f.GetFolderId(), p.GetName()}
			row := rows[key]
			full := row.Full && s.allowFull

			s.filters[key] = Filter{Full: full, Include: s.r.opts.Include}

			ps := &peerv1.ProjectState{Name: p.GetName(), Full: full}

			// A resume point holds only for the source it came from
			// and the filter it was taken under: what a narrower
			// filter skipped was never sent.
			if row.ResumeIndexID == s.source && row.ResumeFull == full {
				ps.ResumeIndexId = row.ResumeIndexID
				ps.ResumeSeq = row.ResumeSeq
			}

			fs.Projects = append(fs.Projects, ps)
		}

		ours.Folders = append(ours.Folders, fs)
	}

	return ours, nil
}

func (s *session) reader() {
	first := true

	for {
		res, err := s.stream.Receive()
		if err != nil {
			s.fail(fmt.Errorf("replica: receive: %w", err))

			return
		}

		m := res.GetMessage()

		if first {
			first = false

			if m.GetHello() == nil {
				s.fail(errors.New("replica: the source did not start with a hello"))

				return
			}

			s.hello <- m.GetHello()

			continue
		}

		switch msg := m.GetMessage().(type) {
		case *peerv1.SyncMessage_IndexUpdate:
			select {
			case s.updates <- msg.IndexUpdate:
			case <-s.ctx.Done():
				return
			}
		case *peerv1.SyncMessage_FileBatch:
			s.deliver(msg.FileBatch.GetRequestId(), m)
		case *peerv1.SyncMessage_Chunks:
			s.deliver(msg.Chunks.GetRequestId(), m)
		case *peerv1.SyncMessage_Hello:
			s.fail(errors.New("replica: second hello from the source"))

			return
		case *peerv1.SyncMessage_GetFiles, *peerv1.SyncMessage_GetChunkList,
			*peerv1.SyncMessage_GetRanges:
			// A replica announces nothing, so there is nothing to
			// ask it for.
			s.fail(errors.New("replica: the source asked a replica for content"))

			return
		default:
			// Progress and reconcile reports answer an index the
			// replica never sends; newer messages are ignored.
		}
	}
}

func (s *session) writer() {
	for {
		select {
		case m := <-s.out:
			err := s.stream.Send(&peerv1.SyncRequest{Message: m})
			if err != nil {
				s.fail(fmt.Errorf("replica: send: %w", err))

				return
			}
		case <-s.ctx.Done():
			return
		}
	}
}

func (s *session) deliver(id uint64, m *peerv1.SyncMessage) {
	s.mu.Lock()
	ch := s.pending[id]
	s.mu.Unlock()

	if ch == nil {
		return
	}

	select {
	case ch <- m:
	case <-s.ctx.Done():
	}
}

func (s *session) request() (uint64, chan *peerv1.SyncMessage, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.next++
	id := s.next
	ch := make(chan *peerv1.SyncMessage, 4)
	s.pending[id] = ch

	return id, ch, func() {
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
	}
}

func (s *session) await(ch chan *peerv1.SyncMessage) (*peerv1.SyncMessage, error) {
	timer := time.NewTimer(s.r.opts.FetchTimeout)
	defer timer.Stop()

	select {
	case m := <-ch:
		return m, nil
	case <-timer.C:
		return nil, errors.New("replica: the source stopped answering a request")
	case <-s.ctx.Done():
		return nil, context.Cause(s.ctx)
	}
}

// apply takes one index update: removes what was deleted, fetches what
// changed, and tells the source how far it has come once that is committed.
func (s *session) apply(u *peerv1.IndexUpdate) error {
	key := projectKey{u.GetFolderId(), u.GetProject()}

	if checkName("folder ID", key.folderID) != nil || checkName("project name", key.name) != nil {
		return fmt.Errorf("replica: the source sent an index for %q in %q", key.name, key.folderID)
	}

	f, named := s.filters[key]
	if !named {
		f = Filter{Include: s.r.opts.Include}
	}

	done := applied{
		FolderID: key.folderID,
		Project:  key.name,
		IndexID:  s.source,
		UpToSeq:  u.GetUpToSeq(),
		Full:     f.Full,
		SyncedNS: time.Now().UnixNano(),
	}

	if u.GetProjectGone() {
		err := s.r.tree.removeProject(key.folderID, key.name)
		if err != nil {
			return err
		}

		done.DropFiles = true
	} else {
		err := s.applyEntries(key, f, u.GetEntries(), &done)
		if err != nil {
			return err
		}
	}

	err := s.r.st.apply(s.ctx, done)
	if err != nil {
		return err
	}

	s.r.signal()

	return s.send(&peerv1.SyncMessage{Message: &peerv1.SyncMessage_Progress{Progress: &peerv1.Progress{
		FolderId:   key.folderID,
		Project:    key.name,
		AppliedSeq: u.GetUpToSeq(),
		DurableSeq: u.GetUpToSeq(),
	}}})
}

func (s *session) applyEntries(key projectKey, f Filter, entries []*peerv1.Entry, done *applied) error {
	var fetch []*peerv1.Entry

	for _, e := range entries {
		// The source filters, and the replica checks again: a path
		// it did not ask for, or one that would leave its tree, is
		// not written.
		if !f.Sends(e) || checkPath(e.GetPath()) != nil {
			continue
		}

		if e.GetDeleted() {
			err := s.r.tree.remove(key.folderID, key.name, e.GetPath())
			if err != nil {
				return err
			}

			done.Removed = append(done.Removed, e.GetPath())

			continue
		}

		have, err := s.holds(key, e)
		if err != nil {
			return err
		}

		if have {
			done.Put = append(done.Put, fileRow{
				Path: e.GetPath(), Hash: e.GetHash(), Size: e.GetSize(), MtimeNS: e.GetMtimeNs(),
			})

			continue
		}

		fetch = append(fetch, e)
	}

	var small, large []*peerv1.Entry

	for _, e := range fetch {
		if e.GetSize() > s.r.opts.SmallFileLimit {
			large = append(large, e)
		} else {
			small = append(small, e)
		}
	}

	for len(small) > 0 {
		n, size := 0, int64(0)

		for n < len(small) && n < batchFiles && (n == 0 || size+small[n].GetSize() <= batchBytes) {
			size += small[n].GetSize()
			n++
		}

		got, err := s.fetchWhole(key, small[:n])
		if err != nil {
			return err
		}

		done.Put = append(done.Put, got...)
		small = small[n:]
	}

	for _, e := range large {
		got, ok, err := s.fetchRanges(key, e)
		if err != nil {
			return err
		}

		if ok {
			done.Put = append(done.Put, got)
		}
	}

	return nil
}

// holds reports whether the replica has a file's announced content already.
func (s *session) holds(key projectKey, e *peerv1.Entry) (bool, error) {
	row, ok, err := s.r.st.file(s.ctx, key.folderID, key.name, e.GetPath())
	if err != nil || !ok || !bytes.Equal(row.Hash, e.GetHash()) {
		return false, err
	}

	dst, err := s.r.tree.file(key.folderID, key.name, e.GetPath())
	if err != nil {
		return false, err
	}

	info, err := os.Stat(dst)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("replica: look at file: %w", err)
	}

	if info.ModTime().UnixNano() != e.GetMtimeNs() {
		mtime := time.Unix(0, e.GetMtimeNs())

		err := os.Chtimes(dst, mtime, mtime)
		if err != nil {
			return false, fmt.Errorf("replica: set modification time: %w", err)
		}
	}

	return info.Size() == e.GetSize(), nil
}

// fetchWhole asks for small files whole and puts in place those that arrive
// with the announced hash. One that is unavailable or arrives with other
// content is left out: the source announces it again when it settles.
func (s *session) fetchWhole(key projectKey, entries []*peerv1.Entry) ([]fileRow, error) {
	id, ch, end := s.request()
	defer end()

	req := &peerv1.GetFiles{RequestId: id, FolderId: key.folderID, Project: key.name}
	for _, e := range entries {
		req.Files = append(req.Files, &peerv1.FileRef{Path: e.GetPath(), Hash: e.GetHash()})
	}

	err := s.send(&peerv1.SyncMessage{Message: &peerv1.SyncMessage_GetFiles{GetFiles: req}})
	if err != nil {
		return nil, err
	}

	data := make([][]byte, len(entries))
	complete := make([]bool, len(entries))
	failed := make([]bool, len(entries))

	for {
		m, err := s.await(ch)
		if err != nil {
			return nil, err
		}

		batch := m.GetFileBatch()
		if batch == nil {
			return nil, errors.New("replica: the source answered GetFiles with something else")
		}

		for _, fd := range batch.GetFiles() {
			i := int(fd.GetIndex())
			if i >= len(entries) || complete[i] || failed[i] {
				continue
			}

			if fd.GetStatus() != peerv1.FileStatus_FILE_STATUS_OK ||
				fd.GetOffset() != int64(len(data[i])) ||
				int64(len(data[i])+len(fd.GetData())) > entries[i].GetSize() {
				failed[i] = true
				data[i] = nil

				continue
			}

			data[i] = append(data[i], fd.GetData()...)
			complete[i] = fd.GetLast()
		}

		if batch.GetDone() {
			break
		}
	}

	var out []fileRow

	for i, e := range entries {
		if !complete[i] {
			continue
		}

		sum := blake3.Sum256(data[i])
		if !bytes.Equal(sum[:], e.GetHash()) {
			s.r.log.Warn("replica: content did not match its hash", "path", e.GetPath())

			continue
		}

		f, dst, err := s.r.tree.create(key.folderID, key.name, e.GetPath())
		if err != nil {
			return nil, err
		}

		_, err = f.Write(data[i])
		if err != nil {
			discard(f)

			return nil, fmt.Errorf("replica: write file: %w", err)
		}

		err = commit(f, dst, e.GetMtimeNs())
		if err != nil {
			return nil, err
		}

		out = append(out, fileRow{
			Path: e.GetPath(), Hash: e.GetHash(), Size: e.GetSize(), MtimeNS: e.GetMtimeNs(),
		})
	}

	return out, nil
}

// fetchRanges asks for a large file in ranges, writing it as it arrives and
// hashing it on the way, and puts it in place if the whole has the announced
// hash.
func (s *session) fetchRanges(key projectKey, e *peerv1.Entry) (fileRow, bool, error) {
	f, dst, err := s.r.tree.create(key.folderID, key.name, e.GetPath())
	if err != nil {
		return fileRow{}, false, err
	}

	hash := blake3.New(32, nil)
	ok := true

	for off := int64(0); ok && off < e.GetSize(); off += rangeBytes {
		length := min(rangeBytes, e.GetSize()-off)

		ok, err = s.fetchRange(key, e, off, length, f, hash)
		if err != nil {
			discard(f)

			return fileRow{}, false, err
		}
	}

	if !ok || !bytes.Equal(hash.Sum(nil), e.GetHash()) {
		discard(f)

		return fileRow{}, false, nil
	}

	err = commit(f, dst, e.GetMtimeNs())
	if err != nil {
		return fileRow{}, false, err
	}

	return fileRow{Path: e.GetPath(), Hash: e.GetHash(), Size: e.GetSize(), MtimeNS: e.GetMtimeNs()}, true, nil
}

func (s *session) fetchRange(
	key projectKey, e *peerv1.Entry, off, length int64, f *os.File, hash *blake3.Hasher,
) (bool, error) {
	id, ch, end := s.request()
	defer end()

	err := s.send(&peerv1.SyncMessage{Message: &peerv1.SyncMessage_GetRanges{GetRanges: &peerv1.GetRanges{
		RequestId: id,
		FolderId:  key.folderID,
		Project:   key.name,
		File:      &peerv1.FileRef{Path: e.GetPath(), Hash: e.GetHash()},
		Ranges:    []*peerv1.Range{{Offset: off, Length: length}},
	}}})
	if err != nil {
		return false, err
	}

	var got int64

	ok := true

	for {
		m, err := s.await(ch)
		if err != nil {
			return false, err
		}

		batch := m.GetFileBatch()
		if batch == nil {
			return false, errors.New("replica: the source answered GetRanges with something else")
		}

		for _, fd := range batch.GetFiles() {
			if !ok || fd.GetIndex() != 0 {
				continue
			}

			if fd.GetStatus() != peerv1.FileStatus_FILE_STATUS_OK || fd.GetOffset() != got ||
				got+int64(len(fd.GetData())) > length {
				ok = false

				continue
			}

			_, err := f.Write(fd.GetData())
			if err != nil {
				return false, fmt.Errorf("replica: write file: %w", err)
			}

			_, _ = hash.Write(fd.GetData())
			got += int64(len(fd.GetData()))
		}

		if batch.GetDone() {
			return ok && got == length, nil
		}
	}
}
