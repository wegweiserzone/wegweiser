package cli

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api"
	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/store/sqlite"
	"github.com/wegweiserzone/wegweiser/internal/trends"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// lineOf is the first line of out that starts with the signal's name.
func lineOf(t *testing.T, out, name string) []string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == name {
			return fields
		}
	}
	t.Fatalf("no line for %s in:\n%s", name, out)
	return nil
}

func TestTrendsCommandPrintsATable(t *testing.T) {
	t.Parallel()
	var rec *trends.Recorder
	srv := newServer(t, func(cfg *api.Config) {
		r, err := trends.Open(t.Context(), cfg.Store)
		if err != nil {
			t.Fatalf("open the trends: %v", err)
		}
		rec, cfg.Trends = r, r
	})
	now := time.Now()
	for i, p := range []trends.Point{
		{"dns.queries": 4, "dns.p99": 1.5, "process.resident": 3 << 20},
		{"dns.queries": 8, "dns.p99": 3, "process.resident": 3 << 20},
	} {
		if err := rec.Add(t.Context(), now.Add(time.Duration(i-2)*10*time.Second), p); err != nil {
			t.Fatal(err)
		}
	}

	out := mustRun(t, srv, "trends", "dns.queries", "dns.p99", "process.resident", "dns.tcp")
	if header := lineOf(t, out, "SIGNAL"); strings.Join(header, " ") != "SIGNAL UNIT MIN AVG MAX LAST" {
		t.Errorf("header = %v", header)
	}
	if got := strings.Join(lineOf(t, out, "dns.queries"), " "); got != "dns.queries /s 4 6 8 8" {
		t.Errorf("dns.queries reads %q, want min 4, avg 6, max 8 and last 8", got)
	}
	// A quantile has no mean to show (D59).
	if got := strings.Join(lineOf(t, out, "dns.p99"), " "); got != "dns.p99 ms 1.5 — 3 3" {
		t.Errorf("dns.p99 reads %q", got)
	}
	if got := strings.Join(lineOf(t, out, "process.resident"), " "); !strings.Contains(got, "3.0 MiB") {
		t.Errorf("process.resident reads %q, want it in MiB", got)
	}
	if got := strings.Join(lineOf(t, out, "dns.tcp"), " "); got != "dns.tcp /s — — — —" {
		t.Errorf("a signal with nothing recorded reads %q", got)
	}

	t.Run("a signal there is not is named, with the one meant", func(t *testing.T) {
		code, _, errOut := run(t, srv, "trends", "dns.qeuries")
		if code == ExitOK || !strings.Contains(errOut, "dns.queries") {
			t.Errorf("exit %d, stderr %q; want a refusal suggesting dns.queries", code, errOut)
		}
	})
	t.Run("a range there is not is the user's mistake", func(t *testing.T) {
		if code, _, _ := run(t, srv, "trends", "--range", "2h"); code != ExitUsage {
			t.Errorf("exit code = %d, want %d", code, ExitUsage)
		}
	})
}

// TestTrendValueKeepsSmallValues: a value below one keeps two significant
// digits, because a rare drop or an idle CPU rounded to "0" reads as nothing
// having happened.
func TestTrendValueKeepsSmallValues(t *testing.T) {
	t.Parallel()
	for v, want := range map[float64]string{
		0:        "0",
		0.0012:   "0.0012",
		0.000012: "0.000012",
		0.04:     "0.04",
		0.456:    "0.46",
		2.346:    "2.35",
		250.4:    "250",
	} {
		if got := trendValue(&v, "/s"); got != want {
			t.Errorf("trendValue(%v) = %q, want %q", v, got, want)
		}
	}
}

// TestServeKeepsTrends is the recorder wired into the binary: what the server
// answers turns up in its trends, and what is still open is written when it
// stops (D59).
//
// Not parallel: it shortens trendEvery, which every server in the package
// reads, and parallel tests start only once the serial ones are done.
func TestServeKeepsTrends(t *testing.T) {
	was := trendEvery
	trendEvery = 20 * time.Millisecond
	defer func() { trendEvery = was }()

	path := seedDatabase(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pr, pw := io.Pipe()
	defer pr.Close()
	var stderr syncBuffer
	done := make(chan int, 1)
	go func() {
		code := Execute(ctx, []string{
			"serve", "--listen", "127.0.0.1:0", "--api-listen", "127.0.0.1:0",
			"--db", path, "--output", "json",
		}, pw, &stderr)
		pw.Close()
		done <- code
	}()
	var status serveStatus
	if err := json.NewDecoder(pr).Decode(&status); err != nil {
		t.Fatalf("read the status: %v (stderr: %s)", err, stderr.String())
	}
	token := bootstrapToken(t, awaitStderr(t, &stderr, api.TokenPrefix))

	deadline := time.Now().Add(10 * time.Second)
	for {
		ask(t, status.Address, "www.example.com.", zone.TypeA)
		if queriesRecorded(t, status.APIAddress, token) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the trends never showed the queries asked")
		}
		time.Sleep(20 * time.Millisecond)
	}

	cancel()
	select {
	case code := <-done:
		if code != ExitOK {
			t.Fatalf("exit code = %d; stderr: %s", code, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not stop")
	}

	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if rows, err := st.Trends(t.Context(), 1); err != nil || len(rows) == 0 {
		t.Errorf("the minute round holds %d rows (%v) after a stop, want what was open", len(rows), err)
	}
}

// queriesRecorded is whether the hour of trends shows any query.
func queriesRecorded(t *testing.T, apiAddress, token string) bool {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		"http://"+apiAddress+"/api/v1/trends?series=dns.queries", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("get the trends: %v", err)
	}
	defer resp.Body.Close()
	var got gen.Trends
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&got) != nil || len(got.Series) != 1 {
		t.Fatalf("the trends answered %d", resp.StatusCode)
	}
	for _, v := range got.Series[0].Avg {
		if n, err := v.Get(); err == nil && n > 0 {
			return true
		}
	}
	return false
}
