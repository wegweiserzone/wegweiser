-- Settings that belong to this machine rather than to the zones: today the
-- certificate the API serves and its private key. Node-local, so no log
-- snapshot carries them and restoring one does not replace them; a key shared
-- through the log would sit on every member. Why:
-- docs/decisions/d55-the-api-speaks-tls.md.
--
-- Values are opaque bytes the caller encodes, unlike the replicated settings
-- table, which holds JSON.
CREATE TABLE node_settings (
    key        TEXT    PRIMARY KEY,
    value      BLOB    NOT NULL,
    updated_at INTEGER NOT NULL
);
