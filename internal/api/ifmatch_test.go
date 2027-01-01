package api

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
)

// withIfMatch sends a write on the condition that the zone is at tag.
func withIfMatch(tag string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("If-Match", tag) }
}

// tagFor is the entity tag the server gives a zone at serial s (D57).
func tagFor(s *int64) string { return `"` + strconv.FormatInt(deref(s, 0), 10) + `"` }

// versioned is a zone with one record in it, and the tag it had before that
// record was added, which is a version the zone has moved on from.
func versioned(h *harness, apex string) (z gen.Zone, rec gen.Record, stale string) {
	h.t.Helper()
	z = h.createZone(apex)
	stale = tagFor(z.Soa.Serial)
	rec = h.createRecord(z.Id, gen.CreateRecord{Name: "www." + apex, Type: "A", Data: "192.0.2.1"}).Record
	return z, rec, stale
}

// currentTag reads the zone and the tag it is at now.
func currentTag(h *harness, zid string) string {
	h.t.Helper()
	var z gen.ZoneDetail
	resp := h.do(http.MethodGet, "/zones/"+zid, nil)
	h.decode(resp, http.StatusOK, &z)
	return tagFor(z.Soa.Serial)
}

func TestAReadAnswersWithTheVersionOfTheZoneItShows(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	z, rec, _ := versioned(h, "example.com.")

	var detail gen.ZoneDetail
	resp := h.do(http.MethodGet, "/zones/"+z.Id, nil)
	h.decode(resp, http.StatusOK, &detail)
	want := tagFor(detail.Soa.Serial)
	if got := resp.Header.Get("ETag"); got != want {
		t.Errorf("reading the zone: ETag = %q, want %q, the serial it shows", got, want)
	}

	for name, path := range map[string]string{
		"its records": "/zones/" + z.Id + "/records",
		"one record":  "/records/" + rec.Id,
	} {
		resp := h.do(http.MethodGet, path, nil)
		h.decode(resp, http.StatusOK, nil)
		if got := resp.Header.Get("ETag"); got != want {
			t.Errorf("reading %s: ETag = %q, want %q, the zone's", name, got, want)
		}
	}
}

func TestIfMatchDecidesWhetherAChangeIsMade(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		header func(current, stale string) string
		want   int
	}{
		"absent":                         {func(_, _ string) string { return "" }, http.StatusOK},
		"the version the zone is at":     {func(c, _ string) string { return c }, http.StatusOK},
		"a version it has moved on from": {func(_, s string) string { return s }, http.StatusPreconditionFailed},
		"any version":                    {func(_, _ string) string { return "*" }, http.StatusOK},
		// A proxy that compresses the answer marks its tag weak, and the
		// serial in it is the same version all the same.
		"the version it is at, made weak": {func(c, _ string) string { return "W/" + c }, http.StatusOK},
		"a version it left, made weak":    {func(_, s string) string { return "W/" + s }, http.StatusPreconditionFailed},
		"a tag this server never gives":   {func(_, _ string) string { return `"draft"` }, http.StatusPreconditionFailed},
		"a serial with a leading zero":    {func(c, _ string) string { return `"0` + c[1:] }, http.StatusPreconditionFailed},
		"one tag that could match":        {func(c, _ string) string { return `"draft", ` + c }, http.StatusOK},
		"a list with empty elements":      {func(c, _ string) string { return ", " + c + "," }, http.StatusOK},
		"two tags that could match":       {func(c, s string) string { return c + ", " + s }, http.StatusBadRequest},
		"a tag without its quotes":        {func(c, _ string) string { return c[1 : len(c)-1] }, http.StatusBadRequest},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			z, _, stale := versioned(h, "example.com.")
			current := currentTag(h, z.Id)

			var opts []func(*http.Request)
			if tag := tc.header(current, stale); tag != "" {
				opts = append(opts, withIfMatch(tag))
			}
			resp := h.do(http.MethodPatch, "/zones/"+z.Id, gen.UpdateZone{DefaultTtl: ptr(int64(300))}, opts...)
			if resp.StatusCode != tc.want {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.want)
			}
			if tc.want == http.StatusOK {
				return
			}

			if tc.want == http.StatusPreconditionFailed {
				var p gen.Problem
				h.decode(resp, tc.want, &p)
				if p.Type != "/problems/precondition-failed" {
					t.Errorf("problem type = %q, want /problems/precondition-failed", p.Type)
				}
			}
			if got := currentTag(h, z.Id); got != current {
				t.Errorf("a refused change moved the zone from %s to %s", current, got)
			}
		})
	}
}

// Every write addressed to a zone takes the condition, the ones that reach it
// through a record as much as the ones that name it.
func TestEveryChangeToAZoneTakesIfMatch(t *testing.T) {
	t.Parallel()

	writes := map[string]func(z gen.Zone, rec gen.Record) (method, path string, body any){
		"zone settings": func(z gen.Zone, _ gen.Record) (string, string, any) {
			return http.MethodPatch, "/zones/" + z.Id, gen.UpdateZone{DefaultTtl: ptr(int64(300))}
		},
		"deleting the zone": func(z gen.Zone, _ gen.Record) (string, string, any) {
			return http.MethodDelete, "/zones/" + z.Id, nil
		},
		"adding a record": func(z gen.Zone, _ gen.Record) (string, string, any) {
			return http.MethodPost, "/zones/" + z.Id + "/records",
				gen.CreateRecord{Name: "mail.example.com.", Type: "A", Data: "192.0.2.2"}
		},
		"replacing an RRset": func(z gen.Zone, _ gen.Record) (string, string, any) {
			return http.MethodPut, "/zones/" + z.Id + "/rrsets", gen.ReplaceRRsets{Rrsets: []gen.RRset{{
				Name: "www.example.com.", Type: "A", Records: []gen.RRsetMember{{Data: "192.0.2.9"}},
			}}}
		},
		"rolling back": func(z gen.Zone, _ gen.Record) (string, string, any) {
			return http.MethodPost, "/zones/" + z.Id + "/rollback", gen.RollbackZone{Serial: deref(z.Soa.Serial, 0)}
		},
		"filling in reverse entries": func(z gen.Zone, _ gen.Record) (string, string, any) {
			return http.MethodPost, "/zones/" + z.Id + "/reconcile", nil
		},
		"changing a record": func(_ gen.Zone, rec gen.Record) (string, string, any) {
			return http.MethodPatch, "/records/" + rec.Id, gen.UpdateRecord{Ttl: ptr(int64(60))}
		},
		"deleting a record": func(_ gen.Zone, rec gen.Record) (string, string, any) {
			return http.MethodDelete, "/records/" + rec.Id, nil
		},
		"detaching a record": func(_ gen.Zone, rec gen.Record) (string, string, any) {
			return http.MethodPost, "/records/" + rec.Id + "/detach", nil
		},
		"claiming the reverse entry": func(_ gen.Zone, rec gen.Record) (string, string, any) {
			return http.MethodPost, "/records/" + rec.Id + "/canonical", nil
		},
	}

	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			z, rec, stale := versioned(h, "example.com.")
			current := currentTag(h, z.Id)

			method, path, body := write(z, rec)
			resp := h.do(method, path, body, withIfMatch(stale))
			var p gen.Problem
			h.decode(resp, http.StatusPreconditionFailed, &p)
			// What a person is shown: both versions, and what to do about it.
			want := "the zone example.com. was at serial " + stale[1:len(stale)-1] +
				" when this change was prepared and is now at " + current[1:len(current)-1] +
				"; reload it and try again"
			if got := deref(p.Detail, ""); got != want {
				t.Errorf("detail = %q, want %q", got, want)
			}
			if got := currentTag(h, z.Id); got != current {
				t.Errorf("a refused change moved the zone from %s to %s", current, got)
			}
		})
	}
}

func TestAWriteAnswersWithTheVersionItLeft(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	z, _, _ := versioned(h, "example.com.")

	t.Run("the version its commit made", func(t *testing.T) {
		resp := h.do(http.MethodPost, "/zones/"+z.Id+"/records",
			gen.CreateRecord{Name: "mail.example.com.", Type: "A", Data: "192.0.2.2"})
		h.decode(resp, http.StatusCreated, nil)
		if got, want := resp.Header.Get("ETag"), currentTag(h, z.Id); got != want {
			t.Errorf("ETag = %q, want %q", got, want)
		}
	})

	// The entry an address reverses to lies in another zone, and so does every
	// commit of a change that only moves it. The zone in the path stands still.
	t.Run("the version of the zone in the path, where only others changed", func(t *testing.T) {
		h.createZone("198.51.100.0/24")
		h.createRecord(z.Id, gen.CreateRecord{Name: "a.example.com.", Type: "A", Data: "198.51.100.1"})
		b := h.createRecord(z.Id, gen.CreateRecord{Name: "b.example.com.", Type: "A", Data: "198.51.100.1"}).Record
		h.createRecord(z.Id, gen.CreateRecord{Name: "c.example.com.", Type: "TXT", Data: `"x"`})
		current := currentTag(h, z.Id)

		resp := h.do(http.MethodPost, "/records/"+b.Id+"/canonical", nil, withIfMatch(current))
		var out gen.RecordWritten
		h.decode(resp, http.StatusOK, &out)
		if got := resp.Header.Get("ETag"); got != current {
			t.Errorf("ETag = %q, want %q, where the zone still is", got, current)
		}
		if gone := deref(out.Removed, nil); len(gone) != 1 || gone[0].Data != "a.example.com." {
			t.Errorf("the answer lists %v as removed, want the entry that was taken over", gone)
		}
	})

	t.Run("the version the filling in left, in a reverse zone", func(t *testing.T) {
		rev := h.createZone("192.0.2.0/24") // versioned put www there
		if got, want := tagFor(rev.Soa.Serial), currentTag(h, rev.Id); got != want {
			t.Errorf("the zone is created at %s and is at %s", got, want)
		}
	})

	// A change that changes nothing makes no commit, and the version it found
	// is the one it was told to expect.
	unchanged := gen.UpdateZone{DefaultTtl: ptr(z.DefaultTtl)}
	t.Run("the version it was told of, where it changed nothing", func(t *testing.T) {
		current := currentTag(h, z.Id)
		resp := h.do(http.MethodPatch, "/zones/"+z.Id, unchanged, withIfMatch(current))
		h.decode(resp, http.StatusOK, nil)
		if got := resp.Header.Get("ETag"); got != current {
			t.Errorf("ETag = %q, want %q", got, current)
		}
	})
	// Reading the zone again would be a version this request never saw: a
	// change made by somebody else in between would come back as its own.
	t.Run("none, where it changed nothing and was told of no version", func(t *testing.T) {
		resp := h.do(http.MethodPatch, "/zones/"+z.Id, unchanged)
		h.decode(resp, http.StatusOK, nil)
		if got := resp.Header.Get("ETag"); got != "" {
			t.Errorf("ETag = %q, want none", got)
		}
	})
}
