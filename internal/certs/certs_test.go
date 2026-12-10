package certs_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/certs"
	"github.com/wegweiserzone/wegweiser/internal/store"
	"github.com/wegweiserzone/wegweiser/internal/store/sqlite"
)

var testNow = time.Date(2026, time.November, 1, 12, 0, 0, 0, time.UTC)

func openStore(t *testing.T) store.Store {
	t.Helper()

	s, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(t.TempDir(), "weg.db")})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if cerr := s.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}
	})
	if merr := s.Migrate(t.Context()); merr != nil {
		t.Fatalf("Migrate: %v", merr)
	}
	return s
}

func openManager(t *testing.T, st store.Store, listen string) *certs.Manager {
	t.Helper()

	m, err := certs.Open(t.Context(), st, listen, func() time.Time { return testNow })
	if err != nil {
		t.Fatalf("certs.Open: %v", err)
	}
	return m
}

func served(t *testing.T, m *certs.Manager) *tls.Certificate {
	t.Helper()

	c, err := m.GetCertificate(&tls.ClientHelloInfo{})
	if err != nil {
		t.Fatalf("GetCertificate: %v", err)
	}
	return c
}

func leafOf(t *testing.T, c *tls.Certificate) *x509.Certificate {
	t.Helper()

	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	return leaf
}

func TestOpenMakesASelfSignedCertificateOnce(t *testing.T) {
	st := openStore(t)

	first := openManager(t, st, ":8053")
	second := openManager(t, st, ":8053")

	if a, b := first.Current().Fingerprint, second.Current().Fingerprint; a != b {
		t.Errorf("fingerprint changed across Open: %s then %s", a, b)
	}
	a, b := served(t, first), served(t, second)
	if !bytes.Equal(a.Certificate[0], b.Certificate[0]) {
		t.Error("the DER changed across Open")
	}
	if got := first.Current().Source; got != certs.SourceSelfSigned {
		t.Errorf("Source = %q, want %q", got, certs.SourceSelfSigned)
	}
}

func TestSelfSignedNamesTheMachine(t *testing.T) {
	host, herr := os.Hostname()
	base := []string{"localhost", "127.0.0.1", "::1"}
	if herr == nil && host != "" && host != "localhost" {
		base = append(base, host)
	}

	tests := []struct {
		listen string
		extra  string
	}{
		{"192.0.2.7:8053", "192.0.2.7"},
		{":8053", ""},
		{"0.0.0.0:8053", ""},
		{"[::]:8053", ""},
	}
	for _, tc := range tests {
		t.Run(tc.listen, func(t *testing.T) {
			m := openManager(t, openStore(t), tc.listen)

			want := slices.Clone(base)
			if tc.extra != "" {
				want = append(want, tc.extra)
			}
			slices.Sort(want)
			got := slices.Clone(m.Current().Names)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("Names = %v, want %v", got, want)
			}

			leaf := leafOf(t, served(t, m))
			for _, n := range want {
				if ip := net.ParseIP(n); ip != nil {
					if err := leaf.VerifyHostname(n); err != nil {
						t.Errorf("certificate does not cover IP %s: %v", n, err)
					}
				} else if !slices.Contains(leaf.DNSNames, n) {
					t.Errorf("DNSNames %v lacks %s", leaf.DNSNames, n)
				}
			}
		})
	}
}

const day = 24 * time.Hour

func TestTheKeyIsP256AndLivesWithinApplesLimit(t *testing.T) {
	m := openManager(t, openStore(t), ":8053")
	c := served(t, m)

	key, ok := c.PrivateKey.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		t.Fatalf("private key = %T, want ECDSA P-256", c.PrivateKey)
	}
	info := m.Current()
	if want := testNow.Add(800 * day); !info.NotAfter.Equal(want) {
		t.Errorf("NotAfter = %v, want %v", info.NotAfter, want)
	}
	if info.NotBefore.After(testNow) {
		t.Errorf("NotBefore %v is after now", info.NotBefore)
	}
	if life := info.NotAfter.Sub(info.NotBefore); life > 825*day {
		t.Errorf("valid for %v, longer than the 825 days Apple accepts", life)
	}
}

func TestTheSelfSignedIsRenewedUnderItsOwnKey(t *testing.T) {
	st := openStore(t)
	first := openManager(t, st, ":8053").Current()

	at := func(now time.Time) certs.Info {
		m, err := certs.Open(t.Context(), st, ":8053", func() time.Time { return now })
		if err != nil {
			t.Fatalf("certs.Open: %v", err)
		}
		return m.Current()
	}

	if got := at(testNow.Add(500 * day)); !got.NotAfter.Equal(first.NotAfter) {
		t.Errorf("renewed with %v of its lifetime left", first.NotAfter.Sub(testNow.Add(500*day)))
	}
	later := testNow.Add(600 * day)
	got := at(later)
	if !got.NotAfter.Equal(later.Add(800 * day)) {
		t.Errorf("NotAfter = %v, want it renewed to %v", got.NotAfter, later.Add(800*day))
	}
	if got.Fingerprint != first.Fingerprint {
		t.Errorf("the renewal changed the key: %s, was %s", got.Fingerprint, first.Fingerprint)
	}
}

func TestATenYearSelfSignedIsRenewedAtOpen(t *testing.T) {
	st := openStore(t)
	key := ecKey(t)
	spki, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	old := certs.Fingerprint(&x509.Certificate{RawSubjectPublicKeyInfo: spki})
	raw, err := json.Marshal(map[string]any{
		"selfSigned": map[string][]byte{"chain": leafFor(t, &key.PublicKey, testNow.AddDate(10, 0, 0)), "key": pkcs8(t, key)},
		"source":     "selfSigned",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Update(t.Context(), func(tx store.Tx) error {
		return tx.PutNodeSetting(t.Context(), "tls", raw)
	}); err != nil {
		t.Fatalf("PutNodeSetting: %v", err)
	}

	got := openManager(t, st, ":8053").Current()
	if !got.NotAfter.Equal(testNow.Add(800 * day)) {
		t.Errorf("NotAfter = %v, want it renewed to 800 days", got.NotAfter)
	}
	if got.Fingerprint != old {
		t.Errorf("the renewal changed the key: %s, was %s", got.Fingerprint, old)
	}
}

// The member falls back to the self-signed certificate, so it is renewed
// while another one is served.
func TestTheSelfSignedIsRenewedBehindAnUpload(t *testing.T) {
	st := openStore(t)
	m := openManager(t, st, ":8053")
	self := m.Current().Fingerprint
	key := ecKey(t)
	if _, err := m.Upload(t.Context(), leafFor(t, &key.PublicKey, testNow.AddDate(3, 0, 0)), pkcs8(t, key)); err != nil {
		t.Fatalf("Upload: %v", err)
	}

	later := testNow.Add(600 * day)
	again, err := certs.Open(t.Context(), st, ":8053", func() time.Time { return later })
	if err != nil {
		t.Fatalf("certs.Open: %v", err)
	}
	if again.Current().Source != certs.SourceUpload {
		t.Fatalf("serves %s, want the upload still", again.Current().Source)
	}
	info, err := again.Reset(t.Context())
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if info.Fingerprint != self || !info.NotAfter.Equal(later.Add(800*day)) {
		t.Errorf("Reset = %s until %v, want %s renewed until %v", info.Fingerprint, info.NotAfter, self, later.Add(800*day))
	}
}

func TestRunRenewsTheSelfSigned(t *testing.T) {
	clk := &clock{t: testNow}
	m, err := certs.Open(t.Context(), openStore(t), ":8053", clk.now)
	if err != nil {
		t.Fatalf("certs.Open: %v", err)
	}
	self := m.Current().Fingerprint
	r := startRun(t, m, nil, clk)

	later := testNow.Add(600 * day)
	r.tick(later)
	if got := m.Current(); !got.NotAfter.Equal(later.Add(800*day)) || got.Fingerprint != self {
		t.Errorf("serves %s until %v, want %s renewed until %v", got.Fingerprint, got.NotAfter, self, later.Add(800*day))
	}
}

func TestFingerprintIsOverThePublicKey(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	make1 := func(serial int64, cn string) *x509.Certificate {
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    testNow,
			NotAfter:     testNow.Add(time.Hour),
		}
		der, cerr := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		if cerr != nil {
			t.Fatal(cerr)
		}
		leaf, perr := x509.ParseCertificate(der)
		if perr != nil {
			t.Fatal(perr)
		}
		return leaf
	}

	a, b := certs.Fingerprint(make1(1, "a")), certs.Fingerprint(make1(2, "b"))
	if a != b {
		t.Errorf("same key, different fingerprints: %s, %s", a, b)
	}
	if !regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).MatchString(a) {
		t.Errorf("fingerprint %q has the wrong shape", a)
	}
}
