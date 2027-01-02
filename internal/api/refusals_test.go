package api

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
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
	set := `{"name":"www.example.com.","type":"A","records":[{"data":"192.0.2.%"}]}`

	for _, tt := range []struct {
		what, method, path, body string
		status                   int
		says                     string
	}{
		{"one set twice", "PUT", "/zones/" + z.Id + "/rrsets",
			`{"rrsets":[` + strings.Replace(set, "%", "1", 1) + "," +
				strings.Replace(strings.Replace(set, "%", "2", 1), "www", "WWW", 1) + `]}`,
			400, "rrsets[0] and rrsets[1] are both the A records of www.example.com."},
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
		})
	}
}
