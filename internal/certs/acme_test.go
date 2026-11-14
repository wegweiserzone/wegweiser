package certs_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/acme"

	"github.com/wegweiserzone/wegweiser/internal/certs"
	"github.com/wegweiserzone/wegweiser/internal/store"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

const testDirectory = "https://ca.test/directory"

// clock is a settable now for the manager and the fake CA.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

// fakePresenter keeps the challenge records the way a zone would: Present
// replaces what a name holds.
type fakePresenter struct {
	mu       sync.Mutex
	records  map[string]string
	presents [][2]string
	cleanups []string
	// onPresent runs inside Present, on Run's goroutine.
	onPresent func()
}

func (p *fakePresenter) Present(_ context.Context, name, value string) error {
	if p.onPresent != nil {
		p.onPresent()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.records == nil {
		p.records = map[string]string{}
	}
	p.records[name] = value
	p.presents = append(p.presents, [2]string{name, value})
	return nil
}

func (p *fakePresenter) CleanUp(_ context.Context, name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.records, name)
	p.cleanups = append(p.cleanups, name)
	return nil
}

func (p *fakePresenter) record(name string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	v, ok := p.records[name]
	return v, ok
}

func (p *fakePresenter) calls() (presents [][2]string, cleanups []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.presents), slices.Clone(p.cleanups)
}

// fakeCA is an ACME server in memory. It validates a challenge by looking at
// the presenter, and signs the CSR with a throwaway CA so that the served leaf
// is a real certificate.
type fakeCA struct {
	t     *testing.T
	clk   *clock
	p     *fakePresenter
	key   *ecdsa.PrivateKey
	cert  *x509.Certificate
	life  time.Duration
	fails []error // returned by WaitAuthorization, one per call, before it passes
	// orderFails are returned by AuthorizeOrder the same way.
	orderFails []error
	// onIssue runs once a certificate is signed.
	onIssue func()

	mu        sync.Mutex
	accounts  []string // the account URL each client was made with
	registers []*acme.Account
	orders    int
	authz     map[string]*acme.Authorization
	ids       []acme.AuthzID
}

func newFakeCA(t *testing.T, clk *clock, p *fakePresenter) *fakeCA {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "fake ACME CA"},
		NotBefore:             testNow.Add(-time.Hour),
		NotAfter:              testNow.AddDate(5, 0, 0),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	return &fakeCA{t: t, clk: clk, p: p, key: key, cert: cert, life: 90 * 24 * time.Hour}
}

func (f *fakeCA) client(directory string, _ crypto.Signer, account string) certs.CA {
	if directory != testDirectory {
		f.t.Errorf("client for directory %q, want %q", directory, testDirectory)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.accounts = append(f.accounts, account)
	return f
}

const testAccount = "https://ca.test/acct/1"

func (f *fakeCA) Register(_ context.Context, a *acme.Account, prompt func(string) bool) (*acme.Account, error) {
	if !prompt("https://ca.test/tos") {
		return nil, errors.New("terms of service declined")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.registers = append(f.registers, a)
	return &acme.Account{URI: testAccount}, nil
}

func (f *fakeCA) GetReg(context.Context, string) (*acme.Account, error) {
	return &acme.Account{URI: testAccount}, nil
}

func (f *fakeCA) AuthorizeOrder(_ context.Context, ids []acme.AuthzID, _ ...acme.OrderOption) (*acme.Order, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.orderFails) > 0 {
		err := f.orderFails[0]
		f.orderFails = f.orderFails[1:]
		return nil, err
	}
	f.orders++
	f.ids = ids
	f.authz = map[string]*acme.Authorization{}
	o := &acme.Order{URI: "https://ca.test/order", FinalizeURL: "https://ca.test/finalize", Identifiers: ids}
	for i, id := range ids {
		u := fmt.Sprintf("https://ca.test/authz/%d", i)
		f.authz[u] = &acme.Authorization{
			URI:        u,
			Status:     acme.StatusPending,
			Identifier: acme.AuthzID{Type: "dns", Value: strings.TrimPrefix(id.Value, "*.")},
			Wildcard:   strings.HasPrefix(id.Value, "*."),
			Challenges: []*acme.Challenge{
				{Type: "http-01", URI: u + "/http", Token: fmt.Sprintf("http-%d", i)},
				{Type: "dns-01", URI: u + "/dns", Token: fmt.Sprintf("tok-%d-%d", f.orders, i)},
			},
		}
		o.AuthzURLs = append(o.AuthzURLs, u)
	}
	return o, nil
}

func (f *fakeCA) GetAuthorization(_ context.Context, u string) (*acme.Authorization, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	z, ok := f.authz[u]
	if !ok {
		return nil, fmt.Errorf("no authorization %s", u)
	}
	c := *z
	return &c, nil
}

func (f *fakeCA) Accept(_ context.Context, c *acme.Challenge) (*acme.Challenge, error) {
	if c.Type != "dns-01" {
		return nil, fmt.Errorf("accepted a %s challenge", c.Type)
	}
	return c, nil
}

// WaitAuthorization validates as a CA would: the record must hold the value
// for this authorization's token at the time it is asked.
func (f *fakeCA) WaitAuthorization(_ context.Context, u string) (*acme.Authorization, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.fails) > 0 {
		err := f.fails[0]
		f.fails = f.fails[1:]
		return nil, err
	}
	z := f.authz[u]
	name := "_acme-challenge." + z.Identifier.Value + "."
	want := "v-" + z.Challenges[1].Token
	if got, _ := f.p.record(name); got != want {
		return nil, fmt.Errorf("%s holds %q, want %q", name, got, want)
	}
	z.Status = acme.StatusValid
	return z, nil
}

func (f *fakeCA) WaitOrder(_ context.Context, u string) (*acme.Order, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, z := range f.authz {
		if z.Status != acme.StatusValid {
			return nil, fmt.Errorf("authorization %s is %s", z.URI, z.Status)
		}
	}
	return &acme.Order{URI: u, Status: acme.StatusReady, FinalizeURL: "https://ca.test/finalize"}, nil
}

func (f *fakeCA) CreateCertFromOrder(_ context.Context, o *acme.Order, csrDER []byte, bundle bool) (der [][]byte, certURL string, err error) {
	if o.FinalizeURL != "https://ca.test/finalize" || o.URI != "https://ca.test/order" || !bundle {
		return nil, "", fmt.Errorf("finalize %s order %s bundle %v", o.FinalizeURL, o.URI, bundle)
	}
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil {
		return nil, "", err
	}
	if cerr := csr.CheckSignature(); cerr != nil {
		return nil, "", cerr
	}
	f.mu.Lock()
	var want []string
	for _, id := range f.ids {
		want = append(want, id.Value)
	}
	f.mu.Unlock()
	if !slices.Equal(csr.DNSNames, want) {
		return nil, "", fmt.Errorf("CSR names %v, want %v", csr.DNSNames, want)
	}
	now := f.clk.now()
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(now.UnixNano()),
		NotBefore:    now,
		NotAfter:     now.Add(f.life),
		DNSNames:     csr.DNSNames,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leaf, err := x509.CreateCertificate(rand.Reader, tmpl, f.cert, csr.PublicKey, f.key)
	if err != nil {
		return nil, "", err
	}
	if f.onIssue != nil {
		f.onIssue()
	}
	return [][]byte{leaf, f.cert.Raw}, "https://ca.test/cert", nil
}

func (f *fakeCA) DNS01ChallengeRecord(token string) (string, error) {
	return "v-" + token, nil
}

func (f *fakeCA) counts() (orders, registers int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.orders, len(f.registers)
}

// runner drives Run without real time: every wait Run starts is handed to
// the test, which ends it with tick.
type runner struct {
	clk    *clock
	waits  chan chan time.Time
	idle   chan time.Time
	cancel context.CancelFunc // stops Run, as a shutdown would
}

// startRun starts Run and returns once its first check is done.
func startRun(t *testing.T, m *certs.Manager, p certs.Presenter, clk *clock) *runner {
	t.Helper()

	r := &runner{clk: clk, waits: make(chan chan time.Time)}
	m.SetAfter(func(d time.Duration) <-chan time.Time {
		if d != time.Hour {
			t.Errorf("Run waits %s, want an hour", d)
		}
		c := make(chan time.Time, 1)
		r.waits <- c
		return c
	})
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	done := make(chan struct{})
	go func() {
		m.Run(ctx, p, func(err error) { t.Log(err) })
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		for {
			select {
			case <-done:
				return
			case <-r.waits:
			}
		}
	})
	r.settle()
	return r
}

// settle waits until Run has finished its check and waits again.
func (r *runner) settle() { r.idle = <-r.waits }

// tick moves the clock to at and lets one wait end there.
func (r *runner) tick(at time.Time) {
	r.clk.set(at)
	r.idle <- at
	r.settle()
}

type acmeFixture struct {
	st  store.Store
	clk *clock
	p   *fakePresenter
	ca  *fakeCA
	m   *certs.Manager
}

func newACMEFixture(t *testing.T) *acmeFixture {
	t.Helper()

	f := &acmeFixture{st: openStore(t), clk: &clock{t: testNow}, p: &fakePresenter{}}
	f.ca = newFakeCA(t, f.clk, f.p)
	f.m = f.open(t)
	return f
}

// open makes a manager on the fixture's store, as a restart would.
func (f *acmeFixture) open(t *testing.T) *certs.Manager {
	t.Helper()

	m, err := certs.Open(t.Context(), f.st, ":8053", f.clk.now)
	if err != nil {
		t.Fatalf("certs.Open: %v", err)
	}
	m.SetCA(f.ca.client)
	return m
}

func testACMEConfig(names ...string) certs.ACMEConfig {
	return certs.ACMEConfig{Directory: testDirectory, Email: "hostmaster@example.org", Names: names}
}

func TestACMEIssuesAndServes(t *testing.T) {
	f := newACMEFixture(t)
	r := startRun(t, f.m, f.p, f.clk)

	if err := f.m.UseACME(t.Context(), testACMEConfig("DNS.example.org.", "*.example.org", "example.org")); err != nil {
		t.Fatalf("UseACME: %v", err)
	}
	r.settle()

	presents, cleanups := f.p.calls()
	wantNames := []string{"_acme-challenge.dns.example.org.", "_acme-challenge.example.org.", "_acme-challenge.example.org."}
	if len(presents) != len(wantNames) {
		t.Fatalf("Present calls = %v, want one per authorization", presents)
	}
	for i, pr := range presents {
		want := fmt.Sprintf("v-tok-1-%d", i)
		if pr[0] != wantNames[i] || pr[1] != want {
			t.Errorf("Present #%d = %v, want %s %s", i, pr, wantNames[i], want)
		}
	}
	if want := []string{"_acme-challenge.dns.example.org.", "_acme-challenge.example.org."}; !slices.Equal(cleanups, want) {
		t.Errorf("CleanUp calls = %v, want %v", cleanups, want)
	}

	cur := f.m.Current()
	if cur.Source != certs.SourceACME {
		t.Fatalf("Source = %s, want acme", cur.Source)
	}
	leaf := leafOf(t, served(t, f.m))
	if want := []string{"dns.example.org", "*.example.org", "example.org"}; !slices.Equal(leaf.DNSNames, want) {
		t.Errorf("served names = %v, want %v", leaf.DNSNames, want)
	}
	if leaf.Issuer.CommonName != "fake ACME CA" || len(served(t, f.m).Certificate) != 2 {
		t.Errorf("served %s with %d certificates, want the fake CA's leaf and its chain", leaf.Issuer, len(served(t, f.m).Certificate))
	}
	if cur.Fingerprint != certs.Fingerprint(leaf) {
		t.Errorf("Current fingerprint %s does not describe the served leaf", cur.Fingerprint)
	}

	_, regs := f.ca.counts()
	if regs != 1 || !slices.Equal(f.ca.registers[0].Contact, []string{"mailto:hostmaster@example.org"}) {
		t.Errorf("registered %d accounts, want one with the contact address", regs)
	}

	cfg, last, lastErr, next, ok := f.m.ACMEStatus()
	if !ok || lastErr != "" || !last.Equal(testNow) {
		t.Errorf("ACMEStatus = %v %q ok %v, want an attempt at %s without an error", last, lastErr, ok, testNow)
	}
	if want := leaf.NotBefore.Add(60 * 24 * time.Hour); !next.Equal(want) {
		t.Errorf("next = %s, want two thirds into the lifetime, %s", next, want)
	}
	if !slices.Equal(cfg.Names, []string{"dns.example.org", "*.example.org", "example.org"}) || cfg.Directory != testDirectory {
		t.Errorf("ACMEStatus config = %+v, want the normalized names", cfg)
	}
}

func TestACMERenewsAtTwoThirds(t *testing.T) {
	f := newACMEFixture(t)
	r := startRun(t, f.m, f.p, f.clk)
	if err := f.m.UseACME(t.Context(), testACMEConfig("dns.example.org")); err != nil {
		t.Fatalf("UseACME: %v", err)
	}
	r.settle()
	first := f.m.Current()

	r.tick(testNow.Add(time.Hour))
	r.tick(testNow.Add(60*24*time.Hour - time.Minute))
	if orders, _ := f.ca.counts(); orders != 1 {
		t.Fatalf("orders before two thirds = %d, want 1", orders)
	}

	r.tick(testNow.Add(60 * 24 * time.Hour))
	orders, regs := f.ca.counts()
	if orders != 2 || regs != 1 {
		t.Fatalf("after two thirds: %d orders, %d accounts, want 2 and 1", orders, regs)
	}
	if cur := f.m.Current(); cur.Fingerprint == first.Fingerprint || !cur.NotBefore.Equal(testNow.Add(60*24*time.Hour)) {
		t.Errorf("renewed Current = %+v, want a new certificate", cur)
	}
}

func TestAFailedOrderIsRetriedAndSaysWhy(t *testing.T) {
	f := newACMEFixture(t)
	f.ca.fails = []error{errors.New("no TXT record found")}
	r := startRun(t, f.m, f.p, f.clk)
	if err := f.m.UseACME(t.Context(), testACMEConfig("dns.example.org")); err != nil {
		t.Fatalf("UseACME: %v", err)
	}
	r.settle()

	_, last, lastErr, next, ok := f.m.ACMEStatus()
	if !ok || !strings.Contains(lastErr, "no TXT record found") {
		t.Errorf("lastErr = %q, want the CA's reason", lastErr)
	}
	if !last.Equal(testNow) || !next.Equal(last.Add(time.Hour)) {
		t.Errorf("last %s next %s, want next an hour after the attempt", last, next)
	}
	if _, cleanups := f.p.calls(); !slices.Equal(cleanups, []string{"_acme-challenge.dns.example.org."}) {
		t.Errorf("CleanUp after a failure = %v, want the presented name", cleanups)
	}
	if src := f.m.Current().Source; src != certs.SourceSelfSigned {
		t.Errorf("Source after a failure = %s, want the self-signed one still", src)
	}

	r.tick(testNow.Add(59 * time.Minute))
	if orders, _ := f.ca.counts(); orders != 1 {
		t.Fatalf("orders within the hour = %d, want 1", orders)
	}
	r.tick(testNow.Add(time.Hour))
	if orders, _ := f.ca.counts(); orders != 2 {
		t.Fatalf("orders after the hour = %d, want 2", orders)
	}
	if _, _, lastErr, _, _ := f.m.ACMEStatus(); lastErr != "" || f.m.Current().Source != certs.SourceACME {
		t.Errorf("after the retry lastErr = %q, Source %s, want none and acme", lastErr, f.m.Current().Source)
	}
}

func TestACMEStateSurvivesARestart(t *testing.T) {
	f := newACMEFixture(t)
	r := startRun(t, f.m, f.p, f.clk)
	cfg := testACMEConfig("dns.example.org")
	cfg.EABKeyID, cfg.EABKey = "kid-1", []byte("hmac key")
	if err := f.m.UseACME(t.Context(), cfg); err != nil {
		t.Fatalf("UseACME: %v", err)
	}
	r.settle()
	before := f.m.Current()

	f.clk.set(testNow.Add(60 * 24 * time.Hour))
	again := f.open(t)
	if cur := again.Current(); cur.Fingerprint != before.Fingerprint || cur.Source != certs.SourceACME {
		t.Errorf("after restart Current = %+v, want %+v", cur, before)
	}
	got, _, _, _, ok := again.ACMEStatus()
	if !ok || got.EABKeyID != "kid-1" || !slices.Equal(got.Names, cfg.Names) {
		t.Errorf("after restart ACMEStatus = %+v ok %v, want the configuration", got, ok)
	}

	startRun(t, again, f.p, f.clk)
	orders, regs := f.ca.counts()
	if orders != 2 || regs != 1 {
		t.Errorf("after restart %d orders, %d accounts, want the renewal under the same account", orders, regs)
	}
	if last := f.ca.accounts[len(f.ca.accounts)-1]; last != testAccount {
		t.Errorf("client after restart made with account %q, want %q", last, testAccount)
	}
}

func TestTheEABKeyIsNotReadBack(t *testing.T) {
	f := newACMEFixture(t)
	r := startRun(t, f.m, f.p, f.clk)
	cfg := testACMEConfig("dns.example.org")
	cfg.EABKeyID, cfg.EABKey = "kid-1", []byte("hmac key")
	if err := f.m.UseACME(t.Context(), cfg); err != nil {
		t.Fatalf("UseACME: %v", err)
	}
	r.settle()

	got, _, _, _, ok := f.m.ACMEStatus()
	if !ok || got.EABKeyID != "kid-1" || got.EABKey != nil {
		t.Errorf("ACMEStatus = %+v, want the key id without the key", got)
	}
	eab := f.ca.registers[0].ExternalAccountBinding
	if eab == nil || eab.KID != "kid-1" || string(eab.Key) != "hmac key" {
		t.Errorf("registered with binding %+v, want kid-1 and its key", eab)
	}
}

func TestUseACMERefuses(t *testing.T) {
	ok := testACMEConfig("dns.example.org")
	tests := []struct {
		name string
		edit func(*certs.ACMEConfig)
	}{
		{"plain http directory", func(c *certs.ACMEConfig) { c.Directory = "http://ca.test/directory" }},
		{"relative directory", func(c *certs.ACMEConfig) { c.Directory = "ca.test/directory" }},
		{"empty directory", func(c *certs.ACMEConfig) { c.Directory = "" }},
		{"no names", func(c *certs.ACMEConfig) { c.Names = nil }},
		{"bad name", func(c *certs.ACMEConfig) { c.Names = []string{"dns..example.org"} }},
		{"IP address", func(c *certs.ACMEConfig) { c.Names = []string{"192.0.2.7"} }},
		{"name twice", func(c *certs.ACMEConfig) { c.Names = []string{"a.example.org", "A.example.org."} }},
		{"EAB id without key", func(c *certs.ACMEConfig) { c.EABKeyID = "kid-1" }},
		{"EAB key without id", func(c *certs.ACMEConfig) { c.EABKey = []byte("k") }},
		{"bad email", func(c *certs.ACMEConfig) { c.Email = "not an address" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := openManager(t, openStore(t), ":8053")
			cfg := ok
			tt.edit(&cfg)
			if err := m.UseACME(t.Context(), cfg); !errors.Is(err, zone.ErrInvalid) {
				t.Errorf("UseACME = %v, want ErrInvalid", err)
			}
			if _, _, _, _, on := m.ACMEStatus(); on {
				t.Error("a refused configuration is in force")
			}
		})
	}
}

func TestUseACMEResolvesThePresets(t *testing.T) {
	tests := map[string]string{
		"letsencrypt":         "https://acme-v02.api.letsencrypt.org/directory",
		"letsencrypt-staging": "https://acme-staging-v02.api.letsencrypt.org/directory",
		testDirectory:         testDirectory,
	}
	for in, want := range tests {
		m := openManager(t, openStore(t), ":8053")
		cfg := testACMEConfig("dns.example.org")
		cfg.Directory = in
		if err := m.UseACME(t.Context(), cfg); err != nil {
			t.Fatalf("UseACME(%s): %v", in, err)
		}
		if got, _, _, _, _ := m.ACMEStatus(); got.Directory != want {
			t.Errorf("directory %s = %s, want %s", in, got.Directory, want)
		}
	}
}

func TestAnotherSourceSwitchesACMEOff(t *testing.T) {
	tests := map[string]func(t *testing.T, m *certs.Manager) error{
		"reset": func(t *testing.T, m *certs.Manager) error {
			_, err := m.Reset(t.Context())
			return err
		},
		"upload": func(t *testing.T, m *certs.Manager) error {
			key := ecKey(t)
			_, err := m.Upload(t.Context(), leafFor(t, &key.PublicKey, validUntil()), pkcs8(t, key))
			return err
		},
		"complete": func(t *testing.T, m *certs.Manager) error {
			csrPEM, err := m.Request(t.Context(), []string{"dns.example.org"})
			if err != nil {
				return err
			}
			block, _ := pem.Decode(csrPEM)
			csr, err := x509.ParseCertificateRequest(block.Bytes)
			if err != nil {
				return err
			}
			_, err = m.Complete(t.Context(), leafFor(t, csr.PublicKey, validUntil()))
			return err
		},
	}
	for name, switchOff := range tests {
		t.Run(name, func(t *testing.T) {
			f := newACMEFixture(t)
			f.ca.fails = []error{errors.New("not yet")}
			r := startRun(t, f.m, f.p, f.clk)
			if err := f.m.UseACME(t.Context(), testACMEConfig("dns.example.org")); err != nil {
				t.Fatalf("UseACME: %v", err)
			}
			r.settle()

			if err := switchOff(t, f.m); err != nil {
				t.Fatalf("switching source: %v", err)
			}
			if _, _, _, _, on := f.m.ACMEStatus(); on {
				t.Error("ACME is still in force")
			}
			r.tick(testNow.Add(2 * time.Hour))
			if orders, _ := f.ca.counts(); orders != 1 {
				t.Errorf("orders after switching = %d, want none after the first", orders)
			}

			// The account stays for the next time ACME is used.
			if err := f.m.UseACME(t.Context(), testACMEConfig("dns.example.org")); err != nil {
				t.Fatalf("UseACME again: %v", err)
			}
			r.settle()
			if orders, regs := f.ca.counts(); orders != 2 || regs != 1 {
				t.Errorf("using ACME again: %d orders, %d accounts, want 2 and 1", orders, regs)
			}
		})
	}
}

func TestAnAccountTheCAForgotIsRegisteredAgain(t *testing.T) {
	f := newACMEFixture(t)
	r := startRun(t, f.m, f.p, f.clk)
	if err := f.m.UseACME(t.Context(), testACMEConfig("dns.example.org")); err != nil {
		t.Fatalf("UseACME: %v", err)
	}
	r.settle()

	renewal := testNow.Add(60 * 24 * time.Hour)
	f.ca.orderFails = []error{&acme.Error{
		StatusCode:  400,
		ProblemType: "urn:ietf:params:acme:error:accountDoesNotExist",
		Detail:      "no such account",
	}}
	r.tick(renewal)
	if _, _, lastErr, _, _ := f.m.ACMEStatus(); !strings.Contains(lastErr, "no such account") {
		t.Errorf("lastErr = %q, want the CA's reason", lastErr)
	}

	r.tick(renewal.Add(time.Hour))
	if _, regs := f.ca.counts(); regs != 2 {
		t.Errorf("accounts registered = %d, want the key registered again", regs)
	}
	if last := f.ca.accounts[len(f.ca.accounts)-1]; last != "" {
		t.Errorf("retry made its client with account %q, want none", last)
	}
	if cur := f.m.Current(); cur.Source != certs.SourceACME || !cur.NotBefore.Equal(renewal.Add(time.Hour)) {
		t.Errorf("after registering again Current = %+v, want the renewed certificate", cur)
	}
}

func TestSwitchingSourceDuringAnOrderDropsItsResult(t *testing.T) {
	key := ecKey(t)
	chain, keyPEM := leafFor(t, &key.PublicKey, validUntil()), pkcs8(t, key)
	tests := map[string]struct {
		switchOff func(m *certs.Manager) error
		want      certs.Source
	}{
		"reset": {func(m *certs.Manager) error {
			_, err := m.Reset(context.Background())
			return err
		}, certs.SourceSelfSigned},
		"upload": {func(m *certs.Manager) error {
			_, err := m.Upload(context.Background(), chain, keyPEM)
			return err
		}, certs.SourceUpload},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newACMEFixture(t)
			// Runs on Run's goroutine while the order is under way: it would
			// deadlock if the order held the manager's lock.
			f.p.onPresent = func() {
				if err := tt.switchOff(f.m); err != nil {
					t.Errorf("switching source during the order: %v", err)
				}
			}
			r := startRun(t, f.m, f.p, f.clk)
			if err := f.m.UseACME(t.Context(), testACMEConfig("dns.example.org")); err != nil {
				t.Fatalf("UseACME: %v", err)
			}
			r.settle()

			if orders, _ := f.ca.counts(); orders != 1 {
				t.Fatalf("orders = %d, want the one interrupted", orders)
			}
			if src := f.m.Current().Source; src != tt.want {
				t.Errorf("Source = %s, want %s", src, tt.want)
			}
			if _, _, _, _, on := f.m.ACMEStatus(); on {
				t.Error("ACME is still in force")
			}
		})
	}
}

func TestACertificateIssuedAtShutdownIsKept(t *testing.T) {
	f := newACMEFixture(t)
	r := startRun(t, f.m, f.p, f.clk)
	f.ca.onIssue = r.cancel
	if err := f.m.UseACME(t.Context(), testACMEConfig("dns.example.org")); err != nil {
		t.Fatalf("UseACME: %v", err)
	}
	r.settle()

	if _, cleanups := f.p.calls(); len(cleanups) != 1 {
		t.Errorf("CleanUp calls at shutdown = %v, want the presented name", cleanups)
	}
	again := f.open(t)
	if cur := again.Current(); cur.Source != certs.SourceACME {
		t.Errorf("after restart Source = %s, want the certificate issued at shutdown", cur.Source)
	}
	if _, _, _, next, _ := again.ACMEStatus(); !next.After(testNow) {
		t.Errorf("after restart next = %s, want the renewal, not another order now", next)
	}
}
