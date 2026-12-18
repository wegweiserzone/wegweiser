package trends

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// TestFilesReadsTheDisk: the database counts with its write-ahead log, the
// Raft directory with every file in it, and free space is read as bytes and as
// a share of the filesystem, on Linux, the one system the server is packaged
// for (D60 warns on the share).
func TestFilesReadsTheDisk(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	db := filepath.Join(dir, "weg.db")
	raft := filepath.Join(dir, "raft")
	for name, size := range map[string]int{db: 100, db + "-wal": 20, filepath.Join(raft, "snapshots", "1"): 7} {
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	got := Files(db, raft)()
	if got["storage.database"] != 120 || got["storage.raft"] != 7 {
		t.Errorf("database %v and raft %v, want 120 and 7", got["storage.database"], got["storage.raft"])
	}
	free, hasFree := got["storage.free"]
	share, hasShare := got["storage.free_share"]
	if runtime.GOOS != "linux" {
		if hasFree || hasShare {
			t.Errorf("free space read off Linux: %v, %v", free, share)
		}
		return
	}
	if !hasFree || free <= 0 || !hasShare || share <= 0 || share > 100 {
		t.Errorf("free %v (%v) and share %v (%v), want both read, the share in (0, 100]", free, hasFree, share, hasShare)
	}
}
