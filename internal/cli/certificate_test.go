package cli

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api"
	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/certs"
)

// certServer is a server with a certificate manager, as `weg serve` runs one.
func certServer(t *testing.T) server {
	t.Helper()
	return newServer(t, func(cfg *api.Config) {
		m, err := certs.Open(t.Context(), cfg.Store, "127.0.0.1:8053", time.Now)
		if err != nil {
			t.Fatalf("open the certificate manager: %v", err)
		}
		cfg.Certs = m
	})
}

// pemFile writes PEM to a file of its own and returns its path.
func pemFile(t *testing.T, name, typ string, der []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return path
}

// chainFileFor is a file holding a certificate for pub, signed by a throwaway CA.
func chainFileFor(t *testing.T, pub crypto.PublicKey) string {
	t.Helper()
	ca, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "Test CA"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(0, 3, 0),
		DNSNames:     []string{"ns1.example.com"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, ca)
	if err != nil {
		t.Fatal(err)
	}
	return pemFile(t, "chain.pem", "CERTIFICATE", der)
}

func showCertificate(t *testing.T, srv server) gen.CertificateState {
	t.Helper()
	var st gen.CertificateState
	out := mustRun(t, srv, "certificate", "show", "--output", "json")
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	return st
}

func TestCertificateShow(t *testing.T) {
	t.Parallel()
	srv := certServer(t)

	out := mustRun(t, srv, "certificate", "show")
	for _, want := range []string{"self-signed", "localhost", "sha256:", "valid"} {
		if !strings.Contains(out, want) {
			t.Errorf("show does not say %q:\n%s", want, out)
		}
	}
	if st := showCertificate(t, srv); st.Source != gen.CertificateStateSourceSelfSigned {
		t.Errorf("json source = %q", st.Source)
	}
}

func TestCertificateUploadAndReset(t *testing.T) {
	t.Parallel()
	srv := certServer(t)
	own := showCertificate(t, srv)

	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	keyFile := pemFile(t, "key.pem", "PRIVATE KEY", der)
	chainFile := chainFileFor(t, k.Public())

	out := mustRun(t, srv, "certificate", "upload", "--chain", chainFile, "--key", keyFile)
	if !strings.Contains(out, "uploaded") || !strings.Contains(out, "ns1.example.com") {
		t.Errorf("upload printed:\n%s", out)
	}
	if strings.Contains(out, "PRIVATE KEY") {
		t.Errorf("upload printed the key back:\n%s", out)
	}

	t.Run("reset asks, and a script that cannot answer is told how", func(t *testing.T) {
		code, _, errOut := run(t, srv, "certificate", "reset")
		if code != ExitUsage || !strings.Contains(errOut, "--yes") {
			t.Errorf("code = %d, stderr: %s", code, errOut)
		}
		if st := showCertificate(t, srv); st.Source != gen.CertificateStateSourceUpload {
			t.Errorf("an unanswered reset changed the source to %q", st.Source)
		}
	})

	mustRun(t, srv, "certificate", "reset", "--yes")
	if st := showCertificate(t, srv); st.Source != gen.CertificateStateSourceSelfSigned ||
		st.Fingerprint != own.Fingerprint {
		t.Errorf("after reset: %q, %s, want the server's own %s", st.Source, st.Fingerprint, own.Fingerprint)
	}
}

func TestCertificateRequestAndComplete(t *testing.T) {
	t.Parallel()
	srv := certServer(t)

	csrPEM := mustRun(t, srv, "certificate", "request", "ns1.example.com", "192.0.2.1")
	if !strings.HasPrefix(csrPEM, "-----BEGIN CERTIFICATE REQUEST-----") {
		t.Fatalf("the request went to standard output as %q", csrPEM)
	}

	t.Run("--out writes the file instead", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "ns1.csr")
		out := mustRun(t, srv, "certificate", "request", "ns1.example.com", "--out", path)
		if strings.Contains(out, "BEGIN") || !strings.Contains(out, path) {
			t.Errorf("with --out, standard output is:\n%s", out)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		csrPEM = string(raw)
	})

	if out := mustRun(t, srv, "certificate", "show"); !strings.Contains(out, "waiting") {
		t.Errorf("show does not list the waiting request:\n%s", out)
	}

	block, _ := pem.Decode([]byte(csrPEM))
	if block == nil {
		t.Fatalf("not PEM: %q", csrPEM)
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, srv, "certificate", "complete", "--chain", chainFileFor(t, csr.PublicKey))
	if !strings.Contains(out, "signed from a request") || strings.Contains(out, "waiting") {
		t.Errorf("complete printed:\n%s", out)
	}
}

func TestCertificateCancel(t *testing.T) {
	t.Parallel()
	srv := certServer(t)

	mustRun(t, srv, "certificate", "request", "ns1.example.com")
	if st := showCertificate(t, srv); st.Pending == nil {
		t.Fatal("the request does not wait")
	}
	if out := mustRun(t, srv, "certificate", "cancel"); !strings.Contains(out, "no request waits") {
		t.Errorf("cancel printed:\n%s", out)
	}
	if st := showCertificate(t, srv); st.Pending != nil {
		t.Errorf("a cancelled request still waits: %+v", st.Pending)
	}
	if out := mustRun(t, srv, "certificate", "show"); strings.Contains(out, "waiting") {
		t.Errorf("show still lists a request:\n%s", out)
	}
}

func TestCertificateRefusals(t *testing.T) {
	t.Parallel()
	srv := certServer(t)

	t.Run("an upload needs its key", func(t *testing.T) {
		code, _, errOut := run(t, srv, "certificate", "upload", "--chain", "chain.pem")
		if code != ExitUsage || !strings.Contains(errOut, "key") {
			t.Errorf("code = %d, stderr: %s", code, errOut)
		}
	})

	t.Run("a file that is not there", func(t *testing.T) {
		code, _, errOut := run(t, srv, "certificate", "complete",
			"--chain", filepath.Join(t.TempDir(), "missing.pem"))
		if code != ExitUsage || !strings.Contains(errOut, "--chain") {
			t.Errorf("code = %d, stderr: %s", code, errOut)
		}
	})

	t.Run("a chain with nothing waiting for it", func(t *testing.T) {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		code, _, errOut := run(t, srv, "certificate", "complete", "--chain", chainFileFor(t, k.Public()))
		if code == ExitOK || !strings.Contains(errOut, "no request is waiting") {
			t.Errorf("code = %d, stderr: %s", code, errOut)
		}
	})
}

func TestCertificateACME(t *testing.T) {
	t.Parallel()
	srv := certServer(t)
	mustRun(t, srv, "zone", "create", "example.com")

	keyFile := filepath.Join(t.TempDir(), "eab.key")
	if err := os.WriteFile(keyFile, []byte("dGhlLWhtYWMta2V5LXRoZS1jYS1oYW5kZWQtb3V0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, srv, "certificate", "acme", "ns1.example.com", "*.example.com",
		"--directory", "letsencrypt-staging", "--email", "hostmaster@example.com",
		"--eab-key-id", "kid-1", "--eab-key-file", keyFile)
	if strings.Contains(out, "dGhlLWhtYWMta2V5") {
		t.Errorf("acme printed the key back:\n%s", out)
	}
	for _, want := range []string{"acme-staging-v02", "ns1.example.com, *.example.com", "next renewal"} {
		if !strings.Contains(out, want) {
			t.Errorf("acme does not say %q:\n%s", want, out)
		}
	}
	if st := showCertificate(t, srv); st.Acme == nil || !st.Acme.Eab {
		t.Errorf("show --output json reads ACME as %+v", st.Acme)
	}
	if out := mustRun(t, srv, "certificate", "show"); !strings.Contains(out, "acme-staging-v02") {
		t.Errorf("show says nothing about ACME:\n%s", out)
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"a key id without its key", []string{"--eab-key-id", "kid-1"}},
		{"a key without its id", []string{"--eab-key-file", keyFile}},
		{"no directory", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"certificate", "acme", "example.com"}
			if tc.args != nil {
				args = append(append(args, "--directory", "letsencrypt"), tc.args...)
			}
			if code, _, errOut := run(t, srv, args...); code != ExitUsage {
				t.Errorf("code = %d, stderr: %s", code, errOut)
			}
		})
	}

	t.Run("a name no zone holds", func(t *testing.T) {
		code, _, errOut := run(t, srv, "certificate", "acme", "www.example.org", "--directory", "letsencrypt")
		if code == ExitOK || !strings.Contains(errOut, "www.example.org") {
			t.Errorf("code = %d, stderr: %s", code, errOut)
		}
	})
}
