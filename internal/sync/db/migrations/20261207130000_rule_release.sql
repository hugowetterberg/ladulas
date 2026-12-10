-- When a peer acknowledges this machine's rules, it also says how far its
-- own rules had got (ack_peer_index_id, ack_peer_seq): rows it had merged
-- from this machine and was still to send back. A tombstone is released
-- only once this machine has received the peer's rows that far, or an
-- older version of the rule still on its way would come back as a rule
-- this machine never had. release_seq is the highest acknowledgement for
-- which that holds. A peer that does not report its own position sends 0,
-- and its acknowledgement counts at once, as before.
ALTER TABLE rule_peer ADD COLUMN ack_peer_index_id TEXT NOT NULL DEFAULT '';
ALTER TABLE rule_peer ADD COLUMN ack_peer_seq INTEGER NOT NULL DEFAULT 0;
ALTER TABLE rule_peer ADD COLUMN release_seq INTEGER NOT NULL DEFAULT 0;
UPDATE rule_peer SET release_seq = ack_seq;
