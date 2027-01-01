package certs

import (
	"bufio"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/proxy"
)

// tlsHandshake is the first byte of a TLS record carrying a handshake, which is
// what every ClientHello starts with. No HTTP request line starts with it.
const tlsHandshake = 0x16

// sniffTimeout bounds how long a connection may stay silent before the
// listener gives up on telling TLS from plain HTTP. It matches the API's
// header timeout: a client that sends nothing is not owed more than a client
// that sends half a request.
const sniffTimeout = 10 * time.Second

// TLSConfig is what the API's listener serves under: the current certificate
// at every handshake, TLS 1.2 or later, and HTTP/2 offered. Without NextProtos
// [http.Server.Serve] on a custom listener never speaks HTTP/2.
func (m *Manager) TLSConfig() *tls.Config {
	return &tls.Config{
		GetCertificate: m.GetCertificate,
		MinVersion:     tls.VersionTLS12,
		NextProtos:     []string{"h2", "http/1.1"},
	}
}

// Listen makes inner answer both protocols on one port (D55): a connection
// whose first byte starts a TLS handshake is served TLS under cfg, any other is
// handed on as it came. Each connection is looked at in its own goroutine, so
// one that never sends anything holds up nobody but itself, for [sniffTimeout].
func Listen(inner net.Listener, cfg *tls.Config) net.Listener {
	l := &listener{
		Listener: inner,
		cfg:      cfg,
		conns:    make(chan net.Conn),
		errs:     make(chan error),
		done:     make(chan struct{}),
		pending:  map[net.Conn]struct{}{},
	}
	go l.loop()
	return l
}

type listener struct {
	net.Listener
	cfg   *tls.Config
	conns chan net.Conn
	errs  chan error // inner.Accept failures, handed on one at a time
	done  chan struct{}

	mu      sync.Mutex
	err     error
	pending map[net.Conn]struct{} // connections still being sniffed
	closed  bool
}

// fail records why the listener stopped for good and wakes Accept. The first
// reason stays. Only a closed listener stops it: any other Accept error is
// handed on and the loop goes on, so a temporary one (descriptor exhaustion)
// is retried by [http.Server.Serve] and the listener recovers.
func (l *listener) fail(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err == nil {
		l.err = err
		close(l.done)
	}
}

func (l *listener) loop() {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				l.fail(err)
				return
			}
			select {
			case l.errs <- err:
				continue
			case <-l.done:
				return
			}
		}
		if !l.track(c) {
			_ = c.Close()
			return
		}
		go l.sniff(c)
	}
}

// track notes c as being sniffed, unless the listener is already closed.
func (l *listener) track(c net.Conn) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return false
	}
	l.pending[c] = struct{}{}
	return true
}

func (l *listener) sniff(c net.Conn) {
	r := bufio.NewReaderSize(c, 1)
	var first []byte
	err := c.SetReadDeadline(time.Now().Add(sniffTimeout))
	if err == nil {
		first, err = r.Peek(1)
	}
	l.mu.Lock()
	delete(l.pending, c)
	l.mu.Unlock()
	if err != nil {
		_ = c.Close()
		return
	}
	if c.SetReadDeadline(time.Time{}) != nil {
		_ = c.Close()
		return
	}

	var out net.Conn = &peeked{Conn: c, r: r}
	if first[0] == tlsHandshake {
		out = tls.Server(out, l.cfg)
	}
	select {
	case l.conns <- out:
	case <-l.done:
		_ = out.Close()
	}
}

// Accept returns the next connection, whichever protocol it speaks.
func (l *listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case err := <-l.errs:
		return nil, err
	case <-l.done:
		l.mu.Lock()
		defer l.mu.Unlock()
		return nil, l.err
	}
}

// Close stops accepting and drops the connections not yet told apart.
func (l *listener) Close() error {
	l.mu.Lock()
	l.closed = true
	for c := range l.pending {
		_ = c.Close()
	}
	l.mu.Unlock()
	l.fail(net.ErrClosed)
	return l.Listener.Close()
}

// peeked gives back the byte that was read to tell the protocols apart.
type peeked struct {
	net.Conn
	r *bufio.Reader
}

func (p *peeked) Read(b []byte) (int, error) { return p.r.Read(b) }

// Redirecting sends a plain request from another machine to the same address
// over HTTPS, and serves one from this machine as it is (D55). A proxy on the
// same machine keeps working without TLS; nothing else may put a credential on
// the wire in the clear. A GET or HEAD of one of the open paths is served to
// anyone: they need no credential, and a health check that took the redirect
// for an answer would call every member up.
//
// A named proxy that was itself reached over HTTPS is served from anywhere, and
// where a redirect would send the browser back to the proxy it came from, an
// error says what to change instead
// (docs/decisions/d68-a-proxy-is-believed-when-it-is-named.md).
func Redirecting(next http.Handler, proxies *proxy.List, open ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil || readsOpen(r, open) {
			next.ServeHTTP(w, r)
			return
		}
		came := proxies.Read(r)
		switch {
		case came.Peer.IsLoopback(), came.Named && came.Proto == "https":
			next.ServeHTTP(w, r)
		case came.Proto == "https":
			http.Error(w, fmt.Sprintf("%s passes requests on to this server over plain HTTP and is not one of the "+
				"proxies it trusts.\nAdd %[1]s to the trusted proxies, on the settings page or with weg settings set --proxies, "+
				"or have the proxy speak HTTPS to this server.", came.Peer), http.StatusForbidden)
		case came.Named && came.Forwarded() && came.Proto == "":
			http.Error(w, fmt.Sprintf("%s passes requests on to this server over plain HTTP and does not say whether it "+
				"was reached over HTTPS itself.\nHave the proxy set X-Forwarded-Proto.", came.Peer), http.StatusForbidden)
		case r.Host == "":
			http.Error(w, "a request over plain HTTP needs a Host header", http.StatusBadRequest)
		default:
			to := url.URL{Scheme: "https", Host: r.Host, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}
			http.Redirect(w, r, to.String(), http.StatusPermanentRedirect)
		}
	})
}

// readsOpen is whether r only reads one of the open paths.
func readsOpen(r *http.Request, open []string) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	return slices.Contains(open, r.URL.Path)
}
