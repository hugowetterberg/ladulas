-- A parent folder this machine has scanned completely at least once. Only
-- such a folder takes part in sync: until its first scan is done, the
-- index does not yet describe what is on disk, and a peer's files would be
-- fetched and swapped over identical local ones instead of being merged
-- by hash.
CREATE TABLE folder_first_scan(
       folder INTEGER PRIMARY KEY REFERENCES parent_folder(id) ON DELETE CASCADE,
       -- When the first complete scan finished, in Unix nanoseconds.
       scanned_ns INTEGER NOT NULL
) STRICT;

-- Folders registered before this migration have been syncing already.
INSERT INTO folder_first_scan(folder, scanned_ns)
       SELECT id, unixepoch() * 1000000000 FROM parent_folder;
