package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/cluster"
	"github.com/wegweiserzone/wegweiser/internal/findings"
	"github.com/wegweiserzone/wegweiser/internal/trends"
)

const gib = 1 << 30

// watching gives a harness a watcher that has seen the points given, ten
// seconds apart from start, and a clock standing at now.
func watching(t *testing.T, start, now time.Time, points ...trends.Point) func(*Config) {
	t.Helper()
	return func(cfg *Config) {
		w, err := findings.Open(t.Context(), cfg.Store)
		if err != nil {
			t.Fatalf("open the findings: %v", err)
		}
		for i, p := range points {
			if err := w.Observe(t.Context(), start.Add(time.Duration(i)*10*time.Second), p); err != nil {
				t.Fatalf("observe: %v", err)
			}
		}
		cfg.Findings = w
		cfg.Now = func() time.Time { return now }
	}
}

// byRule keys the findings by rule, after the member that found it where
// one is named: "ns1 cert.expiring".
func byRule(t *testing.T, got gen.ServerFindings) map[string]gen.ServerFinding {
	t.Helper()
	by := map[string]gen.ServerFinding{}
	for i := range got.Findings {
		f := &got.Findings[i]
		key := f.Rule
		if m, err := f.Member.Get(); err == nil {
			key = m + " " + f.Rule
		}
		by[key] = *f
	}
	if len(by) != len(got.Findings) {
		t.Fatalf("findings %+v name a rule twice", got.Findings)
	}
	return by
}

// diskRecovers is a disk that runs full for one point and recovers, with the
// certificate ten days from expiring throughout: a critical finding that ends
// at the second point, and a warning that stays open.
func diskRecovers() []trends.Point {
	points := []trends.Point{{"cert.days": 10, "storage.free_share": 1, "storage.free": gib / 2}}
	for range 31 {
		points = append(points, trends.Point{"cert.days": 10, "storage.free_share": 50, "storage.free": 50 * gib})
	}
	return points
}

// docs/decisions/d60-a-server-says-when-something-is-wrong.md
func TestFindingsSayWhatIsWrong(t *testing.T) {
	t.Parallel()
	start := time.Unix(1_800_000_000, 0).UTC()
	now := start.Add(40 * 10 * time.Second)
	h := newHarness(t, watching(t, start, now, diskRecovers()...))

	var got gen.ServerFindings
	h.decode(h.do(http.MethodGet, "/findings", nil), http.StatusOK, &got)
	if got.Verdict != gen.ServerFindingsVerdictWarn {
		t.Errorf("verdict %s, want warn: the critical finding has ended", got.Verdict)
	}
	by := byRule(t, got)
	cert, disk := by["cert.expiring"], by["storage.low"]
	if cert.Severity != gen.ServerFindingSeverityWarn || !cert.Ended.IsNull() || !cert.Started.Equal(start) ||
		cert.Signal != "cert.days" || cert.Value != 10 || !cert.Usual.IsNull() {
		t.Errorf("cert = %+v, want an open warning on cert.days from the start, at 10, with no usual", cert)
	}
	if ended, err := disk.Ended.Get(); err != nil || disk.Severity != gen.ServerFindingSeverityCrit ||
		!ended.Equal(start.Add(10*time.Second)) {
		t.Errorf("disk = %+v, want a critical finding that ended at the first calm point", disk)
	}
	if !cert.Member.IsNull() || !disk.Member.IsNull() {
		t.Error("a single server names a member")
	}

	// Ended before since: only the open one is left.
	since := url.QueryEscape(start.Add(20 * time.Second).Format(time.RFC3339))
	var later gen.ServerFindings
	h.decode(h.do(http.MethodGet, "/findings?since="+since, nil), http.StatusOK, &later)
	if len(later.Findings) != 1 || later.Findings[0].Rule != "cert.expiring" {
		t.Errorf("since after the disk recovered: %+v, want only the certificate", later.Findings)
	}

	tooFar := url.QueryEscape(now.Add(-801 * 24 * time.Hour).Format(time.RFC3339))
	h.decode(h.do(http.MethodGet, "/findings?since="+tooFar, nil), http.StatusBadRequest, nil)
}

func TestFindingsNeedAWatcher(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	h.decode(h.do(http.MethodGet, "/findings", nil), http.StatusNotFound, nil)
}

// D60, as D47 does for the status: the member asked asks every other one but
// the witness, and one that does not answer is a finding of its own. Asked
// over the cluster port, a member answers for itself alone.
func TestFindingsAskEveryMember(t *testing.T) {
	t.Parallel()
	start := time.Unix(1_800_000_000, 0).UTC()
	end := start.Add(32 * 10 * time.Second)
	leader := newLeading(t, watching(t, start, end, diskRecovers()...))
	f := newHarness(t, watching(t, start, end.Add(time.Minute), trends.Point{"storage.free_share": 1, "storage.free": gib / 2}),
		func(cfg *Config) {
			cfg.Cluster = &follower{leader: leader.port, members: []cluster.MemberState{
				{ID: "ns1", Address: leader.port, Role: cluster.RoleVoter, Leader: true},
				{ID: "ns2", Address: "192.0.2.2:8054", Role: cluster.RoleVoter},
				{ID: "ns3", Address: unreachableAddr(t), Role: cluster.RoleNonvoter},
				{ID: cluster.WitnessPrefix + "a", Address: unreachableAddr(t), Role: cluster.RoleVoter},
			}}
		})

	// After the leader's disk recovered: its since travels with the question.
	since := url.QueryEscape(start.Add(20 * time.Second).Format(time.RFC3339))
	var got gen.ServerFindings
	f.decode(f.do(http.MethodGet, "/findings?since="+since, nil), http.StatusOK, &got)
	if got.Verdict != gen.ServerFindingsVerdictCrit {
		t.Errorf("verdict %s, want crit, the worst of every member's", got.Verdict)
	}
	if len(got.Findings) == 0 || got.Findings[0].Rule != "member.unreachable" {
		t.Errorf("findings %+v, want the newest first: ns3 not answering, a minute after the rest", got.Findings)
	}
	by := byRule(t, got)
	_, leaders := by["ns1 cert.expiring"]
	_, own := by["ns2 storage.low"]
	gone, unreached := by["ns3 member.unreachable"]
	if len(by) != 3 || !leaders || !own || !unreached {
		t.Errorf("findings %+v, want the leader's open one, this member's own and ns3 not answering, "+
			"nothing from the witness and nothing that ended before since", got.Findings)
	}
	if gone.Severity != gen.ServerFindingSeverityWarn || !gone.Ended.IsNull() || gone.Signal != "" ||
		!strings.Contains(gone.Summary, "connection refused") {
		t.Errorf("ns3 = %+v, want an open warning that it was not reached, and why", gone)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		"http://"+leader.port+basePath+"/findings", http.NoBody)
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}
	identity, err := forwardedAs(&subject{name: "ns2's caller", scopes: []Scope{ScopeRead}})
	if err != nil {
		t.Fatalf("encode who asks: %v", err)
	}
	req.Header.Set(forwardedHeader, identity)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("ask the leader over its cluster port: %v", err)
	}
	defer resp.Body.Close()
	var alone gen.ServerFindings
	if err := json.NewDecoder(resp.Body).Decode(&alone); err != nil {
		t.Fatalf("read the leader's answer: %v", err)
	}
	// The leader's own members are ns1 and ns2, at an address nothing answers
	// on: had it asked, ns2 would be listed as unreachable.
	for i := range alone.Findings {
		finding := &alone.Findings[i]
		if m, err := finding.Member.Get(); err != nil || m != "ns1" {
			t.Errorf("asked over the cluster port, the leader answered with %+v, want its own findings alone", finding)
		}
	}
	if len(alone.Findings) != 2 {
		t.Errorf("the leader answered %+v, want its open finding and the one that ended", alone.Findings)
	}
}

// A member that does not answer is listed from the first time it did not,
// however often a page asks, and from the start again once it has answered in
// between. One that answers it serves no findings, as one from before D60
// does, was reached and has nothing to say.
func TestFindingsSayHowLongAMemberHasNotAnswered(t *testing.T) {
	t.Parallel()
	start := time.Unix(1_800_000_000, 0).UTC()
	var clock atomic.Int64
	clock.Store(start.UnixNano())
	at := func(d time.Duration) time.Time {
		clock.Store(start.Add(d).UnixNano())
		return start.Add(d)
	}
	older := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(older.Close)
	var failing atomic.Bool
	failing.Store(true)
	flaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if failing.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(`{"verdict":"ok","findings":[]}`)); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(flaky.Close)
	h := newHarness(t, watching(t, start, start), func(cfg *Config) {
		cfg.Cluster = &follower{members: []cluster.MemberState{
			{ID: "ns2", Address: "192.0.2.2:8054", Role: cluster.RoleVoter},
			{ID: "ns3", Address: strings.TrimPrefix(flaky.URL, "http://"), Role: cluster.RoleVoter},
			{ID: "ns4", Address: strings.TrimPrefix(older.URL, "http://"), Role: cluster.RoleVoter},
		}}
		cfg.Now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	})
	ns3 := func() (gen.ServerFinding, bool) {
		t.Helper()
		var got gen.ServerFindings
		h.decode(h.do(http.MethodGet, "/findings", nil), http.StatusOK, &got)
		by := byRule(t, got)
		if f, ok := by["ns4 member.unreachable"]; ok {
			t.Errorf("ns4 serves no findings and is listed as %+v, want it left out", f)
		}
		f, ok := by["ns3 member.unreachable"]
		return f, ok
	}

	if f, ok := ns3(); !ok || !f.Started.Equal(start) {
		t.Fatalf("ns3 = %+v (listed %t), want it not answering from the first ask", f, ok)
	}
	at(time.Minute)
	if f, ok := ns3(); !ok || !f.Started.Equal(start) {
		t.Errorf("a minute later ns3 started at %s, want still %s", f.Started, start)
	}

	failing.Store(false)
	if f, ok := ns3(); ok {
		t.Errorf("ns3 answered and is listed as %+v", f)
	}
	failing.Store(true)
	again := at(2 * time.Minute)
	if f, ok := ns3(); !ok || !f.Started.Equal(again) {
		t.Errorf("failing again, ns3 = %+v (listed %t), want it from %s, not from the first time", f, ok, again)
	}
}
