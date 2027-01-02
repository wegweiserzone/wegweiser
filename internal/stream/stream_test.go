package stream_test

import (
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/dns"
	"github.com/wegweiserzone/wegweiser/internal/stream"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// at is a fixed moment, so that a test controls which sampling window an
// exchange falls into instead of racing the clock.
var at = time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)

// event is one exchange, with the fields a test does not care about filled in.
func event(shape ...func(*dns.Event)) dns.Event {
	ev := dns.Event{
		At:        at,
		Latency:   250 * time.Microsecond,
		Client:    netip.MustParseAddrPort("192.0.2.50:41234"),
		Transport: dns.UDP,
		Name:      "www.example.com.",
		Type:      zone.TypeA,
		Class:     zone.ClassIN,
		Size:      100,
	}
	for _, s := range shape {
		s(&ev)
	}
	return ev
}

// next reads one exchange, failing the test rather than hanging if none comes.
func next(t *testing.T, s *stream.Subscription) dns.Event {
	t.Helper()

	select {
	case ev := <-s.Events():
		return ev
	case <-time.After(2 * time.Second):
		t.Fatal("no exchange arrived")
		return dns.Event{}
	}
}

// empty asserts that nothing is waiting, which is what a filter that excluded
// everything looks like.
func empty(t *testing.T, s *stream.Subscription) {
	t.Helper()

	select {
	case ev := <-s.Events():
		t.Fatalf("an exchange arrived that the filter excludes: %s %s", ev.Name, ev.Type)
	default:
	}
}

func subscribe(t *testing.T, h *stream.Hub, f stream.Filter) *stream.Subscription {
	t.Helper()

	s, err := h.Subscribe(f)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestHubDelivers(t *testing.T) {
	t.Parallel()

	h := stream.NewHub(stream.Options{})
	s := subscribe(t, h, stream.Filter{})

	sent := event()
	h.Observe(sent)

	got := next(t, s)
	if got.Name != sent.Name || got.Type != sent.Type || got.Client != sent.Client {
		t.Errorf("got %s %s from %s, want the exchange that was observed",
			got.Name, got.Type, got.Client)
	}
	if st := s.Stats(); st.Matched != 1 || st.Sent != 1 || st.Ratio != 1 {
		t.Errorf("stats = %+v, want one matched, one sent, no sampling", st)
	}
}

// Nobody watching has to cost nothing, because the query path pays for it
// once per query whether or not anybody ever subscribes.
func TestHubWithoutWatchers(t *testing.T) {
	t.Parallel()

	h := stream.NewHub(stream.Options{})
	h.Observe(event())
	if got := h.Watchers(); got != 0 {
		t.Errorf("watchers = %d, want 0", got)
	}
}

func TestFilters(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		filter stream.Filter
		ev     dns.Event
		want   bool
	}{
		{"the zero filter matches everything", stream.Filter{}, event(), true},

		{"a name matches itself",
			stream.Filter{Name: zone.MustParseName("www.example.com.")}, event(), true},
		{"a name matches what is below it",
			stream.Filter{Name: zone.MustParseName("example.com.")}, event(), true},
		{"a name does not match what is beside it",
			stream.Filter{Name: zone.MustParseName("example.net.")}, event(), false},
		// "notexample.com." ends with the octets of "example.com." and is not
		// below it. This is the mistake the API's own zone lookup was fixed
		// for once already.
		{"a name does not match a longer label ending the same way",
			stream.Filter{Name: zone.MustParseName("example.com.")},
			event(func(e *dns.Event) { e.Name = "www.notexample.com." }), false},
		// RFC 4343: names compare case-insensitively, and 0x20 encoding means
		// a real query is rarely all lowercase.
		{"a name matches whatever case it was asked in",
			stream.Filter{Name: zone.MustParseName("example.com.")},
			event(func(e *dns.Event) { e.Name = "WwW.ExAmPlE.cOm." }), true},
		// A dot written \. is inside a label, not between two.
		{"a dot inside a label is not a label boundary",
			stream.Filter{Name: zone.MustParseName("example.com.")},
			event(func(e *dns.Event) { e.Name = `a\.example.com.` }), false},
		{"the root matches everything",
			stream.Filter{Name: zone.Root}, event(), true},

		{"a type matches", stream.Filter{Types: []zone.RRType{zone.TypeA}}, event(), true},
		{"another type does not",
			stream.Filter{Types: []zone.RRType{zone.TypeAAAA}}, event(), false},
		{"one of several types matches",
			stream.Filter{Types: []zone.RRType{zone.TypeAAAA, zone.TypeA}}, event(), true},

		{"a response code matches",
			stream.Filter{Rcodes: []int{0}}, event(), true},
		{"looking for failures skips the successes",
			stream.Filter{Rcodes: []int{3}}, event(), false},
		{"looking for failures finds them",
			stream.Filter{Rcodes: []int{3}},
			event(func(e *dns.Event) { e.Rcode = 3 }), true},

		{"a client network matches",
			stream.Filter{Client: netip.MustParsePrefix("192.0.2.0/24")}, event(), true},
		{"another client network does not",
			stream.Filter{Client: netip.MustParsePrefix("198.51.100.0/24")}, event(), false},

		// D50: a network is watched whether its queries came directly or
		// through a resolver this server believes about them.
		{"a client a resolver named matches its network",
			stream.Filter{Client: netip.MustParsePrefix("198.51.100.0/24")},
			event(func(e *dns.Event) { e.For = netip.MustParsePrefix("198.51.100.7/32") }), true},
		{"a client a resolver named as a network matches a wider one",
			stream.Filter{Client: netip.MustParsePrefix("198.51.0.0/16")},
			event(func(e *dns.Event) { e.For = netip.MustParsePrefix("198.51.100.0/24") }), true},
		{"a network a resolver named is not one host inside it",
			stream.Filter{Client: netip.MustParsePrefix("198.51.100.7/32")},
			event(func(e *dns.Event) { e.For = netip.MustParsePrefix("198.51.100.0/24") }), false},
		{"a client a resolver named elsewhere does not match",
			stream.Filter{Client: netip.MustParsePrefix("203.0.113.0/24")},
			event(func(e *dns.Event) { e.For = netip.MustParsePrefix("198.51.100.7/32") }), false},
		{"the resolver itself still matches",
			stream.Filter{Client: netip.MustParsePrefix("192.0.2.50/32")},
			event(func(e *dns.Event) { e.For = netip.MustParsePrefix("198.51.100.7/32") }), true},

		{"every part has to match",
			stream.Filter{
				Name:  zone.MustParseName("example.com."),
				Types: []zone.RRType{zone.TypeAAAA},
			}, event(), false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := stream.NewHub(stream.Options{})
			s := subscribe(t, h, tc.filter)
			h.Observe(tc.ev)

			if tc.want {
				next(t, s)
				return
			}
			empty(t, s)
			if got := s.Stats().Matched; got != 0 {
				t.Errorf("matched = %d, want 0", got)
			}
		})
	}
}

// D9: the filter runs before anything is buffered, so a watcher looking at one
// zone gets a complete stream however busy the rest of the server is. Without
// that, a narrow filter would compete for buffer space with every query the
// watcher did not ask about.
func TestANarrowFilterStaysComplete(t *testing.T) {
	t.Parallel()

	const buffer = 8
	h := stream.NewHub(stream.Options{Buffer: buffer, MaxRate: 1_000_000})
	s := subscribe(t, h, stream.Filter{Name: zone.MustParseName("wanted.example.com.")})

	// Far more traffic than the buffer holds, of which a handful is the
	// watcher's.
	const wanted = buffer / 2
	for i := range 500 {
		if i%(500/wanted) == 0 {
			h.Observe(event(func(e *dns.Event) { e.Name = "wanted.example.com." }))
			continue
		}
		h.Observe(event(func(e *dns.Event) { e.Name = "noise.example.com." }))
	}

	st := s.Stats()
	if st.Matched != wanted || st.Sent != wanted || st.Dropped != 0 {
		t.Errorf("stats = %+v, want all %d matching exchanges sent and none dropped",
			st, wanted)
	}
}

// A watcher that is not reading loses its oldest exchanges, not its newest:
// this is a live view, and the answer to what is happening now is not the
// queries from a minute ago.
func TestASlowWatcherLosesTheOldest(t *testing.T) {
	t.Parallel()

	const buffer = 4
	h := stream.NewHub(stream.Options{Buffer: buffer, MaxRate: 1_000_000})
	s := subscribe(t, h, stream.Filter{})

	const sent = 20
	for i := range sent {
		h.Observe(event(func(e *dns.Event) { e.Size = i }))
	}

	// What is left is the tail, in order.
	var got []int
	for range buffer {
		got = append(got, next(t, s).Size)
	}
	for i, size := range got {
		if want := sent - buffer + i; size != want {
			t.Errorf("event %d is #%d, want #%d — the buffer kept the wrong end", i, size, want)
		}
	}

	if st := s.Stats(); st.Dropped != sent-buffer {
		t.Errorf("dropped = %d, want %d", st.Dropped, sent-buffer)
	}
}

// D9: sampling starts only when the filtered stream is faster than a watcher
// is meant to be sent, and what it is sampling at is part of the interface.
func TestSamplingStartsAtTheCapAndSaysSo(t *testing.T) {
	t.Parallel()

	const maxRate = 10
	h := stream.NewHub(stream.Options{Buffer: 4096, MaxRate: maxRate})
	s := subscribe(t, h, stream.Filter{})

	// One second at exactly the cap: nothing is sampled, and the stream says
	// it is showing everything.
	for range maxRate {
		h.Observe(event())
	}
	if st := s.Stats(); st.Ratio != 1 || st.Sampled != 0 || st.Sent != maxRate {
		t.Fatalf("stats = %+v at the cap, want everything sent and no sampling", st)
	}

	// One past it, in the same second, and the stream is already sampling.
	// Waiting for the second to end before deciding would send a burst whole
	// and start sampling after the traffic that needed it was over.
	h.Observe(event())
	if st := s.Stats(); st.Ratio != 2 {
		t.Fatalf("ratio = %d one exchange past the cap, want the stream to have "+
			"reacted inside its own second", st.Ratio)
	}

	// A hundred times the cap, for three seconds. The first has the allowance
	// on top of the rate, and every one after it is held at the rate.
	flood := func(sec int) uint64 {
		before := s.Stats().Sent
		for i := range maxRate * 100 {
			h.Observe(event(func(e *dns.Event) {
				e.At = at.Add(time.Duration(sec)*time.Second + time.Duration(i)*time.Millisecond)
			}))
			if got := s.Stats().Ratio; i > 20 && got == 1 {
				t.Fatalf("second %d says at %d ms that it shows everything", sec, i)
			}
		}
		return s.Stats().Sent - before
	}
	if got := flood(2); got < maxRate || got > 3*maxRate {
		t.Errorf("%d exchanges were sent in the first second of a flood, want %d to %d", got, maxRate, 3*maxRate)
	}
	for sec := 3; sec < 6; sec++ {
		if got := flood(sec); got < maxRate/3 || got > maxRate*2 {
			t.Errorf("%d exchanges were sent in second %d of a flood, want about %d", got, sec, maxRate)
		}
	}
	if got := s.Stats().Ratio; got < 50 || got > 300 {
		t.Errorf("ratio = %d at a hundred times the cap", got)
	}

	// A late one of the second before begins no second of its own.
	h.Observe(event(func(e *dns.Event) { e.At = at.Add(5*time.Second - time.Millisecond) }))
	if got := s.Stats().Ratio; got < 50 {
		t.Errorf("ratio = %d after an exchange that came late", got)
	}

	// And it stops with the flood: a quiet second is shown whole, and says so.
	before := s.Stats()
	for i := range maxRate {
		h.Observe(event(func(e *dns.Event) { e.At = at.Add(8*time.Second + time.Duration(i)*100*time.Millisecond) }))
	}
	if st := s.Stats(); st.Sampled != before.Sampled || st.Ratio != 1 {
		t.Errorf("%d of %d exchanges were left out after the flood at a ratio of %d", st.Sampled-before.Sampled, maxRate, st.Ratio)
	}

	// Nor does a clock that is put back leave the stream waiting for it.
	sent := s.Stats().Sent
	h.Observe(event(func(e *dns.Event) { e.At = at.Add(-time.Hour) }))
	if s.Stats().Sent != sent+1 {
		t.Error("nothing is shown once the clock has been put back")
	}
}

// Every watcher costs a filter evaluation on the query path, so how many there
// may be is a bound on what somebody with a credential can make the data plane
// do.
func TestWatchersAreBounded(t *testing.T) {
	t.Parallel()

	h := stream.NewHub(stream.Options{MaxWatchers: 2})
	first := subscribe(t, h, stream.Filter{})
	subscribe(t, h, stream.Filter{})

	if _, err := h.Subscribe(stream.Filter{}); err == nil {
		t.Fatal("a third watcher was allowed past a bound of two")
	}

	// Leaving makes room again.
	first.Close()
	if h.Watchers() != 1 {
		t.Errorf("watchers = %d after one left, want 1", h.Watchers())
	}
	if _, err := h.Subscribe(stream.Filter{}); err != nil {
		t.Errorf("subscribe after one left: %v", err)
	}
}

func TestCloseEndsTheStream(t *testing.T) {
	t.Parallel()

	h := stream.NewHub(stream.Options{})
	s := subscribe(t, h, stream.Filter{})

	s.Close()
	select {
	case <-s.Done():
	default:
		t.Error("Done is not closed after Close")
	}
	if h.Watchers() != 0 {
		t.Errorf("watchers = %d, want the closed one gone", h.Watchers())
	}

	// Closing twice, and observing afterwards, are both things a real caller
	// does: a handler closes on the way out while a query is still in flight.
	s.Close()
	h.Observe(event())
	empty(t, s)
}

// The query path offers exchanges from every reader goroutine at once, and a
// watcher may leave in the middle of it. Under the race detector this is the
// test that has something to find.
func TestConcurrentObserveAndClose(t *testing.T) {
	t.Parallel()

	h := stream.NewHub(stream.Options{Buffer: 16, MaxWatchers: 32})
	for range 8 {
		if _, err := h.Subscribe(stream.Filter{}); err != nil {
			t.Fatalf("subscribe: %v", err)
		}
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					h.Observe(event())
				}
			}
		}()
	}

	// Watchers come and go while the queries keep arriving.
	for range 50 {
		s, err := h.Subscribe(stream.Filter{})
		if err != nil {
			continue // the bound was reached, which is not what this tests
		}
		<-s.Events()
		s.Close()
	}
	close(stop)
	wg.Wait()
}

// Two clients taking turns are both shown however the ratio falls: an even one
// that took every nth exchange would send one of them and never the other.
func TestSamplingDoesNotFallInStepWithTheTraffic(t *testing.T) {
	t.Parallel()
	h := stream.NewHub(stream.Options{MaxRate: 100, Buffer: 4096})
	s, err := h.Subscribe(stream.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	const asked = 20_000
	for sec := range 5 {
		for i := range asked {
			h.Observe(event(func(ev *dns.Event) {
				ev.At = at.Add(time.Duration(sec) * time.Second)
				if i%2 == 0 {
					ev.Client = netip.MustParseAddrPort("192.0.2.51:41234")
				}
			}))
		}
	}

	var even int
	sent := len(s.Events())
	for range sent {
		if next(t, s).Client.Addr() == netip.MustParseAddr("192.0.2.51") {
			even++
		}
	}
	if share := float64(even) / float64(sent); share < 0.35 || share > 0.65 {
		t.Errorf("%d of %d sent came from one of two clients taking turns, want about half", even, sent)
	}
}
