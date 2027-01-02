package findings

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/store"
	"github.com/wegweiserzone/wegweiser/internal/store/sqlite"
	"github.com/wegweiserzone/wegweiser/internal/trends"
)

var t0 = time.Unix(1_800_000_000, 0).UTC()

func openStore(t *testing.T) store.Store {
	t.Helper()
	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(t.TempDir(), "weg.db")})
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func open(t *testing.T, st store.Store) *Watcher {
	t.Helper()
	w, err := Open(t.Context(), st)
	if err != nil {
		t.Fatalf("open the watcher: %v", err)
	}
	return w
}

// feeder hands a watcher one point every ten seconds, as weg serve does.
type feeder struct {
	t *testing.T
	w *Watcher
	i int
}

func (f *feeder) at() time.Time { return t0.Add(time.Duration(f.i) * 10 * time.Second) }

func (f *feeder) feed(n int, p trends.Point) {
	f.t.Helper()
	for range n {
		f.i++
		if err := f.w.Observe(f.t.Context(), f.at(), p); err != nil {
			f.t.Fatalf("observe point %d: %v", f.i, err)
		}
	}
}

func only(t *testing.T, w *Watcher) Finding {
	t.Helper()
	active := w.Active()
	if len(active) != 1 {
		t.Fatalf("active = %+v, want one finding", active)
	}
	return active[0]
}

func none(t *testing.T, w *Watcher, why string) {
	t.Helper()
	if active := w.Active(); len(active) != 0 {
		t.Fatalf("%s, yet active = %+v", why, active)
	}
}

func TestCertificateRule(t *testing.T) {
	t.Parallel()
	f := &feeder{t: t, w: open(t, openStore(t))}
	f.feed(1, trends.Point{"cert.days": 30})
	none(t, f.w, "a certificate a month from expiring is fine")

	f.feed(1, trends.Point{"cert.days": 10})
	if got := only(t, f.w); got.Rule != "cert.expiring" || got.Severity != Warn {
		t.Errorf("ten days left: %+v, want a warning at once", got)
	}
	f.feed(1, trends.Point{"cert.days": 2})
	if got := only(t, f.w); got.Severity != Crit || got.Peak != 2 || !strings.Contains(got.Summary, "2 days") {
		t.Errorf("two days left: %+v, want the same finding turned critical, saying 2 days", got)
	}
}

func TestStorageRule(t *testing.T) {
	t.Parallel()
	const gib = 1 << 30
	for _, c := range []struct {
		name  string
		p     trends.Point
		wants string
	}{
		{"plenty", trends.Point{"storage.free_share": 50, "storage.free": 50 * gib}, ""},
		{"under ten percent", trends.Point{"storage.free_share": 8, "storage.free": 50 * gib}, Warn},
		{"under a gibibyte", trends.Point{"storage.free_share": 50, "storage.free": gib / 2}, Warn},
		{"under two percent", trends.Point{"storage.free_share": 1, "storage.free": 5 * gib}, Crit},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := &feeder{t: t, w: open(t, openStore(t))}
			f.feed(1, c.p)
			if c.wants == "" {
				none(t, f.w, "enough is free")
				return
			}
			if got := only(t, f.w); got.Rule != "storage.low" || got.Severity != c.wants {
				t.Errorf("%+v, want storage.low at %s", got, c.wants)
			}
		})
	}
}

// A write that hangs holds the database, and is what these findings are for.
func TestAStuckWriteTurnsCriticalWhileItHoldsTheDatabase(t *testing.T) {
	t.Parallel()
	st := openStore(t)
	f := &feeder{t: t, w: open(t, st)}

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
	for _, oldest := range []float64{15, 35} {
		f.i++
		err := f.w.Observe(t.Context(), f.at(), trends.Point{"write.oldest": oldest})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Observe = %v, want it to give up on the write", err)
		}
	}
	if took := time.Since(began); took > 16*time.Second {
		t.Errorf("two points took %s, want each judged before the next is due", took)
	}
	if got := only(t, f.w); got.Rule != "write.stuck" || got.Severity != Crit {
		t.Errorf("%+v, want write.stuck and critical", got)
	}

	close(let)
	if err := <-done; err != nil {
		t.Fatalf("the long write: %v", err)
	}
	f.feed(1, trends.Point{"write.oldest": 0})
	if kept, err := st.Findings(t.Context(), t0); err != nil || len(kept) != 1 || kept[0].Severity != Crit {
		t.Errorf("the store holds %+v (%v), want the finding written once it could be", kept, err)
	}
}

func TestStreakForSecondaries(t *testing.T) {
	t.Parallel()
	f := &feeder{t: t, w: open(t, openStore(t))}
	f.feed(59, trends.Point{"secondary.behind": 2})
	none(t, f.w, "a secondary behind for under ten minutes is catching up")
	f.feed(1, trends.Point{"secondary.behind": 2})
	if got := only(t, f.w); got.Rule != "secondary.behind" || got.Severity != Warn {
		t.Errorf("%+v, want secondary.behind after ten minutes", got)
	}
}

// A secondary that is ahead answers, and is as far from in step as one that is
// behind: it waits for serials this server will take a while to reach.
func TestASecondaryThatIsAheadIsFound(t *testing.T) {
	t.Parallel()
	f := &feeder{t: t, w: open(t, openStore(t))}
	f.feed(60, trends.Point{"secondary.behind": 0, "secondary.ahead": 1, "secondary.unanswered": 0})
	if got := only(t, f.w); got.Rule != "secondary.ahead" || got.Severity != Warn {
		t.Errorf("%+v, want secondary.ahead after ten minutes", got)
	}
}

func TestDeviationNeedsFloorAndBaseline(t *testing.T) {
	t.Parallel()

	t.Run("not before the hour has thirty values", func(t *testing.T) {
		t.Parallel()
		f := &feeder{t: t, w: open(t, openStore(t))}
		f.feed(20, trends.Point{"dns.p99": 0.4})
		f.feed(3, trends.Point{"dns.p99": 12})
		none(t, f.w, "a member with too short an hour has no normal yet")
	})

	t.Run("above its normal and above the floor", func(t *testing.T) {
		t.Parallel()
		f := &feeder{t: t, w: open(t, openStore(t))}
		f.feed(60, trends.Point{"dns.p99": 0.4})
		f.feed(3, trends.Point{"dns.p99": 4})
		none(t, f.w, "4 ms is ten times its normal, but under the 5 ms floor")

		f.feed(2, trends.Point{"dns.p99": 12})
		none(t, f.w, "two values in a row are not yet three")
		f.feed(1, trends.Point{"dns.p99": 12})
		got := only(t, f.w)
		if got.Rule != "unusual.dns.p99" || got.Signal != "dns.p99" || got.Severity != Warn || got.Value != 12 {
			t.Errorf("%+v, want a deviation of dns.p99 at 12, a warning", got)
		}
		if got.Usual == nil || *got.Usual > 1 {
			t.Errorf("usual = %v, want what the hour held, under 1 ms", got.Usual)
		}
		if !got.Started.Equal(f.at().Add(-20 * time.Second)) {
			t.Errorf("started %v, want the first of the three values, %v", got.Started, f.at().Add(-20*time.Second))
		}
	})
}

// TestNoisyBaseline: within four standard deviations of a restless hour is
// still its normal.
func TestNoisyBaseline(t *testing.T) {
	t.Parallel()
	f := &feeder{t: t, w: open(t, openStore(t))}
	for range 30 {
		f.feed(1, trends.Point{"dns.p99": 6})
		f.feed(1, trends.Point{"dns.p99": 8})
	}
	f.feed(3, trends.Point{"dns.p99": 10})
	none(t, f.w, "10 ms is within four deviations of an hour between 6 and 8")
	f.feed(3, trends.Point{"dns.p99": 12})
	only(t, f.w)
}

// TestAGapIsNoZero: an hour with nothing asked has no latency, and that does
// not make its normal lower.
func TestAGapIsNoZero(t *testing.T) {
	t.Parallel()
	f := &feeder{t: t, w: open(t, openStore(t))}
	f.feed(60, trends.Point{"dns.p99": 10})
	f.feed(300, trends.Point{"dns.queries": 0})
	f.feed(3, trends.Point{"dns.p99": 12})
	if got := only(t, f.w); got.Usual == nil || *got.Usual != 10 {
		t.Errorf("%+v, want 12 found unusual against an hour of 10", got)
	}
}

func TestFlatBaseline(t *testing.T) {
	t.Parallel()
	f := &feeder{t: t, w: open(t, openStore(t))}
	f.feed(60, trends.Point{"dns.queries": 100})
	f.feed(3, trends.Point{"dns.queries": 100})
	none(t, f.w, "the value it always has is not unusual")
	f.feed(3, trends.Point{"dns.queries": 101})
	if got := only(t, f.w); got.Signal != "dns.queries" {
		t.Errorf("%+v, want dns.queries above an hour that never moved", got)
	}
}

func TestFindingClearsAfterFiveCalmMinutes(t *testing.T) {
	t.Parallel()
	st := openStore(t)
	f := &feeder{t: t, w: open(t, st)}
	f.feed(60, trends.Point{"dns.p99": 0.4})
	f.feed(3, trends.Point{"dns.p99": 12})
	id := only(t, f.w).ID

	// Nothing asked, so no latency: that is calm, not a gap that keeps it open.
	f.feed(1, trends.Point{"dns.queries": 0})
	calmFrom := f.at()
	f.feed(28, trends.Point{"dns.queries": 0})
	only(t, f.w)
	f.feed(1, trends.Point{"dns.queries": 0})
	none(t, f.w, "five calm minutes end it")

	got, err := f.w.Since(t.Context(), t0)
	if err != nil || len(got) != 1 || got[0].ID != id || got[0].Ended == nil || !got[0].Ended.Equal(calmFrom) {
		t.Fatalf("since = %+v, %v, want the finding ended where it stopped holding, %v", got, err, calmFrom)
	}
	if stored, err := st.Findings(t.Context(), t0); err != nil || len(stored) != 1 || stored[0].Ended == nil {
		t.Errorf("stored = %+v, %v, want it written ended", stored, err)
	}
}

func TestBaselineIsFrozenWhileDeviating(t *testing.T) {
	t.Parallel()
	f := &feeder{t: t, w: open(t, openStore(t))}
	f.feed(60, trends.Point{"dns.p99": 0.4})
	f.feed(40, trends.Point{"dns.p99": 12})
	f.feed(30, trends.Point{"dns.p99": 0.4})
	none(t, f.w, "five calm minutes end it")

	// Had the hour taken the twelves in, they would be its normal by now.
	f.feed(3, trends.Point{"dns.p99": 12})
	if got := only(t, f.w); got.Usual == nil || *got.Usual > 1 {
		t.Errorf("%+v, want the twelves found unusual again, against an hour under 1 ms", got)
	}
}

func TestPeakIsTheWorst(t *testing.T) {
	t.Parallel()
	f := &feeder{t: t, w: open(t, openStore(t))}
	for _, days := range []float64{10, 8, 9} {
		f.feed(1, trends.Point{"cert.days": days})
	}
	if got := only(t, f.w); got.Peak != 8 || got.Value != 10 {
		t.Errorf("%+v, want value 10, where it started, and peak 8, the fewest days", got)
	}

	g := &feeder{t: t, w: open(t, openStore(t))}
	g.feed(60, trends.Point{"api.p99": 20})
	for _, ms := range []float64{400, 900, 600} {
		g.feed(1, trends.Point{"api.p99": ms})
	}
	if got := only(t, g.w); got.Peak != 900 {
		t.Errorf("%+v, want peak 900, the slowest", got)
	}
}

func TestClockGoingBackIsIgnored(t *testing.T) {
	t.Parallel()
	f := &feeder{t: t, w: open(t, openStore(t))}
	f.feed(1, trends.Point{"cert.days": 2})
	f.i -= 100
	f.feed(40, trends.Point{"cert.days": 300})
	if got := only(t, f.w); got.Severity != Crit {
		t.Errorf("%+v, want the finding untouched by points from before it", got)
	}
}

func TestOpenClosesWhatARestartLeftOpen(t *testing.T) {
	t.Parallel()
	st := openStore(t)
	f := &feeder{t: t, w: open(t, st)}
	f.feed(7, trends.Point{"cert.days": 2}) // a minute after it started, so it is written again
	first := only(t, f.w)

	again := &feeder{t: t, w: open(t, st), i: f.i + 30}
	none(t, again.w, "a finding of a run that ended is not open in the next")
	got, err := again.w.Since(t.Context(), t0)
	if err != nil || len(got) != 1 || got[0].ID != first.ID || got[0].Ended == nil {
		t.Fatalf("since = %+v, %v, want the old finding ended", got, err)
	}
	if want := t0.Add(70 * time.Second); !got[0].Ended.Equal(want) {
		t.Errorf("ended %v, want %v, the last time it was written as still holding", got[0].Ended, want)
	}

	again.feed(1, trends.Point{"cert.days": 2})
	if now := only(t, again.w); now.ID == first.ID {
		t.Errorf("the certificate still expires, but no new finding started: %+v", now)
	}
}

// failing is a store whose writes are rolled back while fail is set, after
// everything in them has run, so that a new finding is given an id that does
// not last.
type failing struct {
	store.Store
	fail bool
}

func (f *failing) Update(ctx context.Context, fn func(store.Tx) error) error {
	return f.Store.Update(ctx, func(tx store.Tx) error {
		if err := fn(tx); err != nil || !f.fail {
			return err
		}
		return errors.New("the disk is full")
	})
}

func TestAFailedWriteIsWrittenLater(t *testing.T) {
	t.Parallel()
	st := &failing{Store: openStore(t), fail: true}
	f := &feeder{t: t, w: open(t, st)}
	f.i++
	if err := f.w.Observe(t.Context(), f.at(), trends.Point{"cert.days": 2}); err == nil {
		t.Fatal("a write that failed was not reported")
	}
	only(t, f.w)

	// It ends while the store still refuses, and is then written once, ended.
	for range calmPoints {
		f.i++
		if err := f.w.Observe(t.Context(), f.at(), trends.Point{"cert.days": 300}); err == nil {
			t.Fatal("a write to a store that refuses it was not reported")
		}
	}
	st.fail = false
	f.feed(1, trends.Point{"cert.days": 300})
	stored, err := st.Findings(t.Context(), t0)
	if err != nil || len(stored) != 1 || stored[0].Ended == nil || stored[0].Severity != Crit {
		t.Errorf("stored = %+v, %v, want the one finding, ended", stored, err)
	}
}

// D61: a member that has not heard from its leader for more than 500 ms, three
// values in a row, is a warning, and for more than 5 seconds a critical one.
func TestLeaderContactRule(t *testing.T) {
	t.Parallel()
	f := &feeder{t: t, w: open(t, openStore(t))}
	f.feed(5, trends.Point{"cluster.contact": 150})
	f.feed(3, trends.Point{"cluster.contact": 500})
	none(t, f.w, "heartbeats arrive as often as they should")

	f.feed(2, trends.Point{"cluster.contact": 600})
	none(t, f.w, "two late values are not yet three")
	f.feed(1, trends.Point{"cluster.contact": 600})
	if got := only(t, f.w); got.Rule != "cluster.contact" || got.Severity != Warn ||
		got.Summary != "The leader has not been heard from for 600 ms" {
		t.Errorf("%+v, want a warning that the leader has not been heard from for 600 ms", got)
	}

	f.feed(1, trends.Point{"cluster.contact": 6200})
	if got := only(t, f.w); got.Severity != Crit || got.Summary != "The leader has not been heard from for 6.2 s" {
		t.Errorf("%+v, want it critical, for 6.2 s", got)
	}

	f.feed(calmPoints, trends.Point{})
	none(t, f.w, "a member that became the leader has nobody to hear from")
}

// D64: a write that hangs is a finding while it hangs, and not once it is over.
func TestAStuckWriteRule(t *testing.T) {
	t.Parallel()
	f := &feeder{t: t, w: open(t, openStore(t))}
	f.feed(5, trends.Point{"write.oldest": 9.5})
	none(t, f.w, "a large import takes a while")

	f.feed(1, trends.Point{"write.oldest": 14})
	if got := only(t, f.w); got.Rule != "write.stuck" || got.Severity != Warn ||
		got.Summary != "A write has been under way for 14 s" {
		t.Errorf("%+v, want a warning at once, about 14 s", got)
	}
	f.feed(2, trends.Point{"write.oldest": 34})
	if got := only(t, f.w); got.Severity != Crit {
		t.Errorf("%+v, want it critical after 34 s", got)
	}
	f.feed(calmPoints, trends.Point{"write.oldest": 0})
	none(t, f.w, "nothing is under way any more")
}

func TestALogDiskRule(t *testing.T) {
	t.Parallel()
	f := &feeder{t: t, w: open(t, openStore(t))}
	f.feed(2, trends.Point{"write.disk": 240})
	f.feed(1, trends.Point{"write.disk": 8})
	none(t, f.w, "two slow values are not yet three")

	f.feed(3, trends.Point{"write.disk": 240})
	if got := only(t, f.w); got.Rule != "write.disk" || got.Severity != Warn ||
		got.Summary != "The disk takes 240 ms to keep the cluster's log" {
		t.Errorf("%+v, want a warning that the disk takes 240 ms", got)
	}
}

// On a server asked a few times a minute, one wrong name is all of the
// answers of its ten seconds.
func TestAShareOfNextToNothingIsNoDeviation(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		signal  string
		queries float64
		found   bool
	}{
		{"dns.nxdomain", 0.1, false},
		{"dns.refused", 0.1, false},
		{"dns.nxdomain", 5, true},
		// The server's own failure, however few it was asked.
		{"dns.servfail", 0.1, true},
	} {
		f := &feeder{t: t, w: open(t, openStore(t))}
		f.feed(minPoints, trends.Point{c.signal: 0, "dns.queries": c.queries})
		f.feed(inARow, trends.Point{c.signal: 100, "dns.queries": c.queries})
		if got := len(f.w.Active()) == 1; got != c.found {
			t.Errorf("%s at 100%% of %v answers a second: found = %v, want %v", c.signal, c.queries, got, c.found)
		}
	}
}

// The point that starts a finding may be the last before the server stops.
func TestAFindingIsWrittenWhileTheServerStops(t *testing.T) {
	t.Parallel()
	st := openStore(t)
	w := open(t, st)
	stopping, stop := context.WithCancel(t.Context())
	stop()
	if err := w.Observe(stopping, t0, trends.Point{"cert.days": 2}); err != nil {
		t.Fatalf("observe: %v", err)
	}
	if got, err := w.Since(t.Context(), t0.Add(-time.Hour)); err != nil || len(got) != 1 {
		t.Errorf("the database has %+v, %v, want the finding", got, err)
	}
}
