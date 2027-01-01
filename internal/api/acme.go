package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/certs"
	"github.com/wegweiserzone/wegweiser/internal/store"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// challengeTTL is the TTL of a DNS-01 challenge record (D55). It is short, so
// that a resolver does not hold one order's value into the next.
const challengeTTL = 60

// How long Present waits for the secondaries to hold the challenge record, and
// how often it looks. A CA may ask any of the zone's name servers (D55).
const (
	settleEvery = 2 * time.Second
	settleFor   = 2 * time.Minute
)

// UseACME orders the certificate through ACME from now on. Every name has to
// lie in a zone this server holds, because the challenge is answered from
// there (D55).
func (s *Server) UseACME(ctx context.Context, req gen.UseACMERequestObject) (gen.UseACMEResponseObject, error) {
	if err := s.certificateAccess(ctx, "ordering a certificate through ACME"); err != nil {
		return nil, err
	}
	b := req.Body
	for _, n := range b.Names {
		// An IP address is refused by the manager, with a reason of its own.
		if net.ParseIP(n) != nil {
			continue
		}
		name, err := zone.ParseName(challengeLabel + "." + strings.TrimPrefix(n, "*."))
		if err != nil {
			return nil, fmt.Errorf("%w: %q is not a DNS name", zone.ErrInvalid, n)
		}
		z, err := s.zoneHolding(ctx, name)
		if err != nil {
			return nil, err
		}
		if z == nil {
			return nil, fmt.Errorf("%w: no zone on this server holds %s, so its ACME challenge cannot be answered from here",
				zone.ErrInvalid, n)
		}
		if z.Disabled {
			return nil, fmt.Errorf("%w: the zone %s is switched off, so nothing would answer the ACME challenge for %s",
				zone.ErrInvalid, z.Name, n)
		}
	}
	cfg := certs.ACMEConfig{Directory: b.Directory, Names: b.Names}
	cfg.Email = deref(b.Email, "")
	cfg.EABKeyID = deref(b.EabKeyId, "")
	if k := deref(b.EabKey, ""); k != "" {
		// CAs hand the key out as base64url, some of them padded.
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(k, "="))
		if err != nil {
			return nil, fmt.Errorf("%w: the external account binding key is not base64url", zone.ErrInvalid)
		}
		cfg.EABKey = raw
	}
	if err := s.certs.UseACME(ctx, cfg); err != nil {
		return nil, err
	}
	return gen.UseACME202JSONResponse(s.certificateState(s.certs.Current())), nil
}

// challengeLabel is the label a DNS-01 challenge record sits under (RFC 8555,
// section 8.4).
const challengeLabel = "_acme-challenge"

// zoneHolding is the zone name lies in: the nearest enclosing apex this server
// holds, and nil when there is none.
func (s *Server) zoneHolding(ctx context.Context, name zone.Name) (*zone.Zone, error) {
	for n, ok := name, true; ok; n, ok = n.Parent() {
		z, err := s.store.ZoneByName(ctx, n)
		if err == nil {
			return z, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	return nil, nil
}

// challenges answers DNS-01 challenges by writing the record through this
// server's own routes, so that forwarding to the leader, NOTIFY and the
// journal treat it as any other write (D55).
//
// Each challenge is a record of its own, not the RRset: members ordering the
// same name, such as one wildcard on every member, would otherwise overwrite
// each other's values. The CA accepts any value the name holds.
type challenges struct {
	s *Server
	// api is the API's router, with the presenter as its caller.
	api   http.Handler
	now   func() time.Time
	after func(time.Duration) <-chan time.Time
	// mark is the comment on this member's challenge records, which tells
	// them from another member's.
	mark string

	mu sync.Mutex
	// ids are the records Present wrote, by name, for CleanUp to remove.
	ids map[string][]string
}

// ACMEPresenter is what answers the challenges of the certificate manager's
// ACME orders.
func (s *Server) ACMEPresenter() certs.Presenter {
	who := "acme"
	if s.cluster != nil {
		who, _ = s.cluster.Member()
	} else if host, err := os.Hostname(); err == nil && host != "" {
		who = host
	}
	return &challenges{
		s:     s,
		api:   s.apiHandler(asSystem("acme on "+who), s.forwarding),
		now:   s.now,
		after: time.After,
		mark:  "ACME challenge of " + who,
	}
}

// asSystem authenticates every request as name, with the write scope. It is
// for the server's own requests, which no credential arrives with.
func asSystem(name string) func(http.Handler) http.Handler {
	sub := &subject{name: name, scopes: []Scope{ScopeWrite}, system: true}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), subjectKey{}, sub)))
		})
	}
}

// Present writes the challenge record and waits for the zone's secondaries to
// hold it. What this member left at the name before, from an order that was
// interrupted, is taken away first; another member's records stay.
func (c *challenges) Present(ctx context.Context, name, value string) error {
	z, err := c.zoneOf(ctx, name)
	if err != nil {
		return err
	}

	var held gen.RecordPage
	q := url.Values{"name": {name}, "type": {"TXT"}}
	// shortcut: only the first page is read, which holds 100 records; a name
	// with more challenge records than that is not a case worth paging for.
	if _, err := c.call(ctx, http.MethodGet, "/zones/"+url.PathEscape(string(z.ID))+"/records?"+q.Encode(), nil, &held); err != nil {
		return err
	}
	for i := range held.Items {
		r := &held.Items[i]
		if r.Comment == nil || *r.Comment != c.mark {
			continue
		}
		if code, err := c.call(ctx, http.MethodDelete, "/records/"+url.PathEscape(r.Id), nil, nil); err != nil && code != http.StatusNotFound {
			return err
		}
	}

	ttl := int64(challengeTTL)
	var written gen.RecordWritten
	if _, err := c.call(ctx, http.MethodPost, "/zones/"+url.PathEscape(string(z.ID))+"/records", gen.CreateRecord{
		Name: name, Type: "TXT", Ttl: &ttl, Data: strconv.Quote(value), Comment: &c.mark,
	}, &written); err != nil {
		return err
	}
	c.mu.Lock()
	if c.ids == nil {
		c.ids = map[string][]string{}
	}
	c.ids[name] = append(c.ids[name], written.Record.Id)
	c.mu.Unlock()

	return c.settle(ctx, z.Name, zone.RecordID(written.Record.Id))
}

// CleanUp takes away the challenge records Present wrote at name. They are
// known by identifier rather than looked up, because on a member that does not
// lead the write may not have arrived here yet.
func (c *challenges) CleanUp(ctx context.Context, name string) error {
	c.mu.Lock()
	ids := c.ids[name]
	delete(c.ids, name)
	c.mu.Unlock()

	var errs []error
	for _, id := range ids {
		// Gone already: a later Present at the same name took it away.
		if code, err := c.call(ctx, http.MethodDelete, "/records/"+url.PathEscape(id), nil, nil); err != nil && code != http.StatusNotFound {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// zoneOf is the zone a challenge record belongs in.
func (c *challenges) zoneOf(ctx context.Context, name string) (*zone.Zone, error) {
	n, err := zone.ParseName(name)
	if err != nil {
		return nil, fmt.Errorf("the challenge name %q: %w", name, err)
	}
	z, err := c.s.zoneHolding(ctx, n)
	if err == nil && z == nil {
		err = fmt.Errorf("no zone on this server holds %s", name)
	}
	return z, err
}

// call sends a request through the API as the presenter, with in as its JSON
// body when it is not nil, and decodes a successful answer into out when that
// is not nil. Any other answer is an error; its status comes back either way.
func (c *challenges) call(ctx context.Context, method, path string, in, out any) (int, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, basePath+path, body)
	if err != nil {
		return 0, err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	c.api.ServeHTTP(rec, req)
	if rec.Code >= 200 && rec.Code < 300 {
		if out == nil {
			return rec.Code, nil
		}
		return rec.Code, json.Unmarshal(rec.Body.Bytes(), out)
	}
	var p gen.Problem
	if json.Unmarshal(rec.Body.Bytes(), &p) != nil || p.Detail == nil {
		return rec.Code, fmt.Errorf("%s %s was answered %d: %s", method, path, rec.Code, strings.TrimSpace(rec.Body.String()))
	}
	return rec.Code, fmt.Errorf("%s %s was answered %d: %s", method, path, rec.Code, *p.Detail)
}

// settle waits until every secondary of the zone holds the challenge record
// rid, at most settleFor. One that does not is reported and not waited for: the
// CA may ask this server, and an order that fails is tried again.
func (c *challenges) settle(ctx context.Context, apex zone.Name, rid zone.RecordID) error {
	if c.s.secondaries == nil {
		return nil
	}
	until := c.now().Add(settleFor)
	for {
		done, err := c.inStep(ctx, apex, rid)
		if err != nil || done {
			return err
		}
		if !c.now().Before(until) {
			c.s.report(fmt.Errorf("acme: the secondaries of %s did not catch up with the challenge record within %s",
				apex, settleFor))
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.after(settleEvery):
		}
	}
}

// inStep says whether this member holds the challenge record rid and every
// secondary of the zone is in step at the serial it has here. On a member that
// does not lead, the write arrives through the log a moment after the leader
// took it, and other writes to the zone may arrive first: a serial that has
// merely moved says nothing, the record being here does. Read together, the
// serial beside it includes it.
func (c *challenges) inStep(ctx context.Context, apex zone.Name, rid zone.RecordID) (bool, error) {
	// Through the API, because in a cluster it is the leader that knows.
	var all []gen.SecondaryStanding
	code, err := c.call(ctx, http.MethodGet, "/secondary-status", nil, &all)
	if code == http.StatusServiceUnavailable {
		return false, nil // nobody leads at the moment
	}
	if err != nil {
		return false, err
	}
	theirs := slices.DeleteFunc(all, func(st gen.SecondaryStanding) bool { return st.Zone != apex.String() })
	if len(theirs) == 0 {
		return true, nil
	}
	var (
		held bool
		now  zone.Serial
	)
	err = c.s.store.View(ctx, func(r store.Reader) error {
		_, rerr := r.RecordByID(ctx, rid)
		if errors.Is(rerr, store.ErrNotFound) {
			return nil
		}
		if rerr != nil {
			return rerr
		}
		z, zerr := r.ZoneByName(ctx, apex)
		if zerr != nil {
			return zerr
		}
		held, now = true, z.SOA.Serial
		return nil
	})
	if err != nil || !held {
		return false, err
	}
	for _, st := range theirs {
		if st.State != gen.SecondaryStandingStateInStep || st.Serial == nil ||
			now.After(zone.NewSerial(uint32(*st.Serial))) { //nolint:gosec // a serial has 32 bits
			return false, nil
		}
	}
	return true, nil
}
