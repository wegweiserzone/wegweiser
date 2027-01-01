// Package trends is what a server measured, kept for a year in fixed rounds
// (docs/decisions/d59-a-server-keeps-its-own-trends.md).
package trends

// Signal is one thing the trends follow.
type Signal struct {
	Name string
	Unit string

	// Peak marks a latency quantile. The mean of quantiles is not a quantile,
	// so a round keeps only the highest one it saw, and a sample of it has
	// no average.
	Peak bool

	// Of is the signal that counts what this one is a share or a mean of. An
	// interval weighs by it, or one wrong name in a quiet ten seconds would
	// count as much as a thousand answers in a busy one.
	Of string
}

// Signals is everything a server records, in the order it is shown.
var Signals = []Signal{
	{Name: "dns.queries", Unit: "/s"},
	{Name: "dns.udp", Unit: "/s"},
	{Name: "dns.tcp", Unit: "/s"},
	{Name: "dns.dropped", Unit: "/s"},
	{Name: "dns.truncated", Unit: "/s"},
	{Name: "dns.cookie_refusals", Unit: "/s"},
	{Name: "dns.noerror", Unit: "%", Of: "dns.queries"},
	{Name: "dns.nxdomain", Unit: "%", Of: "dns.queries"},
	{Name: "dns.servfail", Unit: "%", Of: "dns.queries"},
	{Name: "dns.refused", Unit: "%", Of: "dns.queries"},
	{Name: "dns.p50", Unit: "ms", Peak: true},
	{Name: "dns.p99", Unit: "ms", Peak: true},
	{Name: "dns.bytes", Unit: "B/s"},
	{Name: "dns.under_load", Unit: "%"},

	{Name: "api.requests", Unit: "/s"},
	{Name: "api.4xx", Unit: "/s"},
	{Name: "api.5xx", Unit: "/s"},
	{Name: "api.401", Unit: "/s"},
	{Name: "api.rejected", Unit: "/s"},
	{Name: "api.blocked", Unit: "/s"},
	{Name: "api.p50", Unit: "ms", Peak: true},
	{Name: "api.p99", Unit: "ms", Peak: true},

	{Name: "write.rate", Unit: "/s"},
	{Name: "write.p50", Unit: "ms", Peak: true},
	{Name: "write.p99", Unit: "ms", Peak: true},
	{Name: "write.queue", Unit: "ms", Of: "write.rate"},
	{Name: "write.log", Unit: "ms", Of: "write.rate"},
	{Name: "write.work", Unit: "ms", Of: "write.rate"},
	{Name: "write.oldest", Unit: "s"},
	{Name: "write.disk", Unit: "ms", Peak: true},

	{Name: "secondary.behind", Unit: "zones"},
	{Name: "secondary.ahead", Unit: "zones"},
	{Name: "secondary.unanswered", Unit: "zones"},

	{Name: "process.cpu", Unit: "%"},
	{Name: "process.resident", Unit: "B"},
	{Name: "process.heap", Unit: "B"},
	{Name: "process.goroutines", Unit: ""},
	{Name: "process.open_files", Unit: ""},
	{Name: "process.gc_pause", Unit: "ms"},

	{Name: "storage.database", Unit: "B"},
	{Name: "storage.raft", Unit: "B"},
	{Name: "storage.free", Unit: "B"},
	{Name: "storage.free_share", Unit: "%"},

	{Name: "cluster.contact", Unit: "ms"},
	{Name: "cluster.unapplied", Unit: "entries"},

	{Name: "cert.days", Unit: "days"},
	{Name: "snapshot.zones", Unit: ""},
	{Name: "snapshot.records", Unit: ""},
}

// Lookup is the signal of that name.
func Lookup(name string) (Signal, bool) {
	for _, s := range Signals {
		if s.Name == name {
			return s, true
		}
	}
	return Signal{}, false
}

// Names is every signal's name, for a completion or a suggestion.
func Names() []string {
	out := make([]string, len(Signals))
	for i, s := range Signals {
		out[i] = s.Name
	}
	return out
}
