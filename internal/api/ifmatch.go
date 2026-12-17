package api

import (
	"strconv"
	"strings"

	"github.com/wegweiserzone/wegweiser/internal/apply"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// A zone's version is its serial, which every commit advances by exactly one,
// and its entity tag is that serial in double quotes (docs/decisions/ D57).

// etagOf is the entity tag of a zone at serial s.
func etagOf(s zone.Serial) *string {
	tag := `"` + s.String() + `"`
	return &tag
}

// etagAfter is the version a write left its zone at, where the write knows it:
// the serial its own commit made, or, where it made none, the one it was told
// to expect. The zone is never read again for it, because a read after the
// write could bring back somebody else's change as this request's.
func etagAfter(res *apply.Result, want *zone.Serial) *string {
	if c := res.Commit(); c != nil {
		return etagOf(c.SerialTo)
	}
	if want != nil {
		return etagOf(*want)
	}
	return nil
}

// ifMatch reads the If-Match header of a write into the serial its zone has to
// be at. Nil means no condition: the header is absent, or `*`, which asks only
// that the zone exists.
//
// A weak tag is read as the serial it carries. RFC 9110 §13.1.1 has If-Match
// compare strongly, but the version is the serial, whatever bytes it came in,
// and a proxy that compresses an answer marks its tag weak on the way: refused,
// every write from behind it would fail (D57). A tag this server would never
// give cannot match, so a header carrying nothing else cannot be met. A list
// with more than one tag that could match is refused rather than checked: the
// version is checked inside the write, against one serial. Empty elements of
// the list are skipped, as RFC 9110 §5.6.1 asks.
func ifMatch(header *string) (*zone.Serial, error) {
	if header == nil || strings.TrimSpace(*header) == "*" {
		return nil, nil
	}

	var found *zone.Serial
	for part := range strings.SplitSeq(*header, ",") {
		tag := strings.TrimSpace(part)
		if tag == "" {
			continue
		}
		inner, ok := quoted(strings.TrimPrefix(tag, "W/"))
		if !ok {
			return nil, badRequest("If-Match carries %q, which is not an entity tag: "+
				"a tag is written in double quotes, the way the ETag header gave it", tag)
		}
		n, err := strconv.ParseUint(inner, 10, 32)
		if err != nil || strconv.FormatUint(n, 10) != inner {
			continue
		}
		if found != nil {
			return nil, badRequest("If-Match names more than one version of the zone; " +
				"send the one tag this server gave you")
		}
		s := zone.NewSerial(uint32(n))
		found = &s
	}
	if found == nil {
		return nil, preconditionFailed(
			"If-Match names no version this server gives a zone, so the zone cannot be at it; " +
				"read the zone again for its ETag")
	}
	return found, nil
}

// quoted is what is between the double quotes of an entity tag.
func quoted(s string) (string, bool) {
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return "", false
	}
	inner := s[1 : len(s)-1]
	return inner, !strings.Contains(inner, `"`)
}
