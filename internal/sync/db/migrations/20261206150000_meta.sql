-- Key-value facts about this database itself, such as when it was created.
CREATE TABLE meta(
       key TEXT PRIMARY KEY,
       value TEXT NOT NULL
) STRICT;

INSERT INTO meta(key, value)
VALUES ('created_at', strftime('%Y-%m-%dT%H:%M:%fZ', 'now'));
