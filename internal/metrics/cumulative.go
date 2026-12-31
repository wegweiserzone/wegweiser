package metrics

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	dto "github.com/prometheus/client_model/go"
)

// Cumulative is what the registry holds at one moment, as plain values under
// names of this package's choosing, for the trends of D59 to difference. It
// keeps the Prometheus types inside this package (docs/decisions/ D15).
//
// A counter of this server's own is always there, at zero before anything was
// counted. A value nothing has published, such as the process collector's on a
// system without /proc, is left out, so that "none" and "unknown" stay apart.
type Cumulative struct {
	At         time.Time
	Counters   map[string]float64
	Gauges     map[string]float64
	Histograms map[string]Histogram
}

// Histogram is a histogram summed over its series, with each bucket counted on
// its own rather than cumulatively.
type Histogram struct {
	// Bounds are the upper edges in seconds or octets, ascending, without the
	// unbounded last one.
	Bounds []float64 `json:"bounds"`
	// Counts has one more entry than Bounds: the last holds what lay above
	// the widest bound.
	Counts []uint64 `json:"counts"`
	Sum    float64  `json:"sum"`
}

// Total is how many values were observed.
func (h Histogram) Total() uint64 {
	var n uint64
	for _, c := range h.Counts {
		n += c
	}
	return n
}

// Since is what h gained after earlier, a reading of the same histogram.
func (h Histogram) Since(earlier Histogram) Histogram {
	out := Histogram{Bounds: h.Bounds, Counts: slices.Clone(h.Counts), Sum: math.Max(0, h.Sum-earlier.Sum)}
	if len(earlier.Counts) == len(h.Counts) {
		for i, was := range earlier.Counts {
			out.Counts[i] -= min(was, out.Counts[i])
		}
	}
	return out
}

// Plus is both histograms together. A bound only one of them has stays, so
// two releases with different buckets still add up.
func (h Histogram) Plus(o Histogram) Histogram {
	at := map[float64]uint64{}
	var above uint64
	out := Histogram{}
	for _, part := range []Histogram{h, o} {
		if len(part.Counts) != len(part.Bounds)+1 {
			continue
		}
		for i, b := range part.Bounds {
			at[b] += part.Counts[i]
		}
		above += part.Counts[len(part.Bounds)]
		out.Sum += part.Sum
	}
	out.Bounds = slices.Sorted(maps.Keys(at))
	for _, b := range out.Bounds {
		out.Counts = append(out.Counts, at[b])
	}
	out.Counts = append(out.Counts, above)
	return out
}

// Quantile is the value a share q of the observations lie at or below,
// interpolated linearly inside its bucket as Prometheus's histogram_quantile
// does. Above the widest bound there is no edge to interpolate to, and the
// widest bound is returned. It is false where nothing was observed.
func (h Histogram) Quantile(q float64) (float64, bool) {
	if len(h.Bounds) == 0 || len(h.Counts) != len(h.Bounds)+1 || h.Total() == 0 {
		return 0, false
	}
	rank := q * float64(h.Total())
	var below, lower float64
	for i, upper := range h.Bounds {
		n := float64(h.Counts[i])
		if below+n >= rank {
			return lower + (upper-lower)*(rank-below)/n, true
		}
		below += n
		lower = upper
	}
	return h.Bounds[len(h.Bounds)-1], true
}

// Cumulative reads every value the trends are derived from.
func (m *Metrics) Cumulative(now time.Time) (Cumulative, error) {
	gathered, err := m.reg.Gather()
	if err != nil {
		return Cumulative{}, fmt.Errorf("metrics: gather: %w", err)
	}
	f := make(map[string]*dto.MetricFamily, len(gathered))
	for _, mf := range gathered {
		f[mf.GetName()] = mf
	}

	c := Cumulative{
		At:         now,
		Counters:   map[string]float64{"dns.queries": 0, "dns.udp": 0, "dns.tcp": 0},
		Gauges:     map[string]float64{},
		Histograms: map[string]Histogram{},
	}

	for _, s := range f[namespace+"_dns_queries_total"].GetMetric() {
		n := s.GetCounter().GetValue()
		c.Counters["dns.queries"] += n
		if label(s, "transport") == "tcp" {
			c.Counters["dns.tcp"] += n
		} else {
			c.Counters["dns.udp"] += n
		}
		c.Counters["dns.rcode."+label(s, "rcode")] += n
	}
	c.Counters["dns.dropped"] = float64(totalOf(f, namespace+"_dns_queries_dropped_total"))
	c.Counters["dns.truncated"] = float64(totalOf(f, namespace+"_dns_responses_truncated_total"))
	c.Counters["dns.cookie_refusals"] = float64(totalOf(f, namespace+"_dns_cookie_refusals_total"))

	for _, key := range []string{"api.requests", "api.4xx", "api.5xx", "api.401", "api.rejected", "api.blocked"} {
		c.Counters[key] = 0
	}
	for _, s := range f[namespace+"_api_requests_total"].GetMetric() {
		n, code := s.GetCounter().GetValue(), label(s, "code")
		c.Counters["api.requests"] += n
		switch {
		case strings.HasPrefix(code, "4"):
			c.Counters["api.4xx"] += n
		case strings.HasPrefix(code, "5"):
			c.Counters["api.5xx"] += n
		}
		if code == "401" {
			c.Counters["api.401"] += n
		}
	}
	for _, s := range f[namespace+"_api_failed_sign_ins_total"].GetMetric() {
		c.Counters["api."+label(s, "answer")] = s.GetCounter().GetValue()
	}
	for _, s := range f[namespace+"_write_spent_seconds_total"].GetMetric() {
		c.Counters["write."+label(s, "on")+"_seconds"] = s.GetCounter().GetValue()
	}
	c.Counters["write.rate"] = 0
	for _, s := range f[namespace+"_write_duration_seconds"].GetMetric() {
		c.Counters["write.rate"] = float64(s.GetHistogram().GetSampleCount())
	}
	if f["process_cpu_seconds_total"] != nil {
		c.Counters["process.cpu_seconds"] = float64(totalOf(f, "process_cpu_seconds_total"))
	}

	c.Gauges["write.oldest_seconds"] = gaugeOf(f, namespace+"_write_oldest_seconds")
	c.Gauges["dns.under_load"] = gaugeOf(f, namespace+"_dns_under_load")
	c.Gauges["secondary.behind"] = gaugeSum(f, namespace+"_secondary_zones_behind")
	c.Gauges["secondary.unanswered"] = gaugeSum(f, namespace+"_secondary_zones_unanswered")
	c.Gauges["snapshot.zones"] = gaugeOf(f, namespace+"_snapshot_zones")
	c.Gauges["snapshot.records"] = gaugeOf(f, namespace+"_snapshot_records")
	for key, name := range map[string]string{
		"process.resident_bytes": "process_resident_memory_bytes",
		"process.heap_bytes":     "go_memstats_heap_alloc_bytes",
		"process.goroutines":     "go_goroutines",
		"process.open_files":     "process_open_fds",
		// D61: there only on a member that follows a cluster.
		"cluster.leader_contact_seconds": namespace + "_cluster_leader_contact_seconds",
		"cluster.unapplied_entries":      namespace + "_cluster_unapplied_entries",
	} {
		if f[name] != nil {
			c.Gauges[key] = gaugeOf(f, name)
		}
	}
	// The pause summary's top quantile is the longest of the recent pauses.
	for _, s := range f["go_gc_duration_seconds"].GetMetric() {
		for _, q := range s.GetSummary().GetQuantile() {
			if q.GetQuantile() == 1 {
				c.Gauges["process.gc_pause_max_seconds"] = q.GetValue()
			}
		}
	}
	if expiry := gaugeOf(f, namespace+"_api_certificate_expiry_timestamp_seconds"); expiry > 0 {
		c.Gauges["cert.expiry_unix"] = expiry
	}

	for key, name := range map[string]string{
		"dns.latency":   namespace + "_dns_query_duration_seconds",
		"dns.size":      namespace + "_dns_response_size_bytes",
		"api.latency":   namespace + "_api_request_duration_seconds",
		"write.latency": namespace + "_write_duration_seconds",
		"write.disk":    namespace + "_cluster_log_write_duration_seconds",
	} {
		if h, ok := merged(f[name]); ok {
			c.Histograms[key] = h
		}
	}
	return c, nil
}

// merged sums a histogram family's series, bucket by bucket, and is false for
// a family with no series at all.
func merged(family *dto.MetricFamily) (Histogram, bool) {
	series := family.GetMetric()
	if len(series) == 0 {
		return Histogram{}, false
	}

	cumulative := map[float64]uint64{}
	var counted uint64
	var sum float64
	for _, s := range series {
		h := s.GetHistogram()
		counted += h.GetSampleCount()
		sum += h.GetSampleSum()
		for _, b := range h.GetBucket() {
			if !math.IsInf(b.GetUpperBound(), 1) {
				cumulative[b.GetUpperBound()] += b.GetCumulativeCount()
			}
		}
	}

	h := Histogram{Bounds: make([]float64, 0, len(cumulative)), Sum: sum}
	for b := range cumulative {
		h.Bounds = append(h.Bounds, b)
	}
	sort.Float64s(h.Bounds)

	h.Counts = make([]uint64, 0, len(h.Bounds)+1)
	var previous uint64
	for _, bound := range h.Bounds {
		under := cumulative[bound]
		// A cumulative count that went backwards would be a broken exposition;
		// clamping keeps one bad line from producing a negative bucket.
		var n uint64
		if under > previous {
			n = under - previous
			previous = under
		}
		h.Counts = append(h.Counts, n)
	}
	var above uint64
	if counted > previous {
		above = counted - previous
	}
	h.Counts = append(h.Counts, above)
	return h, true
}

// label is the value of one of a series' labels, and empty without it.
func label(s *dto.Metric, name string) string {
	for _, l := range s.GetLabel() {
		if l.GetName() == name {
			return l.GetValue()
		}
	}
	return ""
}

// gaugeSum adds up a gauge over all its series, as the secondaries' standing
// over every secondary.
func gaugeSum(f map[string]*dto.MetricFamily, name string) float64 {
	var n float64
	for _, s := range f[name].GetMetric() {
		n += s.GetGauge().GetValue()
	}
	return n
}
