package cluster

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/apply"
)

// A write is timed at the leader, and the disk under Raft's log at every
// member that has to write it.
func TestAWriteIsTimedThroughTheCluster(t *testing.T) {
	t.Parallel()
	var writes [2]atomic.Int64
	timed := func(i int) func(*memberOptions) {
		return func(o *memberOptions) { o.onLogWrite = func(time.Duration) { writes[i].Add(1) } }
	}
	a := startAlone(t, "a", timed(0))
	b := startMember(t, "b", timed(1))
	if err := a.node.AddVoter(b.id, b.addr); err != nil {
		t.Fatalf("AddVoter: %v", err)
	}
	propose(t, a, "one.example.")
	holds(t, b, 1)
	for i, id := range []string{"a", "b"} {
		if writes[i].Load() == 0 {
			t.Errorf("%s wrote to its log without a word about how long that took", id)
		}
	}

	ctx, spent := apply.WithSpent(t.Context())
	err := a.applier.SetSettings(ctx, []apply.SettingChange{
		{Key: apply.PolicySetting, Value: []byte(`"last-wins"`)},
	})
	if err != nil {
		t.Fatalf("SetSettings: %v", err)
	}
	if spent.Log <= 0 || spent.Work <= 0 {
		t.Errorf("spent %+v, want both the log and the work in it", spent)
	}
}
