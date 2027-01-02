package main

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// Given this, the test binary is weg, for a test that sends it signals.
const asWeg = "WEG_TEST_RUN"

func TestMain(m *testing.M) {
	if os.Getenv(asWeg) != "" {
		os.Exit(run())
	}
	os.Exit(m.Run())
}

// A command that waits for input it never gets is ended by the second Ctrl-C.
// A terminal that goes away twice ends nothing, because weg setup may be
// putting back what it did.
func TestASecondSignal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		sig  syscall.Signal
		ends bool
	}{
		{syscall.SIGINT, true},
		{syscall.SIGTERM, true},
		{syscall.SIGHUP, false},
	} {
		t.Run(tc.sig.String(), func(t *testing.T) {
			t.Parallel()
			cmd := exec.CommandContext(t.Context(), os.Args[0], "idp", "add", "oidc", "x", "--issuer", "https://example.com",
				"--client-id", "x", "--redirect-uri", "https://example.com/", "--client-secret-file", "-")
			cmd.Env = append(os.Environ(), asWeg+"=1")
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			var waited error
			done := make(chan struct{})
			go func() { waited = cmd.Wait(); close(done) }()

			// Long enough for it to start, and for the first signal to be seen.
			for i := range 2 {
				select {
				case <-done:
					t.Fatalf("it ended after %d signals: %v", i, waited)
				case <-time.After(2 * time.Second):
				}
				if err := cmd.Process.Signal(tc.sig); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-done:
				if got := cmd.ProcessState.String(); !tc.ends || got != "signal: "+tc.sig.String() {
					t.Errorf("it ended with %s", got)
				}
			case <-time.After(2 * time.Second):
				if tc.ends {
					t.Error("it is still there after two signals")
				}
				if err := cmd.Process.Kill(); err != nil {
					t.Error(err)
				}
				<-done
			}
		})
	}
}
