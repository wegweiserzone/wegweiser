package cli

import (
	"context"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"testing"
)

// TestMain keeps the tests away from what weg login kept for whoever runs them:
// the server named there would be asked in place of the default.
//
// Given a command instead of the flags go test passes, the test binary is weg,
// for tests that need a process of their own.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-test.") {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
		defer stop()
		os.Exit(Main(ctx)) //nolint:gocritic // exitAfterDefer: the process is over
	}

	dir, err := os.MkdirTemp("", "weg-cli-test")
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_CONFIG_HOME", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
