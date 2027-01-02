package traffic

import (
	"context"
	"fmt"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/dns"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// inExample is a server holding example.com and nothing else.
func inExample(n zone.Name) (zone.Name, bool) {
	apex := zone.MustParseName("example.com.")
	return apex, n.IsSubDomainOf(apex)
}

// clock is a time a test moves.
type clock struct{ at time.Time }

func (c *clock) now() time.Time { return c.at }

func tally(t *testing.T) (*Tally, *clock) {
	t.Helper()
	c := &clock{at: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)}
	ta, err := New(inExample, c.now)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	return ta, c
}

func asked(client, name string, rcode int) dns.Event {
	return dns.Event{
		Client: netip.AddrPortFrom(netip.MustParseAddr(client), 5353),
		Name:   name, Type: zone.TypeA, Rcode: rcode,
	}
}

func view(t *testing.T, ta *Tally, r Range, limit int) Top {
	t.Helper()
	top, err := ta.View(r, limit)
	if err != nil {
		t.Fatalf("view %s: %v", r, err)
	}
	return top
}

func TestTheListsSayWhoAskedForWhat(t *testing.T) {
	t.Parallel()
	ta, _ := tally(t)
	behind := asked("192.0.2.53", "www.example.com.", 0)
	behind.For = netip.MustParsePrefix("10.0.0.7/32")
	network := asked("192.0.2.53", "www.example.com.", 0)
	network.For = netip.MustParsePrefix("10.1.0.0/24")
	silent := dns.Event{Client: netip.MustParseAddrPort("192.0.2.9:1"), Dropped: true}
	ta.count([]dns.Event{
		asked("192.0.2.1", "www.example.com.", 0),
		asked("192.0.2.1", "WwW.eXample.com.", 0), // 0x20: the same name
		asked("192.0.2.1", "nope.example.com.", 3),
		asked("192.0.2.2", "elsewhere.invalid.", 5),
		behind, network, silent,
	}, 7)

	top := view(t, ta, "1h", 10)
	if top.Total != 7 || top.Estimated {
		t.Errorf("total %d, estimated %v, want 7 counted one by one", top.Total, top.Estimated)
	}
	want := func(list string, got []Count[string], key string, n int) {
		t.Helper()
		for _, c := range got {
			if c.Key == key {
				if c.N != n {
					t.Errorf("%s: %q has %d, want %d", list, key, c.N, n)
				}
				return
			}
		}
		t.Errorf("%s: no %q in %v", list, key, got)
	}
	want("clients", top.Clients, "192.0.2.1", 3)
	want("clients", top.Clients, "10.0.0.7", 1)
	want("clients", top.Clients, "10.1.0.0/24", 1)
	want("names", top.Names, "www.example.com.", 4)
	want("zones", top.Zones, "example.com.", 5)
	want("zones", top.Zones, "", 1)
	want("outcomes", top.Outcomes, "NOERROR", 4)
	want("outcomes", top.Outcomes, Dropped, 1)
	if first := top.Flows[0]; first.N != 2 ||
		first.Key != (Flow{Client: "192.0.2.1", Zone: "example.com.", Type: "A", Outcome: "NOERROR"}) {
		t.Errorf("first flow %+v, want 192.0.2.1 asking example.com for A twice", first)
	}
	if one := view(t, ta, "1h", 1); len(one.Clients) != 1 || one.Clients[0].Key != "192.0.2.1" {
		t.Errorf("clients cut to one: %v, want the largest", one.Clients)
	}
}

// The day is a promise about how long an address is held, so it has to go
// whether or not anybody asks anything afterwards.
func TestTheZonesAreHandedOverOnce(t *testing.T) {
	t.Parallel()
	ta, _ := tally(t)
	ta.count([]dns.Event{asked("192.0.2.1", "a.example.com.", 0), asked("192.0.2.1", "elsewhere.invalid.", 5)}, 2)
	ta.count([]dns.Event{asked("192.0.2.1", "b.example.com.", 0)}, 10)

	zones, estimated := ta.TakeZones()
	if len(zones) != 2 || zones["example.com."] != 11 || zones[""] != 1 || !estimated {
		t.Errorf("got %v, estimated %v, want 11 for example.com and 1 for no zone, estimated", zones, estimated)
	}
	if zones, estimated = ta.TakeZones(); len(zones) != 0 || estimated {
		t.Errorf("the second time gave %v, estimated %v, want nothing", zones, estimated)
	}
}

func TestAClientIsForgottenAfterADay(t *testing.T) {
	t.Parallel()
	ta, c := tally(t)
	ta.count([]dns.Event{asked("192.0.2.1", "www.example.com.", 0)}, 1)

	c.at = c.at.Add(30 * time.Minute)
	if got := view(t, ta, "15m", 10); got.Total != 0 {
		t.Errorf("15m holds %d queries, want none from half an hour ago", got.Total)
	}
	if got := view(t, ta, "1h", 10); got.Total != 1 {
		t.Errorf("1h holds %d queries, want the one from half an hour ago", got.Total)
	}

	c.at = c.at.Add(keepFor)
	if got := view(t, ta, "24h", 10); got.Total != 0 || len(got.Clients) != 0 {
		t.Errorf("after a day: %+v, want nothing", got)
	}
	if len(ta.slots) != 0 {
		t.Errorf("%d slots still held after a day", len(ta.slots))
	}
}

func TestAViewBeginsWhereCountingDid(t *testing.T) {
	t.Parallel()
	ta, c := tally(t)
	start := c.at
	c.at = c.at.Add(20 * time.Minute)
	if got := view(t, ta, "24h", 10); !got.From.Equal(start) {
		t.Errorf("24h from %v, want the start at %v", got.From, start)
	}
	if got := view(t, ta, "15m", 10); !got.From.Equal(start.Add(5 * time.Minute)) {
		t.Errorf("15m from %v, want a quarter of an hour back", got.From)
	}
	if _, err := ta.View("7d", 10); err == nil {
		t.Error("7d was answered, want a refusal: nothing is kept that long")
	}
}

// A random subdomain flood brings a new name with every query. The lists stay
// bounded, whoever sends it stays in them, and its zone carries the count.
func TestAFloodOfRandomNamesStaysBounded(t *testing.T) {
	t.Parallel()
	ta, c := tally(t)
	const rounds, each = 100, 1000
	for i := range rounds {
		batch := make([]dns.Event, 0, each)
		for j := range each {
			client := "192.0.2.66"
			if j%2 == 0 { // the other half from addresses seen once
				client = netip.AddrFrom4([4]byte{10, byte(i), byte(j >> 8), byte(j)}).String()
			}
			name := fmt.Sprintf("x%d-%d.example.com.", i, j)
			if j%10 == 1 {
				name = "www.example.com."
			}
			batch = append(batch, asked(client, name, 3))
		}
		ta.count(batch, each)
	}
	s := ta.slots[0]
	if len(s.names) > liveKeys || len(s.clients) > liveKeys {
		t.Fatalf("%d names and %d clients held, want at most %d", len(s.names), len(s.clients), liveKeys)
	}

	c.at = c.at.Add(slotLength)
	ta.count([]dns.Event{asked("192.0.2.1", "www.example.com.", 0)}, 1) // finishes the slot
	top := view(t, ta, "1h", MaxLimit)
	const total = rounds * each
	slack := total/(liveKeys/2) + 1
	near := func(what string, got Count[string], key string, n int) {
		t.Helper()
		if got.Key != key || got.N > n+1 || got.N < n-slack {
			t.Errorf("%s: %+v, want %s with %d, low by %d at most", what, got, key, n, slack)
		}
	}
	near("clients", top.Clients[0], "192.0.2.66", total/2)
	near("names", top.Names[0], "www.example.com.", total/10+1)
	near("zones", top.Zones[0], "example.com.", total+1)
	if len(top.Names) != 1 {
		t.Errorf("%d names listed, want only the one asked for more than once", len(top.Names))
	}
}

// Past sampleRate the counts are scaled back up, and the total is exact.
// A second can end between an exchange being passed on and being read. Nothing
// was left out then, and the lists are no estimate.
func TestAnExchangeStillOnItsWayIsNotLeftOut(t *testing.T) {
	t.Parallel()
	ta, _ := tally(t)
	for range 3 {
		ta.Observe(asked("192.0.2.1", "www.example.com.", 0))
	}
	ta.take([]dns.Event{<-ta.sub.Events(), <-ta.sub.Events()})
	if top := view(t, ta, "15m", 10); top.Estimated || top.Total != 2 {
		t.Errorf("total %d, estimated %v with two of three read; want 2 that were counted", top.Total, top.Estimated)
	}
	ta.take([]dns.Event{<-ta.sub.Events()})
	if top := view(t, ta, "15m", 10); top.Estimated || top.Total != 3 {
		t.Errorf("total %d, estimated %v with all three read; want 3 that were counted", top.Total, top.Estimated)
	}
}

func TestAFloodIsScaledBackUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ta, err := New(inExample, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		ctx, stop := context.WithCancel(t.Context())
		go ta.Run(ctx)

		const seconds, each = 5, 20 * sampleRate
		for range seconds {
			for i := range each {
				client := "192.0.2.66"
				if i%4 == 0 {
					client = "192.0.2.1"
				}
				name := "www.example.com."
				if i%2 == 0 {
					name = fmt.Sprintf("x%d.example.com.", i)
				}
				ev := asked(client, name, 0)
				ev.At = time.Now()
				ta.Observe(ev)
				if i%500 == 0 {
					synctest.Wait()
				}
			}
			time.Sleep(time.Second)
			synctest.Wait()
		}
		top := view(t, ta, "15m", 10)
		if top.Total != seconds*each || !top.Estimated {
			t.Errorf("total %d, estimated %v, want exactly %d and a warning", top.Total, top.Estimated, seconds*each)
		}
		if len(top.Names) != 1 {
			t.Errorf("names %v, want only the one asked for more than once", top.Names)
		}
		if len(top.Clients) != 2 || top.Clients[0].Key != "192.0.2.66" {
			t.Fatalf("clients %v, want both, the louder one first", top.Clients)
		}
		if share := float64(top.Clients[0].N) / float64(top.Total); share < 0.70 || share > 0.80 {
			t.Errorf("the louder client has %.0f%% of the queries, want about 75%%", share*100)
		}
		stop()
		synctest.Wait()
	})
}

// BenchmarkObserve is what the lists cost the query path, from every reader at
// once and far past what is counted one by one.
func BenchmarkObserve(b *testing.B) {
	ta, err := New(inExample, time.Now)
	if err != nil {
		b.Fatal(err)
	}
	go ta.Run(b.Context())
	ev := asked("192.0.2.66", "www.example.com.", 0)
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		ev := ev
		ev.At = time.Now()
		for pb.Next() {
			ta.Observe(ev)
		}
	})
}

// BenchmarkCount is a second of the most that is counted one by one, every
// name a new one, which happens on a goroutine of its own.
func BenchmarkCount(b *testing.B) {
	ta, err := New(inExample, time.Now)
	if err != nil {
		b.Fatal(err)
	}
	batch := make([]dns.Event, sampleRate)
	n := 0
	for b.Loop() {
		for i := range batch {
			n++
			batch[i] = asked("192.0.2.66", fmt.Sprintf("x%d.example.com.", n), 3)
		}
		ta.count(batch, sampleRate)
	}
}

// A machine may start with its clock a month ahead and have it put right.
func TestAClientOfAClockThatWasAheadIsForgotten(t *testing.T) {
	t.Parallel()
	ta, c := tally(t)
	right := c.at
	c.at = right.AddDate(0, 1, 0)
	ta.count([]dns.Event{asked("192.0.2.77", "www.example.com.", 0)}, 1)
	c.at = right
	ta.count([]dns.Event{asked("192.0.2.1", "www.example.com.", 0)}, 1)
	if top := view(t, ta, "24h", 10); len(top.Clients) != 1 || top.Clients[0].Key != "192.0.2.1" {
		t.Errorf("clients %+v, want the one of today", top.Clients)
	}
}
