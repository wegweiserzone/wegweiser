package api

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/apply"
	"github.com/wegweiserzone/wegweiser/internal/journal"
	"github.com/wegweiserzone/wegweiser/internal/store"
	"github.com/wegweiserzone/wegweiser/internal/suggest"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// ListRecords returns one page of a zone's records.
func (s *Server) ListRecords(
	ctx context.Context, req gen.ListRecordsRequestObject,
) (gen.ListRecordsResponseObject, error) {
	f := store.RecordFilter{
		Paging: store.Paging{
			Cursor: store.Cursor(deref(req.Params.Cursor, "")),
			Limit:  deref(req.Params.Limit, 0),
		},
		ZoneID: zone.ZoneID(req.ZoneId),
	}
	if req.Params.Search != nil {
		f.Search = *req.Params.Search
	}
	if req.Params.Name != nil {
		name, err := parseName("the owner name", *req.Params.Name)
		if err != nil {
			return nil, err
		}
		f.Name = name
	}
	if req.Params.Type != nil {
		typ, err := zone.ParseRRType(*req.Params.Type)
		if err != nil {
			return nil, notAType(*req.Params.Type)
		}
		f.Types = []zone.RRType{typ}
	}

	var (
		z    *zone.Zone
		page store.Page[*zone.Record]
	)
	if err := s.store.View(ctx, func(r store.Reader) error {
		// The zone is read first so that listing the records of a zone that is
		// not there is a 404 rather than an empty page, which would say that
		// the zone exists and happens to be empty. In the same read as the
		// records, so the tag it answers with is the version they are.
		var verr error
		if z, verr = r.ZoneByID(ctx, zone.ZoneID(req.ZoneId)); verr != nil {
			return verr
		}
		page, verr = r.ListRecords(ctx, f)
		return verr
	}); err != nil {
		return nil, err
	}

	out := gen.ListRecords200JSONResponse{
		Body:    gen.RecordPage{Items: recordsToAPI(page.Items)},
		Headers: gen.ListRecords200ResponseHeaders{ETag: etagOf(z.SOA.Serial)},
	}
	if page.NextCursor != "" {
		out.Body.NextCursor = ptr(string(page.NextCursor))
	}
	return out, nil
}

// GetRecord returns one record.
func (s *Server) GetRecord(
	ctx context.Context, req gen.GetRecordRequestObject,
) (gen.GetRecordResponseObject, error) {
	// The record and its zone in one read, so the tag is the version the
	// record is.
	var (
		rec *zone.Record
		z   *zone.Zone
	)
	if err := s.store.View(ctx, func(r store.Reader) error {
		var verr error
		if rec, verr = r.RecordByID(ctx, zone.RecordID(req.RecordId)); verr != nil {
			return verr
		}
		z, verr = r.ZoneByID(ctx, rec.ZoneID)
		return verr
	}); err != nil {
		return nil, err
	}
	return gen.GetRecord200JSONResponse{
		Body:    recordToAPI(rec),
		Headers: gen.GetRecord200ResponseHeaders{ETag: etagOf(z.SOA.Serial)},
	}, nil
}

// CreateRecord adds a record to a zone.
//
// What adding it caused comes back with it. An address record may generate a
// PTR, may find that the address already answers with another name, or may find
// no reverse zone to put anything in, and the last two are not errors. They are
// decisions for a person, so they travel as data (docs/decisions/ D3 and D6).
func (s *Server) CreateRecord(
	ctx context.Context, req gen.CreateRecordRequestObject,
) (gen.CreateRecordResponseObject, error) {
	want, err := ifMatch(req.Params.IfMatch)
	if err != nil {
		return nil, err
	}
	z, err := s.zoneByID(ctx, zone.ZoneID(req.ZoneId))
	if err != nil {
		return nil, err
	}

	rec, err := recordFrom(z, *req.Body)
	if err != nil {
		return nil, err
	}

	meta := s.meta(ctx, "")
	res, err := s.applier.Apply(ctx, apply.Command{
		ExpectedSerial: want,
		ZoneID:         z.ID,
		Ops:            []apply.RecordOp{{Action: apply.ActionAdd, Record: &rec}},
		Kind:           journal.KindEdit,
		Source:         meta.Source,
		Actor:          meta.Actor,
		Comment:        added(z, rec),
	})
	if err != nil {
		return nil, err
	}
	s.tellSecondaries(res)

	written, err := s.recordWritten(ctx, rec.ID, res)
	if err != nil {
		return nil, err
	}
	return gen.CreateRecord201JSONResponse{
		Body: written,
		Headers: gen.CreateRecord201ResponseHeaders{
			Location: ptr(basePath + "/records/" + string(rec.ID)),
			ETag:     etagAfter(res, want),
		},
	}, nil
}

// UpdateRecord changes a record, keeping its identity.
func (s *Server) UpdateRecord(
	ctx context.Context, req gen.UpdateRecordRequestObject,
) (gen.UpdateRecordResponseObject, error) {
	want, err := ifMatch(req.Params.IfMatch)
	if err != nil {
		return nil, err
	}
	rid := zone.RecordID(req.RecordId)

	// What the client does not name stays as it is by then, as in [Server.UpdateZone].
	var res *apply.Result
	if aerr := s.applier.Alone(ctx, func(ctx context.Context) error {
		before, uerr := s.recordByID(ctx, rid)
		if uerr != nil {
			return uerr
		}
		z, uerr := s.zoneByID(ctx, before.ZoneID)
		if uerr != nil {
			return uerr
		}
		after, uerr := patchRecord(z, before, *req.Body)
		if uerr != nil {
			return uerr
		}
		meta := s.meta(ctx, "")
		res, uerr = s.applier.Apply(ctx, apply.Command{
			ExpectedSerial: want,
			ZoneID:         z.ID,
			Ops:            []apply.RecordOp{{Action: apply.ActionUpdate, RecordID: rid, Record: &after}},
			Kind:           journal.KindEdit,
			Source:         meta.Source,
			Actor:          meta.Actor,
			Comment:        changed(z, *before, after),
		})
		return uerr
	}); aerr != nil {
		return nil, aerr
	}
	s.tellSecondaries(res)

	written, err := s.recordWritten(ctx, rid, res)
	if err != nil {
		return nil, err
	}
	return gen.UpdateRecord200JSONResponse{
		Body:    written,
		Headers: gen.UpdateRecord200ResponseHeaders{ETag: etagAfter(res, want)},
	}, nil
}

// DetachRecord turns a generated record into an authored one.
//
// This is the way out of "a generated record cannot be edited" (D4). A record
// that is already authored comes back unchanged rather than as an error, which
// makes calling this twice harmless.
func (s *Server) DetachRecord(
	ctx context.Context, req gen.DetachRecordRequestObject,
) (gen.DetachRecordResponseObject, error) {
	want, err := ifMatch(req.Params.IfMatch)
	if err != nil {
		return nil, err
	}
	rec, err := s.recordByID(ctx, zone.RecordID(req.RecordId))
	if err != nil {
		return nil, err
	}
	z, err := s.zoneByID(ctx, rec.ZoneID)
	if err != nil {
		return nil, err
	}

	meta := s.meta(ctx, "")
	res, err := s.applier.Apply(ctx, apply.Command{
		ExpectedSerial: want,
		ZoneID:         rec.ZoneID,
		Ops:            []apply.RecordOp{{Action: apply.ActionDetach, RecordID: rec.ID}},
		Kind:           journal.KindEdit,
		Source:         meta.Source,
		Actor:          meta.Actor,
		Comment:        "detach " + told(z, *rec),
	})
	if err != nil {
		return nil, err
	}
	s.tellSecondaries(res)

	written, err := s.recordWritten(ctx, rec.ID, res)
	if err != nil {
		return nil, err
	}
	return gen.DetachRecord200JSONResponse{
		Body:    written,
		Headers: gen.DetachRecord200ResponseHeaders{ETag: etagAfter(res, want)},
	}, nil
}

// MakeRecordCanonical hands the reverse entry for an address to this record.
//
// It is the answer to a conflict that D3 asked for and D33 put here: the check
// says which name an address reverses to, and this is how somebody changes it.
func (s *Server) MakeRecordCanonical(
	ctx context.Context, req gen.MakeRecordCanonicalRequestObject,
) (gen.MakeRecordCanonicalResponseObject, error) {
	want, err := ifMatch(req.Params.IfMatch)
	if err != nil {
		return nil, err
	}
	rec, err := s.recordByID(ctx, zone.RecordID(req.RecordId))
	if err != nil {
		return nil, err
	}
	z, err := s.zoneByID(ctx, rec.ZoneID)
	if err != nil {
		return nil, err
	}

	meta := s.meta(ctx, "")
	res, err := s.applier.Apply(ctx, apply.Command{
		ExpectedSerial: want,
		ZoneID:         rec.ZoneID,
		Ops:            []apply.RecordOp{{Action: apply.ActionMakeCanonical, RecordID: rec.ID}},
		Kind:           journal.KindEdit,
		Source:         meta.Source,
		Actor:          meta.Actor,
		Comment:        fmt.Sprintf("make %s the name %s reverses to", owner(z, rec.Name), rec.RData),
	})
	if err != nil {
		return nil, err
	}
	s.tellSecondaries(res)

	written, err := s.recordWritten(ctx, rec.ID, res)
	if err != nil {
		return nil, err
	}
	return gen.MakeRecordCanonical200JSONResponse{
		Body:    written,
		Headers: gen.MakeRecordCanonical200ResponseHeaders{ETag: etagAfter(res, want)},
	}, nil
}

// DeleteRecord removes a record, and whatever was generated from it.
func (s *Server) DeleteRecord(
	ctx context.Context, req gen.DeleteRecordRequestObject,
) (gen.DeleteRecordResponseObject, error) {
	want, err := ifMatch(req.Params.IfMatch)
	if err != nil {
		return nil, err
	}
	rec, err := s.recordByID(ctx, zone.RecordID(req.RecordId))
	if err != nil {
		return nil, err
	}
	z, err := s.zoneByID(ctx, rec.ZoneID)
	if err != nil {
		return nil, err
	}

	meta := s.meta(ctx, "")
	res, err := s.applier.Apply(ctx, apply.Command{
		ExpectedSerial: want,
		ZoneID:         rec.ZoneID,
		Ops:            []apply.RecordOp{{Action: apply.ActionDelete, RecordID: rec.ID}},
		Kind:           journal.KindEdit,
		Source:         meta.Source,
		Actor:          meta.Actor,
		Comment:        "delete " + told(z, *rec),
	})
	if err != nil {
		return nil, err
	}
	s.tellSecondaries(res)

	return gen.DeleteRecord200JSONResponse{
		Body:    gen.RecordDeleted{Record: recordToAPI(rec), Removed: removedBy(res)},
		Headers: gen.DeleteRecord200ResponseHeaders{ETag: etagAfter(res, want)},
	}, nil
}

// recordByID reads one record.
func (s *Server) recordByID(ctx context.Context, rid zone.RecordID) (*zone.Record, error) {
	var rec *zone.Record
	err := s.store.View(ctx, func(r store.Reader) error {
		var verr error
		rec, verr = r.RecordByID(ctx, rid)
		return verr
	})
	return rec, err
}

// recordWritten renders a record as it now stands, together with what writing
// it caused.
func (s *Server) recordWritten(
	ctx context.Context, rid zone.RecordID, res *apply.Result,
) (gen.RecordWritten, error) {
	ctx = context.WithoutCancel(ctx) // it is written, whatever is left of the request's time
	stored, err := s.recordByID(ctx, rid)
	if err != nil {
		return gen.RecordWritten{}, err
	}
	return gen.RecordWritten{
		Record:       recordToAPI(stored),
		Conflicts:    conflictsToAPI(res.Conflicts),
		MissingZones: missingZonesToAPI(res.MissingZones),
		Generated:    s.generatedBy(ctx, rid),
		Removed:      removedBy(res),
	}, nil
}

// removedBy lists what the automation took away in the other zones a write
// reached, such as the PTR of an address that moved or went.
func removedBy(res *apply.Result) *[]gen.RemovedRecord {
	var out []gen.RemovedRecord
	for _, c := range res.Elsewhere() {
		for i := range c.Events {
			e := &c.Events[i]
			if e.Op != journal.OpDel {
				continue
			}
			out = append(out, gen.RemovedRecord{
				ZoneName: c.ZoneName.String(), Name: e.Name.String(), Type: e.Type.String(),
				Ttl: int64(e.TTL), Data: e.RData.String(),
			})
		}
	}
	if len(out) == 0 {
		return nil
	}
	return &out
}

// generatedBy returns what the automation wrote because of a record, so that
// the response shows the PTR the client did not ask for but did cause.
func (s *Server) generatedBy(ctx context.Context, rid zone.RecordID) *[]gen.Record {
	var recs []*zone.Record
	if err := s.store.View(ctx, func(r store.Reader) error {
		var verr error
		recs, verr = r.ManagedBy(ctx, rid)
		return verr
	}); err != nil || len(recs) == 0 {
		// A response that cannot list what it generated is still a correct
		// response about what it was asked to do; the record is written either
		// way and the listing will show it.
		s.report(err)
		return nil
	}
	return ptr(recordsToAPI(recs))
}

// recordFrom builds a record from what the client sent, filling in what the
// zone decides: the class nothing else answers in, and the zone's own default
// TTL for a record that came without one.
func recordFrom(z *zone.Zone, in gen.CreateRecord) (zone.Record, error) {
	name, err := parseName("the owner name", in.Name)
	if err != nil {
		return zone.Record{}, err
	}
	if !z.Contains(name) {
		return zone.Record{}, outsideZone(z, name)
	}

	typ, err := zone.ParseRRType(in.Type)
	if err != nil {
		return zone.Record{}, notAType(in.Type)
	}

	class := zone.ClassIN
	if in.Class != nil {
		class, err = zone.ParseClass(*in.Class)
		if err != nil {
			return zone.Record{}, badRequest("%q is not a class: %v", *in.Class, err)
		}
	}

	ttl := z.DefaultTTL
	if in.Ttl != nil {
		if ttl, err = ttlFrom("the TTL", *in.Ttl); err != nil {
			return zone.Record{}, err
		}
	}

	rec, err := zone.NewRecord(z.ID, name, class, typ, ttl, in.Data)
	if err != nil {
		return zone.Record{}, err
	}
	rec.Comment = deref(in.Comment, "")
	return rec, nil
}

// patchRecord applies what the client sent onto the record as it stands.
func patchRecord(z *zone.Zone, before *zone.Record, in gen.UpdateRecord) (zone.Record, error) {
	name := before.Name
	if in.Name != nil {
		n, err := parseName("the owner name", *in.Name)
		if err != nil {
			return zone.Record{}, err
		}
		if !z.Contains(n) {
			return zone.Record{}, outsideZone(z, n)
		}
		name = n
	}

	typ := before.Type
	if in.Type != nil {
		t, err := zone.ParseRRType(*in.Type)
		if err != nil {
			return zone.Record{}, notAType(*in.Type)
		}
		typ = t
	}

	ttl := before.TTL
	if in.Ttl != nil {
		t, err := ttlFrom("the TTL", *in.Ttl)
		if err != nil {
			return zone.Record{}, err
		}
		ttl = t
	}

	after, err := zone.NewRecord(z.ID, name, before.Class, typ, ttl, deref(in.Data, before.RData.String()))
	if err != nil {
		return zone.Record{}, err
	}
	after.ID = before.ID
	after.Comment = deref(in.Comment, before.Comment)
	after.Disabled = deref(in.Disabled, before.Disabled)
	return after, nil
}

// ReplaceRRsets makes the named RRsets exactly what the client sent.
func (s *Server) ReplaceRRsets(
	ctx context.Context, req gen.ReplaceRRsetsRequestObject,
) (gen.ReplaceRRsetsResponseObject, error) {
	want, err := ifMatch(req.Params.IfMatch)
	if err != nil {
		return nil, err
	}
	z, err := s.zoneByID(ctx, zone.ZoneID(req.ZoneId))
	if err != nil {
		return nil, err
	}
	if len(req.Body.Rrsets) == 0 {
		return nil, badRequest("no RRsets were given, so there is nothing to replace")
	}

	ops := make([]apply.RecordOp, 0, len(req.Body.Rrsets))
	keys := make([]zone.RRsetKey, 0, len(req.Body.Rrsets))
	for i := range req.Body.Rrsets {
		op, oerr := rrsetOp(z, req.Body.Rrsets[i])
		if oerr != nil {
			return nil, fmt.Errorf("rrsets[%d]: %w", i, oerr)
		}
		if first := slices.Index(keys, op.Key); first >= 0 {
			return nil, badRequest("rrsets[%d] and rrsets[%d] are both the %s records of %s; give a set once, with all its records",
				first, i, op.Key.Type, op.Key.Name)
		}
		ops = append(ops, op)
		keys = append(keys, op.Key)
	}

	meta := s.meta(ctx, "")
	res, err := s.applier.Apply(ctx, apply.Command{
		ExpectedSerial: want,
		ZoneID:         z.ID,
		Ops:            ops,
		Kind:           journal.KindEdit,
		Source:         meta.Source,
		Actor:          meta.Actor,
		Comment:        deref(req.Body.Comment, "replace RRsets"),
	})
	if err != nil {
		return nil, err
	}
	s.tellSecondaries(res)

	ctx = context.WithoutCancel(ctx) // it is written, whatever is left of the request's time
	records, err := s.readRRsets(ctx, z.ID, keys)
	if err != nil {
		return nil, err
	}
	return gen.ReplaceRRsets200JSONResponse{
		Body: gen.RRsetsWritten{
			Records:      recordsToAPI(records),
			Generated:    s.generatedByAll(ctx, records),
			Conflicts:    conflictsToAPI(res.Conflicts),
			MissingZones: missingZonesToAPI(res.MissingZones),
		},
		Headers: gen.ReplaceRRsets200ResponseHeaders{ETag: etagAfter(res, want)},
	}, nil
}

// rrsetOp turns one submitted RRset into the operation that makes it so.
//
// The TTL is read once for the set rather than once per member, because RFC
// 2181 §5.2 requires the members to share one and a field that can be set
// inconsistently is one that will be.
func rrsetOp(z *zone.Zone, in gen.RRset) (apply.RecordOp, error) {
	name, err := parseName("the owner name", in.Name)
	if err != nil {
		return apply.RecordOp{}, err
	}
	if !z.Contains(name) {
		return apply.RecordOp{}, outsideZone(z, name)
	}

	typ, err := zone.ParseRRType(in.Type)
	if err != nil {
		return apply.RecordOp{}, notAType(in.Type)
	}

	class := zone.ClassIN
	if in.Class != nil {
		if class, err = zone.ParseClass(*in.Class); err != nil {
			return apply.RecordOp{}, badRequest("%q is not a class: %v", *in.Class, err)
		}
	}

	ttl := z.DefaultTTL
	if in.Ttl != nil {
		if ttl, err = ttlFrom("the TTL", *in.Ttl); err != nil {
			return apply.RecordOp{}, err
		}
	}

	// An empty list takes the set away, so one that is not there must not read as
	// empty: a misspelled field is enough for that.
	if in.Records == nil {
		return apply.RecordOp{}, badRequest("records is missing; an empty list is what removes %s %s", name, typ)
	}
	recs := make([]zone.Record, 0, len(in.Records))
	for i, m := range in.Records {
		rec, rerr := zone.NewRecord(z.ID, name, class, typ, ttl, m.Data)
		if rerr != nil {
			return apply.RecordOp{}, fmt.Errorf("records[%d]: %w", i, rerr)
		}
		rec.Comment = deref(m.Comment, "")
		rec.Disabled = deref(m.Disabled, false)
		recs = append(recs, rec)
	}

	return apply.RecordOp{
		Action:  apply.ActionReplaceRRset,
		Key:     zone.RRsetKey{Name: name, Class: class, Type: typ},
		Records: recs,
	}, nil
}

// readRRsets reads the named sets back, in the order they were given.
func (s *Server) readRRsets(
	ctx context.Context, zid zone.ZoneID, keys []zone.RRsetKey,
) ([]*zone.Record, error) {
	var out []*zone.Record
	err := s.store.View(ctx, func(r store.Reader) error {
		out = out[:0]
		for _, k := range keys {
			// Followed to the end rather than read as one page: an RRset is
			// not bounded by the page size, and answering with the first
			// hundred members of a set that has more would be reporting a set
			// the zone does not hold.
			f := store.RecordFilter{
				ZoneID: zid,
				Name:   k.Name,
				Types:  []zone.RRType{k.Type},
				Paging: store.Paging{Limit: store.MaxLimit},
			}
			for {
				page, perr := r.ListRecords(ctx, f)
				if perr != nil {
					return perr
				}
				for _, rec := range page.Items {
					// The filter selects by name and type; the class is
					// narrowed here, as it is in the write path.
					if rec.Class == k.Class {
						out = append(out, rec)
					}
				}
				if page.NextCursor == "" {
					break
				}
				f.Cursor = page.NextCursor
			}
		}
		return nil
	})
	return out, err
}

// generatedByAll returns what the automation wrote because of these records.
func (s *Server) generatedByAll(ctx context.Context, recs []*zone.Record) *[]gen.Record {
	var out []gen.Record
	for _, rec := range recs {
		if g := s.generatedBy(ctx, rec.ID); g != nil {
			out = append(out, *g...)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return &out
}

// notAType refuses a type that does not parse, ending with the one it was
// probably meant to be.
func notAType(s string) *apiError {
	return badRequest("%q is not a record type%s", s, suggest.DidYouMean(s, zone.TypeNames()))
}

// The comments below are what a commit says it did when a person did not say
// it in their own words. A history lists commits without their changes, so
// the comment is the one line that can tell "which record, and what about it"
// without opening each one.

// owner writes a name the way a zonefile for z would: relative to the apex,
// and the apex itself as @.
func owner(z *zone.Zone, n zone.Name) string {
	full, apex := n.String(), z.Name.String()
	if full == apex {
		return "@"
	}
	if rest, ok := strings.CutSuffix(full, "."+apex); ok {
		return rest
	}
	return full
}

// shortData is a record's data, cut where it would crowd out the rest of a
// line: a long TXT is still recognisable by its first forty characters.
func shortData(r zone.Record) string {
	const most = 40
	data := []rune(r.RData.String())
	if len(data) <= most {
		return string(data)
	}
	return string(data[:most-1]) + "…"
}

// told names one record: where it is, its type and its data.
func told(z *zone.Zone, r zone.Record) string {
	return owner(z, r.Name) + " " + r.Type.String() + " " + shortData(r)
}

// added is the comment for a record written, with the person's own comment on
// the record after it when there is one.
func added(z *zone.Zone, r zone.Record) string {
	if r.Comment != "" {
		return "add " + told(z, r) + ": " + r.Comment
	}
	return "add " + told(z, r)
}

// changed says what an update did to a record, as far as one line can.
func changed(z *zone.Zone, before, after zone.Record) string {
	sameName := before.Name.Equal(after.Name) && before.Type == after.Type
	sameData := sameName && before.RData.String() == after.RData.String()
	switch {
	case sameData && before.Disabled != after.Disabled && after.Disabled:
		return "disable " + told(z, after)
	case sameData && before.Disabled != after.Disabled:
		return "enable " + told(z, after)
	case sameData && before.TTL != after.TTL:
		return fmt.Sprintf("change %s TTL %s → %s", told(z, before), before.TTL, after.TTL)
	case sameData:
		return "change " + told(z, before)
	case sameName:
		return fmt.Sprintf("change %s → %s", told(z, before), shortData(after))
	}
	return fmt.Sprintf("change %s → %s", told(z, before), told(z, after))
}
