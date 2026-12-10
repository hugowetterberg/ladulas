-- The activity state of each project: active projects are watched,
-- inactive and dormant ones are resting and scanned on a schedule. Times
-- are Unix nanoseconds. See internal/activity.
CREATE TABLE project_activity(
       project INTEGER PRIMARY KEY REFERENCES project(id) ON DELETE CASCADE,
       state TEXT NOT NULL CHECK(state IN ('active', 'inactive', 'dormant')),
       -- When the project entered its current state.
       state_since_ns INTEGER NOT NULL,
       -- The last activity seen, 0 if none.
       last_activity_ns INTEGER NOT NULL DEFAULT 0,
       -- When a resting project is next scanned.
       next_scan_ns INTEGER NOT NULL DEFAULT 0
) STRICT;
