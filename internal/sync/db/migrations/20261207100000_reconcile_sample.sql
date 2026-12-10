-- How long local changes took to be in place on a peer: a row for each
-- file a peer acknowledged, with the time from when psync noticed the
-- change to the acknowledgement. Written with the sync_transfer rows,
-- every few seconds, and pruned with them; the desktop app shows the last
-- hour.
CREATE TABLE reconcile_sample(
       id INTEGER PRIMARY KEY,
       project INTEGER NOT NULL REFERENCES project(id) ON DELETE CASCADE,
       latency_ns INTEGER NOT NULL,
       at_ns INTEGER NOT NULL
) STRICT;

CREATE INDEX reconcile_sample_at ON reconcile_sample(at_ns);
