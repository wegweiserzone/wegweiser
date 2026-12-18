package trends

import (
	"io/fs"
	"os"
	"path/filepath"
)

// Files reads how much the database and the Raft log take on disk, and how
// much is left where the database is, in bytes and as a share of the
// filesystem. raftDir is empty on a server in no cluster. What cannot be read
// is left out, not read as zero.
func Files(database, raftDir string) func() map[string]float64 {
	return func() map[string]float64 {
		out := map[string]float64{}
		// The write-ahead log is part of the database until it is checkpointed.
		if size, ok := sizes(database, database+"-wal"); ok {
			out["storage.database"] = size
		}
		if raftDir != "" {
			if size, ok := dirSize(raftDir); ok {
				out["storage.raft"] = size
			}
		}
		if avail, total, ok := free(filepath.Dir(database)); ok {
			out["storage.free"] = avail
			if total > 0 {
				out["storage.free_share"] = avail / total * 100
			}
		}
		return out
	}
}

// sizes adds up the files that are there; it is false when the first is not.
func sizes(first string, rest ...string) (float64, bool) {
	info, err := os.Stat(first)
	if err != nil {
		return 0, false
	}
	total := float64(info.Size())
	for _, name := range rest {
		if info, err := os.Stat(name); err == nil {
			total += float64(info.Size())
		}
	}
	return total, true
}

// dirSize adds up the regular files under dir.
func dirSize(dir string) (float64, bool) {
	var total float64
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			info, ierr := d.Info()
			if ierr != nil {
				return ierr
			}
			total += float64(info.Size())
		}
		return nil
	})
	return total, err == nil
}
