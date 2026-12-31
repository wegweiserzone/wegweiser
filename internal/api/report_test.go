package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/cluster"
	"github.com/wegweiserzone/wegweiser/internal/findings"
	"github.com/wegweiserzone/wegweiser/internal/id"
	"github.com/wegweiserzone/wegweiser/internal/journal"
	"github.com/wegweiserzone/wegweiser/internal/metrics"
	"github.com/wegweiserzone/wegweiser/internal/store"
	"github.com/wegweiserzone/wegweiser/internal/trends"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// newYearsEve is the moment the reports of these tests are asked for, so the
// last whole day is the 30th.
var newYearsEve = time.Date(2026, 12, 31, 9, 30, 0, 0, time.UTC)

// worked gives a harness days that were recorded to the end: on each, what the
// day before newYearsEve by that many days was asked, a tenth of it wrong names.
func worked(t *testing.T, queries func(daysAgo int) int) func(*Config) {
	t.Helper()
	return func(cfg *Config) {
		rec, err := trends.Open(t.Context(), cfg.Store)
		if err != nil {
			t.Fatalf("open the trends: %v", err)
		}
		cfg.Trends = rec
		cfg.Now = func() time.Time { return newYearsEve }
		for ago := 20; ago >= 1; ago-- {
			n := queries(ago)
			if n < 0 {
				continue
			}
			start := newYearsEve.Truncate(24*time.Hour).AddDate(0, 0, -ago)
			reading := func(at time.Time, n int) metrics.Cumulative {
				fast, slow := uint64(n*98/100), uint64(n-n*98/100)
				return metrics.Cumulative{
					At:         at,
					Counters:   map[string]float64{"dns.queries": float64(n), "dns.rcode.NXDOMAIN": float64(n / 10)},
					Histograms: map[string]metrics.Histogram{"dns.latency": {Bounds: []float64{0.0001, 0.001}, Counts: []uint64{fast, slow, 0}}},
				}
			}
			end := start.Add(24*time.Hour - time.Second)
			rec.Count(reading(start, 0), reading(end, n), map[string]float64{"example.com.": float64(n)}, false)
			if err := rec.Add(t.Context(), end, trends.Point{
				"dns.queries": float64(n), "storage.database": float64(1000 - ago),
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// found gives a harness findings, the critical one from an hour before the
// week the report is on until an hour into it.
func found(t *testing.T) func(*Config) {
	t.Helper()
	return func(cfg *Config) {
		monday := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
		all := []findings.Finding{
			{Rule: "storage.low", Severity: "crit", Summary: "Nearly full", Started: monday.Add(-time.Hour), Ended: new(monday.Add(time.Hour))},
			{Rule: "unusual.dns.nxdomain", Severity: "warn", Summary: "short", Started: monday.Add(30 * time.Hour), Ended: new(monday.Add(31 * time.Hour))},
			{Rule: "unusual.dns.nxdomain", Severity: "warn", Summary: "long", Started: monday.Add(50 * time.Hour), Ended: new(monday.Add(53 * time.Hour))},
			{Rule: "unusual.dns.nxdomain", Severity: "warn", Summary: "today", Started: newYearsEve.Add(-time.Hour), Ended: new(newYearsEve)},
		}
		for i := range all {
			f := &all[i]
			f.Seen = *f.Ended
			if err := cfg.Store.Update(t.Context(), func(tx store.Tx) error { return tx.PutFinding(t.Context(), f) }); err != nil {
				t.Fatalf("put a finding: %v", err)
			}
		}
		w, err := findings.Open(t.Context(), cfg.Store)
		if err != nil {
			t.Fatalf("open the findings: %v", err)
		}
		cfg.Findings = w
	}
}

// docs/decisions/d66-a-report-looks-back-over-whole-days.md
func TestAReportComparesWholeDays(t *testing.T) {
	t.Parallel()
	h := newHarness(t, worked(t, func(ago int) int {
		if ago <= 7 {
			return 200
		}
		return 100
	}), found(t))
	z := h.createZone("example.com.")
	for i, c := range []struct {
		actor  string
		source journal.Source
		ago    int
	}{{"ci", journal.SourceAPI, 2}, {"ci", journal.SourceAPI, 3}, {"", journal.SourceSystem, 3}, {"tim", journal.SourceCLI, 9}} {
		commitAt(h, &z, uint32(i), c.actor, c.source, newYearsEve.AddDate(0, 0, -c.ago))
	}

	var got gen.Report
	h.decode(h.do(http.MethodGet, "/report", nil), http.StatusOK, &got)
	if from, to := got.From.Format(time.DateOnly), got.To.Format(time.DateOnly); got.Range != "7d" ||
		from != "2026-12-24" || to != "2026-12-31" || len(got.Period.Days) != 7 {
		t.Fatalf("%s from %s to %s with %d days, want the 24th up to the 31st", got.Range, from, to, len(got.Period.Days))
	}
	p := got.Period
	if p.Queries != 1400 || p.Nxdomain != 140 || got.Before == nil || got.Before.Queries != 700 {
		t.Errorf("%d queries, %d wrong names, before %+v; want 1400, 140 and 700", p.Queries, p.Nxdomain, got.Before)
	}
	if l := p.DnsLatency; l == nil || l.P50 >= 0.1 || l.P99 <= 0.1 || l.P99 > 1 {
		t.Errorf("latency %+v, want the median in the first bucket and p99 in the second", l)
	}
	if len(p.Zones) != 1 || p.Zones[0].Count != 1400 {
		t.Errorf("zones %+v, want every query for example.com", p.Zones)
	}

	// The first finding counts from midnight, and today's not at all.
	if len(got.Findings) != 2 || got.Findings[0].Rule != "storage.low" || got.Findings[0].Seconds != 3600 {
		t.Fatalf("findings %+v, want the critical one first with the hour inside the week", got.Findings)
	}
	if f := got.Findings[1]; f.Times != 2 || f.Seconds != 4*3600 || f.Summary != "long" {
		t.Errorf("finding %+v, want both together under what the longer one said", f)
	}
	if p.Findings != 3 || got.Before.Findings != 1 || got.Before.FindingSeconds != 3600 {
		t.Errorf("%d findings, before %d of %d s; want 3 and 1 of an hour", p.Findings, got.Before.Findings, got.Before.FindingSeconds)
	}

	c := got.Changes
	if c.Made != 2 || c.Automatic != 1 || c.Before != 1 || len(c.Actors) != 1 || c.Actors[0] != (gen.ReportCount{Value: "ci", Count: 2}) {
		t.Errorf("changes %+v, want two by ci, one automatic and one before", c)
	}
	m := got.Members[0]
	if !m.Member.IsNull() || m.Recorded < 99 || m.Database == nil || m.Database.First != 993 || m.Database.Last != 999 {
		t.Errorf("member %+v, want a nameless one whose database grew from 993 to 999", m)
	}

	h.decode(h.do(http.MethodGet, "/report?range=2d", nil), http.StatusBadRequest, nil)
	h.decode(newHarness(t).do(http.MethodGet, "/report", nil), http.StatusNotFound, nil)
}

// A server set up days ago would look several times as busy as before.
func TestAReportComparesWithNothingItHasNotSeen(t *testing.T) {
	t.Parallel()
	h := newHarness(t, worked(t, func(ago int) int {
		if ago == 10 {
			return -1
		}
		return 100
	}))
	var got gen.Report
	h.decode(h.do(http.MethodGet, "/report?range=7d", nil), http.StatusOK, &got)
	if got.Before != nil || got.Period.Queries != 700 {
		t.Errorf("%d queries, before %+v; want 700 and no comparison", got.Period.Queries, got.Before)
	}
}

// docs/decisions/d67-a-year-is-compared-with-the-one-before.md
func TestAYearIsComparedThoughSomeOfItsDaysAreMissing(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		missing int
		before  int
	}{{12, 353}, {13, -1}} {
		h := newHarness(t, func(cfg *Config) {
			rec, err := trends.Open(t.Context(), cfg.Store)
			if err != nil {
				t.Fatalf("open the trends: %v", err)
			}
			cfg.Trends = rec
			cfg.Now = func() time.Time { return newYearsEve }
			reading := func(at time.Time, n float64) metrics.Cumulative {
				return metrics.Cumulative{At: at, Counters: map[string]float64{"dns.queries": n}}
			}
			for ago := 2 * 365; ago >= 1; ago-- {
				// One day in twenty of the year before, until there are enough.
				if back := 2*365 - ago; back%20 == 0 && back/20 < c.missing {
					continue
				}
				start := newYearsEve.Truncate(24*time.Hour).AddDate(0, 0, -ago)
				rec.Count(reading(start, 0), reading(start.Add(24*time.Hour-time.Second), 1), nil, false)
			}
			w, err := findings.Open(t.Context(), cfg.Store)
			if err != nil {
				t.Fatalf("open the findings: %v", err)
			}
			cfg.Findings = w
			old := newYearsEve.AddDate(0, 0, -500)
			f := &findings.Finding{Rule: "storage.low", Severity: "warn", Started: old, Seen: old.Add(time.Hour), Ended: new(old.Add(time.Hour))}
			if err := cfg.Store.Update(t.Context(), func(tx store.Tx) error { return tx.PutFinding(t.Context(), f) }); err != nil {
				t.Fatalf("put a finding: %v", err)
			}
		})
		var got gen.Report
		h.decode(h.do(http.MethodGet, "/report?range=1y", nil), http.StatusOK, &got)
		if got.Period.Queries != 365 {
			t.Errorf("%d queries in the year, want one a day", got.Period.Queries)
		}
		switch {
		case c.before < 0 && got.Before != nil:
			t.Errorf("with %d days missing there are %d queries before, want no comparison", c.missing, got.Before.Queries)
		case c.before >= 0 && (got.Before == nil || got.Before.Queries != c.before || got.Before.Findings != 1):
			t.Errorf("with %d days missing before is %+v, want %d queries and a finding", c.missing, got.Before, c.before)
		}
	}
}

func TestAReportIsTheClustersSum(t *testing.T) {
	t.Parallel()
	leader := newLeading(t, worked(t, func(int) int { return 100 }), found(t))
	older := newLeading(t) // keeps no days, as a version before this one
	f := newHarness(t, worked(t, func(ago int) int {
		// Off for a day the leader was there on, so the days still compare.
		if ago == 10 {
			return -1
		}
		return 300
	}), found(t), func(cfg *Config) {
		cfg.Cluster = &follower{leader: leader.port, members: []cluster.MemberState{
			{ID: "ns1", Address: leader.port, Role: cluster.RoleVoter, Leader: true},
			{ID: "ns2", Address: "192.0.2.2:8054", Role: cluster.RoleVoter},
			{ID: "ns3", Address: unreachableAddr(t), Role: cluster.RoleVoter},
			{ID: "ns4", Address: older.port, Role: cluster.RoleVoter},
			{ID: cluster.WitnessPrefix + "a", Address: unreachableAddr(t), Role: cluster.RoleVoter},
		}}
	})

	var got gen.Report
	f.decode(f.do(http.MethodGet, "/report", nil), http.StatusOK, &got)
	if got.Period.Queries != 2800 || got.Period.Days[0].Queries != 400 || got.Period.Zones[0].Count != 2800 {
		t.Errorf("%d queries, %d on the first day, zones %+v; want both members' 2800 and 400",
			got.Period.Queries, got.Period.Days[0].Queries, got.Period.Zones)
	}
	if got.Before == nil || got.Before.Queries != 700+1800 {
		t.Errorf("before %+v, want the leader's 700 and this member's 1800", got.Before)
	}
	n := 0
	for _, c := range got.Period.DnsLatency.Counts {
		n += c
	}
	if n != 2800 {
		t.Errorf("the latency is that of %d answers, want 2800", n)
	}
	if len(got.Findings) != 4 || got.Findings[0].Severity != gen.ReportFindingSeverityCrit ||
		got.Findings[1].Severity != gen.ReportFindingSeverityCrit || got.Period.Findings != 6 {
		t.Errorf("findings %+v, want each member's two, the critical first", got.Findings)
	}

	said := map[string]gen.ReportMember{}
	for _, m := range got.Members {
		said[m.Member.MustGet()] = m
	}
	if len(said) != 4 || said["ns1"].Queries != 700 || said["ns2"].Queries != 2100 {
		t.Errorf("members %+v, want ns1 with 700, ns2 with 2100, ns3 and ns4, and no witness", got.Members)
	}
	if tr := said["ns3"].Trouble; tr == nil || !strings.Contains(*tr, "not reached") {
		t.Errorf("ns3 %+v, want it named as not reached", said["ns3"])
	}
	if tr := said["ns4"].Trouble; tr == nil || !strings.Contains(*tr, "version") {
		t.Errorf("ns4 %+v, want its version named as the reason", said["ns4"])
	}
}

// commitAt puts a commit into the journal as made at a moment, the nth of its
// zone.
func commitAt(h *harness, z *gen.Zone, n uint32, actor string, source journal.Source, at time.Time) {
	h.t.Helper()
	c := &journal.Commit{
		ID: journal.CommitID(id.New()), ZoneID: zone.ZoneID(z.Id), ZoneName: zone.MustParseName(z.Name),
		SerialFrom: zone.NewSerial(1000 + n), SerialTo: zone.NewSerial(1001 + n),
		Kind: journal.KindEdit, Source: source, Actor: actor, CreatedAt: at,
	}
	if err := h.store.Update(h.t.Context(), func(tx store.Tx) error { return tx.AppendCommit(h.t.Context(), c) }); err != nil {
		h.t.Fatalf("append a commit: %v", err)
	}
}
