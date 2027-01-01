package api

import (
	"context"
	"encoding/base64"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/dns"
	"github.com/wegweiserzone/wegweiser/internal/store"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// standings stands in for the prober, answering with whatever its function
// says at the moment it is asked.
type standings func() []dns.ProbeStanding

func (f standings) Standing() []dns.ProbeStanding { return f() }

// serialOf is the serial a zone stands at in a harness's store.
func serialOf(t *testing.T, h *harness, apex string) zone.Serial {
	t.Helper()
	z, err := h.store.ZoneByName(t.Context(), zone.MustParseName(apex))
	if err != nil {
		t.Fatalf("read %s: %v", apex, err)
	}
	return z.SOA.Serial
}

// challengeCommits are the zone's commits an ACME presenter made, newest
// first, with their events.
func challengeCommits(t *testing.T, h *harness, zid, actor string) []gen.Commit {
	t.Helper()
	var out []gen.Commit
	all := h.commits(t, "?zoneId="+zid)
	for i := range all {
		if all[i].Actor == nil || *all[i].Actor != actor {
			continue
		}
		var full gen.Commit
		h.decode(h.do(http.MethodGet, "/commits/"+all[i].Id, nil), http.StatusOK, &full)
		out = append(out, full)
	}
	return out
}

// presenterOf is the harness's presenter, its clock open to the test.
func presenterOf(t *testing.T, h *harness) *challenges {
	t.Helper()
	c, ok := h.api.ACMEPresenter().(*challenges)
	if !ok {
		t.Fatalf("the presenter is a %T", h.api.ACMEPresenter())
	}
	return c
}

// hasEvent says whether a commit adds or removes a TXT record at name.
func hasEvent(c gen.Commit, op gen.EventOp, name, data string) bool {
	if c.Events == nil {
		return false
	}
	return slices.ContainsFunc(*c.Events, func(e gen.Event) bool {
		return e.Op == op && e.Name == name && e.Type == "TXT" && e.Data == data && e.Ttl == 60
	})
}

func TestTheChallengeIsACommitAndGoes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	z := h.createZone("example.com.")

	const name = "_acme-challenge.www.example.com."
	p := h.api.ACMEPresenter()
	if err := p.Present(t.Context(), name, "challenge-value"); err != nil {
		t.Fatalf("present: %v", err)
	}
	if got := h.answers(name, zone.TypeTXT); len(got) != 1 || !strings.Contains(got[0], `"challenge-value"`) {
		t.Errorf("the zone answers %v, want the challenge", got)
	}
	if err := p.CleanUp(t.Context(), name); err != nil {
		t.Fatalf("clean up: %v", err)
	}
	if got := h.answers(name, zone.TypeTXT); len(got) != 0 {
		t.Errorf("the zone still answers %v once the challenge is taken away", got)
	}

	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "acme"
	}
	got := challengeCommits(t, h, z.Id, "acme on "+host)
	if len(got) != 2 {
		t.Fatalf("%d commits by the presenter, want one adding the record and one removing it", len(got))
	}
	for i := range got {
		if got[i].Source != gen.CommitSourceSystem {
			t.Errorf("a challenge commit is recorded as %s, want the server's own doing", got[i].Source)
		}
	}
	if !hasEvent(got[1], gen.EventOpAdd, name, `"challenge-value"`) {
		t.Errorf("the first commit does not add the record: %+v", got[1].Events)
	}
	if !hasEvent(got[0], gen.EventOpDel, name, `"challenge-value"`) {
		t.Errorf("the second commit does not remove it: %+v", got[0].Events)
	}
}

func TestPresentReplacesWhatAnEarlierOrderLeft(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.createZone("example.com.")

	const name = "_acme-challenge.example.com."
	p := h.api.ACMEPresenter()
	for _, v := range []string{"left-behind", "this-order"} {
		if err := p.Present(t.Context(), name, v); err != nil {
			t.Fatalf("present %s: %v", v, err)
		}
	}
	if got := h.answers(name, zone.TypeTXT); len(got) != 1 || !strings.Contains(got[0], "this-order") {
		t.Errorf("the zone answers %v, want the last value alone", got)
	}
	// The record the first Present wrote is gone already; that is no error.
	if err := p.CleanUp(t.Context(), name); err != nil {
		t.Fatalf("clean up: %v", err)
	}
	if got := h.answers(name, zone.TypeTXT); len(got) != 0 {
		t.Errorf("the zone still answers %v once the challenge is taken away", got)
	}
}

// Members ordering one name, such as a wildcard on every member, each answer
// their own challenge without taking the other's away.
func TestMembersOrderingOneNameKeepEachOthersChallenge(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.createZone("example.com.")

	const name = "_acme-challenge.example.com."
	ns1 := presenterOf(t, h)
	ns2 := &challenges{s: ns1.s, api: ns1.api, now: ns1.now, after: ns1.after, mark: "ACME challenge of ns2"}
	if err := ns1.Present(t.Context(), name, "from-ns1"); err != nil {
		t.Fatalf("present on ns1: %v", err)
	}
	if err := ns2.Present(t.Context(), name, "from-ns2"); err != nil {
		t.Fatalf("present on ns2: %v", err)
	}
	if got := h.answers(name, zone.TypeTXT); len(got) != 2 {
		t.Errorf("the zone answers %v, want both members' values", got)
	}

	if err := ns1.CleanUp(t.Context(), name); err != nil {
		t.Fatalf("clean up on ns1: %v", err)
	}
	if got := h.answers(name, zone.TypeTXT); len(got) != 1 || !strings.Contains(got[0], "from-ns2") {
		t.Errorf("the zone answers %v once ns1 is done, want ns2's value alone", got)
	}
}

func TestPresentNeedsAZone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.createZone("example.com.")

	err := h.api.ACMEPresenter().Present(t.Context(), "_acme-challenge.www.example.org.", "v")
	if err == nil || !strings.Contains(err.Error(), "www.example.org") {
		t.Errorf("present outside every zone: %v, want an error naming the name", err)
	}
}

func TestAFollowerHandsTheChallengeToTheLeader(t *testing.T) {
	t.Parallel()
	leader := newLeading(t)
	f := newHarness(t, func(cfg *Config) { cfg.Cluster = &follower{leader: leader.port} })

	// The log would bring the zone to the follower; these stores share none,
	// so it is copied, identifier and all.
	z := leader.createZone("example.com.")
	held, err := leader.store.ZoneByName(t.Context(), zone.MustParseName("example.com."))
	if err != nil {
		t.Fatalf("read the leader's zone: %v", err)
	}
	if uerr := f.store.Update(t.Context(), func(tx store.Tx) error { return tx.CreateZone(t.Context(), held) }); uerr != nil {
		t.Fatalf("copy the zone to the follower: %v", uerr)
	}

	const name = "_acme-challenge.example.com."
	if perr := f.api.ACMEPresenter().Present(t.Context(), name, "from-ns2"); perr != nil {
		t.Fatalf("present on the follower: %v", perr)
	}
	got := challengeCommits(t, leader.harness, z.Id, "acme on ns2")
	if len(got) != 1 || !hasEvent(got[0], gen.EventOpAdd, name, `"from-ns2"`) ||
		got[0].Source != gen.CommitSourceSystem {
		t.Errorf("the leader holds %+v, want the follower's challenge under its name, as the server's own", got)
	}
}

// Only the leader knows whether the secondaries hold the challenge (D36). A
// follower that took its own empty list for the answer would have the CA ask
// them too early.
func TestAFollowerWaitsForWhatTheLeaderKnowsOfTheSecondaries(t *testing.T) {
	t.Parallel()
	outcome := atomic.Pointer[dns.ProbeOutcome]{}
	outcome.Store(ptr(dns.ProbeBehind))
	leader := newLeading(t, func(cfg *Config) {
		cfg.Secondaries = standings(func() []dns.ProbeStanding {
			return []dns.ProbeStanding{{
				Zone: zone.MustParseName("example.com."), Outcome: *outcome.Load(), Serial: zone.NewSerial(1000), Known: true,
			}}
		})
	})
	member := &follower{leader: leader.port}
	f := newHarness(t, func(cfg *Config) { cfg.Cluster, cfg.Secondaries = member, standing{} })
	f.api.cluster = nil // for the one write that is here through the log
	z := f.createZone("example.com.")
	made := f.createRecord(z.Id, gen.CreateRecord{Name: "_acme-challenge.example.com.", Type: "TXT", Data: `"v"`})
	f.api.cluster = member

	p, apex, rid := presenterOf(t, f), zone.MustParseName("example.com."), zone.RecordID(made.Record.Id)
	if done, err := p.inStep(t.Context(), apex, rid); err != nil || done {
		t.Errorf("in step = %v, %v with the secondary behind; want not yet", done, err)
	}
	member.leader = ""
	if done, err := p.inStep(t.Context(), apex, rid); err != nil || done {
		t.Errorf("in step = %v, %v with nobody leading; want not yet", done, err)
	}
	member.leader = leader.port
	outcome.Store(ptr(dns.ProbeInStep))
	if done, err := p.inStep(t.Context(), apex, rid); err != nil || !done {
		t.Errorf("in step = %v, %v with the secondary in step; want done", done, err)
	}
}

func TestPresentWaitsForTheSecondaries(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	var h *harness
	h = newHarness(t, func(cfg *Config) {
		cfg.Secondaries = standings(func() []dns.ProbeStanding {
			st := dns.ProbeStanding{
				Zone: zone.MustParseName("example.com."), Outcome: dns.ProbeBehind,
				Serial: serialOf(t, h, "example.com."), Known: true,
			}
			// The first look finds the secondary behind, the second in step.
			if asked.Add(1) > 1 {
				st.Outcome = dns.ProbeInStep
			}
			return []dns.ProbeStanding{st, {Zone: zone.MustParseName("example.org."), Outcome: dns.ProbeSilent}}
		})
	})
	h.createZone("example.com.")

	p := presenterOf(t, h)
	var waited atomic.Int32
	p.after = func(time.Duration) <-chan time.Time {
		waited.Add(1)
		return time.After(0)
	}
	if err := p.Present(t.Context(), "_acme-challenge.example.com.", "v"); err != nil {
		t.Fatalf("present: %v", err)
	}
	if asked.Load() != 2 || waited.Load() != 1 {
		t.Errorf("asked %d times, waited %d times; want twice and once", asked.Load(), waited.Load())
	}

	t.Run("a secondary in step at the old serial is not done", func(t *testing.T) {
		before := serialOf(t, h, "example.com.")
		asked.Store(1)
		h.api.secondaries = standings(func() []dns.ProbeStanding {
			serial := before
			if asked.Add(1) > 2 {
				serial = serialOf(t, h, "example.com.")
			}
			return []dns.ProbeStanding{{
				Zone: zone.MustParseName("example.com."), Outcome: dns.ProbeInStep, Serial: serial, Known: true,
			}}
		})
		waited.Store(0)
		if err := p.Present(t.Context(), "_acme-challenge.example.com.", "w"); err != nil {
			t.Fatalf("present: %v", err)
		}
		if waited.Load() != 1 {
			t.Errorf("waited %d times, want once for the secondary to reach the new serial", waited.Load())
		}
	})
}

// On a member that does not lead, other writes to the zone can arrive through
// the log ahead of the challenge. The serial has moved then, and secondaries in
// step at it do not hold the challenge yet.
func TestASerialThatMovedIsNotTheChallengeArriving(t *testing.T) {
	t.Parallel()
	var h *harness
	h = newHarness(t, func(cfg *Config) {
		cfg.Secondaries = standings(func() []dns.ProbeStanding {
			return []dns.ProbeStanding{{
				Zone: zone.MustParseName("example.com."), Outcome: dns.ProbeInStep,
				Serial: serialOf(t, h, "example.com."), Known: true,
			}}
		})
	})
	z := h.createZone("example.com.")
	h.decode(h.do(http.MethodPost, "/zones/"+z.Id+"/records", gen.CreateRecord{
		Name: "www.example.com.", Type: "A", Data: "192.0.2.1",
	}), http.StatusCreated, nil)

	p := presenterOf(t, h)
	apex := zone.MustParseName("example.com.")
	if done, err := p.inStep(t.Context(), apex, zone.RecordID("not-arrived-yet")); err != nil || done {
		t.Errorf("in step = %v, %v before the challenge arrived; want not yet", done, err)
	}

	var waited atomic.Int32
	p.after = func(time.Duration) <-chan time.Time {
		waited.Add(1)
		return time.After(0)
	}
	if err := p.Present(t.Context(), "_acme-challenge.example.com.", "v"); err != nil {
		t.Fatalf("present: %v", err)
	}
	if waited.Load() != 0 {
		t.Errorf("waited %d times once the challenge was here and the secondary in step, want none", waited.Load())
	}
}

func TestPresentGivesUpWaitingAfterTwoMinutes(t *testing.T) {
	t.Parallel()
	var (
		mu       sync.Mutex
		reported []error
	)
	h := newHarness(t, func(cfg *Config) {
		cfg.Secondaries = standings(func() []dns.ProbeStanding {
			return []dns.ProbeStanding{{Zone: zone.MustParseName("example.com."), Outcome: dns.ProbeSilent}}
		})
		cfg.OnError = func(err error) {
			mu.Lock()
			defer mu.Unlock()
			reported = append(reported, err)
		}
	})
	h.createZone("example.com.")

	clock := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	p := presenterOf(t, h)
	p.now = func() time.Time { return clock }
	waits := 0
	p.after = func(d time.Duration) <-chan time.Time {
		waits++
		clock = clock.Add(d)
		return time.After(0)
	}
	if err := p.Present(t.Context(), "_acme-challenge.example.com.", "v"); err != nil {
		t.Fatalf("a secondary that never catches up is not an error: %v", err)
	}
	if waits != 60 {
		t.Errorf("waited %d times, want every 2 s for 2 min", waits)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reported) != 1 || !strings.Contains(reported[0].Error(), "example.com") {
		t.Errorf("reported %v, want the zone whose secondaries did not catch up", reported)
	}
}

func TestPresentStopsWaitingWhenCancelled(t *testing.T) {
	t.Parallel()
	h := newHarness(t, func(cfg *Config) {
		cfg.Secondaries = standings(func() []dns.ProbeStanding {
			return []dns.ProbeStanding{{Zone: zone.MustParseName("example.com."), Outcome: dns.ProbeSilent}}
		})
	})
	h.createZone("example.com.")

	ctx, cancel := context.WithCancel(t.Context())
	p := presenterOf(t, h)
	p.after = func(time.Duration) <-chan time.Time {
		cancel()
		return nil
	}
	if err := p.Present(ctx, "_acme-challenge.example.com.", "v"); err == nil {
		t.Error("a cancelled wait returned no error")
	}
}

func TestACMERefusesANameNoZoneHolds(t *testing.T) {
	t.Parallel()
	h := newHarness(t, withCerts(t))
	h.createZone("example.com.")

	var problem gen.Problem
	h.decode(h.do(http.MethodPut, "/certificate/acme", gen.CertificateACME{
		Directory: "letsencrypt", Names: []string{"*.example.com", "www.example.org"},
	}), http.StatusUnprocessableEntity, &problem)
	if problem.Detail == nil || !strings.Contains(*problem.Detail, "www.example.org") {
		t.Errorf("the refusal reads %+v, want it to name the name", problem)
	}
	var st gen.CertificateState
	h.decode(h.do(http.MethodGet, "/certificate", nil), http.StatusOK, &st)
	if st.Acme != nil {
		t.Errorf("a refused configuration is in force: %+v", st.Acme)
	}

	t.Run("a zone that is switched off", func(t *testing.T) {
		off := true
		z := h.createZone("example.net.")
		h.decode(h.do(http.MethodPatch, "/zones/"+z.Id, gen.UpdateZone{Disabled: &off}), http.StatusOK, nil)
		var problem gen.Problem
		h.decode(h.do(http.MethodPut, "/certificate/acme", gen.CertificateACME{
			Directory: "letsencrypt", Names: []string{"www.example.net"},
		}), http.StatusUnprocessableEntity, &problem)
		if problem.Detail == nil || !strings.Contains(*problem.Detail, "switched off") {
			t.Errorf("the refusal reads %+v, want it to say the zone is off", problem)
		}
	})
}

// A client cannot have its write recorded as the server's own: the header
// that could say so is read on the cluster port alone, and overwritten on
// the way there.
func TestAClientCannotWriteAsTheServer(t *testing.T) {
	t.Parallel()
	leader := newLeading(t)
	f := newHarness(t, func(cfg *Config) { cfg.Cluster = &follower{leader: leader.port} })
	z := leader.createZone("example.com.")
	claim := func(r *http.Request) {
		r.Header.Set(forwardedHeader, `{"tokenId":"x","name":"acme on ns1","scopes":["write"],"system":true}`)
	}

	// A value of its own per path: replacing a set with what it holds is no
	// commit, and would leave nothing to look at.
	for _, tc := range []struct {
		h     *harness
		value string
	}{{leader.harness, `"v"`}, {f, `"w"`}} {
		body := gen.ReplaceRRsets{Rrsets: []gen.RRset{{
			Name: "www.example.com.", Type: "TXT", Records: []gen.RRsetMember{{Data: tc.value}},
		}}}
		tc.h.decode(tc.h.do(http.MethodPut, "/zones/"+z.Id+"/rrsets", body, claim), http.StatusOK, nil)
	}
	edits := 0
	for _, c := range leader.commits(t, "?zoneId="+z.Id+"&kind=edit") {
		edits++
		if c.Source == gen.CommitSourceSystem {
			t.Errorf("a client's write is recorded as the server's own: %+v", c)
		}
	}
	if edits != 2 {
		t.Errorf("the leader holds %d edits, want one written here and one forwarded", edits)
	}
}

func TestACMEIsSetUpAndItsKeyNeverAnswered(t *testing.T) {
	t.Parallel()
	h := newHarness(t, withCerts(t))
	h.createZone("example.com.")

	key := base64.RawURLEncoding.EncodeToString([]byte("the-hmac-key-the-ca-handed-out"))
	keyID, email := "kid-1", "hostmaster@example.com"
	var set gen.CertificateState
	resp := h.do(http.MethodPut, "/certificate/acme", gen.CertificateACME{
		Directory: "letsencrypt-staging", Email: &email,
		Names:    []string{"ns1.example.com", "*.example.com"},
		EabKeyId: &keyID, EabKey: &key,
	})
	body := bodyOf(t, resp, http.StatusAccepted)
	h.decode(h.do(http.MethodGet, "/certificate", nil), http.StatusOK, &set)

	a := set.Acme
	if a == nil {
		t.Fatal("the certificate says nothing about ACME once it is set up")
	}
	if a.Directory != "https://acme-staging-v02.api.letsencrypt.org/directory" ||
		!slices.Equal(a.Names, []string{"ns1.example.com", "*.example.com"}) ||
		!a.Eab || a.Email == nil || *a.Email != email || a.NextRenewal == nil {
		t.Errorf("ACME reads %+v", a)
	}
	for _, b := range []string{body, bodyOf(t, h.do(http.MethodGet, "/certificate", nil), http.StatusOK)} {
		if strings.Contains(b, key) {
			t.Errorf("a body carries the EAB key:\n%s", b)
		}
	}

	t.Run("a key that is not base64url is refused", func(t *testing.T) {
		bad := "not base64url!"
		h.decode(h.do(http.MethodPut, "/certificate/acme", gen.CertificateACME{
			Directory: "letsencrypt", Names: []string{"example.com"}, EabKeyId: &keyID, EabKey: &bad,
		}), http.StatusUnprocessableEntity, nil)
	})
	t.Run("padding is accepted", func(t *testing.T) {
		padded := base64.URLEncoding.EncodeToString([]byte("a key of 32 bytes, padded at end"))
		h.decode(h.do(http.MethodPut, "/certificate/acme", gen.CertificateACME{
			Directory: "letsencrypt", Names: []string{"example.com"}, EabKeyId: &keyID, EabKey: &padded,
		}), http.StatusAccepted, nil)
	})
}
