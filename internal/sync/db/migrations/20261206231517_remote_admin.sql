-- Peers this machine accepts remote admin calls from. Forgetting a peer
-- drops its grant with the peer row.
CREATE TABLE admin_grant(
       peer_id TEXT PRIMARY KEY REFERENCES peer(id) ON DELETE CASCADE,
       granted_at INTEGER NOT NULL
) STRICT;

-- Remote admin calls peers made on this machine. An entry is written when
-- the call starts and completed when it ends; seq changes at both, so
-- that a watcher sees both. Entries outlive the peer they name. Times are
-- Unix nanoseconds.
CREATE TABLE admin_audit(
       id INTEGER PRIMARY KEY,
       seq INTEGER NOT NULL,
       started_ns INTEGER NOT NULL,
       finished_ns INTEGER,
       peer_id TEXT NOT NULL,
       peer_name TEXT NOT NULL DEFAULT '',
       procedure TEXT NOT NULL,
       request TEXT NOT NULL DEFAULT '',
       -- 'ok', a Connect error code, or '' while in progress.
       code TEXT NOT NULL DEFAULT '',
       error TEXT NOT NULL DEFAULT ''
) STRICT;

CREATE UNIQUE INDEX admin_audit_seq ON admin_audit(seq);
