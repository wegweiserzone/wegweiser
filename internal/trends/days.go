package trends

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/metrics"
)

// The days are kept in the table of the rounds, under the index after the
// last one, for as long as a year needs to have the one before beside it
// (docs/decisions/d67-a-year-is-compared-with-the-one-before.md).
const (
	dayRound = len(rounds) - 1
	dayTier  = len(rounds)
	daysKept = 800
	// zonesKept is how many zones a finished day holds.
	zonesKept = 100
)

// daySlot is where the day starting at s is kept.
func daySlot(s time.Time) int64 {
	n := s.Unix() / int64(rounds[dayRound].step/time.Second)
	return ((n % daysKept) + daysKept) % daysKept
}

// Total is what a day of UTC added up to
// (docs/decisions/d66-a-report-looks-back-over-whole-days.md). A round holds
// means, which do not add up; a day holds counts, which do, over days and over
// members.
type Total struct {
	Start time.Time `json:"-"`
	// Seconds is how long of the day was recorded.
	Seconds float64 `json:"seconds"`
	// Counts and Times are what the counters and histograms of
	// [metrics.Cumulative] gained, under the names they have there.
	Counts map[string]float64           `json:"counts"`
	Times  map[string]metrics.Histogram `json:"times"`
	// Zones is how many queries each zone was asked, the names in none under
	// the empty one, and Estimated whether any of it was sampled.
	Zones     map[string]float64 `json:"zones"`
	Estimated bool               `json:"estimated,omitempty"`
}

// Add adds what o holds to d, which keeps its start.
func (d *Total) Add(o *Total) {
	if d.Counts == nil {
		d.Counts, d.Times, d.Zones = map[string]float64{}, map[string]metrics.Histogram{}, map[string]float64{}
	}
	d.Seconds += o.Seconds
	for name, n := range o.Counts {
		d.Counts[name] += n
	}
	for name, h := range o.Times {
		d.Times[name] = d.Times[name].Plus(h)
	}
	for zone, n := range o.Zones {
		d.Zones[zone] += n
	}
	d.Estimated = d.Estimated || o.Estimated
}

// Count adds what happened between two readings to the day the later one falls
// in. It is written with the next intervals [Recorder.Add] writes.
func (r *Recorder) Count(prev, cur metrics.Cumulative, zones map[string]float64, estimated bool) {
	gained := Total{
		Seconds: cur.At.Sub(prev.At).Seconds(),
		Counts:  map[string]float64{}, Times: map[string]metrics.Histogram{},
		Zones: zones, Estimated: estimated,
	}
	for name, n := range cur.Counters {
		if d := n - prev.Counters[name]; d > 0 {
			gained.Counts[name] = d
		}
	}
	for name, h := range cur.Histograms {
		if g := h.Since(prev.Histograms[name]); g.Total() > 0 {
			gained.Times[name] = g
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	s := start(cur.At, dayRound)
	i := daySlot(s)
	if !r.days[i].Start.Equal(s) {
		// The day before is over, and keeps only what is stored of it.
		for j := range r.days {
			r.days[j].Zones = most(r.days[j].Zones)
		}
		r.days[i] = Total{Start: s}
	}
	r.days[i].Add(&gained)
	r.dirty[slotKey{dayTier, i}] = true
}

// Days is every day from the one from falls in to the last one before to,
// those nothing was recorded on included.
func (r *Recorder) Days(from, to time.Time) []Total {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Total
	for at := start(from, dayRound); at.Before(to); at = at.Add(rounds[dayRound].step) {
		d := Total{Start: at}
		if kept := &r.days[daySlot(at)]; kept.Start.Equal(at) {
			d.Add(kept)
		}
		out = append(out, d)
	}
	return out
}

// most is the zonesKept zones asked for most.
func most(zones map[string]float64) map[string]float64 {
	if len(zones) <= zonesKept {
		return zones
	}
	names := slices.SortedFunc(maps.Keys(zones), func(a, b string) int {
		return cmp.Or(cmp.Compare(zones[b], zones[a]), cmp.Compare(a, b))
	})
	out := make(map[string]float64, zonesKept)
	for _, name := range names[:zonesKept] {
		out[name] = zones[name]
	}
	return out
}
