package api

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
)

// arriving is how long these tests give a request to arrive. What outlasts it
// waits for twice as long.
const arriving = 300 * time.Millisecond

// hurriedHarness listens the way `weg serve` does, with less patience.
func hurriedHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	srv := httptest.NewUnstartedServer(h.http.Config.Handler)
	srv.Config.ReadTimeout = arriving
	srv.Start()
	t.Cleanup(srv.Close)
	h.http = srv
	return h
}

// Nobody has to have signed in to send half a request, whichever it is.
func TestARequestThatNeverFinishesIsEnded(t *testing.T) {
	t.Parallel()
	h := hurriedHarness(t)
	for _, line := range []string{"POST " + basePath + sessionPath, "POST " + importPath, "GET " + streamPath} {
		t.Run(line, func(t *testing.T) {
			t.Parallel()
			conn, err := net.Dial("tcp", h.http.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if derr := conn.SetDeadline(time.Now().Add(10 * time.Second)); derr != nil {
				t.Fatal(derr)
			}
			if _, werr := fmt.Fprintf(conn, "%s HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n{", line); werr != nil {
				t.Fatal(werr)
			}
			if _, rerr := io.Copy(io.Discard, conn); rerr != nil {
				t.Errorf("the connection was still open after ten seconds: %v", rerr)
			}
		})
	}
}

func TestTheStreamGoesOnWhenTheTimeToArriveIsOver(t *testing.T) {
	t.Parallel()
	h := hurriedHarness(t)
	w := h.watch("")
	w.next()
	time.Sleep(2 * arriving)
	h.stream.Observe(observed())
	for name := ""; name != "query"; {
		name, _ = w.next()
	}
}

func TestAnImportMayArriveSlowly(t *testing.T) {
	t.Parallel()
	h := hurriedHarness(t)
	pr, pw := io.Pipe()
	go func() {
		half := len(importable) / 2
		_, err := io.WriteString(pw, importable[:half])
		time.Sleep(2 * arriving)
		if err == nil {
			_, err = io.WriteString(pw, importable[half:])
		}
		pw.CloseWithError(err)
	}()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.http.URL+importPath, pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	req.Header.Set("Content-Type", "text/dns")
	resp, err := h.http.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out gen.ZoneImported
	h.decode(resp, http.StatusCreated, &out)
}
