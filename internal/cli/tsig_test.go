package cli

import (
	"os"
	"path/filepath"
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

// A secret of one's own is read from a file, so that no process list shows it.
func TestAKeyTakesItsSecretFromAFile(t *testing.T) {
	t.Parallel()
	srv := newServer(t)
	const secret = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	path := filepath.Join(t.TempDir(), "secret.b64")
	if err := os.WriteFile(path, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := mustRun(t, srv, "tsig", "create", "ns2.example.com.", "--secret-file", path); !strings.Contains(out, secret) {
		t.Errorf("the key was made with another secret:\n%s", out)
	}
	code, out, errOut := run(t, srv, "tsig", "create", "ns3.example.com.", "--secret", secret)
	if code != ExitOK || !strings.Contains(out, secret) || !strings.Contains(errOut, "--secret-file") {
		t.Errorf("--secret: exit code %d, %q, %q, want it to work and name --secret-file", code, out, errOut)
	}
}
