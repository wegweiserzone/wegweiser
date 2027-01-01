package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/apply"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// Whoever asked may have run out of time, or gone away, by the time a write
// goes through. It is answered as the write it was, not as a failure.
func TestAWriteThatWentThroughIsAnsweredAsOne(t *testing.T) {
	t.Parallel()
	over := func() {}
	h := newHarness(t, func(cfg *Config) {
		a, err := apply.New(cfg.Store, apply.Options{
			OnApplied: func(context.Context, apply.Applied) { over() },
		})
		if err != nil {
			t.Fatalf("build the applier: %v", err)
		}
		cfg.Applier = a
	})
	z := h.createZone("example.com.")
	h.createRecord(z.Id, gen.CreateRecord{Name: "www.example.com.", Type: "A", Data: "192.0.2.10"})

	for _, tc := range []struct {
		name, method, path string
		body               any
		want               int
	}{
		{"an import", http.MethodPost, "/zones/import", importable, http.StatusCreated},
		{"a record", http.MethodPost, "/zones/" + z.Id + "/records",
			gen.CreateRecord{Name: "mail.example.com.", Type: "A", Data: "192.0.2.20"}, http.StatusCreated},
		{"RRsets", http.MethodPut, "/zones/" + z.Id + "/rrsets", gen.ReplaceRRsets{Rrsets: []gen.RRset{{
			Name: "ftp.example.com.", Type: "A", Records: []gen.RRsetMember{{Data: "192.0.2.30"}},
		}}}, http.StatusOK},
		{"a reverse zone, which is filled afterwards", http.MethodPost, "/zones",
			gen.CreateZone{Name: "2.0.192.in-addr.arpa."}, http.StatusCreated},
		{"a setting", http.MethodPatch, "/settings",
			gen.UpdateSettings{ReverseConflictPolicy: ptr(gen.ReverseConflictPolicyLastWins)}, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, text := tc.body.(string)
			if !text {
				encoded, err := json.Marshal(tc.body)
				if err != nil {
					t.Fatalf("encode the request body: %v", err)
				}
				body = string(encoded)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			over = cancel
			req := httptest.NewRequestWithContext(ctx, tc.method, basePath+tc.path, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+h.token)
			req.Header.Set("Content-Type", "application/json")
			if text {
				req.Header.Set("Content-Type", "text/dns")
			}
			rec := httptest.NewRecorder()
			h.http.Config.Handler.ServeHTTP(listened{rec}, req)
			if ctx.Err() == nil {
				t.Fatal("nothing was written")
			}
			if rec.Code != tc.want {
				t.Errorf("status = %d, want %d; body: %s", rec.Code, tc.want, rec.Body)
			}
		})
	}
	reverse, err := h.api.zoneNamed(t.Context(), zone.MustParseName("2.0.192.in-addr.arpa."))
	if err != nil {
		t.Fatalf("read the reverse zone: %v", err)
	}
	filled, err := h.api.allRecords(t.Context(), reverse.ID)
	if err != nil || len(filled) < 2 {
		t.Errorf("the reverse zone holds %d records (%v), want the entries its records imply too", len(filled), err)
	}
}

// listened is a recorder that takes a deadline, as what a listener gives does.
type listened struct{ *httptest.ResponseRecorder }

func (listened) SetReadDeadline(time.Time) error { return nil }

func TestAnImportMayTakeLongerThanAnyOtherRequest(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]time.Duration{
		importPath: importTimeout, basePath + "/zones": RequestTimeout, streamPath: 0,
	} {
		var got time.Duration
		boundedTime(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if until, ok := r.Context().Deadline(); ok {
				got = time.Until(until)
			}
		})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, path, http.NoBody))
		if got > want || got < want-10*time.Second {
			t.Errorf("%s may take %v, want %v", path, got, want)
		}
	}
}
