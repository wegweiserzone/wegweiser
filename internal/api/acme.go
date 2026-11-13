package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/certs"
	"github.com/wegweiserzone/wegweiser/internal/dns"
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
// server's own route, so that forwarding to the leader, NOTIFY and the
// journal treat it as any other write (D55).
type challenges struct {
	s *Server
	// api is the API's router, with the presenter as its caller.
	api   http.Handler
	now   func() time.Time
	after func(time.Duration) <-chan time.Time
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
// hold it.
func (c *challenges) Present(ctx context.Context, name, value string) error {
	z, err := c.zoneOf(ctx, name)
	if err != nil {
		return err
	}
	if err := c.replace(ctx, z.ID, name, []gen.RRsetMember{{Data: strconv.Quote(value)}}, "an ACME challenge"); err != nil {
		return err
	}
	return c.settle(ctx, z.Name, z.SOA.Serial)
}

// CleanUp takes the challenge record away.
func (c *challenges) CleanUp(ctx context.Context, name string) error {
	z, err := c.zoneOf(ctx, name)
	if err != nil {
		return err
	}
	return c.replace(ctx, z.ID, name, []gen.RRsetMember{}, "the ACME challenge, answered")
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

// replace sets the TXT RRset at name through PUT /zones/{zoneId}/rrsets.
func (c *challenges) replace(ctx context.Context, zid zone.ZoneID, name string, records []gen.RRsetMember, why string) error {
	ttl := int64(challengeTTL)
	body, err := json.Marshal(gen.ReplaceRRsets{
		Rrsets:  []gen.RRset{{Name: name, Type: "TXT", Ttl: &ttl, Records: records}},
		Comment: &why,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut,
		basePath+"/zones/"+url.PathEscape(string(zid))+"/rrsets", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	c.api.ServeHTTP(rec, req)
	if rec.Code >= 200 && rec.Code < 300 {
		return nil
	}
	var p gen.Problem
	if json.Unmarshal(rec.Body.Bytes(), &p) != nil || p.Detail == nil {
		return fmt.Errorf("writing %s was answered %d: %s", name, rec.Code, strings.TrimSpace(rec.Body.String()))
	}
	return fmt.Errorf("writing %s was answered %d: %s", name, rec.Code, *p.Detail)
}

// settle waits until every secondary of the zone holds a serial past before,
// at most settleFor. One that does not is reported and not waited for: the
// CA may ask this server, and an order that fails is tried again.
func (c *challenges) settle(ctx context.Context, apex zone.Name, before zone.Serial) error {
	if c.s.secondaries == nil {
		return nil
	}
	until := c.now().Add(settleFor)
	for {
		done, err := c.inStep(ctx, apex, before)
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

// inStep says whether every secondary of the zone is in step at the serial it
// has here, and that serial is past before. On a member that does not lead,
// the write arrives here through the log a moment after the leader took it.
func (c *challenges) inStep(ctx context.Context, apex zone.Name, before zone.Serial) (bool, error) {
	var theirs []dns.ProbeStanding
	for _, st := range c.s.secondaries.Standing() {
		if st.Zone.Equal(apex) {
			theirs = append(theirs, st)
		}
	}
	if len(theirs) == 0 {
		return true, nil
	}
	z, err := c.s.store.ZoneByName(ctx, apex)
	if err != nil {
		return false, err
	}
	now := z.SOA.Serial
	if !now.After(before) {
		return false, nil
	}
	for _, st := range theirs {
		if st.Outcome != dns.ProbeInStep || !st.Known || now.After(st.Serial) {
			return false, nil
		}
	}
	return true, nil
}
