package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/buildinfo"
	"github.com/wegweiserzone/wegweiser/internal/cluster"
)

// member stands in for a node that starts its cluster once and refuses after,
// and leads it.
type member struct {
	address string // empty is a fine one
	started bool
	removed []string
}

func (m *member) Init(ctx context.Context) error {
	switch {
	case ctx.Done() != nil:
		return errors.New("whoever asked for the cluster can cut its start off")
	case m.address != "":
		return fmt.Errorf("%w: %q", cluster.ErrAddress, m.address)
	case m.started:
		return cluster.ErrMember
	}
	m.started = true
	return nil
}

func (m *member) Member() (id, addr string) { return "ns1", "192.0.2.1:8054" }
func (m *member) Replicating() bool         { return m.started }

func (m *member) Status(context.Context) (cluster.Status, error) {
	if !m.started {
		return cluster.Status{}, nil
	}
	return cluster.Status{Applied: 3, Committed: 3, Members: []cluster.MemberState{
		{ID: "ns1", Address: "192.0.2.1:8054", Role: cluster.RoleVoter, Leader: true},
		{ID: "ns2", Address: "192.0.2.2:8054", Role: cluster.RoleNonvoter},
	}}, nil
}

func (m *member) IsLeader() bool            { return m.started }
func (m *member) Leader() (id, addr string) { return m.Member() }
func (m *member) Left() error               { return nil }

// Following is what a leader says of it: nobody to hear from.
func (m *member) Following() (cluster.Following, bool) { return cluster.Following{}, m.started }

func (m *member) Remove(id string) error {
	switch id {
	case "ns1":
		return cluster.ErrLastVoter
	case "ns2":
		m.removed = append(m.removed, id)
		return nil
	case "ns3":
		return fmt.Errorf("cluster: change the membership: %w", cluster.ErrUnconfirmed)
	}
	return cluster.ErrNoMember
}
func (m *member) DialForward(context.Context, string) (net.Conn, error) {
	return nil, errors.New("a member that leads forwards nothing")
}

func TestInitCluster(t *testing.T) {
	t.Parallel()
	m := &member{}
	h := newHarness(t, func(cfg *Config) { cfg.Cluster = m })

	var got gen.ClusterMember
	h.decode(h.do(http.MethodPost, "/cluster/init", nil), http.StatusOK, &got)
	if !m.started || got.Id != "ns1" || got.Address != "192.0.2.1:8054" {
		t.Errorf("started = %v, answer = %+v, want this node started as ns1 at its address", m.started, got)
	}

	// D44: a cluster is started once.
	if resp := h.do(http.MethodPost, "/cluster/init", nil); resp.StatusCode != http.StatusConflict {
		t.Errorf("starting it again is %d, want 409", resp.StatusCode)
	}
}

func TestInitClusterSaysThatTheAddressIsNone(t *testing.T) {
	t.Parallel()
	h := newHarness(t, func(cfg *Config) { cfg.Cluster = &member{address: "0.0.0.0:8054"} })

	var p gen.Problem
	h.decode(h.do(http.MethodPost, "/cluster/init", nil), http.StatusConflict, &p)
	if p.Detail == nil || !strings.Contains(*p.Detail, "0.0.0.0:8054") {
		t.Errorf("the answer is %+v, want the address in it", p)
	}
}

// Without a cluster section there is no address to be reached at and no
// secret to prove membership with, so there is nothing to start.
func TestInitClusterNeedsAClusterSection(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	if resp := h.do(http.MethodPost, "/cluster/init", nil); resp.StatusCode != http.StatusConflict {
		t.Errorf("POST /cluster/init without a cluster section is %d, want 409", resp.StatusCode)
	}
}

func TestInitClusterNeedsTheAdminScope(t *testing.T) {
	t.Parallel()
	m := &member{}
	h := newHarness(t, func(cfg *Config) { cfg.Cluster = m })

	var minted gen.TokenCreated
	h.decode(h.do(http.MethodPost, "/tokens", gen.CreateToken{
		Name: "writer", Scopes: []gen.Scope{gen.ScopeWrite},
	}), http.StatusCreated, &minted)
	as := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+minted.Secret) }

	if resp := h.do(http.MethodPost, "/cluster/init", nil, as); resp.StatusCode != http.StatusForbidden {
		t.Errorf("POST /cluster/init with a write token is %d, want 403", resp.StatusCode)
	}
	if m.started {
		t.Error("a write token started a cluster")
	}
}

func TestGetCluster(t *testing.T) {
	t.Parallel()

	t.Run("a member lists the members", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, func(cfg *Config) { cfg.Cluster = &member{started: true} })
		var got gen.ClusterStatus
		h.decode(h.do(http.MethodGet, "/cluster", nil), http.StatusOK, &got)
		if !got.Replicating || got.Self.Id != "ns1" || got.Applied != 3 || got.Behind != nil {
			t.Errorf("status = %+v, want member ns1, current at entry 3", got)
		}
		if len(got.Members) != 2 || !got.Members[0].Leader || got.Members[1].Role != gen.ClusterMemberStateRoleNonvoter {
			t.Errorf("members = %+v, want ns1 leading and ns2 without a vote", got.Members)
		}
	})

	t.Run("a member that stopped says where", func(t *testing.T) {
		t.Parallel()
		stall := &cluster.Stall{Entry: 7, Reason: errors.New("disk full"), At: time.Now()}
		h := newHarness(t, func(cfg *Config) { cfg.Cluster = &follower{stall: stall} })
		var got gen.ClusterStatus
		h.decode(h.do(http.MethodGet, "/cluster", nil), http.StatusOK, &got)
		if got.Behind == nil || got.Behind.Entry != 7 || got.Behind.Reason != "disk full" {
			t.Errorf("behind = %+v, want entry 7 and why", got.Behind)
		}
	})

	t.Run("a member that has been taken out says so", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, func(cfg *Config) { cfg.Cluster = &follower{removed: true} })
		var got gen.ClusterStatus
		h.decode(h.do(http.MethodGet, "/cluster", nil), http.StatusOK, &got)
		if !got.Removed || got.Behind != nil {
			t.Errorf("status = %+v, want it removed and not behind", got)
		}
	})

	t.Run("a single server has no cluster to show", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		if resp := h.do(http.MethodGet, "/cluster", nil); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET /cluster without a cluster section is %d, want 404", resp.StatusCode)
		}
	})
}

// D29: whether a member is current is a field beside the health status, not
// a different answer: a member that has left its cluster still answers.
func TestHealthSaysWhetherAMemberIsCurrent(t *testing.T) {
	t.Parallel()
	stall := &cluster.Stall{Entry: 7, Reason: errors.New("disk full"), At: time.Now()}

	for _, tc := range []struct {
		name    string
		cluster Cluster
		want    *bool
	}{
		{"a single server says nothing about it", nil, nil},
		{"a node in no cluster yet says nothing about it", &member{}, nil},
		{"a member that keeps up is current", &member{started: true}, ptr(true)},
		{"a member that has left is not", &follower{stall: stall}, ptr(false)},
		{"a member that has been taken out is not", &follower{removed: true}, ptr(false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, func(cfg *Config) { cfg.Cluster = tc.cluster })
			var got gen.Health
			h.decode(h.do(http.MethodGet, "/healthz", nil), http.StatusOK, &got)
			switch {
			case tc.want == nil && got.Current != nil:
				t.Errorf("current = %v, want it left out", *got.Current)
			case tc.want != nil && (got.Current == nil || *got.Current != *tc.want):
				t.Errorf("current = %v, want %v", got.Current, *tc.want)
			}
		})
	}
}

func TestRemoveClusterMember(t *testing.T) {
	t.Parallel()
	m := &member{started: true}
	h := newHarness(t, func(cfg *Config) { cfg.Cluster = m })

	if resp := h.do(http.MethodDelete, "/cluster/members/ns2", nil); resp.StatusCode != http.StatusNoContent {
		t.Errorf("removing ns2 is %d, want 204", resp.StatusCode)
	}
	if len(m.removed) != 1 || m.removed[0] != "ns2" {
		t.Errorf("removed = %v, want ns2", m.removed)
	}
	for _, tc := range []struct {
		id   string
		want int
	}{
		{"nobody", http.StatusNotFound},
		{"ns1", http.StatusConflict},           // the only voter
		{"ns3", http.StatusServiceUnavailable}, // the lead was lost meanwhile
	} {
		if resp := h.do(http.MethodDelete, "/cluster/members/"+tc.id, nil); resp.StatusCode != tc.want {
			t.Errorf("removing %s is %d, want %d", tc.id, resp.StatusCode, tc.want)
		}
	}

	var minted gen.TokenCreated
	h.decode(h.do(http.MethodPost, "/tokens", gen.CreateToken{
		Name: "writer", Scopes: []gen.Scope{gen.ScopeWrite},
	}), http.StatusCreated, &minted)
	as := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+minted.Secret) }
	if resp := h.do(http.MethodDelete, "/cluster/members/ns2", nil, as); resp.StatusCode != http.StatusForbidden {
		t.Errorf("removing a member with a write token is %d, want 403", resp.StatusCode)
	}

	single := newHarness(t)
	if resp := single.do(http.MethodDelete, "/cluster/members/ns2", nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("removing a member of no cluster is %d, want 404", resp.StatusCode)
	}
}

// D47: the member asked asks every other one how far it has got, and says
// which it could not reach. Asked over the cluster port, a member asks nobody.
func TestTheStatusAsksEveryMember(t *testing.T) {
	t.Parallel()
	leader := newLeading(t)
	f := newHarness(t, func(cfg *Config) {
		cfg.Cluster = &follower{leader: leader.port, members: []cluster.MemberState{
			{ID: "ns1", Address: leader.port, Role: cluster.RoleVoter, Leader: true},
			{ID: "ns2", Address: "192.0.2.2:8054", Role: cluster.RoleVoter},
			{ID: "ns3", Address: unreachableAddr(t), Role: cluster.RoleNonvoter},
		}}
	})

	var got gen.ClusterStatus
	f.decode(f.do(http.MethodGet, "/cluster", nil), http.StatusOK, &got)
	by := map[string]gen.ClusterMemberState{}
	for _, m := range got.Members {
		by[m.Id] = m
	}
	if p := by["ns1"].Progress; p == nil || p.Applied != 3 || p.Committed != 3 {
		t.Errorf("ns1 = %+v, want it asked and at entry 3", by["ns1"])
	}
	if by["ns2"].Progress == nil {
		t.Errorf("ns2 = %+v, want this member's own progress", by["ns2"])
	}
	if m := by["ns3"]; m.Progress != nil || m.Trouble == nil || *m.Trouble != "not reached: connection refused" {
		t.Errorf("ns3 = %+v, want it not reached, and why in a few words", m)
	}
	// ns3 does not vote, so both voters answered, and two are a majority of two.
	if q := got.Quorum; q == nil || *q != (gen.ClusterQuorum{Voters: 2, Needed: 2, Answered: 2}) {
		t.Errorf("quorum = %+v, want 2 voters, 2 needed, 2 answered", q)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		"http://"+leader.port+basePath+"/cluster", http.NoBody)
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}
	identity, err := forwardedAs(&subject{name: "ns2's caller", scopes: []Scope{ScopeRead}})
	if err != nil {
		t.Fatalf("encode who asks: %v", err)
	}
	req.Header.Set(forwardedHeader, identity)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("ask the leader over its cluster port: %v", err)
	}
	defer resp.Body.Close()
	var own gen.ClusterStatus
	if err := json.NewDecoder(resp.Body).Decode(&own); err != nil {
		t.Fatalf("read the leader's answer: %v", err)
	}
	for _, m := range own.Members {
		if m.Progress != nil || m.Trouble != nil {
			t.Errorf("asked over the cluster port, the leader went on to ask %s: %+v", m.Id, m)
		}
	}
	if own.Quorum != nil {
		t.Errorf("asked over the cluster port, the leader counted a quorum it never asked about: %+v", own.Quorum)
	}
}

// A majority is counted among the voters, witnesses among them, and a voter
// counts as answering only while it still takes part.
func TestQuorumOf(t *testing.T) {
	t.Parallel()

	answered := &gen.ClusterProgress{}
	left := &gen.ClusterProgress{Removed: true}
	stopped := &gen.ClusterProgress{Behind: &gen.ClusterStall{}}
	member := func(role gen.ClusterMemberStateRole, p *gen.ClusterProgress) gen.ClusterMemberState {
		return gen.ClusterMemberState{Role: role, Progress: p}
	}
	voter, witness, nonvoter := gen.ClusterMemberStateRoleVoter, gen.ClusterMemberStateRoleWitness,
		gen.ClusterMemberStateRoleNonvoter

	tests := []struct {
		name    string
		members []gen.ClusterMemberState
		want    *gen.ClusterQuorum
	}{
		{"three, all there", []gen.ClusterMemberState{
			member(voter, answered), member(voter, answered), member(voter, answered),
		}, &gen.ClusterQuorum{Voters: 3, Needed: 2, Answered: 3}},
		{"one off", []gen.ClusterMemberState{
			member(voter, answered), member(voter, answered), member(voter, nil),
		}, &gen.ClusterQuorum{Voters: 3, Needed: 2, Answered: 2}},
		{"two servers and a witness", []gen.ClusterMemberState{
			member(voter, answered), member(voter, nil), member(witness, answered),
		}, &gen.ClusterQuorum{Voters: 3, Needed: 2, Answered: 2}},
		{"a non-voter is not counted", []gen.ClusterMemberState{
			member(voter, answered), member(nonvoter, answered),
		}, &gen.ClusterQuorum{Voters: 1, Needed: 1, Answered: 1}},
		{"one that left or stopped does not answer", []gen.ClusterMemberState{
			member(voter, answered), member(voter, left), member(voter, stopped),
		}, &gen.ClusterQuorum{Voters: 3, Needed: 2, Answered: 1}},
		{"nobody votes", []gen.ClusterMemberState{member(nonvoter, answered)}, nil},
	}
	for _, tt := range tests {
		got := quorumOf(tt.members)
		if (got == nil) != (tt.want == nil) || (got != nil && *got != *tt.want) {
			t.Errorf("%s: quorum = %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

// D61: each member says its version and how long ago it heard from the
// leader, and the member that asks says how long each one took to answer. A
// member from before then answers without them, and that is no trouble.
func TestTheStatusSaysVersionsAndContact(t *testing.T) {
	t.Parallel()
	leader := newLeading(t)
	older := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(`{"self":{"id":"ns4","address":"192.0.2.4:8054"},` +
			`"replicating":true,"removed":false,"applied":3,"committed":3,"members":[]}`)); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(older.Close)
	f := newHarness(t, func(cfg *Config) {
		cfg.Cluster = &follower{leader: leader.port, contact: 42 * time.Millisecond, members: []cluster.MemberState{
			{ID: "ns1", Address: leader.port, Role: cluster.RoleVoter, Leader: true},
			{ID: "ns2", Address: "192.0.2.2:8054", Role: cluster.RoleVoter},
			{ID: "ns3", Address: unreachableAddr(t), Role: cluster.RoleNonvoter},
			{ID: "ns4", Address: strings.TrimPrefix(older.URL, "http://"), Role: cluster.RoleNonvoter},
		}}
	})

	var got gen.ClusterStatus
	f.decode(f.do(http.MethodGet, "/cluster", nil), http.StatusOK, &got)
	want := buildinfo.Get().Version
	if got.Version == nil || *got.Version != want || got.LeaderContactMs == nil || *got.LeaderContactMs != 42 {
		t.Errorf("status = %+v, want version %s and the leader heard 42 ms ago", got, want)
	}
	by := map[string]gen.ClusterMemberState{}
	for _, m := range got.Members {
		by[m.Id] = m
	}
	if m := by["ns2"]; m.Progress == nil || m.Progress.Version == nil || *m.Progress.Version != want ||
		m.Progress.LeaderContactMs == nil || *m.Progress.LeaderContactMs != 42 || m.AnswerMs != nil {
		t.Errorf("ns2 = %+v, want its own version and contact, and no answer time", m)
	}
	if m := by["ns1"]; m.Progress == nil || m.Progress.Version == nil || *m.Progress.Version != want ||
		m.Progress.LeaderContactMs != nil || m.AnswerMs == nil || *m.AnswerMs < 0 {
		t.Errorf("ns1 = %+v, want its version, no contact as the leader, and how long it took", m)
	}
	if m := by["ns3"]; m.AnswerMs != nil {
		t.Errorf("ns3 = %+v, want no answer time from a member that did not answer", m)
	}
	if m := by["ns4"]; m.Trouble != nil || m.Progress == nil || m.Progress.Version != nil ||
		m.Progress.LeaderContactMs != nil || m.AnswerMs == nil {
		t.Errorf("ns4 = %+v, want an older member's progress without version or contact", m)
	}
}
