package apply_test

import (
	"encoding/json"
	"testing"

	"github.com/wegweiserzone/wegweiser/internal/apply"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// applyUnmarked is mustApply for the commit an older build records, which has
// no marks.
func (f *fixture) applyUnmarked(op apply.RecordOp) {
	f.t.Helper()

	b, _, err := f.a.Plan(f.t.Context(), f.command(op))
	if err != nil {
		f.t.Fatalf("Plan: %v", err)
	}
	for _, c := range b.Commits {
		c.Marked = false
		for i := range c.Events {
			c.Events[i].Disabled, c.Events[i].Generated = false, false
		}
	}
	if aerr := f.a.ApplyBatch(f.t.Context(), b); aerr != nil {
		f.t.Fatalf("ApplyBatch: %v", aerr)
	}
}

// txt is the one record these tests are about. It is no address, so that no
// reverse entry comes into it.
func (f *fixture) txt() *zone.Record {
	return f.recordAt("www.example.com.", zone.TypeTXT, `"x"`)
}

func (f *fixture) disabling(off bool) apply.RecordOp {
	rec := *f.txt()
	rec.Disabled = off
	return apply.RecordOp{Action: apply.ActionUpdate, RecordID: rec.ID, Record: &rec}
}

func (f *fixture) adding() apply.RecordOp {
	return apply.RecordOp{Action: apply.ActionAdd, Record: f.record("www.example.com.", zone.TypeTXT, 300, `"x"`)}
}

func (f *fixture) deleting() apply.RecordOp {
	return apply.RecordOp{Action: apply.ActionDelete, RecordID: f.txt().ID}
}

func (f *fixture) rollback(z *zone.Zone, to zone.Serial) *apply.Result {
	f.t.Helper()
	res, err := f.a.Rollback(f.t.Context(), z.ID, to, testMeta())
	if err != nil {
		f.t.Fatalf("Rollback to %s: %v", to, err)
	}
	return res
}

func TestTheJournalTellsADisabledRecordApart(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.reverseZone("2.0.192.in-addr.arpa.")
	f.mustApply(f.command(f.adding()))

	c := f.mustApply(f.command(f.disabling(true)))
	if !c.Marked || len(c.Events) != 2 || c.Events[0].Disabled || !c.Events[1].Disabled {
		t.Errorf("disabling a record is recorded as %v, marked %v", eventLines(c), c.Marked)
	}

	res, err := f.a.Apply(t.Context(), f.command(apply.RecordOp{
		Action: apply.ActionAdd, Record: f.record("host.example.com.", zone.TypeA, 300, "192.0.2.10"),
	}))
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got := res.Commits[0].Events[0]; got.Generated {
		t.Errorf("%s is recorded as generated, and somebody wrote it", got)
	}
	if got := res.Commits[1].Events[0]; !got.Generated {
		t.Errorf("%s is recorded as somebody's own, and the server generated it", got)
	}
}

func TestRollbackRestoresWhetherARecordWasDisabled(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.mustApply(f.command(f.adding()))
	enabled := f.serial()
	f.mustApply(f.command(f.disabling(true)))
	disabled := f.serial()

	f.rollback(f.z, enabled)
	if f.txt().Disabled {
		t.Errorf("rolled back to serial %s, when the record was enabled, and it is disabled", enabled)
	}
	f.rollback(f.z, disabled)
	if !f.txt().Disabled {
		t.Errorf("rolled back to serial %s, when the record was disabled, and it is enabled", disabled)
	}

	f.mustApply(f.command(f.deleting()))
	if res := f.rollback(f.z, disabled); !f.txt().Disabled || res.Unmarked != 0 {
		t.Errorf("a record deleted while it was disabled came back with disabled %v, and %d of unknown state",
			f.txt().Disabled, res.Unmarked)
	}
}

// A reverse zone rolled back past the end of a host must not keep its entry:
// nothing would ever take it away again.
func TestRollbackOfAReverseZoneLeavesOutWhatWasGenerated(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	rev := f.reverseZone("2.0.192.in-addr.arpa.")
	f.addA("www.example.com.", "192.0.2.10")
	z, err := f.s.ZoneByID(t.Context(), rev.ID)
	if err != nil {
		t.Fatalf("ZoneByID: %v", err)
	}
	f.mustApply(f.command(apply.RecordOp{
		Action: apply.ActionDelete, RecordID: f.recordID("www.example.com.", zone.TypeA),
	}))

	if res := f.rollback(rev, z.SOA.Serial); res.Changed() {
		t.Errorf("the rollback wrote %v", eventLines(res.Commit()))
	}
	if got := f.ptrs(rev); len(got) != 0 {
		t.Errorf("the reverse zone holds %v, and no host has that address", got)
	}
}

// History from before the marks says of no record whether it was disabled.
func TestRollbackIntoUnmarkedHistory(t *testing.T) {
	t.Parallel()

	t.Run("a deleted record comes back enabled, and is counted", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.mustApply(f.command(f.adding()))
		f.applyUnmarked(f.disabling(true))
		target := f.serial()
		f.applyUnmarked(f.deleting())

		if res := f.rollback(f.z, target); f.txt().Disabled || res.Unmarked != 1 {
			t.Errorf("the record came back with disabled %v, and %d of unknown state, want it enabled and one",
				f.txt().Disabled, res.Unmarked)
		}
	})

	t.Run("a record that is still there stays as it is", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.mustApply(f.command(f.adding()))
		target := f.serial()
		f.applyUnmarked(f.disabling(true))

		if res := f.rollback(f.z, target); !f.txt().Disabled || res.Changed() {
			t.Errorf("the record has disabled %v after a rollback that wrote %d commits, want it untouched",
				f.txt().Disabled, len(res.Commits))
		}
	})
}

// What a secondary holds after a step without marks may be wrong, so a range
// that has one in it or starts from one is not covered (D70).
func TestSinceWantsMarkedHistory(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	created := f.serial()
	f.applyUnmarked(f.adding())
	unmarked := f.serial()
	f.mustApply(f.command(f.disabling(true)))
	first := f.serial()
	f.mustApply(f.command(f.disabling(false)))
	z, err := f.s.ZoneByID(t.Context(), f.z.ID)
	if err != nil {
		t.Fatalf("ZoneByID: %v", err)
	}
	z.Comment = "a change to no record at all"
	if _, uerr := f.a.UpdateZone(t.Context(), z, testMeta()); uerr != nil {
		t.Fatalf("UpdateZone: %v", uerr)
	}
	now := f.serial()

	for _, tc := range []struct {
		what string
		from zone.Serial
		want bool
	}{
		{"a range with a step without marks", created, false},
		{"a range that starts from such a step", unmarked, false},
		{"a range with marks throughout", first, true},
	} {
		if _, ok := f.since(tc.from, now); ok != tc.want {
			t.Errorf("%s is reported as covered: %v, want %v", tc.what, ok, tc.want)
		}
	}
}

func TestTheMarksTravel(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.mustApply(f.command(f.adding()))

	planned, _, err := f.a.Plan(t.Context(), f.command(f.disabling(true)))
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	data, err := json.Marshal(planned)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var b apply.Batch
	if uerr := json.Unmarshal(data, &b); uerr != nil {
		t.Fatalf("Unmarshal: %v", uerr)
	}

	c := b.Commits[0]
	if !c.Marked || c.Events[0].Disabled || !c.Events[1].Disabled {
		t.Errorf("a batch arrives with the commit marked %v and %v", c.Marked, eventLines(c))
	}
}
