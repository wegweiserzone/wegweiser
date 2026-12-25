package api

import (
	"context"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/cluster"
	"github.com/wegweiserzone/wegweiser/internal/dns"
	"github.com/wegweiserzone/wegweiser/internal/traffic"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// askedBy gives a harness a tally that has counted one query for each client
// given, the names below example.com in its one zone and the rest in none.
func askedBy(t *testing.T, name string, clients ...string) func(*Config) {
	t.Helper()
	return func(cfg *Config) {
		ta, err := traffic.New(func(n zone.Name) (zone.Name, bool) {
			apex := zone.MustParseName("example.com.")
			return apex, n.IsSubDomainOf(apex)
		}, time.Now)
		if err != nil {
			t.Fatalf("new tally: %v", err)
		}
		ctx, stop := context.WithCancel(context.Background())
		t.Cleanup(stop)
		go ta.Run(ctx)
		for _, c := range clients {
			ta.Observe(dns.Event{
				At: time.Now(), Client: netip.AddrPortFrom(netip.MustParseAddr(c), 5353),
				Name: name, Type: zone.TypeA,
			})
		}
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			top, verr := ta.View("1h", 1)
			if verr != nil || time.Now().After(deadline) {
				t.Fatalf("the queries were never counted: %+v, %v", top, verr)
			}
			if top.Total == len(clients) {
				break
			}
		}
		cfg.Traffic = ta
	}
}

// docs/decisions/d62-who-asks-is-kept-for-a-day-in-memory.md
func TestTopQueriesSayWhoAskedForWhat(t *testing.T) {
	t.Parallel()
	h := newHarness(t, askedBy(t, "www.example.com.", "192.0.2.1", "192.0.2.2", "192.0.2.2"))

	var got gen.TopQueries
	h.decode(h.do(http.MethodGet, "/queries/top?limit=1", nil), http.StatusOK, &got)
	if got.Total != 3 || got.Estimated || got.Range != "1h" {
		t.Errorf("got %+v, want three queries counted over the default hour", got)
	}
	if len(got.Clients) != 1 || got.Clients[0] != (gen.QueryCount{Value: "192.0.2.2", Count: 2}) {
		t.Errorf("clients %+v, want the louder one alone", got.Clients)
	}
	if len(got.Members) != 1 || !got.Members[0].Member.IsNull() || got.Members[0].Total != 3 {
		t.Errorf("members %+v, want one without a name", got.Members)
	}

	for _, bad := range []string{"range=7d", "limit=0", "limit=101"} {
		h.decode(h.do(http.MethodGet, "/queries/top?"+bad, nil), http.StatusBadRequest, nil)
	}
	h.decode(newHarness(t).do(http.MethodGet, "/queries/top", nil), http.StatusNotFound, nil)
}

// An attack seldom reaches only the member whose page is open, so the lists
// are the whole cluster's, and say so where they are not.
func TestTopQueriesAreTheClustersSum(t *testing.T) {
	t.Parallel()
	leader := newLeading(t, askedBy(t, "elsewhere.invalid.", "192.0.2.1", "192.0.2.9", "192.0.2.9"))
	older := newLeading(t) // counts nothing, as a version before this one
	f := newHarness(t, askedBy(t, "www.example.com.", "192.0.2.1", "192.0.2.1", "192.0.2.3"), func(cfg *Config) {
		cfg.Cluster = &follower{leader: leader.port, members: []cluster.MemberState{
			{ID: "ns1", Address: leader.port, Role: cluster.RoleVoter, Leader: true},
			{ID: "ns2", Address: "192.0.2.2:8054", Role: cluster.RoleVoter},
			{ID: "ns3", Address: unreachableAddr(t), Role: cluster.RoleVoter},
			{ID: "ns4", Address: older.port, Role: cluster.RoleVoter},
			{ID: cluster.WitnessPrefix + "a", Address: unreachableAddr(t), Role: cluster.RoleVoter},
		}}
	})

	var got gen.TopQueries
	f.decode(f.do(http.MethodGet, "/queries/top?limit=2", nil), http.StatusOK, &got)
	if got.Total != 6 {
		t.Errorf("total %d, want the three of each member", got.Total)
	}
	if len(got.Clients) != 2 || got.Clients[0] != (gen.QueryCount{Value: "192.0.2.1", Count: 3}) ||
		got.Clients[1] != (gen.QueryCount{Value: "192.0.2.9", Count: 2}) {
		t.Errorf("clients %+v, want 192.0.2.1 with both members' queries first, cut to two", got.Clients)
	}
	if len(got.Zones) != 2 || got.Zones[0].Count != 3 || got.Zones[1].Count != 3 {
		t.Errorf("zones %+v, want example.com and no zone, three each", got.Zones)
	}

	said := map[string]gen.TopQueriesMember{}
	for _, m := range got.Members {
		said[m.Member.MustGet()] = m
	}
	if len(said) != 4 || said["ns1"].Total != 3 || said["ns2"].Total != 3 {
		t.Errorf("members %+v, want ns1 and ns2 with three each, ns3 and ns4, and no witness", got.Members)
	}
	if tr := said["ns3"].Trouble; tr == nil || !strings.Contains(*tr, "not reached") {
		t.Errorf("ns3 %+v, want it named as not reached", said["ns3"])
	}
	if tr := said["ns4"].Trouble; tr == nil || !strings.Contains(*tr, "version") {
		t.Errorf("ns4 %+v, want its version named as the reason", said["ns4"])
	}
}
