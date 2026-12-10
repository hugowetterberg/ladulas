-- A project's chat (decision BK): the messages this machine wrote in a
-- project's room and those its members delivered. A room is the project,
-- by its parent folder's shared ID and its name, not a row of project: a
-- message may arrive for a project this machine has not scanned yet, and
-- outlives the project's row.
CREATE TABLE chat_message(
       -- This machine's order of arrival, which readers page by.
       id INTEGER PRIMARY KEY,
       folder_id TEXT NOT NULL,
       project TEXT NOT NULL,
       -- The machine that wrote it, as ladulasd identified it.
       author TEXT NOT NULL,
       author_name TEXT NOT NULL,
       -- The author's own count of its messages in the room, from 1.
       seq INTEGER NOT NULL,
       body TEXT NOT NULL,
       sent_ns INTEGER NOT NULL,
       received_ns INTEGER NOT NULL,
       UNIQUE(folder_id, project, author, seq)
) STRICT;

-- How far each member has this machine's own messages in a room, so that a
-- member that was away is sent what it missed.
CREATE TABLE chat_delivered(
       folder_id TEXT NOT NULL,
       project TEXT NOT NULL,
       peer TEXT NOT NULL,
       seq INTEGER NOT NULL,
       PRIMARY KEY(folder_id, project, peer)
) STRICT;

-- This machine's read position in a room, for `ladulas chat monitor`.
CREATE TABLE chat_cursor(
       folder_id TEXT NOT NULL,
       project TEXT NOT NULL,
       last_read INTEGER NOT NULL,
       PRIMARY KEY(folder_id, project)
) STRICT;
