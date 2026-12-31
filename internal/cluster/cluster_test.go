package cluster

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/hashicorp/raft"
)

// The tests here run whole members over real sockets, and are about what a
// cluster does over time: losing its leader, taking on a member late, and a
// member coming back from a restart.

// propose waits for the log, plans and proposes, as the applier does.
func propose(t *testing.T, m *member, apex string) {
	t.Helper()
	if err := m.node.Settle(t.Context()); err != nil {
		t.Fatalf("Settle on %s: %v", m.id, err)
	}
	if err := m.node.Propose(t.Context(), zoneBatch(t, m.applier, apex)); err != nil {
		t.Fatalf("Propose %s on %s: %v", apex, m.id, err)
	}
}

func snapshot(t *testing.T, m *member) {
	t.Helper()
	if err := m.node.raft.Snapshot().Error(); err != nil {
		t.Fatalf("snapshot on %s: %v", m.id, err)
	}
}

func holds(t *testing.T, m *member, zones int) {
	t.Helper()
	waitFor(t, fmt.Sprintf("%s to hold %d zones", m.id, zones), func() bool {
		return zonesIn(t, m.store) == zones
	})
}

// loadedOnce waits for m to load its query path, and fails the test when that
// happened more than once. A restore fills the store before it loads, so a
// member that already holds its zones may not have loaded yet.
func loadedOnce(t *testing.T, m *member, why string) {
	t.Helper()
	waitFor(t, m.id+" to load its query path", func() bool { return m.loads.n.Load() > 0 })
	if got := m.loads.n.Load(); got != 1 {
		t.Errorf("%s loaded the query path %d times, want the once %s", m.id, got, why)
	}
}

func leaderOf(t *testing.T, members ...*member) *member {
	t.Helper()
	var leader *member
	waitFor(t, "a leader", func() bool {
		for _, m := range members {
			if m.node.IsLeader() {
				leader = m
				return true
			}
		}
		return false
	})
	return leader
}

// startAlone brings up a member and has it start a cluster of its own.
func startAlone(t *testing.T, id string, opts ...func(*memberOptions)) *member {
	t.Helper()
	m := startMember(t, id, opts...)
	if err := m.node.Bootstrap(); err != nil {
		t.Fatalf("Bootstrap %s: %v", id, err)
	}
	waitFor(t, id+" to lead", m.node.IsLeader)
	return m
}

func TestTheClusterOutlivesItsLeader(t *testing.T) {
	t.Parallel()
	a := startAlone(t, "a")
	b, c := startMember(t, "b"), startMember(t, "c")
	for _, m := range []*member{b, c} {
		if err := a.node.AddVoter(m.id, m.addr); err != nil {
			t.Fatalf("AddVoter %s: %v", m.id, err)
		}
	}
	propose(t, a, "one.example.")
	holds(t, b, 1)
	holds(t, c, 1)

	a.stop(t)
	next := leaderOf(t, b, c)
	propose(t, next, "two.example.")
	holds(t, b, 2)
	holds(t, c, 2)
}

// handOver makes to the leader in place of from.
func handOver(t *testing.T, from, to *member) {
	t.Helper()
	waitFor(t, to.id+" to take the lead", func() bool {
		// Refused while to is a few entries behind, so asked again.
		err := from.node.raft.LeadershipTransferToServer(raft.ServerID(to.id), raft.ServerAddress(to.addr)).Error()
		return err == nil || to.node.IsLeader()
	})
	waitFor(t, to.id+" to lead", to.node.IsLeader)
}

// D65: a member that loses the lead while it plans may win it back after
// another one has written. Its plan would then fail on every member at once,
// and a member that cannot apply an entry leaves the cluster (D29).
func TestAPlanFromBeforeTheLeadWasLostIsRefused(t *testing.T) {
	t.Parallel()
	a, b, c := threeVoters(t)
	if err := a.node.Settle(t.Context()); err != nil {
		t.Fatalf("Settle: %v", err)
	}
	stale := zoneBatch(t, a.applier, "two.example.")
	handOver(t, a, b)
	propose(t, b, "two.example.")
	handOver(t, b, a)

	if err := a.node.Propose(t.Context(), stale); !errors.Is(err, ErrNotLeader) {
		t.Errorf("a plan from an earlier term = %v, want it refused as not from the leader", err)
	}
	propose(t, a, "three.example.")
	for _, m := range []*member{a, b, c} {
		holds(t, m, 3)
	}
}

// D65: the wait for the log is an entry of its own, and only the first write
// of a term needs one.
func TestALeaderWaitsForTheLogOnce(t *testing.T) {
	t.Parallel()
	a := startAlone(t, "a")
	propose(t, a, "one.example.")
	before := a.node.raft.LastIndex()
	propose(t, a, "two.example.")
	if got := a.node.raft.LastIndex() - before; got != 1 {
		t.Errorf("a leader's second write took %d entries in the log, want 1", got)
	}
}

// A leader that loses the lead while a batch is on its way to the others cannot
// know whether the next one will commit it, and says so.
func TestAWriteTheLeadIsLostInIsUnconfirmed(t *testing.T) {
	t.Parallel()
	a, b := startAlone(t, "a"), startMember(t, "b")
	if err := a.node.AddVoter(b.id, b.addr); err != nil {
		t.Fatalf("AddVoter: %v", err)
	}
	propose(t, a, "example.com.")

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		b.stop(t)
	}()
	// One write after the other, so that one is under way when b goes.
	var err error
	for i := 0; err == nil; i++ {
		err = a.node.Propose(t.Context(), zoneBatch(t, a.applier, fmt.Sprintf("z%d.example.", i)))
	}
	<-stopped
	if !errors.Is(err, ErrUnconfirmed) {
		t.Errorf("a write the lead was lost in = %v, want it said to be unconfirmed", err)
	}
}

// A lead lost before anything was planned leaves nothing in doubt.
func TestAWaitTheLeadIsLostInIsNotFromTheLeader(t *testing.T) {
	t.Parallel()
	a, b := startAlone(t, "a"), startMember(t, "b")
	if err := a.node.AddVoter(b.id, b.addr); err != nil {
		t.Fatalf("AddVoter: %v", err)
	}
	b.stop(t)
	if err := a.node.Settle(t.Context()); !errors.Is(err, ErrNotLeader) {
		t.Errorf("Settle while the lead is lost = %v, want it refused as not from the leader", err)
	}
}

// handedOver is how soon after its leader stops another member has to lead.
// Without a hand-over nobody stands for election before a heartbeat timeout
// has passed, so half of one tells the two apart.
var handedOver = raft.DefaultConfig().HeartbeatTimeout / 2

// leadsAtOnce is the one of members leading within handedOver, and fails the
// test when none of them does.
func leadsAtOnce(t *testing.T, members ...*member) *member {
	t.Helper()
	deadline := time.Now().Add(handedOver)
	for time.Now().Before(deadline) {
		for _, m := range members {
			if m.node.IsLeader() {
				return m
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("nobody leads %v after the leader stopped", handedOver)
	return nil
}

// A leader that stops hands leadership on, so writes are taken again without
// waiting for the others to notice it has gone.
func TestALeaderThatStopsHandsLeadershipOn(t *testing.T) {
	t.Parallel()
	a, b, c := threeVoters(t)

	a.stop(t)
	propose(t, leadsAtOnce(t, b, c), "two.example.")
}

// D48: a witness would only hand leadership on again, so it is passed over.
func TestALeaderThatStopsPassesOverAWitness(t *testing.T) {
	t.Parallel()
	a := startAlone(t, "a")
	b, w := startMember(t, "b"), startMember(t, WitnessPrefix+"w")
	for _, m := range []*member{b, w} {
		if err := a.node.AddVoter(m.id, m.addr); err != nil {
			t.Fatalf("AddVoter %s: %v", m.id, err)
		}
	}
	propose(t, a, "one.example.")
	holds(t, b, 1)
	holds(t, w, 1)

	a.stop(t)
	if got := leadsAtOnce(t, b, w); got != b {
		t.Errorf("%s leads, want b: a witness hands leadership on again", got.id)
	}
}

// With a witness among them, the voter leadership is handed to is named, and
// the first named may be down. The next is asked instead.
func TestALeaderThatStopsPassesOverAVoterThatIsDown(t *testing.T) {
	t.Parallel()
	a := startAlone(t, "a")
	b, c, d := startMember(t, "b"), startMember(t, "c"), startMember(t, "d")
	w := startMember(t, WitnessPrefix+"w")
	for _, m := range []*member{b, c, d, w} {
		if err := a.node.AddVoter(m.id, m.addr); err != nil {
			t.Fatalf("AddVoter %s: %v", m.id, err)
		}
	}
	propose(t, a, "one.example.")
	for _, m := range []*member{b, c, d, w} {
		holds(t, m, 1)
	}

	b.stop(t)
	a.stop(t)
	if got := leadsAtOnce(t, c, d, w); got == w {
		t.Errorf("%s leads, want c or d: b is down and a witness hands leadership on again", got.id)
	}
}

// A member added after the log it would need is compacted away starts from a
// log snapshot, which is the path D30 exists for.
func TestALateMemberStartsFromASnapshot(t *testing.T) {
	t.Parallel()
	a := startAlone(t, "a", withTrailingLogs(1))
	for _, apex := range []string{"one.example.", "two.example.", "three.example."} {
		propose(t, a, apex)
	}
	snapshot(t, a)

	d := startMember(t, "d")
	if err := a.node.AddVoter("d", d.addr); err != nil {
		t.Fatalf("AddVoter d: %v", err)
	}
	holds(t, d, 3)
	loadedOnce(t, d, "a restored snapshot takes")

	propose(t, a, "four.example.")
	holds(t, d, 4)
}

// The store is on disk and knows how far it has got, so a restart replays the
// log over it instead of emptying it for a snapshot of what it already holds.
func TestARestartedMemberKeepsItsStore(t *testing.T) {
	t.Parallel()
	a := startAlone(t, "a")
	propose(t, a, "one.example.")
	propose(t, a, "two.example.")
	snapshot(t, a)
	propose(t, a, "three.example.")

	a = a.restart(t, a.store)
	waitFor(t, "a to lead again", a.node.IsLeader)
	holds(t, a, 3)
	if got := a.loads.n.Load(); got != 0 {
		t.Errorf("the restarted member restored a snapshot %d times, want never: its store was current", got)
	}

	propose(t, a, "four.example.")
	holds(t, a, 4)
}

// An earlier database put back underneath a newer log is behind the snapshot,
// and the entries between the two may be gone from the log. Catching up on
// start is what fills that gap.
func TestAStoreBehindTheSnapshotCatchesUpOnStart(t *testing.T) {
	t.Parallel()
	a := startAlone(t, "a")
	propose(t, a, "one.example.")
	propose(t, a, "two.example.")
	snapshot(t, a)
	propose(t, a, "three.example.")

	older := newStore(t)
	a = a.restart(t, older)
	holds(t, a, 3)
	loadedOnce(t, a, "catching up takes")

	waitFor(t, "a to lead again", a.node.IsLeader)
	propose(t, a, "four.example.")
	holds(t, a, 4)
}
