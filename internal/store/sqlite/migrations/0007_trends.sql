-- What this machine measured, folded into rounds of fixed size: a slot per
-- interval, taken over by the interval that falls into it next, so the table
-- never holds more rows than its rounds have slots. Node-local like
-- node_settings, so no log snapshot carries it and restoring one does not
-- replace it. Why: docs/decisions/d59-a-server-keeps-its-own-trends.md.
--
-- at is the start of the interval in Unix milliseconds. A reader compares it
-- with the slot's place in time, so a row left behind by a clock that jumped
-- reads as nothing rather than as the wrong interval.
CREATE TABLE trends (
    tier INTEGER NOT NULL,
    slot INTEGER NOT NULL,
    at   INTEGER NOT NULL,
    data BLOB    NOT NULL,
    PRIMARY KEY (tier, slot)
) WITHOUT ROWID;
