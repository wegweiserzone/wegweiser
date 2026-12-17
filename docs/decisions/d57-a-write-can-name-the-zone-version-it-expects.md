# D57 — A write can name the version of the zone it was prepared against

- Decided: 2026-12-17

A write to a zone that exists may carry `If-Match` with the zone's entity tag. If the zone has
moved on since, the write is refused with 412 Precondition Failed and the problem type
`/problems/precondition-failed`, and nothing is written. Without the header a write is made as
it always was. Reading a zone, its records or one record answers with `ETag`, and so does
every write except deleting a zone.

**Why the serial is the version.** Every commit advances a zone's serial by exactly one (D2),
and nothing else sets it, so two reads that saw the same serial saw the same zone. A version
of its own would be a second number to keep in step with the first. The tag is the serial in
double quotes, `"42"`, and that is part of the contract: a client holding a zone from a
listing can build the tag without asking again. It names the zone's version, not the bytes of
a response, which is why there is no `If-None-Match` and no 304.

**Why the whole zone.** Records have no versions of their own, and an edit is made against
what its author saw of the zone, not only against one record. The cost falls on a busy zone:
where a script writes every minute, a save in the interface is refused more often. That is
the right answer, because the person saving did not see the script's change.

**Why a header.** It works on `DELETE`, which has no body. It is the same on all ten routes,
and HTTP libraries already know what it means (RFC 9110 §13.1.1). In the request bodies it
would be ten new fields.

**Only the zone the request names is checked.** A write can reach a reverse zone as a side
effect. That zone's version is not one the client read, and refusing over it would refuse for
a change the client could not have seen.

**What `If-Match` takes.** `*` asks only that the zone exists, which every write asks anyway.
One tag is checked, and a weak one counts as the serial it carries. RFC 9110 §13.1.1 has
`If-Match` compare strongly, so that a weak tag never matches. Here the version is the
serial, not the bytes it came in, and a proxy that compresses an answer turns the server's
strong tag weak on the way: nginx does so for every answer it gzips. Refusing weak tags would
leave every write from behind such a proxy refused, a reload included. A tag this server never
gives cannot match, so a header carrying nothing else is refused with 412 at once. A list with
more than one tag that could match is refused with 400. That is narrower than RFC 9110 allows,
on purpose: the check is made inside the write against one serial, and a client has no reason
to send more than the tag it was given.

**The tag after a write** is the serial the write's own commit made. A write that changed
nothing made no commit, and answers with the tag it was given, or with none. It does not read
the zone again, because a read after the write could hand back somebody else's change as the
version this client now holds.

**Obligation.** The check is made inside the transaction that reads the zone for the write,
before anything decides there is nothing to do. In a cluster that is on the member that leads,
after the barrier everything committed before it waits for. A read that answers with a tag
reads the zone in the same transaction as what it returns.

## Where this stands

The API takes `If-Match` on every write to a zone that exists. The web interface sends it
from the zone's records and its settings, the two pages where somebody reads a zone and then
changes it. The tag a records page sends is the one its listing came with. The settings page
builds its tag from the serial of the zone it shows. The check page and the history do not
send it yet: what they show is not read in the same view as the zone's version. `weg` does
not send it either, because its commands make the change they were given and read nothing
first.
