package api

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/certs"
)

// withCerts gives the API a certificate manager over its own store, the way
// `weg serve` does.
func withCerts(t *testing.T) func(*Config) {
	t.Helper()
	return func(cfg *Config) {
		m, err := certs.Open(t.Context(), cfg.Store, "127.0.0.1:8053", time.Now)
		if err != nil {
			t.Fatalf("open the certificate manager: %v", err)
		}
		cfg.Certs = m
	}
}

// signedFor is a chain for pub, signed by a throwaway CA.
func signedFor(t *testing.T, pub crypto.PublicKey) string {
	t.Helper()

	ca, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate the CA key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "dns.example.org"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(0, 3, 0),
		DNSNames:     []string{"dns.example.org"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, ca)
	if err != nil {
		t.Fatalf("sign the certificate: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// keyAndChain is a fresh key, PEM, with a chain signed for it.
func keyAndChain(t *testing.T) (key, chain string) {
	t.Helper()

	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate the key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatalf("encode the key: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), signedFor(t, k.Public())
}

// csrKey is the public key a PEM signing request is for.
func csrKey(t *testing.T, csrPEM string) crypto.PublicKey {
	t.Helper()

	block, _ := pem.Decode([]byte(csrPEM))
	if block == nil || block.Type != "CERTIFICATE REQUEST" {
		t.Fatalf("not a PEM signing request: %q", csrPEM)
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		t.Fatalf("parse the signing request: %v", err)
	}
	return csr.PublicKey
}

func TestCertificateRoutesNeedAdmin(t *testing.T) {
	t.Parallel()
	h := newHarness(t, withCerts(t))

	// Whoever replaces the certificate decides who the API's callers are
	// talking to (D55).
	var minted gen.TokenCreated
	h.decode(h.do(http.MethodPost, "/tokens", gen.CreateToken{
		Name: "writer", Scopes: []gen.Scope{gen.ScopeWrite},
	}), http.StatusCreated, &minted)
	as := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+minted.Secret) }

	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/certificate", nil},
		{http.MethodPut, "/certificate", gen.CertificateUpload{Chain: "x", Key: "x"}},
		{http.MethodDelete, "/certificate", nil},
		{http.MethodPost, "/certificate/request", gen.CertificateRequest{Names: []string{"dns.example.org"}}},
		{http.MethodPut, "/certificate/request", gen.CertificateChain{Chain: "x"}},
		{http.MethodDelete, "/certificate/request", nil},
		{http.MethodPut, "/certificate/acme", gen.CertificateACME{Directory: "letsencrypt", Names: []string{"dns.example.org"}}},
	} {
		resp := h.do(tc.method, tc.path, tc.body, as)
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s %s with a write token is %d, want 403", tc.method, tc.path, resp.StatusCode)
		}
	}
}

// bodyOf reads a response's body, failing on a wrong status.
func bodyOf(t *testing.T, resp *http.Response, want int) string {
	t.Helper()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the body: %v", err)
	}
	if resp.StatusCode != want {
		t.Fatalf("%s %s is %d, want %d; body: %s",
			resp.Request.Method, resp.Request.URL.Path, resp.StatusCode, want, body)
	}
	return string(body)
}

func TestAPrivateKeyIsNeverAnswered(t *testing.T) {
	t.Parallel()
	h := newHarness(t, withCerts(t))

	key, chain := keyAndChain(t)
	otherKey, _ := keyAndChain(t)
	var csr gen.CertificateRequestCreated

	// Every route, and the refusals among them, which are where an echo of
	// what was sent would hide.
	bodies := []string{
		bodyOf(t, h.do(http.MethodGet, "/certificate", nil), http.StatusOK),
		bodyOf(t, h.do(http.MethodPut, "/certificate",
			gen.CertificateUpload{Chain: chain, Key: otherKey}), http.StatusUnprocessableEntity),
		bodyOf(t, h.do(http.MethodPut, "/certificate",
			gen.CertificateUpload{Chain: chain, Key: key}), http.StatusOK),
		bodyOf(t, h.do(http.MethodGet, "/certificate", nil), http.StatusOK),
	}
	resp := h.do(http.MethodPost, "/certificate/request", gen.CertificateRequest{Names: []string{"dns.example.org"}})
	h.decode(resp, http.StatusCreated, &csr)
	bodies = append(bodies,
		csr.Csr,
		bodyOf(t, h.do(http.MethodGet, "/certificate", nil), http.StatusOK),
		bodyOf(t, h.do(http.MethodPut, "/certificate/request",
			gen.CertificateChain{Chain: chain}), http.StatusUnprocessableEntity),
		bodyOf(t, h.do(http.MethodDelete, "/certificate/request", nil), http.StatusNoContent),
		bodyOf(t, h.do(http.MethodDelete, "/certificate", nil), http.StatusOK),
	)
	for _, b := range bodies {
		if strings.Contains(b, "PRIVATE KEY") {
			t.Errorf("a body carries a private key:\n%s", b)
		}
	}
}

func TestCertificateRoundTrip(t *testing.T) {
	t.Parallel()
	h := newHarness(t, withCerts(t))

	var own gen.CertificateState
	h.decode(h.do(http.MethodGet, "/certificate", nil), http.StatusOK, &own)
	if own.Source != gen.CertificateStateSourceSelfSigned || !strings.HasPrefix(own.Fingerprint, "sha256:") {
		t.Fatalf("a fresh member answers under %q, fingerprint %q", own.Source, own.Fingerprint)
	}
	if own.Member != nil || own.Pending != nil {
		t.Errorf("a single server names a member %v, or a request %v", own.Member, own.Pending)
	}

	t.Run("an upload is served", func(t *testing.T) {
		key, chain := keyAndChain(t)
		var got gen.CertificateState
		h.decode(h.do(http.MethodPut, "/certificate", gen.CertificateUpload{Chain: chain, Key: key}),
			http.StatusOK, &got)
		if got.Source != gen.CertificateStateSourceUpload || !slices.Equal(got.Names, []string{"dns.example.org"}) {
			t.Errorf("after an upload: %q for %v", got.Source, got.Names)
		}
		if got.Fingerprint == own.Fingerprint {
			t.Error("the fingerprint did not change with the key")
		}
	})

	t.Run("a request waits, and its chain is served", func(t *testing.T) {
		var made gen.CertificateRequestCreated
		h.decode(h.do(http.MethodPost, "/certificate/request",
			gen.CertificateRequest{Names: []string{"dns.example.org", "192.0.2.7"}}), http.StatusCreated, &made)

		var waiting gen.CertificateState
		h.decode(h.do(http.MethodGet, "/certificate", nil), http.StatusOK, &waiting)
		if waiting.Source != gen.CertificateStateSourceUpload {
			t.Errorf("a request changed what is served to %q", waiting.Source)
		}
		p := waiting.Pending
		if p == nil || p.Csr != made.Csr || !slices.Equal(p.Names, []string{"dns.example.org", "192.0.2.7"}) ||
			p.Since.IsZero() {
			t.Fatalf("the waiting request reads %+v", p)
		}

		var done gen.CertificateState
		h.decode(h.do(http.MethodPut, "/certificate/request",
			gen.CertificateChain{Chain: signedFor(t, csrKey(t, made.Csr))}), http.StatusOK, &done)
		if done.Source != gen.CertificateStateSourceRequest || done.Pending != nil {
			t.Errorf("after the chain came back: %q, waiting %+v", done.Source, done.Pending)
		}
	})

	t.Run("a request can be dropped", func(t *testing.T) {
		h.decode(h.do(http.MethodPost, "/certificate/request",
			gen.CertificateRequest{Names: []string{"dns.example.org"}}), http.StatusCreated, nil)
		h.decode(h.do(http.MethodDelete, "/certificate/request", nil), http.StatusNoContent, nil)

		var got gen.CertificateState
		h.decode(h.do(http.MethodGet, "/certificate", nil), http.StatusOK, &got)
		if got.Pending != nil {
			t.Errorf("a dropped request still waits: %+v", got.Pending)
		}
		// With nothing waiting, a chain has nothing to belong to.
		_, chain := keyAndChain(t)
		h.decode(h.do(http.MethodPut, "/certificate/request", gen.CertificateChain{Chain: chain}),
			http.StatusUnprocessableEntity, nil)
	})

	t.Run("a reset serves the member's own certificate again", func(t *testing.T) {
		var got gen.CertificateState
		h.decode(h.do(http.MethodDelete, "/certificate", nil), http.StatusOK, &got)
		if got.Source != gen.CertificateStateSourceSelfSigned || got.Fingerprint != own.Fingerprint {
			t.Errorf("after a reset: %q, %s, want selfSigned, %s", got.Source, got.Fingerprint, own.Fingerprint)
		}
	})
}

func TestCertificateRefusals(t *testing.T) {
	t.Parallel()
	h := newHarness(t, withCerts(t))

	key, chain := keyAndChain(t)
	otherKey, _ := keyAndChain(t)
	for _, tc := range []struct {
		name         string
		method, path string
		body         any
	}{
		{"a chain for another key", http.MethodPut, "/certificate",
			gen.CertificateUpload{Chain: chain, Key: otherKey}},
		{"no chain at all", http.MethodPut, "/certificate", gen.CertificateUpload{Chain: "", Key: key}},
		{"a request for no name", http.MethodPost, "/certificate/request", gen.CertificateRequest{Names: []string{}}},
		{"a name that is none", http.MethodPost, "/certificate/request",
			gen.CertificateRequest{Names: []string{"not a name"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.decode(h.do(tc.method, tc.path, tc.body), http.StatusUnprocessableEntity, nil)
		})
	}
}

func TestCertificateNamesTheMemberAndIsAnsweredWhereItLands(t *testing.T) {
	t.Parallel()
	// A member that does not lead, with a leader nobody can reach: what it
	// answers it answers itself, because its certificate is its own (D55).
	h := newHarness(t, withCerts(t), func(cfg *Config) {
		cfg.Cluster = &follower{leader: unreachableAddr(t)}
	})

	var got gen.CertificateState
	h.decode(h.do(http.MethodGet, "/certificate", nil), http.StatusOK, &got)
	if got.Member == nil || *got.Member != "ns2" {
		t.Errorf("member = %v, want ns2", got.Member)
	}
	key, chain := keyAndChain(t)
	h.decode(h.do(http.MethodPut, "/certificate", gen.CertificateUpload{Chain: chain, Key: key}), http.StatusOK, &got)
	if got.Source != gen.CertificateStateSourceUpload {
		t.Errorf("source = %q after an upload on a follower", got.Source)
	}
}

func TestCertificateWithoutAManager(t *testing.T) {
	t.Parallel()
	h := newHarness(t)

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/certificate"},
		{http.MethodDelete, "/certificate"},
		{http.MethodDelete, "/certificate/request"},
	} {
		h.decode(h.do(tc.method, tc.path, nil), http.StatusNotFound, nil)
	}

	// The scope is checked first, so a write token learns nothing about
	// whether there is a certificate to manage.
	var minted gen.TokenCreated
	h.decode(h.do(http.MethodPost, "/tokens", gen.CreateToken{
		Name: "writer", Scopes: []gen.Scope{gen.ScopeWrite},
	}), http.StatusCreated, &minted)
	h.decode(h.do(http.MethodGet, "/certificate", nil, func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+minted.Secret)
	}), http.StatusForbidden, nil)
}
