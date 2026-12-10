-- What file sync moved, file by file, for the desktop app's activity
-- chart: the bytes that crossed the wire for a file in either direction
-- (not its size: a large file of which a few chunks changed moves only
-- those), the peer at the other end, and when. A row is written for each
-- file a batch moved, every few seconds; transfers of one file in one
-- direction to one peer within a batch are added up into one row. Rows
-- are pruned after two days.
CREATE TABLE sync_transfer(
       id INTEGER PRIMARY KEY,
       project INTEGER NOT NULL REFERENCES project(id) ON DELETE CASCADE,
       path TEXT NOT NULL,
       direction TEXT NOT NULL CHECK(direction IN ('in', 'out')),
       peer TEXT NOT NULL,
       bytes INTEGER NOT NULL,
       at_ns INTEGER NOT NULL
) STRICT;

-- The chart reads the last hour or day of rows, and pruning drops the
-- oldest: both by time.
CREATE INDEX sync_transfer_at ON sync_transfer(at_ns);
