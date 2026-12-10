-- Projects this machine has paused: it keeps its copy and keeps indexing
-- it, but neither sends nor takes changes for it until it is resumed. The
-- peers keep their watermarks for the project, so tombstones wait for it
-- and a resume picks up where the sync stopped.
CREATE TABLE project_pause(
       project INTEGER PRIMARY KEY REFERENCES project(id) ON DELETE CASCADE,
       paused_ns INTEGER NOT NULL
) STRICT;
