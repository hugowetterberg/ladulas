-- The sequence number entries are stamped with. It lives in a row of its
-- own, rather than being derived from max(entry.seq), so that a number is
-- never handed out twice: an untracked or released entry takes its row,
-- and its sequence number, out of the entry table.
--
-- A machine's sequence numbers are also its counters in version vectors,
-- so they must not start over when the state database is lost or
-- restored from a backup while the machine keeps its identity. The
-- sequence therefore starts at the time in microseconds, and the sync
-- engine moves it up to the time again at every start.
CREATE TABLE index_seq(
       id INTEGER PRIMARY KEY CHECK(id = 1),
       seq INTEGER NOT NULL
) STRICT;

INSERT INTO index_seq(id, seq)
SELECT 1, max(coalesce((SELECT max(seq) FROM entry), 0),
              CAST(unixepoch('subsec') * 1000000 AS INTEGER));

-- Tombstones by sequence number, for releasing the ones every peer has
-- made durable without walking a project's live entries.
CREATE INDEX entry_tombstone ON entry(project, seq) WHERE deleted = 1;

-- The replicated version of an entry: its version vector (a JSON object,
-- peer ID to counter) and the peer that made the version. seq is the
-- entry's sequence number the version belongs to; an entry whose seq has
-- moved on was changed locally and has not been stamped yet.
CREATE TABLE entry_version(
       project INTEGER NOT NULL REFERENCES project(id) ON DELETE CASCADE,
       path TEXT NOT NULL,
       version TEXT NOT NULL,
       modified_by TEXT NOT NULL,
       seq INTEGER NOT NULL,
       PRIMARY KEY(project, path)
) STRICT;

-- An intent row is committed, durably, before a peer's version of a path
-- is moved into the tree, and removed in the transaction that commits the
-- path's index row, after syncfs. While it exists, a mismatch between the
-- tree and the index at that path is the apply's doing, never a local
-- edit. State 'refetch' is set by crash recovery when what is on disk is
-- neither the old nor the new content.
CREATE TABLE intent(
       project INTEGER NOT NULL REFERENCES project(id) ON DELETE CASCADE,
       path TEXT NOT NULL,
       kind TEXT NOT NULL CHECK(kind IN ('file', 'dir', 'symlink')),
       deleted INTEGER NOT NULL CHECK(deleted IN (0, 1)),
       hash BLOB,
       target TEXT NOT NULL DEFAULT '',
       exec INTEGER NOT NULL DEFAULT 0,
       size INTEGER NOT NULL DEFAULT 0,
       mtime_ns INTEGER NOT NULL DEFAULT 0,
       version TEXT NOT NULL,
       modified_by TEXT NOT NULL,
       -- Name in <parent>/.psync/tmp of the file that is swapped into
       -- place; after the swap it holds what was displaced.
       tmp_name TEXT NOT NULL DEFAULT '',
       -- The peer the version came from.
       peer TEXT NOT NULL,
       state TEXT NOT NULL DEFAULT 'pending'
             CHECK(state IN ('pending', 'refetch')),
       created_ns INTEGER NOT NULL,
       PRIMARY KEY(project, path)
) STRICT;

-- Where this machine and a peer are with each other's index of a project.
-- recv_*: the peer's index this machine has made durable. ack_*: how far
-- the peer has applied, and made durable, this machine's index. Forgetting
-- a peer removes its rows, which releases the tombstones waiting on it.
CREATE TABLE peer_project(
       peer TEXT NOT NULL REFERENCES peer(id) ON DELETE CASCADE,
       project INTEGER NOT NULL REFERENCES project(id) ON DELETE CASCADE,
       recv_index_id TEXT NOT NULL DEFAULT '',
       recv_seq INTEGER NOT NULL DEFAULT 0,
       ack_applied INTEGER NOT NULL DEFAULT 0,
       ack_durable INTEGER NOT NULL DEFAULT 0,
       PRIMARY KEY(peer, project)
) STRICT;

-- Projects this machine opted out of. trash_id is the trash item holding
-- the local copy, while it lasts.
CREATE TABLE project_optout(
       project INTEGER PRIMARY KEY REFERENCES project(id) ON DELETE CASCADE,
       trash_id TEXT NOT NULL DEFAULT '',
       opted_out_ns INTEGER NOT NULL
) STRICT;

-- Old local versions that a peer deleted or overwrote, kept in
-- <parent>/.psync/trash/<id> for 30 days.
CREATE TABLE trash(
       id TEXT PRIMARY KEY,
       folder INTEGER NOT NULL REFERENCES parent_folder(id) ON DELETE CASCADE,
       project TEXT NOT NULL,
       -- Path within the project; empty for a whole project.
       path TEXT NOT NULL,
       kind TEXT NOT NULL,
       hash BLOB,
       size INTEGER NOT NULL DEFAULT 0,
       reason TEXT NOT NULL,
       -- The peer whose change put it here; empty for a local action.
       peer TEXT NOT NULL DEFAULT '',
       trashed_ns INTEGER NOT NULL
) STRICT;

CREATE INDEX trash_age ON trash(trashed_ns);

-- Conflicts. A loser that had content on this machine is kept in
-- <parent>/.psync/conflicts/<id> (stored = 1). A delete that lost to an
-- edit has nothing to keep and is recorded as resolved.
CREATE TABLE conflict(
       id TEXT PRIMARY KEY,
       folder INTEGER NOT NULL REFERENCES parent_folder(id) ON DELETE CASCADE,
       project TEXT NOT NULL,
       path TEXT NOT NULL,
       kind TEXT NOT NULL,
       reason TEXT NOT NULL,
       stored INTEGER NOT NULL DEFAULT 0 CHECK(stored IN (0, 1)),
       loser_hash BLOB,
       loser_mtime_ns INTEGER NOT NULL DEFAULT 0,
       loser_peer TEXT NOT NULL DEFAULT '',
       winner_peer TEXT NOT NULL DEFAULT '',
       resolved INTEGER NOT NULL DEFAULT 0 CHECK(resolved IN (0, 1)),
       created_ns INTEGER NOT NULL,
       resolved_ns INTEGER
) STRICT;

CREATE INDEX conflict_open ON conflict(resolved, created_ns);

-- The chunk index: the content-defined chunks of large files, by the
-- file's content hash.
CREATE TABLE file_chunk(
       file_hash BLOB NOT NULL,
       idx INTEGER NOT NULL,
       offset INTEGER NOT NULL,
       length INTEGER NOT NULL,
       hash BLOB NOT NULL,
       PRIMARY KEY(file_hash, idx)
) STRICT, WITHOUT ROWID;
