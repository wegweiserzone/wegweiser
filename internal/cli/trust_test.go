package cli

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/certs"
)

func TestASchemelessAddressIsHTTPSUnlessLoopback(t *testing.T) {
	for in, want := range map[string]string{
		"ns1:8053":              "https://ns1:8053",
		"10.0.0.5:8053":         "https://10.0.0.5:8053",
		"localhost:8053":        "http://localhost:8053",
		"127.0.0.1:8053":        "http://127.0.0.1:8053",
		"[::1]:8053":            "http://[::1]:8053",
		"http://ns1:8053":       "http://ns1:8053",
		"https://127.0.0.1:1/":  "https://127.0.0.1:1",
		"https://ns1:8053":      "https://ns1:8053",
		"ns1.example.com":       "https://ns1.example.com",
		"http://10.0.0.5:8053/": "http://10.0.0.5:8053",
	} {
		f := clientFlags{server: in}
		if got, _ := f.address(); got != want {
			t.Errorf("address(%q) = %q, want %q", in, got, want)
		}
	}
}

// tlsServer answers every request with 204 under a self-signed certificate of
// its own, which no root vouches for. The handshake errors a refused client
// causes are not logged.
func tlsServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "self"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, &hits
}

// get makes one request with a client holding cfg.
func get(t *testing.T, addr string, cfg *tls.Config) error {
	t.Helper()
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}, Timeout: 5 * time.Second}
	t.Cleanup(c.CloseIdleConnections)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, addr, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func TestAPinnedKeyIsTrusted(t *testing.T) {
	srv, _ := tlsServer(t)
	pin := certs.Fingerprint(srv.Certificate())
	if err := get(t, srv.URL, trusted(srv.URL, pin, "", nil)); err != nil {
		t.Fatalf("a request to the pinned key failed: %v", err)
	}
}

func TestAnotherKeyIsRefusedDespiteAPin(t *testing.T) {
	srv, hits := tlsServer(t)
	other, _ := tlsServer(t)
	for name, pin := range map[string]string{
		"another key": certs.Fingerprint(other.Certificate()),
		"no pin":      "",
	} {
		if err := get(t, srv.URL, trusted(srv.URL, pin, "", nil)); err == nil {
			t.Errorf("%s: the request went through", name)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("the server saw %d requests, want none", hits.Load())
	}
}

func TestAVerifiedCertificateNeedsNoPin(t *testing.T) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "leaf"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}}}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	roots := x509.NewCertPool()
	roots.AddCert(ca)
	if err := get(t, srv.URL, trusted(srv.URL, "", "", roots)); err != nil {
		t.Errorf("a certificate the roots verify needed a pin: %v", err)
	}
	// The same certificate under a name it was not issued for does not verify.
	wrong := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	if err := get(t, wrong, trusted(wrong, "", "", roots)); err == nil {
		t.Error("a certificate was accepted for a name it does not carry")
	}
}

func TestWithoutATerminalTheFingerprintIsNamed(t *testing.T) {
	srv, hits := tlsServer(t)
	_, _, err := runWith(t, &options{configDir: t.TempDir()}, "zone", "list", "--server", srv.URL, "--token", "weg_x")
	if err == nil {
		t.Fatal("an unknown certificate was used without anybody saying yes")
	}
	for _, want := range []string{certs.Fingerprint(srv.Certificate()), "--fingerprint"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error %q does not mention %q", err, want)
		}
	}
	if hits.Load() != 0 {
		t.Error("a request was sent to a server nobody trusted")
	}
}

func TestAFingerprintFlagBeatsTheFileAndIsNeverAsked(t *testing.T) {
	srv, hits := tlsServer(t)
	dir := t.TempDir()
	good := certs.Fingerprint(srv.Certificate())
	args := func(pin string) []string {
		return []string{"zone", "list", "--server", srv.URL, "--token", "weg_x", "--fingerprint", pin}
	}
	// A file pin that would match does not rescue a flag that does not.
	if err := writePins(filepath.Join(dir, fingerprintsFile), heldPins{Servers: map[string]string{srv.URL: good}}); err != nil {
		t.Fatal(err)
	}
	_, _, err := runWith(t, &options{configDir: dir, stdin: strings.NewReader("y\n")},
		args("sha256:"+strings.Repeat("0", 64))...)
	if err == nil || hits.Load() != 0 {
		t.Fatalf("a wrong --fingerprint was accepted (err %v, %d requests)", err, hits.Load())
	}
	// And the right one is enough without any file.
	if _, _, rerr := runWith(t, &options{configDir: t.TempDir()}, args(good)...); rerr != nil {
		t.Logf("the pinned request ended with: %v", rerr)
	}
	if hits.Load() != 1 {
		t.Errorf("the pinned request reached the server %d times, want 1", hits.Load())
	}
}

// The shell hides what weg writes while it completes a command, and hands it
// the terminal to read from.
func TestCompletionNeverAsksForTrust(t *testing.T) {
	srv, hits := tlsServer(t)
	dir, typed := t.TempDir(), strings.NewReader("y\n")
	stdout, stderr, err := runWith(t, &options{configDir: dir, stdin: typed},
		"__complete", "zone", "show", "--server", srv.URL, "--token", "weg_x", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stderr, "trust the certificate") || typed.Len() != 2 {
		t.Errorf("the completion asked %q and left %d bytes unread, want no question", stderr, typed.Len())
	}
	if _, serr := os.Stat(filepath.Join(dir, fingerprintsFile)); !errors.Is(serr, fs.ErrNotExist) {
		t.Errorf("the completion kept a key: %v", serr)
	}
	if hits.Load() != 0 || !strings.HasPrefix(stdout, ":") {
		t.Errorf("suggested %q after %d requests, want nothing from a server nobody trusts", stdout, hits.Load())
	}
}

func TestAPinIsKeptBesideTheSessions(t *testing.T) {
	srv, hits := tlsServer(t)
	dir := t.TempDir()
	_, errOut, rerr := runWith(t, &options{configDir: dir, stdin: strings.NewReader("y\n")},
		"zone", "list", "--server", srv.URL, "--token", "weg_x")
	if rerr != nil {
		t.Logf("the request ended with: %v", rerr)
	}
	if !strings.Contains(errOut, certs.Fingerprint(srv.Certificate())) {
		t.Errorf("the question did not show the fingerprint: %q", errOut)
	}

	path := filepath.Join(dir, fingerprintsFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no pin was kept: %v", err)
	}
	var held heldPins
	if jerr := json.Unmarshal(raw, &held); jerr != nil || held.Servers[srv.URL] != certs.Fingerprint(srv.Certificate()) {
		t.Errorf("the file holds %s", raw)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", info.Mode().Perm())
	}

	// Next time nobody is asked.
	before := hits.Load()
	if _, _, rerr := runWith(t, &options{configDir: dir}, "zone", "list", "--server", srv.URL, "--token", "weg_x"); rerr != nil {
		t.Logf("the request ended with: %v", rerr)
	}
	if hits.Load() != before+1 {
		t.Error("the kept pin was not used")
	}
}

func TestAMismatchedPinIsReportedAsARefusalNotAnOutage(t *testing.T) {
	srv, hits := tlsServer(t)
	pin := "sha256:" + strings.Repeat("0", 64)
	kept := t.TempDir()
	if err := writePins(filepath.Join(kept, fingerprintsFile), heldPins{Servers: map[string]string{srv.URL: pin}}); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		dir, flag, env string
		want, not      []string
	}{
		"named by the flag": {
			dir: t.TempDir(), flag: pin,
			want: []string{"named by --fingerprint", "--fingerprint"}, not: []string{fingerprintsFile},
		},
		"named by the variable": {
			dir: t.TempDir(), env: pin,
			want: []string{"named by $" + fingerprintEnv}, not: []string{fingerprintsFile},
		},
		"kept in the file": {
			dir: kept, want: []string{"--fingerprint", "remove the entry", fingerprintsFile},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(fingerprintEnv, tc.env)
			args := []string{"zone", "list", "--server", srv.URL, "--token", "weg_x"}
			if tc.flag != "" {
				args = append(args, "--fingerprint", tc.flag)
			}
			_, _, err := runWith(t, &options{configDir: tc.dir}, args...)
			if err == nil {
				t.Fatal("a wrong pin was accepted")
			}
			for _, want := range append([]string{certs.Fingerprint(srv.Certificate()), pin}, tc.want...) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the error %q does not mention %q", err, want)
				}
			}
			for _, not := range tc.not {
				if strings.Contains(err.Error(), not) {
					t.Errorf("the error %q mentions %q, which did not name the pin", err, not)
				}
			}
			if strings.Contains(err.Error(), "no Wegweiser server answered") || hits.Load() != 0 {
				t.Errorf("a refused key was reported as an outage, or reached the server: %v", err)
			}
		})
	}
}

func TestARedirectToHTTPSIsRefusedWithTheAddressToUse(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, "https://"+r.Host+r.RequestURI, http.StatusPermanentRedirect)
	}))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	for _, cmd := range [][]string{
		{"zone", "list", "--server", srv.URL, "--token", "weg_x"},
		{"health", "--server", srv.URL},
	} {
		hits.Store(0)
		_, _, err := runWith(t, &options{configDir: t.TempDir()}, cmd...)
		if err == nil {
			t.Fatalf("%s: the redirect was followed to success", cmd[0])
		}
		if !strings.Contains(err.Error(), "use https://"+host) || !strings.Contains(err.Error(), "unencrypted") ||
			strings.Contains(err.Error(), "no Wegweiser server answered") {
			t.Errorf("%s: the error does not name the https address and the leak, or reads as an outage: %v", cmd[0], err)
		}
		if hits.Load() != 1 {
			t.Errorf("%s: the server saw %d requests, want 1", cmd[0], hits.Load())
		}
	}
}

func TestARedirectElsewhereIsNotFollowedWithTheToken(t *testing.T) {
	var reached atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
	}))
	t.Cleanup(elsewhere.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+r.RequestURI, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)

	_, _, err := runWith(t, &options{configDir: t.TempDir()}, "zone", "list", "--server", srv.URL, "--token", "weg_x")
	if err == nil || !strings.Contains(err.Error(), "redirects to "+elsewhere.URL) ||
		strings.Contains(err.Error(), "no Wegweiser server answered") {
		t.Errorf("the error does not name where the redirect led, or reads as an outage: %v", err)
	}
	if reached.Load() != 0 {
		t.Error("the redirect was followed, and the token with it")
	}
}

func TestARedirectIsFollowedOnlyWhereItCameFrom(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from, to string
		follow   bool
	}{
		{"https://ns1.example.com/api/v1/zones", "https://ns1.example.com/api/v1/zones/", true},
		{"http://127.0.0.1:8053/api/v1/zones", "http://127.0.0.1:8053/api/v1/zones/", true},
		{"https://ns1.example.com/api/v1/zones", "http://ns1.example.com/api/v1/zones", false},
		{"https://ns1.example.com/api/v1/zones", "https://login.ns1.example.com/api/v1/zones", false},
		{"https://ns1.example.com:8053/api/v1/zones", "https://ns1.example.com:9053/api/v1/zones", false},
		{"http://127.0.0.1:8053/api/v1/zones", "http://example.org/api/v1/zones", false},
	} {
		from, ferr := http.NewRequest(http.MethodGet, tc.from, http.NoBody)
		to, terr := http.NewRequest(http.MethodGet, tc.to, http.NoBody)
		if ferr != nil || terr != nil {
			t.Fatalf("requests: %v, %v", ferr, terr)
		}
		err := noUpgrade(to, []*http.Request{from})
		var declined *declinedError
		if tc.follow != (err == nil) || (!tc.follow && !errors.As(err, &declined)) {
			t.Errorf("%s -> %s: %v, want followed %v", tc.from, tc.to, err, tc.follow)
		}
	}
}

// Without a scheme, a loopback address is read as http:// again, so leaving
// the scheme out is advice only for an address elsewhere.
func TestTheUpgradeAdviceFitsTheAddress(t *testing.T) {
	t.Parallel()
	for from, schemeless := range map[string]bool{
		"http://ns1.example.com:8053/api/v1/zones": true,
		"http://127.0.0.1:8053/api/v1/zones":       false,
		"http://localhost:8053/api/v1/zones":       false,
	} {
		prev, perr := http.NewRequest(http.MethodGet, from, http.NoBody)
		next, nerr := http.NewRequest(http.MethodGet, "https"+strings.TrimPrefix(from, "http"), http.NoBody)
		if perr != nil || nerr != nil {
			t.Fatalf("requests: %v, %v", perr, nerr)
		}
		err := noUpgrade(next, []*http.Request{prev})
		if err == nil {
			t.Fatalf("%s: the upgrade was followed", from)
		}
		if got := strings.Contains(err.Error(), "without a scheme"); got != schemeless {
			t.Errorf("%s: advises leaving the scheme out %v, want %v: %v", from, got, schemeless, err)
		}
	}
}

// Behind a proxy the probe would dial past it, so it is left out. What decides
// that is tested here rather than through transport, whose proxy comes from
// the environment, which net/http reads once per process.
func TestTheProbeIsLeftOutBehindAProxy(t *testing.T) {
	t.Parallel()
	server, err := url.Parse("https://ns1.example.com:8053")
	if err != nil {
		t.Fatal(err)
	}
	via, err := url.Parse("http://proxy.example.com:3128")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		proxy   func(*http.Request) (*url.URL, error)
		proxied bool
	}{
		{"no proxy setting", nil, false},
		{"a setting that leaves this server out", func(*http.Request) (*url.URL, error) { return nil, nil }, false},
		{"a setting that names a proxy", func(*http.Request) (*url.URL, error) { return via, nil }, true},
		{"a setting that cannot be read", func(*http.Request) (*url.URL, error) {
			return nil, errors.New("invalid proxy address")
		}, true},
	} {
		if got := proxied(&http.Transport{Proxy: tc.proxy}, server); got != tc.proxied {
			t.Errorf("%s: proxied = %v, want %v", tc.name, got, tc.proxied)
		}
	}
}

func TestAnInterruptedProbeIsNotAskedAbout(t *testing.T) {
	srv, hits := tlsServer(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	f := clientFlags{opts: &options{configDir: t.TempDir(), ctx: ctx}}
	if _, err := f.transport(srv.URL); !errors.Is(err, context.Canceled) {
		t.Errorf("transport = %v, want the interrupt", err)
	}
	if hits.Load() != 0 {
		t.Error("a request was sent")
	}
}

func TestAFingerprintThatIsNoFingerprintIsRefused(t *testing.T) {
	good := strings.Repeat("ab", 32)
	for pin, ok := range map[string]bool{
		"sha256:" + good:                     true,
		"SHA256:" + strings.ToUpper(good):    true,
		"sha256:" + good[:62]:                false,
		"sha256:" + good + "00":              false,
		"sha256:" + strings.Repeat("zz", 32): false,
		good:                                 false,
		"":                                   false,
	} {
		got, err := checkPin(pin)
		if ok != (err == nil) || (ok && got != "sha256:"+good) {
			t.Errorf("checkPin(%q) = %q, %v", pin, got, err)
		}
	}
}

func TestACorruptPinFileDoesNotBlockANamedPinAndAnEmptyHostIsRefused(t *testing.T) {
	srv, hits := tlsServer(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, fingerprintsFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	pin := certs.Fingerprint(srv.Certificate())
	if _, _, err := runWith(t, &options{configDir: dir}, "zone", "list", "--server", srv.URL,
		"--token", "weg_x", "--fingerprint", pin); err != nil {
		t.Logf("the request ended with: %v", err)
	}
	if hits.Load() != 1 {
		t.Errorf("the named pin was blocked by the file: %d requests", hits.Load())
	}
	_, _, err := runWith(t, &options{configDir: dir}, "zone", "list", "--server", "https://:8053",
		"--token", "weg_x", "--fingerprint", pin)
	if err == nil || !strings.Contains(err.Error(), "no host") {
		t.Errorf("an empty host was not refused: %v", err)
	}
}
