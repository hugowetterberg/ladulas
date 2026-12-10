-- Rules become replicated rows. A rule carries a version vector, as an
-- entry does: for every peer that has changed it, the counter of its
-- latest change, taken from the shared index_seq. Deleting a rule leaves a
-- tombstone (deleted = 1) until every peer has acknowledged it.
--
-- modified_ns and modified_by are when and by which peer the current
-- version was made; they decide between concurrent versions. seq is the
-- local sequence number of the row's last change, which is what peers
-- follow. A row with seq = 0 predates replication and is stamped by the
-- daemon when it starts.
ALTER TABLE rule ADD COLUMN deleted INTEGER NOT NULL DEFAULT 0
      CHECK(deleted IN (0, 1));
ALTER TABLE rule ADD COLUMN version TEXT NOT NULL DEFAULT '{}';
ALTER TABLE rule ADD COLUMN modified_ns INTEGER NOT NULL DEFAULT 0;
ALTER TABLE rule ADD COLUMN modified_by TEXT NOT NULL DEFAULT '';
ALTER TABLE rule ADD COLUMN seq INTEGER NOT NULL DEFAULT 0;

CREATE INDEX rule_seq ON rule(seq);

-- Every change to a rule or an approval, made here or received from a
-- peer, as snapshots of the rule before and after. A snapshot is a JSON
-- object; before is NULL for a rule that did not exist, after is NULL for
-- a deletion. An undo is a change of its own that names the change it
-- undid.
CREATE TABLE rule_history(
       id INTEGER PRIMARY KEY,
       at_ns INTEGER NOT NULL,
       rule_id TEXT NOT NULL,
       action TEXT NOT NULL CHECK(action IN ('add', 'edit', 'delete', 'undo')),
       -- 'local' for a change made on this machine, 'peer' for one a
       -- peer sent.
       source TEXT NOT NULL CHECK(source IN ('local', 'peer')),
       -- Who made a local change ('cli', 'app', 'mcp'), or the peer a
       -- change came from.
       actor TEXT NOT NULL DEFAULT '',
       -- The peer whose version this is.
       modified_by TEXT NOT NULL DEFAULT '',
       before TEXT,
       after TEXT,
       undoes INTEGER REFERENCES rule_history(id) ON DELETE SET NULL,
       undone_by INTEGER REFERENCES rule_history(id) ON DELETE SET NULL
) STRICT;

CREATE INDEX rule_history_rule ON rule_history(rule_id, id);

-- Where this machine and a peer are with each other's rules. recv_* is
-- the last sequence number of the peer's rules merged here, in the
-- peer's index recv_index_id; ack_* is how far the peer has merged this
-- machine's rules, in this machine's index ack_index_id.
CREATE TABLE rule_peer(
       peer TEXT PRIMARY KEY REFERENCES peer(id) ON DELETE CASCADE,
       recv_index_id TEXT NOT NULL DEFAULT '',
       recv_seq INTEGER NOT NULL DEFAULT 0,
       ack_index_id TEXT NOT NULL DEFAULT '',
       ack_seq INTEGER NOT NULL DEFAULT 0
) STRICT;
