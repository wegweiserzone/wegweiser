# D65 — A leader waits for the log once, and a plan lasts as long as its term

- Decided: 2026-12-31
- Amends: [D24](d24-what-the-cluster-replicates.md)

A member that has come to lead waits, before it plans its first write, until everything
committed before then is applied here. It does that with a Raft barrier, once in each term
rather than before every write. In return a batch enters the log only in the term it was
planned in. If the term has moved on, the write is refused with 503, the answer it gets while
nobody leads, and nothing is written.

**Why once is enough.** A term has one leader, and nobody else adds to the log in it. That
leader makes one write at a time (D24), and a write is over only once it is applied here or the
lead is lost. So the next plan always starts from everything there is. Changes of membership
are the only other entries, and no plan reads them.

**Why the term is checked.** The barrier covered the time before the plan and not the time
after it. A leader that lost the lead while it planned, and won it back after another member
had written, put a plan made against the old state into the log. That entry fails wherever it
is applied, and a member that cannot apply an entry leaves the cluster
([D29](d29-a-node-that-cannot-apply.md)). In a test with three members two of them left, and
the third had no majority to go on with. It takes two elections during one plan, so it is rare,
and a long import is where it could happen.

**What it saves.** The barrier is an entry like any other: it goes to the disk of a majority
before it counts. Three members on one machine, measured with and without it:

| | before every write | once a term |
| --- | --- | --- |
| writes a second | 66 | about 125 |
| one writer, median | 14 ms | 8 ms |
| twenty writers, median | 295 ms | 150 ms |

**What is given up.** A leader that has been replaced and has not noticed can refuse a write
over something the new one has already changed, such as a record that is not there yet. Raft
takes the lead from it after half a second without a majority. It cannot accept a write it
should not have, because that takes the majority it no longer has. Reads come from a member's
own copy and never promised more.

**Not done.** Every entry could carry the term it was planned in, and every member refuse one
from an earlier term. That would also cover the moment between the check and the log, which
matters only if two elections fit into it. But in a rolling upgrade the older members would
apply an entry the newer ones refuse, and nobody would hear of it. Several writes in one entry
would be faster still. They need plans on top of plans that are not applied yet, and a way back
when an earlier one fails.
