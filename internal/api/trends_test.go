package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/trends"
)

// harnessWithTrends is a harness keeping trends, at a moment of the test's
// choosing.
func harnessWithTrends(t *testing.T, now time.Time) (*harness, *trends.Recorder) {
	t.Helper()
	var rec *trends.Recorder
	h := newHarness(t, func(cfg *Config) {
		r, err := trends.Open(t.Context(), cfg.Store)
		if err != nil {
			t.Fatalf("open the trends: %v", err)
		}
		rec = r
		cfg.Trends = r
		cfg.Now = func() time.Time { return now }
	})
	return h, rec
}

// docs/decisions/d59-a-server-keeps-its-own-trends.md
func TestTrendsAnswersTheRangeAsked(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0).UTC()
	h, rec := harnessWithTrends(t, now)
	if err := rec.Add(t.Context(), now, trends.Point{"dns.queries": 5, "dns.p99": 2}); err != nil {
		t.Fatal(err)
	}

	var got gen.Trends
	h.decode(h.do(http.MethodGet, "/trends?range=1d&series=dns.queries&series=dns.p99", nil), http.StatusOK, &got)
	if got.Range != gen.TrendsRangeN1d || got.Step != 60 || !got.To.Equal(now) {
		t.Errorf("range %s, step %d, to %v; want 1d, 60 and %v", got.Range, got.Step, got.To, now)
	}
	if len(got.Series) != 2 || got.Series[0].Name != "dns.queries" || got.Series[1].Name != "dns.p99" {
		t.Fatalf("series = %+v, want dns.queries and dns.p99 in that order", got.Series)
	}
	queries, p99 := got.Series[0], got.Series[1]
	if len(queries.Avg) != 1440 || len(queries.Max) != 1440 {
		t.Fatalf("%d means and %d highest values, want 1440 of each", len(queries.Avg), len(queries.Max))
	}
	if v, err := queries.Avg[1439].Get(); err != nil || v != 5 || queries.Unit != "/s" {
		t.Errorf("the last minute of dns.queries reads %v %s (%v), want 5 /s", v, queries.Unit, err)
	}
	if !queries.Avg[0].IsNull() {
		t.Error("a minute nothing was recorded in is not null")
	}
	if !p99.Peak || !p99.Avg[1439].IsNull() {
		t.Errorf("dns.p99 has peak %v and a mean of %v, want a quantile with no mean", p99.Peak, p99.Avg[1439])
	}
	if v, err := p99.Max[1439].Get(); err != nil || v != 2 {
		t.Errorf("the highest p99 of the last minute reads %v (%v), want 2", v, err)
	}

	// Without a range, the hour; without a series, every one.
	var all gen.Trends
	h.decode(h.do(http.MethodGet, "/trends", nil), http.StatusOK, &all)
	if all.Range != gen.TrendsRangeN1h || all.Step != 10 || len(all.Series) != len(trends.Signals) {
		t.Errorf("range %s, step %d, %d series; want 1h, 10 and every signal", all.Range, all.Step, len(all.Series))
	}
}

func TestTrendsRefusesASignalThereIsNot(t *testing.T) {
	t.Parallel()
	h, _ := harnessWithTrends(t, time.Now())

	var p gen.Problem
	h.decode(h.do(http.MethodGet, "/trends?series=dns.qeuries", nil), http.StatusBadRequest, &p)
	if p.Detail == nil || !strings.Contains(*p.Detail, `"dns.qeuries"`) || !strings.Contains(*p.Detail, "dns.queries") {
		t.Errorf("detail = %v, want the name given and the one meant", p.Detail)
	}
	h.decode(h.do(http.MethodGet, "/trends?range=2h", nil), http.StatusBadRequest, nil)
}

func TestTrendsNeedARecorder(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	h.decode(h.do(http.MethodGet, "/trends", nil), http.StatusNotFound, nil)
}
