package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/cluster"
	"github.com/wegweiserzone/wegweiser/internal/store"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// A problem's detail is the sentence about the request. The kind of error is
// the problem's type and title already, and repeating it in front of the
// sentence reads as "not found: store: not found: ...".
func TestProblemDetailLeavesOutTheKind(t *testing.T) {
	t.Parallel()

	tests := []struct {
		err  error
		want string
	}{
		{fmt.Errorf("%w: no commit with the identifier 01XYZ", store.ErrNotFound),
			"no commit with the identifier 01XYZ"},
		{fmt.Errorf("%w: the zone example.com. is at serial 15", zone.ErrInvalid),
			"the zone example.com. is at serial 15"},
		{fmt.Errorf("%w: %s", zone.ErrInvalidRData, `"1.2.3" is not an IPv4 address`),
			`"1.2.3" is not an IPv4 address`},
		{fmt.Errorf("%w: a zone named example.com. exists", store.ErrConflict),
			"a zone named example.com. exists"},
	}
	for _, tt := range tests {
		if got := asProblem(tt.err).detail; got != tt.want {
			t.Errorf("detail of %q = %q, want %q", tt.err, got, tt.want)
		}
	}
}

// Somebody who closes the tab has done nothing wrong, and neither has the
// server: no line for the operator, and nothing among the failed requests.
func TestARequestNobodyWaitsForIsNoFault(t *testing.T) {
	t.Parallel()
	h, m := harnessWithMetrics(t) // which fails on anything reported
	z := h.createZone("example.com.")

	ctx, hangUp := context.WithCancel(t.Context())
	waiting := make(chan error, 1)
	if err := h.applier.Alone(t.Context(), func(context.Context) error {
		go func() {
			req, err := http.NewRequestWithContext(ctx, http.MethodPatch, h.http.URL+basePath+"/zones/"+z.Id,
				strings.NewReader(`{"comment":"hi"}`))
			if err == nil {
				req.Header.Set("Authorization", "Bearer "+h.token)
				req.Header.Set("Content-Type", "application/json")
				var resp *http.Response
				if resp, err = h.http.Client().Do(req); err == nil {
					err = resp.Body.Close()
				}
			}
			waiting <- err
		}()
		for h.applier.Oldest() < 100*time.Millisecond {
			time.Sleep(10 * time.Millisecond)
		}
		// This write is the oldest there is, so the other has had its time to
		// arrive in the line behind it.
		hangUp()
		if err := <-waiting; !errors.Is(err, context.Canceled) {
			t.Errorf("the request ended with %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	counted := func(code string) bool {
		return strings.Contains(scrape(t, m), `code="`+code+`",route="/api/v1/zones/{zoneId}"`)
	}
	for deadline := time.Now().Add(5 * time.Second); !counted("499"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the request is not counted as one the client gave up on")
		}
	}
	if counted("500") || counted("503") {
		t.Error("the request is counted as failed")
	}
}

func TestProblemOfARequestThatEnded(t *testing.T) {
	t.Parallel()
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	late, cancelLate := context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer cancelLate()

	fault := errors.New("interrupted")
	tests := []struct {
		name   string
		ctx    context.Context
		err    error
		status int
		title  string
	}{
		{"a fault", t.Context(), fault, 500, "The server could not carry out the request"},
		{"out of time", late, fault, 503, "The request took too long"},
		{"hung up", gone, fault, 499, "The client hung up before its answer"},
		// What the request came to before its time was up is its answer.
		{"refused, and out of time", late, store.ErrConflict, 409, "Conflict"},
		{"refused, and hung up", gone, store.ErrConflict, 409, "Conflict"},
		{"unconfirmed, and out of time", late, cluster.ErrUnconfirmed, 503, "The change was not confirmed"},
	}
	for _, tt := range tests {
		r := httptest.NewRequestWithContext(tt.ctx, http.MethodPatch, "/api/v1/zones/x", http.NoBody)
		got := problemOf(r, tt.err)
		if got.status != tt.status || got.title != tt.title {
			t.Errorf("%s: %d %q, want %d %q", tt.name, got.status, got.title, tt.status, tt.title)
		}
		if (got.cause != nil) != (tt.status == 500) {
			t.Errorf("%s: the operator is told %v", tt.name, got.cause)
		}
	}
}

// A change that is in the log is made by the other members, so the one that could
// not must not call it refused.
func TestAMemberThatStoppedDoesNotCallAChangeRefused(t *testing.T) {
	t.Parallel()
	for _, why := range []error{store.ErrConflict, store.ErrNotFound, zone.ErrInvalid} {
		stopped := cluster.Stall{Entry: 7, Reason: why}.Err()
		if got := asProblem(stopped); got.status != 503 || got.title != "This member is behind the cluster" {
			t.Errorf("stopped over %q: %d %q", why, got.status, got.title)
		}
		if got := asProblem(fmt.Errorf("%w: %w", cluster.ErrUnconfirmed, stopped)); got.status != 503 ||
			got.title != "The change was not confirmed" {
			t.Errorf("its own change, stopped over %q: %d %q", why, got.status, got.title)
		}
	}
}
