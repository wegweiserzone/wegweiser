package metrics

import (
	"math"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/dns"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// What the trends are derived from is what was observed, read back as plain
// values (docs/decisions/d59-a-server-keeps-its-own-trends.md).
func TestCumulativeReadsWhatWasObserved(t *testing.T) {
	t.Parallel()

	m := New()
	answer := func(tr dns.Transport, rcode int, latency time.Duration) {
		m.Observe(dns.Event{
			At: time.Now(), Latency: latency, Transport: tr, Name: "www.example.com.",
			Type: zone.TypeA, Class: zone.ClassIN, Rcode: rcode, Size: 100,
		})
	}
	answer(dns.UDP, 0, 400*time.Microsecond)
	answer(dns.UDP, 0, 400*time.Microsecond)
	answer(dns.TCP, 3, 2*time.Millisecond) // NXDOMAIN
	m.Observe(dns.Event{Transport: dns.UDP, Dropped: true})
	m.ObserveAPI("/api/v1/zones", 200, 3*time.Millisecond, false)
	m.ObserveAPI("/api/v1/zones", 401, time.Millisecond, false)
	m.ObserveAPI("/api/v1/zones", 503, time.Millisecond, false)
	expiry := time.Unix(1_900_000_000, 0)
	m.SetCertificateSource(func() time.Time { return expiry })

	now := time.Unix(1_800_000_000, 0)
	c, err := m.Cumulative(now)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !c.At.Equal(now) {
		t.Errorf("At = %v, want %v", c.At, now)
	}

	for key, want := range map[string]float64{
		"dns.queries": 3, "dns.udp": 2, "dns.tcp": 1,
		"dns.rcode.NOERROR": 2, "dns.rcode.NXDOMAIN": 1, "dns.dropped": 1,
		"api.requests": 3, "api.4xx": 1, "api.401": 1, "api.5xx": 1,
	} {
		if got, ok := c.Counters[key]; !ok || got != want {
			t.Errorf("counter %s = %v (present %v), want %v", key, got, ok, want)
		}
	}
	if got := c.Gauges["cert.expiry_unix"]; got != float64(expiry.Unix()) {
		t.Errorf("cert.expiry_unix = %v, want %v", got, expiry.Unix())
	}

	latency, ok := c.Histograms["dns.latency"]
	if !ok {
		t.Fatal("dns.latency is missing")
	}
	if len(latency.Counts) != len(latency.Bounds)+1 {
		t.Fatalf("%d counts for %d bounds, want one above the widest", len(latency.Counts), len(latency.Bounds))
	}
	var total, underHalf uint64
	for i, n := range latency.Counts {
		total += n
		if i < len(latency.Bounds) && latency.Bounds[i] == 0.0005 {
			underHalf = n
		}
	}
	if total != 3 || underHalf != 2 {
		t.Errorf("dns.latency holds %d with %d in the 0.5 ms bucket, want 3 and 2: %+v", total, underHalf, latency)
	}
	if api := c.Histograms["api.latency"]; api.Sum < 0.004 || api.Sum > 0.006 {
		t.Errorf("api.latency sums to %v s, want 0.005", api.Sum)
	}
}

// The Go runtime's and the process's values are read under the names their
// collectors give them, which a typo here would turn into a trend of gaps.
func TestCumulativeReadsTheRuntime(t *testing.T) {
	t.Parallel()

	runtime.GC()
	c, err := New().Cumulative(time.Now())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	gauges := []string{"process.goroutines", "process.heap_bytes", "process.gc_pause_max_seconds"}
	if runtime.GOOS == "linux" {
		gauges = append(gauges, "process.resident_bytes", "process.open_files")
		if _, ok := c.Counters["process.cpu_seconds"]; !ok {
			t.Error("process.cpu_seconds is missing")
		}
	}
	for _, key := range gauges {
		if got, ok := c.Gauges[key]; !ok || got <= 0 {
			t.Errorf("gauge %s = %v (present %v), want a positive value", key, got, ok)
		}
	}
}

// Nothing counted yet and nothing published are told apart: a counter of
// this server's own reads zero from the start, while a value nobody has set
// is left out rather than read as zero.
// A point covers ten seconds, and a whole second of CPU in them is ten percent.
func TestTheCPUTimeKeepsItsFraction(t *testing.T) {
	t.Parallel()
	m := New()
	for range 50 {
		c, err := m.Cumulative(time.Now())
		if err != nil {
			t.Fatalf("Cumulative: %v", err)
		}
		spent, known := c.Counters["process.cpu_seconds"]
		if !known {
			t.Skip("the process collector does not run here")
		}
		if spent != math.Trunc(spent) {
			return
		}
		for began := time.Now(); time.Since(began) < 10*time.Millisecond; { // spends some
		}
	}
	t.Error("the CPU time was a whole number of seconds fifty times in a row")
}

func TestCumulativeLeavesOutWhatIsNotPublished(t *testing.T) {
	t.Parallel()

	c, err := New().Cumulative(time.Now())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	for _, key := range []string{"dns.queries", "dns.udp", "dns.tcp", "api.requests", "api.401", "api.rejected", "api.blocked"} {
		if got, ok := c.Counters[key]; !ok || got != 0 {
			t.Errorf("counter %s = %v (present %v), want a zero", key, got, ok)
		}
	}
	if got, ok := c.Gauges["cert.expiry_unix"]; ok {
		t.Errorf("cert.expiry_unix = %v with no certificate source", got)
	}
	if _, ok := c.Histograms["api.latency"]; ok {
		t.Error("api.latency is there before any API request")
	}
}

func TestHistogramsAddUp(t *testing.T) {
	t.Parallel()
	old := Histogram{Bounds: []float64{1, 4}, Counts: []uint64{10, 10, 0}, Sum: 30}
	finer := Histogram{Bounds: []float64{1, 2, 4}, Counts: []uint64{0, 10, 0, 2}, Sum: 50}

	got := old.Plus(finer)
	want := Histogram{Bounds: []float64{1, 2, 4}, Counts: []uint64{10, 10, 10, 2}, Sum: 80}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the sum is %+v, want %+v", got, want)
	}
	if none := (Histogram{}).Plus(old); !reflect.DeepEqual(none, old) {
		t.Errorf("nothing and %+v gave %+v", old, none)
	}
	if median, ok := got.Quantile(0.5); !ok || median != 1.6 {
		t.Errorf("the median is %v (%v), want 1.6", median, ok)
	}
	if highest, _ := got.Quantile(0.99); highest != 4 {
		t.Errorf("a rank above every bound gave %v, want the widest one", highest)
	}
	if _, ok := got.Since(got).Quantile(0.5); ok {
		t.Error("a histogram that gained nothing has a median")
	}
}
