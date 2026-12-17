package trends

import "golang.org/x/sys/unix"

// freeBytes is what an unprivileged process may still write where dir is.
func freeBytes(dir string) (float64, bool) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, false
	}
	return float64(st.Bavail) * float64(st.Bsize), true
}
