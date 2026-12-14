package filesync

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/rules"
	"github.com/hugowetterberg/ladulas/internal/sync/treefs"
	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
	"github.com/hugowetterberg/ladulas/pkg/replica"
	"lukechampine.com/blake3"
)

const (
	// DefaultSmallFileLimit is the size below which a file is sent
	// whole. Larger files are chunked. A replica (pkg/replica) fetches by
	// the same limit, so its whole-file requests are not refused for size.
	DefaultSmallFileLimit = replica.SmallFileLimit
	// pieceSize is how much file data goes into one FileData.
	pieceSize = 1 << 20
	// messageData is how much file data a FileBatch is filled to. With
	// one more piece it stays well under the 4 MiB message limit.
	messageData = 1 << 20
	// maxChunkLength bounds a chunk a peer announces, which is held in
	// memory while it is received and verified.
	maxChunkLength = 64 << 20
	// chunkListPage is how many chunks go into one ChunkList message.
	chunkListPage = 16384
	// rangeRequestBytes is how much of a large file is asked for in one
	// request.
	rangeRequestBytes = 32 << 20
)

// --- Serving ---------------------------------------------------------

// server answers the peer's requests for content, one at a time.
func (s *session) server() {
	for {
		s.mu.Lock()

		var m *peerv1.SyncMessage

		if len(s.serveQueue) > 0 {
			m = s.serveQueue[0]
			s.serveQueue = s.serveQueue[1:]
		}

		s.mu.Unlock()

		if m == nil {
			select {
			case <-s.serveSignal:
				continue
			case <-s.ctx.Done():
				return
			}
		}

		var err error

		switch msg := m.GetMessage().(type) {
		case *peerv1.SyncMessage_GetFiles:
			err = s.serveFiles(msg.GetFiles)
		case *peerv1.SyncMessage_GetChunkList:
			err = s.serveChunkList(msg.GetChunkList)
		case *peerv1.SyncMessage_GetRanges:
			err = s.serveRanges(msg.GetRanges)
		}

		if err != nil {
			if s.ctx.Err() == nil {
				s.fail(fmt.Errorf("serve request: %w", err))
			}

			return
		}
	}
}

// source is a project's directory, opened to serve content from. A nil
// source serves nothing: the project is not there, or not ours to serve.
type source struct {
	s    *session
	ref  projectRef
	proj *treefs.Dir
	// rules are this machine's rules for the project, read when the
	// source was opened: an ignored path is never served.
	rules *rules.Engine
	// The directory last read from, kept open because requests list
	// files in index order, directory by directory.
	dirPath string
	dir     *treefs.Dir
}

// errNoSource is what openSource returns when there is nothing to serve
// from. The nil source it returns with it serves nothing.
var errNoSource = errors.New("nothing to serve from")

// openSource opens the project to serve content from. When there is
// nothing to serve from, it returns errNoSource and a nil source.
func (s *session) openSource(folderID, project string) (*source, error) {
	ref, ok, err := s.e.lookup(s.ctx, folderID, project)
	if err != nil {
		return nil, err
	}

	if !ok {
		return nil, errNoSource
	}

	out, _, err := s.e.st.optedOut(s.ctx, ref.Project.ID)
	if err != nil {
		return nil, err
	}

	if out {
		return nil, errNoSource
	}

	paused, err := s.e.st.paused(s.ctx, ref.Project.ID)
	if err != nil {
		return nil, err
	}

	if paused {
		return nil, errNoSource
	}

	// The root project is served only to a peer it is synced with.
	if pathsafe.IsRoot(ref.Project.Name) && !s.rootShared(ref.Folder.FolderID) {
		return nil, errNoSource
	}

	parent, err := treefs.Open(ref.Folder.Path)
	if err != nil {
		return nil, errNoSource
	}

	defer func() { _ = parent.Close() }()

	proj, err := parent.OpenDir(ref.Project.Name, false)
	if err != nil {
		return nil, errNoSource
	}

	eng, err := s.e.rules.Engine(s.ctx, ref.Folder.FolderID, ref.Project.Name)
	if err != nil {
		_ = proj.Close()

		return nil, fmt.Errorf("load rules: %w", err)
	}

	return &source{s: s, ref: ref, proj: proj, rules: eng}, nil
}

func (src *source) Close() {
	if src == nil {
		return
	}

	if src.dir != nil {
		_ = src.dir.Close()
	}

	_ = src.proj.Close()
}

// open opens the file at a path of the project for reading.
func (src *source) open(p string) (*os.File, treefs.Stat, error) {
	if src == nil {
		return nil, treefs.Stat{}, fs.ErrNotExist
	}

	if pathsafe.CheckPath(p) != nil || gitLocal(p, index.File) {
		return nil, treefs.Stat{}, fs.ErrNotExist
	}

	// The root project's directory is the parent folder: anything but a
	// single unreserved name would reach into a project, one this machine
	// opted out of or paused included, or into the state directory.
	if pathsafe.IsRoot(src.ref.Project.Name) && pathsafe.CheckRootEntry(p) != nil {
		return nil, treefs.Stat{}, fs.ErrNotExist
	}

	// What this machine ignores is never served, whatever the peer asks
	// for: the peer only knows to ask for what this machine announced,
	// and an ignored path is never announced, so a request for one is a
	// peer that went looking. An ignore rule is what keeps a file away
	// from an agent machine (decision BM), and it has to hold where the
	// bytes leave, not only in what the index offers.
	if src.rules.Ignored(p, false) {
		return nil, treefs.Stat{}, fs.ErrNotExist
	}

	// A replica is served only what its filter matches, whatever it asks
	// for (decision BL).
	if src.s.replica != nil &&
		!src.s.replicaFilter(src.ref.Folder.FolderID, src.ref.Project.Name).Matches(p) {
		return nil, treefs.Stat{}, fs.ErrNotExist
	}

	dirPath, base := path.Split(p)
	dirPath = strings.TrimSuffix(dirPath, "/")

	if src.dir == nil || src.dirPath != dirPath {
		if src.dir != nil {
			_ = src.dir.Close()
			src.dir = nil
		}

		dir, err := src.proj.OpenDir(dirPath, false)
		if err != nil {
			return nil, treefs.Stat{}, err //nolint:wrapcheck // a path error already
		}

		src.dir, src.dirPath = dir, dirPath
	}

	f, err := src.dir.OpenFile(base)
	if err != nil {
		return nil, treefs.Stat{}, err //nolint:wrapcheck // a path error already
	}

	st, err := treefs.FileStat(f)
	if err == nil && !st.Mode.IsRegular() {
		err = pathsafe.ErrNotRegular
	}

	if err != nil {
		_ = f.Close()

		return nil, treefs.Stat{}, err
	}

	return f, st, nil
}

// stale is called when a file turned out not to have the content the
// index announced: the scanner is asked to look, so that the peer gets
// the entry for what is there now.
func (src *source) stale(p string) {
	if src == nil {
		return
	}

	dir := path.Dir(p)
	if dir == "." {
		dir = ""
	}

	src.s.e.rescan(src.s.ctx, src.ref, dir)
}

// readWhole reads a small file and checks that it has the content asked
// for. The file is hashed before anything is sent, and stat'd again after
// the read, so that a file changed halfway is never sent.
func (src *source) readWhole(ref *peerv1.FileRef) ([]byte, bool) {
	f, st, err := src.open(ref.GetPath())
	if err != nil {
		return nil, false
	}

	defer func() { _ = f.Close() }()

	limit := src.s.e.opts.SmallFileLimit
	if st.Size > limit {
		return nil, false
	}

	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, false
	}

	sum := blake3.Sum256(data)

	after, err := treefs.FileStat(f)
	if err != nil || !bytes.Equal(sum[:], ref.GetHash()) ||
		after.Size != st.Size || after.MtimeNS != st.MtimeNS ||
		int64(len(data)) != st.Size {
		src.stale(ref.GetPath())

		return nil, false
	}

	return data, true
}

// batcher fills FileBatch messages.
type batcher struct {
	s     *session
	id    uint64
	batch *peerv1.FileBatch
	size  int
}

func (b *batcher) add(fd *peerv1.FileData) error {
	if b.batch == nil {
		b.batch = &peerv1.FileBatch{RequestId: b.id}
	}

	b.batch.Files = append(b.batch.Files, fd)
	b.size += len(fd.GetData())

	if b.size >= messageData {
		return b.flush(false)
	}

	return nil
}

func (b *batcher) flush(done bool) error {
	if b.batch == nil {
		if !done {
			return nil
		}

		b.batch = &peerv1.FileBatch{RequestId: b.id}
	}

	b.batch.Done = done
	m := &peerv1.SyncMessage{Message: &peerv1.SyncMessage_FileBatch{FileBatch: b.batch}}
	b.batch, b.size = nil, 0

	return b.s.send(m)
}

// addData adds content in pieces.
func (b *batcher) addData(index uint32, data []byte) error {
	if len(data) == 0 {
		return b.add(&peerv1.FileData{
			Index: index, Status: peerv1.FileStatus_FILE_STATUS_OK, Last: true,
		})
	}

	for off := 0; off < len(data); off += pieceSize {
		end := min(off+pieceSize, len(data))

		err := b.add(&peerv1.FileData{
			Index:  index,
			Status: peerv1.FileStatus_FILE_STATUS_OK,
			Offset: int64(off),
			Data:   data[off:end],
			Last:   end == len(data),
		})
		if err != nil {
			return err
		}
	}

	return nil
}

func unavailable(index uint32) *peerv1.FileData {
	return &peerv1.FileData{
		Index: index, Status: peerv1.FileStatus_FILE_STATUS_UNAVAILABLE, Last: true,
	}
}

func (s *session) serveFiles(req *peerv1.GetFiles) error {
	src, err := s.openSource(req.GetFolderId(), req.GetProject())
	if err != nil && !errors.Is(err, errNoSource) {
		return err
	}

	defer src.Close()

	b := batcher{s: s, id: req.GetRequestId()}

	for i, ref := range req.GetFiles() {
		data, ok := src.readWhole(ref)
		if !ok {
			err = b.add(unavailable(uint32(i)))
		} else {
			s.e.stats.FilesSent.Add(1)
			s.e.stats.BytesSent.Add(int64(len(data)))
			s.e.noteTransfer(src.ref, ref.GetPath(), s.peer, true, int64(len(data)))

			err = b.addData(uint32(i), data)
		}

		if err != nil {
			return err
		}
	}

	return b.flush(true)
}

// trusted reports whether the file at a path can be taken to have the
// content hash asked for without reading it: the index has that hash for
// it, and its stat is the one the hash was recorded with.
func (src *source) trusted(p string, hash []byte, st treefs.Stat) bool {
	e, err := src.s.e.ix.Entry(src.s.ctx, src.ref.Project.ID, p)
	if err != nil {
		return false
	}

	return !e.Deleted && e.Kind == index.File && bytes.Equal(e.Hash, hash) &&
		e.Size == st.Size && e.MtimeNS == st.MtimeNS &&
		e.CtimeNS == st.CtimeNS && e.Inode == st.Inode &&
		e.MtimeNS < e.IndexedNS
}

// chunkList returns the chunks of a large file with the given content,
// from the chunk index if the file is known to be unchanged, and by
// reading it otherwise.
func (src *source) chunkList(p string, hash []byte) ([]Chunk, bool, error) {
	f, st, err := src.open(p)
	if err != nil {
		return nil, false, nil //nolint:nilerr // reported as unavailable
	}

	defer func() { _ = f.Close() }()

	st0 := src.s.e.st

	if src.trusted(p, hash, st) {
		chunks, err := st0.chunks(src.s.ctx, hash)
		if err != nil {
			return nil, false, err
		}

		if len(chunks) > 0 {
			return chunks, true, nil
		}
	}

	chunks, sum, err := ChunkList(f, src.s.e.opts.Chunking)
	if err != nil {
		return nil, false, nil //nolint:nilerr // reported as unavailable
	}

	after, err := treefs.FileStat(f)
	if err != nil || !bytes.Equal(sum, hash) ||
		after.Size != st.Size || after.MtimeNS != st.MtimeNS {
		src.stale(p)

		return nil, false, nil
	}

	err = st0.putChunks(src.s.ctx, hash, chunks)
	if err != nil {
		return nil, false, err
	}

	return chunks, true, nil
}

func (s *session) serveChunkList(req *peerv1.GetChunkList) error {
	src, err := s.openSource(req.GetFolderId(), req.GetProject())
	if err != nil && !errors.Is(err, errNoSource) {
		return err
	}

	defer src.Close()

	chunks, ok, err := src.chunkList(req.GetFile().GetPath(), req.GetFile().GetHash())
	if err != nil {
		return err
	}

	if !ok {
		return s.send(&peerv1.SyncMessage{Message: &peerv1.SyncMessage_Chunks{
			Chunks: &peerv1.ChunkList{
				RequestId: req.GetRequestId(),
				Status:    peerv1.FileStatus_FILE_STATUS_UNAVAILABLE,
				Last:      true,
			},
		}})
	}

	for start := 0; ; start += chunkListPage {
		end := min(start+chunkListPage, len(chunks))

		page := peerv1.ChunkList{
			RequestId: req.GetRequestId(),
			Status:    peerv1.FileStatus_FILE_STATUS_OK,
			Last:      end == len(chunks),
		}

		for _, c := range chunks[start:end] {
			page.Chunks = append(page.Chunks, &peerv1.Chunk{
				Offset: c.Offset, Length: c.Length, Hash: c.Hash,
			})
		}

		err := s.send(&peerv1.SyncMessage{
			Message: &peerv1.SyncMessage_Chunks{Chunks: &page},
		})
		if err != nil || page.GetLast() {
			return err
		}
	}
}

func (s *session) serveRanges(req *peerv1.GetRanges) error {
	src, err := s.openSource(req.GetFolderId(), req.GetProject())
	if err != nil && !errors.Is(err, errNoSource) {
		return err
	}

	defer src.Close()

	b := batcher{s: s, id: req.GetRequestId()}
	p := req.GetFile().GetPath()

	f, st, err := src.open(p)
	if err == nil {
		defer func() { _ = f.Close() }()
	}

	// Whatever is at the path is sent: the receiver verifies every chunk
	// against the chunk list, and the whole file against its hash.
	ok := err == nil
	buf := make([]byte, pieceSize)

	var sent int64

	defer func() {
		if src != nil {
			s.e.noteTransfer(src.ref, p, s.peer, true, sent)
		}
	}()

	for i, r := range req.GetRanges() {
		idx := uint32(i)

		if !ok || r.GetOffset() < 0 || r.GetLength() <= 0 ||
			r.GetLength() > maxChunkLength || r.GetOffset()+r.GetLength() > st.Size {
			err := b.add(unavailable(idx))
			if err != nil {
				return err
			}

			continue
		}

		for off := int64(0); off < r.GetLength(); {
			n := min(int64(pieceSize), r.GetLength()-off)

			_, err := f.ReadAt(buf[:n], r.GetOffset()+off)
			if err != nil {
				return b.add(unavailable(idx))
			}

			s.e.stats.BytesSent.Add(n)
			sent += n

			err = b.add(&peerv1.FileData{
				Index:  idx,
				Status: peerv1.FileStatus_FILE_STATUS_OK,
				Offset: off,
				Data:   bytes.Clone(buf[:n]),
				Last:   off+n == r.GetLength(),
			})
			if err != nil {
				return err
			}

			off += n
		}
	}

	return b.flush(true)
}

// --- Fetching --------------------------------------------------------

// fetch implements fetcher: it gets the content of items from the peer
// into temporary files, verified against the hash each was announced
// with.
func (s *session) fetch(ctx context.Context, ref projectRef, dirs *folderDirs, items []*fetchItem) error {
	var small []*fetchItem

	for _, it := range items {
		if it.Entry.Size < s.e.opts.SmallFileLimit {
			small = append(small, it)
		}
	}

	if len(small) > 0 {
		err := s.fetchSmall(ctx, ref, dirs, small)
		if err != nil {
			return err
		}
	}

	for _, it := range items {
		if it.Entry.Size < s.e.opts.SmallFileLimit {
			continue
		}

		err := s.fetchLarge(ctx, ref, dirs, it)
		if err != nil {
			return err
		}
	}

	return nil
}

// receiving is a file that is being written as its pieces arrive.
type receiving struct {
	item    *fetchItem
	f       *os.File
	h       *blake3.Hasher
	written int64
}

func (s *session) fetchSmall(ctx context.Context, ref projectRef, dirs *folderDirs, items []*fetchItem) error {
	id, ch, end := s.request()
	defer end()

	req := peerv1.GetFiles{
		RequestId: id,
		FolderId:  ref.Folder.FolderID,
		Project:   ref.Project.Name,
	}

	for _, it := range items {
		req.Files = append(req.Files, &peerv1.FileRef{Path: it.Entry.Path, Hash: it.Entry.Hash})
	}

	err := s.send(&peerv1.SyncMessage{Message: &peerv1.SyncMessage_GetFiles{GetFiles: &req}})
	if err != nil {
		return err
	}

	complete := make([]bool, len(items))

	var cur *receiving

	abandon := func() {
		if cur != nil {
			_ = cur.f.Close()
			_ = dirs.tmp.Remove(cur.item.TmpName)
			cur = nil
		}
	}

	defer abandon()

	for {
		m, err := s.await(ctx, ch)
		if err != nil {
			return err
		}

		fb := m.GetFileBatch()
		if fb == nil {
			return errors.New("peer answered a file request with something else")
		}

		for _, fd := range fb.GetFiles() {
			i := int(fd.GetIndex())
			if i >= len(items) || complete[i] {
				return errors.New("peer sent data for a file that was not asked for")
			}

			it := items[i]

			if fd.GetStatus() != peerv1.FileStatus_FILE_STATUS_OK {
				if cur != nil && cur.item == it {
					abandon()
				}

				it.Unavailable = true
				complete[i] = true

				continue
			}

			if cur == nil || cur.item != it {
				if cur != nil || fd.GetOffset() != 0 {
					return errors.New("peer sent file data out of order")
				}

				f, err := openTmpFile(dirs, it.TmpName, it.Entry.Exec)
				if err != nil {
					return err
				}

				cur = &receiving{item: it, f: f, h: blake3.New(hashSize, nil)}
			}

			if fd.GetOffset() != cur.written ||
				cur.written+int64(len(fd.GetData())) > it.Entry.Size {
				return errors.New("peer sent file data that does not fit the file")
			}

			_, err := cur.f.Write(fd.GetData())
			if err != nil {
				return fmt.Errorf("write temporary file: %w", err)
			}

			_, _ = cur.h.Write(fd.GetData())
			cur.written += int64(len(fd.GetData()))

			if !fd.GetLast() {
				continue
			}

			complete[i] = true

			err = s.finishReceived(dirs, cur)
			if err == nil && !cur.item.Unavailable {
				s.e.noteTransfer(ref, cur.item.Entry.Path, s.peer, false, cur.written)
			}

			cur = nil

			if err != nil {
				return err
			}
		}

		if fb.GetDone() {
			break
		}
	}

	for i, it := range items {
		if !complete[i] {
			it.Unavailable = true
		}
	}

	return nil
}

// finishReceived verifies a received file against its announced hash,
// before it can go into place.
func (s *session) finishReceived(dirs *folderDirs, r *receiving) error {
	it := r.item

	// On macOS the batch's barrier flushes only the drive, so the file's own
	// data goes out first; elsewhere this does nothing (treefs.SyncFile).
	err := treefs.SyncFile(r.f)
	if err != nil {
		_ = r.f.Close()

		return fmt.Errorf("write out temporary file: %w", err)
	}

	err = r.f.Close()
	if err != nil {
		return fmt.Errorf("close temporary file: %w", err)
	}

	if r.written != it.Entry.Size || !bytes.Equal(r.h.Sum(nil), it.Entry.Hash) {
		s.e.log.Warn("peer sent content that does not match its hash",
			"peer", s.peer, "path", it.Entry.Path)

		it.Unavailable = true

		return dirs.tmp.Remove(it.TmpName) //nolint:wrapcheck // a path error already
	}

	s.e.stats.FilesReceived.Add(1)
	s.e.stats.BytesReceived.Add(r.written)

	return dirs.tmp.SetMtime(it.TmpName, it.Entry.MtimeNS) //nolint:wrapcheck // a path error already
}

// requestChunkList asks the peer for the chunks of a large file, and
// checks that they tile the file exactly.
func (s *session) requestChunkList(ctx context.Context, ref projectRef, e Entry) ([]Chunk, bool, error) {
	id, ch, end := s.request()
	defer end()

	err := s.send(&peerv1.SyncMessage{Message: &peerv1.SyncMessage_GetChunkList{
		GetChunkList: &peerv1.GetChunkList{
			RequestId: id,
			FolderId:  ref.Folder.FolderID,
			Project:   ref.Project.Name,
			File:      &peerv1.FileRef{Path: e.Path, Hash: e.Hash},
		},
	}})
	if err != nil {
		return nil, false, err
	}

	var (
		chunks []Chunk
		offset int64
	)

	for {
		m, err := s.await(ctx, ch)
		if err != nil {
			return nil, false, err
		}

		cl := m.GetChunks()
		if cl == nil {
			return nil, false, errors.New("peer answered a chunk list request with something else")
		}

		if cl.GetStatus() != peerv1.FileStatus_FILE_STATUS_OK {
			return nil, false, nil
		}

		for _, c := range cl.GetChunks() {
			if c.GetOffset() != offset || c.GetLength() <= 0 ||
				c.GetLength() > maxChunkLength || len(c.GetHash()) != hashSize {
				return nil, false, errors.New("peer sent a malformed chunk list")
			}

			chunks = append(chunks, Chunk{Offset: offset, Length: c.GetLength(), Hash: c.GetHash()})
			offset += c.GetLength()

			if offset > e.Size {
				return nil, false, errors.New("peer sent a chunk list longer than the file")
			}
		}

		if cl.GetLast() {
			break
		}
	}

	if offset != e.Size {
		return nil, false, errors.New("peer sent a chunk list that does not cover the file")
	}

	return chunks, true, nil
}

// fetchLarge gets a large file chunk by chunk into a temporary file named
// after its content hash. Chunks already there from an interrupted
// transfer are kept, chunks the old local version of the file has are
// copied from it, and only the rest is asked for.
func (s *session) fetchLarge(ctx context.Context, ref projectRef, dirs *folderDirs, it *fetchItem) error {
	e := it.Entry
	partial := partialPrefix + hex.EncodeToString(e.Hash)

	chunks, ok, err := s.requestChunkList(ctx, ref, e)
	if err != nil {
		return err
	}

	if !ok {
		it.Unavailable = true

		return nil
	}

	f, err := dirs.tmp.OpenReadWrite(partial, 0o644)
	if err != nil {
		return err //nolint:wrapcheck // a path error already
	}

	defer func() { _ = f.Close() }()

	st, err := treefs.FileStat(f)
	if err != nil {
		return err //nolint:wrapcheck // a path error already
	}

	resumed := st.Size > 0

	err = f.Truncate(e.Size)
	if err != nil {
		return fmt.Errorf("size temporary file: %w", err)
	}

	have := make([]bool, len(chunks))
	buf := make([]byte, 0, 4<<20)

	if resumed {
		for i, c := range chunks {
			buf = grow(buf, c.Length)

			_, err := f.ReadAt(buf, c.Offset)
			if err == nil && chunkMatches(buf, c) {
				have[i] = true

				s.e.stats.BytesResumed.Add(c.Length)
			}
		}
	}

	err = s.reuseLocal(ctx, ref, dirs, it, f, chunks, have)
	if err != nil {
		return err
	}

	// What is still missing is what crosses the wire.
	var need int64

	for i, c := range chunks {
		if !have[i] {
			need += c.Length
		}
	}

	ok, err = s.fetchRanges(ctx, ref, e, f, chunks, have)
	if err != nil {
		return err
	}

	if ok {
		_, err = f.Seek(0, io.SeekStart)
		if err != nil {
			return fmt.Errorf("rewind temporary file: %w", err)
		}

		// The whole file, once more, before it can go into place.
		sum, n, err := hashFile(f)
		if err != nil {
			return err
		}

		ok = n == e.Size && bytes.Equal(sum, e.Hash)
	}

	if !ok {
		it.Unavailable = true

		return dirs.tmp.Remove(partial) //nolint:wrapcheck // a path error already
	}

	err = f.Chmod(withExec(0o644, e.Exec))
	if err != nil {
		return fmt.Errorf("set mode of temporary file: %w", err)
	}

	err = treefs.SyncFile(f)
	if err != nil {
		return fmt.Errorf("write out temporary file: %w", err)
	}

	err = treefs.Rename(dirs.tmp, partial, dirs.tmp, it.TmpName)
	if err != nil {
		return err //nolint:wrapcheck // a link error already
	}

	s.e.stats.FilesReceived.Add(1)
	s.e.noteTransfer(ref, e.Path, s.peer, false, need)

	return dirs.tmp.SetMtime(it.TmpName, e.MtimeNS) //nolint:wrapcheck // a path error already
}

func grow(buf []byte, n int64) []byte {
	if int64(cap(buf)) < n {
		return make([]byte, n)
	}

	return buf[:n]
}

func chunkMatches(data []byte, c Chunk) bool {
	sum := blake3.Sum256(data)

	return bytes.Equal(sum[:], c.Hash)
}

// reuseLocal copies the chunks that the old local version of the file
// already has. The local file is cut the same way the peer cut its
// version, so chunks around an edit line up again.
func (s *session) reuseLocal(
	ctx context.Context, ref projectRef, dirs *folderDirs, it *fetchItem,
	f *os.File, chunks []Chunk, have []bool,
) error {
	if it.Local == nil || it.Local.Size < s.e.opts.SmallFileLimit/4 {
		return nil
	}

	proj, err := dirs.parent.OpenDir(ref.Project.Name, false)
	if err != nil {
		return nil //nolint:nilerr // nothing to reuse
	}

	defer func() { _ = proj.Close() }()

	dirPath, base := path.Split(it.Local.Path)

	dir, err := proj.OpenDir(strings.TrimSuffix(dirPath, "/"), false)
	if err != nil {
		return nil //nolint:nilerr // nothing to reuse
	}

	defer func() { _ = dir.Close() }()

	old, err := dir.OpenFile(base)
	if err != nil {
		return nil //nolint:nilerr // nothing to reuse
	}

	defer func() { _ = old.Close() }()

	local, err := s.e.st.chunks(ctx, it.Local.Hash)
	if err != nil {
		return err
	}

	if len(local) == 0 {
		var sum []byte

		local, sum, err = ChunkList(old, s.e.opts.Chunking)
		if err != nil {
			return nil //nolint:nilerr // nothing to reuse
		}

		if bytes.Equal(sum, it.Local.Hash) {
			err := s.e.st.putChunks(ctx, sum, local)
			if err != nil {
				return err
			}
		}
	}

	byHash := make(map[string]Chunk, len(local))
	for _, c := range local {
		byHash[string(c.Hash)] = c
	}

	var buf []byte

	for i, c := range chunks {
		src, ok := byHash[string(c.Hash)]
		if have[i] || !ok || src.Length != c.Length {
			continue
		}

		buf = grow(buf, c.Length)

		// Verified as it is copied: the local file may have changed
		// since its chunks were listed.
		_, err := old.ReadAt(buf, src.Offset)
		if err != nil || !chunkMatches(buf, c) {
			continue
		}

		_, err = f.WriteAt(buf, c.Offset)
		if err != nil {
			return fmt.Errorf("write temporary file: %w", err)
		}

		have[i] = true

		s.e.stats.BytesReused.Add(c.Length)
	}

	return nil
}

// fetchRanges asks the peer for the chunks that are still missing, and
// writes each one once its hash has been verified. It reports false when
// the peer no longer has the content.
func (s *session) fetchRanges(
	ctx context.Context, ref projectRef, e Entry, f *os.File, chunks []Chunk, have []bool,
) (bool, error) {
	var (
		group []int
		size  int64
	)

	flush := func() (bool, error) {
		if len(group) == 0 {
			return true, nil
		}

		ok, err := s.fetchRangeGroup(ctx, ref, e, f, chunks, group)
		group, size = group[:0], 0

		return ok, err
	}

	for i, c := range chunks {
		if have[i] {
			continue
		}

		group = append(group, i)
		size += c.Length

		if size >= rangeRequestBytes || len(group) >= 256 {
			ok, err := flush()
			if err != nil || !ok {
				return ok, err
			}
		}
	}

	return flush()
}

func (s *session) fetchRangeGroup(
	ctx context.Context, ref projectRef, e Entry, f *os.File, chunks []Chunk, group []int,
) (bool, error) {
	id, ch, end := s.request()
	defer end()

	req := peerv1.GetRanges{
		RequestId: id,
		FolderId:  ref.Folder.FolderID,
		Project:   ref.Project.Name,
		File:      &peerv1.FileRef{Path: e.Path, Hash: e.Hash},
	}

	for _, i := range group {
		req.Ranges = append(req.Ranges, &peerv1.Range{
			Offset: chunks[i].Offset, Length: chunks[i].Length,
		})
	}

	err := s.send(&peerv1.SyncMessage{Message: &peerv1.SyncMessage_GetRanges{GetRanges: &req}})
	if err != nil {
		return false, err
	}

	var (
		buf     []byte
		current = -1
		got     int
		ok      = true
	)

	for {
		m, err := s.await(ctx, ch)
		if err != nil {
			return false, err
		}

		fb := m.GetFileBatch()
		if fb == nil {
			return false, errors.New("peer answered a range request with something else")
		}

		for _, fd := range fb.GetFiles() {
			i := int(fd.GetIndex())
			if i >= len(group) {
				return false, errors.New("peer sent a range that was not asked for")
			}

			if fd.GetStatus() != peerv1.FileStatus_FILE_STATUS_OK {
				ok = false

				continue
			}

			c := chunks[group[i]]

			if i != current {
				current = i
				buf = buf[:0]
			}

			if fd.GetOffset() != int64(len(buf)) ||
				int64(len(buf)+len(fd.GetData())) > c.Length {
				return false, errors.New("peer sent range data that does not fit the range")
			}

			buf = append(buf, fd.GetData()...)

			if !fd.GetLast() {
				continue
			}

			if int64(len(buf)) != c.Length || !chunkMatches(buf, c) {
				ok = false

				continue
			}

			_, err := f.WriteAt(buf, c.Offset)
			if err != nil {
				return false, fmt.Errorf("write temporary file: %w", err)
			}

			got++

			s.e.stats.BytesReceived.Add(c.Length)
		}

		if fb.GetDone() {
			break
		}
	}

	return ok && got == len(group), nil
}
