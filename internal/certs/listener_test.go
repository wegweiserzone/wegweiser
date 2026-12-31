package certs_test

import (
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/certs"
	"github.com/wegweiserzone/wegweiser/internal/proxy"
)

func TestListenServesTLSAndPlainOnOnePort(t *testing.T) {
	t.Parallel()

	m, err := certs.Open(t.Context(), openStore(t), "", time.Now)
	if err != nil {
		t.Fatalf("certs.Open: %v", err)
	}
	inner, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	srv := &http.Server{
		Handler: certs.Redirecting(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}), new(proxy.List)),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		if serr := srv.Serve(certs.Listen(inner, m.TLSConfig())); !errors.Is(serr, http.ErrServerClosed) {
			t.Errorf("Serve: %v", serr)
		}
	}()
	t.Cleanup(func() { _ = srv.Close() })
	addr := inner.Addr().String()

	// Verification is off because the point here is the protocol sniffing.
	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
		DisableKeepAlives: true,
		ForceAttemptHTTP2: true,
	}}
	for _, scheme := range []string{"https", "http"} {
		resp, gerr := client.Get(scheme + "://" + addr + "/")
		if gerr != nil {
			t.Fatalf("%s: %v", scheme, gerr)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: status = %d, want 200", scheme, resp.StatusCode)
		}
		if scheme == "https" && resp.ProtoMajor != 2 {
			t.Errorf("https spoke HTTP/%d, want 2", resp.ProtoMajor)
		}
	}
}

func TestPlainFromElsewhereIsRedirected(t *testing.T) {
	t.Parallel()

	h := certs.Redirecting(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the handler was reached")
	}), new(proxy.List))
	r := httptest.NewRequest(http.MethodGet, "/api/v1/zones?x=1", http.NoBody)
	r.Host = "host:8053"
	r.RemoteAddr = "192.0.2.1:5000"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if w.Code != http.StatusPermanentRedirect {
		t.Errorf("status = %d, want 308", w.Code)
	}
	if got, want := w.Header().Get("Location"), "https://host:8053/api/v1/zones?x=1"; got != want {
		t.Errorf("Location = %q, want %q", got, want)
	}
}

// A proxy that ends the TLS and passes a request on in the clear is served once
// it is named. Before that the redirect would send the browser back to it, over
// and over, so it is told what is missing instead
// (docs/decisions/d68-a-proxy-is-believed-when-it-is-named.md).
func TestPlainThroughAProxy(t *testing.T) {
	t.Parallel()

	proxies := new(proxy.List)
	proxies.SetProxies([]netip.Prefix{netip.MustParsePrefix("192.0.2.5/32")})
	h := certs.Redirecting(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), proxies)

	for _, tt := range []struct {
		name, from, client, proto string
		want                      int
		says                      string
	}{
		{"named, reached over HTTPS", "192.0.2.5", "198.51.100.7", "https", http.StatusNoContent, ""},
		{"named, reached over HTTP", "192.0.2.5", "198.51.100.7", "http", http.StatusPermanentRedirect, ""},
		{"named, not saying how it was reached", "192.0.2.5", "198.51.100.7", "", http.StatusForbidden, "X-Forwarded-Proto"},
		{"named, and nothing passed on", "192.0.2.5", "", "", http.StatusPermanentRedirect, ""},
		{"not named, reached over HTTPS", "192.0.2.6", "198.51.100.7", "https", http.StatusForbidden, "Add 192.0.2.6"},
		{"not named, reached over HTTP", "192.0.2.6", "198.51.100.7", "http", http.StatusPermanentRedirect, ""},
		{"not named, claiming to be", "192.0.2.6", "192.0.2.5", "https", http.StatusForbidden, "Add 192.0.2.6"},
		{"not named, on this machine", "127.0.0.1", "198.51.100.7", "https", http.StatusNoContent, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/session", http.NoBody)
			r.RemoteAddr = tt.from + ":5000"
			if tt.client != "" {
				r.Header.Set("X-Forwarded-For", tt.client)
			}
			if tt.proto != "" {
				r.Header.Set("X-Forwarded-Proto", tt.proto)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tt.want || !strings.Contains(w.Body.String(), tt.says) {
				t.Errorf("answered %d %q, want %d mentioning %q", w.Code, w.Body, tt.want, tt.says)
			}
		})
	}
}

func TestAnOpenPathIsReadOverPlainFromAnywhere(t *testing.T) {
	t.Parallel()

	tests := []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/api/v1/healthz", http.StatusNoContent},
		{http.MethodHead, "/api/v1/healthz", http.StatusNoContent},
		{http.MethodPost, "/api/v1/healthz", http.StatusPermanentRedirect},
		{http.MethodGet, "/api/v1/healthz/", http.StatusPermanentRedirect},
		{http.MethodGet, "/api/v1/zones", http.StatusPermanentRedirect},
	}
	h := certs.Redirecting(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), new(proxy.List), "/api/v1/healthz")
	for _, tt := range tests {
		r := httptest.NewRequest(tt.method, tt.path, http.NoBody)
		r.Host = "host:8053"
		r.RemoteAddr = "192.0.2.1:5000"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tt.want {
			t.Errorf("%s %s: status = %d, want %d", tt.method, tt.path, w.Code, tt.want)
		}
	}
}

func TestPlainFromLoopbackIsServed(t *testing.T) {
	t.Parallel()

	for _, from := range []string{"127.0.0.1:5000", "[::1]:5000"} {
		t.Run(from, func(t *testing.T) {
			t.Parallel()
			h := certs.Redirecting(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}), new(proxy.List))
			r := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
			r.RemoteAddr = from
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusNoContent {
				t.Errorf("status = %d, want the handler's 204", w.Code)
			}
		})
	}
}

func TestASilentConnectionDoesNotHoldUpOthers(t *testing.T) {
	t.Parallel()

	m, err := certs.Open(t.Context(), openStore(t), "", time.Now)
	if err != nil {
		t.Fatalf("certs.Open: %v", err)
	}
	inner, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	ln := certs.Listen(inner, m.TLSConfig())
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go func() {
				// The handshake is driven by the first read.
				if _, rerr := c.Read(make([]byte, 1)); rerr != nil {
					_ = c.Close()
					return
				}
				_ = c.Close()
			}()
		}
	}()

	silent, err := net.Dial("tcp", inner.Addr().String())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = silent.Close() })

	done := make(chan error, 1)
	go func() {
		c, derr := tls.Dial("tcp", inner.Addr().String(), &tls.Config{InsecureSkipVerify: true})
		if derr == nil {
			_ = c.Close()
		}
		done <- derr
	}()
	select {
	case derr := <-done:
		if derr != nil {
			t.Fatalf("handshake: %v", derr)
		}
	case <-time.After(time.Second):
		t.Fatal("a silent connection held up the next one")
	}
}

func TestCloseUnblocksAccept(t *testing.T) {
	t.Parallel()

	m, err := certs.Open(t.Context(), openStore(t), "", time.Now)
	if err != nil {
		t.Fatalf("certs.Open: %v", err)
	}
	inner, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	ln := certs.Listen(inner, m.TLSConfig())

	got := make(chan error, 1)
	go func() {
		_, aerr := ln.Accept()
		got <- aerr
	}()
	time.Sleep(50 * time.Millisecond)
	if cerr := ln.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	select {
	case aerr := <-got:
		if !errors.Is(aerr, net.ErrClosed) {
			t.Errorf("Accept after Close = %v, want net.ErrClosed", aerr)
		}
	case <-time.After(time.Second):
		t.Fatal("Accept still blocked after Close")
	}
}

// temporaryError is what a listener returns when it runs out of descriptors.
type temporaryError struct{}

func (temporaryError) Error() string   { return "too many open files" }
func (temporaryError) Temporary() bool { return true }

// flaky fails once with a temporary error, then hands out one connection, then
// blocks until closed.
type flaky struct {
	net.Listener
	step int
	conn net.Conn
	stop chan struct{}
}

func (f *flaky) Accept() (net.Conn, error) {
	f.step++
	switch f.step {
	case 1:
		return nil, temporaryError{}
	case 2:
		return f.conn, nil
	}
	<-f.stop
	return nil, net.ErrClosed
}

func (f *flaky) Close() error { close(f.stop); return nil }

func TestATemporaryAcceptErrorIsNotFinal(t *testing.T) {
	t.Parallel()

	m, err := certs.Open(t.Context(), openStore(t), "", time.Now)
	if err != nil {
		t.Fatalf("certs.Open: %v", err)
	}
	server, client := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	ln := certs.Listen(&flaky{conn: server, stop: make(chan struct{})}, m.TLSConfig())
	t.Cleanup(func() { _ = ln.Close() })

	if _, aerr := ln.Accept(); aerr == nil {
		t.Fatal("the temporary error was swallowed")
	}
	go func() {
		if _, werr := client.Write([]byte("GET")); werr != nil {
			_ = client.Close()
		}
	}()
	c, aerr := ln.Accept()
	if aerr != nil {
		t.Fatalf("Accept after a temporary error: %v", aerr)
	}
	_ = c.Close()
}

func TestPlainWithoutAHostIsRefused(t *testing.T) {
	t.Parallel()

	h := certs.Redirecting(http.NotFoundHandler(), new(proxy.List))
	r := httptest.NewRequest(http.MethodGet, "//evil.example/x", http.NoBody)
	r.Host = ""
	r.RemoteAddr = "192.0.2.1:5000"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest || w.Header().Get("Location") != "" {
		t.Errorf("status = %d, Location = %q, want 400 and none", w.Code, w.Header().Get("Location"))
	}
}
