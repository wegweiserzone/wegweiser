-- Whether an event's record was disabled, and whether this server had generated
-- it. marked says that a commit's events carry the two; history from before this
-- migration does not, and neither does a commit an older member planned. Why:
-- docs/decisions/d70-the-journal-says-what-was-served.md.
--
-- No CHECK on them: SQLite tests one against every row there is, and the journal
-- keeps them all.
ALTER TABLE journal_commits ADD COLUMN marked INTEGER NOT NULL DEFAULT 0;
ALTER TABLE journal_events ADD COLUMN disabled INTEGER NOT NULL DEFAULT 0;
ALTER TABLE journal_events ADD COLUMN generated INTEGER NOT NULL DEFAULT 0;
