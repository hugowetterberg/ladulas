-- The time to reconcile both ways: 'out' rows time this machine's changes
-- to a peer, measured here; 'in' rows time a peer's changes to this
-- machine, as the peer measured and reported them. A row stands for the
-- changes one acknowledgement covered in one project: latency_ns is their
-- mean and changes how many there were. peer is the other machine.
ALTER TABLE reconcile_sample ADD COLUMN direction TEXT NOT NULL DEFAULT 'out'
      CHECK(direction IN ('in', 'out'));
ALTER TABLE reconcile_sample ADD COLUMN peer TEXT NOT NULL DEFAULT '';
ALTER TABLE reconcile_sample ADD COLUMN changes INTEGER NOT NULL DEFAULT 1;
