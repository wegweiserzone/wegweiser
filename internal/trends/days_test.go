package trends

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/metrics"
	"github.com/wegweiserzone/wegweiser/internal/store"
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

	// Two years on the day is still there, and then its slot is another's.
	for _, on := range []struct {
		days  int
		there bool
	}{{2 * 365, true}, {800, false}} {
		later := at.AddDate(0, 0, on.days)
		r.Count(counted(later, 0, 0), counted(later.Add(10*time.Second), 5, 0), nil, false)
		if d := r.Days(at, at.Add(time.Second))[0]; (d.Seconds > 0) != on.there {
			t.Errorf("%d days on, the day reads %v s, there: %v", on.days, d.Seconds, on.there)
		}
	}
	if err := r.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rows, err := st.Trends(t.Context(), dayTier); err != nil || len(rows) != 3 {
		t.Errorf("%d days are stored (%v), want the three that hold something", len(rows), err)
	}
}

// 0.17.0 kept 400 days in as many slots (D67).
func TestTheDaysOfAnOlderVersionAreMoved(t *testing.T) {
	t.Parallel()
	_, st := newRecorder(t)
	first := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	const kept = 400
	want := 0.0
	if err := st.Update(t.Context(), func(tx store.Tx) error {
		for i := range kept {
			at := first.AddDate(0, 0, i)
			want += float64(i + 1)
			if err := tx.PutTrend(t.Context(), store.TrendRow{
				Tier: dayTier, Slot: int(at.Unix() / 86400 % kept), At: at,
				Data: fmt.Appendf(nil, `{"seconds":86400,"counts":{"dns.queries":%d},"times":{},"zones":{}}`, i+1),
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	last := first.AddDate(0, 0, kept-1)
	for _, start := range []string{"the first start", "the next one"} {
		r, err := Open(t.Context(), st)
		if err != nil {
			t.Fatal(err)
		}
		got := 0.0
		for i, d := range r.Days(first, last.AddDate(0, 0, 1)) {
			if d.Seconds == 0 {
				t.Errorf("%s has lost day %d", start, i)
			}
			got += d.Counts["dns.queries"]
		}
		if got != want {
			t.Errorf("%s reads %v queries, want %v", start, got, want)
		}
		// The last day goes on, and what the older version left of it is not
		// what the next start reads. The days after it take the slots the older
		// ones were moved from.
		at := last.Add(12 * time.Hour)
		r.Count(counted(at, 0, 0), counted(at.Add(10*time.Second), 1000, 0), nil, false)
		want += 1000
		for i := range kept {
			at := last.AddDate(0, 0, i+1)
			r.Count(counted(at, 0, 0), counted(at.Add(10*time.Second), 1, 0), nil, false)
		}
		if err := r.Flush(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}
