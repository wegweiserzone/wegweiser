// Package traffic keeps who asked this member for what over the last day, as
// top lists and in memory alone
// (docs/decisions/d62-who-asks-is-kept-for-a-day-in-memory.md).
//
// It watches the query path through a [stream.Hub] of its own, so a query
// costs what one more watcher costs, and past sampleRate exchanges a second it
// is shown a share of them and scales the counts back up. The totals stay
// exact; what a list says about one client is then an estimate, and
// [Top.Estimated] says so.
package traffic

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/dns"
	"github.com/wegweiserzone/wegweiser/internal/stream"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

const (
	// slotLength is how finely the day is divided, and keepFor how much of it
	// is held. An address is gone once its slot is, which is what bounds how
	// long one is kept.
	slotLength = 5 * time.Minute
	keepFor    = 24 * time.Hour

	// liveKeys bounds each list of the slot being counted. A flood of random
	// names brings a new one with every query, so a full list is cut to half
	// (see [table.halve]), which costs a key at most one part in liveKeys/2 of
	// the slot's queries.
	liveKeys = 2048

	// keptKeys is how many of each list a finished slot keeps, and
	// [MaxLimit] the most one view answers with.
	keptKeys = 100

	// sampleRate is how many exchanges a second are counted one by one.
	sampleRate = 2000
)

// MaxLimit is the longest list [Tally.View] answers with.
const MaxLimit = keptKeys

// Range is how far back a view reaches.
type Range string

// Ranges is every range there is, the shortest first.
var Ranges = []Range{"15m", "1h", "24h"}

// ErrUnknownRange is returned for a range that is none of [Ranges].
var ErrUnknownRange = errors.New("the ranges are 15m, 1h and 24h")

// Dropped stands where a response code would for a query nothing was sent for.
const Dropped = "dropped"

// Flow is who asked for what and what became of it. Zone is empty for a name
// this server holds no zone for.
type Flow struct {
	Client, Zone, Type, Outcome string
}

// Count is how many queries had one key.
type Count[K comparable] struct {
	Key K
	N   int
}

// Top is the lists over one range, each with its largest count first.
type Top struct {
	// From is where the lists begin: the range asked for, rounded out to a
	// slot, or the moment this member started counting where that is later.
	From, To time.Time

	Total int

	// Estimated is whether any slot in the range was sampled.
	Estimated bool

	Outcomes []Count[string]
	Clients  []Count[string]
	Zones    []Count[string]
	Names    []Count[string]
	Flows    []Count[Flow]
}

// Tally counts exchanges into slots.
type Tally struct {
	hub      *stream.Hub
	sub      *stream.Subscription
	covering func(zone.Name) (zone.Name, bool)
	now      func() time.Time
	started  time.Time
	// leftOut is how many exchanges the hub had not passed on when they were
	// last counted in. Only [Tally.Run] uses it.
	leftOut uint64

	// mu is never taken on the query path, which only offers to the hub.
	mu    sync.Mutex
	slots []*slot // oldest first, the last one being counted into
	// untaken is what [Tally.TakeZones] has not handed over yet. There are no
	// more entries than zones here, so it is not cut like the lists.
	untaken map[string]float64
	sampled bool
}

// New returns a tally that begins counting with the first exchange offered to
// it, once [Tally.Run] runs. covering says which zone answers for a name.
func New(covering func(zone.Name) (zone.Name, bool), now func() time.Time) (*Tally, error) {
	hub := stream.NewHub(stream.Options{Buffer: 2 * sampleRate, MaxRate: sampleRate, MaxWatchers: 1})
	sub, err := hub.Subscribe(stream.Filter{})
	if err != nil {
		return nil, err
	}
	return &Tally{
		hub: hub, sub: sub, covering: covering, now: now, started: now(), untaken: map[string]float64{},
	}, nil
}

// Observe offers one exchange. It is called on the query path and never waits.
func (t *Tally) Observe(ev dns.Event) { t.hub.Observe(ev) }

// Run counts what is offered until ctx ends.
func (t *Tally) Run(ctx context.Context) {
	defer t.sub.Close()
	second := time.NewTicker(time.Second)
	defer second.Stop()

	var batch []dns.Event
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-t.sub.Events():
			batch = append(batch, ev)
		case <-second.C:
			t.take(batch)
			clear(batch)
			batch = batch[:0]
		}
	}
}

// take counts what a second brought, which stands for what the hub left out as
// well. One it has passed on and nobody has read yet is in the next second. With
// nothing received, what was left out waits for the next batch, so that the
// total stays what the server was asked.
func (t *Tally) take(batch []dns.Event) {
	if len(batch) == 0 {
		return
	}
	st := t.sub.Stats()
	leftOut := st.Sampled + st.Dropped
	t.count(batch, uint64(len(batch))+leftOut-t.leftOut)
	t.leftOut = leftOut
}

// count adds a second's exchanges, which stand for matched of them.
func (t *Tally) count(batch []dns.Event, matched uint64) {
	weight := float64(matched) / float64(len(batch))

	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.current()
	s.total += float64(matched)
	s.estimated = s.estimated || matched > uint64(len(batch))
	t.sampled = t.sampled || matched > uint64(len(batch))
	for i := range batch {
		t.add(s, &batch[i], weight)
	}
}

// TakeZones is how many queries each zone was asked since the last call, and
// whether that is an estimate. Names in no zone here are under the empty one.
func (t *Tally) TakeZones() (zones map[string]float64, estimated bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	zones, estimated = t.untaken, t.sampled
	t.untaken, t.sampled = map[string]float64{}, false
	return zones, estimated
}

func (t *Tally) add(s *slot, ev *dns.Event, weight float64) {
	outcome := Dropped
	if !ev.Dropped {
		outcome = dns.RcodeName(ev.Rcode)
	}
	client := clientOf(ev)
	s.outcomes.add(outcome, weight)
	s.clients.add(client, weight)
	if ev.Name == "" {
		return // the message carried no question that could be read
	}

	// Folded to one casing: a resolver mixes it on purpose (0x20), and
	// www.example.com is one name however it was written.
	name, apex := strings.ToLower(ev.Name), ""
	if n, err := zone.ParseName(ev.Name); err == nil {
		name = n.String()
		if z, ok := t.covering(n); ok {
			apex = z.String()
		}
	}
	s.names.add(name, weight)
	s.zones.add(apex, weight)
	t.untaken[apex] += weight
	s.flows.add(Flow{Client: client, Zone: apex, Type: ev.Type.String(), Outcome: outcome}, weight)
}

// clientOf is who asked: the client a believed resolver asked for where it
// named one (D50), and the address the query came from otherwise.
func clientOf(ev *dns.Event) string {
	switch {
	case ev.For.IsSingleIP():
		return ev.For.Addr().String()
	case ev.For.IsValid():
		return ev.For.String()
	}
	return ev.Client.Addr().String()
}

// current is the slot now falls in, made if this is the first count in it. The
// one before it is cut to what is kept, and those older than a day go.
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

// View answers with the lists over a range, each at most limit long.
func (t *Tally) View(r Range, limit int) (Top, error) {
	if !slices.Contains(Ranges, r) {
		return Top{}, ErrUnknownRange
	}
	back, err := time.ParseDuration(string(r))
	if err != nil {
		return Top{}, err
	}
	now := t.now()
	since := now.Add(-back)

	t.mu.Lock()
	defer t.mu.Unlock()
	// Here as well as on a count: a server nobody asks any more still has to
	// let go of who asked it yesterday.
	t.expire(now)

	sum := newSlot(since.Truncate(slotLength))
	for _, s := range t.slots {
		if s.start.Before(sum.start) {
			continue
		}
		sum.total += s.total
		sum.estimated = sum.estimated || s.estimated
		sum.outcomes.merge(s.outcomes)
		sum.clients.merge(s.clients)
		sum.zones.merge(s.zones)
		sum.names.merge(s.names)
		sum.flows.merge(s.flows)
	}
	if sum.estimated {
		// One query of a sample stands for many, so a name asked once would be
		// listed with a count it never had.
		sum.finish()
	}
	from := sum.start
	if t.started.After(from) {
		from = t.started
	}
	return Top{
		From: from, To: now,
		Total:     int(math.Round(sum.total)),
		Estimated: sum.estimated,
		Outcomes:  sum.outcomes.top(limit, cmp.Compare[string]),
		Clients:   sum.clients.top(limit, cmp.Compare[string]),
		Zones:     sum.zones.top(limit, cmp.Compare[string]),
		Names:     sum.names.top(limit, cmp.Compare[string]),
		Flows:     sum.flows.top(limit, compareFlows),
	}, nil
}

func compareFlows(a, b Flow) int {
	return cmp.Or(cmp.Compare(a.Client, b.Client), cmp.Compare(a.Zone, b.Zone),
		cmp.Compare(a.Type, b.Type), cmp.Compare(a.Outcome, b.Outcome))
}

// slot is what was asked in one stretch of slotLength.
type slot struct {
	start     time.Time
	total     float64
	estimated bool

	outcomes, clients, zones, names table[string]
	flows                           table[Flow]
}

func newSlot(start time.Time) *slot {
	return &slot{
		start: start, outcomes: table[string]{}, clients: table[string]{},
		zones: table[string]{}, names: table[string]{}, flows: table[Flow]{},
	}
}

// finish cuts a slot to what is kept of it. The outcomes stay whole: there are
// a handful, and a rare SERVFAIL is worth knowing about.
func (s *slot) finish() {
	least := s.total / 1000
	s.clients = s.clients.cut(least)
	s.zones = s.zones.cut(least)
	s.names = s.names.cut(least)
	s.flows = s.flows.cut(least)
}

// table is how many queries each key had.
type table[K comparable] map[K]float64

func (t table[K]) add(k K, n float64) {
	t[k] += n
	if len(t) > liveKeys {
		t.halve()
	}
}

// halve makes room by taking the same amount off every key and dropping those
// it leaves nothing of (Misra and Gries, in the form Agarwal et al. give it in
// "Mergeable Summaries", 2012). Whoever asked often stays, whatever order the
// queries came in, and is undercounted by at most the total over liveKeys/2.
func (t table[K]) halve() {
	counts := slices.Sorted(maps.Values(t))
	off := counts[len(counts)-liveKeys/2-1]
	for k, n := range t {
		if n <= off {
			delete(t, k)
		} else {
			t[k] = n - off
		}
	}
}

func (t table[K]) merge(from table[K]) {
	for k, n := range from {
		t[k] += n
	}
}

// cut is a table of the keptKeys largest, leaving out those below least: a
// flood of random names is worth its zone's count and not a hundred names
// asked once. It is a new one, because a map never gives memory back.
func (t table[K]) cut(least float64) table[K] {
	keys := t.sorted(nil)
	out := table[K]{}
	for _, k := range keys[:min(len(keys), keptKeys)] {
		if t[k] >= least {
			out[k] = t[k]
		}
	}
	return out
}

// top is the largest counts, at most limit, with ties in the order of tie so
// that a list does not reshuffle between two readings.
func (t table[K]) top(limit int, tie func(a, b K) int) []Count[K] {
	keys := t.sorted(tie)
	out := make([]Count[K], 0, min(len(keys), limit))
	for _, k := range keys[:min(len(keys), limit)] {
		if n := int(math.Round(t[k])); n > 0 {
			out = append(out, Count[K]{Key: k, N: n})
		}
	}
	return out
}

// sorted is the keys, the largest count first.
func (t table[K]) sorted(tie func(a, b K) int) []K {
	return slices.SortedFunc(maps.Keys(t), func(a, b K) int {
		if c := cmp.Compare(t[b], t[a]); c != 0 || tie == nil {
			return c
		}
		return tie(a, b)
	})
}
