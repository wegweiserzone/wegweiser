//go:build !linux

package trends

// free is not read off Linux, which is the only system the server is
// packaged for; the trend is a gap there.
func free(string) (avail, total float64, ok bool) { return 0, 0, false }
