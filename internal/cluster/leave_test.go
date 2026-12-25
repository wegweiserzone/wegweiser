package cluster

import (
	"errors"
	"testing"
	"time"

	"github.com/hashicorp/raft"
)

// threeVoters starts a cluster of a, b and c, all voting, with one zone in it.
func threeVoters(t *testing.T) (a, b, c *member) {
	t.Helper()
	a = startAlone(t, "a")
	b, c = startMember(t, "b"), startMember(t, "c")
	for _, m := range []*member{b, c} {
		if err := a.node.AddVoter(m.id, m.addr); err != nil {
			t.Fatalf("AddVoter %s: %v", m.id, err)
		}
	}
	propose(t, a, "one.example.")
	holds(t, b, 1)
	holds(t, c, 1)
	return a, b, c
}

// D46: a member taken out keeps what it held, refuses writes, and says it has
// left, including after a restart.
func TestARemovedFollowerKnowsItHasLeft(t *testing.T) {
	t.Parallel()
	a, b, c := threeVoters(t)

	if err := a.node.Remove("b"); err != nil {
		t.Fatalf("Remove b: %v", err)
	}
	waitFor(t, "b to know it has left", func() bool { return errors.Is(b.node.Left(), ErrRemoved) })
	// D61: its silence is expected now, and no finding.
	if f, ok := b.node.Following(); ok {
		t.Errorf("b follows %+v once it has left, want nothing", f)
	}

	propose(t, a, "two.example.")
	holds(t, c, 2)
	if got := zonesIn(t, b.store); got != 1 {
		t.Errorf("b holds %d zones, want the 1 it held when it was removed", got)
	}
	if err := b.node.Propose(t.Context(), zoneBatch(t, b.applier, "three.example.")); !errors.Is(err, ErrRemoved) {
		t.Errorf("a write on b fails with %v, want it refused as made on a member that has left", err)
	}
	st, err := b.node.Status(t.Context())
	if err != nil || !st.Removed {
		t.Errorf("b's status = %+v, %v, want it removed", st, err)
	}

	b = b.restart(t, b.store)
	if err := b.node.Left(); !errors.Is(err, ErrRemoved) {
		t.Errorf("after a restart b says %v, want that it has left", err)
	}
}

// A leader may take itself out. It stops taking part, and the others elect
// one of their own and go on.
func TestALeaderCanLeave(t *testing.T) {
	t.Parallel()
	a, b, c := threeVoters(t)

	if err := a.node.Remove("a"); err != nil {
		t.Fatalf("a removing itself: %v", err)
	}
	if err := a.node.Left(); !errors.Is(err, ErrRemoved) {
		t.Errorf("a says %v once it has left, want ErrRemoved", err)
	}
	st, err := a.node.Status(t.Context())
	if err != nil || !st.Removed {
		t.Errorf("a's status = %+v, %v, want it removed", st, err)
	}

	next := leaderOf(t, b, c)
	propose(t, next, "two.example.")
	holds(t, b, 2)
	holds(t, c, 2)
	if got := zonesIn(t, a.store); got != 1 {
		t.Errorf("a holds %d zones, want the 1 it held when it left", got)
	}
}

// Raft takes a configuration up as soon as it is in the log, so a leader that
// has removed itself reads as having left the moment the change is made. That
// is the change succeeding, and is not refused once it is done.
func TestALeaderTakenOutByItsOwnChangeIsNotRefusedForIt(t *testing.T) {
	t.Parallel()
	a, _, _ := threeVoters(t)

	err := a.node.membership(func() raft.IndexFuture {
		f := a.node.raft.RemoveServer(raft.ServerID(a.id), 0, membershipTimeout)
		if ferr := f.Error(); ferr != nil {
			t.Fatalf("remove a: %v", ferr)
		}
		if !errors.Is(a.node.Left(), ErrRemoved) {
			t.Fatal("a does not read as left once its removal is in the log")
		}
		return f
	})
	if err != nil {
		t.Errorf("a removing itself: %v, want it done", err)
	}
}

func TestARemovalNeedsAMemberToRemoveAndLeavesAVoter(t *testing.T) {
	t.Parallel()
	a := startAlone(t, "a")
	n := startMember(t, "n")
	if err := n.node.Join(t.Context(), a.addr, RoleNonvoter); err != nil {
		t.Fatalf("Join: %v", err)
	}

	if err := a.node.Remove("nobody"); !errors.Is(err, ErrNoMember) {
		t.Errorf("removing a member the cluster lacks: %v, want ErrNoMember", err)
	}
	if err := a.node.Remove("a"); !errors.Is(err, ErrLastVoter) {
		t.Errorf("removing the only voter: %v, want ErrLastVoter", err)
	}
	if err := a.node.Left(); err != nil {
		t.Errorf("a refused removal took a out: %v", err)
	}
	if err := a.node.Remove("n"); err != nil {
		t.Errorf("removing the non-voter: %v", err)
	}
}

// D61: a follower says how long ago it heard from the leader, the leader has
// nobody to hear from, and a member that has stopped says nothing. One that
// has left says nothing either, which TestARemovedFollowerKnowsItHasLeft checks.
func TestAFollowerSaysHowLongAgoItHeardTheLeader(t *testing.T) {
	t.Parallel()
	alone := startMember(t, "alone")
	if f, ok := alone.node.Following(); ok {
		t.Errorf("a node in no cluster follows %+v, want nothing", f)
	}

	// b leads after having followed, so it has heard from a leader before.
	a, b, c := threeVoters(t)
	if err := a.node.raft.LeadershipTransferToServer(raft.ServerID(b.id), raft.ServerAddress(b.addr)).Error(); err != nil {
		t.Fatalf("hand leadership to b: %v", err)
	}
	waitFor(t, "b to lead", b.node.IsLeader)
	if f, ok := b.node.Following(); !ok || f.Heard {
		t.Errorf("the leader follows %+v, %v, want a reading without contact", f, ok)
	}
	waitFor(t, "a to hear from b and apply everything committed", func() bool {
		f, ok := a.node.Following()
		return ok && f.Heard && f.Unapplied == 0
	})
	if f, _ := a.node.Following(); f.Contact <= 0 || f.Contact > electionPatience {
		t.Errorf("a follows %+v, want the leader heard a moment ago", f)
	}

	c.stop(t)
	if f, ok := c.node.Following(); ok {
		t.Errorf("a stopped member follows %+v, want nothing", f)
	}
}

// D61: a member that comes back to a cluster nobody else is left in has heard
// from no leader since it started, and that silence counts from the start.
// A member back without a leader knows nothing committed past what it holds,
// and what it holds was committed: it is never ahead of its own count.
func TestAMemberBackWithoutALeaderIsNotAheadOfItsLog(t *testing.T) {
	t.Parallel()
	a, b, c := threeVoters(t)
	propose(t, a, "example.com.")
	holds(t, c, 1)
	// A snapshot is what a restart starts from, so it is what c holds again.
	snapshot(t, c)
	a.stop(t)
	b.stop(t)
	c = c.restart(t, c.store)

	st, err := c.node.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if st.Applied == 0 || st.Committed < st.Applied {
		t.Errorf("c says applied %d of %d, want what it holds counted as committed", st.Applied, st.Committed)
	}
}

func TestAMemberThatHearsNoLeaderAfterARestartSaysSo(t *testing.T) {
	t.Parallel()
	a, b, c := threeVoters(t)
	a.stop(t)
	b.stop(t)
	started := time.Now()
	c = c.restart(t, c.store)

	waitFor(t, "c to have been without a leader for a while", func() bool {
		f, _ := c.node.Following()
		return f.Contact > 300*time.Millisecond
	})
	f, ok := c.node.Following()
	if !ok || !f.Heard || f.Contact > time.Since(started) {
		t.Errorf("c follows %+v, %v, want the time since it started, under %v", f, ok, time.Since(started))
	}
}
