package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/cluster"
)

// routeIn is the row of one route, a zero one where there is none.
func routeIn(got *gen.TopRequests, method, path string) gen.RouteRequests {
	for _, r := range got.Routes {
		if r.Method == method && r.Path == path {
			return r
		}
	}
	return gen.RouteRequests{}
}

// callerIn is the row of one caller, with an empty name for none.
func callerIn(got *gen.TopRequests, name string, via gen.CallerVia) gen.CallerRequests {
	for _, c := range got.Callers {
		if orEmpty(c.Name) == name && c.Via == via {
			return c
		}
	}
	return gen.CallerRequests{}
}

// docs/decisions/d63-who-calls-the-api-is-kept-for-a-day-in-memory.md
func TestTopRequestsSayWhoCalledTheAPI(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	z := h.createZone("example.com.")
	h.do(http.MethodGet, "/zones/"+z.Id, nil)
	h.do(http.MethodGet, "/zones/none", nil, func(r *http.Request) { r.Header.Set("User-Agent", "weg/1.2.3") })
	h.do(http.MethodGet, "/zones", nil, func(r *http.Request) { r.Header.Del("Authorization") })
	h.do(http.MethodGet, "/zones", nil, func(r *http.Request) { r.Header.Set("Authorization", "Bearer guess") })
	session, _ := cookiesOf(t, h.do(http.MethodPost, sessionPath, gen.CreateSession{Token: h.token},
		func(r *http.Request) { r.Header.Del("Authorization") }))
	h.do(http.MethodGet, "/zones", nil, func(r *http.Request) {
		r.Header.Del("Authorization")
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: session})
	})

	var got gen.TopRequests
	h.decode(h.do(http.MethodGet, "/requests/top?limit=100", nil), http.StatusOK, &got)

	if r := routeIn(&got, http.MethodGet, "/zones/{zoneId}"); r.Count != 2 || r.Refused != 1 || r.Timed != 2 ||
		r.MeanMs <= 0 || r.SlowestMs < r.MeanMs {
		t.Errorf("the zone's route is %+v, want two requests, one of them refused, and how long they took", r)
	}
	if c := callerIn(&got, BootstrapName, gen.CallerViaOther); c.Count != 2 {
		t.Errorf("the token by itself is %+v, want creating the zone and reading it", c)
	}
	if c := callerIn(&got, BootstrapName, gen.CallerViaWeg); c.Count != 1 || c.Refused != 1 {
		t.Errorf("the token through weg is %+v, want the one that found no zone", c)
	}
	if c := callerIn(&got, BootstrapName, gen.CallerViaInterface); c.Count != 1 {
		t.Errorf("the token through the interface is %+v, want the page's one request", c)
	}
	// Without a credential, with one that does not fit, and signing in.
	if c := callerIn(&got, "", gen.CallerViaOther); c.Count != 3 || c.Refused != 2 {
		t.Errorf("nobody in particular is %+v, want three requests, two of them refused", c)
	}
	if got.Rejected != 1 || got.Blocked != 0 || len(got.Addresses) != 1 || got.Addresses[0].Address != "127.0.0.1" {
		t.Errorf("failed sign-ins %d and %+v, want the one guess from here", got.Rejected, got.Addresses)
	}
	if len(got.Members) != 1 || !got.Members[0].Member.IsNull() || got.Members[0].Total != got.Total {
		t.Errorf("members %+v, want one without a name", got.Members)
	}
	for _, r := range got.Slowest {
		if strings.Contains(r.Path, z.Id) {
			t.Errorf("%s names a zone", r.Path)
		}
		wrote := r.Method == http.MethodPost && r.Path == "/zones"
		if (r.Spent != nil) != wrote {
			t.Errorf("%s %s spent %+v, want that said of the one write alone", r.Method, r.Path, r.Spent)
		}
		if wrote && (r.Spent.WorkMs <= 0 || r.Spent.WorkMs > r.Ms) {
			t.Errorf("the write took %v ms and spent %+v", r.Ms, r.Spent)
		}
	}

	for _, bad := range []string{"range=7d", "limit=0", "limit=101"} {
		h.decode(h.do(http.MethodGet, "/requests/top?"+bad, nil), http.StatusBadRequest, nil)
	}
	var reader gen.TokenCreated
	h.decode(h.do(http.MethodPost, "/tokens", gen.CreateToken{
		Name: "a reader", Scopes: []gen.Scope{gen.ScopeRead},
	}), http.StatusCreated, &reader)
	h.decode(h.do(http.MethodGet, "/requests/top", nil, func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+reader.Secret)
	}), http.StatusForbidden, nil)
}

// A method is whatever the client sent, up to a megabyte of it, and no
// credential is needed to send one. So it is not kept as sent.
func TestAMethodNobodyDefinedIsNotKept(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for i := range 3 {
		h.do("X"+strings.Repeat("Y", i), "/zones", nil, func(r *http.Request) { r.Header.Del("Authorization") })
	}
	h.do(http.MethodDelete, "/zones", nil)

	var got gen.TopRequests
	h.decode(h.do(http.MethodGet, "/requests/top?limit=100", nil), http.StatusOK, &got)
	if r := routeIn(&got, "other", "unmatched"); r.Count != 3 || len(got.Routes) != 2 {
		t.Errorf("routes %+v, want the three made-up methods in one row", got.Routes)
	}
	if r := routeIn(&got, http.MethodDelete, "unmatched"); r.Count != 1 {
		t.Errorf("routes %+v, want a method that exists kept as sent", got.Routes)
	}
}

// A program talks to one member and somebody guesses at another, so the lists
// are the whole cluster's, and a forwarded write is in them once.
func TestTopRequestsAreTheClustersSum(t *testing.T) {
	t.Parallel()
	leader := newLeading(t)
	leader.do(http.MethodGet, "/zones", nil)
	leader.do(http.MethodGet, "/zones", nil)
	f := newHarness(t, func(cfg *Config) {
		cfg.Cluster = &follower{leader: leader.port, members: []cluster.MemberState{
			{ID: "ns1", Address: leader.port, Role: cluster.RoleVoter, Leader: true},
			{ID: "ns2", Address: "192.0.2.2:8054", Role: cluster.RoleVoter},
			{ID: "ns3", Address: unreachableAddr(t), Role: cluster.RoleVoter},
			{ID: cluster.WitnessPrefix + "a", Address: unreachableAddr(t), Role: cluster.RoleVoter},
		}}
	})
	f.do(http.MethodGet, "/zones", nil)
	f.do(http.MethodPost, "/zones", gen.CreateZone{Name: "example.com."})

	var got gen.TopRequests
	f.decode(f.do(http.MethodGet, "/requests/top", nil), http.StatusOK, &got)
	if r := routeIn(&got, http.MethodGet, "/zones"); r.Count != 3 || r.Timed != 3 || r.MeanMs <= 0 || r.MeanMs > r.SlowestMs {
		t.Errorf("GET /zones is %+v, want the two of the leader and the one here", r)
	}
	if r := routeIn(&got, http.MethodPost, "/zones"); r.Count != 1 {
		t.Errorf("POST /zones is %+v, want the forwarded write counted once", r)
	}
	if got.Total != 4 {
		t.Errorf("total %d, want four", got.Total)
	}
	from := map[string]bool{}
	for _, r := range got.Slowest {
		from[r.Member.MustGet()] = true
	}
	if !from["ns1"] || !from["ns2"] {
		t.Errorf("slowest %+v, want requests of both members, each naming its own", got.Slowest)
	}

	said := map[string]gen.TopRequestsMember{}
	for _, m := range got.Members {
		said[m.Member.MustGet()] = m
	}
	if len(said) != 3 || said["ns1"].Total != 2 || said["ns2"].Total != 2 {
		t.Errorf("members %+v, want ns1 and ns2 with two each, ns3, and no witness", got.Members)
	}
	if tr := said["ns3"].Trouble; tr == nil || !strings.Contains(*tr, "not reached") {
		t.Errorf("ns3 %+v, want it named as not reached", said["ns3"])
	}
}
