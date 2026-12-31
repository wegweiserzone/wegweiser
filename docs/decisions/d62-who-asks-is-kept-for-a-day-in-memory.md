# D62 — Who asks is kept for a day, in memory

- Decided: 2026-12-25

Every member counts who asks it, and for what: the clients, the zones and the names asked for
most, how the queries ended, and which client asked which zone for which type. It keeps that
as top lists in slots of five minutes, for 24 hours, and never writes it down.
`GET /queries/top`, `weg query top` and the *Traffic* page answer with the last 15 minutes,
the last hour or the last day.

A finding ([D60](d60-a-server-says-when-something-is-wrong.md)) says that there are far more
queries than usual, or that far more of them end in NXDOMAIN. The next question is who sends
them and what they are after, and the query stream answers it only for somebody who is
watching at the time.

**Why in memory.** An address is about a person, in a homelab as much as anywhere. In the
database it would travel into every backup and stay there long after the day was over. A
restart empties the lists, in the middle of an attack too, and that is accepted: they fill
again within minutes, while the trends and the findings, which hold no address, stay. A
finding never names a client for the same reason, since it is kept far longer than a day. How
often each zone was asked for is no such thing, and is kept by the day for a year
([D66](d66-a-report-looks-back-over-whole-days.md)).

**Why the zones have a list.** A random subdomain attack asks for each name once, so no name
stands out, and neither does a client when the queries come through public resolvers. Every
one of those names lies in the same zone, and that is what the list shows. Where the ten
loudest clients together sent little of it, the page says that nobody stands out, which rules
out blocking an address as an answer.

**Why it is a watcher of the stream.** The query path gets no new code and no lock. The lists
are filled by a subscriber of a hub like the one behind the query stream
([D9](d09-query-stream-sampling.md)), and a query pays for one more watcher, 46 ns. That hub
hands over 2000 exchanges a second and samples above that; the counts are scaled back up, and
the answer says that they are estimated. The total is counted before the sampling and is
exact.

**Why which query is sampled is drawn at random.** Taking every nth falls in step with traffic
that repeats. A test with two clients taking turns turned their shares upside down, and the
query stream had the same fault.

**Why a list may be a little low.** A flood brings a new name with every query, so a list holds
2048 keys and is cut by taking the same amount off each (Misra and Gries). A key is
undercounted by at most a thousandth of a slot's queries. A finished slot keeps the hundred
largest and drops what is below a thousandth of it, and so does an answer that is estimated,
because one sampled query stands for many.

**Why the whole cluster.** Resolvers choose between the name servers, so an attack often lands
on other members than the one whose page is open. The member asked asks the others as
[D47](d47-status-asks-every-member.md) has it and adds up, and names the ones it could not
ask, because a sum that left them out silently would pass for the whole. The witness answers
no queries and is not asked.

**Who may read it.** Whoever may watch the query stream, which shows the same addresses live.
The client is the one a believed resolver asked for, where it named one
([D50](d50-the-client-a-resolver-asked-for.md)).

**Not built:** blocking what the lists show, for the reason D60 gives; lists by network, by
country or by operator; and a finding of its own for one client asking most of the queries,
since behind a resolver that is the ordinary case.

## Where this stands

Built. The lists are `internal/traffic`, `weg serve` offers it every exchange beside the
metrics and the stream, and the overview leads from a finding about DNS to the lists while
they still reach back that far. A row leads on to the query stream, narrowed to the same
queries. The stream is that of the member the interface talks to, so queries that only
another member receives do not show there.
