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

// How a server can stand, as weg setup asks for it.
const (
	standsAlone = "alone"
	standsFirst = "start"
	standsJoins = "join"
)

// Who opens the web interface, as weg setup asks for it.
const (
	openHere    = "machine"
	openNetwork = "network"
	openProxy   = "proxy"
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
				m = thisMachine()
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
	member    bool
	addresses []netip.Prefix
	// have and forward are what the server says of itself: nil and false where
	// it is not running or nobody signed in to it.
	have    *gen.Settings
	forward bool

	// Where the API is reached, and as whom.
	server, pin string
	cred        *heldSession

	// What was answered.
	stands   string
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

	s.say("Enter takes the answer in brackets, and none leaves one out. Nothing changes until you agree to it.\n")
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

// note is something said beside a question.
func (s *setup) note(format string, args ...any) {
	s.say("%s", s.p.Paint(output.ColorDim, fmt.Sprintf(format, args...)))
}

// ask puts a question until check accepts the answer. Enter takes def, and
// none empties one that has a default.
func (s *setup) ask(ctx context.Context, question, def string, check func(string) error) (string, error) {
	if def != "" {
		question += " [" + def + "]"
	}
	for {
		answer, err := s.in.line(ctx, question+": ")
		if err != nil {
			return "", err
		}
		switch answer = strings.TrimSpace(answer); {
		case answer == "":
			answer = def
		case strings.EqualFold(answer, "none"):
			answer = ""
		}
		if cerr := check(answer); cerr != nil {
			s.say("  %v", cerr)
			continue
		}
		return answer, nil
	}
}

// choose asks for one of a few words, and takes the beginning of one.
func (s *setup) choose(ctx context.Context, question, def string, words ...string) (string, error) {
	pick := func(answer string) string {
		for _, w := range words {
			if answer != "" && strings.HasPrefix(w, strings.ToLower(answer)) {
				return w
			}
		}
		return ""
	}
	got, err := s.ask(ctx, question, def, func(answer string) error {
		if pick(answer) == "" {
			return fmt.Errorf("answer with one of: %s", strings.Join(words, ", "))
		}
		return nil
	})
	return pick(got), err
}

// yes asks a question that is answered no unless somebody says otherwise.
func (s *setup) yes(ctx context.Context, question string) (bool, error) {
	answer, err := s.in.line(ctx, question+" [y/N]: ")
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

	state, _ := s.m.systemctl(ctx, "is-active", serviceUnit) //nolint:errcheck // a unit that is not active is a failure to systemctl
	s.running = state == "active"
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
	s.say("wegweiser is running here, so the answers in brackets are what is set now.")
	if err := s.signIn(ctx, "Administrator token of this server, or empty to leave zones and settings alone: "); err != nil || s.cred == nil {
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

// signIn uses what weg login kept, or asks for a token. Without one, what goes
// through the API is left out.
func (s *setup) signIn(ctx context.Context, question string) error {
	for _, whose := range []*options{s.m.kept(s.opts), s.opts} {
		if held, err := whose.sessionAt(s.server, time.Now()); err == nil {
			if ok, serr := s.signedIn(ctx, held); ok || serr != nil {
				return serr
			}
		}
	}
	for {
		token, err := s.in.secret(ctx, question)
		if err != nil || strings.TrimSpace(token) == "" {
			return err
		}
		ok, err := s.signedIn(ctx, &heldSession{Token: strings.TrimSpace(token)})
		if ok || err != nil {
			return err
		}
		s.say("  %s does not know that token as an administrator's", s.server)
	}
}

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
		s.askStanding, s.askDNS, s.askCluster, s.askInterface, s.askZones, s.askNeighbours,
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
		got, err := s.choose(ctx, "Run "+standsAlone+", "+standsFirst+" a cluster, or "+standsJoins+" one?", def,
			standsAlone, standsFirst, standsJoins)
		if err != nil {
			return err
		}
		if got == standsJoins && s.running {
			s.say("  a server joins with an empty database, and this one has data of its own already. " +
				"The cluster's would replace it: stop the service, move " +
				s.cfg.Database.Value + " and the files beside it away, and run weg setup again")
			continue
		}
		if got == standsFirst && s.running && s.cred == nil {
			s.say("  starting a cluster takes the administrator token")
			continue
		}
		s.stands = got
		return nil
	}
}

func (s *setup) askDNS(ctx context.Context) error {
	def := s.cfg.DNSListen.Value
	if !s.running {
		if err := s.m.free(ctx, def); err != nil {
			s.explainPort53(ctx, def)
			def = ""
			if len(s.addresses) > 0 {
				def = net.JoinHostPort(s.addresses[0].Addr().String(), "53")
			}
		}
	}
	got, err := s.ask(ctx, "Answer DNS on, as address:port, or :53 for every address", def, func(answer string) error {
		at, err := withPort(answer, "53")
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
	at, err := withPort(got, "53")
	if err == nil {
		s.change("dns.listen", at, s.cfg.DNSListen.Value)
	}
	return err
}

// explainPort53 says why the address the file has cannot be had, where that is
// the usual reason.
func (s *setup) explainPort53(ctx context.Context, wanted string) {
	if host, port, err := net.SplitHostPort(wanted); err != nil || port != "53" || host != "" {
		return
	}
	// Its stub listens on that one loopback address and leaves the others alone.
	if s.m.free(ctx, "127.0.0.53:53") == nil || s.m.free(ctx, "127.0.0.2:53") != nil {
		s.note("Another program answers on port 53 here, so it cannot be every address; ss -lntup 'sport = :53' names it.")
		return
	}
	s.note("systemd-resolved holds port 53 on 127.0.0.53, so it cannot be every address.")
	if len(s.addresses) > 1 {
		s.note("One address is IPv4 or IPv6. For both, set DNSStubListener=no in /etc/systemd/resolved.conf first.")
	}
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
		for secret == "" {
			code, err := s.in.secret(ctx, "Code the first server's weg setup ended with (not shown): ")
			if err != nil {
				return err
			}
			if s.joinAddr, secret, err = parseJoinCode(code); err == nil {
				err = reachable(ctx, s.joinAddr)
			}
			if err != nil {
				s.say("  %v", err)
				secret = ""
			}
		}
	}

	def := ""
	if len(s.addresses) > 0 {
		def = s.addresses[0].Addr().String()
	}
	_, port, err := net.SplitHostPort(config.Defaults.ClusterListen)
	if err != nil {
		return err
	}
	at, err := s.ask(ctx, "Address the other members reach this server at", def, func(answer string) error {
		_, aerr := withPort(answer, port)
		return aerr
	})
	if err != nil {
		return err
	}
	if at, err = withPort(at, port); err != nil {
		return err
	}
	name, err := s.ask(ctx, "Name of this server in the cluster, which never changes", s.m.hostname, func(answer string) error {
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
		return "", "", errors.New("that is not a whole code: it is a member's address and port, a #, and the cluster's secret")
	}
	return addr, secret, nil
}

// reachable tries a member's cluster port, so that a wrong address or a
// firewall shows before anything has changed.
func reachable(ctx context.Context, addr string) error {
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("no member answers at %s (%s); is it running, and does a firewall let this machine in?", addr, why(err))
	}
	return conn.Close()
}

func (s *setup) askInterface(ctx context.Context) error {
	host, port, err := net.SplitHostPort(s.cfg.APIListen.Value)
	if err != nil {
		return fmt.Errorf("api.listen in %s: %w", s.m.config, err)
	}
	def := openNetwork
	switch {
	case s.have != nil && len(s.have.Proxies) > 0:
		def = openProxy
	case isLoopback(host):
		def = openHere
	}
	got, err := s.choose(ctx, "Who opens the web interface: this "+openHere+", the "+openNetwork+", or a "+openProxy+"?", def,
		openHere, openNetwork, openProxy)
	if err != nil {
		return err
	}
	here := got == openHere
	if got == openProxy {
		const same = "this machine"
		was := same
		if s.have != nil && len(s.have.Proxies) > 0 {
			was = strings.Join(s.have.Proxies, ", ")
		}
		answer, err := s.ask(ctx, "Address the proxy reaches this server from", was, func(answer string) error {
			if answer == same {
				return nil
			}
			list, perr := apply.ParseAddresses(split(answer))
			if perr == nil && len(list) == 0 {
				return errors.New("a proxy has an address")
			}
			return perr
		})
		if err != nil {
			return err
		}
		if answer == same {
			answer = "127.0.0.1"
		}
		list := split(answer)
		here = !slices.ContainsFunc(list, func(a string) bool { return !strings.HasPrefix(a, "127.") && !strings.HasPrefix(a, "::1") })
		s.note("The proxy has to pass on the Host header, and set X-Forwarded-For and X-Forwarded-Proto.")
		if answer == was {
			// The list is the whole cluster's, so it does not say which of its
			// proxies is in front of this server, nor where that one has to listen.
			return nil
		}
		s.settings.Proxies = &list
	}
	switch {
	case here && !isLoopback(host):
		s.change("api.listen", net.JoinHostPort("127.0.0.1", port), s.cfg.APIListen.Value)
	case !here && isLoopback(host):
		s.change("api.listen", ":"+port, s.cfg.APIListen.Value)
	}
	return nil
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
	if s.zone, err = s.ask(ctx, "First zone, such as example.com, or empty for none", "", func(answer string) error {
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
		got, aerr := s.ask(ctx, "Address of its name server ns1."+strings.TrimSuffix(s.zone, ".")+", as clients reach it",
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

	var private []string
	for _, a := range s.addresses {
		if n, ok := suggestedNetwork(a); ok {
			private = append(private, n.String())
		}
	}
	got, err := s.ask(ctx, "Networks whose reverse entries belong here, such as 192.0.2.0/24", strings.Join(private, ", "),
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
		s.note("Zones may be copied by %s, and %s is told of changes; weg settings set changes that.",
			listOr(s.have.TransferAllow, "nobody"), listOr(s.have.NotifyTargets, "nobody"))
	} else {
		got, err := s.ask(ctx, "Second name servers that copy the zones, or empty for none", "", func(answer string) error {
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
	got, err := s.ask(ctx, "Resolvers in front that say whom they ask for, such as Unbound, or empty for none", was,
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
		s.say("Nothing to change.")
	} else {
		s.say("\nThis will:")
		for _, line := range plan {
			s.say("  %s", line)
		}
		ok, err := s.yes(ctx, "Go ahead?")
		if err != nil {
			return err
		}
		if !ok {
			return errCancelled
		}
	}

	done := setupDone{Address: s.dnsListen()}
	if !s.running || len(s.set) > 0 {
		token, err := s.restart(ctx, next)
		if err != nil {
			return err
		}
		// From here on the server runs, and a token that was made is reported
		// whatever else goes wrong: it is shown nowhere else.
		if err := s.takeToken(ctx, token, &done); err != nil {
			return errors.Join(err, s.report(&done))
		}
	}
	return errors.Join(s.fill(ctx, &done), s.report(&done))
}

// plan is what is about to happen, a line for each.
func (s *setup) plan() []string {
	var out []string
	if len(s.set) > 0 {
		line := "write " + s.m.config
		for _, c := range s.set {
			value := c.Value
			if c.Path == "cluster.secret" {
				value = "(the cluster's)"
			}
			line += "\n    " + c.Path + ": " + value
		}
		out = append(out, line)
	}
	switch {
	case !s.running && s.stands == standsJoins:
		out = append(out, "start wegweiser, now and at every boot, and join the cluster at "+s.joinAddr)
	case !s.running:
		out = append(out, "start wegweiser, now and at every boot")
	case len(s.set) > 0:
		out = append(out, "restart wegweiser, which does not answer for a moment")
	}
	if s.stands == standsFirst {
		out = append(out, "start a cluster with this server as its first member")
	}
	if n := len(s.networks); n > 0 {
		out = append(out, "create the reverse zones for "+strings.Join(s.networks, ", "))
	}
	if s.zone != "" {
		out = append(out, "create the zone "+s.zone)
	}
	for _, set := range []struct {
		what string
		to   *[]string
	}{
		{"let these copy the zones, and tell them of changes: ", s.settings.TransferAllow},
		{"believe these resolvers about whom they ask for: ", s.settings.Resolvers},
		{"believe these proxies about who opens the interface: ", s.settings.Proxies},
	} {
		if set.to != nil {
			out = append(out, set.what+listOr(*set.to, "nobody"))
		}
	}
	return out
}

// restart puts the configuration in place and starts the service with it. It
// returns the token it gave a server that may have been without one. A start
// that fails leaves everything as it was.
func (s *setup) restart(ctx context.Context, next []byte) (token string, err error) {
	var env []string
	switch {
	case s.stands == standsJoins:
		env = append(env, joinEnv+"="+s.joinAddr)
	case !s.running:
		if token, _, err = api.MintToken(api.BootstrapName, []api.Scope{api.ScopeAdmin}, time.Now()); err != nil {
			return "", err
		}
		env = append(env, firstTokenEnv+"="+api.HashToken(token).String())
	}

	if !bytes.Equal(next, s.raw) {
		if s.raw != nil {
			if werr := writePrivate(s.m.config+".old", s.raw); werr != nil {
				return "", werr
			}
		}
		if werr := writePrivate(s.m.config, next); werr != nil {
			return "", werr
		}
	}
	if err = s.startWith(ctx, env); err != nil {
		// Also after an interrupt, which has ended ctx, and may have come after
		// the server took the token.
		if token != "" && ctx.Err() != nil {
			s.say("\nKeep this, in case the server asks for an administrator token next time: %s", token)
		}
		return "", errors.Join(err, s.undo(context.WithoutCancel(ctx)))
	}
	if _, eerr := s.m.systemctl(ctx, "enable", serviceUnit); eerr != nil {
		s.say("wegweiser runs, and will not start at boot: %v", eerr)
	}
	return token, nil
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
		if s.answers(ctx, listen) {
			return nil
		}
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
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-slow:
			s.say("Still starting; journalctl -u wegweiser says what it is doing.")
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
		err = errors.Join(err, writePrivate(s.m.config, s.raw))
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
func (s *setup) takeToken(ctx context.Context, token string, done *setupDone) error {
	switch {
	case s.stands == standsJoins:
		s.say("This server is a member now, and the cluster's tokens work here too.")
		return s.signIn(ctx, "One of them for weg on this machine, or empty for none: ")
	case token == "":
		return nil
	}
	ok, err := s.signedIn(ctx, &heldSession{Token: token})
	if ok || err != nil {
		done.Token = token
		return err
	}
	s.say("This server has been started before and has its tokens already.")
	return s.signIn(ctx, "Administrator token of this server, or empty to leave zones and settings alone: ")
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
		z, err := createZone(ctx, client, n, nil)
		if err != nil {
			return err
		}
		done.Zones = append(done.Zones, z)
	}
	if s.zone != "" {
		z, err := createZone(ctx, client, s.zone, s.nsAddrs)
		if err != nil {
			return err
		}
		done.Zones = append(done.Zones, z)
	}
	return nil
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
		ok, err := s.yes(ctx, "Show the code another server joins this cluster with?")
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
	return s.p.Print(done, func(w io.Writer) error {
		var b strings.Builder
		if done.Server != "" {
			fmt.Fprintf(&b, "\nwegweiser is answering on %s, the web interface is on %s\n", done.Address, s.interfaceAt())
		}
		if done.Fingerprint != "" || s.open() {
			fmt.Fprint(&b, "Its certificate is its own until it is given another, so a browser warns once: weg certificate show\n")
		}
		if len(done.Zones) > 0 {
			fmt.Fprintf(&b, "It answers for %s\n", strings.Join(done.Zones, ", "))
		}
		if done.SignedIn != "" {
			fmt.Fprintf(&b, "weg is signed in for %s: weg zone list\n", done.SignedIn)
		}
		if done.Token != "" {
			fmt.Fprintf(&b, "\nAdministrator token, shown this once. It opens the web interface; keep it somewhere safe:\n\n    %s\n", done.Token)
		}
		if done.JoinCode != "" {
			fmt.Fprintf(&b, "\nCode for sudo weg setup on the other servers. Whoever holds it can join, so treat it like a password:\n\n    %s\n",
				done.JoinCode)
		}
		if done.Server != "" && !s.running {
			fmt.Fprintf(&b, "\nA firewall on this machine has to let in %s.\n"+
				"People sign in with accounts they have once a provider is added: weg idp add --help\n", s.ports())
		}
		_, err := io.WriteString(w, b.String())
		return err
	})
}

// open reports whether the interface is served to other machines.
func (s *setup) open() bool {
	host, _, err := net.SplitHostPort(s.after("api.listen", s.cfg.APIListen.Value))
	return err == nil && !isLoopback(host)
}

// interfaceAt is where a browser finds the interface.
func (s *setup) interfaceAt() string {
	if s.open() && strings.HasPrefix(s.server, "http://") && len(s.addresses) > 0 {
		if _, port, err := net.SplitHostPort(s.after("api.listen", s.cfg.APIListen.Value)); err == nil {
			return "https://" + net.JoinHostPort(s.addresses[0].Addr().String(), port)
		}
	}
	return s.server
}

// ports are what other machines need to reach.
func (s *setup) ports() string {
	_, dns, _ := net.SplitHostPort(s.dnsListen()) //nolint:errcheck // it was checked when it was answered
	list := []string{dns + "/udp", dns + "/tcp"}
	if s.open() {
		_, port, _ := net.SplitHostPort(s.after("api.listen", s.cfg.APIListen.Value)) //nolint:errcheck // as above
		list = append(list, port+"/tcp")
	}
	if at := s.after("cluster.advertise", ""); at != "" {
		_, port, _ := net.SplitHostPort(at) //nolint:errcheck // as above
		list = append(list, port+"/tcp from the other members")
	}
	return strings.Join(list, ", ")
}
