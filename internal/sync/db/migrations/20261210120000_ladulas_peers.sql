-- Peers are Ladulås's paired machines (decision BI): ladulasd lists them,
-- and sync no longer pairs, probes or keeps addresses of its own. trusted is
-- the machine's tier as Ladulås recorded it at pairing: 1 for a trusted
-- machine, 0 for an agent machine, whose updates to a repository's hooks,
-- config and info are held on a trusted machine until somebody approves them.
ALTER TABLE peer ADD COLUMN trusted INTEGER NOT NULL DEFAULT 0
      CHECK (trusted IN (0, 1));

DROP TABLE peer_address;
