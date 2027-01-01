# D73 — A probe waits five seconds after a notification

- Decided: 2027-01-01
- Amends: [D36](d36-probing-a-secondary.md)

A secondary is asked for its serial five seconds after its notification finished, whether it answered
or was given up on.

D36 asked at once, on the reading that a secondary which has answered has had its chance. It has not:
it acknowledges the notification first and opens the transfer then. So the first reading after every
change said `behind` and meant "not yet", and the next one came half a minute later. What the wait
should be derived from was left open.

**It is derived from nothing.** A change reaches a secondary as an incremental transfer, which is as
large as the change and not as the zone, so it takes a moment on any link worth serving DNS over. Five
seconds is what a question already waits for its answer, for the same secondaries. A whole zone of a
million records takes longer, and such a secondary reads as behind until it is asked again, which is
what it is.

**A notification that finishes does not put off a question that is due sooner.** A zone that changes
every second would never be asked about otherwise. It is asked about every five seconds.

**What it costs** is five seconds for a certificate. The answer to an ACME challenge waits until the
secondaries hold the record ([D55](d55-the-api-speaks-tls.md)), and that is known five seconds later.

**Rejected: learning how long each secondary takes.** It would need questions sent only to learn from,
and a secondary that gets slower would look healthy for as long as the number follows it.
