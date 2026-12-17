package cli

import (
	"strings"
	"testing"
)

// What a shell finds is not what a service finds: its user, its environment and
// the file it may read can all differ, so the table says whose start it is
// (docs/decisions/d58-a-member-is-changed-through-its-own-start.md).
func TestConfigShowSaysWhoseStartItShows(t *testing.T) {
	t.Parallel()

	var stdout, stderr syncBuffer
	if code := Execute(t.Context(), []string{"config", "show"}, &stdout, &stderr); code != ExitOK {
		t.Fatalf("exit code = %d; stderr: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "a service has its own") {
		t.Errorf("the output does not say it shows a start from here:\n%s", stdout.String())
	}
}
