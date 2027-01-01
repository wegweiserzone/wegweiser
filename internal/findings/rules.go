// Package findings is what a member finds wrong in what it measures: a
// certificate about to expire, a disk nearly full, a secondary that fell
// behind, or a signal far above its own normal
// (docs/decisions/d60-a-server-says-when-something-is-wrong.md).
package findings

import (
	"fmt"
	"math"

	"github.com/wegweiserzone/wegweiser/internal/store"
	"github.com/wegweiserzone/wegweiser/internal/trends"
)

// The severities a finding can have.
const (
	Warn = "warn"
	Crit = "crit"
)

// Finding is one thing a member found wrong, from when it started until it
// ended, which is nil while it lasts.
type Finding = store.FindingRow

// The numbers of D60, in points of ten seconds.
const (
	hourPoints = 360 // what a signal's normal is taken over
	minPoints  = 30  // the fewest a normal is taken from
	inARow     = 3   // values above it before a deviation starts
	deviations = 4   // how many standard deviations above the mean is unusual
	calmPoints = 30  // calm values in a row that end a finding
	minAnswers = 1   // answers a second below which a share of them says nothing
)

// rule is one way of finding something wrong in a signal. judge says how bad
// one value is, the empty string when it is fine, and for a rule that compares
// with the signal's normal, what that normal is. say puts a finding in words
// from the worst value it saw.
type rule struct {
	name, signal string
	after        int  // values in a row before a finding starts
	lower        bool // fewer is worse, so the peak is the lowest
	normal       bool // judged against the signal's own last hour
	judge        func(v float64, p trends.Point, hour *window) (severity string, usual *float64)
	say          func(v float64, p trends.Point, usual *float64) string
}

const gib = 1 << 30

// rules is everything D60 looks for.
var rules = append([]rule{
	{
		name: "cert.expiring", signal: "cert.days", after: 1, lower: true,
		judge: func(v float64, _ trends.Point, _ *window) (string, *float64) {
			return worstOf(v < 3, v < 14), nil
		},
		say: func(v float64, _ trends.Point, _ *float64) string {
			if v <= 0 {
				return "The API certificate has expired"
			}
			return "The API certificate expires in " + trends.Format(v, "days") + " days"
		},
	},
	{
		name: "storage.low", signal: "storage.free_share", after: 1, lower: true,
		judge: func(v float64, p trends.Point, _ *window) (string, *float64) {
			free, known := p["storage.free"]
			return worstOf(v < 2, v < 10 || (known && free < gib)), nil
		},
		say: func(v float64, p trends.Point, _ *float64) string {
			return fmt.Sprintf("%s free where the database is (%s%%)",
				trends.Format(p["storage.free"], "B"), trends.Format(v, "%"))
		},
	},
	held("secondary.behind", "secondary.behind", 60, func(v float64) string {
		return count(v, "zone is", "zones are") + " behind on their secondaries"
	}),
	held("secondary.ahead", "secondary.ahead", 60, func(v float64) string {
		return "Secondaries hold a newer serial for " + count(v, "zone", "zones") + ", and take no changes to it"
	}),
	held("secondary.unanswered", "secondary.unanswered", 60, func(v float64) string {
		return "Secondaries do not answer for " + count(v, "zone", "zones")
	}),
	held("dns.under_load", "dns.under_load", inARow, func(float64) string {
		return "DNS is under load, and refuses queries that carry no cookie"
	}),
	held("dns.dropped", "dns.dropped", inARow, func(v float64) string {
		return "DNS drops " + trends.Format(v, "/s") + " queries a second"
	}),
	held("api.failing", "api.5xx", inARow, func(v float64) string {
		return "The API fails " + trends.Format(v, "/s") + " requests a second"
	}),
	// An address is let through again every six seconds, so its guesses show
	// here and hardly in api.rejected, which is for many addresses at once.
	held("api.blocked", "api.blocked", inARow, func(v float64) string {
		return "Too many failed sign-ins: the API turns away " + trends.Format(v, "/s") + " requests a second"
	}),
	{
		// D61: heartbeats come every 100 to 200 ms, so 500 is late, and five
		// seconds is no leader at all.
		name: "cluster.contact", signal: "cluster.contact", after: inARow,
		judge: func(v float64, _ trends.Point, _ *window) (string, *float64) {
			return worstOf(v > 5000, v > 500), nil
		},
		say: func(v float64, _ trends.Point, _ *float64) string {
			return "The leader has not been heard from for " + trends.Millis(v)
		},
	},
	{
		// D64: one write goes at a time in a cluster, so one that hangs holds
		// up every other, and is in no other signal until it ends.
		name: "write.stuck", signal: "write.oldest", after: 1,
		judge: func(v float64, _ trends.Point, _ *window) (string, *float64) {
			return worstOf(v > 30, v > 10), nil
		},
		say: func(v float64, _ trends.Point, _ *float64) string {
			return "A write has been under way for " + trends.Millis(v*1000)
		},
	},
	{
		name: "write.disk", signal: "write.disk", after: inARow,
		judge: func(v float64, _ trends.Point, _ *window) (string, *float64) {
			return worstOf(false, v > 100), nil
		},
		say: func(v float64, _ trends.Point, _ *float64) string {
			return "The disk takes " + trends.Millis(v) + " to keep the cluster's log"
		},
	},
},
	unusual("dns.queries", "DNS queries", 50),
	ofEnough(unusual("dns.nxdomain", "The NXDOMAIN share", 20)),
	ofEnough(unusual("dns.refused", "The REFUSED share", 20)),
	unusual("dns.servfail", "The SERVFAIL share", 5),
	unusual("dns.p99", "DNS latency (p99)", 5),
	unusual("api.p99", "API latency (p99)", 250),
	unusual("write.p99", "Write latency (p99)", 250),
	unusual("api.rejected", "Failed sign-ins", 1),
	unusual("dns.bytes", "DNS response bytes", 1<<20),
	unusual("process.cpu", "CPU", 80),
)

// held is a rule that warns once a signal has been above zero for after
// values in a row.
func held(name, signal string, after int, say func(float64) string) rule {
	return rule{
		name: name, signal: signal, after: after,
		judge: func(v float64, _ trends.Point, _ *window) (string, *float64) { return worstOf(false, v > 0), nil },
		say:   func(v float64, _ trends.Point, _ *float64) string { return say(v) },
	}
}

// unusual is a rule that warns when a signal stands more than four standard
// deviations above its last hour's mean, and above floor.
func unusual(signal, label string, floor float64) rule {
	unit := ""
	if s, ok := trends.Lookup(signal); ok {
		unit = s.Unit
	}
	return rule{
		name: "unusual." + signal, signal: signal, after: inARow, normal: true,
		judge: func(v float64, _ trends.Point, hour *window) (string, *float64) {
			if hour.n < minPoints {
				return "", nil
			}
			mean, sd := hour.stats()
			if v <= math.Max(mean+deviations*sd, floor) {
				return "", nil
			}
			return Warn, &mean
		},
		say: func(v float64, _ trends.Point, usual *float64) string {
			s := label + " at " + withUnit(v, unit)
			if usual != nil {
				s += ", usually " + withUnit(*usual, unit)
			}
			return s
		},
	}
}

// ofEnough has a rule about a share of the DNS answers find nothing while there
// are next to none, where a single wrong name is all of them.
func ofEnough(r rule) rule {
	judge := r.judge
	r.judge = func(v float64, p trends.Point, hour *window) (string, *float64) {
		if n, known := p["dns.queries"]; known && n < minAnswers {
			return "", nil
		}
		return judge(v, p, hour)
	}
	return r
}

// worstOf is the severity of a value that is critical or only a warning.
func worstOf(critical, warning bool) string {
	switch {
	case critical:
		return Crit
	case warning:
		return Warn
	}
	return ""
}

// rank orders severities, so that a finding only ever gets worse.
func rank(severity string) int {
	switch severity {
	case Crit:
		return 2
	case Warn:
		return 1
	}
	return 0
}

func count(v float64, one, many string) string {
	if v == 1 {
		return "1 " + one
	}
	return trends.Format(v, "") + " " + many
}

// withUnit is a value with its unit, the way a sentence reads it.
func withUnit(v float64, unit string) string {
	switch unit {
	case "B":
		return trends.Format(v, unit)
	case "B/s":
		return trends.Format(v, unit) + "/s"
	case "%", "/s", "":
		return trends.Format(v, unit) + unit
	}
	return trends.Format(v, unit) + " " + unit
}
