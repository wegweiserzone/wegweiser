package api

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/store"
)

func raw(body string) func(*http.Request) {
	return func(r *http.Request) {
		r.Body, r.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
		r.Header.Set("Content-Type", "application/json")
	}
}

// What the API cannot use it refuses, rather than answer something else.
func TestWhatCannotBeUsedIsRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	z := h.createZone("example.com.")
	records := "/zones/" + z.Id + "/records"
	set := `{"name":"www.example.com.","type":"A","records":[{"data":"192.0.2.%"}]}`

	for _, tt := range []struct {
		what, method, path, body string
		status                   int
		says                     string
	}{
		{"no limit", "GET", "/zones?limit=0", "", 400, "between 1 and 1000"},
		{"a limit too high", "GET", records + "?limit=1001", "", 400, "between 1 and 1000"},
		{"a negative limit", "GET", "/commits?limit=-5", "", 400, "between 1 and 1000"},
		{"the highest limit", "GET", "/commits?limit=1000", "", 200, ""},
		{"a kind of zone there is not", "GET", "/zones?kind=bogus", "", 400, `"bogus"`},
		{"a kind of change there is not", "GET", "/commits?kind=edit&kind=bogus", "", 400, `"bogus"`},
		{"a source there is not", "GET", "/commits?source=bogus", "", 400, `"bogus"`},
		{"a kind there is", "GET", "/zones?kind=forward", "", 200, ""},
		{"a misspelled field", "POST", records, `{"name":"a.example.com.","type":"A","data":"192.0.2.1","disbled":true}`,
			400, `"disbled" is not a field`},
		{"a field inside a list", "PUT", "/zones/" + z.Id + "/rrsets",
			`{"rrsets":[{"name":"www.example.com.","type":"A","records":[{"data":"192.0.2.1","coment":"x"}]}]}`,
			400, `"coment" is not a field`},
		{"a setting there is not", "PATCH", "/settings", `{"nope":1}`, 400, `"nope" is not a field`},
		{"one set twice", "PUT", "/zones/" + z.Id + "/rrsets",
			`{"rrsets":[` + strings.Replace(set, "%", "1", 1) + "," +
				strings.Replace(strings.Replace(set, "%", "2", 1), "www", "WWW", 1) + `]}`,
			400, "rrsets[0] and rrsets[1] are both the A records of www.example.com."},
		{"a path there is not", "GET", "/nope", "", 404, "nothing at this path"},
		{"a method there is not", "DELETE", "/zones", "", 405, "GET, POST"},
		{"a body too large", "POST", "/zones", `{"name":"` + strings.Repeat("a", maxRequestBody) + `"}`, 413, "1048576 bytes"},
	} {
		t.Run(tt.what, func(t *testing.T) {
			var opts []func(*http.Request)
			if tt.body != "" {
				opts = append(opts, raw(tt.body))
			}
			resp := h.do(tt.method, tt.path, nil, opts...)
			if tt.status == http.StatusOK {
				h.decode(resp, tt.status, nil)
				return
			}
			var p gen.Problem
			h.decode(resp, tt.status, &p)
			if got := resp.Header.Get("Content-Type"); got != problemContentType {
				t.Errorf("the answer is %q", got)
			}
			if !strings.Contains(deref(p.Detail, ""), tt.says) {
				t.Errorf("detail %q, want it to say %q", deref(p.Detail, ""), tt.says)
			}
			if allow := resp.Header.Get("Allow"); tt.status == http.StatusMethodNotAllowed && allow != "GET, POST" {
				t.Errorf("Allow is %q", allow)
			}
		})
	}
	if got := h.answers("a.example.com.", 1); len(got) != 0 {
		t.Errorf("the refused record is answered: %v", got)
	}
}

func TestAFileTooLargeIsSaidToBe(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	resp := h.do(http.MethodPost, "/zones/import", nil, func(r *http.Request) {
		r.Body = io.NopCloser(io.LimitReader(comments{}, maxImportBody+1))
		r.Header.Set("Content-Type", "text/dns")
	})
	h.decode(resp, http.StatusRequestEntityTooLarge, nil)
}

// comments is a zone file of nothing but comments.
type comments struct{}

func (comments) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ';'
		if i%64 == 63 {
			p[i] = '\n'
		}
	}
	return len(p), nil
}

func TestWhenATokenWasUsedOutlivesAFailedWrite(t *testing.T) {
	t.Parallel()
	failed := 0
	h := newHarness(t, func(c *Config) { c.OnError = func(error) { failed++ } })
	h.api.tokenUse.drain() // nothing has been asked yet but by the test
	at := time.Now().Truncate(time.Millisecond)

	var id store.TokenID
	if err := h.store.View(t.Context(), func(r store.Reader) error {
		tokens, err := r.ListTokens(t.Context())
		if err == nil {
			id = tokens[0].ID
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.api.tokenUse.record(id, at)
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	h.api.flushTokenUse(ended)
	if failed != 1 {
		t.Fatalf("%d failures reported, want the one", failed)
	}
	if kept := h.api.tokenUse.drain(); !kept[id].Equal(at) {
		t.Errorf("kept %v, want the use that was not written", kept)
	}
}
