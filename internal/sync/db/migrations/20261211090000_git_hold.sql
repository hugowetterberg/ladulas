-- Updates from an agent machine to a repository's .git/hooks, .git/config
-- or .git/info, received and not applied (decision BJ). One row per path:
-- a newer update replaces a pending one, and generation counts the
-- replacements so that an answer about an older one is not applied to it.
-- The tree and the index keep the version this machine had until somebody
-- approves; approving writes content into the tree as a local change.
CREATE TABLE git_hold(
       project INTEGER NOT NULL REFERENCES project(id) ON DELETE CASCADE,
       path TEXT NOT NULL,
       -- The agent machine the update came from.
       peer TEXT NOT NULL,
       kind TEXT NOT NULL CHECK(kind IN ('file', 'dir', 'symlink')),
       deleted INTEGER NOT NULL DEFAULT 0 CHECK(deleted IN (0, 1)),
       exec INTEGER NOT NULL DEFAULT 0 CHECK(exec IN (0, 1)),
       -- The file's content, or a symlink's target; these files are small.
       content BLOB,
       received_ns INTEGER NOT NULL,
       generation INTEGER NOT NULL DEFAULT 1,
       -- pending: not yet asked about; asked: a card is up; declined: a
       -- person said no; unanswered: nobody did, and it is asked again
       -- when the daemon starts.
       state TEXT NOT NULL DEFAULT 'pending'
             CHECK(state IN ('pending', 'asked', 'declined', 'unanswered')),
       decided_ns INTEGER,
       reason TEXT NOT NULL DEFAULT '',
       PRIMARY KEY(project, path)
) STRICT;
