-- .git is a reserved project name since 2026-12-13 (pathsafe): a parent
-- folder that is itself a git repository had its .git synced as a project,
-- with objects, refs and lock files as plain files. Its rows go; the
-- directory on disk is the repository's and is left alone. Every table that
-- refers to a project cascades. Only the exact name: pathsafe refuses every
-- other case and normalisation variant of .git as a path component, so no
-- such project was ever registered.
DELETE FROM project WHERE name = '.git';
