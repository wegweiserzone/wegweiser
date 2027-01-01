package cluster

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/raft"
)

// suffrageOf reports how the leader's configuration counts a member, and
// whether it lists it at all.
func suffrageOf(t *testing.T, leader *member, id string) (raft.ServerSuffrage, bool) {
	t.Helper()
	f := leader.node.raft.GetConfiguration()
	if err := f.Error(); err != nil {
		t.Fatalf("GetConfiguration: %v", err)
	}
	for _, s := range f.Configuration().Servers {
		if string(s.ID) == id {
			return s.Suffrage, true
		}
	}
	return 0, false
}

func TestANewMemberJoinsByAskingTheLeader(t *testing.T) {
	t.Parallel()
	a := startAlone(t, "a")
	d := startMember(t, "d")

	propose(t, a, "example.com.")

	if err := d.node.Join(t.Context(), a.addr, RoleVoter); err != nil {
		t.Fatalf("Join: %v", err)
	}
	if got, ok := suffrageOf(t, a, "d"); !ok || got != raft.Voter {
		t.Errorf("the leader counts d as %v (listed %v), want a voter", got, ok)
	}
	// Join returns once the log has reached the node, not merely once it is
	// in the configuration.
	if got := zonesIn(t, d.store); got != 1 {
		t.Errorf("d holds %d zones when Join returns, want the 1 committed before it asked", got)
	}
	propose(t, a, "two.example.")
	holds(t, d, 2)
}

// A voter that nobody can reach must not cost the cluster its quorum. Added
// as a voter straight away it would: two voters, a majority of two, and the
// one leader left could commit nothing, its removal included.
func TestAVoterNobodyCanReachLeavesTheQuorumAlone(t *testing.T) {
	t.Parallel()
	a := startAlone(t, "a")

	reply, err := askToJoin(t.Context(), a.tr, a.addr,
		JoinRequest{ID: "lost", Address: unreachable(t), Role: RoleVoter})
	if err != nil {
		t.Fatalf("ask to join: %v", err)
	}
	if !reply.Staged {
		t.Fatalf("the answer was %+v, want the voter staged without a vote", reply)
	}
	if got, ok := suffrageOf(t, a, "lost"); !ok || got != raft.Nonvoter {
		t.Errorf("the leader counts the lost node as %v (listed %v), want a non-voter", got, ok)
	}
	propose(t, a, "example.com.")
	holds(t, a, 1)
}

// hungUpOn is a member that reports nothing when another one ends the connection
// it is being answered on, which a test that stops does.
func hungUpOn(o *memberOptions) { o.onError = func(error) {} }

// A node can be stopped between the two requests a voter makes. It is a member
// from the first one on, so its next start does not join again.
func TestAVoterCutOffBetweenTheTwoStepsStillGetsItsVote(t *testing.T) {
	t.Parallel()
	a := startAlone(t, "a", hungUpOn) // the vote is there before its answer is
	b := startMember(t, "b")
	propose(t, a, "example.com.")
	reply, err := askToJoin(t.Context(), b.tr, a.addr, JoinRequest{ID: "b", Address: b.addr, Role: RoleVoter})
	if err != nil || !reply.Staged {
		t.Fatalf("the first request = %+v, %v; want b staged", reply, err)
	}
	holds(t, b, 1)

	b.node.FinishJoin(unreachable(t))
	waitFor(t, "b to have its vote", func() bool { s, _ := suffrageOf(t, a, "b"); return s == raft.Voter })
}

// A node that starts from a log snapshot older than its addition is listed
// nowhere until the next entry arrives, which looks like having been removed.
func TestAMemberAsksForItsVoteOnceItIsListed(t *testing.T) {
	t.Parallel()
	a := startAlone(t, "a", hungUpOn) // the vote is there before its answer is
	b := startMember(t, "b")
	propose(t, a, "example.com.")
	if err := b.node.Join(t.Context(), a.addr, RoleNonvoter); err != nil {
		t.Fatalf("Join: %v", err)
	}
	// Raft tells a member once that it was taken out, and does not repeat it.
	waitFor(t, "b to learn that it was taken out", func() bool {
		if err := a.node.Remove("b"); err != nil {
			t.Fatalf("Remove: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
		if b.node.removed() {
			return true
		}
		if err := a.node.AddNonvoter("b", b.addr); err != nil {
			t.Fatalf("AddNonvoter: %v", err)
		}
		return false
	})

	b.node.FinishJoin(a.addr)
	time.Sleep(200 * time.Millisecond)
	if _, ok := suffrageOf(t, a, "b"); ok {
		t.Error("b asked for a vote while no member lists it")
	}
	if err := a.node.AddNonvoter("b", b.addr); err != nil {
		t.Fatalf("AddNonvoter: %v", err)
	}
	waitFor(t, "b to have its vote", func() bool { s, _ := suffrageOf(t, a, "b"); return s == raft.Voter })
}

// Stopping does not wait for an answer that nobody gives.
func TestAMemberThatIsStoppedStopsAskingToJoin(t *testing.T) {
	t.Parallel()
	a := startAlone(t, "a", hungUpOn)
	a.node.admitting.Lock()
	defer a.node.admitting.Unlock()
	b := startMember(t, "b")

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- b.node.Join(ctx, a.addr, RoleVoter) }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Error("Join returned without an error, and nobody answered it")
		}
	case <-time.After(5 * time.Second):
		t.Error("Join still waits for its answer five seconds after it was told to stop")
	}
}

// D44: a member that does not lead names the one that does, and the node
// asks again there.
func TestAskingAFollowerIsSentToTheLeader(t *testing.T) {
	t.Parallel()
	a := startAlone(t, "a")
	b := startMember(t, "b")
	if err := a.node.AddVoter("b", b.addr); err != nil {
		t.Fatalf("AddVoter b: %v", err)
	}
	waitFor(t, "b to know who leads", func() bool { id, _ := b.node.Leader(); return id == "a" })

	e := startMember(t, "e")
	if err := e.node.Join(t.Context(), b.addr, RoleVoter); err != nil {
		t.Fatalf("Join by way of the follower b: %v", err)
	}
	if _, ok := suffrageOf(t, a, "e"); !ok {
		t.Error("e is not in the leader's configuration")
	}
}

func TestANodeCanJoinWithoutAVote(t *testing.T) {
	t.Parallel()
	a := startAlone(t, "a")
	n := startMember(t, "n")

	if err := n.node.Join(t.Context(), a.addr, RoleNonvoter); err != nil {
		t.Fatalf("Join: %v", err)
	}
	if got, ok := suffrageOf(t, a, "n"); !ok || got != raft.Nonvoter {
		t.Errorf("the leader counts n as %v (listed %v), want a non-voter", got, ok)
	}
	propose(t, a, "example.com.")
	holds(t, n, 1)
}

func TestARoleThisBuildDoesNotKnowIsRefused(t *testing.T) {
	t.Parallel()
	a := startAlone(t, "a")
	w := startMember(t, "w")

	err := w.node.Join(t.Context(), a.addr, Role("arbiter"))
	if err == nil || !strings.Contains(err.Error(), "not a role") {
		t.Errorf("Join as an arbiter = %v, want the role refused", err)
	}
}

// Holding the secret is what entitles a node to join (D43, D44), so a node
// without it is turned away at the port.
func TestANodeWithoutTheSecretCannotJoin(t *testing.T) {
	t.Parallel()
	a := startAlone(t, "a")
	stranger, _ := newTransport(t, secretOf(8), 0)

	_, err := askToJoin(t.Context(), stranger, a.addr, JoinRequest{ID: "x", Address: "192.0.2.9:8054", Role: RoleVoter})
	if !errors.Is(err, ErrRefused) {
		t.Errorf("Join without the secret = %v, want it refused at the port", err)
	}
	if _, ok := suffrageOf(t, a, "x"); ok {
		t.Error("the stranger made it into the configuration")
	}
}

// unreachable is an address nothing listens on: a port that was bound, and
// let go of again.
func unreachable(t *testing.T) string {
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

// D42: the status lists every member with the role it holds and which one
// leads, from any member's copy of the configuration.
func TestTheStatusListsTheMembers(t *testing.T) {
	t.Parallel()
	a := startAlone(t, "a")
	n := startMember(t, "n")
	if err := n.node.Join(t.Context(), a.addr, RoleNonvoter); err != nil {
		t.Fatalf("Join: %v", err)
	}
	propose(t, a, "example.com.")
	holds(t, n, 1)

	waitFor(t, "n to know who leads", func() bool { id, _ := n.node.Leader(); return id == "a" })
	st, err := n.node.Status(t.Context())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	want := map[string]MemberState{
		"a": {ID: "a", Address: a.addr, Role: RoleVoter, Leader: true},
		"n": {ID: "n", Address: n.addr, Role: RoleNonvoter},
	}
	if len(st.Members) != len(want) {
		t.Fatalf("members = %+v, want a and n", st.Members)
	}
	for _, m := range st.Members {
		if m != want[m.ID] {
			t.Errorf("member %s = %+v, want %+v", m.ID, m, want[m.ID])
		}
	}
	if st.Applied == 0 || st.Stall != nil {
		t.Errorf("status = %+v, want a member that has applied the log and not stopped", st)
	}

	// A leader at rest is not behind itself. Raft's own entries, the one an
	// election writes among them, count as applied.
	waitFor(t, "the leader to report itself current", func() bool {
		st, err := a.node.Status(t.Context())
		return err == nil && st.Applied == st.Committed
	})
}

// Whoever dials an address without a machine in it reaches itself. A leader
// that took one on would step down after every election.
func TestAnAddressThatNamesNoMachineIsRefused(t *testing.T) {
	t.Parallel()
	for _, addr := range []string{"127.0.0.1:8054", "ns1.example.com:8054", "[2001:db8::1]:8054"} {
		if err := checkAddress(addr); err != nil {
			t.Errorf("%s: %v, want it taken", addr, err)
		}
	}
	a := startAlone(t, "a")
	f := startMember(t, "f")
	for _, addr := range []string{":8054", "0.0.0.0:8054", "[::]:8054", "[::ffff:0.0.0.0]:8054", "ns1", ""} {
		reply, err := askToJoin(t.Context(), a.tr, a.addr, JoinRequest{ID: "d", Address: addr, Role: RoleVoter})
		if err != nil {
			t.Fatalf("ask to join at %q: %v", addr, err)
		}
		if !strings.Contains(reply.Error, ErrAddress.Error()) {
			t.Errorf("joining at %q is answered %+v, want the address refused", addr, reply)
		}
		f.node.addr = raft.ServerAddress(addr)
		if err := f.applier.Exclusive(t.Context(), f.node.Init); !errors.Is(err, ErrAddress) || f.node.Replicating() {
			t.Errorf("starting a cluster at %q = %v, want the address refused and no cluster", addr, err)
		}
	}
	if _, listed := suffrageOf(t, a, "d"); listed {
		t.Error("d is in the configuration")
	}
}

// 127.0.0.1 is such an address, where each of two machines advertises it.
func TestAnAddressThatLeadsToAnotherMemberIsRefused(t *testing.T) {
	t.Parallel()
	a := startAlone(t, "a")
	b := startMember(t, "b")
	if err := b.node.Join(t.Context(), a.addr, RoleVoter); err != nil {
		t.Fatalf("Join b: %v", err)
	}
	for _, at := range []*member{a, b} {
		// Spelled as no member has it, which is how Raft compares them.
		addr := strings.Replace(at.addr, "127.0.0.1", "localhost", 1)
		reply, err := askToJoin(t.Context(), a.tr, a.addr, JoinRequest{ID: "d", Address: addr, Role: RoleVoter})
		if err != nil {
			t.Fatalf("ask to join at %s's address: %v", at.id, err)
		}
		if !strings.Contains(reply.Error, "reaches "+at.id+" and not d") {
			t.Errorf("joining at %s's address is answered %+v, want it refused", at.id, reply)
		}
	}
	if _, listed := suffrageOf(t, a, "d"); listed {
		t.Error("d is in the configuration")
	}
	propose(t, a, "example.com.")
	holds(t, b, 1)
}

// Two machines can have one hostname, which is the name weg setup offers. Raft
// would take the second for the first at a new address.
func TestANameThatIsTakenIsRefused(t *testing.T) {
	t.Parallel()
	a := startAlone(t, "a")
	b := startMember(t, "b")
	if err := b.node.Join(t.Context(), a.addr, RoleVoter); err != nil {
		t.Fatalf("Join b: %v", err)
	}
	for _, name := range []string{"a", "b"} {
		err := startMember(t, name).node.Join(t.Context(), a.addr, RoleVoter)
		if err == nil || !strings.Contains(err.Error(), "called "+name+" is in the cluster") {
			t.Errorf("joining as a second %s = %v, want it refused", name, err)
		}
	}
	propose(t, a, "example.com.")
	holds(t, b, 1)

	// A member that asks again is no second one.
	if err := b.node.Join(t.Context(), a.addr, RoleVoter); err != nil {
		t.Errorf("b joining again: %v", err)
	}
}

func TestOfTwoNodesWithOneNameTheSecondIsRefused(t *testing.T) {
	t.Parallel()
	a := startAlone(t, "a")
	replies := make(chan joinReply, 2)
	for _, m := range []*member{startMember(t, "d"), startMember(t, "d")} {
		go func() {
			reply, err := askToJoin(t.Context(), m.tr, a.addr, JoinRequest{ID: m.id, Address: m.addr, Role: RoleVoter})
			if err != nil {
				reply.Error = err.Error()
			}
			replies <- reply
		}()
	}
	one, two := <-replies, <-replies
	if one.Staged == two.Staged || !strings.Contains(one.Error+two.Error, "called d is in the cluster") {
		t.Errorf("the answers are %+v and %+v, want one added and the other refused", one, two)
	}
}

// What the first member held before is in the log snapshot its start ends with,
// and a start can be cut off before that.
func TestAClusterWhoseStartWasCutOffStillHandsOnWhatItHeld(t *testing.T) {
	t.Parallel()
	f := startMember(t, "f")
	if err := createZoneVia(t, f, "before.example."); err != nil {
		t.Fatalf("CreateZone before the cluster exists: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := f.applier.Exclusive(ctx, f.node.Init); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Init = %v, want it cut off while nobody leads", err)
	}
	waitFor(t, "f to lead", f.node.IsLeader)
	if err := createZoneVia(t, f, "after.example."); err != nil {
		t.Fatalf("CreateZone: %v", err)
	}

	j := startMember(t, "j")
	if err := j.node.Join(t.Context(), f.addr, RoleVoter); err != nil {
		t.Fatalf("Join: %v", err)
	}
	holds(t, j, 2)
}
