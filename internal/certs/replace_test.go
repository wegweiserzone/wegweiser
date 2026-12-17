package certs_test

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/certs"
	"github.com/wegweiserzone/wegweiser/internal/store"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// leafFor signs a certificate for pub with a throwaway key, valid until notAfter.
func leafFor(t *testing.T, pub crypto.PublicKey, notAfter time.Time) []byte {
	t.Helper()

	ca, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(7),
		Subject:      pkix.Name{CommonName: "uploaded"},
		NotBefore:    testNow.Add(-time.Hour),
		NotAfter:     notAfter,
		DNSNames:     []string{"dns.example.org"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, ca)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func ecKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()

	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return k
}

func pkcs8(t *testing.T, k crypto.PrivateKey) []byte {
	t.Helper()

	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatalf("MarshalPKCS8PrivateKey: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

func validUntil() time.Time { return testNow.AddDate(1, 0, 0) }

func TestUploadReplacesTheCertificateAtTheNextHandshake(t *testing.T) {
	m := openManager(t, openStore(t), ":8053")
	key := ecKey(t)
	chain := leafFor(t, &key.PublicKey, validUntil())

	info, err := m.Upload(t.Context(), chain, pkcs8(t, key))
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}

	if got := leafOf(t, served(t, m)); !got.Equal(parseLeaf(t, chain)) {
		t.Error("GetCertificate did not return the uploaded leaf")
	}
	if cur := m.Current(); cur.Source != certs.SourceUpload || cur.Fingerprint != info.Fingerprint {
		t.Errorf("Current = %+v, Upload said %+v", cur, info)
	}
}

func parseLeaf(t *testing.T, chain []byte) *x509.Certificate {
	t.Helper()

	block, _ := pem.Decode(chain)
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	return c
}

func TestUploadRefuses(t *testing.T) {
	good := ecKey(t)
	other := ecKey(t)
	weak, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	tests := []struct {
		name  string
		chain []byte
		key   []byte
	}{
		{"key of another pair", leafFor(t, &good.PublicKey, validUntil()), pkcs8(t, other)},
		{"expired leaf", leafFor(t, &good.PublicKey, testNow.Add(-time.Minute)), pkcs8(t, good)},
		{"empty chain", nil, pkcs8(t, good)},
		{"RSA 1024", leafFor(t, &weak.PublicKey, validUntil()), pkcs8(t, weak)},
		{"another key's leaf first", append(leafFor(t, &other.PublicKey, validUntil()), leafFor(t, &good.PublicKey, validUntil())...), pkcs8(t, good)},
		{"garbage chain", []byte("not pem"), pkcs8(t, good)},
		{"garbage key", leafFor(t, &good.PublicKey, validUntil()), []byte("not pem")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := openManager(t, openStore(t), ":8053")
			before := m.Current()

			_, err := m.Upload(t.Context(), tt.chain, tt.key)
			if !errors.Is(err, zone.ErrInvalid) {
				t.Fatalf("Upload error = %v, want zone.ErrInvalid", err)
			}
			if m.Current().Fingerprint != before.Fingerprint {
				t.Error("a refused upload changed the served certificate")
			}
		})
	}
}

func TestUploadTakesEveryKeyEncoding(t *testing.T) {
	ec := ecKey(t)
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	ecDER, err := x509.MarshalECPrivateKey(ec)
	if err != nil {
		t.Fatalf("MarshalECPrivateKey: %v", err)
	}
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	tests := []struct {
		name string
		pub  crypto.PublicKey
		key  []byte
	}{
		{"PKCS#1", &rsaKey.PublicKey, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey)})},
		{"PKCS#8", &ec.PublicKey, pkcs8(t, ec)},
		{"SEC1", &ec.PublicKey, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: ecDER})},
		{"P-384", &p384.PublicKey, pkcs8(t, p384)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := openManager(t, openStore(t), ":8053")
			if _, err := m.Upload(t.Context(), leafFor(t, tt.pub, validUntil()), tt.key); err != nil {
				t.Fatalf("Upload: %v", err)
			}
			if m.Current().Source != certs.SourceUpload {
				t.Errorf("Source = %q", m.Current().Source)
			}
		})
	}
}

func TestAnUploadSurvivesARestart(t *testing.T) {
	st := openStore(t)
	m := openManager(t, st, ":8053")
	key := ecKey(t)
	info, err := m.Upload(t.Context(), leafFor(t, &key.PublicKey, validUntil()), pkcs8(t, key))
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}

	again := openManager(t, st, ":8053")
	if cur := again.Current(); cur.Fingerprint != info.Fingerprint || cur.Source != certs.SourceUpload {
		t.Errorf("after restart Current = %+v, want fingerprint %s from upload", cur, info.Fingerprint)
	}
}

func TestResetFallsBackToTheSameSelfSigned(t *testing.T) {
	m := openManager(t, openStore(t), ":8053")
	self := m.Current().Fingerprint
	key := ecKey(t)
	if _, err := m.Upload(t.Context(), leafFor(t, &key.PublicKey, validUntil()), pkcs8(t, key)); err != nil {
		t.Fatalf("Upload: %v", err)
	}

	info, err := m.Reset(t.Context())
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if info.Fingerprint != self || info.Source != certs.SourceSelfSigned || m.Current().Fingerprint != self {
		t.Errorf("Reset = %+v, want the self-signed %s", info, self)
	}
}

func TestRequestAndComplete(t *testing.T) {
	st := openStore(t)
	m := openManager(t, st, ":8053")

	csrPEM, err := m.Request(t.Context(), []string{"dns.example.org", "192.0.2.7"})
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	block, _ := pem.Decode(csrPEM)
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		t.Fatalf("ParseCertificateRequest: %v", err)
	}
	if csr.Subject.CommonName != "dns.example.org" || !slices.Equal(csr.DNSNames, []string{"dns.example.org"}) ||
		len(csr.IPAddresses) != 1 || csr.IPAddresses[0].String() != "192.0.2.7" {
		t.Errorf("CSR = CN %q, DNS %v, IP %v", csr.Subject.CommonName, csr.DNSNames, csr.IPAddresses)
	}
	if csr.CheckSignature() != nil {
		t.Error("the CSR is not signed by its own key")
	}

	// A restart keeps the waiting request.
	again := openManager(t, st, ":8053")
	names, got, since, ok := again.Pending()
	if !ok || !bytes.Equal(got, csrPEM) || !slices.Equal(names, []string{"dns.example.org", "192.0.2.7"}) || !since.Equal(testNow) {
		t.Fatalf("Pending after restart = %v, %v, %v, %v", names, got, since, ok)
	}

	info, err := again.Complete(t.Context(), leafFor(t, csr.PublicKey, validUntil()))
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if info.Source != certs.SourceRequest || again.Current().Source != certs.SourceRequest {
		t.Errorf("Source = %q", info.Source)
	}
	if _, _, _, ok := again.Pending(); ok {
		t.Error("Complete left the request waiting")
	}
}

func TestARequestSurvivesARestart(t *testing.T) {
	st := openStore(t)
	csrPEM, err := openManager(t, st, ":8053").Request(t.Context(), []string{"dns.example.org"})
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	block, _ := pem.Decode(csrPEM)
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		t.Fatalf("ParseCertificateRequest: %v", err)
	}

	again := openManager(t, st, ":8053")
	if _, err := again.Complete(t.Context(), leafFor(t, csr.PublicKey, validUntil())); err != nil {
		t.Fatalf("Complete after restart: %v", err)
	}
	if again.Current().Source != certs.SourceRequest {
		t.Errorf("Source = %q", again.Current().Source)
	}
}

func TestCompleteRefusesAChainForAnotherKey(t *testing.T) {
	m := openManager(t, openStore(t), ":8053")
	if _, err := m.Request(t.Context(), []string{"dns.example.org"}); err != nil {
		t.Fatalf("Request: %v", err)
	}
	stranger := ecKey(t)

	_, err := m.Complete(t.Context(), leafFor(t, &stranger.PublicKey, validUntil()))
	if !errors.Is(err, zone.ErrInvalid) {
		t.Fatalf("Complete error = %v, want zone.ErrInvalid", err)
	}
	if _, _, _, ok := m.Pending(); !ok {
		t.Error("a refused chain dropped the request")
	}
}

func TestCompleteWithoutARequestIsRefused(t *testing.T) {
	m := openManager(t, openStore(t), ":8053")
	key := ecKey(t)
	if _, err := m.Complete(t.Context(), leafFor(t, &key.PublicKey, validUntil())); !errors.Is(err, zone.ErrInvalid) {
		t.Fatalf("Complete error = %v, want zone.ErrInvalid", err)
	}
}

func TestRequestRefuses(t *testing.T) {
	tests := []struct {
		name  string
		names []string
	}{
		{"empty list", nil},
		{"duplicate", []string{"a.example.org", "a.example.org"}},
		{"not a name", []string{"bad..name"}},
		{"empty name", []string{""}},
		{"underscore", []string{"foo_bar.example.org"}},
		{"escape", []string{`a\032b.example.org`}},
		{"non-ASCII", []string{"bücher.example.org"}},
		{"mid-label wildcard", []string{"a.*.example.org"}},
		{"duplicate after normalizing", []string{"A.example.org", "a.example.org."}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := openManager(t, openStore(t), ":8053")
			if _, err := m.Request(t.Context(), tt.names); !errors.Is(err, zone.ErrInvalid) {
				t.Fatalf("Request error = %v, want zone.ErrInvalid", err)
			}
		})
	}
}

func TestARequestReplacesTheOneWaitingAndCanBeDropped(t *testing.T) {
	m := openManager(t, openStore(t), ":8053")
	first, err := m.Request(t.Context(), []string{"a.example.org"})
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	second, err := m.Request(t.Context(), []string{"b.example.org"})
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	if bytes.Equal(first, second) {
		t.Error("the second request did not replace the first")
	}
	if names, _, _, _ := m.Pending(); !slices.Equal(names, []string{"b.example.org"}) {
		t.Errorf("Pending names = %v", names)
	}

	if err := m.DropRequest(t.Context()); err != nil {
		t.Fatalf("DropRequest: %v", err)
	}
	if _, _, _, ok := m.Pending(); ok {
		t.Error("the request is still waiting after DropRequest")
	}
}

func TestOpenFailsOnCorruptStateAndLeavesItAlone(t *testing.T) {
	st := openStore(t)
	garbage := []byte("{not json")
	if err := st.Update(t.Context(), func(tx store.Tx) error {
		return tx.PutNodeSetting(t.Context(), "tls", garbage)
	}); err != nil {
		t.Fatalf("PutNodeSetting: %v", err)
	}

	_, err := certs.Open(t.Context(), st, ":8053", func() time.Time { return testNow })
	if err == nil {
		t.Fatal("Open accepted corrupt state")
	}
	for _, way := range []string{"WEG_RESET_CERTIFICATE=1", "weg serve --reset-certificate"} {
		if !strings.Contains(err.Error(), way) {
			t.Errorf("the error %q does not name %s as the way to get the server started", err, way)
		}
	}
	got, rerr := st.NodeSetting(t.Context(), "tls")
	if rerr != nil || !bytes.Equal(got, garbage) {
		t.Errorf("stored state = %q, %v; want it untouched", got, rerr)
	}
}

// The way out of the failure above: a member stopped on state it cannot read
// starts again on a new self-signed certificate once that state is reset.
func TestResetLetsAMemberStartAgainOnANewKey(t *testing.T) {
	st := openStore(t)
	pinned := served(t, openManager(t, st, ":8053"))
	if err := st.Update(t.Context(), func(tx store.Tx) error {
		return tx.PutNodeSetting(t.Context(), "tls", []byte("{not json"))
	}); err != nil {
		t.Fatalf("PutNodeSetting: %v", err)
	}

	replaced, err := certs.Reset(t.Context(), st, ":8053", func() time.Time { return testNow })
	if err != nil || !replaced {
		t.Fatalf("Reset = %v, %v; want the state replaced", replaced, err)
	}
	m := openManager(t, st, ":8053")
	if got := m.Current().Source; got != certs.SourceSelfSigned {
		t.Errorf("source = %q after a reset, want self-signed", got)
	}
	if bytes.Equal(served(t, m).Certificate[0], pinned.Certificate[0]) {
		t.Error("the certificate after a reset is the one from before it")
	}
}

// A reset left in a service's environment is taken at every start, so on state
// the member can start with it does nothing (D58).
func TestResetKeepsStateTheMemberCanStartWith(t *testing.T) {
	st := openStore(t)
	before := served(t, openManager(t, st, ":8053"))

	replaced, err := certs.Reset(t.Context(), st, ":8053", func() time.Time { return testNow })
	if err != nil || replaced {
		t.Fatalf("Reset = %v, %v; want the state kept", replaced, err)
	}
	if !bytes.Equal(served(t, openManager(t, st, ":8053")).Certificate[0], before.Certificate[0]) {
		t.Error("a reset replaced a certificate the member could start with")
	}
}

// A database with no certificate in it is not one a member has run on: a reset
// there is a start in the wrong place, and says so rather than succeed (D58).
func TestResetRefusesADatabaseWithNoCertificate(t *testing.T) {
	st := openStore(t)

	_, err := certs.Reset(t.Context(), st, ":8053", func() time.Time { return testNow })
	if !errors.Is(err, certs.ErrNothingStored) {
		t.Fatalf("Reset = %v, want ErrNothingStored", err)
	}
	if raw, rerr := st.NodeSetting(t.Context(), "tls"); rerr != nil || raw != nil {
		t.Errorf("NodeSetting = %q, %v after a refused reset, want nothing stored", raw, rerr)
	}
}

func TestOpenRefusesAnActivePairWithoutASource(t *testing.T) {
	for _, source := range []string{"", "bogus"} {
		t.Run("source="+source, func(t *testing.T) {
			st := openStore(t)
			openManager(t, st, ":8053")
			raw, err := st.NodeSetting(t.Context(), "tls")
			if err != nil {
				t.Fatalf("NodeSetting: %v", err)
			}
			var s map[string]any
			if err = json.Unmarshal(raw, &s); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			s["active"], s["source"] = s["selfSigned"], source
			raw, err = json.Marshal(s)
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			if err := st.Update(t.Context(), func(tx store.Tx) error {
				return tx.PutNodeSetting(t.Context(), "tls", raw)
			}); err != nil {
				t.Fatalf("PutNodeSetting: %v", err)
			}

			if _, err := certs.Open(t.Context(), st, ":8053", func() time.Time { return testNow }); err == nil {
				t.Fatal("Open accepted an active pair with no known source")
			}
		})
	}
}

func TestRequestNormalizesNames(t *testing.T) {
	m := openManager(t, openStore(t), ":8053")
	csrPEM, err := m.Request(t.Context(), []string{"DNS.Example.org.", "*.example.org"})
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	block, _ := pem.Decode(csrPEM)
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		t.Fatalf("ParseCertificateRequest: %v", err)
	}
	want := []string{"dns.example.org", "*.example.org"}
	if csr.Subject.CommonName != want[0] || !slices.Equal(csr.DNSNames, want) {
		t.Errorf("CSR = CN %q, DNS %v, want %v", csr.Subject.CommonName, csr.DNSNames, want)
	}
	if names, _, _, _ := m.Pending(); !slices.Equal(names, want) {
		t.Errorf("Pending names = %v, want %v", names, want)
	}
}

func TestRequestLeavesALongCommonNameEmpty(t *testing.T) {
	long := strings.Repeat("a", 60) + ".example.org"
	m := openManager(t, openStore(t), ":8053")
	csrPEM, err := m.Request(t.Context(), []string{long})
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	block, _ := pem.Decode(csrPEM)
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		t.Fatalf("ParseCertificateRequest: %v", err)
	}
	if csr.Subject.CommonName != "" || !slices.Equal(csr.DNSNames, []string{long}) {
		t.Errorf("CSR = CN %q, DNS %v", csr.Subject.CommonName, csr.DNSNames)
	}
}

func TestUploadSkipsECParameters(t *testing.T) {
	m := openManager(t, openStore(t), ":8053")
	key := ecKey(t)
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("MarshalECPrivateKey: %v", err)
	}
	keyPEM := append(pem.EncodeToMemory(&pem.Block{Type: "EC PARAMETERS", Bytes: []byte{0x06, 0x08, 0x2a, 0x86, 0x48, 0xce, 0x3d, 0x03, 0x01, 0x07}}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})...)
	if _, err := m.Upload(t.Context(), leafFor(t, &key.PublicKey, validUntil()), keyPEM); err != nil {
		t.Fatalf("Upload: %v", err)
	}
}
