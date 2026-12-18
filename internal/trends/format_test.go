package trends

import "testing"

// TestFormatKeepsSmallValues: a value below one keeps two significant digits,
// because a rare drop or an idle CPU rounded to "0" reads as nothing having
// happened. Bytes are read in binary units.
func TestFormatKeepsSmallValues(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		v    float64
		unit string
		want string
	}{
		{0, "/s", "0"},
		{0.0012, "/s", "0.0012"},
		{0.000012, "/s", "0.000012"},
		{0.04, "%", "0.04"},
		{0.456, "ms", "0.46"},
		{2.346, "ms", "2.35"},
		{250.4, "/s", "250"},
		{3 << 20, "B", "3.0 MiB"},
		{512, "B/s", "512 B"},
	} {
		if got := Format(c.v, c.unit); got != c.want {
			t.Errorf("Format(%v, %q) = %q, want %q", c.v, c.unit, got, c.want)
		}
	}
}
