package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api"
	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/metrics"
	"github.com/wegweiserzone/wegweiser/internal/trends"
)

// countedServer is a server that recorded the days before 31 December, each
// with the queries given for how many days ago it was.
func countedServer(t *testing.T, days int, queries func(ago int) int) server {
	t.Helper()
	return newServer(t, func(cfg *api.Config) {
		now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
		cfg.Now = func() time.Time { return now }
		rec, err := trends.Open(t.Context(), cfg.Store)
		if err != nil {
			t.Fatalf("open the trends: %v", err)
		}
		cfg.Trends = rec
		for ago := days; ago >= 1; ago-- {
			start := now.Truncate(24*time.Hour).AddDate(0, 0, -ago)
			n := queries(ago)
			end := metrics.Cumulative{
				At:         start.Add(24*time.Hour - time.Second),
				Counters:   map[string]float64{"dns.queries": float64(n), "dns.rcode.NXDOMAIN": float64(n / 4)},
				Histograms: map[string]metrics.Histogram{"dns.latency": {Bounds: []float64{0.0002}, Counts: []uint64{uint64(n), 0}}},
			}
			rec.Count(metrics.Cumulative{At: start}, end, map[string]float64{"example.com.": float64(n)}, false)
			if err := rec.Add(t.Context(), end.At, trends.Point{"dns.queries": 41, "storage.database": 3 << 20}); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestReportSetsTheDaysBesideThoseBefore(t *testing.T) {
	t.Parallel()
	srv := countedServer(t, 14, func(ago int) int {
		if ago <= 7 {
			return 1200
		}
		return 1000
	})

	out := mustRun(t, srv, "report")
	if !strings.HasPrefix(out, "24 Dec 2026 to 30 Dec 2026, whole days of UTC\n") {
		t.Errorf("the first line of\n%s\nwant the week it is on", out)
	}
	for _, want := range [][]string{
		{"DNS queries", "8,400", "7,000", "+20%"},
		{"NXDOMAIN", "25.0%", "25.0%"},
		{"median, p99", "0.1 ms, 0.2 ms"},
		{"Findings", "none"},
		{"example.com.", "8,400", "100.0%", "7,000"},
		{"this server", "100%", "8,400", "41/s on 24 Dec", "3.0 MiB → 3.0 MiB"},
	} {
		if lineWith(out, want...) == "" {
			t.Errorf("no line with %v in:\n%s", want, out)
		}
	}

	var got gen.Report
	if err := json.Unmarshal([]byte(mustRun(t, srv, "report", "--range", "7d", "--output", "json")), &got); err != nil {
		t.Fatalf("read the JSON: %v", err)
	}
	if got.Period.Queries != 8400 || got.Before == nil {
		t.Errorf("got %+v, want the queries and the days before", got.Period)
	}
	if out := mustRun(t, srv, "report", "--range", "30d"); strings.Contains(out, "BEFORE") ||
		!strings.Contains(out, "Recorded on 14 of 30 days") {
		t.Errorf("a month of which two weeks were recorded reads\n%s", out)
	}
	if code, _, _ := run(t, srv, "report", "--range", "2d"); code != ExitUsage {
		t.Errorf("exit %d for a range there is not, want a usage error", code)
	}
}

func TestReportOnAServerSetUpToday(t *testing.T) {
	t.Parallel()
	out := mustRun(t, countedServer(t, 0, nil), "report")
	if !strings.Contains(out, "The first report is there at ") || strings.Contains(out, "DNS queries") {
		t.Errorf("got\n%s\nwant when the first report is there, and no table", out)
	}
}

func TestLastedReadsAsAPersonSaysIt(t *testing.T) {
	t.Parallel()
	for seconds, want := range map[int]string{
		20: "under a minute", 2520: "42 min", 11400: "3 h 10 min", 187200: "2 d 4 h",
	} {
		if got := lasted(seconds); got != want {
			t.Errorf("%d s reads %q, want %q", seconds, got, want)
		}
	}
}
