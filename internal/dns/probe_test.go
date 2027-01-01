package dns

import (
	"context"
	"hash/maphash"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/miekg/dns"

	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// holder is a fixed snapshot, standing in for the server a probe reads the
// published serial from.
type holder struct{ snap *Snapshot }

func (h holder) Snapshot() *Snapshot { return h.snap }

// answerer is a secondary that answers a probe with the serial it was given,
// or does not answer at all.
type answerer struct {
	addr netip.AddrPort

	mu     sync.Mutex
	asked  []*wire.Msg
	serial uint32
	mute   bool
}

// newAnswerer starts one holding the given serial. A muted one takes the
// question and says nothing, which is the unreachable secondary.
func newAnswerer(t *testing.T, serial uint32, mute bool) *answerer {
	t.Helper()

	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv6loopback})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	local, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok {
		t.Fatalf("the listener reports a %T, want a UDP address", conn.LocalAddr())
	}
	ap := local.AddrPort()
	a := &answerer{
		addr:   netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()),
		serial: serial,
		mute:   mute,
	}

	go func() {
		buf := make([]byte, 512)
		for {
			length, from, rerr := conn.ReadFromUDPAddrPort(buf)
			if rerr != nil {
				return
			}
			m := new(wire.Msg)
			if m.Unpack(buf[:length]) != nil {
				continue
			}

			a.mu.Lock()
			a.asked = append(a.asked, m)
			serial, mute := a.serial, a.mute
			a.mu.Unlock()

			if mute || len(m.Question) != 1 {
				continue
			}
			reply := new(wire.Msg)
			reply.SetReply(m)
			reply.Authoritative = true
			reply.Answer = []wire.RR{&wire.SOA{
				Hdr: wire.RR_Header{
					Name: m.Question[0].Name, Rrtype: wire.TypeSOA,
					Class: wire.ClassINET, Ttl: 3600,
				},
				Ns: "ns1.example.com.", Mbox: "hostmaster.example.com.",
				Serial: serial, Refresh: 3600, Retry: 600, Expire: 604800, Minttl: 300,
			}}
			packed, perr := reply.Pack()
			if perr != nil {
				continue
			}
			if _, werr := conn.WriteToUDPAddrPort(packed, from); werr != nil {
				return
			}
		}
	}()
	return a
}

// questions is how many probes have arrived.
func (a *answerer) questions() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.asked)
}

// probeLog gathers what a prober reports, which is what a test asserts on.
type probeLog struct {
	mu     sync.Mutex
	events []ProbeEvent
	gone   []probeKey
}

func (c *probeLog) observe(ev ProbeEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, ev)
}

func (c *probeLog) forget(z zone.Name, addr netip.AddrPort) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gone = append(c.gone, probeKey{zone: z, addr: addr})
}

func (c *probeLog) seen() []ProbeEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]ProbeEvent(nil), c.events...)
}

func (c *probeLog) forgotten() []probeKey {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]probeKey(nil), c.gone...)
}

// startProber returns one already asking, stopped when the test ends.
func startProber(t *testing.T, cfg ProbeConfig) *Prober {
	t.Helper()
	return runProber(t, newProber(cfg))
}

// newProber is [NewProber] with the short waits the tests want.
func newProber(cfg ProbeConfig) *Prober {
	if cfg.Wait == 0 {
		cfg.Wait = 100 * time.Millisecond
	}
	if cfg.Settle == 0 {
		cfg.Settle = time.Millisecond
	}
	return NewProber(cfg)
}

// runProber starts p and stops it when the test ends.
func runProber(t *testing.T, p *Prober) *Prober {
	t.Helper()

	if err := p.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := p.Close(ctx); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return p
}

// settled waits for the first event about a pair and returns it.
func settled(t *testing.T, c *probeLog) ProbeEvent {
	t.Helper()

	var got ProbeEvent
	waitFor(t, "the probe has been answered", func() bool {
		seen := c.seen()
		if len(seen) == 0 {
			return false
		}
		got = seen[0]
		return true
	})
	return got
}

func TestProbeFindsASecondaryInStep(t *testing.T) {
	t.Parallel()

	z, snap := ixfrZone(t, 12)
	sec := newAnswerer(t, 12, false)
	c := new(probeLog)

	// A short floor, so the sweep that D36 makes the backstop is what asks.
	startProber(t, ProbeConfig{
		Targets:   []NotifyTarget{{Addr: sec.addr}},
		Snapshots: holder{snap},
		Observe:   c.observe,
		Floor:     20 * time.Millisecond,
	})

	ev := settled(t, c)
	if ev.Outcome != ProbeInStep {
		t.Errorf("the secondary is %s, want %s", ev.Outcome, ProbeInStep)
	}
	if !ev.Zone.Equal(z.Name) {
		t.Errorf("the event names %s, want %s", ev.Zone, z.Name)
	}
	if ev.Target != sec.addr {
		t.Errorf("the event names %s, want %s", ev.Target, sec.addr)
	}
	if ev.Lag != 0 {
		t.Errorf("a secondary in step is reported %d behind, want 0", ev.Lag)
	}
}

func TestProbeReportsHowFarBehind(t *testing.T) {
	t.Parallel()

	// D2 advances a zone by one per commit, so the distance is the number of
	// commits the secondary has yet to see.
	_, snap := ixfrZone(t, 12)
	sec := newAnswerer(t, 9, false)
	c := new(probeLog)

	startProber(t, ProbeConfig{
		Targets:   []NotifyTarget{{Addr: sec.addr}},
		Snapshots: holder{snap},
		Observe:   c.observe,
		Floor:     20 * time.Millisecond,
	})

	ev := settled(t, c)
	if ev.Outcome != ProbeBehind {
		t.Fatalf("the secondary is %s, want %s", ev.Outcome, ProbeBehind)
	}
	if ev.Lag != 3 {
		t.Errorf("it is reported %d commits behind, want 3", ev.Lag)
	}
}

func TestProbeCountsTheLagAcrossTheSerialWrap(t *testing.T) {
	t.Parallel()

	// RFC 1982 arithmetic: 1 is newer than 4294967295, and the distance
	// between them is two commits, not four billion.
	_, snap := ixfrZone(t, 1)
	sec := newAnswerer(t, 4294967295, false)
	c := new(probeLog)

	startProber(t, ProbeConfig{
		Targets:   []NotifyTarget{{Addr: sec.addr}},
		Snapshots: holder{snap},
		Observe:   c.observe,
		Floor:     20 * time.Millisecond,
	})

	ev := settled(t, c)
	if ev.Outcome != ProbeBehind {
		t.Fatalf("the secondary is %s, want %s", ev.Outcome, ProbeBehind)
	}
	if ev.Lag != 2 {
		t.Errorf("it is reported %d commits behind, want 2", ev.Lag)
	}
}

func TestProbeReportsASecondaryThatDoesNotAnswer(t *testing.T) {
	t.Parallel()

	_, snap := ixfrZone(t, 12)
	sec := newAnswerer(t, 12, true)
	c := new(probeLog)

	startProber(t, ProbeConfig{
		Targets:   []NotifyTarget{{Addr: sec.addr}},
		Snapshots: holder{snap},
		Observe:   c.observe,
		Wait:      20 * time.Millisecond,
		Floor:     20 * time.Millisecond,
	})

	ev := settled(t, c)
	if ev.Outcome != ProbeSilent {
		t.Errorf("the secondary is %s, want %s", ev.Outcome, ProbeSilent)
	}
	// The question can still be on its way to the secondary's reader when the
	// prober has given up on it, so the count is waited for rather than read.
	waitFor(t, "the secondary to have been asked", func() bool { return sec.questions() > 0 })
}

// A secondary can stop being reachable at all, and then the question does not
// even leave. What it was found to hold before says nothing any more.
func TestProbeReportsASecondaryItCannotSendTo(t *testing.T) {
	t.Parallel()

	z, snap := ixfrZone(t, 12)
	c := new(probeLog)
	var reported atomic.Int32
	nowhere := netip.MustParseAddrPort("[::1]:0")

	p := newProber(ProbeConfig{
		Targets:   []NotifyTarget{{Addr: nowhere}},
		Snapshots: holder{snap},
		Observe:   c.observe,
		OnError:   func(error) { reported.Add(1) },
		Floor:     20 * time.Millisecond,
	})
	was := &probeState{}
	was.last.outcome, was.last.serial, was.last.known = ProbeInStep, zone.NewSerial(12), true
	p.pending[probeKey{zone: z.Name, addr: nowhere}] = was
	runProber(t, p)

	if ev := settled(t, c); ev.Outcome != ProbeSilent {
		t.Errorf("the secondary is %s, want %s", ev.Outcome, ProbeSilent)
	}
	if got := p.Standing(); len(got) != 1 || got[0].Outcome != ProbeSilent {
		t.Errorf("it stands as %+v, want it silent", got)
	}
	if reported.Load() == 0 {
		t.Error("the error was not reported")
	}
}

func TestProbeSaysNothingWhileANotificationIsOutstanding(t *testing.T) {
	t.Parallel()

	// The secondary is behind, and is behind for the ordinary reason: it has
	// just been told and has not fetched yet. D36 keeps that out of the report.
	z, snap := ixfrZone(t, 12)
	sec := newAnswerer(t, 11, false)
	c := new(probeLog)

	// An hour's floor, so the only thing that can schedule a probe here is the
	// notification finishing.
	p := startProber(t, ProbeConfig{
		Targets:   []NotifyTarget{{Addr: sec.addr}},
		Snapshots: holder{snap},
		Observe:   c.observe,
		Floor:     time.Hour,
	})

	p.Notified(NotifyEvent{Zone: z.Name, Target: sec.addr, Outcome: NotifySent})
	time.Sleep(50 * time.Millisecond)
	if got := c.seen(); len(got) != 0 {
		t.Fatalf("reported %v while the secondary was still being told, want nothing", got)
	}

	// Once it has answered the notification it has had its chance, and what it
	// holds is worth reporting.
	p.Notified(NotifyEvent{Zone: z.Name, Target: sec.addr, Outcome: NotifyAnswered})

	ev := settled(t, c)
	if ev.Outcome != ProbeBehind {
		t.Errorf("the secondary is %s, want %s", ev.Outcome, ProbeBehind)
	}
}

// D73: a secondary answers the notification before it fetches the zone, and is
// not behind in between.
func TestProbeLeavesASecondaryTimeToFetch(t *testing.T) {
	t.Parallel()

	z, snap := ixfrZone(t, 12)
	sec := newAnswerer(t, 11, false)
	c := new(probeLog)
	const settle = 500 * time.Millisecond
	p := startProber(t, ProbeConfig{
		Targets:   []NotifyTarget{{Addr: sec.addr}},
		Snapshots: holder{snap},
		Observe:   c.observe,
		Settle:    settle,
		Floor:     time.Hour,
	})

	began := time.Now()
	p.Notified(NotifyEvent{Zone: z.Name, Target: sec.addr, Outcome: NotifySent})
	p.Notified(NotifyEvent{Zone: z.Name, Target: sec.addr, Outcome: NotifyAnswered})
	sec.mu.Lock()
	sec.serial = 12
	sec.mu.Unlock()
	if ev := settled(t, c); ev.Outcome != ProbeInStep {
		t.Errorf("the secondary is %s, want %s", ev.Outcome, ProbeInStep)
	}
	if took := time.Since(began); took < settle {
		t.Errorf("it was asked after %s, want %s left to it", took, settle)
	}
}

func TestProbeAsksAboutAZoneThatKeepsChanging(t *testing.T) {
	t.Parallel()

	z, snap := ixfrZone(t, 12)
	sec := newAnswerer(t, 12, false)
	p := startProber(t, ProbeConfig{
		Targets:   []NotifyTarget{{Addr: sec.addr}},
		Snapshots: holder{snap},
		Settle:    200 * time.Millisecond,
		Floor:     time.Hour,
	})
	waitFor(t, "a question between the changes", func() bool {
		time.Sleep(20 * time.Millisecond) // for the prober to get a turn
		p.Notified(NotifyEvent{Zone: z.Name, Target: sec.addr, Outcome: NotifyAnswered})
		return sec.questions() > 0
	})
}

// The notifier starts over with every change, so a secondary that is off is
// never given up on while a zone changes more often than that takes.
func TestProbeAsksASecondaryThatIsToldForTooLong(t *testing.T) {
	t.Parallel()

	z, snap := ixfrZone(t, 12)
	sec := newAnswerer(t, 12, true)
	c := new(probeLog)
	const told = 300 * time.Millisecond
	p := newProber(ProbeConfig{
		Targets:   []NotifyTarget{{Addr: sec.addr}},
		Snapshots: holder{snap},
		Observe:   c.observe,
		Told:      told,
		Floor:     time.Hour,
	})
	// It was in step before, and so has an hour until it is asked again.
	p.pending[probeKey{zone: z.Name, addr: sec.addr}] = &probeState{due: time.Now().Add(time.Hour)}

	began := time.Now()
	p.Notified(NotifyEvent{Zone: z.Name, Target: sec.addr, Outcome: NotifySent})
	if len(p.wake) != 1 {
		t.Error("the prober sleeps on until the hour is over")
	}
	runProber(t, p)
	waitFor(t, "the secondary is found silent", func() bool {
		p.Notified(NotifyEvent{Zone: z.Name, Target: sec.addr, Outcome: NotifySent})
		return len(c.seen()) > 0
	})
	if ev := c.seen()[0]; ev.Outcome != ProbeSilent {
		t.Errorf("the secondary is %s, want %s", ev.Outcome, ProbeSilent)
	}
	if took := time.Since(began); took < told {
		t.Errorf("it was asked after %s, want it left alone for %s", took, told)
	}
}

func TestProbeAsksAfterTheNotifierGivesUp(t *testing.T) {
	t.Parallel()

	// Abandoned counts as having had its chance too: a secondary that never
	// answered the notification is exactly the one worth asking about.
	z, snap := ixfrZone(t, 12)
	sec := newAnswerer(t, 12, false)
	c := new(probeLog)

	p := startProber(t, ProbeConfig{
		Targets:   []NotifyTarget{{Addr: sec.addr}},
		Snapshots: holder{snap},
		Observe:   c.observe,
		Floor:     time.Hour,
	})

	p.Notified(NotifyEvent{Zone: z.Name, Target: sec.addr, Outcome: NotifyAbandoned})

	if ev := settled(t, c); ev.Outcome != ProbeInStep {
		t.Errorf("the secondary is %s, want %s", ev.Outcome, ProbeInStep)
	}
}

func TestProbeForgetsAPairThatStopsExisting(t *testing.T) {
	t.Parallel()

	// A gauge outlives what it describes unless somebody says so, and a target
	// dropped from the notify list is the ordinary way that happens.
	z, snap := ixfrZone(t, 12)
	sec := newAnswerer(t, 12, false)
	c := new(probeLog)

	p := startProber(t, ProbeConfig{
		Targets:   []NotifyTarget{{Addr: sec.addr}},
		Snapshots: holder{snap},
		Observe:   c.observe,
		Forget:    c.forget,
		Floor:     20 * time.Millisecond,
	})

	settled(t, c)
	p.SetTargets(nil)

	waitFor(t, "the pair is forgotten", func() bool { return len(c.forgotten()) > 0 })
	gone := c.forgotten()[0]
	if !gone.zone.Equal(z.Name) || gone.addr != sec.addr {
		t.Errorf("forgot %s at %s, want %s at %s", gone.zone, gone.addr, z.Name, sec.addr)
	}
}

func TestProbeAsksForTheStartOfAuthorityWithoutRecursion(t *testing.T) {
	t.Parallel()

	apex := zone.MustParseName("example.com.")
	packed, id, err := probeMessage(apex)
	if err != nil {
		t.Fatalf("probeMessage: %v", err)
	}

	m := new(wire.Msg)
	if uerr := m.Unpack(packed); uerr != nil {
		t.Fatalf("unpack: %v", uerr)
	}
	if m.Id != id {
		t.Errorf("the message carries id %d, want the one reported, %d", m.Id, id)
	}
	if m.Opcode != wire.OpcodeQuery {
		t.Errorf("opcode is %d, want QUERY", m.Opcode)
	}
	if m.Response {
		t.Error("the probe is marked as a response")
	}
	// This server does not resolve and does not ask anyone else to (D17).
	if m.RecursionDesired {
		t.Error("the probe asks for recursion")
	}
	if len(m.Question) != 1 {
		t.Fatalf("it carries %d questions, want one", len(m.Question))
	}
	if q := m.Question[0]; q.Qtype != wire.TypeSOA || !zone.MustParseName(q.Name).Equal(apex) {
		t.Errorf("it asks %s %s, want %s SOA", q.Name, wire.TypeToString[q.Qtype], apex)
	}
}

func TestProbeStandingReportsWhatWasFound(t *testing.T) {
	t.Parallel()

	z, snap := ixfrZone(t, 12)
	sec := newAnswerer(t, 9, false)
	c := new(probeLog)

	p := startProber(t, ProbeConfig{
		Targets:   []NotifyTarget{{Addr: sec.addr}},
		Snapshots: holder{snap},
		Observe:   c.observe,
		Floor:     20 * time.Millisecond,
	})

	settled(t, c)
	standing := p.Standing()
	if len(standing) != 1 {
		t.Fatalf("Standing reports %d pairs, want one", len(standing))
	}

	got := standing[0]
	if !got.Zone.Equal(z.Name) || got.Target != sec.addr {
		t.Errorf("it reports %s at %s, want %s at %s", got.Zone, got.Target, z.Name, sec.addr)
	}
	if got.Outcome != ProbeBehind {
		t.Errorf("the outcome is %s, want %s", got.Outcome, ProbeBehind)
	}
	if !got.Known || got.Serial != zone.NewSerial(9) {
		t.Errorf("it holds serial %v (known %v), want 9", got.Serial, got.Known)
	}
	if got.Lag != 3 {
		t.Errorf("it is %d commits behind, want 3", got.Lag)
	}
	if got.At.IsZero() {
		t.Error("the reading carries no time")
	}
}

// A pair the sweep has scheduled but not yet asked about is a state of its own,
// and reporting it as in step would be the one lie this feature exists to stop.
func TestProbeStandingSaysWhenNothingHasBeenAskedYet(t *testing.T) {
	t.Parallel()

	z, snap := ixfrZone(t, 12)
	sec := newAnswerer(t, 12, false)

	p := newProber(ProbeConfig{
		Targets:   []NotifyTarget{{Addr: sec.addr}},
		Snapshots: holder{snap},
		Floor:     time.Hour,
	})
	// The first ask lands in one of probeSlots places in the floor window,
	// chosen by a seed drawn per process. The first place is now, and a pair
	// that draws it is asked before this looks.
	for p.slot(probeKey{zone: z.Name, addr: sec.addr}, p.cfg.Floor) == 0 {
		p.seed = maphash.MakeSeed()
	}
	runProber(t, p)

	waitFor(t, "the pair is known", func() bool { return len(p.Standing()) == 1 })
	if got := p.Standing()[0]; got.Outcome != "" || got.Known {
		t.Errorf("an unasked pair reports outcome %q (known %v), want neither", got.Outcome, got.Known)
	}
}

// In a cluster the leader asks and nobody else does (D36), and who leads
// changes. A member that has stopped asking has nothing to say about a
// secondary any more.
func TestProbeAsksOnlyWhileItIsItsTurn(t *testing.T) {
	t.Parallel()

	z, snap := ixfrZone(t, 12)
	sec := newAnswerer(t, 9, false)
	c := new(probeLog)
	var leads atomic.Bool
	p := startProber(t, ProbeConfig{
		Targets:   []NotifyTarget{{Addr: sec.addr}},
		Snapshots: holder{snap},
		Asking:    leads.Load,
		Observe:   c.observe,
		Forget:    c.forget,
		Floor:     20 * time.Millisecond,
	})
	p.Notified(NotifyEvent{Zone: z.Name, Target: sec.addr, Outcome: NotifyAnswered})
	time.Sleep(200 * time.Millisecond)
	if got := p.Standing(); sec.questions() > 0 || len(got) > 0 {
		t.Errorf("a member that does not lead asked %d questions and reports %+v", sec.questions(), got)
	}

	leads.Store(true)
	settled(t, c)

	leads.Store(false)
	waitFor(t, "the pair is forgotten", func() bool { return len(p.Standing()) == 0 && len(c.forgotten()) > 0 })
}

// swapped is a snapshot that can be replaced, which is how a zone goes away.
type swapped struct{ snap atomic.Pointer[Snapshot] }

func (s *swapped) Snapshot() *Snapshot { return s.snap.Load() }

// A deleted zone leaves the standing as soon as it leaves the snapshot, not
// when the sender next wakes, which can be an hour later.
func TestProbeStandingLeavesOutAZoneThatIsGone(t *testing.T) {
	t.Parallel()

	_, snap := ixfrZone(t, 12)
	sec := newAnswerer(t, 12, false)
	src := new(swapped)
	src.snap.Store(snap)

	p := startProber(t, ProbeConfig{
		Targets:   []NotifyTarget{{Addr: sec.addr}},
		Snapshots: src,
		Floor:     time.Hour,
	})
	waitFor(t, "the pair is known", func() bool { return len(p.Standing()) == 1 })

	src.snap.Store(&Snapshot{})
	if got := p.Standing(); len(got) != 0 {
		t.Errorf("a zone that is gone still stands: %+v", got)
	}
}
