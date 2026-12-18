package storetest

import (
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/store"
)

func testFindings(t *testing.T, open Open) {
	at := time.UnixMilli(1797000000000).UTC()
	finding := func(started time.Time) *store.FindingRow {
		return &store.FindingRow{
			Rule: "deviation", Signal: "dns.p99", Severity: "warn", Summary: "DNS p99 is 12 ms, usually 0.4 ms",
			Started: started, Seen: started, Value: 12, Peak: 12,
		}
	}
	put := func(t *testing.T, s store.Store, rows ...*store.FindingRow) {
		t.Helper()
		mustUpdate(t, s, func(tx store.Tx) error {
			for _, row := range rows {
				if err := tx.PutFinding(ctxOf(t), row); err != nil {
					return err
				}
			}
			return nil
		})
	}
	ended := func(row *store.FindingRow, at time.Time) *store.FindingRow {
		row.Ended = &at
		return row
	}

	t.Run("nothing stored reads as none", func(t *testing.T) {
		t.Parallel()
		got, err := open(t).Findings(ctxOf(t), at)
		if err != nil || len(got) != 0 {
			t.Errorf("Findings = %v, %v on an untouched store, want none", got, err)
		}
	})

	t.Run("a new finding is given an id, and a put of it again ends it", func(t *testing.T) {
		t.Parallel()
		s := open(t)
		row := finding(at)
		usual := 0.4
		row.Usual = &usual
		put(t, s, row)
		if row.ID == 0 {
			t.Fatal("PutFinding gave the new finding no id")
		}
		row.Peak, row.Seen = 30, at.Add(time.Minute)
		put(t, s, ended(row, at.Add(2*time.Minute)))

		got, err := s.Findings(ctxOf(t), at)
		if err != nil || len(got) != 1 {
			t.Fatalf("Findings = %v, %v, want the one finding", got, err)
		}
		g := got[0]
		if g.ID != row.ID || g.Peak != 30 || g.Ended == nil || !g.Ended.Equal(at.Add(2*time.Minute)) ||
			!g.Seen.Equal(at.Add(time.Minute)) || g.Usual == nil || *g.Usual != 0.4 || g.Summary != row.Summary {
			t.Errorf("read back %+v, want what was put", g)
		}
	})

	t.Run("a put of an id there is not is refused", func(t *testing.T) {
		t.Parallel()
		row := finding(at)
		row.ID = 99
		err := open(t).Update(ctxOf(t), func(tx store.Tx) error { return tx.PutFinding(ctxOf(t), row) })
		if err == nil {
			t.Error("PutFinding updated a finding that was never stored")
		}
	})

	t.Run("since leaves out what ended before it, never what is still open", func(t *testing.T) {
		t.Parallel()
		s := open(t)
		old := ended(finding(at), at.Add(time.Hour))
		recent := ended(finding(at.Add(2*time.Hour)), at.Add(3*time.Hour))
		still := finding(at.Add(-time.Hour))
		put(t, s, old, recent, still)

		got, err := s.Findings(ctxOf(t), at.Add(2*time.Hour))
		if err != nil || len(got) != 2 || got[0].ID != recent.ID || got[1].ID != still.ID {
			t.Errorf("Findings = %+v, %v, want the recent one, then the open one, newest first", got, err)
		}
	})

	t.Run("pruning drops what ended long ago, and all but the newest, never one still open", func(t *testing.T) {
		t.Parallel()
		s := open(t)
		stale := ended(finding(at), at.Add(time.Hour))
		forgotten := finding(at.Add(-time.Hour)) // still open: old, but not ended
		put(t, s, stale, forgotten)
		mustUpdate(t, s, func(tx store.Tx) error { return tx.PruneFindings(ctxOf(t), at.Add(2*time.Hour), 1000) })
		got, err := s.Findings(ctxOf(t), at)
		if err != nil || len(got) != 1 || got[0].ID != forgotten.ID {
			t.Fatalf("after pruning, Findings = %+v, %v, want only the open one", got, err)
		}

		rows := make([]*store.FindingRow, 1001)
		for i := range rows {
			rows[i] = ended(finding(at.Add(time.Duration(i+1)*time.Minute)), at.Add(48*time.Hour))
		}
		put(t, s, rows...)
		mustUpdate(t, s, func(tx store.Tx) error { return tx.PruneFindings(ctxOf(t), at, 1000) })
		got, err = s.Findings(ctxOf(t), at)
		if err != nil || len(got) != 1001 || got[0].ID != rows[1000].ID || got[999].ID != rows[1].ID {
			t.Fatalf("after pruning to 1000, Findings holds %d, %v, want the 1000 newest that ended", len(got), err)
		}
		// The open one is the oldest of all, and the watcher still writes to
		// it: were it gone, its next write would be refused, and every write
		// after it with it.
		if got[1000].ID != forgotten.ID {
			t.Errorf("after pruning to 1000, the oldest left is %+v, want the one still open", got[1000])
		}
		forgotten.Seen = at.Add(72 * time.Hour)
		put(t, s, forgotten)
	})

	// D60: a finding is about that machine, like its trends.
	t.Run("a restore keeps them", func(t *testing.T) {
		t.Parallel()
		s := open(t)
		put(t, s, finding(at))
		if err := s.ReplaceReplicated(ctxOf(t), 1, streamOf(nil)); err != nil {
			t.Fatalf("ReplaceReplicated: %v", err)
		}
		if got, err := s.Findings(ctxOf(t), at); err != nil || len(got) != 1 {
			t.Errorf("Findings = %v, %v after a restore, want the finding kept", got, err)
		}
	})

	t.Run("no snapshot carries them", func(t *testing.T) {
		t.Parallel()
		s := open(t)
		put(t, s, finding(at))
		if items := exportAll(t, s); len(items) != 0 {
			t.Errorf("a store holding only findings exported %v, want nothing", kindsOf(items))
		}
	})
}
