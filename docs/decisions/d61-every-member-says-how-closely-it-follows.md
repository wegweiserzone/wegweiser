# D61 — Every member says how closely it follows the leader

- Decided: 2026-12-19

`GET /cluster` says three more things about each member: the version it runs, how long ago it
last heard from the leader, and how long it took to answer the member that asked. Each member
records two more signals in its trends ([D59](d59-a-server-keeps-its-own-trends.md)):

| Signal | What it is |
| --- | --- |
| `cluster.contact` | milliseconds since this member last heard from the leader |
| `cluster.unapplied` | entries committed that this member has not carried out yet |

Prometheus reads the same two as `weg_cluster_leader_contact_seconds` and
`weg_cluster_unapplied_entries`. One rule joins the facts of
[D60](d60-a-server-says-when-something-is-wrong.md): a member that has not heard from the
leader for more than 500 ms, three values in a row, is a warning, and for more than 5 seconds
a critical one.

The cluster page shows each member's version and leader contact, with the last five minutes of
contact drawn beside it, and *Trends* gets a group for the two signals. `weg cluster status`
shows the version and the contact too.

**Why the follower's clock.** The leader knows when it last reached each follower, but Raft
keeps that to itself and hands it out only through a metrics library this server does not
use. The follower knows when it last heard from the leader without asking anybody, and each
member speaks for itself ([D47](d47-status-asks-every-member.md)). A follower that stops
answering altogether is listed as not reached already.

**Why 500 ms.** With nothing to replicate, the leader sends each follower a heartbeat every 100
to 200 ms, and a follower that has heard nothing for a second calls an election. A healthy
cluster therefore reads anything up to about 200 ms, and a limit there would fire on ordinary
jitter. Above 500 ms for half a minute, heartbeats are arriving late or getting lost. Above
5 seconds the member has no leader at all: it answers queries with what it holds, and every
write sent to it fails.

**Who has no contact.** The leader, which has nobody to hear from, and a single server. A
member that has left its cluster ([D29](d29-a-node-that-cannot-apply.md),
[D46](d46-a-member-that-has-left.md)) has none either, because its silence is expected and
would otherwise be a finding for ever. None of these reads as zero; the value is missing.

**Why a version that differs is no finding.** A cluster is upgraded one member at a time, and
its versions differ on purpose until the last one is done. A finding would call every upgrade
a fault, so the page and the CLI only mark a member whose version differs from that of the
member answering. The witness has a version of its own ([D39](d39-the-witness.md)) and is never
compared.

**What the answer time is.** The member that asks measures from its question to the end of the
answer, over the cluster port. That includes the time the other member took to put its answer
together, so it is how quickly a member answers rather than a ping. A member that did not
answer has no answer time; it has the reason instead.

**Why the five minutes are the page's own.** The page asks every five seconds anyway and keeps
what it was told. Nothing is stored for it, and closing the page loses it. Anything longer is
what *Trends* is for.

**Not built:** the leader's view of each follower, which needs the metrics library named above,
and a chart of the whole cluster. Every member's trends are its own, as D59 has them.

## Where this stands

Built. Every member in a cluster records `cluster.contact` and `cluster.unapplied`,
Prometheus reads them, and the rule is in `internal/findings`. `GET /cluster` answers with
each member's version, contact and answer time. `weg cluster status` shows the version and
the contact, and marks a version that differs in words, because a colour in the middle of
its table would push the columns after it out of line. *Cluster* in the interface shows all
three. A narrow screen leaves the contact out, as it does the address, the role and the
version, and the finding still says when the leader is late. *Trends* draws the cluster's two
signals only where the server records them.

A member that was taken out without hearing of it believes it is still one, as D46 has it.
It hears from no leader any more, and the rule says so until it is joined again or run on its
own. A member that comes back to a cluster with nobody else left in it has heard from no
leader at all, and counts its silence from the moment it started.

A witness gives its version and its contact the same way, counted by the same rules, so its
row reads like any other. It keeps no trends and raises no findings of its own, so a late
witness shows only where a server asks it.
