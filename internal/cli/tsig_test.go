package cli

import (
	"regexp"
	"strings"
	"testing"
)

// The command printed with a key is there to be copied, so it must not take
// anybody off the transfer list (D26).
func TestTheCommandForANewKeyKeepsTheTransferList(t *testing.T) {
	t.Parallel()
	srv := newServer(t)
	printed := func(args ...string) string {
		t.Helper()
		code, _, errOut := run(t, srv, args...)
		if code != ExitOK {
			t.Fatalf("%v: exit code %d; stderr: %s", args, code, errOut)
		}
		return errOut
	}
	command := regexp.MustCompile("`weg (settings set --transfer-allow [^`]+)`")

	for _, key := range []string{"ns2.example.com.", "ns3.example.com."} {
		hint := command.FindStringSubmatch(printed("tsig", "create", key))
		if hint == nil {
			t.Fatalf("creating %s printed no command for the transfer list", key)
		}
		mustRun(t, srv, strings.Fields(hint[1])...)
	}
	got := mustRun(t, srv, "settings", "show", "--output", "json")
	for _, want := range []string{`"key:ns2.example.com."`, `"key:ns3.example.com."`} {
		if !strings.Contains(got, want) {
			t.Errorf("%s is not on the transfer list:\n%s", want, got)
		}
	}

	if again := printed("tsig", "show", "ns2.example.com."); command.MatchString(again) ||
		!strings.Contains(again, "It is on the transfer list") {
		t.Errorf("a key that is on the list is shown with %q", again)
	}
}
