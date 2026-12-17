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
	"crypto"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"sync"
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

// pending is a request waiting for its certificate: the key made for it stays
// here until a chain for that key comes back.
type pending struct {
	Names []string  `json:"names"`
	Key   []byte    `json:"key"`
	CSR   []byte    `json:"csr"`
	Since time.Time `json:"since"`
}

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
	st  store.Store
	now func() time.Time

	// newCA, after and wake drive [Manager.Run]; the tests replace the first two.
	newCA func(directory string, key crypto.Signer, account string) ca
	after func(time.Duration) <-chan time.Time
	wake  chan struct{}

	// mu serializes changes; s is the state last persisted.
	mu sync.Mutex
	s  state

	current atomic.Pointer[tls.Certificate]
	info    atomic.Pointer[Info]
}

// Open loads the persisted state, or makes the self-signed certificate and
// stores it, and renews the self-signed one when it is due. listen is the API's listen address; a specific IP in it becomes a
// name of the certificate. Stored state it cannot read makes Open fail, and
// the stored bytes stay as they were: a pin is never silently replaced.
func Open(ctx context.Context, st store.Store, listen string, now func() time.Time) (*Manager, error) {
	m := &Manager{st: st, now: now, newCA: newACMEClient, after: time.After, wake: make(chan struct{}, 1)}

	raw, err := st.NodeSetting(ctx, settingKey)
	if err != nil {
		return nil, fmt.Errorf("certs: read state: %w", err)
	}

	var s state
	stored := raw != nil
	if stored {
		if uerr := json.Unmarshal(raw, &s); uerr != nil {
			return nil, unreadable(fmt.Errorf("certs: decode state: %w", uerr))
		}
	} else if s, err = storeFresh(ctx, st, listen, now()); err != nil {
		return nil, err
	}

	cert, info, berr := build(s)
	if berr != nil {
		if !stored {
			return nil, berr
		}
		return nil, unreadable(berr)
	}
	m.s = s
	m.publish(cert, info)
	if rerr := m.renewSelfSigned(ctx); rerr != nil {
		return nil, rerr
	}
	return m, nil
}

// ErrNothingStored is what [Reset] answers for a database without a
// certificate. A member stores one on its first start, so no member has run on
// such a database (docs/decisions/d58-a-member-is-changed-through-its-own-start.md).
var ErrNothingStored = errors.New("certs: no certificate stored")

// Reset puts a new self-signed certificate, under a key no client has pinned
// yet, in place of stored state this member cannot start with. A certificate it
// served, a waiting request and its ACME account go with that state. State it
// can start with is kept, so a reset left in a service's environment does
// nothing at the next start; Reset reports whether it replaced anything. It is
// meant for a member that is stopped, which weg serve is until it has done this.
func Reset(ctx context.Context, st store.Store, listen string, now func() time.Time) (bool, error) {
	raw, err := st.NodeSetting(ctx, settingKey)
	if err != nil {
		return false, fmt.Errorf("certs: read state: %w", err)
	}
	if raw == nil {
		return false, ErrNothingStored
	}
	// Open is the test of what a member can start with, so the two cannot differ.
	if _, err = Open(ctx, st, listen, now); !errors.As(err, new(unreadableError)) {
		return false, err
	}
	if _, err = storeFresh(ctx, st, listen, now()); err != nil {
		return false, err
	}
	return true, nil
}

// storeFresh makes the self-signed certificate a member starts on and stores
// it as the whole of its state.
func storeFresh(ctx context.Context, st store.Store, listen string, now time.Time) (state, error) {
	self, err := newSelfSigned(listen, now)
	if err != nil {
		return state{}, err
	}
	s := state{SelfSigned: self, Source: SourceSelfSigned}
	raw, err := json.Marshal(s)
	if err != nil {
		return state{}, fmt.Errorf("certs: encode state: %w", err)
	}
	if uerr := st.Update(ctx, func(tx store.Tx) error {
		return tx.PutNodeSetting(ctx, settingKey, raw)
	}); uerr != nil {
		return state{}, fmt.Errorf("certs: store state: %w", uerr)
	}
	return s, nil
}

// renewSelfSigned signs the self-signed certificate again under its own key
// when that is due, also while another is served: it is what the member falls
// back to.
func (m *Manager) renewSelfSigned(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	p, due, err := renewedSelfSigned(m.s.SelfSigned, m.now())
	if err != nil {
		return unreadable(err)
	}
	if !due {
		return nil
	}
	s := m.s
	s.SelfSigned = p
	if s.Active == nil {
		_, err = m.commit(ctx, s)
		return err
	}
	return m.persist(ctx, s)
}

// unreadableError is stored state the server cannot start with, and says what
// to do about it. weg certificate reset needs a running server, so it is no way
// out here; a start that calls [Reset] is.
type unreadableError struct{ err error }

func (e unreadableError) Error() string {
	return e.err.Error() + ". The server cannot start with the certificate it stored. " +
		"A start with WEG_RESET_CERTIFICATE=1 in the service's environment, or with " +
		"weg serve --reset-certificate, puts a new self-signed certificate in its place, " +
		"whose key no client has pinned yet"
}

func (e unreadableError) Unwrap() error { return e.err }

func unreadable(err error) error { return unreadableError{err} }

// build makes the served certificate and its description from the active
// pair of s. It refuses an active pair without a known source.
func build(s state) (*tls.Certificate, *Info, error) {
	p, source := s.SelfSigned, SourceSelfSigned
	if s.Active != nil {
		switch s.Source {
		case SourceUpload, SourceRequest, SourceACME:
		default:
			return nil, nil, fmt.Errorf("certs: stored certificate has source %q", s.Source)
		}
		p, source = *s.Active, s.Source
	}

	cert, err := tls.X509KeyPair(p.Chain, p.Key)
	if err != nil {
		return nil, nil, fmt.Errorf("certs: load certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return nil, nil, fmt.Errorf("certs: parse certificate: %w", err)
	}
	cert.Leaf = leaf

	names := append([]string{}, leaf.DNSNames...)
	for _, ip := range leaf.IPAddresses {
		names = append(names, ip.String())
	}
	return &cert, &Info{
		Source:      source,
		Names:       names,
		Issuer:      leaf.Issuer.String(),
		NotBefore:   leaf.NotBefore,
		NotAfter:    leaf.NotAfter,
		Fingerprint: Fingerprint(leaf),
	}, nil
}

// publish makes cert the served one. info goes first, so a reader never sees
// a description older than the certificate.
func (m *Manager) publish(cert *tls.Certificate, info *Info) {
	m.info.Store(info)
	m.current.Store(cert)
}

// persist stores s without changing what is served. The caller holds m.mu.
func (m *Manager) persist(ctx context.Context, s state) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("certs: encode state: %w", err)
	}
	if uerr := m.st.Update(ctx, func(tx store.Tx) error {
		return tx.PutNodeSetting(ctx, settingKey, raw)
	}); uerr != nil {
		return fmt.Errorf("certs: store state: %w", uerr)
	}
	m.s = s
	return nil
}

// commit persists s and then publishes it, so a failed write leaves the served
// certificate unchanged. The caller holds m.mu.
func (m *Manager) commit(ctx context.Context, s state) (Info, error) {
	cert, info, err := build(s)
	if err != nil {
		return Info{}, err
	}
	if perr := m.persist(ctx, s); perr != nil {
		return Info{}, perr
	}
	m.publish(cert, info)
	return *info, nil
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
