package apply

import (
	"context"
	"sync"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/store"
)

// Spent is where the time of a write went
// (docs/decisions/d64-a-write-says-where-its-time-went.md).
type Spent struct {
	// Queue is the wait for the writes before it.
	Queue time.Duration
	// Log is the cluster's log: every disk and every answer it takes for the
	// others to have the change. Zero on a server in no cluster.
	Log time.Duration
	// Work is everything else: planning the change, storing it here and
	// bringing the query path up to it.
	Work time.Duration
}

// Total is how long the write took.
func (s Spent) Total() time.Duration { return s.Queue + s.Log + s.Work }

type spentKey struct{}

// WithSpent returns a context whose writes add up where their time went in
// what it returns beside it.
func WithSpent(ctx context.Context) (context.Context, *Spent) {
	s := &Spent{}
	return context.WithValue(ctx, spentKey{}, s), s
}

// writing is one write on its way through the applier. Only the goroutine
// carrying it out touches anything but started, which never changes.
type writing struct {
	started time.Time
	spent   Spent
	wrote   bool
}

type writingKey struct{}

// writings are the writes under way, the ones waiting for their turn among
// them.
type writings struct {
	mu  sync.Mutex
	set map[*writing]struct{}
}

// begin starts timing a write, and returns how to end that.
func (a *Applier) begin(ctx context.Context) (timed context.Context, end func()) {
	w := &writing{started: time.Now()}
	a.writings.mu.Lock()
	if a.writings.set == nil {
		a.writings.set = map[*writing]struct{}{}
	}
	a.writings.set[w] = struct{}{}
	a.writings.mu.Unlock()

	return context.WithValue(ctx, writingKey{}, w), func() {
		a.writings.mu.Lock()
		delete(a.writings.set, w)
		a.writings.mu.Unlock()

		w.spent.Work = max(0, time.Since(w.started)-w.spent.Queue-w.spent.Log)
		if s, ok := ctx.Value(spentKey{}).(*Spent); ok {
			s.Queue += w.spent.Queue
			s.Log += w.spent.Log
			s.Work += w.spent.Work
		}
		// One that was refused, or had nothing to change, is no write to count.
		if w.wrote && a.onWrite != nil {
			a.onWrite(w.spent)
		}
	}
}

// Oldest is how long the write that has been under way the longest has been
// so, and zero while there is none. A write that hangs is in no other number
// until it ends.
func (a *Applier) Oldest() time.Duration {
	a.writings.mu.Lock()
	defer a.writings.mu.Unlock()
	var oldest time.Duration
	for w := range a.writings.set {
		oldest = max(oldest, time.Since(w.started))
	}
	return oldest
}

// writingOf is the write a context belongs to, and one nobody looks at where
// it belongs to none: a plan somebody only wants to see, or an entry of the
// log.
func writingOf(ctx context.Context) *writing {
	if w, ok := ctx.Value(writingKey{}).(*writing); ok {
		return w
	}
	return &writing{}
}

// CarriedOut says that d of the time a [Replication] is taking to propose a
// batch went into carrying it out here, which is work rather than the log.
func CarriedOut(ctx context.Context, d time.Duration) { writingOf(ctx).spent.Log -= d }

// lockKey takes a key's write lock, and counts the wait for it as waiting in
// line. A context that holds it already takes it no second time.
func (a *Applier) lockKey(ctx context.Context, key string) func() {
	if ctx.Value(aloneKey{}) == key {
		return func() {}
	}
	since := time.Now()
	unlock := a.locks.lock(key)
	writingOf(ctx).spent.Queue += time.Since(since)
	return unlock
}

// update is the store's Update, with the wait for its one write connection
// counted as waiting in line.
func (a *Applier) update(ctx context.Context, fn func(store.Tx) error) error {
	w, since, waiting := writingOf(ctx), time.Now(), true
	waited := func() {
		if waiting {
			w.spent.Queue += time.Since(since)
			waiting = false
		}
	}
	// One that never got the connection waited too.
	defer waited()
	return a.store.Update(ctx, func(tx store.Tx) error {
		waited()
		return fn(tx)
	})
}
