-- What this machine found wrong in its trends: one row a finding, from the
-- point it started to the point it ended, which is null while it lasts.
-- Node-local like trends, so no log snapshot carries it and restoring one does
-- not replace it. Kept for 400 days and 1000 rows at most. Why:
-- docs/decisions/d60-a-server-says-when-something-is-wrong.md.
--
-- Times are Unix milliseconds. seen is the last time the finding still held,
-- so that one a stop left open can be ended where it was last true.
CREATE TABLE findings (
    id       INTEGER PRIMARY KEY,
    rule     TEXT    NOT NULL,
    signal   TEXT    NOT NULL,
    severity TEXT    NOT NULL,
    summary  TEXT    NOT NULL,
    started  INTEGER NOT NULL,
    seen     INTEGER NOT NULL,
    ended    INTEGER,
    value    REAL    NOT NULL,
    peak     REAL    NOT NULL,
    usual    REAL
);

CREATE INDEX findings_started ON findings (started);
