package trends

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/metrics"
)

// counted is a reading at a moment, after n queries of which bad were wrong
// names, all of them answered within a tenth of a millisecond.
func counted(at time.Time, n, bad uint64) metrics.Cumulative {
	return metrics.Cumulative{
		At:         at,
		Counters:   map[string]float64{"dns.queries": float64(n), "dns.rcode.NXDOMAIN": float64(bad)},
		Histograms: map[string]metrics.Histogram{"dns.latency": {Bounds: []float64{0.0001}, Counts: []uint64{n, 0}}},
	}
}

func TestADayAddsUpAcrossARestart(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "weg.db")
	midnight := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	eve, day := midnight.Add(-10*time.Second), midnight.Add(time.Hour)

	st := openStore(t, path)
	r, err := Open(t.Context(), st)
	if err != nil {
		t.Fatal(err)
	}
	// Ten seconds of the day before, then two readings of this one.
	r.Count(counted(eve.Add(-10*time.Second), 0, 0), counted(eve, 7, 0), map[string]float64{"example.org.": 7}, false)
	r.Count(counted(day, 7, 0), counted(day.Add(10*time.Second), 1007, 0), map[string]float64{"example.com.": 1000}, false)
	if ferr := r.Flush(t.Context()); ferr != nil {
		t.Fatalf("flush: %v", ferr)
	}
	st.Close()

	st = openStore(t, path)
	t.Cleanup(func() { st.Close() })
	if r, err = Open(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	r.Count(counted(day.Add(time.Hour), 0, 0), counted(day.Add(time.Hour+10*time.Second), 3, 3),
		map[string]float64{"example.com.": 2, "": 1}, true)

	days := r.Days(midnight.Add(-48*time.Hour), midnight.Add(24*time.Hour))
	if len(days) != 3 || days[0].Seconds != 0 || !days[2].Start.Equal(midnight) {
		t.Fatalf("days %+v, want three with nothing in the first", days)
	}
	if e := days[1]; e.Counts["dns.queries"] != 7 || e.Zones["example.org."] != 7 {
		t.Errorf("the day before holds %+v, want its own seven queries", e)
	}
	d := days[2]
	if d.Seconds != 20 || d.Counts["dns.queries"] != 1003 || d.Counts["dns.rcode.NXDOMAIN"] != 3 {
		t.Errorf("the day holds %v s and %v, want 20 s, 1003 queries and 3 wrong names", d.Seconds, d.Counts)
	}
	if d.Times["dns.latency"].Total() != 1003 {
		t.Errorf("the day timed %d answers, want 1003", d.Times["dns.latency"].Total())
	}
	if d.Zones["example.com."] != 1002 || d.Zones[""] != 1 || !d.Estimated {
		t.Errorf("the day's zones are %v, estimated %v", d.Zones, d.Estimated)
	}
}

func TestAFinishedDayKeepsItsHundredLargestZones(t *testing.T) {
	t.Parallel()
	r, st := newRecorder(t)

	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	zones := map[string]float64{}
	for i := range 150 {
		zones[fmt.Sprintf("z%03d.example.", i)] = float64(i + 1)
	}
	r.Count(counted(at, 0, 0), counted(at.Add(10*time.Second), 1, 0), zones, false)
	if got := r.Days(at, at.Add(time.Second))[0].Zones; len(got) != 150 {
		t.Errorf("the day still being counted holds %d zones, want all 150", len(got))
	}
	next := at.Add(24 * time.Hour)
	r.Count(counted(next, 0, 0), counted(next.Add(10*time.Second), 1, 0), nil, false)
	got := r.Days(at, at.Add(time.Second))[0].Zones
	if len(got) != 100 || got["z149.example."] != 150 || got["z049.example."] != 0 {
		t.Errorf("a finished day holds %d zones, want the 100 largest", len(got))
	}

	// A year on, the day's slot belongs to another one.
	year := at.Add(400 * 24 * time.Hour)
	r.Count(counted(year, 0, 0), counted(year.Add(10*time.Second), 5, 0), nil, false)
	if d := r.Days(at, at.Add(time.Second))[0]; d.Seconds != 0 {
		t.Errorf("a day whose slot was taken over still reads %+v", d)
	}
	if err := r.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rows, err := st.Trends(t.Context(), dayTier); err != nil || len(rows) != 2 {
		t.Errorf("%d days are stored (%v), want the two that hold something", len(rows), err)
	}
}
