package cli

import (
	"os"
	"testing"
)

// TestMain keeps the tests away from what weg login kept for whoever runs them:
// the server named there would be asked in place of the default.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "weg-cli-test")
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_CONFIG_HOME", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
