-- Peers this machine knows: pending pairing requests, peers it approved,
-- and peers that approved it in turn. The ID is the fingerprint of the
-- peer's certificate key. Times are Unix nanoseconds.
CREATE TABLE peer(
       id TEXT PRIMARY KEY,
       -- Name the peer announced, for display only.
       name TEXT NOT NULL DEFAULT '',
       -- This machine approved the peer: by adding its address, or by
       -- accepting its pairing request. 0 is a pending request.
       approved INTEGER NOT NULL DEFAULT 0 CHECK (approved IN (0, 1)),
       -- The peer approved this machine, as far as this machine knows.
       approved_by_peer INTEGER NOT NULL DEFAULT 0
                        CHECK (approved_by_peer IN (0, 1)),
       requested_at INTEGER NOT NULL,
       approved_at INTEGER,
       last_seen INTEGER,
       -- The address that last worked when this machine connected.
       last_address TEXT NOT NULL DEFAULT '',
       last_error TEXT NOT NULL DEFAULT '',
       -- Protocol range the peer announced, and the version negotiated
       -- with it; 0 when unknown or when the ranges don't overlap.
       protocol_min INTEGER NOT NULL DEFAULT 0,
       protocol_max INTEGER NOT NULL DEFAULT 0,
       protocol_version INTEGER NOT NULL DEFAULT 0
) STRICT;

-- Addresses (host:port) a peer can be reached on. source says where an
-- address came from: added by the user, announced by the peer, observed as
-- the source of the peer's connection, or a hint sent with a pairing
-- request.
CREATE TABLE peer_address(
       peer_id TEXT NOT NULL REFERENCES peer(id) ON DELETE CASCADE,
       address TEXT NOT NULL,
       source TEXT NOT NULL
              CHECK (source IN ('added', 'announced', 'observed', 'hint')),
       PRIMARY KEY (peer_id, address)
) STRICT;
