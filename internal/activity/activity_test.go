package activity

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/traffic"
)

var t0 = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

// clocked is a tally whose clock the test moves.
func clocked() (*Tally, *time.Time) {
	now := t0
	return New(func() time.Time { return now }), &now
}

func view(t *testing.T, ta *Tally, r traffic.Range, limit int) Top {
	t.Helper()
	top, err := ta.View(r, limit)
	if err != nil {
		t.Fatalf("view %s: %v", r, err)
	}
	return top
}

func TestRequestsAreCountedByRouteAndCaller(t *testing.T) {
	t.Parallel()
	ta, now := clocked()
	zones, stream := Route{"GET", "/zones"}, Route{"GET", "/queries/stream"}
	ci, page := Caller{"ci", ViaWeg}, Caller{"ci", ViaInterface}

	ta.Observe(Request{At: *now, Route: zones, Caller: ci, Code: 200, Took: 10 * time.Millisecond})
	ta.Observe(Request{At: *now, Route: zones, Caller: ci, Code: 503, Took: 90 * time.Millisecond})
	// The next slot, so that a view has two to add up.
	*now = now.Add(slotLength)
	ta.Observe(Request{At: *now, Route: zones, Caller: page, Code: 404, Took: 20 * time.Millisecond})
	ta.Observe(Request{At: *now, Route: stream, Caller: page, Code: 200, Took: time.Hour, Stream: true})

	got := view(t, ta, "1h", 10)
	want := Counts{N: 3, Refused: 1, Failed: 1, Timed: 3, Busy: 120 * time.Millisecond, Slowest: 90 * time.Millisecond}
	if len(got.Routes) != 2 || got.Routes[0].Key != zones || got.Routes[0].Value != want {
		t.Errorf("routes %+v, want /zones first with %+v", got.Routes, want)
	}
	if s := got.Routes[1]; s.Key != stream || s.Value != (Counts{N: 1}) {
		t.Errorf("the stream is %+v, want it counted and not timed", s)
	}
	if len(got.Callers) != 2 || got.Callers[0].Key != page || got.Callers[0].Value.N != 2 || got.Callers[1].Key != ci {
		t.Errorf("callers %+v, want one name twice, by what it came through", got.Callers)
	}
	if got.Total.N != 4 || got.Total.Failed != 1 || got.Total.Refused != 1 {
		t.Errorf("total %+v", got.Total)
	}
	if len(got.Slowest) != 3 || got.Slowest[0].Took != 90*time.Millisecond || got.Slowest[2].Took != 10*time.Millisecond {
		t.Errorf("slowest %+v, want the three that were timed, the slowest first", got.Slowest)
	}
	if len(got.Failures) != 1 || got.Failures[0].Code != 503 {
		t.Errorf("failures %+v, want the 503 and not the 404", got.Failures)
	}
	if !got.From.Equal(t0) {
		t.Errorf("from %s, want when the tally started", got.From)
	}
	if got := view(t, ta, "1h", 1); len(got.Routes) != 1 || len(got.Slowest) != 1 || got.Total.N != 4 {
		t.Errorf("with a limit of one: %+v, want short lists and the whole total", got)
	}
	if _, err := ta.View("7d", 10); !errors.Is(err, traffic.ErrUnknownRange) {
		t.Errorf("a range of 7d: %v", err)
	}
}

func TestFailedSignInsAreKeptByAddressForADay(t *testing.T) {
	t.Parallel()
	ta, now := clocked()
	ta.FailedSignIn("192.0.2.1", false)
	ta.FailedSignIn("192.0.2.66", false)
	*now = now.Add(time.Minute)
	ta.FailedSignIn("192.0.2.66", true)

	got := view(t, ta, "15m", 10)
	if len(got.Addresses) != 2 || got.Addresses[0].Key != "192.0.2.66" ||
		got.Addresses[0].Value != (SignIns{Rejected: 1, Blocked: 1, Last: *now}) {
		t.Errorf("addresses %+v, want the busier one first, with its last try", got.Addresses)
	}
	if got.SignIns.Rejected != 2 || got.SignIns.Blocked != 1 {
		t.Errorf("sign-ins %+v", got.SignIns)
	}

	// Nobody calls any more, and the address still has to go.
	*now = now.Add(keepFor + slotLength)
	if got := view(t, ta, "24h", 10); len(got.Addresses) != 0 || got.SignIns.Rejected != 0 || len(ta.slots) != 0 {
		t.Errorf("a day later %+v is still there", got.Addresses)
	}
}

// Whoever has many addresses to guess from must not have the server remember
// all of them.
func TestASlotIsBounded(t *testing.T) {
	t.Parallel()
	ta, now := clocked()
	for i := range liveAddresses + 500 {
		ta.FailedSignIn(fmt.Sprintf("2001:db8::%x", i), false)
	}
	for i := range 3 * keptRequests {
		ta.Observe(Request{At: *now, Route: Route{"GET", "/zones"}, Code: 500, Took: time.Duration(i)})
	}
	s := ta.slots[0]
	if len(s.addresses) != liveAddresses || len(s.slowest) != keptRequests || len(s.failures) != keptRequests {
		t.Errorf("the slot holds %d addresses, %d slowest and %d failures", len(s.addresses), len(s.slowest), len(s.failures))
	}
	if got := view(t, ta, "1h", 1); got.SignIns.Rejected != liveAddresses+500 {
		t.Errorf("rejected %d, want every one in the total", got.SignIns.Rejected)
	}

	*now = now.Add(slotLength)
	ta.FailedSignIn("192.0.2.1", false)
	if n := len(ta.slots[0].addresses); n != keptKeys {
		t.Errorf("the finished slot holds %d addresses, want %d", n, keptKeys)
	}
}

// A machine may start with its clock a month ahead and have it put right.
func TestACallerOfAClockThatWasAheadIsForgotten(t *testing.T) {
	t.Parallel()
	ta, now := clocked()
	right := *now
	*now = right.AddDate(0, 1, 0)
	ta.Observe(Request{At: *now, Route: Route{"GET", "/zones"}, Caller: Caller{"then", ViaWeg}, Code: 200})
	*now = right
	if top := view(t, ta, "24h", 10); len(top.Callers) != 0 {
		t.Errorf("callers %+v, want nobody", top.Callers)
	}
}
