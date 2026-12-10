-- Git-aware sync. For every ref of a repository, the value this machine
-- and a peer last agreed on: the base of the three-way merge that tells a
-- ref the peer moved from one this machine moved. repo is the path of the
-- .git directory within the project. A stash entry is a row named
-- "stash@<object ID>". Forgetting a peer removes its rows.
CREATE TABLE git_ref_base(
       peer TEXT NOT NULL REFERENCES peer(id) ON DELETE CASCADE,
       project INTEGER NOT NULL REFERENCES project(id) ON DELETE CASCADE,
       repo TEXT NOT NULL,
       name TEXT NOT NULL,
       value TEXT NOT NULL,
       PRIMARY KEY(peer, project, repo, name)
) STRICT, WITHOUT ROWID;

-- Repositories whose index has to be rebuilt from HEAD: a peer's update
-- moved the checked-out branch. The row is written before the ref moves
-- and removed once the index is rebuilt, so a crash in between is caught
-- up with at the next start.
CREATE TABLE git_index_pending(
       project INTEGER NOT NULL REFERENCES project(id) ON DELETE CASCADE,
       repo TEXT NOT NULL,
       created_ns INTEGER NOT NULL,
       PRIMARY KEY(project, repo)
) STRICT, WITHOUT ROWID;
