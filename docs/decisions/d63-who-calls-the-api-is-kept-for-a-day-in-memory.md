# D63 — Who calls the API is kept for a day, in memory

- Decided: 2026-12-30

Every member counts the requests its API answers: by route, by who made them, the slowest, the
last that failed, and the addresses whose tokens or passwords were refused. It keeps that in
slots of five minutes, for 24 hours, and never writes it down. `GET /requests/top`,
`weg api top` and the *API* tab of *Traffic* answer with the last 15 minutes, the last hour or
the last day.

A finding ([D60](d60-a-server-says-when-something-is-wrong.md)) says that the API is slow, that
it fails, or that somebody keeps failing to sign in. The next question is which route, whose
program and from where, and `/metrics` answers only the first, to whoever runs Prometheus.

**Why the same shape as the queries.** [D62](d62-who-asks-is-kept-for-a-day-in-memory.md)
settled how long an address may be kept and where, and an address that fails to sign in is no
less about a person than one that asks for a name. The ranges, the sum over the cluster and
the naming of members that did not answer are the same, so there is one thing to learn.

**Why not an access log.** Writing a row for each request would make every read a write, and
would put addresses into every backup. Whoever needs a record of each request has a reverse
proxy for it.

**Why addresses only where a sign-in failed.** A request that carries a credential has a name,
the token's or the person's, and the name is what an operator can act on. A failed sign-in has
nothing but its address.

**Why it says what a caller came through.** The overview reads the metrics every two seconds,
so an open browser makes more requests than most programs. Counted under the token alone, it
would hide the script somebody is looking for. A caller is therefore a name together with the
interface, the `weg` command or anything else. The command is recognised by its User-Agent,
which is the caller's word and decides nothing but this label.

**Why a mean and the slowest rather than a 99th percentile.** Both add up over the slots and
the members exactly, and a percentile does not. The percentile of a route stays in
`weg_api_request_duration_seconds`.

**Why it needs the `admin` scope.** The lists name the tokens, which `GET /tokens` shows only to
an administrator, and the addresses people failed to sign in from.

**Where a request is counted.** At the member that was called. A write it forwards to the
leader ([D40](d40-a-write-reaches-the-leader.md)) counts there and not a second time at the
leader, and its time includes the way there and back. A stream is counted and not timed,
because it lasts as long as somebody watches.

**Not built:** blocking an address by hand, since the limit on failed sign-ins
([D5](d05-tokens-and-sessions.md)) already does it for as long as the guessing goes on; and
anything about what a request carried, its query string and the identifiers in its path
included.

## Where this stands

Built. The lists are `internal/activity`, fed by the middleware that counts requests for
Prometheus and by the limit on failed sign-ins. The overview leads from a finding about the
API to them while they still reach back that far. A slot lists the first 2048 addresses that
fail to sign in, and counts any further one in the totals alone.
