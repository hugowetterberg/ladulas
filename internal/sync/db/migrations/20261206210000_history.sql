-- The history of changes applied to a project from peers: what happened
-- to each path, and which peers it came from. changed_by is the peer that
-- made the change, received_from the peer that sent it, which differs when
-- a change travelled through a third machine. Peer IDs are fingerprints;
-- the names are looked up when the history is shown, so a peer that was
-- forgotten still has its changes listed, by ID.
CREATE TABLE change_history(
       id INTEGER PRIMARY KEY,
       project INTEGER NOT NULL REFERENCES project(id) ON DELETE CASCADE,
       path TEXT NOT NULL,
       kind TEXT NOT NULL CHECK(kind IN ('file', 'dir', 'symlink')),
       op TEXT NOT NULL CHECK(op IN ('create', 'modify', 'delete')),
       size INTEGER NOT NULL DEFAULT 0,
       changed_by TEXT NOT NULL,
       received_from TEXT NOT NULL,
       at_ns INTEGER NOT NULL
) STRICT;

CREATE INDEX change_history_path ON change_history(project, path, id);
CREATE INDEX change_history_age ON change_history(at_ns);
