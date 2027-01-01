package apply

import (
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// What the planner asks once per address has to cost the same however many
// there are. Searching the lists for the answer makes these take more than a
// minute under the race detector instead of seconds, and every other change
// waits for them. A busy CI runner has needed 16 seconds.
func TestLargeChangePlansInTime(t *testing.T) {
	t.Parallel()
	const addresses, limit = 100_000, 45 * time.Second

	soa := zone.DefaultSOA(zone.MustParseName("ns1.example.com."), zone.MustParseName("h.example.com."))
	zoneAt := func(apex string) *zone.Zone {
		z, err := zone.NewZone(zone.MustParseName(apex), soa)
		if err != nil {
			t.Fatalf("NewZone(%s): %v", apex, err)
		}
		z.ID = zone.ZoneID(apex)
		return &z
	}
	fwd, rev := zoneAt("example.com."), zoneAt("10.in-addr.arpa.")

	// The entries come first, so that each has to wait for its source.
	cs := &changeSet{}
	entries, sources := cs.in(rev), cs.in(fwd)
	began := time.Now()
	addr := netip.MustParseAddr("10.0.0.1")
	for i := range addresses {
		owner, err := zone.ReverseName(addr)
		if err != nil {
			t.Fatalf("ReverseName(%s): %v", addr, err)
		}
		addr = addr.Next()

		src := zone.Record{
			ID: zone.RecordID(fmt.Sprintf("a%d", i)), Class: zone.ClassIN, Type: zone.TypeA,
			Name: zone.MustParseName(fmt.Sprintf("h%d.example.com.", i)),
		}
		ptr := zone.Record{
			ID: zone.RecordID(fmt.Sprintf("p%d", i)), Class: zone.ClassIN, Type: zone.TypePTR,
			Name: owner, ManagedBy: src.ID,
		}
		old := ptr
		old.ID = zone.RecordID(fmt.Sprintf("o%d", i))

		sources.insert(&src)
		entries.remove(&old)
		if got := entries.arrivingAt(owner); len(got) != 0 {
			t.Fatalf("%d records arrive at %s before any was queued", len(got), owner)
		}
		entries.insert(&ptr)
		if got := entries.arrivingAt(owner); len(got) != 1 || got[0].ID != ptr.ID {
			t.Fatalf("arriving at %s: %v, want the one entry", owner, got)
		}
		if entries.inserting(&ptr) == nil || entries.inserting(&old) != nil {
			t.Fatalf("at %s the queued entry and the one leaving are taken for each other", owner)
		}
		if !entries.removing(old.ID) || entries.removing(ptr.ID) {
			t.Fatalf("at %s the wrong entry leaves", owner)
		}
	}

	written := make(map[zone.RecordID]bool, 2*addresses)
	for _, r := range cs.ordered(func(c *changes) []zone.Record { return c.inserts }, false) {
		if r.ManagedBy != "" && !written[r.ManagedBy] {
			t.Fatalf("%s is written before %s, which it refers to", r.ID, r.ManagedBy)
		}
		written[r.ID] = true
	}
	if len(written) != 2*addresses {
		t.Errorf("%d records are written, want %d", len(written), 2*addresses)
	}
	if took := time.Since(began); took > limit {
		t.Errorf("planning %d addresses took %s, want less than %s", addresses, took, limit)
	}
}
