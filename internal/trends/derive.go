package trends

import (
	"math"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/metrics"
)

// Point is what one interval measured, by signal name. A signal the interval
// says nothing about, such as an error share while nothing was asked, is not
// in it.
type Point map[string]float64

// rates are the signals that are a counter of the same name per second.
var rates = []string{
	"dns.queries", "dns.udp", "dns.tcp", "dns.dropped", "dns.truncated", "dns.cookie_refusals",
	"api.requests", "api.4xx", "api.5xx", "api.401",
	"api.rejected", "api.blocked",
	"write.rate",
}

// shares are the response codes a signal is the share of the answers of.
var shares = map[string]string{
	"dns.noerror":  "dns.rcode.NOERROR",
	"dns.nxdomain": "dns.rcode.NXDOMAIN",
	"dns.servfail": "dns.rcode.SERVFAIL",
	"dns.refused":  "dns.rcode.REFUSED",
}

// gauges are read as they are, times a factor into the signal's unit.
var gauges = map[string]struct {
	from   string
	factor float64
}{
	"dns.under_load":       {"dns.under_load", 100},
	"secondary.behind":     {"secondary.behind", 1},
	"secondary.unanswered": {"secondary.unanswered", 1},
	"process.resident":     {"process.resident_bytes", 1},
	"process.heap":         {"process.heap_bytes", 1},
	"process.goroutines":   {"process.goroutines", 1},
	"process.open_files":   {"process.open_files", 1},
	"process.gc_pause":     {"process.gc_pause_max_seconds", 1000},
	"snapshot.zones":       {"snapshot.zones", 1},
	"snapshot.records":     {"snapshot.records", 1},
	"cluster.contact":      {"cluster.leader_contact_seconds", 1000},
	"cluster.unapplied":    {"cluster.unapplied_entries", 1},
	"write.oldest":         {"write.oldest_seconds", 1},
}

// Derive is what happened between two readings. It is false when there is
// nothing to say: for the first reading, which has nothing before it, and
// after a counter went backwards, which only a restart of what counts does.
// Either is a gap rather than a spike or a dip that never happened.
func Derive(prev, cur metrics.Cumulative, files map[string]float64) (Point, bool) {
	if prev.At.IsZero() || !cur.At.After(prev.At) {
		return nil, false
	}
	for name, n := range cur.Counters {
		if was, ok := prev.Counters[name]; ok && n < was {
			return nil, false
		}
	}
	secs := cur.At.Sub(prev.At).Seconds()
	delta := func(name string) (float64, bool) {
		n, ok := cur.Counters[name]
		was, wasOK := prev.Counters[name]
		if !ok || !wasOK {
			return 0, false
		}
		return n - was, true
	}

	p := Point{}
	for _, name := range rates {
		if d, ok := delta(name); ok {
			p[name] = d / secs
		}
	}
	if d, ok := delta("process.cpu_seconds"); ok {
		p["process.cpu"] = d / secs * 100
	}

	if answered, ok := delta("dns.queries"); ok && answered > 0 {
		for signal, rcode := range shares {
			// A response code nobody was answered with has no series yet,
			// and is none of the answers rather than unknown.
			n := cur.Counters[rcode] - prev.Counters[rcode]
			p[signal] = n / answered * 100
		}
	}

	// Means rather than quantiles, so that the three come to how long a write
	// took on average.
	if n, ok := delta("write.rate"); ok && n > 0 {
		for _, on := range []string{"queue", "log", "work"} {
			if d, ok := delta("write." + on + "_seconds"); ok {
				p["write."+on] = d / n * 1000
			}
		}
	}

	quantiles(p, "dns", prev.Histograms["dns.latency"], cur.Histograms["dns.latency"])
	quantiles(p, "api", prev.Histograms["api.latency"], cur.Histograms["api.latency"])
	quantiles(p, "write", prev.Histograms["write.latency"], cur.Histograms["write.latency"])
	disk := Point{}
	quantiles(disk, "log", prev.Histograms["write.disk"], cur.Histograms["write.disk"])
	if v, ok := disk["log.p99"]; ok {
		p["write.disk"] = v
	}
	size, ok := cur.Histograms["dns.size"]
	if was, wasOK := prev.Histograms["dns.size"]; ok && wasOK {
		p["dns.bytes"] = math.Max(0, size.Sum-was.Sum) / secs
	}

	for signal, g := range gauges {
		if v, ok := cur.Gauges[g.from]; ok {
			p[signal] = v * g.factor
		}
	}
	if expiry, ok := cur.Gauges["cert.expiry_unix"]; ok {
		p["cert.days"] = (expiry - float64(cur.At.UnixNano())/float64(time.Second)) / 86400
	}
	for _, name := range []string{"storage.database", "storage.raft", "storage.free", "storage.free_share"} {
		if v, ok := files[name]; ok {
			p[name] = v
		}
	}
	return p, true
}

// quantiles puts the median and the 99th percentile of what a histogram
// gained between two readings into p, in milliseconds. An interval nothing
// was observed in has neither.
func quantiles(p Point, prefix string, prev, cur metrics.Histogram) {
	if len(cur.Counts) != len(cur.Bounds)+1 || len(cur.Bounds) == 0 {
		return
	}
	gained := make([]float64, len(cur.Counts))
	var total float64
	for i, n := range cur.Counts {
		var was uint64
		if len(prev.Counts) == len(cur.Counts) {
			was = prev.Counts[i]
		}
		if n > was {
			gained[i] = float64(n - was)
			total += gained[i]
		}
	}
	if total == 0 {
		return
	}
	p[prefix+".p50"] = quantile(0.5, cur.Bounds, gained, total) * 1000
	p[prefix+".p99"] = quantile(0.99, cur.Bounds, gained, total) * 1000
}

// quantile interpolates linearly inside the bucket the rank falls in, as
// Prometheus's histogram_quantile does. Above the widest bound there is no
// edge to interpolate to, and the widest bound is returned.
func quantile(q float64, bounds, counts []float64, total float64) float64 {
	rank := q * total
	var below, lower float64
	for i, upper := range bounds {
		if below+counts[i] >= rank {
			return lower + (upper-lower)*(rank-below)/counts[i]
		}
		below += counts[i]
		lower = upper
	}
	return bounds[len(bounds)-1]
}
