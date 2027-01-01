package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/apply"
	"github.com/wegweiserzone/wegweiser/internal/cluster"
	"github.com/wegweiserzone/wegweiser/internal/dns"
	"github.com/wegweiserzone/wegweiser/internal/store"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// follower stands in for a member that does not lead. It reaches the leader
// over plain TCP, which is all a test needs of the cluster port.
type follower struct {
	leader  string
	stall   *cluster.Stall
	removed bool
	members []cluster.MemberState
	// leaderID is who leads; empty is ns1.
	leaderID string
	// contact is how long ago it heard from the leader; zero is never.
	contact time.Duration
}

func (f *follower) Following() (cluster.Following, bool) {
	return cluster.Following{Contact: f.contact, Heard: f.contact > 0}, !f.removed && f.stall == nil
}

func (f *follower) Init(context.Context) error { return cluster.ErrMember }
func (f *follower) Member() (id, addr string)  { return "ns2", "192.0.2.2:8054" }
func (f *follower) Replicating() bool          { return true }

func (f *follower) Status(context.Context) (cluster.Status, error) {
	return cluster.Status{Stall: f.stall, Removed: f.removed, Members: f.members}, nil
}

func (f *follower) IsLeader() bool { return false }
func (f *follower) Leader() (id, addr string) {
	if f.leaderID != "" {
		return f.leaderID, f.leader
	}
	return "ns1", f.leader
}
func (f *follower) Remove(string) error { return cluster.ErrNotLeader }
func (f *follower) Left() error {
	switch {
	case f.stall != nil:
		return f.stall.Err()
	case f.removed:
		return cluster.ErrRemoved
	}
	return nil
}

func (f *follower) DialForward(ctx context.Context, addr string) (net.Conn, error) {
	return new(net.Dialer).DialContext(ctx, "tcp", addr)
}

// leading is a harness that leads, with the cluster port served on a socket
// of its own, and what the last write forwarded to it carried.
type leading struct {
	*harness
	port    string
	carried atomic.Pointer[http.Header]
}

func newLeading(t *testing.T, tweak ...func(*Config)) *leading {
	t.Helper()
	l := &leading{}
	l.harness = newHarness(t, append([]func(*Config){
		func(cfg *Config) { cfg.Cluster = &member{started: true} },
	}, tweak...)...)
	forwarded := l.api.Forwarded()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Clone()
		l.carried.Store(&h)
		forwarded.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	l.port = strings.TrimPrefix(srv.URL, "http://")
	return l
}

func zoneNames(h *harness) []string {
	h.t.Helper()
	var page gen.ZonePage
	h.decode(h.do(http.MethodGet, "/zones", nil), http.StatusOK, &page)
	names := make([]string, 0, len(page.Items))
	for i := range page.Items {
		names = append(names, page.Items[i].Name)
	}
	return names
}

// D40: a write that lands on a member that does not lead is carried out by the
// one that does, and the caller is answered with what that member answered.
func TestAFollowerForwardsAWrite(t *testing.T) {
	t.Parallel()
	leader := newLeading(t)
	f := newHarness(t, func(cfg *Config) { cfg.Cluster = &follower{leader: leader.port} })

	var made gen.Zone
	resp := f.do(http.MethodPost, "/zones", gen.CreateZone{Name: "example.com."})
	if got := spentIn(resp.Header); got.Work <= 0 {
		t.Errorf("%s: %q, want where the leader's time went", timingHeader, resp.Header.Get(timingHeader))
	}
	f.decode(resp, http.StatusCreated, &made)
	if made.Name != "example.com." {
		t.Errorf("the answer names %q, want the zone the leader created", made.Name)
	}

	if got := zoneNames(leader.harness); len(got) != 1 || got[0] != "example.com." {
		t.Errorf("the leader holds %v, want the zone the follower was asked for", got)
	}
	// Reads are answered where they land. In a cluster the log would bring
	// the zone here a moment later; these two stores share no log.
	if got := zoneNames(f); len(got) != 0 {
		t.Errorf("the follower holds %v, want the write to have gone to the leader alone", got)
	}

	t.Run("the identity travels, the credential stays behind", func(t *testing.T) {
		h := leader.carried.Load()
		if h == nil {
			t.Fatal("nothing reached the leader")
		}
		if h.Get("Authorization") != "" || h.Get("Cookie") != "" {
			t.Errorf("the forwarded write carried a credential: %v", *h)
		}
		var who forwardedSubject
		if err := json.Unmarshal([]byte(h.Get(forwardedHeader)), &who); err != nil {
			t.Fatalf("the forwarded write says nothing readable about who it is from: %v", err)
		}
		if who.Name != BootstrapName || len(who.Scopes) == 0 {
			t.Errorf("forwarded as %+v, want the follower's caller", who)
		}
	})
}

// Logging in writes nothing, so it is answered where it lands and works while
// no member leads (D51).
func TestALoginStaysWhereItLands(t *testing.T) {
	t.Parallel()
	f := newHarness(t, func(cfg *Config) { cfg.Cluster = &follower{leader: hangupAddr(t)} })

	resp := f.do(http.MethodPost, "/auth/session", map[string]string{"token": f.token},
		func(r *http.Request) { r.Header.Del("Authorization") })
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		t.Errorf("logging in on a follower is %d, want it answered here", resp.StatusCode)
	}
}

// D51: logging out on a member that does not lead clears the browser there and
// hands the leader the session to record, so that no member opens it again.
func TestALogoutOnAFollowerIsRecordedByTheLeader(t *testing.T) {
	t.Parallel()
	leader := newLeading(t)
	f := newHarness(t, func(cfg *Config) { cfg.Cluster = &follower{leader: leader.port} })

	resp := f.do(http.MethodPost, sessionPath, gen.CreateSession{Token: f.token},
		func(r *http.Request) { r.Header.Del("Authorization") })
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("open a session on the follower: status %d", resp.StatusCode)
	}
	value, csrf := cookiesOf(t, resp)
	out := f.do(http.MethodDelete, sessionPath, nil, func(r *http.Request) {
		r.Header.Del("Authorization")
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: value})
		r.Header.Set(csrfHeader, csrf)
	})
	if out.StatusCode != http.StatusNoContent {
		t.Fatalf("log out on the follower: status %d", out.StatusCode)
	}

	var ended []apply.EndedSession
	if err := leader.store.View(t.Context(), func(r store.Reader) error {
		var verr error
		ended, verr = apply.StoredEndedSessions(t.Context(), r)
		return verr
	}); err != nil {
		t.Fatalf("read what the leader ended: %v", err)
	}
	if len(ended) != 1 || ended[0].Until.IsZero() {
		t.Errorf("the leader holds %+v, want the session the follower ended", ended)
	}
}

func TestAWriteWithNoLeaderToTakeIt(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		member *follower
		want   string
	}{
		{"no member leads", &follower{}, "no leader"},
		{"the leader cannot be reached", &follower{leader: "127.0.0.1:0"}, "could not be reached"},
		{"the leader goes before it answers", &follower{leader: hangupAddr(t)}, "not confirmed"},
		{"this member has left the cluster", &follower{leader: hangupAddr(t), stall: &cluster.Stall{
			Entry: 7, Reason: errors.New("disk full"), At: time.Now(),
		}}, "behind"},
		{"this member has been taken out", &follower{leader: hangupAddr(t), removed: true}, "has left"},
		{"a witness leads", &follower{leader: hangupAddr(t), leaderID: cluster.WitnessPrefix + "w"}, "able to take a write"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newHarness(t, func(cfg *Config) { cfg.Cluster = tc.member })

			var problem gen.Problem
			f.decode(f.do(http.MethodPost, "/zones", gen.CreateZone{Name: "example.com."}),
				http.StatusServiceUnavailable, &problem)
			if problem.Type != typeUnavailable || !strings.Contains(strings.ToLower(problem.Title), tc.want) {
				t.Errorf("problem = %+v, want it unavailable and saying %q", problem, tc.want)
			}
		})
	}
}

// Only the leader asks the secondaries (D36), so the question goes to it, and
// an empty list would say that there are none.
func TestAFollowerAsksTheLeaderWhereTheSecondariesStand(t *testing.T) {
	t.Parallel()
	found := standing{{
		Zone: zone.MustParseName("example.com."), Target: netip.MustParseAddrPort("192.0.2.53:53"),
		Outcome: dns.ProbeInStep, Serial: zone.NewSerial(4), Known: true, At: time.Now(),
	}}
	leader := newLeading(t, func(cfg *Config) { cfg.Secondaries = found })
	f := newHarness(t, func(cfg *Config) {
		cfg.Cluster, cfg.Secondaries = &follower{leader: leader.port}, standing{}
	})
	if got := f.secondaryStatus(t); len(got) != 1 || got[0].Zone != "example.com." {
		t.Errorf("the follower answers %+v, want what the leader found", got)
	}

	// The cluster port of a member that led until a moment ago.
	late := newLeading(t, func(cfg *Config) { cfg.Cluster, cfg.Secondaries = &follower{}, standing{} })
	for name, member := range map[string]*follower{
		"no member leads":              {},
		"a witness leads":              {leader: late.port, leaderID: cluster.WitnessPrefix + "w"},
		"the leader cannot be reached": {leader: unreachableAddr(t)},
		"the lead has moved meanwhile": {leader: late.port},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newHarness(t, func(cfg *Config) { cfg.Cluster, cfg.Secondaries = member, standing{} })
			var problem gen.Problem
			f.decode(f.do(http.MethodGet, "/secondary-status", nil), http.StatusServiceUnavailable, &problem)
			if problem.Detail == nil || !strings.Contains(*problem.Detail, "only the member that leads asks") {
				t.Errorf("problem = %+v, want it to say whose question this is", problem)
			}
		})
	}
}

// Only a member forwards writes, and only to a member: a node that has not
// joined would write a forwarded change to its own store and nowhere else.
func TestOnlyAMemberTakesAForwardedWrite(t *testing.T) {
	t.Parallel()
	h := newHarness(t, func(cfg *Config) { cfg.Cluster = &member{} })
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
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("a node in no cluster took a forwarded write: status %d", resp.StatusCode)
	}
	if got := zoneNames(h); len(got) != 0 {
		t.Errorf("it holds %v afterwards, want nothing", got)
	}
}

// Every route in the specification is sorted into one that writes, and is
// forwarded, or one that is answered where it lands. Reading is the second
// kind; a route that changes something and is still answered locally is
// named here, so that adding one is a decision rather than an accident.
func TestEveryRouteIsSortedForForwarding(t *testing.T) {
	t.Parallel()
	local := map[string]bool{
		"POST /auth/session":           true, // signing in writes nothing (D51)
		"DELETE /auth/session":         true, // the member hands the leader the session itself
		"POST /auth/ldap/{providerId}": true, // signing in writes nothing (D51)
		"POST /cluster/init":           true, // this node, and no other, starts a cluster (D44)
		// Writes nothing, and is about whether the member asked reaches the provider.
		"POST /identity-providers/check": true,
		// Writes nothing: what it issues is sealed, and kept by nobody.
		"POST /identity-providers/{providerId}/try-sign-in": true,
		// A member's certificate is its own, and asked of it (D55).
		"GET /certificate":            true,
		"PUT /certificate":            true,
		"DELETE /certificate":         true,
		"POST /certificate/request":   true,
		"PUT /certificate/request":    true,
		"DELETE /certificate/request": true,
		"PUT /certificate/acme":       true,
	}

	spec, err := gen.GetSpec()
	if err != nil {
		t.Fatalf("read the specification: %v", err)
	}
	seen := map[string]bool{}
	for path, item := range spec.Paths.Map() {
		for method := range item.Operations() {
			key := method + " " + path
			seen[key] = true
			switch {
			case writes[key] && local[key]:
				t.Errorf("%s is listed as both forwarded and local", key)
			case method == http.MethodGet && writes[key]:
				t.Errorf("%s is a read and is listed as forwarded", key)
			case method != http.MethodGet && !writes[key] && !local[key]:
				t.Errorf("%s is neither forwarded nor named as local; sort it in forward.go", key)
			}
		}
	}
	for key := range writes {
		if !seen[key] {
			t.Errorf("%s is listed as forwarded and is not in the specification", key)
		}
	}
	for key := range leaderKnows {
		if !seen[key] || !strings.HasPrefix(key, http.MethodGet+" ") {
			t.Errorf("%s is listed as a read for the leader, and the specification has no such read", key)
		}
	}
}

// unreachableAddr is a loopback address nothing listens on.
func unreachableAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	return addr
}

// hangupAddr is a loopback address that hangs up on whatever connects, for a
// leader that is gone before it answers. Its port is held until the test ends: one
// from unreachableAddr is free for a server a parallel test starts, and the
// write meant to fail would be answered by that server instead.
func hangupAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	return l.Addr().String()
}

// D57: the condition on a write travels with it, and the member that leads is
// the one that checks it, after everything committed before it is applied.
func TestAFollowerForwardsTheConditionOnAWrite(t *testing.T) {
	t.Parallel()
	leader := newLeading(t)
	f := newHarness(t, func(cfg *Config) { cfg.Cluster = &follower{leader: leader.port} })

	z, _, stale := versioned(leader.harness, "example.com.")
	resp := f.do(http.MethodPatch, "/zones/"+z.Id, gen.UpdateZone{DefaultTtl: ptr(int64(300))},
		withIfMatch(stale))
	if resp.StatusCode != http.StatusPreconditionFailed {
		t.Errorf("status = %d, want the 412 the leader answered with", resp.StatusCode)
	}
	if h := leader.carried.Load(); h == nil || h.Get("If-Match") != stale {
		t.Errorf("the leader was not told the version the write expects")
	}
}

// Only the health check goes without a credential, and not whatever ends in
// its name: a member that does not lead has nobody to pass such a write on as.
func TestOnlyTheHealthCheckNeedsNoCredential(t *testing.T) {
	t.Parallel()
	leader := newLeading(t)
	for name, h := range map[string]*harness{
		"the leader": leader.harness,
		"a follower": newHarness(t, func(cfg *Config) { cfg.Cluster = &follower{leader: leader.port} }),
	} {
		for _, req := range []string{
			"DELETE /zones/healthz", "DELETE /records/healthz", "DELETE /tokens/healthz",
			"DELETE /cluster/members/healthz", "POST /zones/auth/session",
		} {
			method, path, _ := strings.Cut(req, " ")
			resp := h.do(method, path, nil, func(r *http.Request) { r.Header.Del("Authorization") })
			if resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("%s: %s without a credential is %d, want 401", name, req, resp.StatusCode)
			}
		}
	}
}

// Neither a browser nor a proxy is to keep an answer, which may hold a secret.
func TestNoAnswerIsKept(t *testing.T) {
	t.Parallel()
	leader := newLeading(t)
	f := newHarness(t, func(cfg *Config) { cfg.Cluster = &follower{leader: leader.port} })
	var key gen.TSIGKeySecret
	leader.decode(leader.do(http.MethodPost, "/tsig-keys", gen.CreateTSIGKey{Name: "ns2."}), http.StatusCreated, &key)

	for name, resp := range map[string]*http.Response{
		"a secret":           leader.do(http.MethodGet, "/tsig-keys/"+key.Key.Id+"/secret", nil),
		"a list":             leader.do(http.MethodGet, "/zones", nil),
		"a refusal":          leader.do(http.MethodGet, "/zones", nil, func(r *http.Request) { r.Header.Del("Authorization") }),
		"the live view":      leader.do(http.MethodGet, strings.TrimPrefix(streamPath, basePath), nil),
		"a forwarded change": f.do(http.MethodPost, "/zones", gen.CreateZone{Name: "example.com."}),
	} {
		if got := resp.Header.Values("Cache-Control"); len(got) != 1 || got[0] != "no-store" {
			t.Errorf("%s (%d): Cache-Control is %q, want no-store once", name, resp.StatusCode, got)
		}
	}
}
