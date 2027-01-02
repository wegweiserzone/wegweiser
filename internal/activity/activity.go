// Package activity keeps who called this member's API and how it went over the
// last day, in memory alone
// (docs/decisions/d63-who-calls-the-api-is-kept-for-a-day-in-memory.md).
package activity

import (
	"cmp"
	"slices"
	"sync"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/traffic"
)

const (
	// slotLength is how finely the day is divided, and keepFor how much of it
	// is held. An address is gone once its slot is.
	slotLength = 5 * time.Minute
	keepFor    = 24 * time.Hour

	// keptKeys is how many of each list a finished slot keeps, and
	// [MaxLimit] the most one view answers with.
	keptKeys = 100

	// keptRequests is how many single requests a slot keeps of the slowest,
	// and of the last that failed.
	keptRequests = 20

	// shortcut: a slot takes the first liveAddresses it sees, and a later one
	// is in the totals alone. It is back in the list with the next slot, five
	// minutes on; cut the list as the traffic package does if that is ever too late.
	liveAddresses = 2048
)

// MaxLimit is the longest list [Tally.View] answers with.
const MaxLimit = keptKeys

// Via is what a caller came through.
type Via string

// What a caller comes through.
const (
	ViaInterface Via = "interface"
	ViaWeg       Via = "weg"
	ViaOther     Via = "other"
)

// Caller is who made a request. Name is the token's or the person's, and empty
// for a request that carried no credential, or none that fit.
type Caller struct {
	Name string
	Via  Via
}

// Route is what was called, with the pattern it matched for a path, so that
// neither a zone nor a token is ever in it.
type Route struct {
	Method, Path string
}

// Request is one request the API answered.
type Request struct {
	At     time.Time
	Route  Route
	Caller Caller
	Code   int
	Took   time.Duration

	// Spent is where the time of a write went, and zero for anything else
	// (docs/decisions/d64-a-write-says-where-its-time-went.md).
	Spent Spent

	// Stream marks a request that lasted as long as somebody watched, so Took
	// says nothing about the server.
	Stream bool
}

// Spent is how much of a write went into waiting for the ones before it, into
// the cluster's log and into the change itself.
type Spent struct {
	Queue, Log, Work time.Duration
}

// Counts is how many requests had one thing in common, and how they went.
type Counts struct {
	N       int
	Refused int // answered with a 4xx
	Failed  int // answered with a 5xx

	// Timed is how many of them Busy and Slowest are about, which is all but
	// the streams.
	Timed   int
	Busy    time.Duration
	Slowest time.Duration
}

func (c *Counts) add(o Counts) {
	c.N += o.N
	c.Refused += o.Refused
	c.Failed += o.Failed
	c.Timed += o.Timed
	c.Busy += o.Busy
	c.Slowest = max(c.Slowest, o.Slowest)
}

// SignIns is how often an address failed to sign in.
type SignIns struct {
	Rejected int // the token or the password did not fit
	Blocked  int // turned away unread, after too many of those
	Last     time.Time
}

func (s *SignIns) add(o SignIns) {
	s.Rejected += o.Rejected
	s.Blocked += o.Blocked
	if o.Last.After(s.Last) {
		s.Last = o.Last
	}
}

// Entry is one row of a list.
type Entry[K comparable, V any] struct {
	Key   K
	Value V
}

// Top is the lists over one range.
type Top struct {
	// From is where the lists begin: the range asked for, rounded out to a
	// slot, or the moment this member started counting where that is later.
	From, To time.Time

	Total   Counts
	SignIns SignIns

	Routes    []Entry[Route, Counts]   // the most called first
	Callers   []Entry[Caller, Counts]  // the busiest first
	Addresses []Entry[string, SignIns] // the most failures first
	Slowest   []Request                // the slowest first
	Failures  []Request                // the newest first
}

// Tally counts requests into slots.
type Tally struct {
	now     func() time.Time
	started time.Time

	mu    sync.Mutex
	slots []*slot // oldest first, the last one being counted into
}

// New returns a tally that counts from now on.
func New(now func() time.Time) *Tally { return &Tally{now: now, started: now()} }

// Observe counts one request.
func (t *Tally) Observe(r Request) {
	c := Counts{N: 1}
	switch {
	case r.Code >= 500:
		c.Failed = 1
	case r.Code >= 400:
		c.Refused = 1
	}
	if !r.Stream {
		c.Timed, c.Busy, c.Slowest = 1, r.Took, r.Took
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.current()
	s.total.add(c)
	s.routes.at(r.Route).add(c)
	s.callers.at(r.Caller).add(c)
	if !r.Stream {
		s.slowest = keep(s.slowest, r, bySlowest)
	}
	if r.Code >= 500 {
		s.failures = keep(s.failures, r, byNewest)
	}
}

// FailedSignIn counts a token or a password from addr that did not fit, or a
// request turned away because it had presented too many of those.
func (t *Tally) FailedSignIn(addr string, blocked bool) {
	f := SignIns{Rejected: 1, Last: t.now()}
	if blocked {
		f.Rejected, f.Blocked = 0, 1
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.current()
	s.signIns.add(f)
	if s.addresses[addr] == nil && len(s.addresses) >= liveAddresses {
		return
	}
	s.addresses.at(addr).add(f)
}

// View is the lists over one range, none longer than limit.
func (t *Tally) View(r traffic.Range, limit int) (Top, error) {
	if !slices.Contains(traffic.Ranges, r) {
		return Top{}, traffic.ErrUnknownRange
	}
	back, err := time.ParseDuration(string(r))
	if err != nil {
		return Top{}, err
	}
	now := t.now()

	t.mu.Lock()
	defer t.mu.Unlock()
	// Here as well as on a count: a server nobody calls any more still has to
	// let go of who called it yesterday.
	t.expire(now)

	sum := newSlot(now.Add(-back).Truncate(slotLength))
	for _, s := range t.slots {
		if s.start.Before(sum.start) {
			continue
		}
		sum.total.add(s.total)
		sum.signIns.add(s.signIns)
		merge(sum.routes, s.routes)
		merge(sum.callers, s.callers)
		merge(sum.addresses, s.addresses)
		sum.slowest = append(sum.slowest, s.slowest...)
		sum.failures = append(sum.failures, s.failures...)
	}
	slices.SortStableFunc(sum.slowest, bySlowest)
	slices.SortStableFunc(sum.failures, byNewest)

	from := sum.start
	if t.started.After(from) {
		from = t.started
	}
	return Top{
		From: from, To: now, Total: sum.total, SignIns: sum.signIns,
		Routes:    sum.routes.top(limit, byRoute),
		Callers:   sum.callers.top(limit, byCaller),
		Addresses: sum.addresses.top(limit, byAddress),
		Slowest:   sum.slowest[:min(len(sum.slowest), limit)],
		Failures:  sum.failures[:min(len(sum.failures), limit)],
	}, nil
}

// The orders of the lists. Each ends on what the row is about, so that a list
// does not reshuffle between two readings.

func byRoute(a, b Entry[Route, Counts]) int {
	return cmp.Or(cmp.Compare(b.Value.N, a.Value.N),
		cmp.Compare(a.Key.Path, b.Key.Path), cmp.Compare(a.Key.Method, b.Key.Method))
}

func byCaller(a, b Entry[Caller, Counts]) int {
	return cmp.Or(cmp.Compare(b.Value.N, a.Value.N),
		cmp.Compare(a.Key.Name, b.Key.Name), cmp.Compare(a.Key.Via, b.Key.Via))
}

func byAddress(a, b Entry[string, SignIns]) int {
	return cmp.Or(cmp.Compare(b.Value.Rejected+b.Value.Blocked, a.Value.Rejected+a.Value.Blocked),
		cmp.Compare(a.Key, b.Key))
}

func bySlowest(a, b Request) int { return cmp.Compare(b.Took, a.Took) }
func byNewest(a, b Request) int  { return b.At.Compare(a.At) }

// slot is what was called in one stretch of slotLength.
type slot struct {
	start     time.Time
	total     Counts
	signIns   SignIns
	routes    table[Route, Counts]
	callers   table[Caller, Counts]
	addresses table[string, SignIns]
	slowest   []Request
	failures  []Request
}

func newSlot(start time.Time) *slot {
	return &slot{
		start: start, routes: table[Route, Counts]{}, callers: table[Caller, Counts]{},
		addresses: table[string, SignIns]{},
	}
}

// current is the slot being counted into. The one before it is cut to what is
// kept as soon as it is over.
func (t *Tally) current() *slot {
	now := t.now()
	start := now.Truncate(slotLength)
	if n := len(t.slots); n > 0 {
		last := t.slots[n-1]
		if last.start.Equal(start) {
			return last
		}
		last.finish()
	}
	t.expire(now)
	s := newSlot(start)
	t.slots = append(t.slots, s)
	return s
}

// expire drops the slots that ended a day ago, and those of a clock that was
// ahead and has been put right: they would stay until that day came and went.
// The bound on their number is for a clock that jumps, which could otherwise
// start any number of them.
func (t *Tally) expire(now time.Time) {
	t.slots = slices.DeleteFunc(t.slots, func(s *slot) bool {
		return !s.start.Add(slotLength).After(now.Add(-keepFor)) || s.start.After(now.Add(slotLength))
	})
	if over := len(t.slots) - int(keepFor/slotLength); over > 0 {
		t.slots = slices.Delete(t.slots, 0, over)
	}
}

func (s *slot) finish() {
	s.routes = s.routes.cut(byRoute)
	s.callers = s.callers.cut(byCaller)
	s.addresses = s.addresses.cut(byAddress)
}

// table is what each key added up to.
type table[K comparable, V any] map[K]*V

// at is the value of a key, a zero one where it is new.
func (t table[K, V]) at(k K) *V {
	v := t[k]
	if v == nil {
		v = new(V)
		t[k] = v
	}
	return v
}

// top is the first rows in order, at most limit.
func (t table[K, V]) top(limit int, order func(a, b Entry[K, V]) int) []Entry[K, V] {
	rows := make([]Entry[K, V], 0, len(t))
	for k, v := range t {
		rows = append(rows, Entry[K, V]{Key: k, Value: *v})
	}
	slices.SortFunc(rows, order)
	return rows[:min(len(rows), limit)]
}

// cut is a table of the keptKeys first in order. It is a new one, because a map
// never gives memory back.
func (t table[K, V]) cut(order func(a, b Entry[K, V]) int) table[K, V] {
	out := table[K, V]{}
	for _, e := range t.top(keptKeys, order) {
		out[e.Key] = t[e.Key]
	}
	return out
}

// merge adds every value of from to what into has.
func merge[K comparable, V any, P interface {
	*V
	add(V)
}](into, from table[K, V]) {
	for k, v := range from {
		P(into.at(k)).add(*v)
	}
}

// keep is a list with one more request in it, cut to the first keptRequests in
// order.
func keep(list []Request, r Request, order func(a, b Request) int) []Request {
	list = append(list, r)
	slices.SortStableFunc(list, order)
	return list[:min(len(list), keptRequests)]
}
