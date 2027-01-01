# D60 — A server says when something is wrong

- Decided: 2026-12-18
- Amended by: [D67](d67-a-year-is-compared-with-the-one-before.md)

Every member watches the trends it records ([D59](d59-a-server-keeps-its-own-trends.md)) and
says by itself when something is wrong. What it says is a finding: what is off, since when,
how far, and once it is over, when it stopped. The worst finding still open is the verdict the
overview leads with. `GET /findings` answers with the findings of every member, `weg findings`
lists them and `weg status` names the ones still open. A member keeps its own for 400 days, at
most 1000 of them, in a node-local table beside `trends`.

There are two kinds of rule. The first is a fact that needs no history:

| Rule | Warning | Critical |
| --- | --- | --- |
| The API certificate expires | in under 14 days | in under 3 days |
| Free space where the database is | under 10 % or 1 GiB | under 2 % |
| A secondary is behind, or does not answer | for 10 minutes | |
| DNS is under load or drops queries, or the API answers with a 5xx | for 30 seconds | |

The second is a signal far from its own normal. A member compares every value of these with
its last hour, and a finding starts when three values in a row stand more than four standard
deviations above that hour's mean and above a floor:

| Signal | Floor |
| --- | --- |
| DNS queries (`dns.queries`) | 50/s |
| NXDOMAIN share (`dns.nxdomain`) | 20 % |
| REFUSED share (`dns.refused`) | 20 % |
| SERVFAIL share (`dns.servfail`) | 5 % |
| DNS latency, p99 (`dns.p99`) | 5 ms |
| API latency, p99 (`api.p99`) | 250 ms |
| Refused sign-ins (`api.401`) | 1/s |
| Response bytes (`dns.bytes`) | 1 MiB/s |
| CPU (`process.cpu`) | 80 % |

A finding of this kind is a warning and never critical, because an unusual hour is not yet a
broken one. Either kind ends after five minutes in which its rule did not hold. A value missing
for that time, such as a latency while nothing was asked, counts as calm.

**Why its own normal and not fixed limits.** What one server answers every second would be an
attack on another, so a fixed limit is wrong for nearly everybody. A random subdomain attack,
a common one against an authoritative server, shows as an NXDOMAIN share climbing far above
what it was, whatever that was. The floor keeps a homelab from turning yellow at two queries a
second instead of one, and asking for three values in a row keeps one slow answer from
becoming an incident.

**Why the hour stops learning while it deviates.** A baseline that took the attack in would call
it normal within the hour, and the finding would end while the attack went on. The values of a
signal that deviates stay out of its hour until its finding ends.

**Why no settings.** A threshold somebody has to choose is one a homelab never chooses, and the
thesis is that nothing needs configuring. Whoever wants limits of their own has Prometheus:
`weg_findings_active{rule,severity}` is there for alerting.

**Why nothing is blocked and nobody is told.** Traffic aimed at an authoritative server comes
through public resolvers, so blocking by source refuses real clients along with the attacker.
The answer to load stays the cookies of [D35](d35-cookieless-under-load.md). Mail and webhooks
are what an alerting system is for, and the metric gives one everything it needs.

**Each member speaks for itself** ([D47](d47-status-asks-every-member.md)). A member judges
only what it measured. `GET /findings` asks every other member over the cluster port, as
`/cluster` does, and one that does not answer within two seconds is itself a finding, kept for
as long as the silence lasts and no longer. The witness keeps no trends and is not asked.

A start empties the hour, so a member raises no deviation for its first five minutes. It
raises facts at once. A finding still open when a member stopped ends at the last time it
was seen.

## Where this stands

Built. The rules are `internal/findings`, the table is migration `0008`, and `weg serve` hands
the watcher every point the trends recorder derives. `GET /findings`, `weg findings`,
`weg status` and `weg_findings_active` answer from it. The overview names the findings still
open in its first line, lists the last day's below it when there are any, and opens *Trends*
at the moment one started.

The thousand kept are the findings that have ended. The ones still open, at most one for each
rule, are kept beside them, because the watcher goes on writing to them.

When a finding was last seen is written at most once a minute, so one that a stop left open
ends up to a minute before the member actually stopped. A deviation needs thirty values of its
signal in the hour, and a missing value is not one of them: on a server that is asked almost
nothing, a latency may have no normal to stand out from for much longer than five minutes.
*Trends* draws the member the interface talks to, so showing another member's finding in them
shows this member's charts at that moment.

A member that does not answer is listed from the first time the member asked could not reach
it, which that member remembers in memory alone: asked through another one, or after a
restart, the silence starts again. A member that answers it serves no findings, as one from
before them does, is left out, so in a cluster halfway through an upgrade the older members
say nothing.

The rule for refused sign-ins follows `api.rejected`, the tokens and passwords that did not
fit, and not the `api.401` of the table. An address with too many failures is answered with a
429 ([D5](d05-tokens-and-sessions.md)), so its guesses all but vanished from the 401s, while
every request without a credential was among them. A fact stands beside it: an address turned
away for 30 seconds, read from `api.blocked`.

The shares of NXDOMAIN and REFUSED are judged only while a member answers at least one query a
second. Below that a single wrong name is all the answers of its ten seconds, and three of
those in a row were a finding. The SERVFAIL share has no such limit, because that is the
server's own failure however rarely it is asked.

A secondary that holds a newer serial than this server is a fact of its own after ten minutes,
`secondary.ahead`. It was counted among those that do not answer, which it does.

[D61](d61-every-member-says-how-closely-it-follows.md) adds a fact of the first kind, a member
that has not heard from its leader, and [D64](d64-a-write-says-where-its-time-went.md) two
about writes and a deviation of its own. They are built beside the others in
`internal/findings`.
