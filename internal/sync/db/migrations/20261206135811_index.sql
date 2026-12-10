-- A parent folder: a directory whose immediate child directories are
-- projects. folder_id is the ID it shares with peers; path is local.
CREATE TABLE parent_folder(
       id INTEGER PRIMARY KEY,
       folder_id TEXT NOT NULL UNIQUE,
       path TEXT NOT NULL UNIQUE,
       created_at TEXT NOT NULL
) STRICT;

-- A project, identified within its parent folder by its name.
CREATE TABLE project(
       id INTEGER PRIMARY KEY,
       folder INTEGER NOT NULL REFERENCES parent_folder(id) ON DELETE CASCADE,
       name TEXT NOT NULL,
       -- When the last scan of the project completed, in Unix nanoseconds.
       scanned_ns INTEGER,
       UNIQUE(folder, name)
) STRICT;

-- The local index: one row per file, directory or symlink in a project,
-- and a tombstone (deleted = 1) for each one that went away.
CREATE TABLE entry(
       project INTEGER NOT NULL REFERENCES project(id) ON DELETE CASCADE,
       -- Slash-separated, relative to the project root, exactly as on disk.
       path TEXT NOT NULL,
       -- The path case-folded and normalised (see pathsafe.FoldKey), so
       -- that paths a macOS peer would merge can be found.
       fold_key TEXT NOT NULL,
       kind TEXT NOT NULL CHECK(kind IN ('file', 'dir', 'symlink')),
       deleted INTEGER NOT NULL DEFAULT 0 CHECK(deleted IN (0, 1)),
       -- Content: the BLAKE3 hash of a file, the target of a symlink, and
       -- whether a file is executable.
       hash BLOB,
       target TEXT,
       exec INTEGER NOT NULL DEFAULT 0 CHECK(exec IN (0, 1)),
       -- The stat the content was recorded with.
       size INTEGER NOT NULL DEFAULT 0,
       mtime_ns INTEGER NOT NULL DEFAULT 0,
       ctime_ns INTEGER NOT NULL DEFAULT 0,
       inode INTEGER NOT NULL DEFAULT 0,
       dev INTEGER NOT NULL DEFAULT 0,
       -- When the stat was recorded, for the racy-timestamp rule.
       indexed_ns INTEGER NOT NULL DEFAULT 0,
       -- Local change sequence number: bumped whenever the content, kind or
       -- existence of the entry changes, never for a stat-only change.
       seq INTEGER NOT NULL,
       PRIMARY KEY(project, path)
) STRICT;

CREATE INDEX entry_fold_key ON entry(project, fold_key);
CREATE INDEX entry_seq ON entry(seq);

-- Ignore and demotion rules in gitignore syntax, in three tiers. The
-- built-in defaults layer lives in the binary, not here.
CREATE TABLE rule(
       id TEXT PRIMARY KEY,
       kind TEXT NOT NULL,
       tier TEXT NOT NULL CHECK(tier IN ('global', 'parent', 'project')),
       -- The shared parent folder ID, for parent and project rules.
       folder_id TEXT,
       -- The project name, for project rules.
       project TEXT,
       -- Order within the tier; later rules win.
       position INTEGER NOT NULL,
       pattern TEXT NOT NULL,
       created_at TEXT NOT NULL,
       CHECK((tier = 'global') = (folder_id IS NULL)),
       CHECK((tier = 'project') = (project IS NOT NULL))
) STRICT;

CREATE INDEX rule_scope ON rule(kind, tier, folder_id, project, position);
