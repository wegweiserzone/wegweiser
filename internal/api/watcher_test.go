package api

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
)

// A stream shows who asks for what, and goes on for hours. Revoking the token
// has to end it.
func TestAStreamEndsWithItsToken(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.api.streamBeat = 100 * time.Millisecond

	var minted gen.TokenCreated
	h.decode(h.do(http.MethodPost, "/tokens", gen.CreateToken{
		Name: "a screen on the wall", Scopes: []gen.Scope{gen.ScopeRead},
	}), http.StatusCreated, &minted)
	stays := h.watch("")
	admin := h.token
	h.token = minted.Secret
	goes := h.watch("")
	h.token = admin

	goes.next()
	goes.next() // the first heartbeat, which the token was still good for
	h.decode(h.do(http.MethodDelete, "/tokens/"+minted.Token.Id, nil), http.StatusNoContent, nil)

	ended := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, goes.body)
		ended <- err
	}()
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("the stream broke off: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the stream goes on without its token")
	}
	for range 3 {
		stays.next()
	}
}

// There are few places, so one that is not read from is given to somebody else.
func TestAWatcherThatStopsReadingLosesItsPlace(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.api.streamBeat = 100 * time.Millisecond

	// The kernel would hold megabytes for a watcher before a write waits for it.
	srv := httptest.NewUnstartedServer(h.http.Config.Handler)
	srv.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		if tcp, ok := c.(*net.TCPConn); ok {
			if err := tcp.SetWriteBuffer(1); err != nil {
				t.Error(err)
			}
		}
		return ctx
	}
	srv.Start()
	t.Cleanup(srv.Close)
	h.http = srv

	for range 3 {
		conn, err := net.Dial("tcp", h.http.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		if tcp, ok := conn.(*net.TCPConn); ok {
			if berr := tcp.SetReadBuffer(1); berr != nil {
				t.Fatal(berr)
			}
		}
		if _, werr := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\n\r\n", streamPath, h.token); werr != nil {
			t.Fatal(werr)
		}
		// The head of the answer, and not a byte more.
		if _, rerr := io.ReadFull(conn, make([]byte, 16)); rerr != nil {
			t.Fatal(rerr)
		}
	}
	for end := time.Now().Add(30 * time.Second); ; {
		h.stream.Observe(observed())
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, h.http.URL+streamPath, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+h.token)
		resp, err := h.http.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			return
		}
		if time.Now().After(end) {
			t.Fatal("the places are still taken")
		}
	}
}
