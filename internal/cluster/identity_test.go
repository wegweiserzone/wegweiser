package cluster

import (
	"strings"
	"testing"

	"github.com/wegweiserzone/wegweiser/internal/id"
)

func TestAnIdentifierIsMintedOnceAndKept(t *testing.T) {
	t.Parallel()
	st, dir := newStore(t), t.TempDir()

	first, err := Identity(t.Context(), st, dir, "")
	if err != nil {
		t.Fatalf("Identity: %v", err)
	}
	if !id.Valid(first) {
		t.Errorf("the minted identifier %q is not one", first)
	}
	again, err := Identity(t.Context(), st, dir, "")
	if err != nil {
		t.Fatalf("Identity a second time: %v", err)
	}
	if again != first {
		t.Errorf("the second start is member %q, want the %q minted on the first", again, first)
	}
}

func TestAConfiguredIdentifierIsTakenAndThenHeldTo(t *testing.T) {
	t.Parallel()
	m := startMember(t, "ns1")
	st, dir := m.store, m.dir
	if err := m.applier.Exclusive(t.Context(), m.node.Init); err != nil {
		t.Fatalf("Init: %v", err)
	}
	m.stop(t)

	if got, err := Identity(t.Context(), st, dir, "ns1"); err != nil || got != "ns1" {
		t.Fatalf("Identity with ns1 configured = %q, %v; want ns1", got, err)
	}
	if got, err := Identity(t.Context(), st, dir, "ns1"); err != nil || got != "ns1" {
		t.Errorf("the same file a second time = %q, %v; want ns1 again", got, err)
	}
	if got, err := Identity(t.Context(), st, dir, ""); err != nil || got != "ns1" {
		t.Errorf("a file that names nothing = %q, %v; want the ns1 already held", got, err)
	}

	_, err := Identity(t.Context(), st, dir, "ns2")
	if err == nil || !strings.Contains(err.Error(), `is member "ns1"`) {
		t.Errorf("a file naming ns2 = %v, want a refusal saying the node is ns1", err)
	}
}

// A join can be turned down over the name, and the next one is under another.
func TestANodeThatWasInNoClusterTakesAnotherIdentifier(t *testing.T) {
	t.Parallel()
	m := startMember(t, "ns1")
	m.stop(t)

	for _, name := range []string{"ns1", "ns2"} {
		if got, err := Identity(t.Context(), m.store, m.dir, name); err != nil || got != name {
			t.Fatalf("Identity with %s configured = %q, %v", name, got, err)
		}
	}
	if got, err := Identity(t.Context(), m.store, m.dir, ""); err != nil || got != "ns2" {
		t.Errorf("a file that names nothing = %q, %v; want the ns2 held last", got, err)
	}
}
