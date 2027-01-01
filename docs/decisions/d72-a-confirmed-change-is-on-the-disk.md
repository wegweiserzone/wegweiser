# D72 — A confirmed change is on the disk

- Decided: 2027-01-01

The database syncs its write-ahead log on every commit (`synchronous = FULL`), so an answer that says
a change was made is given once the change would survive a power cut.

It ran with `NORMAL` before, on the reading that a power cut costs the last transaction at most. That
is not what SQLite promises. In write-ahead logging, `NORMAL` syncs at a checkpoint and not in between,
so a power cut can take everything since the last one. That was many confirmed changes, and nothing
said afterwards that they were gone. A crash of the process was never affected, because the kernel
still writes what it was handed.

**What it costs** is one sync a commit. On the machine this was measured on, a single record takes
5.2 ms to write instead of 2.6, and 17.5 ms instead of 14.8 on a member of a cluster. An import is one
commit however many records it has. The trends and findings add one a minute.

**A member of a cluster pays for it as well**, though it needs it least: Raft's log is synced before a
change is confirmed, and a member whose database lost its end is brought forward from that log. Keeping
`NORMAL` for members would mean that the setting changes while the server runs, when a single server
starts a cluster, and that a mistake about which of the two it is loses changes without a word.

**Rejected: a setting for it.** The person choosing would have to know what the disk does with a power
cut, and the wrong choice shows once, when it is too late.
