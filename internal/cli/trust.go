package cli

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/certs"
)

// The environment variable naming the fingerprint to trust, and the file the
// ones a person confirmed are kept in, beside the sessions (D55).
const (
	fingerprintEnv   = "WEG_FINGERPRINT"
	fingerprintsFile = "fingerprints.json"
)

// heldPins is the file: one key fingerprint per server address.
type heldPins struct {
	Servers map[string]string `json:"servers"`
}

// pinsPath is the file the pins are kept in, in the directory the sessions are.
func (o *options) pinsPath() (string, error) {
	p, err := o.sessionsPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(p), fingerprintsFile), nil
}

// readPins reads the file, which is empty when there is none.
func (o *options) readPins() (heldPins, string, error) {
	held := heldPins{Servers: map[string]string{}}
	path, err := o.pinsPath()
	if err != nil {
		return held, "", err
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return held, path, nil
	}
	if err != nil {
		return held, path, fmt.Errorf("read the fingerprints weg kept: %w", err)
	}
	if err := json.Unmarshal(raw, &held); err != nil {
		return held, path, fmt.Errorf("%s is not a file weg wrote: %w", path, err)
	}
	if held.Servers == nil {
		held.Servers = map[string]string{}
	}
	return held, path, nil
}

// writePins replaces the file with what is held.
func writePins(path string, held heldPins) error {
	raw, err := json.MarshalIndent(held, "", "  ")
	if err != nil {
		return err
	}
	return writePrivate(path, append(raw, '\n'))
}

// trusted is the TLS configuration for a server (D55). The chain is verified
// against roots (nil is the system's) for the name that was dialled, and only
// when that fails is the leaf's key compared with the pin. Verification is done
// here, because switching off the standard one is what lets a pin stand in for
// it; an empty pin matches nothing, so no path ends in a connection that is
// neither verified nor pinned. named is the flag or variable the pin came from,
// empty when it was kept in the file, so that a refusal says where to change it.
func trusted(server, pin, named string, roots *x509.CertPool) *tls.Config {
	host := hostOf(server)
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: host,
		//nolint:gosec // G402: VerifyConnection below verifies the chain itself, or demands the pinned key
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if verifyChain(cs, host, roots) == nil {
				return nil
			}
			if len(cs.PeerCertificates) == 0 {
				return &declinedError{msg: server + " presented no certificate"}
			}
			presented := certs.Fingerprint(cs.PeerCertificates[0])
			if pin != "" && presented == pin {
				return nil
			}
			return &declinedError{msg: refusal(server, presented, pin, named)}
		},
	}
}

// declinedError is an answer weg declined: a certificate it does not trust, or
// a redirect it will not follow. It is a type of its own so that the client can
// tell it from a server that did not answer.
type declinedError struct{ msg string }

func (e *declinedError) Error() string { return e.msg }

// refusal says which key was presented, which one was pinned and where from,
// and how to go on.
func refusal(server, presented, pin, named string) string {
	compare := "Compare the fingerprint with the one the server logged at start, or with its Certificate page"
	switch {
	case pin == "":
		return fmt.Sprintf("the certificate at %s is not vouched for by any root, and no key is pinned for it. "+
			"It presents the key %s. %s, then pass it with --fingerprint or $%s",
			server, presented, compare, fingerprintEnv)
	case named != "":
		return fmt.Sprintf("the certificate at %s presents the key %s, not the %s named by %s. %s. To trust "+
			"the new key, name it with --fingerprint or $%s instead",
			server, presented, pin, named, compare, fingerprintEnv)
	}
	return fmt.Sprintf("the certificate at %s presents the key %s, not the %s kept for it in %s. %s. To trust "+
		"the new key, pass it with --fingerprint or $%s, or remove the entry for this server from that file",
		server, presented, pin, fingerprintsFile, compare, fingerprintEnv)
}

// checkPin turns what a person typed as a fingerprint into the form
// certs.Fingerprint produces, or refuses it.
func checkPin(v string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	digits, ok := strings.CutPrefix(v, "sha256:")
	if _, err := hex.DecodeString(digits); !ok || err != nil || len(digits) != 64 {
		return "", usageError{fmt.Errorf(
			"%q is not a key fingerprint: it is sha256: and 64 hexadecimal digits, as the server logs it at start", v)}
	}
	return v, nil
}

// namedPin is the fingerprint a flag or the environment names, and which of
// the two.
func (f *clientFlags) namedPin() (pin, named string) {
	if f.fingerprint != "" {
		return f.fingerprint, "--fingerprint"
	}
	return os.Getenv(fingerprintEnv), "$" + fingerprintEnv
}

// verifyChain is what the standard verification would have done.
func verifyChain(cs tls.ConnectionState, host string, roots *x509.CertPool) error {
	if len(cs.PeerCertificates) == 0 {
		return errors.New("the server presented no certificate")
	}
	intermediates := x509.NewCertPool()
	for _, c := range cs.PeerCertificates[1:] {
		intermediates.AddCert(c)
	}
	_, err := cs.PeerCertificates[0].Verify(x509.VerifyOptions{
		Roots: roots, Intermediates: intermediates, DNSName: host,
	})
	return err
}

// hostOf is the name or address a server URL is dialled at.
func hostOf(server string) string {
	u, err := url.Parse(server)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// probe connects once to see whether the chain verifies and which key the
// server holds. Nothing is sent.
func probe(ctx context.Context, server string, roots *x509.CertPool) (fingerprint string, verified bool, err error) {
	u, err := url.Parse(server)
	if err != nil {
		return "", false, err
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	host := u.Hostname()
	// The handshake verifies as usual. A chain that does not verify still
	// hands over what the server presented, inside the error.
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host, RootCAs: roots}
	conn, err := (&tls.Dialer{NetDialer: &net.Dialer{Timeout: 10 * time.Second}, Config: cfg}).
		DialContext(ctx, "tcp", net.JoinHostPort(host, port))
	if unverified := (*tls.CertificateVerificationError)(nil); errors.As(err, &unverified) {
		if len(unverified.UnverifiedCertificates) == 0 {
			return "", false, err
		}
		return certs.Fingerprint(unverified.UnverifiedCertificates[0]), false, nil
	}
	if err != nil {
		return "", false, err
	}
	tc, ok := conn.(*tls.Conn)
	if !ok {
		return "", false, errors.Join(errors.New("the connection is not TLS"), conn.Close())
	}
	peers := tc.ConnectionState().PeerCertificates
	if len(peers) == 0 {
		return "", false, errors.Join(errors.New("the server presented no certificate"), conn.Close())
	}
	return certs.Fingerprint(peers[0]), true, conn.Close()
}

// transport is how to reach the server: the default for plain HTTP, and for
// HTTPS one that trusts the system's roots or a pinned key. The pin is the
// flag's or the environment's, else the one kept for this server. Without a
// pin, a certificate the roots do not verify is put to the person once, and
// the answer is kept.
func (f *clientFlags) transport(server string) (http.RoundTripper, error) {
	u, err := url.Parse(server)
	if err != nil {
		return nil, fmt.Errorf("%q is not an address: %w", server, err)
	}
	if u.Scheme != "https" {
		return http.DefaultTransport, nil
	}
	if u.Hostname() == "" {
		return nil, usageError{fmt.Errorf("%q names no host", server)}
	}
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("the default HTTP transport is not an *http.Transport")
	}
	tr := base.Clone()

	held, path := heldPins{}, ""
	pin, named := f.namedPin()
	if pin != "" {
		if pin, err = checkPin(pin); err != nil {
			return nil, err
		}
	} else {
		// Read only when no pin is named, so that a corrupt file cannot block a
		// command that says which key to trust.
		if held, path, err = f.opts.readPins(); err != nil {
			return nil, err
		}
		pin, named = held.Servers[server], ""
	}
	// Behind a proxy the probe would dial past it, so there it is left out and
	// the request itself reports the key it is shown, with the same advice. A
	// shell completing a command has nobody to ask, so there the request fails.
	if pin == "" && !f.opts.completing && !proxied(tr, u) {
		ctx := f.opts.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		// A probe that fails is left to the request, which fails the same way
		// and says so with the advice. An interrupt is not.
		fp, verified, perr := probe(ctx, server, f.roots)
		if errors.Is(perr, context.Canceled) {
			return nil, perr
		}
		if perr == nil && !verified {
			action := fmt.Sprintf("trust the certificate of %s, whose key has the fingerprint %s. "+
				"Compare it with the one the server logged at start, or its Certificate page; trust it", server, fp)
			if cerr := confirm(f.opts, action); cerr != nil {
				if errors.Is(cerr, errCancelled) {
					return nil, cerr
				}
				return nil, usageError{fmt.Errorf(
					"%s presents a certificate no root vouches for, with the key fingerprint %s. "+
						"Compare it with the one the server logged at start, or its Certificate page, "+
						"and then pass it with --fingerprint or $%s", server, fp, fingerprintEnv)}
			}
			pin = fp
			held.Servers[server] = fp
			if werr := writePins(path, held); werr != nil {
				return nil, werr
			}
		}
	}
	tr.TLSClientConfig = trusted(server, pin, named, f.roots)
	return tr, nil
}

// proxied says whether a request to u goes through a proxy. A proxy setting
// that cannot be read counts, because the request will report it.
func proxied(tr *http.Transport, u *url.URL) bool {
	if tr.Proxy == nil {
		return false
	}
	p, err := tr.Proxy(&http.Request{URL: u})
	return err != nil || p != nil
}
