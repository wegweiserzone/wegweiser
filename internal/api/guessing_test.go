package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/apply"
	"github.com/wegweiserzone/wegweiser/internal/findings"
	"github.com/wegweiserzone/wegweiser/internal/metrics"
	"github.com/wegweiserzone/wegweiser/internal/trends"
)

// Somebody guessing from one address is let through every six seconds and
// turned away in between, so counting the 401s alone reads a flood of guesses
// as next to nothing (docs/decisions/d60-a-server-says-when-something-is-wrong.md).
func TestGuessingFromOneAddressIsAFinding(t *testing.T) {
	t.Parallel()
	h, m := harnessWithMetrics(t)
	now := time.Now()
	h.api.now = func() time.Time { return now }

	w, err := findings.Open(t.Context(), h.store)
	if err != nil {
		t.Fatalf("open the watcher: %v", err)
	}
	var last metrics.Cumulative
	// Ten seconds in which somebody guessed so many times, as weg serve sees them.
	pass := func(guesses int) {
		t.Helper()
		for range guesses {
			h.do(http.MethodGet, "/zones", nil, func(r *http.Request) {
				r.Header.Set("Authorization", "Bearer "+TokenPrefix+"guess")
			})
		}
		now = now.Add(10 * time.Second)
		cur, cerr := m.Cumulative(now)
		if cerr != nil {
			t.Fatalf("read the metrics: %v", cerr)
		}
		if p, ok := trends.Derive(last, cur, nil); ok {
			if oerr := w.Observe(t.Context(), now, p); oerr != nil {
				t.Fatalf("observe: %v", oerr)
			}
		}
		last = cur
	}

	for range 40 {
		pass(0)
	}
	if active := w.Active(); len(active) != 0 {
		t.Fatalf("nobody has guessed yet, but active = %+v", active)
	}
	for range 4 {
		pass(50)
	}
	if active := w.Active(); len(active) != 1 || active[0].Rule != "api.blocked" {
		t.Errorf("active = %+v after 40 seconds of five guesses a second, want api.blocked", active)
	}
}

// A sign-in that fails is counted whichever way it came in, and a request that
// presented nothing is not a guess.
func TestFailedSignInsAreCounted(t *testing.T) {
	t.Parallel()
	d := newFakeDirectory()
	h, m := harnessWithMetrics(t, func(cfg *Config) { cfg.dialLDAP = d.dial })
	p := addDirectory(h, string(apply.GroupsMemberOf), gen.GroupMapping{Group: "admins", Scope: gen.ScopeAdmin})

	bare := func(r *http.Request) { r.Header.Del("Authorization") }
	h.do(http.MethodGet, "/zones", nil, bare)
	signInToDirectory(h, p, "alice", "a guess")
	h.do(http.MethodPost, "/auth/session", map[string]string{"token": "a guess"}, bare)

	c, err := m.Cumulative(time.Now())
	if err != nil {
		t.Fatalf("read the metrics: %v", err)
	}
	if got := c.Counters["api.rejected"]; got != 2 {
		t.Errorf("api.rejected = %v, want the password and the token", got)
	}
}
