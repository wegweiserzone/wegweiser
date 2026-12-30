package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
)

func TestAPITopListsWhoCalled(t *testing.T) {
	t.Parallel()
	srv := newServer(t)
	mustRun(t, srv, "zone", "list")
	if code, _, _ := run(t, server{addr: srv.addr, token: "weg_guess"}, "zone", "list"); code == ExitOK {
		t.Fatal("a guessed token was let in")
	}

	out := mustRun(t, srv, "api", "top")
	if !strings.HasPrefix(out, "2 requests from ") || !strings.Contains(out, ", 1 refused, 0 failed\n") {
		t.Errorf("first line of\n%s\nwant two requests, one refused", out)
	}
	for _, want := range [][]string{
		{"GET /zones", "2", "1", "0", "ms"},
		{"(no credential)", "weg", "1"},
		{"127.0.0.1", "1", "0"},
	} {
		if lineWith(out, want...) == "" {
			t.Errorf("no line with %v in:\n%s", want, out)
		}
	}
	if strings.Contains(out, " the change") {
		t.Errorf("a request that wrote nothing says where its write spent its time:\n%s", out)
	}
	if strings.Contains(out, "FAILED AT") {
		t.Errorf("a table of failures, though nothing failed:\n%s", out)
	}

	mustRun(t, srv, "zone", "create", "example.com")
	// On a busy machine it may well have waited longer than it worked.
	out = mustRun(t, srv, "api", "top")
	if lineWith(out, "POST /zones", "201", " the change") == "" && lineWith(out, "POST /zones", "201", " in line") == "" {
		t.Errorf("nothing says what the write's time went on:\n%s", out)
	}

	var got gen.TopRequests
	if err := json.Unmarshal([]byte(mustRun(t, srv, "api", "top", "--limit", "1", "--output", "json")), &got); err != nil {
		t.Fatalf("read the JSON: %v", err)
	}
	if len(got.Slowest) != 1 || got.Total != 5 {
		t.Errorf("%d slowest of %d requests, want one of five", len(got.Slowest), got.Total)
	}

	for _, args := range [][]string{{"--range", "7d"}, {"--limit", "0"}} {
		if code, _, errOut := run(t, srv, append([]string{"api", "top"}, args...)...); code != ExitUsage {
			t.Errorf("%v: exit %d (%s), want a usage error", args, code, errOut)
		}
	}
}
