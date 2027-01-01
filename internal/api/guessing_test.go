package api

import (
	"context"
	"net/http"
	"sync/atomic"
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

// Passwords sent at one moment are as many guesses as the same ones sent one
// after the other.
func TestPasswordsSentAtOnceAreLimitedToo(t *testing.T) {
	t.Parallel()
	d := newFakeDirectory()
	var asked atomic.Int32
	answer := make(chan struct{})
	h := newHarness(t, func(cfg *Config) {
		cfg.dialLDAP = func(ctx context.Context, p *apply.IdentityProvider) (directory, error) {
			asked.Add(1)
			select {
			case <-answer:
			case <-time.After(10 * time.Second): // nobody was turned away
			}
			return d.dial(ctx, p)
		}
	})
	p := addDirectory(h, string(apply.GroupsMemberOf), gen.GroupMapping{Group: "admins", Scope: gen.ScopeAdmin})

	const sent, tried = 3 * authBurst, authBurst + 1
	codes := make(chan int, sent)
	for range sent {
		go func() { codes <- signInToDirectory(h, p, "alice", "a guess").StatusCode }()
	}
	for range sent - tried {
		if got := <-codes; got != http.StatusTooManyRequests {
			t.Errorf("status %d while %d passwords wait for the directory, want 429", got, tried)
		}
	}
	close(answer)
	for range tried {
		if got := <-codes; got != http.StatusUnauthorized {
			t.Errorf("status %d for a wrong password, want 401", got)
		}
	}
	if got := asked.Load(); got != tried {
		t.Errorf("the directory was asked about %d of %d passwords, want %d", got, sent, tried)
	}
	if got := signInToDirectory(h, p, "alice", "correct horse").StatusCode; got != http.StatusTooManyRequests {
		t.Errorf("status %d right after them, want 429", got)
	}
}

// Who signs in is not guessing, however many of them share an address.
func TestPasswordsThatFitDoNotSpendTheLimiter(t *testing.T) {
	t.Parallel()
	d := newFakeDirectory()
	h := newHarness(t, func(cfg *Config) { cfg.dialLDAP = d.dial })
	p := addDirectory(h, string(apply.GroupsMemberOf), gen.GroupMapping{Group: "admins", Scope: gen.ScopeAdmin})
	for i := range 2 * authBurst {
		if got := signInToDirectory(h, p, "alice", "correct horse").StatusCode; got != http.StatusCreated {
			t.Fatalf("sign-in %d: status %d, want 201", i, got)
		}
	}
	if n := len(h.api.limiter.buckets); n != 0 {
		t.Errorf("the limiter remembers %d addresses nobody failed from", n)
	}
}

// An address is shut for as long as its rejections say, whoever else fails
// meanwhile, and for no longer because they all came at once.
func TestHowLongAnAddressIsShut(t *testing.T) {
	t.Parallel()
	const addr = "192.0.2.1"
	for name, rejections := range map[string]int{"one more than allowed": authBurst + 1, "hundreds at once": 400} {
		l, now := newAuthLimiter(), time.Now()
		for range rejections {
			l.spend(addr, now)
		}
		l.spend("192.0.2.2", now.Add(authRefill-time.Second))
		if l.allow(addr, now.Add(authRefill-time.Second)) || l.hold(addr, now.Add(authRefill-time.Second)) {
			t.Errorf("%s: another try is let through before the first refill", name)
		}
		if !l.allow(addr, now.Add(authRefill)) {
			t.Errorf("%s: the first refill lets no other try through", name)
		}
		l.spend("192.0.2.2", now.Add(time.Hour))
		if n := len(l.buckets); n != 1 {
			t.Errorf("%s: %d addresses are remembered an hour later, want the one that just failed", name, n)
		}
	}
}
