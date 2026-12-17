package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/metrics"
)

// harnessWithMetrics is a harness whose metrics the test can read.
func harnessWithMetrics(t *testing.T, tweak ...func(*Config)) (*harness, *metrics.Metrics) {
	t.Helper()
	m := metrics.New()
	h := newHarness(t, append([]func(*Config){func(cfg *Config) { cfg.Metrics = m }}, tweak...)...)
	return h, m
}

// scrape is what /metrics would answer with.
func scrape(t *testing.T, m *metrics.Metrics) string {
	t.Helper()
	var b bytes.Buffer
	if _, err := m.WriteTo(&b); err != nil {
		t.Fatalf("write the metrics: %v", err)
	}
	return b.String()
}

// A request is counted under the route it matched rather than its path, so a
// zone's id never becomes a label, and a refusal counts as much as an answer
// (docs/decisions/d59-a-server-keeps-its-own-trends.md).
func TestTheAPICountsRequestsByRoute(t *testing.T) {
	t.Parallel()
	h, m := harnessWithMetrics(t)

	z := h.createZone("example.com.")
	h.do(http.MethodGet, "/zones/"+z.Id, nil)
	h.do(http.MethodGet, "/no-such-thing", nil)
	h.do(http.MethodGet, "/zones", nil, func(r *http.Request) { r.Header.Del("Authorization") })

	got := scrape(t, m)
	for _, want := range []string{
		`weg_api_requests_total{code="200",route="/api/v1/zones/{zoneId}"} 1`,
		`weg_api_requests_total{code="404",route="unmatched"} 1`,
		`weg_api_requests_total{code="401",route="/api/v1/zones"} 1`,
		`weg_api_request_duration_seconds_count{route="/api/v1/zones/{zoneId}"} 1`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("/metrics lacks %s", want)
		}
	}
	if strings.Contains(got, z.Id) {
		t.Error("a zone id became a label")
	}
}

// A write forwarded to the leader was counted where it came in, so the
// cluster port does not count it a second time.
func TestAForwardedWriteIsCountedOnce(t *testing.T) {
	t.Parallel()
	h, m := harnessWithMetrics(t, func(cfg *Config) { cfg.Cluster = &member{} })
	srv := httptest.NewServer(h.api.Forwarded())
	t.Cleanup(srv.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+basePath+"/zones",
		strings.NewReader(`{"name":"example.com."}`))
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(forwardedHeader, `{"tokenId":"x","name":"someone","scopes":["admin"]}`)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("forward: %v", err)
	}
	resp.Body.Close()

	if got := scrape(t, m); strings.Contains(got, "weg_api_requests_total{") {
		t.Errorf("the cluster port counted a forwarded write:\n%s", got)
	}
}

// A stream is counted once it ends, but its length is how long somebody
// watched, not how long the API took, so it stays out of the timings.
func TestAStreamIsCountedButNotTimedByTheAPI(t *testing.T) {
	t.Parallel()
	h, m := harnessWithMetrics(t)

	sse := h.watch("")
	sse.body.Close()

	counted := `weg_api_requests_total{code="200",route="/api/v1/queries/stream"} 1`
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(scrape(t, m), counted) {
		if time.Now().After(deadline) {
			t.Fatalf("/metrics never counted the stream:\n%s", scrape(t, m))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := scrape(t, m); strings.Contains(got, `weg_api_request_duration_seconds_count{route="/api/v1/queries/stream"}`) {
		t.Error("the stream was timed")
	}
}
