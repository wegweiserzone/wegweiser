package storetest

import (
	"bytes"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/store"
)

func testTrends(t *testing.T, open Open) {
	at := time.UnixMilli(1797000000000).UTC()

	t.Run("nothing stored reads as none", func(t *testing.T) {
		t.Parallel()
		got, err := open(t).Trends(ctxOf(t), 1)
		if err != nil || len(got) != 0 {
			t.Errorf("Trends = %v, %v on an untouched store, want none", got, err)
		}
	})

	t.Run("a put replaces its slot", func(t *testing.T) {
		t.Parallel()
		s := open(t)
		for i, v := range []string{"first", "second"} {
			row := store.TrendRow{Tier: 1, Slot: 5, At: at.Add(time.Duration(i) * time.Minute), Data: []byte(v)}
			mustUpdate(t, s, func(tx store.Tx) error { return tx.PutTrend(ctxOf(t), row) })
		}
		mustUpdate(t, s, func(tx store.Tx) error {
			return tx.PutTrend(ctxOf(t), store.TrendRow{Tier: 2, Slot: 5, At: at, Data: []byte("other tier")})
		})
		got, err := s.Trends(ctxOf(t), 1)
		if err != nil || len(got) != 1 {
			t.Fatalf("Trends = %v, %v, want one row", got, err)
		}
		if r := got[0]; r.Slot != 5 || string(r.Data) != "second" || !r.At.Equal(at.Add(time.Minute)) {
			t.Errorf("row = %+v, want slot 5 holding the second put", r)
		}
	})

	t.Run("rows come in slot order", func(t *testing.T) {
		t.Parallel()
		s := open(t)
		for _, slot := range []int{7, 2, 4} {
			mustUpdate(t, s, func(tx store.Tx) error {
				return tx.PutTrend(ctxOf(t), store.TrendRow{Tier: 3, Slot: slot, At: at, Data: []byte("x")})
			})
		}
		got, err := s.Trends(ctxOf(t), 3)
		if err != nil || len(got) != 3 || got[0].Slot != 2 || got[1].Slot != 4 || got[2].Slot != 7 {
			t.Errorf("Trends = %+v, %v, want slots 2, 4, 7", got, err)
		}
	})

	// D59: what a server measured is about that machine, like its certificate.
	t.Run("a restore keeps them", func(t *testing.T) {
		t.Parallel()
		s := open(t)
		want := []byte(`{"v":{}}`)
		mustUpdate(t, s, func(tx store.Tx) error {
			return tx.PutTrend(ctxOf(t), store.TrendRow{Tier: 1, Slot: 0, At: at, Data: want})
		})
		if err := s.ReplaceReplicated(ctxOf(t), 1, streamOf(nil)); err != nil {
			t.Fatalf("ReplaceReplicated: %v", err)
		}
		got, err := s.Trends(ctxOf(t), 1)
		if err != nil || len(got) != 1 || !bytes.Equal(got[0].Data, want) {
			t.Errorf("Trends = %v, %v after a restore, want the row kept", got, err)
		}
	})

	t.Run("no snapshot carries them", func(t *testing.T) {
		t.Parallel()
		s := open(t)
		mustUpdate(t, s, func(tx store.Tx) error {
			return tx.PutTrend(ctxOf(t), store.TrendRow{Tier: 1, Slot: 0, At: at, Data: []byte("x")})
		})
		if items := exportAll(t, s); len(items) != 0 {
			t.Errorf("a store holding only trends exported %v, want nothing", kindsOf(items))
		}
	})

	t.Run("a row needs data", func(t *testing.T) {
		t.Parallel()
		err := open(t).Update(ctxOf(t), func(tx store.Tx) error {
			return tx.PutTrend(ctxOf(t), store.TrendRow{Tier: 1, Slot: 0, At: at})
		})
		if err == nil {
			t.Error("PutTrend accepted a row without data")
		}
	})
}
