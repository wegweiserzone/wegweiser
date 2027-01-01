# D70 — The journal says what was served

- Decided: 2027-01-01
- Amends: [D26](d26-outbound-zone-transfer.md)

Every event in the journal carries two marks: whether its record was disabled, and whether this
server had generated it. Every commit says whether its events carry them.

The journal used to hold name, class, type, TTL and data, which is what a record is on the wire. A
record in the database is more than that, and two readers of the journal went wrong for the lack of
it. Disabling a record was recorded as its removal and its addition, so an incremental transfer gave
it back to the secondary that was to lose it. And a rollback took a disabled record for an enabled
one, and a generated PTR for one somebody had written.

**What the readers do with them.** An incremental transfer leaves out the events of disabled records,
because a full one never had them. A rollback puts a record back disabled or enabled, whichever it
was, and does not restore one the server had generated: that one follows from its source
([D21](d21-materialized-managed-records.md)).

**A secondary gets the whole zone once.** D26 says that an incremental transfer is proved, never
guessed, and history without marks proves nothing. So every commit from the serial a secondary
names has to carry them, and the one that led to that serial too. Without that last condition a
secondary that holds a disabled record would keep it: its removal is left out of the transfer like
everything else about it. The price is one full transfer of each zone to each secondary, at the
first change after the upgrade.

**A rollback into history without marks** works as it did. What was removed comes back enabled and
as somebody's own, and the answer counts those records. Refusing would take the whole history of an
installation out of reach over records most zones do not have. Bringing them back disabled would
restore nothing anybody could see.

**Why the commit says it too.** A commit can change a zone's settings and hold no event, and then
there is nothing to carry the marks. And an older member in a cluster writes commits without them
during an upgrade ([D19](d19-journal-as-command-log.md)), so there is no serial from which on all
history has them.

**Accepted.** A secondary that fetched from a member still on the older version, for a record disabled
during the upgrade, keeps it until the next full transfer. The comment of a deleted record is still
not in the journal, so a rollback does not bring it back.
