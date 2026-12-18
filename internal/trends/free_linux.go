package trends

import "golang.org/x/sys/unix"

// free is what an unprivileged process may still write where dir is, and how
// large the filesystem there is.
func free(dir string) (avail, total float64, ok bool) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, 0, false
	}
	return float64(st.Bavail) * float64(st.Bsize), float64(st.Blocks) * float64(st.Bsize), true
}
