# D66 — A report looks back over whole days

- Decided: 2026-12-31
- Amended by: [D67](d67-a-year-is-compared-with-the-one-before.md)

A report sums up the last 7, 30 or 365 whole days and sets them beside as many before: how much
was asked and how it was answered, which zones it was asked for, what went wrong and for how long,
who changed how much, and how each member got through it. `GET /report`, `weg report` and the
*Report* page show the same one. In a cluster it is the sum over its members, and names those it
could not ask ([D47](d47-status-asks-every-member.md)).

For this every member keeps what each day added up to: every counter the trends
([D59](d59-a-server-keeps-its-own-trends.md)) are derived from, how the latencies were
distributed, the queries of its hundred most asked zones, and how much of the day it was there to
count. That is one row a day for 400 days, beside the trends' own rounds in their table. The other
parts of a report come from where they are already: the findings
([D60](d60-a-server-says-when-something-is-wrong.md)), which are now kept as long as the days are,
the commits, and the trends for what is not counted, such as memory and the size of the database.

**Why not from the trends alone.** Their rounds hold means and highest values, which do not add
up. A share is only right with the number it is a share of beside it, and of a 99th percentile
nothing is left but the highest. Counts add up over days and members, and so do the buckets of a
latency, so a report's percentiles are those of every answer in it.

**Why whole days, and the last ones.** A report that includes today changes while it is read, and
one that ends in the middle of a day compares a morning with whole days. Seven days in a row always
hold each weekday once, so a quiet Sunday stands against a quiet Sunday, which calendar months do
not manage. The days are those of UTC, as in the trends, because the members of a cluster need not
be in one time zone.

**Why a comparison may be missing.** It is shown only where each of the days before was recorded
for at least half its length by some member. A server set up ten days ago would otherwise be busier
every week by several hundred per cent. A year never has one, because the days are kept for 400.

**Why the zones may be kept for a year, and clients and names may not.** An address is about a
person, and [D62](d62-who-asks-is-kept-for-a-day-in-memory.md) keeps it in memory for a day. A zone
is the operator's own, and which of them are asked for is what somebody tidying up wants to know.
A question for a name in no zone here counts without its name.

**Why nothing is sent.** D60 leaves telling people to an alerting system. `weg report` prints a
report that a cron job can mail, and the page prints on paper or into a PDF.

**Why no archive of finished reports.** The days are the archive, and a report made from them later
reads in the words of the version that makes it.

**Not built:** calendar weeks and months, a CSV, since a report is several tables with columns of
their own and `--output json` has all of them, and forecasts such as when a disk will be full. A
report says how much space there was at its start and at its end.
