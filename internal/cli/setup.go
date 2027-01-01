package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/wegweiserzone/wegweiser/internal/api"
	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/apply"
	"github.com/wegweiserzone/wegweiser/internal/cli/output"
	"github.com/wegweiserzone/wegweiser/internal/cluster"
	"github.com/wegweiserzone/wegweiser/internal/config"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// How a server can stand, in the words weg setup offers it in.
const (
	standsAlone = "Alone"
	standsFirst = "First of a cluster"
	standsJoins = "Join a cluster"
)

// Who opens the web interface, in the words weg setup offers it in.
const (
	openHere    = "Only this machine"
	openNetwork = "The whole network"
	openProxy   = "Through a reverse proxy"
)

// packagedDatabase is where the unit lets the service keep its database.
const packagedDatabase = "/var/lib/wegweiser/wegweiser.db"

// setupDone is what weg setup reports.
type setupDone struct {
	Address string `json:"address"`
	Server  string `json:"server"`
	// Fingerprint is the key of a certificate no root vouches for.
	Fingerprint string   `json:"fingerprint,omitempty"`
	Zones       []string `json:"zones,omitempty"`
	SignedIn    string   `json:"signedIn,omitempty"`
	// Token is the administrator token of a first start, shown this once.
	Token string `json:"token,omitempty"`
	// JoinCode is what another server joins the cluster with. It holds the
	// cluster's secret.
	JoinCode string `json:"joinCode,omitempty"`
}

func newSetupCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "setup",
		Short: "Set up the server on this machine by answering questions",
		Long: "Ask what only you can know, then write the configuration, start the\n" +
			"service, sign weg in to it, and create the first zones.\n\n" +
			"It is for a server installed from a package, needs root, and says what it\n" +
			"is about to change before it changes anything. Run again, it starts from\n" +
			"what is set now. A start that fails puts the old configuration back.\n\n" +
			"The first server of a cluster ends with a code; the others are set up\n" +
			"with weg setup too, and are given that code.\n\n" +
			"More at https://wegweiser.zone/docs/getting-started/",
		Args:    usageArgs(cobra.NoArgs),
		Example: "  sudo weg setup",

		RunE: func(c *cobra.Command, _ []string) error {
			m := opts.machine
			if m == nil {
				m = thisMachine(c.Context())
			}
			return runSetup(c.Context(), opts, m)
		},
	}
}

// setup is one run of weg setup: what it found, and what it was told.
type setup struct {
	opts *options
	m    *machine
	in   *prompter
	p    *output.Printer

	// What there is.
	raw       []byte // the configuration file, nil without one
	cfg       *config.Config
	running   bool
	manual    bool // it runs, and will not at the next boot
	member    bool
	addresses []netip.Prefix
	// have and forward are what the server says of itself: nil and false where
	// it is not running or nobody signed in to it.
	have    *gen.Settings
	forward bool

	// Where the API is reached, and as whom.
	server, pin string
	cred        *heldSession
	// unseen is the first administrator token while nobody was shown it.
	unseen string

	// What was answered.
	stands   string
	proxied  bool
	set      []config.Setting
	joinAddr string
	zone     string
	nsAddrs  []string
	networks []string
	settings gen.UpdateSettingsJSONRequestBody
}

func runSetup(ctx context.Context, opts *options, m *machine) error {
	if !m.root {
		return usageError{errors.New("weg setup writes the configuration and starts the service, which takes root: sudo weg setup")}
	}
	if _, err := m.systemctl(ctx, "cat", serviceUnit); err != nil {
		return fmt.Errorf("there is no %s here, and that is what weg setup sets up. The package installs it: "+
			"https://wegweiser.zone/docs/deployment/. For a server in a container, or started by hand, "+
			"weg login --token signs weg in to it", serviceUnit)
	}
	s := &setup{opts: opts, m: m, in: newPrompter(opts), p: opts.Printer()}

	s.say("This sets up Wegweiser on this machine. It asks a few questions and then\n" +
		"shows what it is going to do. Nothing changes before you agree to that, and\n" +
		"Ctrl+C stops it at any time.")
	if err := s.look(ctx); err != nil {
		return err
	}
	if err := s.askAll(ctx); err != nil {
		return err
	}
	return s.carryOut(ctx)
}

// say tells the person something. What the command produced goes to standard
// output, and that is the report at the end.
func (s *setup) say(format string, args ...any) { fmt.Fprintf(s.opts.stderr, format+"\n", args...) }

// question says what is asked next, and what it takes to answer it. The prompt
// itself comes from ask, choose or yes, and says what Enter does.
func (s *setup) question(title, about string) {
	s.say("\n%s\n%s\n", s.p.Paint(output.ColorBold, title), about)
}

// wrong is what keeps an answer from being taken.
func (s *setup) wrong(format string, args ...any) {
	s.say("  %s", s.p.Paint(output.ColorYellow, fmt.Sprintf(format, args...)))
}

// ask prompts until check accepts the answer. Enter takes def.
func (s *setup) ask(ctx context.Context, prompt, def string, check func(string) error) (string, error) {
	if def != "" {
		prompt += " (Enter for " + def + ")"
	}
	for {
		answer, err := s.in.line(ctx, prompt+": ")
		if err != nil {
			return "", err
		}
		if answer = strings.TrimSpace(answer); answer == "" {
			answer = def
		}
		if cerr := check(answer); cerr != nil {
			s.wrong("%v", cerr)
			continue
		}
		return answer, nil
	}
}

// askOr is ask for something that may be left out, which none does.
func (s *setup) askOr(ctx context.Context, prompt, def string, check func(string) error) (string, error) {
	const none = "none"
	if def == "" {
		def = none
	} else {
		prompt += ", or " + none
	}
	left := func(answer string) string {
		if strings.EqualFold(answer, none) {
			return ""
		}
		return answer
	}
	got, err := s.ask(ctx, prompt, def, func(answer string) error { return check(left(answer)) })
	return left(got), err
}

// choice is one of the answers choose offers.
type choice struct{ title, about string }

// choose lists the answers there are and asks for the number of one. The
// beginning of its title does as well.
func (s *setup) choose(ctx context.Context, def string, choices ...choice) (string, error) {
	width, first := 0, ""
	for i, c := range choices {
		width = max(width, len(c.title))
		if c.title == def {
			first = strconv.Itoa(i + 1)
		}
	}
	for i, c := range choices {
		s.say("  %d  %s%s  %s", i+1, s.p.Paint(output.ColorBold, c.title), strings.Repeat(" ", width-len(c.title)), c.about)
	}
	s.say("")
	pick := func(answer string) string {
		for i, c := range choices {
			if answer != "" && (answer == strconv.Itoa(i+1) || strings.HasPrefix(strings.ToLower(c.title), strings.ToLower(answer))) {
				return c.title
			}
		}
		return ""
	}
	prompt := fmt.Sprintf("Type a number from 1 to %d", len(choices))
	got, err := s.ask(ctx, prompt, first, func(answer string) error {
		if pick(answer) == "" {
			return fmt.Errorf("%q is none of the choices above", answer)
		}
		return nil
	})
	return pick(got), err
}

// yes takes y for a yes and everything else for a no.
func (s *setup) yes(ctx context.Context, does, enter string) (bool, error) {
	answer, err := s.in.line(ctx, "Type y to "+does+" (Enter to "+enter+"): ")
	if err != nil {
		return false, err
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes", nil
}

// look finds out what is set up already.
func (s *setup) look(ctx context.Context) error {
	raw, err := os.ReadFile(s.m.config)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read the configuration: %w", err)
	}
	s.raw = raw
	// Without a file the unit does not start, so there is one to write even
	// where every answer is the default.
	if s.cfg, err = parseConfig(raw); err != nil {
		return fmt.Errorf("%s: %w", s.m.config, err)
	}
	if s.cfg.Database.Source == config.FromDefault {
		// The default is a relative path, and the service has no directory of
		// its own to put it in.
		s.set = append(s.set, config.Setting{Path: "database.path", Value: packagedDatabase})
	}
	s.addresses = s.m.addresses(ctx)
	if kept, kerr := os.ReadFile(s.tokenFile()); kerr == nil {
		s.unseen = strings.TrimSpace(string(kept))
	}

	state, _ := s.m.systemctl(ctx, "is-active", serviceUnit) //nolint:errcheck // a unit that is not active is a failure to systemctl
	s.running = state == "active"
	boot, _ := s.m.systemctl(ctx, "is-enabled", serviceUnit) //nolint:errcheck // and so is one that is disabled
	s.manual = s.running && boot == "disabled"
	if !s.running {
		if s.cfg.Cluster != nil {
			return fmt.Errorf("%s has a cluster section and %s is not running, so there is no telling whether this server "+
				"is a member. Start it with systemctl start wegweiser and run weg setup again, or take the section out",
				s.m.config, serviceUnit)
		}
		return nil
	}

	if err := s.reachAt(ctx, s.cfg.APIListen.Value); err != nil {
		return fmt.Errorf("%s is running and does not answer at %s: %w", serviceUnit, s.server, err)
	}
	s.say("\nWegweiser already runs here. Press Enter wherever it should stay as it is.")
	if err := s.signIn(ctx, tokenOfThis, "weg setup needs it to read and change zones and settings. Without it, only\n"+
		"the configuration file can be changed."); err != nil || s.cred == nil {
		return err
	}
	return s.readServer(ctx)
}

// parseConfig reads a configuration that need not be in its place yet.
func parseConfig(raw []byte) (*config.Config, error) {
	f, err := os.CreateTemp("", "weg-setup-*.yaml")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	_, werr := f.Write(raw)
	if jerr := errors.Join(werr, f.Close()); jerr != nil {
		return nil, jerr
	}
	cfg, err := config.Load(f.Name(), config.Flags{})
	if err != nil {
		return nil, errors.New(strings.TrimPrefix(err.Error(), f.Name()+": "))
	}
	return cfg, nil
}

// reachAt works out where an API listening on the address is reached from this
// machine, and which key to expect there. The connection does not leave the
// machine, so the key it finds is the server's own.
func (s *setup) reachAt(ctx context.Context, listen string) error {
	s.server, s.pin = apiURLFor(listen), ""
	if !strings.HasPrefix(s.server, "https://") {
		return nil
	}
	fp, verified, err := probe(ctx, s.server, nil)
	if err == nil && !verified {
		s.pin = fp
	}
	return err
}

// client talks to the server with whatever signed in to it.
func (s *setup) client() (*gen.ClientWithResponses, error) {
	f := clientFlags{server: s.server, fingerprint: s.pin, opts: s.opts}
	rt, err := f.transport(s.server)
	if err != nil {
		return nil, err
	}
	return gen.NewClientWithResponses(s.server+basePath,
		gen.WithHTTPClient(advising{httpClient(rt, clientTimeout), s.server, "journalctl -u wegweiser says what it is doing."}),
		gen.WithRequestEditorFn(func(_ context.Context, r *http.Request) error {
			if s.cred != nil {
				s.cred.attach(r)
			}
			return nil
		}))
}

// signedIn reports whether cred signs in as an administrator, and keeps it if
// it does.
func (s *setup) signedIn(ctx context.Context, cred *heldSession) (bool, error) {
	s.cred = cred
	client, err := s.client()
	if err != nil {
		return false, err
	}
	resp, err := client.GetSessionWithResponse(ctx)
	if err != nil {
		return false, err
	}
	if resp.JSON200 != nil && slices.Contains(resp.JSON200.Scopes, gen.ScopeAdmin) {
		return true, nil
	}
	s.cred = nil
	return false, nil
}

const tokenOfThis = "What is the administrator token of this server?"

// signIn uses the first token if nobody has seen it, then what weg login kept,
// or asks for a token. Without one, what goes through the API is left out.
func (s *setup) signIn(ctx context.Context, title, about string) error {
	if s.unseen != "" {
		if ok, err := s.signedIn(ctx, &heldSession{Token: s.unseen}); ok || err != nil {
			return err
		}
	}
	for _, whose := range []*options{s.m.kept(s.opts), s.opts} {
		if held, err := whose.sessionAt(s.server, time.Now()); err == nil {
			if ok, serr := s.signedIn(ctx, held); ok || serr != nil {
				return serr
			}
		}
	}
	s.question(title, about)
	for {
		token, err := s.in.secret(ctx, "Administrator token, "+staysHidden+" (Enter for none): ")
		if err != nil || strings.TrimSpace(token) == "" {
			return err
		}
		ok, err := s.signedIn(ctx, &heldSession{Token: strings.TrimSpace(token)})
		if ok || err != nil {
			return err
		}
		s.wrong("the server does not know that token as an administrator's")
	}
}

// staysHidden is said where nothing shows while somebody types or pastes, which
// otherwise looks as if nothing had arrived.
const staysHidden = "which stays hidden as you paste it"

// readServer asks a running server what weg setup would otherwise ask for.
func (s *setup) readServer(ctx context.Context) error {
	client, err := s.client()
	if err != nil {
		return err
	}
	if s.have, err = readSettings(ctx, client); err != nil {
		return err
	}

	kind := gen.ZoneKindForward
	zones, err := allZones(ctx, client, gen.ListZonesParams{Kind: &kind}, 1)
	if err != nil {
		return err
	}
	s.forward = len(zones) > 0

	if s.cfg.Cluster != nil {
		st, err := client.GetClusterWithResponse(ctx)
		if err != nil {
			return err
		}
		if st.JSON200 == nil {
			return apiError(st.StatusCode(), st.Body)
		}
		s.member = st.JSON200.Replicating || st.JSON200.Removed
	}
	return nil
}

func readSettings(ctx context.Context, client *gen.ClientWithResponses) (*gen.Settings, error) {
	resp, err := client.GetSettingsWithResponse(ctx)
	if err != nil {
		return nil, err
	}
	have := resp.JSON200
	if have == nil {
		return nil, apiError(resp.StatusCode(), resp.Body)
	}
	for _, list := range [][]string{have.Proxies, have.Resolvers, have.TransferAllow} {
		for i, a := range list {
			// The way it was typed, a single address without its length.
			if p, perr := netip.ParsePrefix(a); perr == nil && p.IsSingleIP() {
				list[i] = p.Addr().String()
			}
		}
	}
	return have, nil
}

func (s *setup) askAll(ctx context.Context) error {
	steps := []func(context.Context) error{
		s.askStanding, s.askCluster, s.askDNS, s.askInterface, s.checkInterface, s.askZones, s.askNeighbours,
	}
	for _, step := range steps {
		if err := step(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (s *setup) askStanding(ctx context.Context) error {
	if s.member || (s.running && s.cfg.Cluster != nil && s.cred == nil) {
		return nil
	}
	def := standsAlone
	if s.cfg.Cluster != nil {
		def = standsFirst
	}
	for {
		s.question("Does this server run alone or in a cluster?",
			"A cluster is several servers that hold the same zones. If one of them fails,\n"+
				"the others still answer.")
		got, err := s.choose(ctx, def,
			choice{standsAlone, "One server. It can start a cluster later."},
			choice{standsFirst, "The other servers join this one afterwards."},
			choice{standsJoins, "The cluster runs already, and you have its code."})
		if err != nil {
			return err
		}
		if got == standsJoins && s.running {
			s.wrong("This server has data of its own already, and only an empty one can join: the\n"+
				"  cluster's data replaces what is here. To give it up, stop the service, move\n"+
				"  %s and the files beside it away, and run\n"+
				"  weg setup again.", s.cfg.Database.Value)
			continue
		}
		if got == standsFirst && s.running && s.cred == nil {
			s.wrong("Starting a cluster takes the administrator token. Ctrl+C, then run weg setup again.")
			continue
		}
		s.stands = got
		return nil
	}
}

func (s *setup) askDNS(ctx context.Context) error {
	def, more := s.cfg.DNSListen.Value, "Type "+allAddresses+" for every address this machine has."
	if !s.running {
		if err := s.m.free(ctx, def); err != nil {
			more = s.whyNot(ctx, def)
			def = ""
			if len(s.addresses) > 0 {
				def = net.JoinHostPort(s.addresses[0].Addr().String(), "53")
			}
		}
	}
	s.question("At which address does this server answer DNS queries?", "Clients send their queries there. "+more)
	got, err := s.ask(ctx, "Address", shownListen(def), func(answer string) error {
		at, err := listenAt(answer)
		if err != nil || s.running {
			return err
		}
		if err := s.m.free(ctx, at); err != nil {
			return fmt.Errorf("that address cannot be used: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	at, err := listenAt(got)
	if err == nil {
		s.change("dns.listen", at, s.cfg.DNSListen.Value)
	}
	return err
}

// allAddresses is how weg setup calls what the file writes as :53.
const allAddresses = "all"

// shownListen is an address to answer DNS on without what goes without saying.
func shownListen(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil || port != "53" {
		return listen
	}
	if host == "" {
		return allAddresses
	}
	if _, err := netip.ParseAddr(host); err != nil {
		return listen
	}
	return host
}

// listenAt is what an answer means in the file.
func listenAt(answer string) (string, error) {
	if strings.EqualFold(answer, allAddresses) {
		return ":53", nil
	}
	return withPort(answer, "53")
}

// whyNot says why the address the file has cannot be had.
func (s *setup) whyNot(ctx context.Context, wanted string) string {
	if at := shownListen(wanted); at != allAddresses {
		return at + " from the configuration\ncannot be used here."
	}
	// Its stub listens on that one loopback address and leaves the others alone.
	if s.m.free(ctx, "127.0.0.53:53") == nil || s.m.free(ctx, "127.0.0.2:53") != nil {
		return "It can be one address only, because\n" +
			"another program already uses port 53 here. This shows which one:\n\n" +
			"  ss -lntup 'sport = :53'"
	}
	why := "It can be one address only, because\n" +
		"systemd-resolved already uses port 53 on 127.0.0.53."
	if len(s.addresses) > 1 {
		why += " To answer on IPv4 and\n" +
			"IPv6, stop here and set DNSStubListener=no in /etc/systemd/resolved.conf first."
	}
	return why
}

// withPort is an address and port out of an answer that may leave the port
// out.
func withPort(answer, port string) (string, error) {
	if host, p, err := net.SplitHostPort(answer); err == nil && p != "" {
		return net.JoinHostPort(host, p), nil
	}
	if a, err := netip.ParseAddr(strings.Trim(answer, "[]")); err == nil {
		return net.JoinHostPort(a.String(), port), nil
	}
	return "", fmt.Errorf("%q is not an address such as 192.0.2.1:%s", answer, port)
}

// change notes a setting for the file, unless it is what the file has.
func (s *setup) change(path, value, was string) {
	if value != was {
		s.set = append(s.set, config.Setting{Path: path, Value: value})
	}
}

// askCluster asks for what a member needs in its file.
func (s *setup) askCluster(ctx context.Context) error {
	if (s.stands != standsFirst && s.stands != standsJoins) || s.cfg.Cluster != nil {
		return nil
	}
	secret := ""
	if s.stands == standsFirst {
		raw := make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			return err
		}
		secret = base64.StdEncoding.EncodeToString(raw)
	} else {
		s.question("Which cluster does it join?",
			"On the first server, weg setup ended with a code that begins with an address,\n"+
				"such as 192.0.2.1:8054#. Running sudo weg setup there again shows it once\n"+
				"more.")
		for secret == "" {
			code, err := s.in.secret(ctx, "The code, "+staysHidden+": ")
			if err != nil {
				return err
			}
			if s.joinAddr, secret, err = parseJoinCode(code); err == nil {
				err = reachable(ctx, s.joinAddr)
			}
			if err != nil {
				s.wrong("%v", err)
				secret = ""
			}
		}
		s.say("  %s", s.p.Paint(output.ColorGreen, "The cluster answers at "+s.joinAddr+"."))
	}

	def := ""
	if len(s.addresses) > 0 {
		def = s.addresses[0].Addr().String()
	}
	_, port, err := net.SplitHostPort(config.Defaults.ClusterListen)
	if err != nil {
		return err
	}
	s.question("At which address do the other servers of the cluster reach this one?",
		"They talk to each other on port "+port+", so a firewall has to let that port\n"+
			"through between them.")
	at, err := s.ask(ctx, "Address", def, func(answer string) error {
		full, aerr := withPort(answer, port)
		if aerr != nil {
			return aerr
		}
		// On one machine two servers need a port each, so with the usual one
		// this names every other server too.
		host, p, aerr := net.SplitHostPort(full)
		if aerr != nil {
			return aerr
		}
		if ip := net.ParseIP(host); host == "" || ip.IsUnspecified() || (isLoopback(host) && p == port) {
			return fmt.Errorf("another server that looks for %s finds itself; enter this one's own address", full)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if at, err = withPort(at, port); err != nil {
		return err
	}
	s.question("What is this server called in the cluster?",
		"Each server has a name of its own. It cannot be changed later.")
	name, err := s.ask(ctx, "Name", s.m.hostname, func(answer string) error {
		switch {
		case answer == "" || strings.ContainsAny(answer, " \t\"'"):
			return errors.New("it needs a name, without spaces")
		case cluster.IsWitness(answer):
			return fmt.Errorf("names beginning %q are for witnesses", cluster.WitnessPrefix)
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.set = append(s.set,
		config.Setting{Path: "cluster.id", Value: name},
		config.Setting{Path: "cluster.advertise", Value: at},
		config.Setting{Path: "cluster.secret", Value: secret})
	// Whoever names another port means it to be listened on as well.
	if _, given, perr := net.SplitHostPort(at); perr == nil && given != port {
		s.set = append(s.set, config.Setting{Path: "cluster.listen", Value: ":" + given})
	}
	return nil
}

// joinCode is what another server joins with: a member's cluster port and the
// cluster's secret.
func joinCode(advertise string, secret []byte) string {
	return advertise + "#" + base64.StdEncoding.EncodeToString(secret)
}

// parseJoinCode takes a code apart. What it refuses it does not repeat: the
// secret is in it.
func parseJoinCode(code string) (addr, secret string, err error) {
	addr, secret, found := strings.Cut(strings.TrimSpace(code), "#")
	raw, derr := base64.StdEncoding.DecodeString(secret)
	_, _, aerr := net.SplitHostPort(addr)
	if !found || derr != nil || aerr != nil || len(raw) < 32 {
		return "", "", errors.New("that is not the whole code, which is an address, a port, a # and a secret")
	}
	return addr, secret, nil
}

// reachable tries a member's cluster port, so that a wrong address or a
// firewall shows before anything has changed.
func reachable(ctx context.Context, addr string) error {
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("no server answers at %s (%s); is it running, and does its firewall let this machine in?", addr, why(err))
	}
	return conn.Close()
}

func (s *setup) askInterface(ctx context.Context) error {
	host, port, err := net.SplitHostPort(s.cfg.APIListen.Value)
	if err != nil {
		return fmt.Errorf("api.listen in %s: %w", s.m.config, err)
	}
	onThis := func(proxy string) bool { return strings.HasPrefix(proxy, "127.") || strings.HasPrefix(proxy, "::1") }
	def := openNetwork
	if isLoopback(host) {
		def = openHere
	}
	// The list is the whole cluster's. The one in front of this server is one
	// that finds it where it listens.
	if s.have != nil && slices.ContainsFunc(s.have.Proxies, func(a string) bool { return onThis(a) == isLoopback(host) }) {
		def = openProxy
	}
	outside := "At https:// and an address of this machine."
	if len(s.addresses) > 0 {
		outside = "At https://" + net.JoinHostPort(s.addresses[0].Addr().String(), port) + "."
	}
	s.question("Who can open the web interface?", "Whoever opens it still has to sign in.")
	got, err := s.choose(ctx, def,
		choice{openHere, "At http://" + net.JoinHostPort("127.0.0.1", port) + ", or by SSH tunnel."},
		choice{openNetwork, outside},
		choice{openProxy, "Caddy, nginx or Traefik stands in front."})
	if err != nil {
		return err
	}
	here := got == openHere
	if got == openProxy {
		s.proxied = true
		was, suggested := "", "127.0.0.1"
		if s.have != nil && len(s.have.Proxies) > 0 {
			was = strings.Join(s.have.Proxies, ", ")
			suggested = was
		}
		about := ""
		if s.member && was != "" {
			about = "\n\nThe other servers of the cluster trust the same proxies, so keep theirs in\n" +
				"the list."
		}
		s.question("Which address does the reverse proxy have?",
			"127.0.0.1 if it runs on this machine. Wegweiser trusts this address to say\n"+
				"who is really asking, so the proxy has to pass on the Host header and set\n"+
				"X-Forwarded-For and X-Forwarded-Proto. How Caddy, nginx and Traefik do that:\n"+
				"https://wegweiser.zone/docs/proxy-in-front/"+about)
		answer, err := s.ask(ctx, "Address", suggested, func(answer string) error {
			list, perr := apply.ParseAddresses(split(answer))
			if perr == nil && len(list) == 0 {
				return errors.New("a proxy has an address")
			}
			return perr
		})
		if err != nil {
			return err
		}
		list := split(answer)
		here = !slices.ContainsFunc(list, func(a string) bool { return !onThis(a) })
		if answer == was {
			// Which of a cluster's proxies is in front of this server the list does
			// not say, nor where the server has to listen for it.
			return nil
		}
		s.settings.Proxies = &list
	} else if def == openProxy {
		// There was one, and it is gone. Left in the list, any program on its
		// machine could still claim to ask for somebody else.
		if s.member {
			s.say("\nThe cluster still trusts %s as proxies, for its other servers too.\n"+
				"weg settings set --proxies changes that.", strings.Join(s.have.Proxies, ", "))
		} else {
			s.settings.Proxies = &[]string{}
		}
	}
	switch {
	case here && !isLoopback(host):
		s.change("api.listen", net.JoinHostPort("127.0.0.1", port), s.cfg.APIListen.Value)
	case !here && isLoopback(host):
		s.change("api.listen", ":"+port, s.cfg.APIListen.Value)
	}
	return nil
}

// checkInterface makes sure that nobody else is where the API is going to be.
// Its port is not asked for, and another Wegweiser there would be taken for the
// one that was just started.
func (s *setup) checkInterface(ctx context.Context) error {
	if s.running {
		return nil
	}
	at := s.after("api.listen", s.cfg.APIListen.Value)
	l, err := new(net.ListenConfig).Listen(ctx, "tcp", at)
	if err != nil {
		_, port, _ := net.SplitHostPort(at) //nolint:errcheck // askInterface took it apart
		return fmt.Errorf("the web interface and the API cannot answer at %s: %w\n\n"+
			"This shows which program is there:\n\n  ss -lntp 'sport = :%s'\n\n"+
			"Stop it, or change api.listen in %s, and run weg setup again",
			at, err, port, s.m.config)
	}
	return l.Close()
}

// fresh reports whether this is a server's first setup, or one that says it has
// no zones yet. What a member joins with is the cluster's, and arrives.
func (s *setup) fresh() bool {
	return s.stands != standsJoins && (!s.running || s.have != nil) && !s.forward
}

func (s *setup) askZones(ctx context.Context) error {
	if !s.fresh() {
		return nil
	}
	var err error
	s.question("Which domain does this server answer for?",
		"It creates the zone for it, with itself as the name server. More can follow\n"+
			"later.")
	if s.zone, err = s.askOr(ctx, "A domain such as example.com", "", func(answer string) error {
		if answer == "" {
			return nil
		}
		_, perr := zone.ParseName(strings.TrimSuffix(answer, ".") + ".")
		return perr
	}); err != nil {
		return err
	}

	var own []string
	for _, a := range s.addresses {
		own = append(own, a.Addr().String())
	}
	if s.zone != "" {
		at := own
		if a, perr := netip.ParseAddrPort(s.dnsListen()); perr == nil && !a.Addr().IsUnspecified() && !a.Addr().IsLoopback() {
			at = []string{a.Addr().String()}
		}
		s.question("At which address do clients reach ns1."+strings.TrimSuffix(s.zone, ".")+"?",
			"That is the name this server has in the new zone. Behind NAT it is the address\n"+
				"seen from outside.")
		got, aerr := s.askOr(ctx, "Address",
			strings.Join(at, ", "), func(answer string) error {
				for _, a := range split(answer) {
					if _, perr := netip.ParseAddr(a); perr != nil {
						return fmt.Errorf("%q is not an address", a)
					}
				}
				return nil
			})
		if aerr != nil {
			return aerr
		}
		s.nsAddrs = split(got)
	}

	private, err := s.suggestedNetworks(ctx)
	if err != nil {
		return err
	}
	s.question("For which networks does it answer reverse lookups?",
		"A reverse lookup finds the name that belongs to an address. Wegweiser keeps\n"+
			"these entries up to date by itself.")
	got, err := s.askOr(ctx, "Networks such as 192.0.2.0/24", strings.Join(private, ", "),
		func(answer string) error {
			for _, n := range split(answer) {
				p, perr := netip.ParsePrefix(n)
				if perr != nil {
					return fmt.Errorf("%q is not a network such as 192.0.2.0/24", n)
				}
				if _, zerr := zone.ReverseZoneName(p); zerr != nil {
					return zerr
				}
			}
			return nil
		})
	s.networks = split(got)
	return err
}

// suggestedNetworks are those of this machine whose reverse zones the server does
// not have yet.
func (s *setup) suggestedNetworks(ctx context.Context) ([]string, error) {
	var out []string
	for _, a := range s.addresses {
		n, ok := suggestedNetwork(a)
		if ok && s.have != nil {
			held, err := s.hasZone(ctx, n.String())
			if err != nil {
				return nil, err
			}
			ok = !held
		}
		if ok {
			out = append(out, n.String())
		}
	}
	return out, nil
}

// suggestedNetwork is the network whose reverse zone a server on a private
// address most likely answers for. A public one is somebody's to delegate, so
// it is not suggested (docs/decisions/ D6). IPv4 goes down to an octet, where a
// reverse zone stands by itself without the parent RFC 2317 needs.
func suggestedNetwork(p netip.Prefix) (netip.Prefix, bool) {
	if !p.Addr().IsPrivate() {
		return netip.Prefix{}, false
	}
	bits := p.Bits() / 4 * 4
	if p.Addr().Is4() {
		bits = min(p.Bits()/8*8, 24)
	}
	if bits < 8 {
		return netip.Prefix{}, false
	}
	return netip.PrefixFrom(p.Addr(), bits).Masked(), true
}

// dnsListen is where the server will answer once the answers are in the file.
func (s *setup) dnsListen() string { return s.after("dns.listen", s.cfg.DNSListen.Value) }

// after is a setting as it will be.
func (s *setup) after(path, now string) string {
	for _, c := range s.set {
		if c.Path == path {
			now = c.Value
		}
	}
	return now
}

// askNeighbours asks for the servers around this one.
func (s *setup) askNeighbours(ctx context.Context) error {
	if s.stands == standsJoins || (s.running && s.have == nil) {
		return nil
	}
	if s.have != nil && len(s.have.TransferAllow)+len(s.have.NotifyTargets) > 0 {
		s.say("\n%s\nZones may be copied by %s, and %s is told of changes.\nweg settings set changes that.",
			s.p.Paint(output.ColorBold, "Other DNS servers copy the zones"),
			listOr(s.have.TransferAllow, "nobody"), listOr(s.have.NotifyTargets, "nobody"))
	} else {
		s.question("Do other DNS servers copy the zones?",
			"Secondary servers fetch every zone from this one and are told of changes.\n"+
				"Servers of a Wegweiser cluster do that by themselves and do not belong here.")
		got, err := s.askOr(ctx, "Addresses of secondary servers", "", func(answer string) error {
			for _, a := range split(answer) {
				if _, perr := netip.ParseAddr(a); perr != nil {
					return fmt.Errorf("%q is not an address", a)
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		if list := split(got); len(list) > 0 {
			s.settings.TransferAllow, s.settings.NotifyTargets = &list, &list
		}
	}

	was := ""
	if s.have != nil {
		was = strings.Join(s.have.Resolvers, ", ")
	}
	s.question("Does a resolver such as Unbound ask this server for its clients?",
		"Then the query stream and the statistics show only the resolver. If it sends\n"+
			"its clients' addresses along (EDNS Client Subnet), enter its address to see\n"+
			"them.")
	got, err := s.askOr(ctx, "Addresses of resolvers", was,
		func(answer string) error {
			_, perr := apply.ParseAddresses(split(answer))
			return perr
		})
	if err != nil {
		return err
	}
	if got != was {
		list := split(got)
		s.settings.Resolvers = &list
	}
	return nil
}

// split takes a list apart at commas and spaces. It is never nil, because to
// the API an empty list is a value.
func split(s string) []string {
	return append([]string{}, strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })...)
}

func listOr(list []string, none string) string {
	if len(list) == 0 {
		return none
	}
	return strings.Join(list, ", ")
}

// carryOut says what will change, asks once, and does it.
func (s *setup) carryOut(ctx context.Context) error {
	next, err := config.Set(s.raw, s.set)
	if err != nil {
		return err
	}
	if _, err := parseConfig(next); err != nil {
		return fmt.Errorf("the answers make a configuration the server would refuse: %w", err)
	}
	if len(s.set) == 0 {
		next = s.raw
	}

	plan := s.plan()
	if len(plan) == 0 {
		s.say("\nNothing to change.")
	} else {
		s.say("\n%s\n", s.p.Paint(output.ColorBold, "This is what will happen"))
		if err := pairs(s.opts.stderr, plan); err != nil {
			return err
		}
		s.say("")
		ok, err := s.yes(ctx, "go ahead", "stop here")
		if err != nil {
			return err
		}
		if !ok {
			s.say("Nothing was changed.")
			return errCancelled
		}
	}

	done := setupDone{Address: s.dnsListen()}
	restarts := !s.running || len(s.set) > 0
	if restarts {
		s.say("\nStarting wegweiser…")
		if err := s.restart(ctx, next); err != nil {
			return err
		}
	}
	if !s.running || s.manual {
		if _, err := s.m.systemctl(ctx, "enable", serviceUnit); err != nil {
			s.say("wegweiser runs, and will not start at boot: %v", err)
		}
	}
	// From here on the server runs, and a token that was made is reported
	// whatever else goes wrong.
	if restarts {
		if err := s.takeToken(ctx); err != nil {
			return errors.Join(err, s.report(&done))
		}
	}
	ferr, rerr := s.fill(ctx, &done), s.report(&done)
	// Nobody reads what is reported once the terminal is gone.
	if rerr == nil && ctx.Err() == nil {
		os.Remove(s.tokenFile())
	}
	return errors.Join(ferr, rerr)
}

// tokenFile is where the first administrator token is until it has been shown.
// The server knows nothing but its hash, so a run that is cut off in between
// would take the only way in with it. The next one finds it there.
func (s *setup) tokenFile() string { return filepath.Join(filepath.Dir(s.m.config), "first-token") }

// firstToken makes the token for a server that may have none yet, unless the
// run before made one.
func (s *setup) firstToken() error {
	if s.unseen != "" {
		return nil
	}
	token, _, err := api.MintToken(api.BootstrapName, []api.Scope{api.ScopeAdmin}, time.Now())
	if err != nil {
		return err
	}
	s.unseen = token
	return writePrivate(s.tokenFile(), []byte(token+"\n"))
}

// plan is what is about to happen: what it is about, and what becomes of it.
func (s *setup) plan() [][2]string {
	var out [][2]string
	add := func(what, becomes string) { out = append(out, [2]string{what, becomes}) }
	had := s.have
	if had == nil {
		had = &gen.Settings{}
	}
	trusts := func(list, until []string) string {
		line := "trusted: " + listOr(list, "none")
		if len(until) > 0 {
			line += " (until now: " + strings.Join(until, ", ") + ")"
		}
		return line
	}

	as := " as " + s.after("cluster.id", "") + " at " + s.after("cluster.advertise", "")
	switch s.stands {
	case standsFirst:
		if s.cfg.Cluster != nil {
			as = "" // the file has it, and nobody was asked
		}
		add("Cluster", "starts with this server"+as)
	case standsJoins:
		add("Cluster", "joins the one at "+s.joinAddr+","+as)
	}
	// All of it on a first start, and later what changes.
	if at := s.dnsListen(); !s.running || at != s.cfg.DNSListen.Value {
		add("DNS", "answers on "+s.dnsAt())
	}
	if at := s.after("api.listen", s.cfg.APIListen.Value); !s.running || at != s.cfg.APIListen.Value {
		where := "opens on this machine only"
		if s.open() {
			where = "opens for the whole network"
		}
		add("Web interface", where)
	}
	if s.settings.Proxies != nil {
		add("Reverse proxy", trusts(*s.settings.Proxies, had.Proxies))
	}
	if s.zone != "" {
		as := ""
		if len(s.nsAddrs) > 0 {
			as = ", with ns1 at " + strings.Join(s.nsAddrs, ", ")
		}
		add("New zone", s.zone+as)
	}
	if len(s.networks) > 0 {
		add("Reverse lookups", strings.Join(s.networks, ", "))
	}
	if s.settings.TransferAllow != nil {
		add("Secondary servers", "may copy the zones: "+strings.Join(*s.settings.TransferAllow, ", "))
	}
	if s.settings.Resolvers != nil {
		add("Resolvers", trusts(*s.settings.Resolvers, had.Resolvers))
	}
	if at := s.after("database.path", ""); at != "" {
		add("Database", "kept in "+at)
	}
	if len(s.set) > 0 {
		kept := ""
		if s.raw != nil {
			kept = " (the old one: " + filepath.Base(s.m.config) + ".old)"
		}
		add("Configuration", s.m.config+kept)
		if s.after("cluster.secret", "") != "" && othersRead(s.m.config) {
			add("", "every user of this machine can read it, and with it the cluster's secret")
		}
	}
	switch {
	case !s.running:
		add("Service", "wegweiser starts now, and at every boot")
	case len(s.set) > 0:
		add("Service", "wegweiser restarts, and does not answer for a moment")
	}
	if s.manual {
		add("At boot", "wegweiser starts by itself, which it does not do now")
	}
	return out
}

// pairs writes names with what belongs to them.
func pairs(w io.Writer, rows [][2]string) error {
	t := newRows(w, 2)
	for _, r := range rows {
		t.row("  "+r[0], r[1])
	}
	return t.flush()
}

// restart puts the configuration in place and starts the service with it, and
// with a token for a server that may be without one. A start that fails leaves
// everything as it was, and the token for the next one.
func (s *setup) restart(ctx context.Context, next []byte) error {
	var env []string
	switch {
	case s.stands == standsJoins:
		env = append(env, joinEnv+"="+s.joinAddr)
	case !s.running:
		if err := s.firstToken(); err != nil {
			return err
		}
		env = append(env, firstTokenEnv+"="+api.HashToken(s.unseen).String())
	}

	if !bytes.Equal(next, s.raw) {
		if s.raw != nil {
			if err := writePrivate(s.m.config+".old", s.raw); err != nil {
				return err
			}
		}
		if err := writeConfig(s.m.config, next); err != nil {
			return err
		}
	}
	if err := s.startWith(ctx, env); err != nil {
		// An interrupt has ended ctx, and may have come after the server took
		// the token.
		if s.unseen != "" && ctx.Err() != nil {
			s.say("\nThe administrator token is in %s until weg setup is run again and shows it.", s.tokenFile())
		}
		return errors.Join(err, s.undo(context.WithoutCancel(ctx)))
	}
	return nil
}

// startWith starts the service with something added to its environment for this
// start alone (docs/decisions/ D58), and waits until it answers.
func (s *setup) startWith(ctx context.Context, env []string) (err error) {
	if len(env) > 0 {
		body := "# Written by weg setup, for one start.\n[Service]\n"
		for _, e := range env {
			body += "Environment=\"" + e + "\"\n"
		}
		if werr := writePrivate(s.m.dropIn, []byte(body)); werr != nil {
			return werr
		}
		defer func() {
			after := context.WithoutCancel(ctx)
			_, rerr := s.m.systemctl(after, "daemon-reload")
			err = errors.Join(err, rerr)
		}()
		defer func() {
			os.Remove(s.m.dropIn)
			os.Remove(filepath.Dir(s.m.dropIn)) // stays where something else is in it
		}()
		if _, err := s.m.systemctl(ctx, "daemon-reload"); err != nil {
			return err
		}
	}
	since := time.Now()
	// A start that failed before counts against the limit on them.
	s.m.systemctl(ctx, "reset-failed", serviceUnit) //nolint:errcheck // nothing to reset is the usual answer
	if _, err := s.m.systemctl(ctx, "restart", serviceUnit); err != nil {
		return err
	}
	return s.await(ctx, since)
}

// await waits until the server answers, for as long as the service runs: a
// new member first receives everything the cluster holds.
func (s *setup) await(ctx context.Context, since time.Time) error {
	listen := s.after("api.listen", s.cfg.APIListen.Value)
	slow := time.After(5 * time.Second)
	for {
		// First whether the service runs, because an answer alone could be
		// somebody else's.
		state, err := s.m.systemctl(ctx, "show", serviceUnit, "--property", "SubState", "--value")
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil && state != "running" && !strings.HasPrefix(state, "start") {
			said := s.m.journal(ctx, since)
			if said == "" {
				said = "journalctl -u wegweiser says why"
			}
			return fmt.Errorf("wegweiser did not start:\n%s", said)
		}
		if s.answers(ctx, listen) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-slow:
			s.say("It is still starting. In another terminal, journalctl -u wegweiser says what it does.")
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// answers reports whether the API is up at the address. It is not given long:
// another program may hold the port and say nothing.
func (s *setup) answers(ctx context.Context, listen string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := s.reachAt(ctx, listen); err != nil {
		return false
	}
	client, err := s.client()
	if err != nil {
		return false
	}
	resp, err := client.GetHealthWithResponse(ctx)
	return err == nil && resp.JSON200 != nil
}

// undo puts the configuration back, and the service to how it was.
func (s *setup) undo(ctx context.Context) error {
	_, err := s.m.systemctl(ctx, "stop", serviceUnit)
	switch {
	case len(s.set) == 0:
	case s.raw == nil:
		err = errors.Join(err, os.Remove(s.m.config))
	default:
		err = errors.Join(err, writeConfig(s.m.config, s.raw))
	}
	is := "The configuration is as it was before."
	s.set = nil
	if s.running && err == nil {
		err = s.startWith(ctx, nil)
		is = "The configuration is as it was before, and wegweiser runs with it again."
	}
	if err != nil {
		return fmt.Errorf("putting things back failed as well: %w", err)
	}
	s.say("%s", is)
	return nil
}

// takeToken signs in with the token a first start was given. A server that
// had one already did not take it, and a member has the cluster's; then the
// person is asked.
func (s *setup) takeToken(ctx context.Context) error {
	switch {
	case s.stands == standsJoins:
		about := "This server is in the cluster now, and the cluster's tokens work here too.\n" +
			"With one, weg commands on this machine are signed in from now on."
		if s.settings.Proxies != nil {
			about += "\nTrusting the reverse proxy takes one too."
		}
		return s.signIn(ctx, "Do you have an administrator token of the cluster?", about)
	case s.running:
		return nil
	}
	return s.signIn(ctx, tokenOfThis,
		"This server ran before and has its tokens already. weg setup needs one that\n"+
			"administers to create zones and change settings.")
}

// fill does what goes through the API.
func (s *setup) fill(ctx context.Context, done *setupDone) error {
	done.Server, done.Fingerprint = s.server, s.pin
	if s.cred == nil {
		if s.zone != "" || len(s.networks) > 0 || s.settings != (gen.UpdateSettingsJSONRequestBody{}) {
			return errors.New("without the token, the zones and settings were not touched; weg login --token, then run weg setup again")
		}
		return nil
	}
	if s.cred.Token != "" {
		who, err := s.m.login(ctx, s.server, s.pin, s.cred.Token)
		if err != nil {
			s.say("weg could not be signed in here (%v); weg login --token does it.", err)
		}
		done.SignedIn = who
	}
	client, err := s.client()
	if err != nil {
		return err
	}

	if s.stands == standsFirst {
		resp, err := client.InitClusterWithResponse(ctx)
		if err != nil {
			return err
		}
		if resp.JSON200 == nil {
			return fmt.Errorf("start the cluster: %w", apiError(resp.StatusCode(), resp.Body))
		}
	}
	if s.stands == standsFirst || s.member {
		if err := s.offerCode(ctx, done); err != nil {
			return err
		}
	}
	if s.settings != (gen.UpdateSettingsJSONRequestBody{}) {
		if err := s.addToSettings(ctx, client); err != nil {
			return err
		}
		resp, err := client.UpdateSettingsWithResponse(ctx, s.settings)
		if err != nil {
			return err
		}
		if resp.JSON200 == nil {
			return fmt.Errorf("change the settings: %w", apiError(resp.StatusCode(), resp.Body))
		}
	}

	// The reverse zones first, so that the name server's address finds its own.
	for _, n := range s.networks {
		if err := s.addZone(ctx, client, n, nil, done); err != nil {
			return err
		}
	}
	if s.zone == "" {
		return nil
	}
	return s.addZone(ctx, client, s.zone, s.nsAddrs, done)
}

// addZone creates a zone, unless the server has it: a network can be named
// twice, and a server that was stopped was not asked what it has.
func (s *setup) addZone(ctx context.Context, client *gen.ClientWithResponses, name string, nsAddrs []string, done *setupDone) error {
	held, err := s.hasZone(ctx, name)
	if err != nil {
		return err
	}
	if held {
		s.say("The zone for %s is there already, and stays as it is.", name)
		return nil
	}
	z, err := createZone(ctx, client, name, nsAddrs)
	if err != nil {
		return err
	}
	done.Zones = append(done.Zones, z)
	return nil
}

// hasZone reports whether the server has the zone by this name, or the one for
// this network.
func (s *setup) hasZone(ctx context.Context, name string) (bool, error) {
	apex, err := zoneArgument(name)
	if err != nil {
		return false, err
	}
	client, err := s.client()
	if err != nil {
		return false, err
	}
	resp, err := client.ListZonesWithResponse(ctx, &gen.ListZonesParams{Name: &apex})
	if err != nil {
		return false, err
	}
	if resp.JSON200 == nil {
		return false, apiError(resp.StatusCode(), resp.Body)
	}
	return len(resp.JSON200.Items) > 0, nil
}

// addToSettings keeps what a server holds that could not be asked before the
// questions: a cluster this one has joined, or a server that was stopped. Nobody
// saw those lists, so the answers are added to them rather than put in their
// place.
func (s *setup) addToSettings(ctx context.Context, client *gen.ClientWithResponses) error {
	if s.have != nil {
		return nil
	}
	have, err := readSettings(ctx, client)
	if err != nil {
		return err
	}
	for _, list := range []struct {
		answered *[]string
		held     []string
	}{
		{s.settings.Proxies, have.Proxies},
		{s.settings.Resolvers, have.Resolvers},
		{s.settings.TransferAllow, have.TransferAllow},
		{s.settings.NotifyTargets, have.NotifyTargets},
	} {
		if list.answered == nil {
			continue
		}
		for _, a := range list.held {
			if !slices.Contains(*list.answered, a) {
				*list.answered = append(*list.answered, a)
			}
		}
	}
	return nil
}

// offerCode puts the code another server joins with in the report: of a cluster
// that was just started, or of one there was where somebody asks for it.
func (s *setup) offerCode(ctx context.Context, done *setupDone) error {
	if s.member {
		s.question("Is another server going to join this cluster?",
			"weg setup asks for a code on the new server. Whoever has it can join, so\n"+
				"treat it like a password.")
		ok, err := s.yes(ctx, "see the code", "go on without it")
		if err != nil || !ok {
			return err
		}
	}
	raw, err := os.ReadFile(s.m.config)
	if err != nil {
		return err
	}
	cfg, err := parseConfig(raw)
	if err != nil {
		return err
	}
	done.JoinCode = joinCode(cfg.Cluster.Advertise.Value, cfg.Cluster.Secret)
	return nil
}

// createZone creates a zone with what the server defaults to, and the address
// records of its name server.
func createZone(ctx context.Context, client *gen.ClientWithResponses, name string, nsAddrs []string) (string, error) {
	resp, err := client.CreateZoneWithResponse(ctx, gen.CreateZone{Name: name})
	if err != nil {
		return "", err
	}
	if resp.JSON201 == nil {
		return "", fmt.Errorf("create %s: %w", name, apiError(resp.StatusCode(), resp.Body))
	}
	_, err = addNameServer(ctx, client, resp.JSON201, nsAddrs)
	return resp.JSON201.Name, err
}

func (s *setup) report(done *setupDone) error {
	if s.unseen != "" && s.cred != nil && s.cred.Token == s.unseen {
		done.Token = s.unseen
	}
	return s.p.Print(done, func(w io.Writer) error {
		heading := func(title string) { fmt.Fprintf(w, "\n%s\n", s.p.Paint(output.ColorBold, title)) }
		if done.Server != "" {
			heading("Wegweiser is running")
			fmt.Fprintln(w)
			if err := pairs(w, s.standing(done)); err != nil {
				return err
			}
		}
		if done.Token != "" {
			heading("Administrator token")
			fmt.Fprintf(w, "It signs you in to the web interface. It is not shown again, so keep it in a\n"+
				"safe place such as a password manager.\n\n  %s\n", done.Token)
		}
		if done.JoinCode != "" {
			heading("Code for the other servers of the cluster")
			fmt.Fprintf(w, "Run sudo weg setup on each of them, choose %q and paste this\n"+
				"code. Whoever has it can join, so treat it like a password.\n\n  %s\n", standsJoins, done.JoinCode)
		}
		if done.Server == "" || s.running {
			return nil
		}
		heading("What comes next")
		fmt.Fprintln(w)
		return pairs(w, s.next())
	})
}

// standing is what there is now.
func (s *setup) standing(done *setupDone) [][2]string {
	out := [][2]string{{"Web interface", s.interfaceAt()}}
	if !s.proxied && s.open() {
		out = append(out, [2]string{"", "A browser warns about the certificate, which is self-signed."},
			[2]string{"", "How to use another: https://wegweiser.zone/docs/certificates/"})
	}
	out = append(out, [2]string{"DNS", s.dnsAt()})
	if len(done.Zones) > 0 {
		out = append(out, [2]string{"New zones", strings.Join(done.Zones, ", ")})
	}
	if done.SignedIn != "" {
		out = append(out, [2]string{"weg commands", "signed in for " + done.SignedIn})
	}
	return out
}

// next is what somebody does after a first start.
func (s *setup) next() [][2]string {
	out := [][2]string{{"Open the firewall for", s.ports()}}
	switch {
	case s.stands == standsJoins:
		return append(out, [2]string{"See the whole cluster", "weg cluster status"})
	case s.zone != "":
		out = append(out, [2]string{"Add a record", "weg record add " + strings.TrimSuffix(s.zone, ".") + " www A 192.0.2.10"})
	default:
		out = append(out, [2]string{"Create a zone", "weg zone create example.com"})
	}
	return append(out, [2]string{"Use existing accounts", "weg idp add --help"})
}

// open reports whether the interface is served to other machines.
func (s *setup) open() bool {
	host, _, err := net.SplitHostPort(s.after("api.listen", s.cfg.APIListen.Value))
	return err == nil && !isLoopback(host)
}

// dnsAt is where the server answers DNS queries, for somebody to read.
func (s *setup) dnsAt() string {
	if at := shownListen(s.dnsListen()); at != allAddresses {
		return at
	}
	return "every address of this machine, port 53"
}

// interfaceAt is where a browser finds the interface.
func (s *setup) interfaceAt() string {
	at := s.server
	if s.open() && strings.HasPrefix(at, "http://") && len(s.addresses) > 0 {
		if _, port, err := net.SplitHostPort(s.after("api.listen", s.cfg.APIListen.Value)); err == nil {
			at = "https://" + net.JoinHostPort(s.addresses[0].Addr().String(), port)
		}
	}
	if s.proxied {
		_, at, _ = strings.Cut(at, "://")
		return "through your reverse proxy, in front of " + at
	}
	return at
}

// ports are what other machines need to reach.
func (s *setup) ports() string {
	_, dns, _ := net.SplitHostPort(s.dnsListen()) //nolint:errcheck // it was checked when it was answered
	list := dns + "/udp, " + dns + "/tcp"
	if s.open() {
		_, port, _ := net.SplitHostPort(s.after("api.listen", s.cfg.APIListen.Value)) //nolint:errcheck // as above
		list += ", " + port + "/tcp"
	}
	if at := s.after("cluster.advertise", ""); at != "" {
		_, port, _ := net.SplitHostPort(at) //nolint:errcheck // as above
		list += ", and " + port + "/tcp in the cluster"
	}
	return list
}
