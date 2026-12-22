package trends

import (
	"math"
	"strconv"
)

// Format is a value as a person reads it: bytes in binary units, whole
// numbers whole, two significant digits below one, so that a small value does
// not read as none, and two decimals at most for the rest. The unit is only
// spelled out for bytes; the caller says the rest.
func Format(v float64, unit string) string {
	if unit == "B" || unit == "B/s" {
		return bytesOf(v)
	}
	if v == math.Trunc(v) || math.Abs(v) >= 100 {
		return strconv.FormatFloat(v, 'f', 0, 64)
	}
	if math.Abs(v) < 1 {
		scale := math.Pow(10, 1-math.Floor(math.Log10(math.Abs(v))))
		return strconv.FormatFloat(math.Round(v*scale)/scale, 'f', -1, 64)
	}
	return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
}

func bytesOf(n float64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	i := 0
	for math.Abs(n) >= 1024 && i < len(units)-1 {
		n /= 1024
		i++
	}
	if i == 0 {
		return strconv.FormatFloat(n, 'f', 0, 64) + " B"
	}
	return strconv.FormatFloat(n, 'f', 1, 64) + " " + units[i]
}

// Millis is a duration given in milliseconds, the way a sentence reads it:
// in seconds from one second on.
func Millis(ms float64) string {
	if ms >= 1000 {
		return Format(ms/1000, "") + " s"
	}
	return Format(ms, "ms") + " ms"
}
