package trends

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/metrics"
	"github.com/wegweiserzone/wegweiser/internal/store"
	"github.com/wegweiserzone/wegweiser/internal/store/sqlite"
)

// openStore is a migrated database in a directory of the test's own.
func openStore(t *testing.T, path string) store.Store {
	t.Helper()
	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: path})
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return st
}

func newRecorder(t *testing.T) (*Recorder, store.Store) {
	t.Helper()
	st := openStore(t, filepath.Join(t.TempDir(), "weg.db"))
	t.Cleanup(func() { st.Close() })
	r, err := Open(t.Context(), st)
	if err != nil {
		t.Fatalf("open the recorder: %v", err)
	}
	return r, st
}

func add(t *testing.T, r *Recorder, at time.Time, p Point) {
	t.Helper()
	if err := r.Add(t.Context(), at, p); err != nil {
		t.Fatalf("add at %v: %v", at, err)
	}
}

func view(t *testing.T, r *Recorder, now time.Time, rng Range, names ...string) View {
	t.Helper()
	v, err := r.View(now, rng, names)
	if err != nil {
		t.Fatalf("view %s: %v", rng, err)
	}
	return v
}

func last(v View) Sample {
	s := v.Series[0].Samples
	return s[len(s)-1]
}

func TestAMinuteFoldsTheTenSecondPoints(t *testing.T) {
	t.Parallel()
	r, _ := newRecorder(t)

	for i := range 6 {
		add(t, r, t0.Add(time.Duration(i)*10*time.Second), Point{"dns.queries": float64(i + 1)})
	}
	got := last(view(t, r, t0.Add(50*time.Second), Day, "dns.queries"))
	if !got.At.Equal(t0) || got.Avg == nil || *got.Avg != 3.5 || got.Max == nil || *got.Max != 6 {
		t.Errorf("the minute at %v reads %+v, want avg 3.5 and max 6 at %v", got.At, got, t0)
	}
}

func TestAShareWeighsByTheAnswersItIsOf(t *testing.T) {
	t.Parallel()
	r, _ := newRecorder(t)

	// A thousand good answers, then three intervals with one wrong name each.
	add(t, r, t0, Point{"dns.queries": 100, "dns.nxdomain": 0})
	for i := range 3 {
		add(t, r, t0.Add(time.Duration(i+1)*10*time.Second), Point{"dns.queries": 0.1, "dns.nxdomain": 100})
	}
	got := last(view(t, r, t0, Year, "dns.nxdomain"))
	if want := 100 * 3.0 / 1003; got.Avg == nil || math.Abs(*got.Avg-want) > 1e-9 || *got.Max != 100 {
		t.Errorf("the day reads %v, want %v%% NXDOMAIN on average and 100%% at most", *got.Avg, want)
	}
}

func TestAViewHasOneSampleForEveryStep(t *testing.T) {
	t.Parallel()
	r, _ := newRecorder(t)

	now := t0.Add(90 * time.Second)
	v := view(t, r, now, Day)
	if len(v.Series) != len(Signals) {
		t.Errorf("%d series, want every signal's %d", len(v.Series), len(Signals))
	}
	s := v.Series[0].Samples
	if len(s) != 1440 || v.Step != time.Minute {
		t.Fatalf("%d samples a %v apart, want 1440 a minute apart", len(s), v.Step)
	}
	if want := t0.Add(time.Minute); !s[len(s)-1].At.Equal(want) || !v.To.Equal(want) {
		t.Errorf("the last sample is at %v and To %v, want the minute %v is in", s[len(s)-1].At, v.To, want)
	}
	if !v.From.Equal(s[0].At) || !s[1].At.Equal(s[0].At.Add(time.Minute)) {
		t.Errorf("From %v, first two samples at %v and %v", v.From, s[0].At, s[1].At)
	}
}

func TestAStaleSlotReadsAsAGap(t *testing.T) {
	t.Parallel()
	r, _ := newRecorder(t)

	add(t, r, t0, Point{"dns.queries": 7})
	// A day later the minute of t0 is the slot the current minute takes,
	// and what it still holds is a day old.
	v := view(t, r, t0.Add(24*time.Hour), Day, "dns.queries")
	for _, s := range v.Series[0].Samples {
		if s.Avg != nil || s.Max != nil {
			t.Fatalf("the sample at %v reads %v, want a gap", s.At, *s.Avg)
		}
	}
}

func TestTheTrendsOutliveARestart(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "weg.db")

	st := openStore(t, path)
	r, err := Open(t.Context(), st)
	if err != nil {
		t.Fatal(err)
	}
	add(t, r, t0, Point{"dns.queries": 4})
	add(t, r, t0.Add(time.Minute), Point{"dns.queries": 8})
	if ferr := r.Flush(t.Context()); ferr != nil {
		t.Fatalf("flush: %v", ferr)
	}
	st.Close()

	st = openStore(t, path)
	t.Cleanup(func() { st.Close() })
	r, err = Open(t.Context(), st)
	if err != nil {
		t.Fatal(err)
	}
	now := t0.Add(time.Minute)
	day := view(t, r, now, Day, "dns.queries").Series[0].Samples
	if a, b := day[len(day)-2], day[len(day)-1]; a.Avg == nil || *a.Avg != 4 || b.Avg == nil || *b.Avg != 8 {
		t.Errorf("after a restart the last two minutes read %+v and %+v, want 4 and 8", a, b)
	}
	// The interval of the week round that was still open goes on where it
	// stopped rather than starting again.
	add(t, r, t0.Add(2*time.Minute), Point{"dns.queries": 12})
	week := last(view(t, r, t0.Add(2*time.Minute), Week, "dns.queries"))
	if week.Avg == nil || *week.Avg != 8 || *week.Max != 12 {
		t.Errorf("the quarter hour reads %+v after a restart, want avg 8 and max 12", week)
	}
	// The ten-second round is memory only.
	for _, s := range view(t, r, now, Hour, "dns.queries").Series[0].Samples {
		if s.Avg != nil {
			t.Fatalf("the hour round kept %v at %v across a restart", *s.Avg, s.At)
		}
	}
}

func TestTheTableNeverGrowsPastItsSlots(t *testing.T) {
	t.Parallel()
	r, st := newRecorder(t)

	// Six hours and a minute apart, so the points land on every slot of
	// the minute round, and 3200 of them run past 400 days.
	at := t0
	for range 3200 {
		add(t, r, at, Point{"dns.queries": 1})
		at = at.Add(6*time.Hour + time.Minute)
	}
	if err := r.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}

	total := 0
	for tier, want := range map[int]int{1: 1440, 2: 672, 3: 744, 4: 400} {
		rows, err := st.Trends(t.Context(), tier)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) > want {
			t.Errorf("round %d holds %d rows, more than its %d slots", tier, len(rows), want)
		}
		total += len(rows)
	}
	if rows, err := st.Trends(t.Context(), 1); err != nil || len(rows) != 1440 {
		t.Errorf("the minute round holds %d rows, want every slot taken", len(rows))
	}
	if total > 3256 {
		t.Errorf("%d rows, want 3256 at most", total)
	}
}

func TestAnUnknownSignalIsRefused(t *testing.T) {
	t.Parallel()
	r, _ := newRecorder(t)

	if _, err := r.View(t0, Hour, []string{"dns.qeuries"}); !errors.Is(err, ErrUnknownSignal) {
		t.Errorf("an unknown signal gave %v, want ErrUnknownSignal", err)
	}
	if _, err := r.View(t0, "2h", nil); !errors.Is(err, ErrUnknownRange) {
		t.Errorf("an unknown range gave %v, want ErrUnknownRange", err)
	}
}

func TestAViewEncodesWithoutNaN(t *testing.T) {
	t.Parallel()
	r, _ := newRecorder(t)

	add(t, r, t0, Point{"dns.queries": math.NaN(), "dns.udp": math.Inf(1), "dns.p99": 3})
	v := view(t, r, t0, Hour, "dns.queries", "dns.udp", "dns.p99")
	if _, err := json.Marshal(v); err != nil {
		t.Fatalf("encode: %v", err)
	}
	if got := last(v); got.Avg != nil {
		t.Errorf("a NaN was kept as %v", *got.Avg)
	}
	// A quantile has a highest value and no average (D59).
	if p99 := v.Series[2].Samples[len(v.Series[2].Samples)-1]; p99.Avg != nil || p99.Max == nil || *p99.Max != 3 {
		t.Errorf("dns.p99 reads %+v, want a max of 3 and no average", p99)
	}
}

// What was asked while a point was being written belongs to the time until the
// next one is read, and not to the ten seconds of a tick that has waited.
func TestAPointCarriesTheTimeItWasReadAt(t *testing.T) {
	t.Parallel()
	r, _ := newRecorder(t)

	const held = 300 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	var late time.Duration
	reads := 0
	read := func(at time.Time) (metrics.Cumulative, error) {
		late = max(late, time.Since(at))
		reads++
		if reads == 4 {
			cancel()
		}
		return metrics.Cumulative{At: at}, nil
	}
	r.Run(ctx, 10*time.Millisecond, read, func() map[string]float64 { return nil },
		func() (map[string]float64, bool) { return nil, false },
		func(time.Time, Point) { time.Sleep(held) },
		func(err error) { t.Errorf("reported: %v", err) })
	if late > held/2 {
		t.Errorf("a point was read with a time %s old", late)
	}
}

// Somebody else's write can take a minute. The points go on meanwhile, and what
// was not written is kept for the next time.
func TestAddDoesNotWaitForALongWrite(t *testing.T) {
	t.Parallel()
	r, st := newRecorder(t)
	add(t, r, t0, Point{"dns.queries": 1})

	holding, let := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- st.Update(context.Background(), func(store.Tx) error {
			close(holding)
			<-let
			return nil
		})
	}()
	<-holding
	began := time.Now()
	if err := r.Add(t.Context(), t0.Add(time.Minute), Point{"dns.queries": 2}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Add = %v, want it to give up on the write", err)
	}
	if took := time.Since(began); took > 8*time.Second {
		t.Errorf("Add took %s, want it to give up before the next point is due", took)
	}
	close(let)
	if err := <-done; err != nil {
		t.Fatalf("the long write: %v", err)
	}

	add(t, r, t0.Add(2*time.Minute), Point{"dns.queries": 3})
	if rows, err := st.Trends(t.Context(), 1); err != nil || len(rows) != 2 {
		t.Errorf("the minute round holds %d rows (%v), want the one given up on as well", len(rows), err)
	}
}

func TestRunRecordsUntilStopped(t *testing.T) {
	t.Parallel()
	r, st := newRecorder(t)

	var reads atomic.Int64
	ctx, cancel := context.WithCancel(t.Context())
	read := func(time.Time) (metrics.Cumulative, error) {
		n := reads.Add(1)
		if n == 20 {
			cancel()
		}
		// A second of server time per tick, whatever the ticker says, so
		// that all of it falls in one minute and nothing is written before
		// the stop.
		return metrics.Cumulative{
			At:       t0.Add(time.Duration(n) * time.Second),
			Counters: map[string]float64{"dns.queries": float64(n * 50)},
		}, nil
	}
	var observed []Point
	done := make(chan struct{})
	go func() {
		r.Run(ctx, time.Millisecond, read, func() map[string]float64 { return nil },
			func() (map[string]float64, bool) { return map[string]float64{"example.com.": 50}, false },
			func(at time.Time, p Point) {
				if !at.Equal(t0.Add(time.Duration(len(observed)+2) * time.Second)) {
					t.Errorf("observed a point at %v, out of step", at)
				}
				observed = append(observed, p)
			},
			func(err error) { t.Errorf("reported: %v", err) })
		close(done)
	}()
	<-done

	// The first read has nothing to be a rate against; every one after it is
	// a point, and every point is observed.
	if n := int(reads.Load()) - 1; len(observed) != n {
		t.Errorf("observed %d points, want %d", len(observed), n)
	} else if q := observed[n-1]["dns.queries"]; q != 50 {
		t.Errorf("the last point observed has %v queries a second, want 50", q)
	}

	got := last(view(t, r, t0.Add(time.Duration(reads.Load())*time.Second), Hour, "dns.queries"))
	if got.Avg == nil || *got.Avg != 50 {
		t.Errorf("the last ten seconds read %+v, want 50 queries a second", got)
	}
	// The day counts the same queries, and takes the zones with the counters.
	day := r.Days(t0, t0.Add(time.Second))[0]
	if n := float64(len(observed) * 50); day.Counts["dns.queries"] != n || day.Zones["example.com."] != n {
		t.Errorf("the day holds %v and %v, want %v queries in each", day.Counts, day.Zones, n)
	}
	// Stopping wrote what was still open.
	if rows, err := st.Trends(t.Context(), 4); err != nil || len(rows) != 1 {
		t.Errorf("the day round holds %d rows (%v) after a stop, want 1", len(rows), err)
	}
}
