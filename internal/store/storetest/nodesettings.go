package storetest

import (
	"bytes"
	"testing"

	"github.com/wegweiserzone/wegweiser/internal/store"
)

func testNodeSettings(t *testing.T, open Open) {
	t.Run("an absent key reads as nothing", func(t *testing.T) {
		t.Parallel()
		got, err := open(t).NodeSetting(ctxOf(t), "tls")
		if err != nil || got != nil {
			t.Errorf("NodeSetting = %q, %v on an untouched store, want nil, nil", got, err)
		}
	})

	t.Run("a put replaces the previous value", func(t *testing.T) {
		t.Parallel()
		s := open(t)
		for _, v := range []string{"first", "second"} {
			mustUpdate(t, s, func(tx store.Tx) error { return tx.PutNodeSetting(ctxOf(t), "tls", []byte(v)) })
		}
		got, err := s.NodeSetting(ctxOf(t), "tls")
		if err != nil || string(got) != "second" {
			t.Errorf("NodeSetting = %q, %v, want second", got, err)
		}
	})

	// D55: a certificate and its key belong to this machine, so no snapshot
	// carries them and no restore replaces them.
	t.Run("a restore keeps it", func(t *testing.T) {
		t.Parallel()
		s := open(t)
		want := []byte{0, 1, 2, 0xff}
		mustUpdate(t, s, func(tx store.Tx) error { return tx.PutNodeSetting(ctxOf(t), "tls", want) })

		if err := s.ReplaceReplicated(ctxOf(t), 1, streamOf(nil)); err != nil {
			t.Fatalf("ReplaceReplicated: %v", err)
		}
		got, err := s.NodeSetting(ctxOf(t), "tls")
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("NodeSetting = %v, %v after a restore, want %v", got, err, want)
		}
	})

	t.Run("no snapshot carries it", func(t *testing.T) {
		t.Parallel()
		s := open(t)
		mustUpdate(t, s, func(tx store.Tx) error { return tx.PutNodeSetting(ctxOf(t), "tls", []byte("x")) })
		if items := exportAll(t, s); len(items) != 0 {
			t.Errorf("a store holding only a node setting exported %v, want nothing", kindsOf(items))
		}
	})
}
