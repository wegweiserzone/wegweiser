package trends

import (
	"math"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/metrics"
)

var t0 = time.Unix(1_800_000_000, 0).UTC()

// reading is a Cumulative at t0 plus the given seconds, with nothing in it
// but what the test puts there.
func reading(after float64, counters map[string]float64) metrics.Cumulative {
	return metrics.Cumulative{
		At:         t0.Add(time.Duration(after * float64(time.Second))),
		Counters:   counters,
		Gauges:     map[string]float64{},
		Histograms: map[string]metrics.Histogram{},
	}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestARateIsTheDifferenceOverTheInterval(t *testing.T) {
	t.Parallel()

	prev := reading(0, map[string]float64{"dns.queries": 100, "api.requests": 7, "process.cpu_seconds": 2})
	cur := reading(10, map[string]float64{"dns.queries": 150, "api.requests": 9, "process.cpu_seconds": 3})

	p, ok := Derive(prev, cur, nil)
	if !ok {
		t.Fatal("two readings ten seconds apart gave no point")
	}
	for name, want := range map[string]float64{"dns.queries": 5, "api.requests": 0.2, "process.cpu": 10} {
		if !near(p[name], want) {
			t.Errorf("%s = %v, want %v", name, p[name], want)
		}
	}
}

func TestAQuantileIsInterpolatedInItsBucket(t *testing.T) {
	t.Parallel()

	bounds := []float64{0.001, 0.002, 0.005}
	prev := reading(0, map[string]float64{})
	prev.Histograms["dns.latency"] = metrics.Histogram{Bounds: bounds, Counts: []uint64{4, 0, 0, 0}}
	cur := reading(10, map[string]float64{})
	cur.Histograms["dns.latency"] = metrics.Histogram{Bounds: bounds, Counts: []uint64{4, 10, 0, 0}}

	p, ok := Derive(prev, cur, nil)
	if !ok {
		t.Fatal("no point")
	}
	// Only what fell in this interval counts: ten answers, all between 1 and
	// 2 ms, so the median sits halfway.
	if !near(p["dns.p50"], 1.5) {
		t.Errorf("dns.p50 = %v ms, want 1.5", p["dns.p50"])
	}

	// Beyond the widest bound there is no edge to interpolate to, so the
	// widest bound is the honest answer: at least that slow.
	cur.Histograms["dns.latency"] = metrics.Histogram{Bounds: bounds, Counts: []uint64{4, 0, 0, 10}}
	p, _ = Derive(prev, cur, nil)
	if !near(p["dns.p99"], 5) {
		t.Errorf("dns.p99 above every bound = %v ms, want 5", p["dns.p99"])
	}
}

func TestAQuietIntervalHasNoSharesAndNoQuantiles(t *testing.T) {
	t.Parallel()

	same := map[string]float64{"dns.queries": 10, "dns.rcode.NOERROR": 10}
	prev, cur := reading(0, same), reading(10, same)
	h := metrics.Histogram{Bounds: []float64{0.001}, Counts: []uint64{10, 0}}
	prev.Histograms["dns.latency"], cur.Histograms["dns.latency"] = h, h

	p, ok := Derive(prev, cur, nil)
	if !ok {
		t.Fatal("no point")
	}
	if p["dns.queries"] != 0 {
		t.Errorf("dns.queries = %v, want 0", p["dns.queries"])
	}
	for _, name := range []string{"dns.noerror", "dns.p50", "dns.p99"} {
		if v, there := p[name]; there {
			t.Errorf("%s = %v in an interval nothing was asked in", name, v)
		}
	}
}

func TestTheFirstReadAndAResetAreGaps(t *testing.T) {
	t.Parallel()

	cur := reading(10, map[string]float64{"dns.queries": 5})
	if _, ok := Derive(metrics.Cumulative{}, cur, nil); ok {
		t.Error("a first reading gave a point")
	}
	prev := reading(0, map[string]float64{"dns.queries": 50})
	if _, ok := Derive(prev, cur, nil); ok {
		t.Error("a counter that went backwards gave a point")
	}
	if _, ok := Derive(cur, cur, nil); ok {
		t.Error("two readings at the same moment gave a point")
	}
}

func TestGaugesAndFilesAreTakenAsTheyAre(t *testing.T) {
	t.Parallel()

	prev := reading(0, map[string]float64{})
	cur := reading(10, map[string]float64{})
	cur.Gauges["process.resident_bytes"] = 1 << 20
	cur.Gauges["dns.under_load"] = 1
	cur.Gauges["cluster.leader_contact_seconds"] = 0.25
	cur.Gauges["cluster.unapplied_entries"] = 3
	cur.Gauges["cert.expiry_unix"] = float64(cur.At.Add(36 * time.Hour).Unix())

	p, ok := Derive(prev, cur, map[string]float64{"storage.free": 42, "storage.free_share": 12.5})
	if !ok {
		t.Fatal("no point")
	}
	for name, want := range map[string]float64{
		"process.resident": 1 << 20, "dns.under_load": 100, "cert.days": 1.5, "storage.free": 42,
		"storage.free_share": 12.5, "cluster.contact": 250, "cluster.unapplied": 3,
	} {
		if !near(p[name], want) {
			t.Errorf("%s = %v, want %v", name, p[name], want)
		}
	}
	if _, there := p["process.heap"]; there {
		t.Error("a gauge that was not read became a value")
	}
}

// Every value Derive can produce is a signal there is, so nothing it
// computes is dropped on the way to a view.
func TestEveryDerivedValueIsASignal(t *testing.T) {
	t.Parallel()

	m := metrics.New()
	m.SetFollowingSource(func() (metrics.Following, bool) {
		return metrics.Following{Contact: time.Second, Heard: true, Unapplied: 1}, true
	})
	prev, err := m.Cumulative(t0)
	if err != nil {
		t.Fatal(err)
	}
	m.ObserveWrite(time.Millisecond, time.Millisecond, time.Millisecond)
	m.ObserveLogWrite(time.Millisecond)
	cur, err := m.Cumulative(t0.Add(10 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	p, _ := Derive(prev, cur, map[string]float64{
		"storage.database": 1, "storage.raft": 1, "storage.free": 1, "storage.free_share": 1,
	})
	for name := range p {
		if _, ok := Lookup(name); !ok {
			t.Errorf("Derive produced %s, which is no signal", name)
		}
	}
}

// The three parts are means, so that together they are how long a write took
// on average, and an interval without a write has none of them.
func TestTheTimeOfAWriteIsSplit(t *testing.T) {
	t.Parallel()

	m := metrics.New()
	m.SetOldestWriteSource(func() time.Duration { return 12 * time.Second })
	at := func(after time.Duration) metrics.Cumulative {
		t.Helper()
		c, err := m.Cumulative(t0.Add(after))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	start := at(0)
	m.ObserveWrite(30*time.Millisecond, 10*time.Millisecond, 5*time.Millisecond)
	m.ObserveWrite(10*time.Millisecond, 20*time.Millisecond, 5*time.Millisecond)
	m.ObserveLogWrite(4 * time.Millisecond)
	wrote := at(10 * time.Second)

	p, ok := Derive(start, wrote, nil)
	if !ok {
		t.Fatal("no point")
	}
	for name, want := range map[string]float64{
		"write.rate": 0.2, "write.queue": 20, "write.log": 15, "write.work": 5, "write.oldest": 12,
	} {
		if !near(p[name], want) {
			t.Errorf("%s = %v, want %v", name, p[name], want)
		}
	}
	for name, atMost := range map[string]float64{"write.p50": 50, "write.p99": 50, "write.disk": 5} {
		if got := p[name]; got <= 0 || got > atMost {
			t.Errorf("%s = %v, want something up to %v", name, got, atMost)
		}
	}

	p, _ = Derive(wrote, at(20*time.Second), nil)
	if got, there := p["write.rate"]; !there || got != 0 {
		t.Errorf("without a write write.rate = %v (present %v), want a zero", got, there)
	}
	for _, name := range []string{"write.queue", "write.log", "write.work", "write.p99", "write.disk"} {
		if got, there := p[name]; there {
			t.Errorf("without a write %s = %v, want nothing", name, got)
		}
	}
}
