package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/store"
)

// together sends the changes while the store's one write transaction is taken,
// so that none is written before every one of them has arrived.
func together(h *harness, path string, bodies ...any) {
	h.t.Helper()
	codes := make(chan int, len(bodies))
	if err := h.store.Update(h.t.Context(), func(store.Tx) error {
		for _, body := range bodies {
			go func() { codes <- h.do(http.MethodPatch, path, body).StatusCode }()
		}
		time.Sleep(100 * time.Millisecond)
		return nil
	}); err != nil {
		h.t.Fatal(err)
	}
	for range bodies {
		if code := <-codes; code != http.StatusOK {
			h.t.Errorf("PATCH %s is %d, want 200", path, code)
		}
	}
}

// Each client named one field, and neither asked for the other to be put back.
func TestTwoChangesAtOnceBothLast(t *testing.T) {
	t.Parallel()

	t.Run("to a zone", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		z := h.createZone("example.com.")
		together(h, "/zones/"+z.Id, gen.UpdateZone{Disabled: ptr(true)}, gen.UpdateZone{Comment: ptr("hi")})

		var now gen.ZoneDetail
		h.decode(h.do(http.MethodGet, "/zones/"+z.Id, nil), http.StatusOK, &now)
		if !now.Disabled || deref(now.Comment, "") != "hi" {
			t.Errorf("the zone has disabled=%v and the comment %q, want both changes", now.Disabled, deref(now.Comment, ""))
		}
	})

	t.Run("to a record", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		z := h.createZone("example.com.")
		rec := h.createRecord(z.Id, gen.CreateRecord{Name: "www.example.com.", Type: "A", Data: "192.0.2.10"}).Record
		together(h, "/records/"+rec.Id, gen.UpdateRecord{Data: ptr("192.0.2.99")}, gen.UpdateRecord{Ttl: ptr(int64(60))})

		var now gen.Record
		h.decode(h.do(http.MethodGet, "/records/"+rec.Id, nil), http.StatusOK, &now)
		if now.Data != "192.0.2.99" || now.Ttl != 60 {
			t.Errorf("the record has the data %s and the TTL %d, want both changes", now.Data, now.Ttl)
		}
	})
}
