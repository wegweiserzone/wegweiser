# D59 — A server keeps its own trends

- Decided: 2026-12-17
- Amended by: [D67](d67-a-year-is-compared-with-the-one-before.md)

Every server records what it did, every ten seconds, and keeps it for a year in fixed rounds:
an hour at ten seconds, a day at one minute, a week at fifteen minutes, a month at one hour and
400 days at one day. The finest round lives in memory. The other four are a node-local table,
`trends`, beside `node_settings`: no log snapshot carries it and no restore replaces it. It has
3256 rows and never more, because each round has a fixed number of slots and a new interval
takes the slot of the one that fell out of it. What each day added up to is beside them, in at
most 400 rows of the same kind ([D66](d66-a-report-looks-back-over-whole-days.md)). The API answers it at `GET /trends`, `weg trends`
prints it, and the overview draws it.

What is recorded is a fixed list: for DNS and the API, how much was asked, how much of it
failed and how long the answers took; then the secondaries, the process, the disk, the
certificate and the snapshot. The values come from the Prometheus registry the server already
fills, read in the process, so the query path does not change for this.

**Why not leave it to Prometheus.** A server that only explains itself to someone who runs a
monitoring stack explains itself to nobody in a homelab, and the thesis is that nothing needs
configuring. `/metrics` stays as it is for whoever does run one. This is not a second time
series database either: the list is fixed, the size is fixed, and there is no query language.

**Why a table and not a file of its own.** A server keeps what it holds in one SQLite file, with
a cluster's Raft log beside it. A third would be a third thing to back up, give permissions to
and package. A write of one row a minute costs the database nothing it would notice.

**Why an average and a maximum.** An average alone hides the spike an operator is looking
for, and a maximum alone makes a quiet day look like its worst minute. A coarser round keeps
both from the finer one. A latency quantile is not averaged at all, because the mean of
quantiles is not a quantile: a coarser round shows the highest one it saw, and says so. The
average of a share weighs each value by the answers it is a share of, or the wrong name asked for
once on a quiet night would count as much as a thousand good answers at noon.

**Why always on.** It is bounded, it stays on the machine, and a switch for it would be a
setting whose only use is to have less to look at when something goes wrong.

The commits, their authors and what they changed are the history (`weg history`, `/commits`).
Trends are about what the server did, not about what was changed in it, and the two names stay
apart.

## Where this stands

Built. The signals and the rounds are `internal/trends`, the table is migration `0007`, and
`weg serve` reads the registry into them every ten seconds. `GET /trends` and `weg trends`
answer with any of the signals. *Trends* in the interface draws eight charts from them: DNS
queries, the answers that failed, DNS and API latency, API requests, CPU, memory and storage.
Where the server is in a cluster it draws two more, the leader contact and the entries not yet
applied of [D61](d61-every-member-says-how-closely-it-follows.md).
[D64](d64-a-write-says-where-its-time-went.md) adds three for the writes, and the disk under the
cluster's log beside those two. The overview draws the
first three over the last day and leads there for the rest. The secondaries, the certificate
and the snapshot are recorded and answered but not drawn yet.

A chart draws a range as 31 to 144 points, because over a thousand steps at the width of a chart
are a scribble. A point is the mean of its steps with the highest beside it. What is counted or
happens now and then is columns, and what is always there is a line. The shares of the DNS
answers and the latencies of DNS and the API are drawn over a hundred answers at least, taking in
the steps before where a point has fewer: on a server asked a few times a minute, one wrong name
would otherwise be a fifth of everything. A latency point with more than one such hundred is the
middle one of their quantiles, with the highest beside it, so nothing is averaged here either.

Each member answers with its own trends, and the interface shows the member it talks to; a
cluster is not drawn as one. Free disk space is read on Linux only, the one system the server
is packaged for, and is a gap anywhere else.
