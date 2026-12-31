# D67 — A year is compared with the one before

- Decided: 2026-12-31
- Amends: [D59](d59-a-server-keeps-its-own-trends.md),
  [D60](d60-a-server-says-when-something-is-wrong.md),
  [D66](d66-a-report-looks-back-over-whole-days.md)

What a day added up to is kept for 800 days instead of 400, and so are the findings, 2000 of
them at most instead of 1000. A report on 365 days then has the 365 before beside it, as the
shorter ones have theirs. The trends keep their rounds, the longest of them 400 days.

D66 left the year without a comparison because its days ran out after 400. But a year is the range
in which growth shows, and the only one with the same seasons before it. On a server that is asked
for a hundred zones or more every day, the 400 days more are about 2 MB in the database and 3 MB
of memory, and less on any other.

**Why a year may have gaps.** D66 leaves the comparison out where one of the days before was
recorded for less than half its length. Over seven days one such day is a seventh of the sum. Over
a year it is a third of a percent, and one day a server was off would take the comparison away for
as long as that day is in the year before, which is another year. So it is left out where a
thirtieth of the days or more are missing: one of seven, one of thirty, or thirteen of 365.

**Why the findings too.** The report counts them for both years, and one kept for 400 days would
always say that the year before was the quiet one.

**Obligation.** 0.17.0 kept each day in the slot its number has among 400, and among 800 half of
them belong elsewhere. A member moves them when it starts, so none is lost in the upgrade.
