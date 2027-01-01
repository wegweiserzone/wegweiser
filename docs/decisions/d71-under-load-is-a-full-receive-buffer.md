# D71 — Under load is a full receive buffer

- Decided: 2027-01-01
- Amends: [D38](d38-under-load-is-what-the-kernel-says.md)

A server is under load when two things happened in the same window: the kernel dropped a datagram
on one of its sockets, and a UDP receive buffer on the machine was full.

D38 took the first alone, as the number of queries nobody read in time. The kernel counts more than
that in `sk_drops`. A datagram with a wrong checksum is in there too, and no query was lost with it.
One of them a second kept an idle server under load, and with that every query without a cookie
refused, for as long as somebody cared to send them.

**Where the second number comes from.** The kernel counts `RcvbufErrors` for every datagram it
discards because the buffer it belongs in is full, once for IPv4 and once for IPv6. They are in
`/proc/self/net/snmp` and `/proc/self/net/snmp6`. The shorter `/proc/net` is not there for the
packaged service, whose unit shows it processes and nothing else of `/proc`. The files are opened
once and stay open: a server that has run out of file descriptors has to go on telling whether it is
under load.

**Why it takes both.** `RcvbufErrors` covers every UDP socket on the machine, so alone it would put
this server under load for another program that does not read. Together they are wrong only when the
two happen within one second, a broken datagram here and a full buffer elsewhere.

**Rejected: taking the wrong checksums off the drops.** The kernel counts them as well, in
`InCsumErrors`, but two counters are not read at one moment. A broken datagram that arrives between
the two readings looks like a lost query, and whoever sends many of them gets that often enough.

Everything else in D38 stays: nobody is refused where the kernel will not answer, and the state is a
control loop rather than a latch.
