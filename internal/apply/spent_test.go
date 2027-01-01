package apply

import (
	"context"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/store"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// slowLog is a [fakeLog] that takes its time to settle, to propose and to
// carry a batch out.
type slowLog struct {
	*fakeLog
	settle, propose, carryOut time.Duration
}

func (l *slowLog) Settle(ctx context.Context) error {
	time.Sleep(l.settle)
	return l.fakeLog.Settle(ctx)
}

func (l *slowLog) Propose(ctx context.Context, b *Batch) error {
	time.Sleep(l.propose)
	since := time.Now()
	time.Sleep(l.carryOut)
	err := l.fakeLog.Propose(ctx, b)
	CarriedOut(ctx, time.Since(since))
	return err
}

// timedApplier is an applier over l, and where the writes it makes say their
// time went.
func timedApplier(t *testing.T, l *slowLog) (a *Applier, spent <-chan Spent) {
	t.Helper()
	a = newReplicatedApplier(t, l.fakeLog)
	told := make(chan Spent, 16)
	a.repl, a.onWrite = l, func(s Spent) { told <- s }
	return a, told
}

func TestAWriteSaysWhereItsTimeWent(t *testing.T) {
	t.Parallel()
	a, spent := timedApplier(t, &slowLog{
		fakeLog: &fakeLog{replicating: true},
		settle:  20 * time.Millisecond, propose: 30 * time.Millisecond, carryOut: 40 * time.Millisecond,
	})

	ctx, own := WithSpent(t.Context())
	z, rr := replZone(t, "example.com.")
	since := time.Now()
	if _, err := a.CreateZone(ctx, z, rr, replMeta); err != nil {
		t.Fatalf("CreateZone: %v", err)
	}
	took := time.Since(since)

	got := <-spent
	if got != *own {
		t.Errorf("the caller was told %+v and the metrics %+v, want the same", *own, got)
	}
	if got.Log < 50*time.Millisecond || got.Work < 40*time.Millisecond {
		t.Errorf("spent %+v, want at least 50 ms in the log and 40 ms of work", got)
	}
	if got.Total() > took {
		t.Errorf("the parts come to %v, more than the %v the write took", got.Total(), took)
	}
}

func TestAWriteBehindAnotherWaitsInLine(t *testing.T) {
	t.Parallel()
	f := &fakeLog{replicating: true, hold: make(chan struct{}), holding: make(chan struct{})}
	hold, holding := f.hold, f.holding
	a, spent := timedApplier(t, &slowLog{fakeLog: f})

	create := func(z *zone.Zone, rr []zone.Record) <-chan error {
		done := make(chan error, 1)
		go func() {
			_, err := a.CreateZone(t.Context(), z, rr, replMeta)
			done <- err
		}()
		return done
	}
	z1, rr1 := replZone(t, "one.example.")
	z2, rr2 := replZone(t, "two.example.")
	first := create(z1, rr1)
	<-holding
	second := create(z2, rr2)
	time.Sleep(50 * time.Millisecond)

	// Neither has ended, so this is the only place either of them shows.
	if got := a.Oldest(); got < 50*time.Millisecond {
		t.Errorf("the oldest write has been under way for %v, want at least 50 ms", got)
	}
	close(hold)
	within(t, "the first write", first)
	within(t, "the second write", second)

	<-spent
	if got := <-spent; got.Queue < 40*time.Millisecond {
		t.Errorf("the write behind it spent %+v, want at least 40 ms in line", got)
	}
	if got := a.Oldest(); got != 0 {
		t.Errorf("with nothing under way the oldest write is %v old, want none", got)
	}
}

// A reverse zone for a network in use is created and then filled. That is two
// batches of one write.
func TestAWriteMadeForAnotherIsPartOfIt(t *testing.T) {
	t.Parallel()
	a, spent := timedApplier(t, &slowLog{fakeLog: &fakeLog{replicating: true}})

	z, rr := replZone(t, "example.com.")
	host, err := zone.NewRecord(z.ID, zone.MustParseName("www.example.com."), zone.ClassIN, zone.TypeA, 3600, "192.0.2.7")
	if err != nil {
		t.Fatalf("NewRecord: %v", err)
	}
	if _, err = a.CreateZone(t.Context(), z, append(rr, host), replMeta); err != nil {
		t.Fatalf("CreateZone: %v", err)
	}
	<-spent

	rev, rrr := replZone(t, "2.0.192.in-addr.arpa.")
	res, err := a.CreateZone(t.Context(), rev, rrr, replMeta)
	if err != nil {
		t.Fatalf("CreateZone: %v", err)
	}
	if len(res.Commits) != 2 {
		t.Fatalf("the reverse zone took %d commits, want it created and then filled", len(res.Commits))
	}
	if n := len(spent); n != 1 {
		t.Errorf("that was counted as %d writes, want 1", n)
	}
}

func TestARefusedWriteIsNotCounted(t *testing.T) {
	t.Parallel()
	a, spent := timedApplier(t, &slowLog{fakeLog: &fakeLog{replicating: true}})

	z, _ := replZone(t, "example.com.")
	ctx, own := WithSpent(t.Context())
	if _, err := a.CreateZone(ctx, z, nil, replMeta); err == nil {
		t.Fatal("a zone without a name server was taken")
	}
	if own.Total() <= 0 {
		t.Error("whoever was refused is not told how long that took")
	}
	if n := len(spent); n != 0 {
		t.Errorf("a refused write was counted %d times", n)
	}
	if got := a.Oldest(); got != 0 {
		t.Errorf("a refused write is still under way after %v", got)
	}
}

// The database is somebody else's for as long as the write has patience.
func TestAWriteThatNeverGotTheDatabaseWaitedForIt(t *testing.T) {
	t.Parallel()
	a := newReplicatedApplier(t, &fakeLog{})
	taken, free := make(chan struct{}), make(chan struct{})
	held := make(chan error, 1)
	go func() {
		held <- a.store.Update(t.Context(), func(store.Tx) error {
			close(taken)
			<-free
			return nil
		})
	}()
	<-taken

	ctx, own := WithSpent(t.Context())
	const patience = 500 * time.Millisecond
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	z, rr := replZone(t, "example.com.")
	if _, err := a.CreateZone(ctx, z, rr, replMeta); err == nil {
		t.Error("a write went through a database somebody else was writing to")
	}
	close(free)
	within(t, "the other write", held)

	if own.Queue < patience/2 || own.Work > own.Queue {
		t.Errorf("spent %+v, want nearly all of it in line", *own)
	}
}
