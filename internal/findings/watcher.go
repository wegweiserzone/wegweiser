package findings

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/store"
	"github.com/wegweiserzone/wegweiser/internal/trends"
)

// How long findings are kept, and how many at most (D60). KeepFor is as long as
// the days of a report are (D67), and also how far back GET /findings reaches.
const (
	KeepFor    = 800 * 24 * time.Hour
	keepAtMost = 2000
)

// window is a signal's last hour, for the rules that compare with it.
type window struct {
	v       [hourPoints]float64
	n, next int
}

func (w *window) add(v float64) {
	w.v[w.next] = v
	w.next = (w.next + 1) % len(w.v)
	w.n = min(w.n+1, len(w.v))
}

// stats is the mean of the hour and its standard deviation.
func (w *window) stats() (mean, sd float64) {
	for _, v := range w.v[:w.n] {
		mean += v
	}
	mean /= float64(w.n)
	for _, v := range w.v[:w.n] {
		sd += (v - mean) * (v - mean)
	}
	return mean, math.Sqrt(sd / float64(w.n))
}

// state is where one rule stands: the values in a row it has held for, the
// calm ones in a row since, and the finding it has open.
type state struct {
	hour *window // for a rule judged against the signal's normal

	streak   int
	started  time.Time
	first    float64
	worst    float64
	severity string
	summary  string
	usual    *float64

	calm      int
	calmSince time.Time

	open    *Finding
	dirty   bool
	written time.Time
}

// Watcher finds what is wrong in the points a member measures and keeps the
// findings in its store. It is safe for concurrent use.
type Watcher struct {
	st store.Store

	mu      sync.Mutex
	last    time.Time
	states  []state // one for each rule, in the order of rules
	pending []Finding
}

// Open starts watching. A finding a stop left open is ended at the last time
// it was written as still holding: what happened while the member was down is
// not known.
func Open(ctx context.Context, st store.Store) (*Watcher, error) {
	w := &Watcher{st: st, states: make([]state, len(rules))}
	for i, r := range rules {
		if r.normal {
			w.states[i].hour = &window{}
		}
	}

	// Nothing ends this late, so this is what is still open.
	left, err := st.Findings(ctx, time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		return nil, fmt.Errorf("findings: read what was open: %w", err)
	}
	if len(left) == 0 {
		return w, nil
	}
	err = st.Update(ctx, func(tx store.Tx) error {
		for i := range left {
			seen := left[i].Seen
			left[i].Ended = &seen
			if perr := tx.PutFinding(ctx, &left[i]); perr != nil {
				return perr
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("findings: end what a stop left open: %w", err)
	}
	return w, nil
}

// writeWait is how long a write waits for its turn. A write that hangs is one
// of the things to find, and the next point must not wait for it.
const writeWait = 2 * time.Second

// Observe judges one point. A finding is written when it starts, when it gets
// worse, once a minute while it lasts and when it ends. A point no later than
// the last one, which only a clock going back makes, is left out. A server that
// stops still has the finding written, so ctx ending does not end the write.
func (w *Watcher) Observe(ctx context.Context, at time.Time, p trends.Point) error {
	w.mu.Lock()
	if !w.last.IsZero() && !at.After(w.last) {
		w.mu.Unlock()
		return nil
	}
	w.last = at
	for i, r := range rules {
		w.judge(&w.states[i], r, at, p)
	}
	writes := w.pending
	w.pending = nil
	opened := make([]*state, 0)
	for i := range w.states {
		s := &w.states[i]
		if s.dirty && s.open != nil {
			writes = append(writes, *s.open)
			opened = append(opened, s)
			s.dirty, s.written = false, at
		}
	}
	w.mu.Unlock()

	if len(writes) == 0 {
		return nil
	}
	// The store gives a new finding its id even in a write it then rolls
	// back, so what to retry is kept as it was before.
	before := slices.Clone(writes)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeWait)
	defer cancel()
	err := w.st.Update(ctx, func(tx store.Tx) error {
		for i := range writes {
			if err := tx.PutFinding(ctx, &writes[i]); err != nil {
				return err
			}
		}
		return tx.PruneFindings(ctx, at.Add(-KeepFor), keepAtMost)
	})

	w.mu.Lock()
	defer w.mu.Unlock()
	ended := len(writes) - len(opened)
	if err != nil {
		// What failed is written with the next point.
		for _, s := range opened {
			s.dirty = true
		}
		w.pending = append(w.pending, before[:ended]...)
		return fmt.Errorf("findings: write: %w", err)
	}
	for i, s := range opened {
		if s.open != nil && s.open.ID == 0 {
			s.open.ID = writes[ended+i].ID
		}
	}
	return nil
}

// judge moves one rule on by one point. The caller holds the lock.
func (w *Watcher) judge(s *state, r rule, at time.Time, p trends.Point) {
	v, ok := p[r.signal]
	ok = ok && !math.IsNaN(v) && !math.IsInf(v, 0)
	severity, usual := "", (*float64)(nil)
	if ok {
		severity, usual = r.judge(v, p, s.hour)
	}

	if severity == "" {
		// A value missing, or fine, is calm. Only a calm value teaches the
		// hour what normal is, so that an attack never becomes its normal.
		s.streak = 0
		if ok && s.hour != nil {
			s.hour.add(v)
		}
		if s.open == nil {
			return
		}
		if s.calm == 0 {
			s.calmSince = at
		}
		s.calm++
		if s.calm >= calmPoints {
			since := s.calmSince
			s.open.Ended = &since
			w.pending = append(w.pending, *s.open)
			s.open, s.calm, s.dirty = nil, 0, false
		}
		return
	}
	s.calm = 0

	if s.open != nil {
		s.open.Seen = at
		if worse(r, v, s.open.Peak) {
			s.open.Peak = v
			s.open.Summary = r.say(v, p, s.open.Usual)
		}
		if rank(severity) > rank(s.open.Severity) {
			s.open.Severity, s.dirty = severity, true
		}
		if at.Sub(s.written) >= time.Minute {
			s.dirty = true
		}
		return
	}

	if s.streak == 0 {
		s.started, s.first, s.worst, s.severity, s.usual = at, v, v, severity, usual
		s.summary = r.say(v, p, usual)
	} else {
		if worse(r, v, s.worst) {
			s.worst, s.summary = v, r.say(v, p, s.usual)
		}
		if rank(severity) > rank(s.severity) {
			s.severity = severity
		}
	}
	s.streak++
	if s.streak < r.after {
		return
	}
	s.open = &Finding{
		Rule: r.name, Signal: r.signal, Severity: s.severity, Summary: s.summary,
		Started: s.started, Seen: at, Value: s.first, Peak: s.worst, Usual: s.usual,
	}
	s.streak, s.dirty = 0, true
}

func worse(r rule, v, than float64) bool {
	if r.lower {
		return v < than
	}
	return v > than
}

// Active is what is wrong now, the critical first, then the oldest first.
func (w *Watcher) Active() []Finding {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []Finding
	for i := range w.states {
		if f := w.states[i].open; f != nil {
			out = append(out, *f)
		}
	}
	slices.SortFunc(out, func(a, b Finding) int {
		return cmp.Or(rank(b.Severity)-rank(a.Severity), a.Started.Compare(b.Started))
	})
	return out
}

// Since is every finding open now or ended at since or later, newest first,
// with those still open as they stand now rather than as last written.
func (w *Watcher) Since(ctx context.Context, since time.Time) ([]Finding, error) {
	stored, err := w.st.Findings(ctx, since)
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	live := map[int64]Finding{}
	var out []Finding
	for i := range w.states {
		if f := w.states[i].open; f != nil {
			if f.ID == 0 {
				out = append(out, *f)
			} else {
				live[f.ID] = *f
			}
		}
	}
	for i := range w.pending {
		if f := &w.pending[i]; f.ID == 0 && f.Ended != nil && !f.Ended.Before(since) {
			out = append(out, *f)
		}
	}
	for i := range stored {
		if now, ok := live[stored[i].ID]; ok {
			stored[i] = now
		}
		out = append(out, stored[i])
	}
	slices.SortStableFunc(out, func(a, b Finding) int { return b.Started.Compare(a.Started) })
	return out, nil
}
