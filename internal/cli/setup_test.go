package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	wire "github.com/miekg/dns"

	"github.com/wegweiserzone/wegweiser/internal/api"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// host is a machine for weg setup to work on. Its service is a real server in a
// process of its own, started the way the unit starts one.
type host struct {
	*machine

	t    *testing.T
	opts *options // where weg login keeps things on this machine
	api  string   // where the API listens

	service *exec.Cmd
	ended   chan struct{}
	journal *syncBuffer
	enabled bool
	starts  int
}

var environment = regexp.MustCompile(`(?m)^Environment="(.*)"$`)

// newHost is a machine with the package on it: a configuration that names a
// port of the test's own, and a comment somebody would miss.
func newHost(t *testing.T) *host {
	t.Helper()
	dir := t.TempDir()
	h := &host{t: t, opts: &options{configDir: filepath.Join(dir, "home")}, api: freeAddr(t), journal: &syncBuffer{}}
	h.machine = &machine{
		root:      true,
		hostname:  "ns1",
		config:    filepath.Join(dir, "etc", "config.yaml"),
		dropIn:    filepath.Join(dir, "run", "weg-setup.conf"),
		systemctl: h.systemctl,
		journal:   func(context.Context, time.Time) string { return h.journal.String() },
		addresses: func(context.Context) []netip.Prefix {
			return []netip.Prefix{netip.MustParsePrefix("10.20.30.4/24")}
		},
		free: func(ctx context.Context, address string) error {
			if strings.HasSuffix(address, ":53") {
				return errors.New("address already in use")
			}
			return canAnswer(ctx, address)
		},
		login: func(_ context.Context, server, pin, token string) (string, error) {
			h.opts.stdin = strings.NewReader(token + "\n")
			_, _, err := runWith(t, h.opts, "login", "--token", "--server", server, "--fingerprint", pin)
			return "somebody", err
		},
	}
	h.write("api:\n  listen: \"" + h.api + "\" # ours\ndatabase:\n  path: \"" + filepath.Join(dir, "weg.db") + "\"\n")
	t.Cleanup(h.stop)
	return h
}

func (h *host) write(conf string) {
	h.t.Helper()
	if err := writePrivate(h.config, []byte(conf)); err != nil {
		h.t.Fatal(err)
	}
}

func (h *host) read() string {
	h.t.Helper()
	raw, err := os.ReadFile(h.config)
	if err != nil {
		h.t.Fatal(err)
	}
	return string(raw)
}

func (h *host) active() bool {
	if h.service == nil {
		return false
	}
	select {
	case <-h.ended:
		return false
	default:
		return true
	}
}

func (h *host) stop() {
	if h.active() {
		h.service.Process.Signal(syscall.SIGTERM) //nolint:errcheck // it may have ended by itself just now
		<-h.ended
	}
}

func (h *host) systemctl(_ context.Context, args ...string) (string, error) {
	switch args[0] {
	case "is-active":
		if !h.active() {
			return "inactive", errors.New("exit status 3")
		}
		return "active", nil
	case "show":
		if !h.active() {
			return "failed", nil
		}
		return "running", nil
	case "is-enabled":
		if !h.enabled {
			return "disabled", errors.New("exit status 1")
		}
		return "enabled", nil
	case "enable":
		h.enabled = true
	case "stop":
		h.stop()
	case "start", "restart":
		h.stop()
		self, err := os.Executable()
		if err != nil {
			return "", err
		}
		h.service = exec.Command(self, "serve", "--config", h.config)
		h.service.Stdout, h.service.Stderr = h.journal, h.journal
		h.service.Env = os.Environ()
		if added, rerr := os.ReadFile(h.dropIn); rerr == nil {
			for _, e := range environment.FindAllStringSubmatch(string(added), -1) {
				h.service.Env = append(h.service.Env, e[1])
			}
		}
		if err := h.service.Start(); err != nil {
			return "", err
		}
		h.starts++
		h.ended = make(chan struct{})
		go func(cmd *exec.Cmd, ended chan struct{}) {
			cmd.Wait() //nolint:errcheck // how it ended is in the journal
			close(ended)
		}(h.service, h.ended)
	}
	return "", nil
}

// person answers what weg setup asks: by what the question says, and with
// Enter where they have no answer for it.
type person struct {
	syncBuffer

	answers map[string]string
	in      *io.PipeWriter

	reading string // since the last answer
	answer  string
	tries   int
}

func (p *person) Write(b []byte) (int, error) {
	n, err := p.syncBuffer.Write(b)
	p.reading += string(b)
	if strings.HasSuffix(string(b), "): ") || strings.HasSuffix(string(b), staysHidden+": ") {
		// A prompt that comes back without its question was not answered well.
		p.tries++
		if strings.Contains(p.reading, "\n\n") {
			p.answer, p.tries = "", 1
			for says, a := range p.answers {
				if strings.Contains(p.reading, says) {
					p.answer = a
				}
			}
		}
		p.reading = ""
		answer, refused := p.answer, p.tries > 3
		go func() {
			if refused {
				p.in.Close() // the answer is refused, and will be again
			}
			io.WriteString(p.in, answer+"\n") //nolint:errcheck // nobody reads after the last question
		}()
	}
	return n, err
}

// setup runs weg setup on the machine.
func (h *host) setup(answers map[string]string) (done setupDone, said string, err error) {
	h.t.Helper()
	return h.setupUntil(h.t.Context(), answers)
}

// setupUntil is setup with somebody who may interrupt it.
func (h *host) setupUntil(ctx context.Context, answers map[string]string) (done setupDone, said string, err error) {
	h.t.Helper()
	pr, pw := io.Pipe()
	p := &person{answers: answers, in: pw}
	defer pr.Close()

	var out syncBuffer
	opts := &options{configDir: h.opts.configDir, stdin: pr, stdout: &out, stderr: p, machine: h.machine}
	root := newRootCommand(opts)
	root.SetArgs([]string{"setup", "--output", "json"})
	root.SetContext(ctx)
	root.SetErr(p)
	err = root.Execute()
	if raw := out.String(); raw != "" {
		if jerr := json.Unmarshal([]byte(raw), &done); jerr != nil {
			h.t.Fatalf("read the report: %v (%q)", jerr, raw)
		}
	}
	return done, p.String(), err
}

// weg runs a command as the person at this machine, with nothing but what weg
// setup left them.
func (h *host) weg(args ...string) string {
	h.t.Helper()
	out, stderr, err := runWith(h.t, h.opts, args...)
	if err != nil {
		h.t.Fatalf("weg %s: %v\n%s", strings.Join(args, " "), err, stderr)
	}
	return out
}

func wantInOrder(t *testing.T, in string, want ...string) {
	t.Helper()
	for _, w := range want {
		_, rest, found := strings.Cut(in, w)
		if !found {
			t.Errorf("%q is missing, or not where it belongs, in:\n%s", w, in)
			return
		}
		in = rest
	}
}

// The way from an installed package to an answering zone, and the second time
// round (docs/decisions/d69-a-server-is-set-up-by-answering.md).
func TestSetup(t *testing.T) {
	t.Parallel()
	h := newHost(t)
	at := freeAddr(t)

	done, said, err := h.setup(map[string]string{
		"answer DNS queries?":      at,
		"Which domain":             "example.com",
		"Do other DNS servers":     "10.20.30.5",
		"Does a resolver":          "10.20.30.6, 10.20.30.7",
		"This is what will happen": "y",
	})
	if err != nil {
		t.Fatalf("%v\n%s", err, said)
	}
	wantInOrder(t, said, "1  Alone", "2  First of a cluster", "3  Join a cluster", "(Enter for 1)",
		"another program already uses port 53", "(Enter for 10.20.30.4)", "(Enter for none)",
		"This is what will happen", "answers on "+at, "example.com, with ns1 at 10.20.30.4", "10.20.30.0/24",
		h.config+" (the old one: config.yaml.old)", "wegweiser starts now", "(Enter to stop here)")

	t.Run("what it reports", func(t *testing.T) {
		if done.Address != at || done.Server != "http://"+h.api || done.SignedIn != "somebody" ||
			!slices.Equal(done.Zones, []string{"30.20.10.in-addr.arpa.", "example.com."}) {
			t.Errorf("it reported %+v", done)
		}
		if !strings.HasPrefix(done.Token, api.TokenPrefix) || done.JoinCode != "" {
			t.Errorf("a server alone is reported with a token and no code, got %+v", done)
		}
	})
	t.Run("the server answers", func(t *testing.T) {
		if got := ask(t, at, "ns1.example.com.", zone.TypeA); len(got.Answer) != 1 || !strings.Contains(got.Answer[0].String(), "10.20.30.4") {
			t.Errorf("ns1.example.com. A = %v", got.Answer)
		}
		if got := ask(t, at, "4.30.20.10.in-addr.arpa.", zone.TypePTR); len(got.Answer) != 1 || !strings.Contains(got.Answer[0].String(), "ns1.example.com.") {
			t.Errorf("the reverse entry = %v", got.Answer)
		}
	})
	t.Run("weg needs neither a server nor a token", func(t *testing.T) {
		if out := h.weg("zone", "list"); !strings.Contains(out, "example.com.") {
			t.Errorf("zone list = %s", out)
		}
		out := h.weg("settings", "show")
		for _, a := range []string{"10.20.30.5", "10.20.30.6", "10.20.30.7"} {
			if !strings.Contains(out, a) {
				t.Errorf("%s is missing in:\n%s", a, out)
			}
		}
	})
	t.Run("the token is nowhere on the server", func(t *testing.T) {
		if j := h.journal.String(); strings.Contains(j, api.TokenPrefix) {
			t.Errorf("the journal has a token:\n%s", j)
		}
		if _, err := os.Stat(h.dropIn); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("what was added to the unit is still there: %v", err)
		}
	})
	t.Run("the file keeps what was in it", func(t *testing.T) {
		wantInOrder(t, h.read(), h.api, "# ours", "dns:", at)
		if old, err := os.ReadFile(h.config + ".old"); err != nil || strings.Contains(string(old), "dns:") {
			t.Errorf("the file as it was = %q, %v", old, err)
		}
		if !h.enabled {
			t.Error("the service does not start at boot")
		}
	})

	t.Run("again, with nothing to change", func(t *testing.T) {
		before, starts := h.read(), h.starts
		done, said, err := h.setup(nil)
		if err != nil {
			t.Fatalf("%v\n%s", err, said)
		}
		wantInOrder(t, said, "(Enter for "+at+")", "Zones may be copied by 10.20.30.5",
			"or none (Enter for 10.20.30.6, 10.20.30.7)", "Nothing to change")
		if h.read() != before || h.starts != starts || done.Token != "" {
			t.Errorf("something changed: %+v, %d starts, was %d", done, h.starts, starts)
		}
	})
	t.Run("a start that fails puts everything back", func(t *testing.T) {
		before := h.read()
		_, said, err := h.setup(map[string]string{"answer DNS queries?": "192.0.2.1", "This is what will happen": "y"})
		if err == nil || !strings.Contains(err.Error(), "did not start") || !strings.Contains(err.Error(), "192.0.2.1:53") {
			t.Errorf("err = %v\n%s", err, said)
		}
		if h.read() != before || !h.active() {
			t.Errorf("the service runs: %t, with\n%s", h.active(), h.read())
		}
		if out := h.weg("zone", "list"); !strings.Contains(out, "example.com.") {
			t.Errorf("zone list = %s", out)
		}
	})
	t.Run("behind a proxy", func(t *testing.T) {
		_, said, err := h.setup(map[string]string{"Who can open": "3", "This is what will happen": "y"})
		if err != nil {
			t.Fatalf("%v\n%s", err, said)
		}
		wantInOrder(t, h.weg("settings", "show"), "127.0.0.1")
		if _, said, err := h.setup(nil); err != nil || !strings.Contains(said, "Nothing to change") {
			t.Errorf("asked again: %v\n%s", err, said)
		}
	})
	t.Run("and without it again", func(t *testing.T) {
		_, said, err := h.setup(map[string]string{"Who can open": "1", "This is what will happen": "y"})
		if err != nil || !strings.Contains(said, "trusted: none (until now: 127.0.0.1)") {
			t.Fatalf("%v\n%s", err, said)
		}
		if out := h.weg("settings", "show"); strings.Contains(out, "127.0.0.1") {
			t.Errorf("the proxy is still trusted:\n%s", out)
		}
	})
}

// Two machines become a cluster with nothing passed between them but the code
// the first one ends with.
func TestSetupOfACluster(t *testing.T) {
	t.Parallel()
	a, b := newHost(t), newHost(t)
	b.hostname = "ns2"
	dnsA, dnsB := freeAddr(t), freeAddr(t)

	first, said, err := a.setup(map[string]string{
		"alone or in a cluster?": "2", "answer DNS queries?": dnsA, "do the other servers": freeAddr(t),
		"Which domain": "example.com", "This is what will happen": "y",
	})
	if err != nil {
		t.Fatalf("%v\n%s", err, said)
	}
	member, secret, _ := strings.Cut(first.JoinCode, "#")
	if strings.Contains(said, secret) {
		t.Errorf("the plan shows the cluster's secret:\n%s", said)
	}

	a.weg("settings", "set", "--proxies", "10.20.30.9")

	joins := map[string]string{
		"alone or in a cluster?": "join", "answer DNS queries?": dnsB, "do the other servers": freeAddr(t),
		"Which cluster": joinCode(member, clusterSecret),
		"Who can open":  "3", "administrator token of the cluster?": first.Token, "This is what will happen": "y",
	}
	if _, said, err = b.setup(joins); err == nil || strings.Contains(b.read(), "cluster:") || b.active() {
		t.Fatalf("with another cluster's secret: %v\n%s\n%s", err, said, b.read())
	}
	joins["Which cluster"] = first.JoinCode
	// Two machines can have one hostname, and the next time it gets another.
	joins["called in the cluster?"] = "ns1"
	if _, said, err = b.setup(joins); err == nil || !strings.Contains(err.Error(), "called ns1 is in the cluster") {
		t.Fatalf("under the first server's name: %v\n%s", err, said)
	}
	delete(joins, "called in the cluster?")
	second, said, err := b.setup(joins)
	if err != nil {
		t.Fatalf("%v\n%s", err, said)
	}
	if second.Token != "" || second.JoinCode != "" || strings.Contains(said, "Which domain") {
		t.Errorf("a server that joins was given %+v\n%s", second, said)
	}
	if got := ask(t, dnsB, "example.com.", zone.TypeSOA); got.Rcode != wire.RcodeSuccess || !got.Authoritative {
		t.Errorf("the second server answers %s for the first one's zone", wire.RcodeToString[got.Rcode])
	}
	wantInOrder(t, b.weg("cluster", "status"), "ns1", "ns2")
	// The proxy in front of this one, beside the one the cluster had. A member
	// learns a moment later that what it passed on to the leader is settled.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		out := b.weg("settings", "show")
		if strings.Contains(out, "10.20.30.9") && strings.Contains(out, "127.0.0.1") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("both proxies are wanted in the cluster's settings:\n%s", out)
		}
	}

	t.Run("a member hands out the code again", func(t *testing.T) {
		done, said, err := b.setup(map[string]string{"Is another server": "y"})
		if err != nil {
			t.Fatalf("%v\n%s", err, said)
		}
		if strings.Contains(said, "alone or in a cluster?") || !strings.HasSuffix(done.JoinCode, "#"+secret) || done.JoinCode == first.JoinCode {
			t.Errorf("the code of the second member is %q, want its own address and the cluster's secret\n%s", done.JoinCode, said)
		}
	})
	t.Run("a member leaves the cluster its proxies", func(t *testing.T) {
		_, said, err := b.setup(map[string]string{"Who can open": "1"})
		if err != nil || !strings.Contains(said, "still trusts") || !strings.Contains(said, "Nothing to change") {
			t.Errorf("%v\n%s", err, said)
		}
	})
}

// A start that failed has given no token away, so the next one still can.
func TestSetupAfterAStartThatFailed(t *testing.T) {
	t.Parallel()
	for name, fails := range map[string]func(*testing.T, *host) (free func()){
		// Which is how a start by hand goes beside systemd-resolved.
		"on the port for DNS": func(t *testing.T, h *host) func() {
			t.Helper()
			if _, err := h.systemctl(t.Context(), "start"); err != nil {
				t.Fatal(err)
			}
			<-h.ended
			return func() {}
		},
		"on a port taken since it was tried": func(t *testing.T, h *host) func() {
			t.Helper()
			held, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			h.free = func(context.Context, string) error { return nil }
			_, said, err := h.setup(map[string]string{"answer DNS queries?": held.Addr().String(), "This is what will happen": "y"})
			if err == nil || !strings.Contains(err.Error(), "did not start") || h.starts != 1 {
				t.Errorf("%d starts, err = %v\n%s", h.starts, err, said)
			}
			return func() { held.Close() }
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHost(t)
			fails(t, h)()
			done, said, err := h.setup(map[string]string{"answer DNS queries?": freeAddr(t), "Which domain": "example.com", "This is what will happen": "y"})
			if err != nil || done.Token == "" || len(done.Zones) != 2 {
				t.Errorf("it reported %+v, %v\n%s", done, err, said)
			}
		})
	}
}

// The server took its first token, and the run that made it ended before anybody
// saw it. The next one has it.
func TestSetupCutOffAfterTheServerTookTheToken(t *testing.T) {
	t.Parallel()
	first := func(h *host) string {
		raw, err := os.ReadFile(filepath.Join(filepath.Dir(h.config), "first-token"))
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(raw))
	}
	goesOn := func(t *testing.T, h *host, token string, answers map[string]string) string {
		t.Helper()
		if !strings.HasPrefix(token, api.TokenPrefix) {
			t.Fatalf("the token that was kept is %q", token)
		}
		done, said, err := h.setup(answers)
		if err != nil || done.Token != token || done.SignedIn == "" || !h.enabled {
			t.Errorf("starts at boot: %t, it reported %+v, %v\n%s", h.enabled, done, err, said)
		}
		if left := first(h); left != "" {
			t.Errorf("the token is still in its file: %q", left)
		}
		if out := h.weg("zone", "list"); !strings.Contains(out, "example.com.") {
			t.Errorf("zone list = %s", out)
		}
		return said
	}

	t.Run("by an interrupt", func(t *testing.T) {
		t.Parallel()
		h := newHost(t)
		before := h.read()
		ctx, interrupt := context.WithCancel(t.Context())
		defer interrupt()
		h.machine.systemctl = func(ctx context.Context, args ...string) (string, error) {
			if args[0] == "show" {
				// Not before the server answers, and before setup asks it: a look that
				// came too early would let setup go through.
				for up := time.Now().Add(15 * time.Second); time.Now().Before(up); time.Sleep(20 * time.Millisecond) {
					if _, _, err := runWith(t, &options{}, "zone", "list", "--server", h.api, "--token", first(h)); err == nil {
						break
					}
				}
				interrupt()
			}
			return h.systemctl(ctx, args...)
		}
		answers := map[string]string{"answer DNS queries?": freeAddr(t), "Which domain": "example.com", "This is what will happen": "y"}
		_, said, err := h.setupUntil(ctx, answers)
		if !errors.Is(err, context.Canceled) || h.active() || h.enabled || h.read() != before {
			t.Fatalf("the service runs: %t, err = %v, with\n%s\n%s", h.active(), err, h.read(), said)
		}
		token := first(h)
		if !strings.Contains(said, "first-token") || strings.Contains(said, token) {
			t.Errorf("it says where the token is, and not the token:\n%s", said)
		}
		goesOn(t, h, token, answers)
	})
	t.Run("without any warning", func(t *testing.T) {
		t.Parallel()
		h := newHost(t)
		token, _, err := api.MintToken(api.BootstrapName, []api.Scope{api.ScopeAdmin}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		h.write(h.read() + "dns:\n  listen: \"" + freeAddr(t) + "\"\n")
		err = errors.Join(
			writePrivate(filepath.Join(filepath.Dir(h.config), "first-token"), []byte(token+"\n")),
			writePrivate(h.dropIn, []byte("Environment=\""+firstTokenEnv+"="+api.HashToken(token).String()+"\"\n")))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.systemctl(t.Context(), "start"); err != nil {
			t.Fatal(err)
		}
		awaitStderr(t, h.journal, "weg is answering")
		if said := goesOn(t, h, token, map[string]string{"Which domain": "example.com", "This is what will happen": "y"}); !strings.Contains(said, "At boot") {
			t.Errorf("the plan does not say that it starts at boot from now on:\n%s", said)
		}
	})
}

// The networks first and the domain another day, and a network named twice.
func TestSetupLeavesAZoneThatIsThere(t *testing.T) {
	t.Parallel()
	h := newHost(t)
	done, said, err := h.setup(map[string]string{
		"answer DNS queries?": freeAddr(t), "reverse lookups?": "10.20.30.0/24, 10.20.30.4/24, 10.9.0.0/16",
		"This is what will happen": "y",
	})
	if err != nil || !slices.Equal(done.Zones, []string{"30.20.10.in-addr.arpa.", "9.10.in-addr.arpa."}) {
		t.Fatalf("it created %v, %v\n%s", done.Zones, err, said)
	}

	done, said, err = h.setup(map[string]string{"Which domain": "example.com", "This is what will happen": "y"})
	if err != nil || !slices.Equal(done.Zones, []string{"example.com."}) {
		t.Fatalf("it created %v, %v\n%s", done.Zones, err, said)
	}
	wantInOrder(t, said, "reverse lookups?", "Networks such as 192.0.2.0/24 (Enter for none)")
}

// Another Wegweiser answers just like the one that was started, and would be
// given the zones.
func TestSetupBesideAnotherServer(t *testing.T) {
	t.Parallel()
	h, other := newHost(t), newServer(t)
	h.write("api:\n  listen: \"" + strings.TrimPrefix(other.addr, "http://") + "\"\n")
	before := h.read()
	_, said, err := h.setup(map[string]string{
		"answer DNS queries?": freeAddr(t), "Which domain": "example.com", "This is what will happen": "y",
	})
	if err == nil || !strings.Contains(err.Error(), "ss -lntp") || strings.Contains(said, "Which domain") {
		t.Errorf("err = %v\n%s", err, said)
	}
	if h.read() != before || h.starts != 0 {
		t.Errorf("%d starts, with\n%s", h.starts, h.read())
	}
}

// Where the file is kept elsewhere, and who may read it, is somebody's choice.
func TestSetupKeepsTheLinkAndTheMode(t *testing.T) {
	t.Parallel()
	h := newHost(t)
	managed := filepath.Join(t.TempDir(), "managed.yaml")
	if err := errors.Join(os.Rename(h.config, managed), os.Chmod(managed, 0o644), os.Symlink(managed, h.config)); err != nil {
		t.Fatal(err)
	}
	as := func(when string) {
		t.Helper()
		link, lerr := os.Readlink(h.config)
		info, serr := os.Stat(managed)
		if lerr != nil || serr != nil || link != managed || info.Mode().Perm() != 0o644 {
			t.Errorf("%s the file is at %q (%v), and %v (%v)", when, link, lerr, info, serr)
		}
	}

	_, said, err := h.setup(map[string]string{
		"alone or in a cluster?": "2", "answer DNS queries?": freeAddr(t), "do the other servers": freeAddr(t),
		"This is what will happen": "y",
	})
	if err != nil || !strings.Contains(h.read(), "secret:") {
		t.Fatalf("%v\n%s\n%s", err, said, h.read())
	}
	wantInOrder(t, said, "This is what will happen", "every user of this machine can read it")
	as("after a change")

	if _, said, err = h.setup(map[string]string{"answer DNS queries?": "192.0.2.1", "This is what will happen": "y"}); err == nil {
		t.Fatalf("it started on an address this machine has not\n%s", said)
	}
	as("after a start that failed")
}

// A server that ran before has its token already, and it is not weg setup's to
// make another.
func TestSetupOfAServerThatRanBefore(t *testing.T) {
	t.Parallel()
	h := newHost(t)
	at := freeAddr(t)
	h.write(h.read() + "dns:\n  listen: \"" + at + "\"\n")
	if _, err := h.systemctl(t.Context(), "start"); err != nil {
		t.Fatal(err)
	}
	token := bootstrapToken(t, awaitStderr(t, h.journal, api.TokenPrefix))
	h.stop()

	done, said, err := h.setup(map[string]string{
		tokenOfThis: token, "Which domain": "example.com", "This is what will happen": "y",
	})
	if err != nil {
		t.Fatalf("%v\n%s", err, said)
	}
	if done.Token != "" || !strings.Contains(said, "has its tokens already") {
		t.Errorf("it reported %+v\n%s", done, said)
	}
	if out := h.weg("zone", "list"); !strings.Contains(out, "example.com.") {
		t.Errorf("zone list = %s", out)
	}
}

// Nothing is changed without somebody agreeing to it, or where there is nothing
// to set up.
func TestSetupRefuses(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change  func(*host)
		answers map[string]string
		want    string
	}{
		"without a yes": {func(*host) {}, nil, errCancelled.Error()},
		"without root":  {func(h *host) { h.root = false }, nil, "sudo weg setup"},
		"without the package": {func(h *host) {
			h.machine.systemctl = func(context.Context, ...string) (string, error) { return "", errors.New("no such unit") }
		}, nil, "weg login --token"},
		"a member that is stopped": {func(h *host) {
			h.write("cluster:\n  advertise: 192.0.2.1:8054\n  secret: MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=\n")
		}, nil, "is not running"},
		"a file it cannot read": {func(h *host) { h.write("dns:\n  lsten: :53\n") }, nil, "lsten"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHost(t)
			tc.change(h)
			before := h.read()
			answers := map[string]string{"answer DNS queries?": freeAddr(t)}
			_, said, err := h.setup(answers)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q in it\n%s", err, tc.want, said)
			}
			if h.read() != before || h.starts != 0 {
				t.Errorf("%d starts, with\n%s", h.starts, h.read())
			}
		})
	}
}

// Somebody whose account is in a directory is not in /etc/passwd.
func TestAnAccountOfADirectory(t *testing.T) {
	dir := t.TempDir()
	getent := "#!/bin/sh\n[ \"$*\" = \"passwd -- ada\" ] && echo 'ada:*:10001:10002:Ada:/home/ad/ada:/bin/bash'\n"
	if err := os.WriteFile(filepath.Join(dir, "getent"), []byte(getent), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	if u := account(t.Context(), "ada"); u == nil || u.Username != "ada" || u.Uid != "10001" || u.Gid != "10002" || u.HomeDir != "/home/ad/ada" {
		t.Errorf("ada is %+v", u)
	}
	if u := account(t.Context(), "bob"); u != nil {
		t.Errorf("nobody knows bob, who is %+v", u)
	}
}

func TestParseJoinCode(t *testing.T) {
	t.Parallel()
	code := joinCode("[2001:db8::1]:8054", clusterSecret)
	addr, secret, err := parseJoinCode(" " + code + "\n")
	if err != nil || addr != "[2001:db8::1]:8054" || joinCode(addr, clusterSecret) != addr+"#"+secret {
		t.Errorf("%q came apart as %q, %q, %v", code, addr, secret, err)
	}
	for _, bad := range []string{"", "192.0.2.1:8054", "192.0.2.1#" + secret, code[:len(code)-9], "192.0.2.1:8054#c2hvcnQ="} {
		if _, _, err := parseJoinCode(bad); err == nil || (len(bad) > 20 && strings.Contains(err.Error(), bad[20:])) {
			t.Errorf("%q: err = %v", bad, err)
		}
	}
}

func TestSuggestedNetwork(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"192.168.7.20/24":   "192.168.7.0/24",
		"10.20.30.4/22":     "10.20.0.0/16",
		"10.20.30.4/27":     "10.20.30.0/24",
		"10.0.0.2/32":       "10.0.0.0/24",
		"fd12:3456::7/64":   "fd12:3456::/64",
		"fd12:3456::7/61":   "fd12:3456::/60",
		"203.0.113.9/24":    "",
		"2001:db8:1::53/64": "",
	} {
		got, ok := suggestedNetwork(netip.MustParsePrefix(in))
		if ok != (want != "") || (ok && got.String() != want) {
			t.Errorf("%s suggests %s, %t, want %q", in, got, ok, want)
		}
	}
}

// What is shown for an address means the same when it is typed.
func TestShownListen(t *testing.T) {
	t.Parallel()
	for listen, want := range map[string]string{
		":53": "all", "192.0.2.1:53": "192.0.2.1", "192.0.2.1:5353": "192.0.2.1:5353", ":5353": ":5353",
		"[2001:db8::1]:53": "2001:db8::1", "localhost:53": "localhost:53",
	} {
		got := shownListen(listen)
		if back, err := listenAt(got); got != want || back != listen || err != nil {
			t.Errorf("%q is shown as %q and read as %q, %v, want %q", listen, got, back, err, want)
		}
	}
}

// The others would look for this server and find themselves.
func TestSetupWantsAnAddressOfThisServer(t *testing.T) {
	t.Parallel()
	for _, at := range []string{":8054", "0.0.0.0", "::", "127.0.0.1", "[::1]:8054"} {
		_, said, err := newHost(t).setup(map[string]string{
			"alone or in a cluster?": "2", "answer DNS queries?": freeAddr(t), "do the other servers": at,
		})
		if err == nil || !strings.Contains(said, "finds itself") {
			t.Errorf("%s: %v\n%s", at, err, said)
		}
	}
}

func TestWithPort(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		":53": ":53", "192.0.2.1": "192.0.2.1:53", "192.0.2.1:5353": "192.0.2.1:5353",
		"2001:db8::1": "[2001:db8::1]:53", "[2001:db8::1]": "[2001:db8::1]:53", "[2001:db8::1]:54": "[2001:db8::1]:54",
		"": "", "ns1": "", "192.0.2.1:": "",
	} {
		if got, err := withPort(in, "53"); got != want || (err == nil) != (want != "") {
			t.Errorf("%q = %q, %v, want %q", in, got, err, want)
		}
	}
}
