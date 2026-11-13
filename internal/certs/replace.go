package certs

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// minRSABits is the smallest RSA key an upload may carry.
const minRSABits = 2048

// invalid is a refusal the API answers as a bad request.
func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", zone.ErrInvalid, fmt.Sprintf(format, args...))
}

// Upload serves the given chain and key from now on (D55). The key may be
// ECDSA P-256 or P-384, or RSA of at least 2048 bits, in PKCS#1, PKCS#8 or
// SEC1 PEM. The leaf must be unexpired and belong to the key. ACME is turned
// off, so that a renewal does not replace the upload.
func (m *Manager) Upload(ctx context.Context, chain, key []byte) (Info, error) {
	signer, err := parseKey(key)
	if err != nil {
		return Info{}, err
	}
	p, err := checkChain(chain, signer, m.now())
	if err != nil {
		return Info{}, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	s := m.s
	s.Active, s.Source, s.ACME = &p, SourceUpload, s.ACME.off()
	return m.commit(ctx, s)
}

// Request makes a new P-256 key and a certificate signing request for names,
// the first of them the common name. It replaces a request still waiting (D55).
func (m *Manager) Request(ctx context.Context, names []string) ([]byte, error) {
	key, der, names, err := newRequest(names)
	if err != nil {
		return nil, err
	}
	keyPEM, err := encodeKey(key)
	if err != nil {
		return nil, err
	}
	csr := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})

	m.mu.Lock()
	defer m.mu.Unlock()

	s := m.s
	s.Pending = &pending{Names: names, Key: keyPEM, CSR: csr, Since: m.now().UTC()}
	if perr := m.persist(ctx, s); perr != nil {
		return nil, perr
	}
	return slices.Clone(csr), nil
}

// newRequest makes a new key and a DER certificate signing request for names,
// which are returned normalized.
func newRequest(names []string) (key *ecdsa.PrivateKey, csr []byte, norm []string, err error) {
	tmpl, norm, err := csrTemplate(names)
	if err != nil {
		return nil, nil, nil, err
	}
	if key, err = newRequestKey(); err != nil {
		return nil, nil, nil, err
	}
	if csr, err = x509.CreateCertificateRequest(rand.Reader, tmpl, key); err != nil {
		return nil, nil, nil, fmt.Errorf("certs: sign request: %w", err)
	}
	return key, csr, norm, nil
}

// newRequestKey makes a P-256 key.
func newRequestKey() (*ecdsa.PrivateKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("certs: generate key: %w", err)
	}
	return key, nil
}

// csrTemplate checks names and puts them into a request template. The
// normalized names are returned for the record of the request.
func csrTemplate(names []string) (*x509.CertificateRequest, []string, error) {
	if len(names) == 0 {
		return nil, nil, invalid("a request needs at least one name")
	}
	tmpl := &x509.CertificateRequest{}
	var norm []string
	seen := map[string]bool{}
	for _, n := range names {
		if ip := net.ParseIP(n); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			dns, err := certName(n)
			if err != nil {
				return nil, nil, err
			}
			n = dns
			tmpl.DNSNames = append(tmpl.DNSNames, n)
		}
		if seen[n] {
			return nil, nil, invalid("the name %q is listed twice", n)
		}
		seen[n] = true
		norm = append(norm, n)
	}
	// ub-common-name: a longer first name lives in the SANs only.
	if len(norm[0]) <= maxCommonName {
		tmpl.Subject = pkix.Name{CommonName: norm[0]}
	}
	return tmpl, norm, nil
}

// maxCommonName is the longest common name RFC 5280 allows.
const maxCommonName = 64

// certName normalizes a DNS name for a certificate: one trailing dot dropped,
// lower case, every label 1 to 63 letters, digits or hyphens (not at either
// end), at most 253 characters. A wildcard is allowed as the whole first label.
func certName(s string) (string, error) {
	n := strings.ToLower(strings.TrimSuffix(s, "."))
	if n == "" || len(n) > 253 {
		return "", invalid("%q is neither a DNS name nor an IP address", s)
	}
	for i, label := range strings.Split(n, ".") {
		if i == 0 && label == "*" {
			continue
		}
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", invalid("%q is neither a DNS name nor an IP address", s)
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return "", invalid("%q is neither a DNS name nor an IP address", s)
			}
		}
	}
	return n, nil
}

// Pending describes the request waiting for a certificate, if there is one.
func (m *Manager) Pending() (names []string, csr []byte, since time.Time, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	p := m.s.Pending
	if p == nil {
		return nil, nil, time.Time{}, false
	}
	return slices.Clone(p.Names), slices.Clone(p.CSR), p.Since, true
}

// Complete serves chain, which a CA made for the waiting request. The leaf
// must belong to the request's key. The request is cleared and ACME is turned
// off (D55).
func (m *Manager) Complete(ctx context.Context, chain []byte) (Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	p := m.s.Pending
	if p == nil {
		return Info{}, invalid("no request is waiting for a certificate")
	}
	signer, err := parseKey(p.Key)
	if err != nil {
		return Info{}, err
	}
	pr, err := checkChain(chain, signer, m.now())
	if err != nil {
		return Info{}, err
	}
	s := m.s
	s.Active, s.Source, s.Pending, s.ACME = &pr, SourceRequest, nil, s.ACME.off()
	return m.commit(ctx, s)
}

// DropRequest forgets the waiting request and its key (D55).
func (m *Manager) DropRequest(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	s := m.s
	s.Pending = nil
	return m.persist(ctx, s)
}

// Reset goes back to the self-signed certificate and turns ACME off (D55).
func (m *Manager) Reset(ctx context.Context) (Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	s := m.s
	s.Active, s.Source, s.ACME = nil, SourceSelfSigned, s.ACME.off()
	return m.commit(ctx, s)
}

// parseKey reads a PEM private key in PKCS#1, PKCS#8 or SEC1 form.
func parseKey(keyPEM []byte) (crypto.Signer, error) {
	// Skip blocks like "EC PARAMETERS", which openssl writes in front of the key.
	var block *pem.Block
	for rest := keyPEM; ; {
		block, rest = pem.Decode(rest)
		if block == nil {
			return nil, invalid("the private key is not PEM")
		}
		if strings.HasSuffix(block.Type, "PRIVATE KEY") {
			break
		}
	}
	var (
		k   any
		err error
	)
	switch block.Type {
	case "RSA PRIVATE KEY":
		k, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	case "EC PRIVATE KEY":
		k, err = x509.ParseECPrivateKey(block.Bytes)
	case "PRIVATE KEY":
		k, err = x509.ParsePKCS8PrivateKey(block.Bytes)
	default:
		return nil, invalid("a %q block is not a private key", block.Type)
	}
	if err != nil {
		return nil, invalid("the private key cannot be read: %v", err)
	}
	switch k := k.(type) {
	case *ecdsa.PrivateKey:
		if c := k.Curve; c != elliptic.P256() && c != elliptic.P384() {
			return nil, invalid("the key is on curve %s, only P-256 and P-384 are accepted", c.Params().Name)
		}
		return k, nil
	case *rsa.PrivateKey:
		if bits := k.N.BitLen(); bits < minRSABits {
			return nil, invalid("the RSA key has %d bits, at least %d are needed", bits, minRSABits)
		}
		return k, nil
	}
	return nil, invalid("only ECDSA and RSA keys are accepted")
}

// encodeKey is the stored form of a key: PKCS#8 PEM.
func encodeKey(k crypto.Signer) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return nil, fmt.Errorf("certs: encode key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// checkChain parses chain and makes the pair to store: the leaf must be
// unexpired at now and carry the public key of signer.
func checkChain(chain []byte, signer crypto.Signer, now time.Time) (pair, error) {
	var out []byte
	var leaf *x509.Certificate
	for rest := chain; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return pair{}, invalid("a certificate cannot be read: %v", err)
		}
		if leaf == nil {
			leaf = c
		}
		out = append(out, pemCert(block.Bytes)...)
	}
	if leaf == nil {
		return pair{}, invalid("the chain holds no certificate")
	}
	if now.After(leaf.NotAfter) {
		return pair{}, invalid("the certificate expired on %s", leaf.NotAfter.UTC().Format(time.RFC3339))
	}
	pub, ok := signer.Public().(interface{ Equal(crypto.PublicKey) bool })
	if !ok || !pub.Equal(leaf.PublicKey) {
		return pair{}, invalid("the first certificate does not belong to the private key")
	}
	key, err := encodeKey(signer)
	if err != nil {
		return pair{}, err
	}
	return pair{Chain: out, Key: key}, nil
}
