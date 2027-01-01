package trends

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/metrics"
	"github.com/wegweiserzone/wegweiser/internal/store"
)

// Range is how far back a view reaches.
type Range string

// The ranges there are, one for each round.
const (
	Hour  Range = "1h"
	Day   Range = "1d"
	Week  Range = "7d"
	Month Range = "30d"
	Year  Range = "1y"
)

// Ranges is every range, finest first.
var Ranges = []Range{Hour, Day, Week, Month, Year}

var (
	// ErrUnknownSignal is a view asked for a signal there is not.
	ErrUnknownSignal = errors.New("trends: no such signal")
	// ErrUnknownRange is a view asked for a range there is not.
	ErrUnknownRange = errors.New("trends: no such range")
)

// round is one resolution: how long an interval is and how many are kept.
// A new interval takes the slot of the one that fell out, so a round never
// holds more than its slots.
type round struct {
	step  time.Duration
	slots int64
}

// rounds are the five of D59, finest first, one for each [Range]. The first
// lives in memory only; the others are rows of the table `trends` under their
// index.
var rounds = [...]round{
	{10 * time.Second, 360},
	{time.Minute, 1440},
	{15 * time.Minute, 672},
	{time.Hour, 744},
	{24 * time.Hour, 400},
}

// start is the beginning of the interval of round k that at falls in.
func start(at time.Time, k int) time.Time {
	step := int64(rounds[k].step / time.Second)
	secs := at.Unix()
	return time.Unix(secs-((secs%step)+step)%step, 0).UTC()
}

// slotOf is where the interval starting at s is kept in round k.
func slotOf(s time.Time, k int) int64 {
	n := s.Unix() / int64(rounds[k].step/time.Second)
	return ((n % rounds[k].slots) + rounds[k].slots) % rounds[k].slots
}

// folded is what an interval holds for one signal: the mean and the highest
// of the values put into it, and what they weigh together, which is what lets
// an interval go on after a restart rather than start again. A value weighs
// one, or what [Signal.Of] says of a share.
type folded struct {
	avg, max, weight float64
}

// interval is one slot of a round. A zero at is a slot never used.
type interval struct {
	at     time.Time
	values map[string]folded
}

type slotKey struct {
	round int
	slot  int64
}

// Recorder keeps the trends of one server. It is safe for concurrent use.
type Recorder struct {
	st store.Store

	mu     sync.Mutex
	rings  [len(rounds)][]interval
	days   [daysKept]Total
	dirty  map[slotKey]bool
	minute time.Time // the interval of the minute round last added to
}

// Open reads back what the store kept of this node's trends.
func Open(ctx context.Context, st store.Store) (*Recorder, error) {
	r := &Recorder{st: st, dirty: map[slotKey]bool{}}
	for k, rd := range rounds {
		r.rings[k] = make([]interval, rd.slots)
	}
	for k := 1; k < len(rounds); k++ {
		rows, err := st.Trends(ctx, k)
		if err != nil {
			return nil, fmt.Errorf("trends: read round %d: %w", k, err)
		}
		for _, row := range rows {
			at := start(row.At, k)
			var data encoded
			// A row that does not fit where it is kept, or cannot be read,
			// is left as a gap: it is a trend, not a record anybody relies
			// on, and the slot is written again in its turn.
			if !at.Equal(row.At) || slotOf(at, k) != int64(row.Slot) || json.Unmarshal(row.Data, &data) != nil {
				continue
			}
			iv := interval{at: at, values: make(map[string]folded, len(data.V))}
			for name, v := range data.V {
				iv.values[name] = folded{avg: v[0], max: v[1], weight: v[2]}
			}
			r.rings[k][row.Slot] = iv
		}
	}
	rows, err := st.Trends(ctx, dayTier)
	if err != nil {
		return nil, fmt.Errorf("trends: read the days: %w", err)
	}
	for _, row := range rows {
		d := Total{Start: start(row.At, dayRound)}
		i := daySlot(d.Start)
		if !d.Start.Equal(row.At) || r.days[i].Start.After(d.Start) || json.Unmarshal(row.Data, &d) != nil {
			continue
		}
		r.days[i] = d
		if i != int64(row.Slot) {
			// 0.17.0 had 400 slots, and the day that takes this one next is
			// not the one that takes the day's own.
			r.dirty[slotKey{dayTier, i}] = true
		}
	}
	return r, nil
}

// encoded is a row's data: for each signal its mean, its highest value and
// what the values that went into them weigh.
type encoded struct {
	V map[string][3]float64 `json:"v"`
}

// writeWait is how long a write waits for its turn. An import can hold the
// database for a minute, and what is measured meanwhile is worth more than the
// write, which the next one makes up for.
const writeWait = 2 * time.Second

// Add folds what one interval measured into every round. When the minute
// moves on, the intervals changed since the last write are written, the one
// that closed and the coarser ones still open, so a restart loses at most a
// minute. The point is folded in even when that write fails; the intervals
// stay to be written next time.
func (r *Recorder) Add(ctx context.Context, at time.Time, p Point) error {
	r.mu.Lock()
	var rows []store.TrendRow
	if m := start(at, 1); !r.minute.IsZero() && !m.Equal(r.minute) {
		rows = r.takeDirty()
	}
	r.minute = start(at, 1)
	for k := range rounds {
		s := start(at, k)
		i := slotOf(s, k)
		iv := &r.rings[k][i]
		if !iv.at.Equal(s) {
			*iv = interval{at: s, values: map[string]folded{}}
		}
		for name, v := range p {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			f, seen := iv.values[name]
			if !seen {
				f = folded{max: v}
			}
			w := 1.0
			s, _ := Lookup(name)
			if n, ok := p[s.Of]; ok && n > 0 {
				w = n
			}
			f.weight += w
			f.avg += (v - f.avg) * w / f.weight
			f.max = math.Max(f.max, v)
			iv.values[name] = f
		}
		if k > 0 {
			r.dirty[slotKey{k, i}] = true
		}
	}
	r.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, writeWait)
	defer cancel()
	return r.write(ctx, rows)
}

// Flush writes every interval changed since the last write.
func (r *Recorder) Flush(ctx context.Context) error {
	r.mu.Lock()
	rows := r.takeDirty()
	r.mu.Unlock()
	return r.write(ctx, rows)
}

// takeDirty encodes the intervals changed since the last write and forgets
// that they were. The caller holds the lock.
func (r *Recorder) takeDirty() []store.TrendRow {
	rows := make([]store.TrendRow, 0, len(r.dirty))
	for key := range r.dirty {
		if key.round == dayTier {
			d := r.days[key.slot]
			d.Zones = most(d.Zones)
			if b, err := json.Marshal(d); err == nil {
				rows = append(rows, store.TrendRow{Tier: dayTier, Slot: int(key.slot), At: d.Start, Data: b})
			}
			continue
		}
		iv := r.rings[key.round][key.slot]
		data := encoded{V: make(map[string][3]float64, len(iv.values))}
		for name, f := range iv.values {
			data.V[name] = [3]float64{f.avg, f.max, f.weight}
		}
		b, err := json.Marshal(data)
		if err != nil {
			// A map of finite numbers always encodes, and Add lets no
			// other kind in.
			continue
		}
		rows = append(rows, store.TrendRow{Tier: key.round, Slot: int(key.slot), At: iv.at, Data: b})
	}
	clear(r.dirty)
	return rows
}

// write stores rows in one transaction. If it fails, their slots are marked
// changed again, to be written with the next ones.
func (r *Recorder) write(ctx context.Context, rows []store.TrendRow) error {
	if len(rows) == 0 {
		return nil
	}
	err := r.st.Update(ctx, func(tx store.Tx) error {
		for _, row := range rows {
			if err := tx.PutTrend(ctx, row); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		r.mu.Lock()
		for _, row := range rows {
			r.dirty[slotKey{row.Tier, int64(row.Slot)}] = true
		}
		r.mu.Unlock()
		return fmt.Errorf("trends: write: %w", err)
	}
	return nil
}

// View is one range of the trends, every series sampled at the same steps.
type View struct {
	Range    Range
	Step     time.Duration
	From, To time.Time
	Series   []Series
}

// Series is one signal over a view's range.
type Series struct {
	Signal
	Samples []Sample
}

// Sample is one interval. A nil value is a gap: nothing was recorded then, or
// what the slot holds is from an older pass round the ring.
type Sample struct {
	At       time.Time
	Avg, Max *float64
}

// View is the range ending in the interval now falls in, for the signals
// named, or for every signal when none is.
func (r *Recorder) View(now time.Time, rng Range, names []string) (View, error) {
	k := -1
	for i, known := range Ranges {
		if rng == known {
			k = i
		}
	}
	if k < 0 {
		return View{}, fmt.Errorf("%w: %q", ErrUnknownRange, rng)
	}
	signals := Signals
	if len(names) > 0 {
		signals = make([]Signal, 0, len(names))
		for _, name := range names {
			s, ok := Lookup(name)
			if !ok {
				return View{}, fmt.Errorf("%w: %q", ErrUnknownSignal, name)
			}
			signals = append(signals, s)
		}
	}

	rd := rounds[k]
	to := start(now, k)
	from := to.Add(-time.Duration(rd.slots-1) * rd.step)
	v := View{Range: rng, Step: rd.step, From: from, To: to, Series: make([]Series, len(signals))}
	for i, s := range signals {
		v.Series[i] = Series{Signal: s, Samples: make([]Sample, rd.slots)}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	for j := range rd.slots {
		at := from.Add(time.Duration(j) * rd.step)
		iv := r.rings[k][slotOf(at, k)]
		fresh := iv.at.Equal(at)
		for i, s := range signals {
			sample := Sample{At: at}
			if f, ok := iv.values[s.Name]; fresh && ok {
				highest := f.max
				sample.Max = &highest
				if !s.Peak {
					mean := f.avg
					sample.Avg = &mean
				}
			}
			v.Series[i].Samples[j] = sample
		}
	}
	return v, nil
}

// Run reads the registry every interval and adds what changed, until ctx is
// done; then it writes what is still open. zones is asked for the queries of
// each zone since it was last asked, and whether they are an estimate. Every
// point Run derives is handed to observed as well, before it is added. A failed
// read or write is reported and the next tick goes on.
func (r *Recorder) Run(ctx context.Context, every time.Duration,
	read func(time.Time) (metrics.Cumulative, error), files func() map[string]float64,
	zones func() (map[string]float64, bool), observed func(time.Time, Point), report func(error),
) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	var prev metrics.Cumulative
	for {
		select {
		case <-ctx.Done():
			// A fresh context, because the one given is what just ended.
			flushCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err := r.Flush(flushCtx)
			cancel()
			if err != nil {
				report(err)
			}
			return
		case <-tick.C:
			// Not the time of the tick, which waited here while the last
			// point was written.
			cur, err := read(time.Now())
			if err != nil {
				report(err)
				continue
			}
			p, ok := Derive(prev, cur, files())
			last := prev
			prev = cur
			asked, estimated := zones()
			if !ok {
				continue
			}
			r.Count(last, cur, asked, estimated)
			observed(cur.At, p)
			// A write that failed for the stop is not a fault: the slots
			// stay changed, and the flush above writes them.
			if err := r.Add(ctx, cur.At, p); err != nil && ctx.Err() == nil {
				report(err)
			}
		}
	}
}
