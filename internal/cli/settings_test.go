package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// D50 and D68: the resolvers and the reverse proxies trusted to say which client
// they ask for are set, shown and taken away again from the command line, as the
// other lists are.
func TestSettingsTrustedAddresses(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ flag, field, line string }{
		{"--resolvers", "resolvers", "trusted resolvers        "},
		{"--proxies", "proxies", "trusted proxies          "},
	} {
		t.Run(tt.field, func(t *testing.T) {
			t.Parallel()
			trustedAddresses(t, tt.flag, tt.field, tt.line)
		})
	}
}

func trustedAddresses(t *testing.T, flag, field, line string) {
	t.Helper()
	srv := newServer(t)

	if out := mustRun(t, srv, "settings", "show"); !strings.Contains(out, line+"nobody") {
		t.Errorf("a fresh server does not say it believes nobody:\n%s", out)
	}

	set := mustRun(t, srv, "settings", "set", flag, "127.0.0.1,::1")
	if !strings.Contains(set, line+"127.0.0.1/32, ::1/128") {
		t.Errorf("setting the list does not read it back:\n%s", set)
	}

	var shown map[string]any
	if err := json.Unmarshal([]byte(mustRun(t, srv, "settings", "show", "--output", "json")), &shown); err != nil {
		t.Fatalf("the JSON does not parse: %v", err)
	}
	if want := []string{"127.0.0.1/32", "::1/128"}; fmt.Sprint(shown[field]) != fmt.Sprint(want) {
		t.Errorf("the JSON holds %v, want %v", shown[field], want)
	}

	code, _, errOut := run(t, srv, "settings", "set", flag, "front.example.com.")
	if code == ExitOK || !strings.Contains(errOut, "not an address or a CIDR prefix") {
		t.Errorf("a name was accepted as an address: code %d, stderr: %s", code, errOut)
	}

	if out := mustRun(t, srv, "settings", "set", flag, ""); !strings.Contains(out, line+"nobody") {
		t.Errorf("the list cannot be taken away again:\n%s", out)
	}
}
