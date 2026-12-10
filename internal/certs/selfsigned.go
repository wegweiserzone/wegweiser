package certs

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"time"
)

// Apple's platforms refuse a TLS server certificate valid for more than 825
// days, even one the user has chosen to trust. The self-signed one stays under
// that and is renewed under its own key, so a pin on it holds (D56).
const (
	selfSignedLifetime = 800 * 24 * time.Hour
	appleLimit         = 825 * 24 * time.Hour
)

// newSelfSigned makes the certificate a member serves until it is given
// another: ECDSA P-256, for the machine's own names.
func newSelfSigned(listen string, now time.Time) (pair, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return pair{}, fmt.Errorf("certs: generate key: %w", err)
	}

	dns := []string{"localhost"}
	// A machine without a hostname still gets a certificate.
	if host, herr := os.Hostname(); herr == nil && host != "" && host != "localhost" {
		dns = append(dns, host)
	}
	ips := []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}
	if host, _, serr := net.SplitHostPort(listen); serr == nil {
		if ip := net.ParseIP(host); ip != nil && !ip.IsUnspecified() && !ip.IsLoopback() {
			ips = append(ips, ip)
		}
	}

	chain, err := selfSign(key, dns, ips, now)
	if err != nil {
		return pair{}, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return pair{}, fmt.Errorf("certs: encode key: %w", err)
	}
	return pair{
		Chain: chain,
		Key:   pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
	}, nil
}

// renewedSelfSigned is p signed again under the same key and names once two
// thirds of its lifetime are over, or at once when it is longer than Apple
// accepts, as the ten-year ones made before were. due is false when p stays.
func renewedSelfSigned(p pair, now time.Time) (_ pair, due bool, _ error) {
	cert, err := tls.X509KeyPair(p.Chain, p.Key)
	if err != nil {
		return pair{}, false, fmt.Errorf("certs: load self-signed certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return pair{}, false, fmt.Errorf("certs: parse self-signed certificate: %w", err)
	}
	life := leaf.NotAfter.Sub(leaf.NotBefore)
	if life <= appleLimit && now.Before(leaf.NotBefore.Add(life*2/3)) {
		return p, false, nil
	}
	key, ok := cert.PrivateKey.(*ecdsa.PrivateKey)
	if !ok {
		return pair{}, false, errors.New("certs: the self-signed key is not ECDSA")
	}
	chain, err := selfSign(key, leaf.DNSNames, leaf.IPAddresses, now)
	if err != nil {
		return pair{}, false, err
	}
	return pair{Chain: chain, Key: p.Key}, true, nil
}

// selfSign makes the PEM certificate for key and the names, valid from now.
func selfSign(key *ecdsa.PrivateKey, dns []string, ips []net.IP, now time.Time) ([]byte, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, fmt.Errorf("certs: serial number: %w", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "wegweiser"},
		// A minute back, so a client whose clock runs slightly behind accepts it.
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(selfSignedLifetime),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dns,
		IPAddresses:           ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("certs: sign certificate: %w", err)
	}
	return pemCert(der), nil
}
