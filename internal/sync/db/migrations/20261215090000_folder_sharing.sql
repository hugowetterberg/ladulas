-- A parent folder joined with "our copy wins": until it has caught up with
-- the machine it seeds from, this machine announces nothing for it and takes
-- every peer's version over its own. The row goes when the seed ends.
CREATE TABLE folder_seed(
       folder INTEGER PRIMARY KEY REFERENCES parent_folder(id) ON DELETE CASCADE,
       -- The machine whose copy wins, by fingerprint.
       from_peer TEXT NOT NULL,
       -- Files no peer has go to the trash when the seed ends.
       mirror INTEGER NOT NULL DEFAULT 0,
       started_ns INTEGER NOT NULL
) STRICT;

-- Invitations to share a parent folder that trusted machines sent this one.
-- A folder is named by its shared ID, since this machine does not have it.
CREATE TABLE folder_invite(
       folder_id TEXT NOT NULL,
       from_peer TEXT NOT NULL,
       label TEXT NOT NULL,
       suggested_path TEXT NOT NULL,
       seed INTEGER NOT NULL DEFAULT 0,
       mirror INTEGER NOT NULL DEFAULT 0,
       received_ns INTEGER NOT NULL,
       PRIMARY KEY(folder_id, from_peer)
) STRICT;

-- Invitations this machine sent, shown as "invited" until the machine joins
-- the folder, declines, or the invitation is withdrawn.
CREATE TABLE folder_invite_sent(
       folder_id TEXT NOT NULL,
       peer TEXT NOT NULL,
       sent_ns INTEGER NOT NULL,
       PRIMARY KEY(folder_id, peer)
) STRICT;
