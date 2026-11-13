package certs_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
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

func TestTheKeyIsP256AndLivesTenYears(t *testing.T) {
	m := openManager(t, openStore(t), ":8053")
	c := served(t, m)

	key, ok := c.PrivateKey.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		t.Fatalf("private key = %T, want ECDSA P-256", c.PrivateKey)
	}
	info := m.Current()
	if want := testNow.AddDate(10, 0, 0); !info.NotAfter.Equal(want) {
		t.Errorf("NotAfter = %v, want %v", info.NotAfter, want)
	}
	if info.NotBefore.After(testNow) {
		t.Errorf("NotBefore %v is after now", info.NotBefore)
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
