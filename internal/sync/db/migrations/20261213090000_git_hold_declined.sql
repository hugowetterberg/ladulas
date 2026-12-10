-- This machine's updates to a project's git configuration that a trusted
-- machine held and declined (decision BJ), as that machine reported it, so
-- that the two copies are visibly different rather than silently so. A
-- later report that the update was applied after all removes the row. A
-- project is named by its parent folder's shared ID and its name, as
-- chat's rooms are, since the report may outlive the project's row.
CREATE TABLE git_hold_declined(
       folder_id TEXT NOT NULL,
       project TEXT NOT NULL,
       path TEXT NOT NULL,
       -- The trusted machine that declined it, as ladulasd identified it,
       -- and its name in this machine's pairing record.
       peer TEXT NOT NULL,
       peer_name TEXT NOT NULL,
       reason TEXT NOT NULL DEFAULT '',
       declined_ns INTEGER NOT NULL,
       PRIMARY KEY(folder_id, project, path, peer)
) STRICT;
