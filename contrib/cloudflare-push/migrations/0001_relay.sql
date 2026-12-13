-- The relay's whole state (§11): which device an instance id wakes, the
-- key that claimed the id, when each id was last woken, and the APNs
-- provider token every isolate shares.

-- One row per instance id. public_key is the SSH wire format of the key that
-- first claimed the id; a registration signed by any other key is refused.
CREATE TABLE devices (
  instance_id   TEXT PRIMARY KEY,
  -- The PushPlatform enum's name, as the Go relay's file store writes it:
  -- PUSH_PLATFORM_APNS.
  platform      TEXT NOT NULL,
  token         TEXT NOT NULL,
  public_key    BLOB NOT NULL,
  registered_ms INTEGER NOT NULL
) STRICT;

-- The throttle. key is the instance id, with "\0silent" appended for a
-- background wake, as in pkg/relay; last_ms is the last wake-up let through.
CREATE TABLE throttle (
  key     TEXT PRIMARY KEY,
  last_ms INTEGER NOT NULL
) STRICT;

-- At most one row: the provider token in use, and when it was minted.
CREATE TABLE apns_token (
  id        INTEGER PRIMARY KEY CHECK (id = 1),
  token     TEXT NOT NULL,
  minted_ms INTEGER NOT NULL
) STRICT;
