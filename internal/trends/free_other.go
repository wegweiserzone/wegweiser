//go:build !linux

package trends

// freeBytes is not read off Linux, which is the only system the server is
// packaged for; the trend is a gap there.
func freeBytes(string) (float64, bool) { return 0, false }
