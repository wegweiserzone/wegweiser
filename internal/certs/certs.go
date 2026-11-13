// Package certs is the certificate the API serves (D55).
//
// Every member makes a self-signed certificate for itself the first time it
// starts, keeps it in its node-local settings, and serves it until an
// operator replaces it. The certificate never leaves the node: it is not
// replicated and not part of an export, so a pin on one member's fingerprint
// stays valid across restarts and says nothing about any other member.
//
// The [Manager] hands the current certificate to the TLS stack through
// [Manager.GetCertificate], so replacing it needs no restart.
package certs

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/store"
)

// settingKey is the node-local setting that holds the persisted state.
const settingKey = "tls"

// Source says where the served certificate came from.
type Source string

// The sources a certificate can have.
const (
	SourceSelfSigned Source = "selfSigned"
	SourceUpload     Source = "upload"
	SourceRequest    Source = "request"
	SourceACME       Source = "acme"
)

// Info describes the certificate being served. It never carries a key.
type Info struct {
	Source      Source
	Names       []string
	Issuer      string
	NotBefore   time.Time
	NotAfter    time.Time
	Fingerprint string
}

// pair is a PEM certificate chain with its PEM private key.
type pair struct {
	Chain []byte `json:"chain"`
	Key   []byte `json:"key"`
}

// pending and acmeState are filled in by the request and ACME paths.
type (
	pending   struct{}
	acmeState struct{}
)

// state is what is persisted under [settingKey]. A nil Active means the
// self-signed pair is the one served.
type state struct {
	SelfSigned pair       `json:"selfSigned"`
	Active     *pair      `json:"active,omitempty"`
	Source     Source     `json:"source"`
	Pending    *pending   `json:"pending,omitempty"`
	ACME       *acmeState `json:"acme,omitempty"`
}

// Manager owns the certificate and serves it to the TLS stack.
type Manager struct {
	st      store.Store
	current atomic.Pointer[tls.Certificate]
	info    atomic.Pointer[Info]
}

// Open loads the persisted state, or makes the self-signed certificate and
// stores it. listen is the API's listen address; a specific IP in it becomes a
// name of the certificate.
func Open(ctx context.Context, st store.Store, listen string, now func() time.Time) (*Manager, error) {
	m := &Manager{st: st}

	raw, err := st.NodeSetting(ctx, settingKey)
	if err != nil {
		return nil, fmt.Errorf("certs: read state: %w", err)
	}

	var s state
	if raw != nil {
		if uerr := json.Unmarshal(raw, &s); uerr != nil {
			return nil, fmt.Errorf("certs: decode state: %w", uerr)
		}
	} else {
		self, serr := newSelfSigned(listen, now())
		if serr != nil {
			return nil, serr
		}
		s = state{SelfSigned: self, Source: SourceSelfSigned}
		raw, err = json.Marshal(s)
		if err != nil {
			return nil, fmt.Errorf("certs: encode state: %w", err)
		}
		uerr := st.Update(ctx, func(tx store.Tx) error {
			return tx.PutNodeSetting(ctx, settingKey, raw)
		})
		if uerr != nil {
			return nil, fmt.Errorf("certs: store state: %w", uerr)
		}
	}

	if lerr := m.load(s); lerr != nil {
		return nil, lerr
	}
	return m, nil
}

// load makes the active pair of s the one being served.
func (m *Manager) load(s state) error {
	p, source := s.SelfSigned, SourceSelfSigned
	if s.Active != nil {
		p, source = *s.Active, s.Source
	}

	cert, err := tls.X509KeyPair(p.Chain, p.Key)
	if err != nil {
		return fmt.Errorf("certs: load certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return fmt.Errorf("certs: parse certificate: %w", err)
	}
	cert.Leaf = leaf

	names := append([]string{}, leaf.DNSNames...)
	for _, ip := range leaf.IPAddresses {
		names = append(names, ip.String())
	}
	m.info.Store(&Info{
		Source:      source,
		Names:       names,
		Issuer:      leaf.Issuer.String(),
		NotBefore:   leaf.NotBefore,
		NotAfter:    leaf.NotAfter,
		Fingerprint: Fingerprint(leaf),
	})
	m.current.Store(&cert)
	return nil
}

// GetCertificate serves the current certificate. It is meant for
// [tls.Config.GetCertificate].
func (m *Manager) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c := m.current.Load()
	if c == nil {
		return nil, errors.New("certs: no certificate")
	}
	return c, nil
}

// Current describes the certificate being served.
func (m *Manager) Current() Info {
	return *m.info.Load()
}

// Fingerprint is "sha256:" and the lowercase hex SHA-256 of the leaf's DER
// SubjectPublicKeyInfo. It is over the key, not the certificate, so a renewal
// that keeps the key keeps the pin.
func Fingerprint(leaf *x509.Certificate) string {
	sum := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// pemCert encodes one DER certificate.
func pemCert(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
