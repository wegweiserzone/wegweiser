# D64 — A write says where its time went

- Decided: 2026-12-30

The member that plans a write measures how long it takes and splits that into three parts:

| Part | What it is |
| --- | --- |
| `queue` | waiting for the writes before it, and for the database's one write connection |
| `log` | the cluster's log: every disk and every answer it takes until a majority has the change |
| `work` | everything else: planning the change, storing it here, bringing the query path up to it |

Every member also measures how long its own disk takes for each write to Raft's log. The trends
([D59](d59-a-server-keeps-its-own-trends.md)) get these signals, and `/metrics` the same numbers:

| Signal | What it is |
| --- | --- |
| `write.rate` | writes a second |
| `write.p50`, `write.p99` | how long they took |
| `write.queue`, `write.log`, `write.work` | the mean of each part |
| `write.oldest` | how long the oldest write that has not ended has been under way |
| `write.disk` | the 99th percentile of the disk under Raft's log |

Three rules join those of [D60](d60-a-server-says-when-something-is-wrong.md). A write under way
for more than 10 seconds is a warning, and for more than 30 a critical one. A disk that takes
more than 100 ms for the log, three values in a row, is a warning. And `write.p99` is compared
with its own last hour, above a floor of 250 ms.

The answer to a write carries the three parts in a `Server-Timing` header. The slowest requests
of [D63](d63-who-calls-the-api-is-kept-for-a-day-in-memory.md) keep them, and `weg api top` and
the *API* tab say what most of the time went on.

**Why it is worth measuring.** In a cluster one write goes at a time
([D24](d24-what-the-cluster-replicates.md)). Three members on one machine took 70 writes a
second, whether one caller sent them or twenty: alone a write took 13 ms, and beside nineteen
others 282 ms, of which about 95 % was waiting in line. `api.p99` shows none of it, because
reads outnumber writes by far.

**Why the parts are means.** The three add up to how long a write took on average, which
percentiles would not. The percentile of the whole stands beside them.

**Why the oldest write is a signal.** A write that hangs is in no duration until it ends, and
everybody behind it hangs too. A leader that cannot apply an entry tries for about a minute
([D29](d29-a-node-that-cannot-apply.md)).

**Why 10 and 30 seconds.** An import of 20,000 records took 4 seconds and one of 100,000 took
39, so only very large ones reach the warning. They hold up every other write as long, so it is
true of them as well. After 30 seconds the API gives up on any request but an import.

**Why every member measures its disk.** The leader sees only how long the majority took. Which
disk is the slow one is something each member knows about itself
([D47](d47-status-asks-every-member.md)).

**Why a header.** `Server-Timing` is what a browser's own tools draw, and `curl -i` shows it. A
write forwarded to the leader ([D40](d40-a-write-reaches-the-leader.md)) brings the leader's
back, so the caller sees it whichever member it asked.

**Not built:** a list of writes of its own, since the slowest requests are one already; and
numbers from the witness, which keeps no trends.

## Where this stands

Built. The applier times a write from the moment it is asked for one until that write is over,
so a zone that is created and then filled with reverse entries is one. A write that failed or
was refused is in no signal, and its answer and the slowest requests still say where its time
went. What a server writes for itself alone, such as its trends and its certificate, does not go
through the applier and is not counted.

`write.p50` and `write.p99` end at 10 seconds, the widest bucket there is, and mean at least
that much there. The rule about the disk needs three values in a row, and an interval in which
nothing was written has none, so it speaks up only while somebody keeps writing.

Writes are planned at the leader, so a follower's own trends show the disk and no writes.
*Trends* draws three charts for the writes, and the disk among the cluster's.
