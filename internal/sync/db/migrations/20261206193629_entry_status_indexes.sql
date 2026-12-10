-- A project's entries by sequence number. It answers how far a peer has
-- to get to be in sync with a project, max(seq), with one seek, and finds
-- a project's changes after a watermark without walking all of its
-- entries, which is what stamping local changes and announcing them to a
-- peer do.
CREATE INDEX entry_project_seq ON entry(project, seq);

-- Live files by size, for finding the large files that wait for an
-- approval without reading every entry.
CREATE INDEX entry_large_file ON entry(size) WHERE kind = 'file' AND deleted = 0;
