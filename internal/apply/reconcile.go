package apply

import (
	"context"
	"errors"

	"github.com/wegweiserzone/wegweiser/internal/journal"
	"github.com/wegweiserzone/wegweiser/internal/store"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// Reconcile writes the reverse entries a zone's records imply but does not yet
// have.
//
// It exists because reverse automation reacts to changes, and a zone that
// arrives after the records is a case with no change to react to. Creating a
// reverse zone for a network whose addresses are already in use is exactly
// that: the entries would appear one at a time as each address record happened
// to be edited, which is no answer at all. So the zone is created (never as a
// side effect, always because somebody asked (D6)) and then filled.
//
// It only adds. A generated entry that should no longer exist is already taken
// away by the change that made it obsolete, and one that somebody detached is
// theirs to keep (D4): removing it here would make detaching mean nothing.
func (a *Applier) Reconcile(ctx context.Context, zid zone.ZoneID, meta Meta) (*Result, error) {
	ctx, done, serr := a.settle(ctx)
	if serr != nil {
		return nil, serr
	}
	defer done()
	if err := meta.Validate(); err != nil {
		return nil, err
	}

	unlock := a.lockKey(ctx, string(zid))
	defer unlock()

	b, res, err := a.PlanReconcile(ctx, zid, meta)
	if err != nil {
		return nil, err
	}
	if err := a.submit(ctx, b); err != nil {
		return nil, err
	}
	return res, nil
}

// PlanReconcile works out what filling a zone would amount to, and leaves the
// store as it found it. See [Applier.Plan] for what a plan is and is not.
func (a *Applier) PlanReconcile(
	ctx context.Context, zid zone.ZoneID, meta Meta,
) (*Batch, *Result, error) {
	if err := meta.Validate(); err != nil {
		return nil, nil, err
	}

	res := &Result{}
	b, err := a.planning(ctx, func(tx store.Tx) (*Batch, error) {
		z, zerr := tx.ZoneByID(ctx, zid)
		if zerr != nil {
			return nil, zerr
		}
		if merr := expectSerial(z, meta.ExpectedSerial); merr != nil {
			return nil, merr
		}

		cs := &changeSet{}
		pol, perr := a.effectivePolicy(ctx, tx)
		if perr != nil {
			return nil, perr
		}
		if pol != PolicyMulti {
			// No name arrives here, so there is none to refuse and none is the
			// last one: taking an entry from the name holding it would change an
			// answer nobody asked to change.
			cs.policy = PolicyFirstWins
		}
		if rerr := a.reconcileInto(ctx, tx, cs, z, res); rerr != nil {
			return nil, rerr
		}
		if cs.empty() {
			return &Batch{}, nil
		}
		return a.commit(ctx, tx, cs, z, journal.KindEdit, meta, res)
	})
	if err != nil {
		return nil, nil, err
	}
	return b, res, nil
}

// reconcileInto queues everything missing for one zone.
func (a *Applier) reconcileInto(
	ctx context.Context, tx store.Tx, cs *changeSet, z *zone.Zone, res *Result,
) error {
	f := store.RecordFilter{Types: []zone.RRType{zone.TypeA, zone.TypeAAAA}}
	if z.Kind == zone.KindReverse {
		f.Prefix = z.Prefix
	} else {
		if !a.autoReverse(z) {
			return nil
		}
		f.ZoneID = z.ID
	}

	sources, err := a.sources(ctx, tx, cs, f)
	if err != nil {
		return err
	}

	// What another zone has overtaken moves first, and with the name it has.
	// Taken as they are listed, a shared address would go to whichever name
	// comes first, while the old entry still sits where the delegation belongs.
	var moved, rest []*zone.Record
	for _, rec := range sources {
		overtaken, serr := a.supersede(ctx, tx, cs, rec)
		if serr != nil {
			return serr
		}
		if overtaken {
			moved = append(moved, rec)
		} else {
			rest = append(rest, rec)
		}
	}
	for _, rec := range append(moved, rest...) {
		if gerr := a.generate(ctx, tx, cs, rec, res); gerr != nil {
			return gerr
		}
	}
	return nil
}

// sources returns the records of a listing whose own zone has the automation
// on. Reconciling a reverse zone reaches records in zones that may each have
// their own answer, and a zone that has turned it off does not get entries
// written for it from the other side.
//
// They are read to the end before anything is done with them. The work for each
// asks the same transaction further questions, which it cannot do while a
// result set is still open on the one connection a transaction has.
func (a *Applier) sources(
	ctx context.Context, tx store.Tx, cs *changeSet, f store.RecordFilter,
) ([]*zone.Record, error) {
	var all []*zone.Record
	for rec, err := range tx.IterRecords(ctx, f) {
		if err != nil {
			return nil, err
		}
		all = append(all, rec)
	}

	generates := make(map[zone.ZoneID]bool)
	out := all[:0]
	for _, rec := range all {
		on, known := generates[rec.ZoneID]
		if !known {
			src, err := a.zoneOf(ctx, tx, cs, rec.ZoneID)
			if err != nil {
				return nil, err
			}
			on = a.autoReverse(src)
			generates[rec.ZoneID] = on
		}
		if on {
			out = append(out, rec)
		}
	}
	return out, nil
}

// supersede retires the entries a record generated that are no longer where
// they belong, and reports whether there were any.
//
// A classless child added under a /24 is the case this exists for. The address
// records were already generating entries into the /24, and those entries are
// not wrong so much as overtaken: the child is the more specific zone, so it is
// where the entry goes now, and the /24 carries the delegation pointing at it
// instead. Left in place the old entry would sit exactly where the delegation
// has to go, and RFC 2181 §10.1 leaves no room for both.
func (a *Applier) supersede(
	ctx context.Context, tx store.Tx, cs *changeSet, rec *zone.Record,
) (overtaken bool, err error) {
	addr, ok := rec.Address()
	if !ok {
		return false, nil
	}
	rev, err := tx.ReverseZoneFor(ctx, addr)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	owner, err := rev.ReverseOwner(addr)
	if err != nil {
		return false, err
	}

	derived, err := tx.ManagedBy(ctx, rec.ID)
	if err != nil {
		return false, err
	}
	for _, d := range derived {
		if d.ZoneID == rev.ID && d.Type == zone.TypePTR && d.Name.Equal(owner) {
			continue // already in the right place
		}
		if err := a.retire(ctx, tx, cs, d); err != nil {
			return false, err
		}
		overtaken = true
	}
	return overtaken, nil
}
