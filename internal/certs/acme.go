package certs

import (
	"context"
	"crypto"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/url"
	"slices"
	"time"

	"golang.org/x/crypto/acme"
)

// The ACME schedule (D55): a check every hour, a failed attempt again an hour
// later.
const (
	checkEvery = time.Hour
	retryAfter = time.Hour
	// orderTimeout bounds one attempt, so a CA that stops answering does not
	// stop the checks. Present alone may wait two minutes per name.
	orderTimeout = 30 * time.Minute
	// settleTimeout bounds what still runs when a shutdown cancelled the
	// attempt: taking the records away and storing a certificate already
	// issued, one after the other. Both take a write, which is quick or does
	// not happen at all, and together they fit well inside the 30 s the
	// systemd unit gives a stop.
	settleTimeout = 10 * time.Second
)

// accountDoesNotExist is the problem a CA answers for an account it does not
// know (RFC 8555, section 6.7).
const accountDoesNotExist = "urn:ietf:params:acme:error:accountDoesNotExist"

// directoryPresets are the names UseACME accepts in place of a directory URL.
var directoryPresets = map[string]string{
	"letsencrypt":         "https://acme-v02.api.letsencrypt.org/directory",
	"letsencrypt-staging": "https://acme-staging-v02.api.letsencrypt.org/directory",
}

// Presenter puts the DNS-01 challenge record into the zone and takes it away
// (D55). name is absolute, "_acme-challenge.<name>.". Present takes away what
// this server left at the name before, so a record left by an interrupted
// order goes at the next one; another server's records stay.
type Presenter interface {
	Present(ctx context.Context, name, value string) error
	CleanUp(ctx context.Context, name string) error
}

// ACMEConfig is how certificates are ordered through ACME.
type ACMEConfig struct {
	// Directory is a directory URL, or "letsencrypt" or "letsencrypt-staging".
	Directory string
	// Email is the account's contact address; it may be empty.
	Email string
	// Names are the DNS names of the certificate, a wildcard allowed.
	Names []string
	// EABKeyID and EABKey are the external account binding, both or neither.
	// EABKey is the raw HMAC key: a caller decodes the base64url text a CA
	// hands out.
	EABKeyID string
	EABKey   []byte
}

// acmeState is the ACME configuration, the account and the last attempt. It
// is never changed in place: a change stores a new one, so the state last
// persisted stays as it was until the new one is.
type acmeState struct {
	Directory  string   `json:"directory"`
	Email      string   `json:"email,omitempty"`
	Names      []string `json:"names,omitempty"`
	EABKeyID   string   `json:"eabKeyId,omitempty"`
	EABKey     []byte   `json:"eabKey,omitempty"`
	AccountKey []byte   `json:"accountKey"`
	// AccountURL is empty until the account is registered with Directory.
	AccountURL  string    `json:"accountUrl,omitempty"`
	LastAttempt time.Time `json:"lastAttempt,omitzero"`
	LastError   string    `json:"lastError,omitempty"`
	// NextAttempt is set when an order is due regardless of the certificate:
	// after a new configuration, and an hour after a failure.
	NextAttempt time.Time `json:"nextAttempt,omitzero"`
}

// on says whether certificates are ordered through ACME.
func (a *acmeState) on() bool { return a != nil && len(a.Names) > 0 }

// off is a without its configuration. The account stays, so that using ACME
// again with the same directory does not register a new one.
func (a *acmeState) off() *acmeState {
	if a == nil {
		return nil
	}
	return &acmeState{Directory: a.Directory, AccountKey: a.AccountKey, AccountURL: a.AccountURL}
}

// ca is the part of [acme.Client] an order uses.
type ca interface {
	Register(ctx context.Context, acct *acme.Account, prompt func(tosURL string) bool) (*acme.Account, error)
	GetReg(ctx context.Context, url string) (*acme.Account, error)
	AuthorizeOrder(ctx context.Context, id []acme.AuthzID, opt ...acme.OrderOption) (*acme.Order, error)
	GetAuthorization(ctx context.Context, url string) (*acme.Authorization, error)
	Accept(ctx context.Context, chal *acme.Challenge) (*acme.Challenge, error)
	WaitAuthorization(ctx context.Context, url string) (*acme.Authorization, error)
	WaitOrder(ctx context.Context, url string) (*acme.Order, error)
	CreateCertFromOrder(ctx context.Context, order *acme.Order, csr []byte, bundle bool) (der [][]byte, certURL string, err error)
	DNS01ChallengeRecord(token string) (string, error)
}

// newACMEClient is the client for a directory, under the account key and, once
// it is known, the account URL.
func newACMEClient(directory string, key crypto.Signer, account string) ca {
	return &acme.Client{Key: key, DirectoryURL: directory, KID: acme.KeyID(account), UserAgent: "wegweiser"}
}

// UseACME orders the certificate through ACME from now on (D55). It checks and
// stores cfg and wakes [Manager.Run], which orders at once; UseACME does not
// wait for the order.
func (m *Manager) UseACME(ctx context.Context, cfg ACMEConfig) error {
	dir, err := directoryURL(cfg.Directory)
	if err != nil {
		return err
	}
	for _, n := range cfg.Names {
		if net.ParseIP(n) != nil {
			return invalid("%q is an IP address; ACME orders DNS names only", n)
		}
	}
	_, names, err := csrTemplate(cfg.Names)
	if err != nil {
		return err
	}
	if cfg.Email != "" {
		if addr, aerr := mail.ParseAddress(cfg.Email); aerr != nil || addr.Address != cfg.Email {
			return invalid("%q is not an email address", cfg.Email)
		}
	}
	if (cfg.EABKeyID == "") != (len(cfg.EABKey) == 0) {
		return invalid("an external account binding needs both its key id and its key")
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	a := acmeState{Directory: dir}
	if old := m.s.ACME; old != nil {
		a.AccountKey = old.AccountKey
		// An account belongs to the CA it was registered with.
		if old.Directory == dir {
			a.AccountURL = old.AccountURL
		}
	}
	if a.AccountKey == nil {
		if a.AccountKey, err = newP256Key(); err != nil {
			return err
		}
	}
	a.Email, a.Names = cfg.Email, names
	a.EABKeyID, a.EABKey = cfg.EABKeyID, slices.Clone(cfg.EABKey)
	a.NextAttempt = m.now().UTC()

	s := m.s
	s.ACME = &a
	if perr := m.persist(ctx, s); perr != nil {
		return perr
	}
	select {
	case m.wake <- struct{}{}:
	default:
	}
	return nil
}

// directoryURL resolves a preset and checks that a directory is an absolute
// https URL.
func directoryURL(s string) (string, error) {
	if u, ok := directoryPresets[s]; ok {
		return u, nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", invalid("the directory %q is neither a preset nor an https URL", s)
	}
	return s, nil
}

// newP256Key makes a P-256 key in its stored form.
func newP256Key() ([]byte, error) {
	key, err := newRequestKey()
	if err != nil {
		return nil, err
	}
	return encodeKey(key)
}

// ACMEStatus describes ACME on this member: the configuration without the
// EAB key, the last attempt and its error, and when the next order is due. ok
// is false when ACME is not in use.
func (m *Manager) ACMEStatus() (cfg ACMEConfig, lastAttempt time.Time, lastErr string, next time.Time, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	a := m.s.ACME
	if !a.on() {
		return ACMEConfig{}, time.Time{}, "", time.Time{}, false
	}
	cfg = ACMEConfig{Directory: a.Directory, Email: a.Email, Names: slices.Clone(a.Names), EABKeyID: a.EABKeyID}
	return cfg, a.LastAttempt, a.LastError, m.nextOrder(), true
}

// nextOrder is when an order is due while ACME is in use: the time set after a
// new configuration or a failure, otherwise two thirds into the lifetime of
// the certificate served (D55). The caller holds m.mu.
func (m *Manager) nextOrder() time.Time {
	if a := m.s.ACME; !a.NextAttempt.IsZero() {
		return a.NextAttempt
	}
	if m.s.Source != SourceACME {
		return time.Time{}
	}
	info := m.info.Load()
	return info.NotBefore.Add(info.NotAfter.Sub(info.NotBefore) * 2 / 3)
}

// Run renews the self-signed certificate when it is due, and orders and
// renews the certificate through ACME, with p answering the challenges, until
// ctx is done. It checks every hour and whenever
// [Manager.UseACME] wakes it. A failed order is recorded for
// [Manager.ACMEStatus]; it and what cannot be recorded, a challenge record
// that stays or a state that cannot be stored, go to report, which may be nil.
func (m *Manager) Run(ctx context.Context, p Presenter, report func(error)) {
	if report == nil {
		report = func(error) {}
	}
	for {
		if err := m.renewSelfSigned(ctx); err != nil {
			report(err)
		}
		m.renew(ctx, p, report)
		select {
		case <-ctx.Done():
			return
		case <-m.wake:
		case <-m.after(checkEvery):
		}
	}
}

// renew orders a certificate if one is due, and records how it went.
func (m *Manager) renew(ctx context.Context, p Presenter, report func(error)) {
	m.mu.Lock()
	a := m.s.ACME
	due := a.on() && !m.now().Before(m.nextOrder())
	m.mu.Unlock()
	if !due {
		return
	}

	at := m.now().UTC()
	pr, account, err := m.order(ctx, p, *a, report)
	if err != nil && ctx.Err() != nil {
		// Shutting down: the next start tries again.
		return
	}
	// A certificate already issued is stored even during a shutdown, so the
	// next start does not order it again against the CA's rate limits.
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()

	m.mu.Lock()
	defer m.mu.Unlock()

	// Configuration changed while ordering: this result is not for it.
	cur := m.s.ACME
	if !cur.on() || cur.Directory != a.Directory || !slices.Equal(cur.Names, a.Names) {
		return
	}
	next := *cur
	next.AccountURL, next.LastAttempt = account, at
	s := m.s
	s.ACME = &next
	if err == nil {
		next.LastError, next.NextAttempt = "", time.Time{}
		ok := s
		ok.Active, ok.Source = &pr, SourceACME
		if _, err = m.commit(sctx, ok); err == nil {
			return
		}
	}
	next.LastError, next.NextAttempt = err.Error(), at.Add(retryAfter)
	report(fmt.Errorf("certs: ACME order for %s: %w", a.Names[0], err))
	// A store that cannot write keeps the state as it was, and the next
	// check tries again.
	if perr := m.persist(sctx, s); perr != nil {
		report(perr)
	}
}

// order runs one ACME order for a and returns the certificate with its key,
// and the account URL, which is known once the account is registered even
// when the order fails. An account the CA no longer knows comes back empty,
// so that the next attempt registers the key again.
func (m *Manager) order(ctx context.Context, p Presenter, a acmeState, report func(error)) (_ pair, account string, err error) {
	ctx, cancel := context.WithTimeout(ctx, orderTimeout)
	defer cancel()
	defer func() {
		var ae *acme.Error
		if errors.As(err, &ae) && ae.ProblemType == accountDoesNotExist {
			account = ""
		}
	}()

	account = a.AccountURL
	key, err := parseKey(a.AccountKey)
	if err != nil {
		return pair{}, account, err
	}
	c := m.newCA(a.Directory, key, account)

	if account == "" {
		acct := &acme.Account{}
		if a.Email != "" {
			acct.Contact = []string{"mailto:" + a.Email}
		}
		if a.EABKeyID != "" {
			acct.ExternalAccountBinding = &acme.ExternalAccountBinding{KID: a.EABKeyID, Key: a.EABKey}
		}
		got, rerr := c.Register(ctx, acct, acme.AcceptTOS)
		if errors.Is(rerr, acme.ErrAccountAlreadyExists) {
			got, rerr = c.GetReg(ctx, "")
		}
		if rerr != nil {
			return pair{}, "", fmt.Errorf("registering the account failed: %w", rerr)
		}
		account = got.URI
	}

	ids := make([]acme.AuthzID, len(a.Names))
	for i, n := range a.Names {
		ids[i] = acme.AuthzID{Type: "dns", Value: n}
	}
	o, err := c.AuthorizeOrder(ctx, ids)
	if err != nil {
		return pair{}, account, fmt.Errorf("the order was refused: %w", err)
	}

	var presented []string
	defer func() {
		cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
		defer ccancel()
		for _, name := range presented {
			// A record left behind is taken away at the next order.
			if cerr := p.CleanUp(cctx, name); cerr != nil {
				report(fmt.Errorf("certs: removing the challenge record %s: %w", name, cerr))
			}
		}
	}()

	// One authorization at a time: a name and its wildcard share one record
	// name, and Present takes away what this server left there.
	for _, u := range o.AuthzURLs {
		z, gerr := c.GetAuthorization(ctx, u)
		if gerr != nil {
			return pair{}, account, fmt.Errorf("reading an authorization failed: %w", gerr)
		}
		if z.Status == acme.StatusValid {
			continue
		}
		var chal *acme.Challenge
		for _, ch := range z.Challenges {
			if ch.Type == "dns-01" {
				chal = ch
				break
			}
		}
		if chal == nil {
			return pair{}, account, fmt.Errorf("the CA offers no dns-01 challenge for %s", z.Identifier.Value)
		}
		value, verr := c.DNS01ChallengeRecord(chal.Token)
		if verr != nil {
			return pair{}, account, fmt.Errorf("the challenge record for %s cannot be made: %w", z.Identifier.Value, verr)
		}
		name := "_acme-challenge." + z.Identifier.Value + "."
		if !slices.Contains(presented, name) {
			presented = append(presented, name)
		}
		if perr := p.Present(ctx, name, value); perr != nil {
			return pair{}, account, fmt.Errorf("the challenge record %s could not be written: %w", name, perr)
		}
		if _, aerr := c.Accept(ctx, chal); aerr != nil {
			return pair{}, account, fmt.Errorf("the CA did not accept the challenge for %s: %w", z.Identifier.Value, aerr)
		}
		if _, werr := c.WaitAuthorization(ctx, z.URI); werr != nil {
			return pair{}, account, fmt.Errorf("%s was not validated: %w", z.Identifier.Value, werr)
		}
	}

	if _, err = c.WaitOrder(ctx, o.URI); err != nil {
		return pair{}, account, fmt.Errorf("the order did not become ready: %w", err)
	}
	// The pin is on the self-signed key; an ACME certificate gets a new key
	// every order, since its clients verify the chain.
	certKey, csr, _, err := newRequest(a.Names)
	if err != nil {
		return pair{}, account, err
	}
	// The order from AuthorizeOrder carries the order URL, which the library
	// needs to poll a CA that answers a finalize as "processing" (Pebble does).
	der, _, err := c.CreateCertFromOrder(ctx, o, csr, true)
	if err != nil {
		return pair{}, account, fmt.Errorf("the certificate was not issued: %w", err)
	}
	var chain []byte
	for _, d := range der {
		chain = append(chain, pemCert(d)...)
	}
	pr, err := checkChain(chain, certKey, m.now())
	if err != nil {
		return pair{}, account, fmt.Errorf("the CA's certificate cannot be served: %w", err)
	}
	return pr, account, nil
}
