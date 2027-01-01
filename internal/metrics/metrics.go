// Package metrics is what this server tells a monitoring system.
//
// It is a consumer of the query path rather than a part of it: the server
// offers every exchange to an observer (architecture §2.9) and this is
// one of the two things that listens. Nothing here is on the path to an answer,
// and nothing here may block.
package metrics

import (
	"fmt"
	"io"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/common/expfmt"

	"github.com/wegweiserzone/wegweiser/internal/buildinfo"
	"github.com/wegweiserzone/wegweiser/internal/dns"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// namespace prefixes every metric this server exports, so that a dashboard can
// tell ours from everything else scraped from the same host.
const namespace = "weg"

// ContentType is what the exposition format this package writes calls itself.
// A scraper reads the version out of it, so it travels with the bytes.
var ContentType = string(expfmt.NewFormat(expfmt.TypeTextPlain))

// otherType is where every record type without an assigned mnemonic is
// counted. A QTYPE is sixteen bits and a scanner walks all of them; without
// this, one host could mint sixty-five thousand time series by asking.
const otherType = "OTHER"

// durationBuckets bracket the target of docs/decisions/ D12, p99 under a
// millisecond for a snapshot hit, rather than the defaults, which start at
// 5 ms and would put every answer this server gives in the first bucket.
var durationBuckets = []float64{
	0.000_01, 0.000_025, 0.000_05, 0.000_1, 0.000_25, 0.000_5,
	0.001, 0.0025, 0.005, 0.01, 0.1,
}

// sizeBuckets are the sizes that mean something to DNS rather than round
// numbers: 512 is what an unextended datagram carries (RFC 1035 §4.2.1), 1232
// is what the DNS Flag Day advice settles on for EDNS, 4096 is what a resolver
// commonly advertises, and 65535 is the largest message a stream can frame.
var sizeBuckets = []float64{64, 128, 256, 512, 1232, 2048, 4096, 16384, 65535}

// apiBuckets run from a read the database answers at once to a write that
// waits on a cluster's quorum, which is the span an API call takes.
var apiBuckets = []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// logBuckets run from a disk that keeps what it is given in memory to one that
// holds a cluster up: a leader steps down after half a second without its
// followers.
var logBuckets = []float64{0.000_1, 0.000_5, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 5}

// Metrics is every collector this server exports, and the registry they are on.
//
// It is safe for concurrent use: the query path hands it events from every
// reader goroutine at once.
type Metrics struct {
	reg *prometheus.Registry

	queries   *prometheus.CounterVec
	dropped   *prometheus.CounterVec
	truncated *prometheus.CounterVec
	duration  *prometheus.HistogramVec
	size      *prometheus.HistogramVec

	notify   *prometheus.CounterVec
	refusals *prometheus.CounterVec

	probes     *prometheus.CounterVec
	lag        *prometheus.GaugeVec
	behind     *prometheus.GaugeVec
	ahead      *prometheus.GaugeVec
	unanswered *prometheus.GaugeVec

	apiRequests *prometheus.CounterVec
	apiDuration *prometheus.HistogramVec
	signIns     *prometheus.CounterVec

	writes     prometheus.Histogram
	writeSpent *prometheus.CounterVec
	logWrites  prometheus.Histogram

	// pairs is what is known about each zone on each secondary, keyed by the
	// pair D36 probes. It is held here rather than exported as a series per
	// zone, for the reason [Metrics.ObserveNotify] gives: the zone count is
	// what makes a label expensive, and the gauges above are what an operator
	// alerts on. Which zone it is belongs in an answer somebody asked for.
	pairMu sync.Mutex
	pairs  map[lagKey]lagState

	zones   prometheus.Gauge
	records prometheus.Gauge
	built   prometheus.Gauge
	started prometheus.Gauge

	// load is where the under-load state is read from, published by the
	// wiring rather than passed in, and nil until it is.
	load atomic.Pointer[func() bool]

	// stalled is where this member's place in its cluster is read from,
	// published the same way, and nil on a server in no cluster.
	stalled atomic.Pointer[func() bool]

	// certExpiry is when the certificate the API answers under runs out,
	// published by the wiring, and nil until it is.
	certExpiry atomic.Pointer[func() time.Time]

	// findings is where the findings open now are read from, published by
	// the wiring, and nil until it is.
	findings atomic.Pointer[func() []Active]

	// oldestWrite is how long the oldest write under way has been so,
	// published by the wiring, and nil until it is.
	oldestWrite atomic.Pointer[func() time.Duration]

	// following is how closely this member follows its leader, published by
	// the wiring, and nil on a server in no cluster.
	following atomic.Pointer[func() (Following, bool)]

	byTransport [2]transportMetrics
}

// The two slots of a [Metrics.byTransport], named rather than indexed by the
// transport itself: a value from outside the two this server has would be an
// out-of-range index on the hot path.
const (
	slotUDP = iota
	slotTCP
)

// transportMetrics are the collectors whose only label is the transport,
// resolved once instead of looked up by label value on every query.
type transportMetrics struct {
	dropped   prometheus.Counter
	truncated prometheus.Counter
	duration  prometheus.Observer
	size      prometheus.Observer
}

// New returns the metrics of one server, with the Go runtime and process
// collectors already registered: an operator asking why answers got slow wants
// goroutines, heap and resident memory beside the query counters, not from a
// second exporter.
func New() *Metrics {
	m := &Metrics{
		reg:   prometheus.NewRegistry(),
		pairs: make(map[lagKey]lagState),

		queries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "dns", Name: "queries_total",
			Help: "Queries answered, by transport, question type and response code.",
		}, []string{"transport", "type", "rcode"}),

		dropped: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "dns", Name: "queries_dropped_total",
			Help: "Queries that got no response at all, by transport.",
		}, []string{"transport"}),

		truncated: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "dns", Name: "responses_truncated_total",
			Help: "Responses cut to fit the transport and marked TC, by transport.",
		}, []string{"transport"}),

		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Subsystem: "dns", Name: "query_duration_seconds",
			Help:    "Time from reading a query to having written its response.",
			Buckets: durationBuckets,
		}, []string{"transport"}),

		size: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Subsystem: "dns", Name: "response_size_bytes",
			Help:    "Response sizes, in octets on the wire.",
			Buckets: sizeBuckets,
		}, []string{"transport"}),

		notify: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "dns", Name: "notifications_total",
			Help: "Notifications and what became of them: one sent per datagram written, " +
				"including retransmissions, and one answered or abandoned per secondary told.",
		}, []string{"outcome"}),

		refusals: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "dns", Name: "cookie_refusals_total",
			Help: "Queries refused for want of a valid cookie while the server was under " +
				"load, by what the client brought: badcookie for one that can come back " +
				"with the cookie it was handed, cookieless for one that implements none.",
		}, []string{"client"}),

		probes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "secondary", Name: "probes_total",
			Help: "Serial probes and what they found, one per zone asked about per secondary.",
		}, []string{"outcome"}),

		lag: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "secondary", Name: "serial_lag",
			Help: "Commits the furthest behind zone on this secondary has yet to see. " +
				"Zero once every zone it is asked about is in step.",
		}, []string{"target"}),

		behind: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "secondary", Name: "zones_behind",
			Help: "Zones this secondary is known to hold an older serial for.",
		}, []string{"target"}),

		ahead: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "secondary", Name: "zones_ahead",
			Help: "Zones this secondary holds a serial for that this server has not reached, " +
				"so that it takes none of its changes. It got them somewhere else, or this " +
				"server was put back to an earlier state.",
		}, []string{"target"}),

		unanswered: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "secondary", Name: "zones_unanswered",
			Help: "Zones this secondary was asked about and said nothing useful for. " +
				"A secondary that has gone quiet reads zero behind, and this is where it shows.",
		}, []string{"target"}),

		apiRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "api", Name: "requests_total",
			Help: "API requests answered, by route pattern and status code.",
		}, []string{"route", "code"}),

		apiDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Subsystem: "api", Name: "request_duration_seconds",
			Help:    "Time from reading an API request to having answered it, streams left out.",
			Buckets: apiBuckets,
		}, []string{"route"}),

		signIns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "api", Name: "failed_sign_ins_total",
			Help: "Tokens and passwords that did not fit (rejected), and requests turned away unread " +
				"because their address had too many of those (blocked).",
		}, []string{"answer"}),

		writes: prometheus.NewHistogram(prometheus.HistogramOpts{
			Namespace: namespace, Subsystem: "write", Name: "duration_seconds",
			Help: "Time a write took from being asked for to being answered from, at the member that " +
				"planned it (docs/decisions/d64-a-write-says-where-its-time-went.md).",
			Buckets: apiBuckets,
		}),

		writeSpent: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Subsystem: "write", Name: "spent_seconds_total",
			Help: "Where the time of the writes went: waiting for the ones before (queue), for the " +
				"cluster's log (log), and on the change itself (work).",
		}, []string{"on"}),

		logWrites: prometheus.NewHistogram(prometheus.HistogramOpts{
			Namespace: namespace, Subsystem: "cluster", Name: "log_write_duration_seconds",
			Help:    "Time this member's disk took for each write to the cluster's log.",
			Buckets: logBuckets,
		}),

		zones: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "snapshot", Name: "zones",
			Help: "Zones in the snapshot queries are being answered from.",
		}),

		records: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "snapshot", Name: "records",
			Help: "Records in the snapshot queries are being answered from.",
		}),

		built: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "snapshot", Name: "published_timestamp_seconds",
			Help: "When the snapshot being answered from was published.",
		}),

		// The process collector exports a start time too, but works it out
		// from the boot time in /proc/stat, which the shipped systemd unit
		// hides (ProcSubset=pid). The collector then leaves the series out
		// without a word, so the uptime is taken from here instead.
		started: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: namespace, Subsystem: "process", Name: "start_timestamp_seconds",
			Help: "When this server started.",
		}),
	}
	m.started.Set(float64(time.Now().UnixNano()) / float64(time.Second))

	underLoad := prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Namespace: namespace, Subsystem: "dns", Name: "under_load",
		Help: "1 while the kernel is discarding queries on the server's sockets because " +
			"nobody got to them in time, which is when a query carrying no valid cookie " +
			"is refused rather than answered.",
	}, m.underLoad)

	clusterBehind := prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Namespace: namespace, Subsystem: "cluster", Name: "behind",
		Help: "1 while this member has left its cluster, over a change it could not apply " +
			"or by being taken out. It refuses writes and answers queries with what it held " +
			"then, until it is joined again or run on its own (docs/decisions/d29-a-node-that-cannot-apply.md, " +
			"docs/decisions/d46-a-member-that-has-left.md).",
	}, m.clusterBehind)

	certExpiry := prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Namespace: namespace, Subsystem: "api", Name: "certificate_expiry_timestamp_seconds",
		Help: "When the certificate the API answers under runs out, in Unix seconds (docs/decisions/d55-the-api-speaks-tls.md).",
	}, m.certificateExpiry)

	oldestWrite := prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Namespace: namespace, Subsystem: "write", Name: "oldest_seconds",
		Help: "How long the oldest write that has not ended yet has been under way, and zero without one.",
	}, m.oldestWriteAge)

	m.reg.MustRegister(
		m.queries, m.dropped, m.truncated, m.duration, m.size, m.notify, m.refusals,
		m.probes, m.lag, m.behind, m.ahead, m.unanswered, m.apiRequests, m.apiDuration, m.signIns,
		m.writes, m.writeSpent, m.logWrites, oldestWrite,
		m.zones, m.records, m.built, m.started, underLoad, clusterBehind, certExpiry,
		buildInfo(), findingsCollector{m: m, desc: prometheus.NewDesc(
			prometheus.BuildFQName(namespace, "findings", "active"),
			"1 for each finding open now, by rule and how bad it is; nothing while nothing is wrong "+
				"(docs/decisions/d60-a-server-says-when-something-is-wrong.md).",
			[]string{"rule", "severity"}, nil,
		)},
		followingCollector{
			m: m,
			contact: prometheus.NewDesc(
				prometheus.BuildFQName(namespace, "cluster", "leader_contact_seconds"),
				"How long ago this member last heard from its leader; nothing on the leader, and on a "+
					"member that has left (docs/decisions/d61-every-member-says-how-closely-it-follows.md).",
				nil, nil,
			),
			unapplied: prometheus.NewDesc(
				prometheus.BuildFQName(namespace, "cluster", "unapplied_entries"),
				"How many entries are committed that this member has not carried out yet "+
					"(docs/decisions/d61-every-member-says-how-closely-it-follows.md).",
				nil, nil,
			),
		},
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)

	// Both series exist from the start, at zero. D35 says reopening response
	// rate limiting starts with a measurement of how much cookieless traffic
	// there is, and a series that appears only once there is some makes "none"
	// and "not exported" look alike to whoever is doing the measuring.
	for _, refusal := range []dns.Refusal{dns.RefusedBadCookie, dns.RefusedCookieless} {
		m.refusals.WithLabelValues(refusal.String())
	}

	for _, answer := range []string{SignInRejected, SignInBlocked} {
		m.signIns.WithLabelValues(answer)
	}

	for _, on := range []string{spentQueue, spentLog, spentWork} {
		m.writeSpent.WithLabelValues(on)
	}

	for slot, tr := range map[int]dns.Transport{slotUDP: dns.UDP, slotTCP: dns.TCP} {
		m.byTransport[slot] = transportMetrics{
			dropped:   m.dropped.WithLabelValues(tr.String()),
			truncated: m.truncated.WithLabelValues(tr.String()),
			duration:  m.duration.WithLabelValues(tr.String()),
			size:      m.size.WithLabelValues(tr.String()),
		}
	}
	return m
}

// buildInfo is the version of the running binary, as the gauge-set-to-one that
// every Go exporter uses for the purpose: a value nobody reads, carrying labels
// a dashboard joins on.
func buildInfo() prometheus.Collector {
	info := buildinfo.Get()
	g := prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace, Name: "build_info",
		Help: "Always 1, labelled with what this binary was built from.",
	}, []string{"version", "commit", "go_version", "platform"})
	g.WithLabelValues(info.Version, info.Commit, info.GoVersion, info.Platform).Set(1)
	return g
}

// SetLoadSource says where the load state is read from, which is the DNS
// server. It is published after construction because the server is built with
// this object's observer in it, so neither can be made first.
//
// Until it is set, and after a server has stopped, the gauge reads zero: a
// server answering nothing is not one that cannot keep up.
func (m *Metrics) SetLoadSource(under func() bool) { m.load.Store(&under) }

// underLoad is what the gauge reads, in the shape Prometheus wants it.
func (m *Metrics) underLoad() float64 { return readFlag(&m.load) }

// SetStallSource says where it is read from whether this member has left its
// cluster, which is the member itself. Until it is set, and on a server in no
// cluster, the gauge reads zero: such a server has no cluster to be behind.
func (m *Metrics) SetStallSource(stalled func() bool) { m.stalled.Store(&stalled) }

func (m *Metrics) clusterBehind() float64 { return readFlag(&m.stalled) }

// SetCertificateSource says where the API certificate's expiry is read from.
// Until it is set the gauge reads zero.
func (m *Metrics) SetCertificateSource(expiry func() time.Time) { m.certExpiry.Store(&expiry) }

func (m *Metrics) certificateExpiry() float64 {
	f := m.certExpiry.Load()
	if f == nil {
		return 0
	}
	return float64((*f)().Unix())
}

// Active is a finding open now, as the gauge labels it.
type Active struct {
	Rule, Severity string
}

// SetFindingsSource says where the findings open now are read from, which is
// the watcher. Until it is set the gauge has no series.
func (m *Metrics) SetFindingsSource(active func() []Active) { m.findings.Store(&active) }

// findingsCollector is weg_findings_active, a series for each finding open at
// the moment of the scrape.
type findingsCollector struct {
	m    *Metrics
	desc *prometheus.Desc
}

func (c findingsCollector) Describe(ch chan<- *prometheus.Desc) { ch <- c.desc }

func (c findingsCollector) Collect(ch chan<- prometheus.Metric) {
	f := c.m.findings.Load()
	if f == nil {
		return
	}
	for _, a := range (*f)() {
		ch <- prometheus.MustNewConstMetric(c.desc, prometheus.GaugeValue, 1, a.Rule, a.Severity)
	}
}

// Following is how closely this member follows its leader, as the cluster
// gauges read it. Contact counts only where Heard says there is one.
type Following struct {
	Contact   time.Duration
	Heard     bool
	Unapplied uint64
}

// SetFollowingSource says where it is read from how closely this member
// follows its leader, which is the member itself. Until it is set, and while
// it says false, neither gauge has a series.
func (m *Metrics) SetFollowingSource(following func() (Following, bool)) {
	m.following.Store(&following)
}

// followingCollector is weg_cluster_leader_contact_seconds and
// weg_cluster_unapplied_entries, each there only when it has something to say.
type followingCollector struct {
	m                  *Metrics
	contact, unapplied *prometheus.Desc
}

func (c followingCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.contact
	ch <- c.unapplied
}

func (c followingCollector) Collect(ch chan<- prometheus.Metric) {
	src := c.m.following.Load()
	if src == nil {
		return
	}
	f, ok := (*src)()
	if !ok {
		return
	}
	ch <- prometheus.MustNewConstMetric(c.unapplied, prometheus.GaugeValue, float64(f.Unapplied))
	if f.Heard {
		ch <- prometheus.MustNewConstMetric(c.contact, prometheus.GaugeValue, f.Contact.Seconds())
	}
}

// readFlag reads a published yes or no as a gauge: 1 for yes, and 0 for no or
// for nothing published yet.
func readFlag(source *atomic.Pointer[func() bool]) float64 {
	f := source.Load()
	if f == nil || !(*f)() {
		return 0
	}
	return 1
}

// Observe records one exchange. It is what a [dns.Server] is given as its
// observer, and it never blocks.
func (m *Metrics) Observe(ev dns.Event) {
	by := &m.byTransport[slotUDP]
	if ev.Transport == dns.TCP {
		by = &m.byTransport[slotTCP]
	}

	if ev.Dropped {
		// A dropped query has no response code and no size, and counting it
		// under one would put messages nobody answered into the same series as
		// the answers.
		by.dropped.Inc()
		return
	}

	m.queries.WithLabelValues(ev.Transport.String(), typeLabel(ev.Type), dns.RcodeName(ev.Rcode)).Inc()
	if ev.Refused != dns.NotRefused {
		// Beside the response code rather than instead of it: BADCOOKIE says
		// what was sent, and this says why, which for a plain REFUSED the
		// rcode cannot.
		m.refusals.WithLabelValues(ev.Refused.String()).Inc()
	}
	by.duration.Observe(ev.Latency.Seconds())
	by.size.Observe(float64(ev.Size))
	if ev.Truncated {
		by.truncated.Inc()
	}
}

// ObserveAPI records one API answer under the route pattern it matched, so
// that a zone's name or a token's id never becomes a label. A stream is
// counted but not timed: it lasts as long as somebody watches it.
func (m *Metrics) ObserveAPI(route string, code int, d time.Duration, streaming bool) {
	m.apiRequests.WithLabelValues(route, strconv.Itoa(code)).Inc()
	if !streaming {
		m.apiDuration.WithLabelValues(route).Observe(d.Seconds())
	}
}

// The two ways a sign-in fails, as [Metrics.ObserveSignIn] is told them.
const (
	SignInRejected = "rejected"
	SignInBlocked  = "blocked"
)

// ObserveSignIn counts a token or a password that did not fit, or a request
// turned away because its address had presented too many of them. The status
// codes do not say it: a request with no credential is a 401 as well, and a
// sign-in through OpenID Connect fails with a redirect.
func (m *Metrics) ObserveSignIn(answer string) { m.signIns.WithLabelValues(answer).Inc() }

// What the time of a write goes on.
const (
	spentQueue = "queue"
	spentLog   = "log"
	spentWork  = "work"
)

// ObserveWrite records one write this member planned, and where its time went.
func (m *Metrics) ObserveWrite(queue, log, work time.Duration) {
	m.writes.Observe((queue + log + work).Seconds())
	m.writeSpent.WithLabelValues(spentQueue).Add(max(0, queue).Seconds())
	m.writeSpent.WithLabelValues(spentLog).Add(max(0, log).Seconds())
	m.writeSpent.WithLabelValues(spentWork).Add(max(0, work).Seconds())
}

// ObserveLogWrite records how long the disk took for a write to the cluster's
// log.
func (m *Metrics) ObserveLogWrite(d time.Duration) { m.logWrites.Observe(d.Seconds()) }

// SetOldestWriteSource says where it is read from how long the oldest write
// under way has been so, which is the applier. Until it is set there is none.
func (m *Metrics) SetOldestWriteSource(oldest func() time.Duration) { m.oldestWrite.Store(&oldest) }

func (m *Metrics) oldestWriteAge() float64 {
	oldest := m.oldestWrite.Load()
	if oldest == nil {
		return 0
	}
	return (*oldest)().Seconds()
}

// ObserveNotify counts one step of telling a secondary that a zone changed.
//
// Without a zone label: a server holds thousands of zones and a series for each
// would cost more than the answer is worth. What an operator asks here is
// whether the secondaries are hearing at all.
func (m *Metrics) ObserveNotify(ev dns.NotifyEvent) {
	m.notify.WithLabelValues(string(ev.Outcome)).Inc()
}

// lagKey is one secondary and one zone, which is the unit a probe answers for.
type lagKey struct {
	target string
	zone   string
}

// lagState is the last thing a probe established about one pair. A pair that
// was asked about and did not come back with a serial is held as not known
// rather than as in step: the difference is a secondary that has gone quiet,
// which is exactly what an operator needs to see.
type lagState struct {
	lag   uint32
	known bool
	// ahead is a serial in front of ours, or one that cannot be ordered
	// against it. Either way the secondary does not come to fetch.
	ahead bool
}

// ObserveProbe records what asking one secondary about one zone found.
func (m *Metrics) ObserveProbe(ev dns.ProbeEvent) {
	m.probes.WithLabelValues(string(ev.Outcome)).Inc()

	st := lagState{}
	switch ev.Outcome {
	case dns.ProbeBehind:
		st = lagState{lag: ev.Lag, known: true}
	case dns.ProbeInStep:
		st = lagState{known: true}
	case dns.ProbeAhead, dns.ProbeUnordered:
		st = lagState{known: true, ahead: true}
	case dns.ProbeSilent, dns.ProbeNoSerial:
		// Nothing was established.
	}

	key := lagKey{target: ev.Target.String(), zone: ev.Zone.String()}
	m.pairMu.Lock()
	defer m.pairMu.Unlock()
	m.pairs[key] = st
	m.republish(key.target)
}

// ForgetProbe drops a pair that has stopped existing, because the secondary
// left the notify list or the zone was deleted. A target with nothing left to
// say about it loses its series rather than keeping the last value it had.
func (m *Metrics) ForgetProbe(z zone.Name, target netip.AddrPort) {
	label := target.String()

	m.pairMu.Lock()
	defer m.pairMu.Unlock()
	delete(m.pairs, lagKey{target: label, zone: z.String()})
	m.republish(label)
}

// republish recomputes one secondary's gauges from what is known about its
// zones. Called with the lock held.
func (m *Metrics) republish(target string) {
	var worst, behind, ahead, unanswered, pairs uint32
	for key, st := range m.pairs {
		if key.target != target {
			continue
		}
		pairs++
		switch {
		case !st.known:
			unanswered++
		case st.ahead:
			ahead++
		case st.lag > 0:
			behind++
			worst = max(worst, st.lag)
		}
	}
	if pairs == 0 {
		// The secondary is gone, or holds no zones this server serves. Zero
		// would say it is in step, which is a different thing from absent.
		m.lag.DeleteLabelValues(target)
		m.behind.DeleteLabelValues(target)
		m.ahead.DeleteLabelValues(target)
		m.unanswered.DeleteLabelValues(target)
		return
	}
	m.lag.WithLabelValues(target).Set(float64(worst))
	m.behind.WithLabelValues(target).Set(float64(behind))
	m.ahead.WithLabelValues(target).Set(float64(ahead))
	m.unanswered.WithLabelValues(target).Set(float64(unanswered))
}

// secondaryZones is how many zones are behind on a secondary, how many ahead,
// and how many a secondary gives no answer for. A zone counts once, however many
// secondaries it is so on.
func (m *Metrics) secondaryZones() (behind, ahead, unanswered float64) {
	late, early, quiet := map[string]bool{}, map[string]bool{}, map[string]bool{}
	m.pairMu.Lock()
	defer m.pairMu.Unlock()
	for key, st := range m.pairs {
		switch {
		case !st.known:
			quiet[key.zone] = true
		case st.ahead:
			early[key.zone] = true
		case st.lag > 0:
			late[key.zone] = true
		}
	}
	return float64(len(late)), float64(len(early)), float64(len(quiet))
}

// SetSnapshot records what is being answered from. The wiring calls it after
// every publish, because the snapshot is what a query actually sees and the
// database it was built from may already be ahead of it.
func (m *Metrics) SetSnapshot(snap *dns.Snapshot, publishedAt time.Time) {
	if snap == nil {
		return
	}
	m.zones.Set(float64(snap.Zones()))
	m.records.Set(float64(snap.Records()))
	m.built.Set(float64(publishedAt.UnixNano()) / float64(time.Second))
}

// WriteTo writes the current values in the Prometheus text exposition format.
func (m *Metrics) WriteTo(w io.Writer) (int64, error) {
	families, err := m.reg.Gather()
	if err != nil {
		return 0, fmt.Errorf("metrics: gather: %w", err)
	}

	counter := &countingWriter{w: w}
	enc := expfmt.NewEncoder(counter, expfmt.NewFormat(expfmt.TypeTextPlain))
	for _, mf := range families {
		if err := enc.Encode(mf); err != nil {
			return counter.n, fmt.Errorf("metrics: encode %s: %w", mf.GetName(), err)
		}
	}
	return counter.n, nil
}

// typeLabel folds the record types with no assigned mnemonic together, so that
// what a client asks for cannot decide how many time series exist.
func typeLabel(t zone.RRType) string {
	if !t.HasMnemonic() {
		return otherType
	}
	return t.String()
}

// countingWriter reports how much went through it, which is what [io.WriterTo]
// promises and the encoder does not tell us.
type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
