package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	raftboltdb "github.com/hashicorp/raft-boltdb/v2"
	wire "github.com/miekg/dns"

	"github.com/wegweiserzone/wegweiser/internal/api"
	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/config"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// clusterSecret is the secret every member in these tests holds.
var clusterSecret = []byte("0123456789abcdef0123456789abcdef")

// The ports freeAddr has handed out in this run, so that it never hands out
// one twice.
var (
	freePortsMu sync.Mutex
	freePorts   = map[int]bool{}
)

// freeAddr is a loopback address nothing listens on, for a member that has to
// advertise its port before it binds it.
//
// The port comes from below the range a kernel hands out for port 0, which
// starts at 32768 on Linux and higher elsewhere. Every other server these tests
// start binds port 0, and a port taken from that range, given back and bound
// again later, could be handed to one of them in between: that was the
// "address already in use" a cluster test failed with now and then. Down here
// only another call to this function competes, and those take turns.
func freeAddr(t *testing.T) string {
	t.Helper()
	freePortsMu.Lock()
	defer freePortsMu.Unlock()

	for range 100 {
		port := 20000 + rand.IntN(12000)
		if freePorts[port] {
			continue
		}
		l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			continue
		}
		addr := l.Addr().String()
		if err := l.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		freePorts[port] = true
		return addr
	}
	t.Fatal("no free port below the kernel's own range in 100 tries")
	return ""
}

// clusterConfig writes a configuration file with a cluster section, and
// returns its path and the address the node advertises.
func clusterConfig(t *testing.T) (path, advertise string) {
	t.Helper()
	advertise = freeAddr(t)
	body := "cluster:\n" +
		"  listen: \"" + advertise + "\"\n" +
		"  advertise: \"" + advertise + "\"\n" +
		"  secret: \"" + base64.StdEncoding.EncodeToString(clusterSecret) + "\"\n"
	path = filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write the configuration: %v", err)
	}
	return path, advertise
}

// serving starts `weg serve` with args in the background, and returns what it
// reported once it was answering and what it wrote to standard error. The
// server is stopped when the test ends, and has to stop cleanly.
func serving(t *testing.T, args ...string) (serveStatus, *syncBuffer) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	pr, pw := io.Pipe()
	stderr := &syncBuffer{}
	done := make(chan int, 1)
	go func() {
		code := Execute(ctx, append([]string{
			"serve", "--listen", "127.0.0.1:0", "--api-listen", "127.0.0.1:0", "--output", "json",
		}, args...), pw, stderr)
		pw.Close()
		done <- code
	}()
	t.Cleanup(func() {
		cancel()
		pr.Close()
		select {
		case code := <-done:
			if code != ExitOK {
				t.Errorf("exit code = %d, want %d; stderr: %s", code, ExitOK, stderr.String())
			}
		case <-time.After(10 * time.Second):
			t.Error("the server did not stop after its context was cancelled")
		}
	})

	var status serveStatus
	if err := json.NewDecoder(pr).Decode(&status); err != nil {
		t.Fatalf("read the status: %v (stderr: %s)", err, stderr.String())
	}
	return status, stderr
}

// Two servers become a cluster the way an operator makes one: the first is
// started as a cluster with `weg cluster init`, and the second joins it from
// its first start (docs/decisions/d44-starting-and-joining.md).
func TestTwoServersBecomeACluster(t *testing.T) {
	t.Parallel()

	confA, advertiseA := clusterConfig(t)
	a, stderrA := serving(t, "--config", confA, "--db", seedDatabase(t))
	token := bootstrapToken(t, awaitStderr(t, stderrA, api.TokenPrefix))

	var stdout, stderr syncBuffer
	if code := Execute(t.Context(), []string{
		"cluster", "init", "--server", a.APIAddress, "--token", token, "--output", "json",
	}, &stdout, &stderr); code != ExitOK {
		t.Fatalf("cluster init: exit code %d; stderr: %s", code, stderr.String())
	}
	var started clusterStarted
	if err := json.Unmarshal([]byte(stdout.String()), &started); err != nil {
		t.Fatalf("read what cluster init reported: %v (%q)", err, stdout.String())
	}
	if started.Address != advertiseA || started.Member == "" {
		t.Errorf("cluster init reported %+v, want the first member at %s", started, advertiseA)
	}

	confB, advertiseB := clusterConfig(t)
	b, stderrB := serving(t, "--config", confB, "--db", filepath.Join(t.TempDir(), "weg.db"),
		"--join", started.Address)

	if b.Cluster == nil || !b.Cluster.Replicating || b.Cluster.Advertise != advertiseB {
		t.Errorf("cluster status = %+v, want a member advertising %s", b.Cluster, advertiseB)
	}
	t.Run("the new member answers from the cluster's data", func(t *testing.T) {
		if b.Zones != 1 {
			t.Errorf("it reported %d zones at start, want the founder's 1", b.Zones)
		}
		got := ask(t, b.Address, "www.example.com.", zone.TypeA)
		if got.Rcode != wire.RcodeSuccess || len(got.Answer) != 1 {
			t.Errorf("rcode = %s, answer = %v, want the founder's record",
				wire.RcodeToString[got.Rcode], got.Answer)
		}
	})
	// D32: credentials are the cluster's, so the founder's token works on the
	// new member, and the new member mints none of its own.
	t.Run("the founder's token works there, and it mints none", func(t *testing.T) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
			"http://"+b.APIAddress+"/api/v1/zones", http.NoBody)
		if err != nil {
			t.Fatalf("build the request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("list the zones on the new member: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("the founder's token on the new member: status %d, want 200", resp.StatusCode)
		}
		if strings.Contains(stderrB.String(), api.TokenPrefix) {
			t.Errorf("the new member showed a bootstrap token of its own:\n%s", stderrB.String())
		}
	})

	// D40: a write sent to a member that does not lead reaches the one that
	// does, and from there every member answers it.
	t.Run("a write sent to the new member reaches the whole cluster", func(t *testing.T) {
		var stdout, stderr syncBuffer
		if code := Execute(t.Context(), []string{
			"zone", "create", "two.example.", "--server", b.APIAddress, "--token", token,
		}, &stdout, &stderr); code != ExitOK {
			t.Fatalf("zone create on the new member: exit code %d; stderr: %s", code, stderr.String())
		}
		for _, s := range []serveStatus{a, b} {
			deadline := time.Now().Add(10 * time.Second)
			for {
				got := ask(t, s.Address, "two.example.", zone.TypeSOA)
				if got.Rcode == wire.RcodeSuccess && got.Authoritative {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("%s does not answer for the zone created through the new member: %s",
						s.Address, wire.RcodeToString[got.Rcode])
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
	})

	t.Run("either member lists both, and says which leads", func(t *testing.T) {
		for _, s := range []serveStatus{a, b} {
			var stdout, stderr syncBuffer
			if code := Execute(t.Context(), []string{
				"cluster", "status", "--server", s.APIAddress, "--token", token, "--output", "json",
			}, &stdout, &stderr); code != ExitOK {
				t.Fatalf("cluster status on %s: exit code %d; stderr: %s", s.APIAddress, code, stderr.String())
			}
			var st gen.ClusterStatus
			if err := json.Unmarshal([]byte(stdout.String()), &st); err != nil {
				t.Fatalf("read the status: %v (%q)", err, stdout.String())
			}
			leaders := map[string]bool{}
			for _, m := range st.Members {
				if m.Leader {
					leaders[m.Address] = true
				}
			}
			if len(st.Members) != 2 || len(leaders) != 1 || !leaders[advertiseA] {
				t.Errorf("%s lists %+v, want two members with the founder leading", s.APIAddress, st.Members)
			}
			// D47: the member asked asks the other how far it has got.
			for _, m := range st.Members {
				if m.Progress == nil || m.Progress.Applied == 0 {
					t.Errorf("%s says of %s: %+v, want how far it has got", s.APIAddress, m.Id, m)
				}
			}
		}

		var stdout, stderr syncBuffer
		if code := Execute(t.Context(), []string{
			"cluster", "status", "--server", b.APIAddress, "--token", token,
		}, &stdout, &stderr); code != ExitOK {
			t.Fatalf("cluster status: exit code %d; stderr: %s", code, stderr.String())
		}
		for _, want := range []string{"(this one)", "leader", "voter", "current", advertiseB} {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("the status does not say %q:\n%s", want, stdout.String())
			}
		}
	})

	t.Run("each answer of a watch is a YAML document of its own", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), watchInterval*3/2)
		defer cancel()
		var stdout, stderr syncBuffer
		if code := Execute(ctx, []string{
			"cluster", "status", "--watch", "--server", b.APIAddress, "--token", token, "--output", "yaml",
		}, &stdout, &stderr); code != ExitOK {
			t.Fatalf("exit code %d; stderr: %s", code, stderr.String())
		}
		out := stdout.String()
		if got := strings.Count("\n"+out, "\n---\n"); got < 2 || !strings.HasPrefix(out, "---\n") {
			t.Errorf("%d documents, want at least 2:\n%s", got, out)
		}
	})

	t.Run("a cluster is started once", func(t *testing.T) {
		var stdout, stderr syncBuffer
		if code := Execute(t.Context(), []string{
			"cluster", "init", "--server", a.APIAddress, "--token", token,
		}, &stdout, &stderr); code == ExitOK {
			t.Error("starting the cluster a second time succeeded")
		}
		if !strings.Contains(stderr.String(), "already") {
			t.Errorf("stderr = %q, want it to say this node is a member already", stderr.String())
		}
	})

	// D46: a member that leaves keeps answering, refuses writes, and says so;
	// the founder goes on alone.
	t.Run("the new member leaves, and the founder goes on", func(t *testing.T) {
		run := func(args ...string) (string, string, int) {
			var stdout, stderr syncBuffer
			code := Execute(t.Context(), append(args, "--token", token), &stdout, &stderr)
			return stdout.String(), stderr.String(), code
		}
		if _, stderr, code := run("cluster", "leave", "--server", b.APIAddress, "--yes"); code != ExitOK {
			t.Fatalf("cluster leave: exit code %d; stderr: %s", code, stderr)
		}

		deadline := time.Now().Add(10 * time.Second)
		for {
			stdout, _, _ := run("cluster", "status", "--server", b.APIAddress)
			if strings.Contains(stdout, "taken out of the cluster") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the member that left does not say so:\n%s", stdout)
			}
			time.Sleep(20 * time.Millisecond)
		}
		if got := ask(t, b.Address, "two.example.", zone.TypeSOA); got.Rcode != wire.RcodeSuccess {
			t.Errorf("the member that left answers %s for a zone it held", wire.RcodeToString[got.Rcode])
		}
		// Health knows only that it is not current, and must not claim why.
		if stdout, _, _ := run("health", "--server", b.APIAddress); !strings.Contains(stdout, "no longer takes part") ||
			strings.Contains(stdout, "could not apply") {
			t.Errorf("weg health on the member that left says:\n%s", stdout)
		}
		if _, stderr, code := run("zone", "create", "three.example.", "--server", b.APIAddress); code == ExitOK ||
			!strings.Contains(stderr, "taken out of the cluster") {
			t.Errorf("a write on the member that left: exit code %d, stderr %q; want it refused", code, stderr)
		}

		if _, stderr, code := run("zone", "create", "three.example.", "--server", a.APIAddress); code != ExitOK {
			t.Errorf("a write on the founder alone: exit code %d; stderr: %s", code, stderr)
		}
		stdout, _, _ := run("cluster", "status", "--server", a.APIAddress, "--output", "json")
		var st gen.ClusterStatus
		if err := json.Unmarshal([]byte(stdout), &st); err != nil || len(st.Members) != 1 {
			t.Errorf("the founder lists %+v (%v), want itself alone", st.Members, err)
		}
	})
}

// What a node holds before it joins is in no entry of the cluster's log, so
// it joins with an empty database or not at all (D32).
func TestServeWillNotJoinWithData(t *testing.T) {
	t.Parallel()
	conf, _ := clusterConfig(t)

	var stdout, stderr syncBuffer
	code := Execute(t.Context(), []string{
		"serve", "--config", conf, "--listen", "127.0.0.1:0", "--api-listen", "127.0.0.1:0",
		"--db", seedDatabase(t), "--join", freeAddr(t),
	}, &stdout, &stderr)

	if code != ExitError {
		t.Errorf("exit code = %d, want %d", code, ExitError)
	}
	if got := stderr.String(); !strings.Contains(got, "empty database") || !strings.Contains(got, "1 zone") {
		t.Errorf("stderr = %q, want it to say the database has to be empty and what it holds", got)
	}
}

// A cluster section alone makes nobody a member: until a cluster is started
// or joined, the node is an ordinary server, bootstrap token and all (D44).
func TestServeWithAClusterSectionIsAServerUntilItJoins(t *testing.T) {
	t.Parallel()
	conf, _ := clusterConfig(t)

	status, stderr := serving(t, "--config", conf, "--db", seedDatabase(t))
	if status.Cluster == nil || status.Cluster.Replicating || status.Cluster.Member == "" {
		t.Errorf("cluster status = %+v, want a node with an identifier and no cluster yet", status.Cluster)
	}
	awaitStderr(t, stderr, api.TokenPrefix)
}

// Started without the section, a member would take writes of its own that no
// other one sees. The directory alone makes nobody a member: a server that had
// the section and never was in a cluster has one too.
func TestAMemberDoesNotStartWithoutItsClusterSection(t *testing.T) {
	t.Parallel()
	db := filepath.Join(t.TempDir(), "weg.db")
	dir := config.RaftDir(db)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	logs, err := raftboltdb.NewBoltStore(filepath.Join(dir, "raft.db"))
	if err != nil {
		t.Fatalf("NewBoltStore: %v", err)
	}
	refused := func(when string) {
		var stdout, stderr syncBuffer
		code := Execute(t.Context(), []string{
			"serve", "--listen", "127.0.0.1:0", "--api-listen", "127.0.0.1:0", "--db", db,
		}, &stdout, &stderr)
		if got := stderr.String(); code != ExitError || !strings.Contains(got, "--config") || !strings.Contains(got, dir) {
			t.Errorf("%s: exit code %d, stderr %q; want it refused over the cluster section", when, code, got)
		}
		if _, serr := os.Stat(db); !errors.Is(serr, fs.ErrNotExist) {
			t.Errorf("%s: the database was opened (%v)", when, serr)
		}
	}

	refused("while the member runs")
	if serr := logs.SetUint64([]byte("CurrentTerm"), 1); serr != nil {
		t.Fatalf("SetUint64: %v", serr)
	}
	if cerr := logs.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	refused("with a log that has a term in it")

	if logs, err = raftboltdb.NewBoltStore(filepath.Join(dir, "raft.db")); err != nil {
		t.Fatalf("NewBoltStore: %v", err)
	}
	if serr := logs.SetUint64([]byte("CurrentTerm"), 0); serr != nil {
		t.Fatalf("SetUint64: %v", serr)
	}
	if cerr := logs.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	serving(t, "--db", db)
}

// Without a cluster section, starting one is refused, and says what is missing.
func TestClusterInitNeedsAClusterSection(t *testing.T) {
	t.Parallel()
	status, stderr := serving(t, "--db", seedDatabase(t))
	token := bootstrapToken(t, awaitStderr(t, stderr, api.TokenPrefix))

	var stdout, errOut syncBuffer
	if code := Execute(t.Context(), []string{
		"cluster", "init", "--server", status.APIAddress, "--token", token,
	}, &stdout, &errOut); code == ExitOK {
		t.Fatal("a node without a cluster section started a cluster")
	}
	if !strings.Contains(errOut.String(), "cluster section") {
		t.Errorf("stderr = %q, want it to name the missing cluster section", errOut.String())
	}
}

func TestServeRefusesJoinFlagsThatMeanNothing(t *testing.T) {
	t.Parallel()
	conf, _ := clusterConfig(t)

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"--join without a cluster section", []string{"--join", "192.0.2.1:8054"}, "cluster section"},
		{"--role without --join", []string{"--config", conf, "--role", "nonvoter"}, "needs --join"},
		{"a role there is not", []string{"--config", conf, "--join", "192.0.2.1:8054", "--role", "witness"},
			"not a role"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr syncBuffer
			args := append([]string{"serve", "--listen", "127.0.0.1:0", "--api-listen", "127.0.0.1:0",
				"--db", filepath.Join(t.TempDir(), "weg.db")}, tc.args...)
			if code := Execute(t.Context(), args, &stdout, &stderr); code == ExitOK {
				t.Fatalf("exit code = %d, want a failure", code)
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("stderr = %q, want it to say %q", stderr.String(), tc.want)
			}
		})
	}
}

// A service is told to join through its environment rather than a changed
// command line (D58), so the variables are refused for the same reasons the
// flags are. Not parallel: t.Setenv changes the whole process.
func TestServeReadsJoinFromTheEnvironment(t *testing.T) {
	conf, _ := clusterConfig(t)

	for _, tc := range []struct {
		name string
		env  map[string]string
		args []string
		want string
	}{
		{"WEG_JOIN without a cluster section", map[string]string{"WEG_JOIN": "192.0.2.1:8054"}, nil, "cluster section"},
		{"WEG_ROLE without a join", map[string]string{"WEG_ROLE": "nonvoter"}, []string{"--config", conf}, "needs --join"},
		{"a role there is not", map[string]string{"WEG_JOIN": "192.0.2.1:8054", "WEG_ROLE": "witness"},
			[]string{"--config", conf}, "not a role"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			// A variable that is not read lets the server start; the deadline
			// turns that into a failure here instead of a hung test.
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			var stdout, stderr syncBuffer
			args := append([]string{"serve", "--listen", "127.0.0.1:0", "--api-listen", "127.0.0.1:0",
				"--db", filepath.Join(t.TempDir(), "weg.db")}, tc.args...)
			if code := Execute(ctx, args, &stdout, &stderr); code == ExitOK {
				t.Fatalf("exit code = %d, want a failure", code)
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("stderr = %q, want it to say %q", stderr.String(), tc.want)
			}
		})
	}
}

// A flag given on the command line wins over the environment, as it does for
// every setting (D11).
func TestJoinFlagsWinOverTheEnvironment(t *testing.T) {
	t.Setenv("WEG_JOIN", "192.0.2.1:8054")
	t.Setenv("WEG_ROLE", "nonvoter")

	j := joinFlags{addr: "192.0.2.2:8054", role: "voter"}
	j.fromEnv(func(string) bool { return true })
	if j.addr != "192.0.2.2:8054" || j.role != "voter" {
		t.Errorf("with both flags given: %+v, want the flags", j)
	}

	j = joinFlags{role: "voter"}
	j.fromEnv(func(string) bool { return false })
	if j.addr != "192.0.2.1:8054" || j.role != "nonvoter" {
		t.Errorf("with no flag given: %+v, want the environment", j)
	}
}

// The secret is the cluster: whoever reads it can speak as any member (D43).
// So showing the configuration says that there is one, and not what it is.
func TestConfigShowKeepsTheClusterSecret(t *testing.T) {
	t.Parallel()
	conf, _ := clusterConfig(t)

	var stdout, stderr syncBuffer
	if code := Execute(t.Context(), []string{"config", "show", "--config", conf}, &stdout, &stderr); code != ExitOK {
		t.Fatalf("exit code = %d; stderr: %s", code, stderr.String())
	}
	out := stdout.String()
	if strings.Contains(out, base64.StdEncoding.EncodeToString(clusterSecret)) || strings.Contains(out, string(clusterSecret)) {
		t.Errorf("the secret is in what was shown:\n%s", out)
	}
	if !strings.Contains(out, "(256 bits)") {
		t.Errorf("the output does not say there is a secret, and how long:\n%s", out)
	}
}

// A port that takes no connections has no remote to name, which ended the
// server instead of a line in its log.
func TestAClusterPortThatFailsIsLogged(t *testing.T) {
	t.Parallel()
	var log syncBuffer
	refused := refusedTo(slog.New(slog.NewTextHandler(&log, nil)))
	refused(nil, errors.New("too many open files"))
	refused(&net.TCPAddr{IP: net.IPv4(192, 0, 2, 9), Port: 4711}, errors.New("no secret"))
	wantInOrder(t, log.String(), "level=ERROR", "too many open files", "level=WARN", "192.0.2.9:4711", "no secret")

	// Strangers can have it turn away as many as they like.
	refused(nil, errors.New("too many open files"))
	refused(&net.TCPAddr{IP: net.IPv4(192, 0, 2, 9), Port: 4712}, errors.New("no secret"))
	if got := strings.Count(log.String(), "\n"); got != 2 {
		t.Errorf("%d lines within a minute, want the two first ones:\n%s", got, log.String())
	}
}
