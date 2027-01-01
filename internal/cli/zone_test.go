package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api"
	"github.com/wegweiserzone/wegweiser/internal/apply"
	"github.com/wegweiserzone/wegweiser/internal/dns"
	"github.com/wegweiserzone/wegweiser/internal/metrics"
	"github.com/wegweiserzone/wegweiser/internal/publish"
	"github.com/wegweiserzone/wegweiser/internal/store"
	"github.com/wegweiserzone/wegweiser/internal/store/sqlite"
	"github.com/wegweiserzone/wegweiser/internal/stream"
)

const zonefileText = `$ORIGIN example.com.
$TTL 3600
@	IN	SOA	ns1.example.com. hostmaster.example.com. (
		2026081801 7200 900 1209600 3600 )
@	IN	NS	ns1.example.com.
ns1	IN	A	192.0.2.53
www	IN	A	192.0.2.10
sub	IN	NS	ns1.sub.example.com.
buried.sub IN	TXT	"never answered"
`

// server brings up a real API on a loopback port, because a command whose only
// test is against a stub proves that the stub matches the command rather than
// that either matches the server.
type server struct {
	addr   string
	token  string
	stream *stream.Hub

	// store is the database behind it, for the one test that has to reach
	// past the API to produce a state the API refuses to produce.
	store store.Store
}

// newServer starts one, with the API configured the way `weg serve` configures
// it. A tweak adjusts that configuration for a test that needs a dependency
// this helper has no reason to build, the way the API's own harness does.
func newServer(t *testing.T, tweak ...func(*api.Config)) server {
	t.Helper()

	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(t.TempDir(), "weg.db")})
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	t.Cleanup(func() {
		if cerr := st.Close(); cerr != nil {
			t.Errorf("close the database: %v", cerr)
		}
	})
	if merr := st.Migrate(t.Context()); merr != nil {
		t.Fatalf("migrate: %v", merr)
	}

	// The snapshot follows every write, as in `weg serve`, so that what the
	// commands are told about the wire (weg ask) is what the wire would say.
	holder := &snapshots{}
	pub, err := publish.New(publish.Config{
		Store: st, Snapshots: holder,
		OnError: func(err error) { t.Errorf("the publisher reported a fault: %v", err) },
	})
	if err != nil {
		t.Fatalf("build the publisher: %v", err)
	}
	if lerr := pub.Load(t.Context()); lerr != nil {
		t.Fatalf("build the first snapshot: %v", lerr)
	}

	applier, err := apply.New(st, apply.Options{OnApplied: pub.Applied})
	if err != nil {
		t.Fatalf("build the applier: %v", err)
	}
	token, err := api.EnsureBootstrapToken(t.Context(), st, applier, time.Now(), nil)
	if err != nil {
		t.Fatalf("mint a token: %v", err)
	}
	// Minted as weg serve mints it, so that a session can be opened.
	if _, _, rerr := applier.RotateSessionKeys(t.Context()); rerr != nil {
		t.Fatalf("mint the session key: %v", rerr)
	}

	hub := stream.NewHub(stream.Options{})
	cfg := api.Config{
		Store: st, Applier: applier, Snapshots: holder,
		Metrics: metrics.New(), Stream: hub,
		OnError: func(err error) { t.Errorf("the server reported a fault: %v", err) },
	}
	for _, adjust := range tweak {
		adjust(&cfg)
	}
	apiSrv, handler, err := api.New(cfg)
	if err != nil {
		t.Fatalf("build the API: %v", err)
	}
	t.Cleanup(func() {
		if cerr := apiSrv.Close(); cerr != nil {
			t.Errorf("close the API: %v", cerr)
		}
	})

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve: %v", err)
		}
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			t.Errorf("shutdown: %v", err)
		}
	})

	return server{addr: "http://" + l.Addr().String(), token: token, stream: hub, store: st}
}

type snapshots struct{ current atomic.Pointer[dns.Snapshot] }

func (s *snapshots) Snapshot() *dns.Snapshot     { return s.current.Load() }
func (s *snapshots) SetSnapshot(n *dns.Snapshot) { s.current.Store(n) }

func TestZoneImportAndExport(t *testing.T) {
	t.Parallel()
	srv := newServer(t)

	path := filepath.Join(t.TempDir(), "db.example.com")
	writeFile(t, path, zonefileText)

	var stdout, stderr syncBuffer
	code := Execute(t.Context(), []string{
		"zone", "import", path, "--server", srv.addr, "--token", srv.token,
	}, &stdout, &stderr)

	if code != ExitOK {
		t.Fatalf("exit code = %d; stderr: %s", code, stderr.String())
	}
	got := stdout.String()

	if !strings.Contains(got, "imported example.com.") || !strings.Contains(got, "serial 2026081801") {
		t.Errorf("output = %q, want the zone and the serial it kept", got)
	}

	t.Run("it says what it left out, in words", func(t *testing.T) {
		// A person running a migration has to see this; a JSON field nobody
		// looked at is not telling them.
		if !strings.Contains(got, "skipped") || !strings.Contains(got, "buried.sub.example.com.") {
			t.Errorf("output = %q, want the record below the delegation named", got)
		}
	})

	t.Run("it offers the reverse zone that would be needed", func(t *testing.T) {
		if !strings.Contains(got, "2.0.192.in-addr.arpa.") {
			t.Errorf("output = %q, want the reverse zone offered (D6)", got)
		}
	})

	t.Run("exporting writes the file to standard output", func(t *testing.T) {
		var out, errOut syncBuffer
		if c := Execute(t.Context(), []string{
			"zone", "export", "example.com", "--server", srv.addr, "--token", srv.token,
		}, &out, &errOut); c != ExitOK {
			t.Fatalf("exit code = %d; stderr: %s", c, errOut.String())
		}
		text := out.String()
		if !strings.HasPrefix(text, "$ORIGIN example.com.") {
			t.Errorf("the export does not start with the origin:\n%s", text)
		}
		if !strings.Contains(text, "www.example.com.\t3600\tIN\tA\t192.0.2.10") {
			t.Errorf("the export is missing a record:\n%s", text)
		}
	})

	t.Run("a trailing dot is optional, as everywhere else", func(t *testing.T) {
		var out, errOut syncBuffer
		if c := Execute(t.Context(), []string{
			"zone", "export", "example.com.", "--server", srv.addr, "--token", srv.token,
		}, &out, &errOut); c != ExitOK {
			t.Fatalf("exit code = %d; stderr: %s", c, errOut.String())
		}
	})

	t.Run("--output json reports the same thing to a script", func(t *testing.T) {
		var out, errOut syncBuffer
		if c := Execute(t.Context(), []string{
			"zone", "export", "example.com", "--server", srv.addr, "--token", srv.token,
			"--output", "json",
		}, &out, &errOut); c != ExitOK {
			t.Fatalf("exit code = %d; stderr: %s", c, errOut.String())
		}
		var got zoneExported
		if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
			t.Fatalf("decode: %v (%s)", err, out.String())
		}
		if got.Zone != "example.com." || !strings.Contains(got.Content, "$ORIGIN") {
			t.Errorf("json = %+v, want the zone and its file", got)
		}
	})
}

// D3: an address that already answers with another name is said, whichever
// command came across it.
func TestImportAndReconcileSayWhoHoldsAnAddress(t *testing.T) {
	t.Parallel()
	srv := newServer(t)

	mustRun(t, srv, "zone", "create", "192.0.2.0/24")
	mustRun(t, srv, "zone", "create", "one.example")
	mustRun(t, srv, "record", "add", "one.example", "www", "A", "192.0.2.10")
	const held = "192.0.2.10 already answers with www.one.example."

	path := filepath.Join(t.TempDir(), "db.example.com")
	writeFile(t, path, zonefileText)
	if out := mustRun(t, srv, "zone", "import", path); !strings.Contains(out, held) {
		t.Errorf("import said %q, want %q in it", out, held)
	}
	mustRun(t, srv, "zone", "delete", "example.com", "--yes")
	var imported zoneImported
	out := mustRun(t, srv, "zone", "import", path, "--output", "json")
	if err := json.Unmarshal([]byte(out), &imported); err != nil || len(imported.Conflicts) != 1 {
		t.Errorf("import said %s (%v), want the conflict in it", out, err)
	}

	if out := mustRun(t, srv, "zone", "reconcile", "192.0.2.0/24"); !strings.Contains(out, "needed nothing") ||
		!strings.Contains(out, held) {
		t.Errorf("reconcile said %q, want that nothing was needed and %q", out, held)
	}
}

func TestZoneImportFromAPipe(t *testing.T) {
	t.Parallel()
	srv := newServer(t)

	var stdout, stderr syncBuffer
	opts := &options{stdout: &stdout, stderr: &stderr, stdin: strings.NewReader(zonefileText)}
	root := newRootCommand(opts)
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs([]string{"zone", "import", "--server", srv.addr, "--token", srv.token})

	if err := root.Execute(); err != nil {
		t.Fatalf("execute: %v; stderr: %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "imported example.com.") {
		t.Errorf("output = %q", stdout.String())
	}
}

func TestZoneCommandFailures(t *testing.T) {
	t.Parallel()

	t.Run("no server there", func(t *testing.T) {
		t.Parallel()

		var stdout, stderr syncBuffer
		code := Execute(t.Context(), []string{
			"zone", "export", "example.com", "--server", "127.0.0.1:1", "--token", "weg_x",
		}, &stdout, &stderr)
		if code != ExitError {
			t.Errorf("exit code = %d, want %d", code, ExitError)
		}
		if !strings.Contains(stderr.String(), "is it running") {
			t.Errorf("stderr = %q, want advice rather than a dial error", stderr.String())
		}
	})

	t.Run("a zone that is not there", func(t *testing.T) {
		t.Parallel()
		srv := newServer(t)

		var stdout, stderr syncBuffer
		code := Execute(t.Context(), []string{
			"zone", "export", "nowhere.example", "--server", srv.addr, "--token", srv.token,
		}, &stdout, &stderr)
		if code != ExitError {
			t.Errorf("exit code = %d, want %d", code, ExitError)
		}
		if !strings.Contains(stderr.String(), "nowhere.example.") {
			t.Errorf("stderr = %q, want it to name the zone", stderr.String())
		}
	})

	t.Run("a file that is not a zone", func(t *testing.T) {
		t.Parallel()
		srv := newServer(t)

		path := filepath.Join(t.TempDir(), "fragment")
		writeFile(t, path, "www.example.com. IN A 192.0.2.1\n")

		var stdout, stderr syncBuffer
		code := Execute(t.Context(), []string{
			"zone", "import", path, "--server", srv.addr, "--token", srv.token,
		}, &stdout, &stderr)
		if code != ExitError {
			t.Errorf("exit code = %d, want %d", code, ExitError)
		}
		if !strings.Contains(stderr.String(), "fragment") {
			t.Errorf("stderr = %q, want the server's reason", stderr.String())
		}
	})

	t.Run("a file that is not there", func(t *testing.T) {
		t.Parallel()

		var stdout, stderr syncBuffer
		code := Execute(t.Context(), []string{
			"zone", "import", "/nonexistent/db.example.com",
			"--server", "127.0.0.1:1", "--token", "weg_x",
		}, &stdout, &stderr)
		if code != ExitError {
			t.Errorf("exit code = %d, want %d", code, ExitError)
		}
	})
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// TestZoneWithoutAToken has no t.Parallel anywhere in its chain: it clears the
// environment variable a token would otherwise come from, and that is
// process-wide. An empty configuration directory keeps a session the person
// running the tests holds from standing in for the token.
func TestZoneWithoutAToken(t *testing.T) {
	t.Setenv(tokenEnv, "")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	var stdout, stderr syncBuffer
	code := Execute(t.Context(), []string{"zone", "export", "example.com"}, &stdout, &stderr)

	if code != ExitUsage {
		t.Errorf("exit code = %d, want %d", code, ExitUsage)
	}
	// The message has to say where a token comes from. "unauthorized" would
	// leave somebody who has never run this before with nowhere to go.
	if !strings.Contains(stderr.String(), tokenEnv) {
		t.Errorf("stderr = %q, want it to name the environment variable", stderr.String())
	}
}

// weg ask answers with what the server answers, the kind of answer first.
func TestAsk(t *testing.T) {
	t.Parallel()
	srv := newServer(t)
	mustRun(t, srv, "zone", "create", "example.com")
	mustRun(t, srv, "record", "add", "example.com", "www", "A", "192.0.2.10")

	out := mustRun(t, srv, "ask", "www.example.com")
	if !strings.HasPrefix(out, "NOERROR from example.com.: 1 record") ||
		!strings.Contains(out, "www.example.com.  3600  IN  A  192.0.2.10") {
		t.Errorf("weg ask www.example.com says:\n%s", out)
	}
	if out := mustRun(t, srv, "ask", "nope.example.com"); !strings.HasPrefix(out, "NXDOMAIN from example.com.: no such name") {
		t.Errorf("weg ask nope.example.com says:\n%s", out)
	}
	if out := mustRun(t, srv, "ask", "example.org", "mx"); !strings.HasPrefix(out, "REFUSED: ") {
		t.Errorf("weg ask example.org mx says:\n%s", out)
	}
}
