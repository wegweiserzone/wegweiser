package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/wegweiserzone/wegweiser/internal/api"
	"github.com/wegweiserzone/wegweiser/internal/apply"
	"github.com/wegweiserzone/wegweiser/internal/certs"
	"github.com/wegweiserzone/wegweiser/internal/cli/output"
	"github.com/wegweiserzone/wegweiser/internal/cluster"
	"github.com/wegweiserzone/wegweiser/internal/config"
	"github.com/wegweiserzone/wegweiser/internal/dns"
	"github.com/wegweiserzone/wegweiser/internal/findings"
	"github.com/wegweiserzone/wegweiser/internal/metrics"
	"github.com/wegweiserzone/wegweiser/internal/proxy"
	"github.com/wegweiserzone/wegweiser/internal/publish"
	"github.com/wegweiserzone/wegweiser/internal/store/sqlite"
	"github.com/wegweiserzone/wegweiser/internal/stream"
	"github.com/wegweiserzone/wegweiser/internal/traffic"
	"github.com/wegweiserzone/wegweiser/internal/trends"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// drainTimeout is how long a shutdown waits for the queries already in flight.
// They are answered from memory and take microseconds, so this is a bound on a
// failure rather than on the ordinary case.
const drainTimeout = 5 * time.Second

// trendEvery is how often the registry is read into the trends, the finest
// round of D59. A variable so that a test does not wait ten seconds a point.
var trendEvery = 10 * time.Second

// serveFlags are the bootstrap settings weg serve takes on the command line.
//
// They are the strongest of the four sources: a flag beats an environment
// variable, which beats the file, which beats the built-in default
// (docs/decisions/ D11). Which of them a value came from is carried through
// to `weg config show`, so an operator can see why rather than guess.
type serveFlags struct {
	config     string
	listen     string
	apiListen  string
	ui         bool
	database   string
	udpSize    uint16
	tcpClients int
	transfers  int
	logLevel   string
}

// asFlags reads what the command line actually said. A flag nobody typed is
// nil, which is what lets the sources below it be heard.
func (f *serveFlags) asFlags(c *cobra.Command) config.Flags {
	var out config.Flags
	if c.Flags().Changed("listen") {
		out.DNSListen = &f.listen
	}
	if c.Flags().Changed("api-listen") {
		out.APIListen = &f.apiListen
	}
	if c.Flags().Changed("ui") {
		out.APIUI = &f.ui
	}
	if c.Flags().Changed("db") {
		out.Database = &f.database
	}
	if c.Flags().Changed("udp-response-size") {
		out.UDPResponseSize = &f.udpSize
	}
	if c.Flags().Changed("max-tcp-clients") {
		out.MaxTCPClients = &f.tcpClients
	}
	if c.Flags().Changed("max-transfers") {
		out.MaxTransfers = &f.transfers
	}
	if c.Flags().Changed("log-level") {
		out.LogLevel = &f.logLevel
	}
	return out
}

// serveStatus is what the server reports once it is answering. It is a value
// rather than a log line because --output json has to produce something a
// script can read.
type serveStatus struct {
	Address    string `json:"address"`
	APIAddress string `json:"apiAddress"`
	Database   string `json:"database"`
	Zones      int    `json:"zones"`
	Records    int    `json:"records"`
	// Cluster is set when this node has a cluster section, member or not yet.
	Cluster *memberStatus `json:"cluster,omitempty"`
}

// memberStatus is this node's place in a cluster, as far as it knows at start.
type memberStatus struct {
	Member    string `json:"member"`
	Advertise string `json:"advertise"`
	// Replicating is false for a node that has a cluster section and has not
	// started or joined a cluster yet: it is an ordinary server until then.
	Replicating bool `json:"replicating"`
	// RaftDir is what a repair removes, with the database
	// (docs/decisions/d29-a-node-that-cannot-apply.md).
	RaftDir string `json:"raftDir"`
}

// newServeCommand runs the DNS server.
func newServeCommand(opts *options) *cobra.Command {
	var f serveFlags
	var join joinFlags
	var resetCertificate bool
	var firstToken string

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Answer DNS queries from a database",
		Long: "Run the authoritative DNS server.\n\n" +
			"The database is the source of truth; what the server answers from is\n" +
			"an in-memory snapshot built from it at startup. Port 53 needs\n" +
			"CAP_NET_BIND_SERVICE, not root.",
		Args:                  usageArgs(cobra.NoArgs),
		DisableFlagsInUseLine: true,
		Example: "  weg serve\n" +
			"  weg serve --listen 127.0.0.1:5353 --db ./wegweiser.db\n" +
			"  weg serve --output json\n" +
			"  weg serve --join 192.0.2.1:8054 --role nonvoter",

		RunE: func(c *cobra.Command, _ []string) error {
			cfg, err := config.Load(f.config, f.asFlags(c))
			if err != nil {
				return err
			}
			join.fromEnv(c.Flags().Changed)
			if jerr := join.check(cfg); jerr != nil {
				return jerr
			}
			if raw := os.Getenv(resetCertificateEnv); raw != "" && !c.Flags().Changed("reset-certificate") {
				if resetCertificate, err = config.ParseBool(raw); err != nil {
					return fmt.Errorf("$%s: %w", resetCertificateEnv, err)
				}
			}
			if raw := os.Getenv(firstTokenEnv); raw != "" && !c.Flags().Changed("first-token-hash") {
				firstToken = raw
			}
			var first *api.TokenHash
			if firstToken != "" {
				h, herr := api.ParseTokenHash(firstToken)
				if herr != nil {
					return fmt.Errorf("--first-token-hash (%s): %w", firstTokenEnv, herr)
				}
				first = &h
			}
			return runServe(c.Context(), opts, cfg, join, resetCertificate, first)
		},
	}

	registerServeFlags(cmd, &f)
	cmd.Flags().StringVar(&join.addr, "join", "",
		"join the cluster of the member at this cluster port; ignored once this node is a member")
	cmd.Flags().StringVar(&join.role, "role", string(cluster.RoleVoter),
		"what to join as: "+string(cluster.RoleVoter)+" or "+string(cluster.RoleNonvoter))
	registerFlagCompletion(cmd, "role", completeStatic(string(cluster.RoleVoter), string(cluster.RoleNonvoter)))
	cmd.Flags().BoolVar(&resetCertificate, "reset-certificate", false,
		"put a new self-signed API certificate in place of stored certificate state this member "+
			"cannot start with; kept state is left alone ("+resetCertificateEnv+")")
	cmd.Flags().StringVar(&firstToken, "first-token-hash", "",
		"hash of an administrator token made elsewhere, for a first start that is to print none: its first "+
			"12 characters, a colon and its SHA-256; ignored once there is a token ("+firstTokenEnv+")")
	return cmd
}

// resetCertificateEnv stands in for --reset-certificate, so that a service is
// reset through its environment (docs/decisions/d58-a-member-is-changed-through-its-own-start.md).
const resetCertificateEnv = "WEG_RESET_CERTIFICATE"

// firstTokenEnv stands in for --first-token-hash, for the same reason.
const firstTokenEnv = "WEG_FIRST_TOKEN_HASH" //nolint:gosec // G101: the name of a variable

// resetCertificateState is --reset-certificate: a new self-signed certificate
// in place of state this member cannot start with, and a refusal for a
// database no member has run on.
func resetCertificateState(ctx context.Context, st *sqlite.Store, cfg *config.Config, log *slog.Logger) error {
	replaced, err := certs.Reset(ctx, st, cfg.APIListen.Value, time.Now)
	switch {
	case errors.Is(err, certs.ErrNothingStored):
		path, aerr := filepath.Abs(cfg.Database.Value)
		if aerr != nil {
			path = cfg.Database.Value
		}
		return fmt.Errorf("--reset-certificate (%s): %s holds no certificate, so no member has run on it; "+
			"a reset belongs in the start of the service itself, with its configuration and environment",
			resetCertificateEnv, path)
	case err != nil:
		return err
	case replaced:
		log.Warn("API certificate reset to a new self-signed one; clients that pinned the old key have to trust this one")
	default:
		// A variable left in a drop-in is harmless, so this is no warning.
		log.Info("--reset-certificate (" + resetCertificateEnv + ") found a certificate this member can start with " +
			"and kept it")
	}
	return nil
}

// registerServeFlags declares the settings a command line may set. The
// defaults shown in --help are the ones config.Load falls back to, so what a
// person reads there is what they get.
func registerServeFlags(cmd *cobra.Command, f *serveFlags) {
	cmd.Flags().StringVar(&f.config, "config", "",
		"path to the configuration file (default "+config.DefaultPath+", or $"+config.PathEnv+")")
	cmd.Flags().StringVarP(&f.listen, "listen", "l", config.Defaults.DNSListen,
		"address to answer queries on, as host:port")
	cmd.Flags().StringVar(&f.apiListen, "api-listen", config.Defaults.APIListen,
		"address to serve the HTTP API and the web interface on")
	cmd.Flags().BoolVar(&f.ui, "ui", config.Defaults.APIUI,
		"serve the web interface; --ui=false serves only the API")
	cmd.Flags().StringVar(&f.database, "db", config.Defaults.Database,
		"path to the SQLite database")
	cmd.Flags().Uint16Var(&f.udpSize, "udp-response-size", config.Defaults.UDPResponseSize,
		"largest UDP response to send, whatever a client advertises")
	cmd.Flags().IntVar(&f.transfers, "max-transfers", config.Defaults.MaxTransfers,
		"how many zone transfers may run at once (0 for the built-in default, negative for no bound)")
	cmd.Flags().IntVar(&f.tcpClients, "max-tcp-clients", config.Defaults.MaxTCPClients,
		"connections to answer at once; 0 takes the default, a negative number removes the bound")
	cmd.Flags().StringVar(&f.logLevel, "log-level", config.Defaults.LogLevel,
		"how loudly to report: "+strings.Join(config.LogLevels, ", "))

	registerFlagCompletion(cmd, "log-level", completeStatic(config.LogLevels...))
}

// runServe is the startup order of architecture §4, in order: open the
// store, build the snapshot, bind the sockets, start the API, and only then say
// anything. Serving before the snapshot is complete would mean answering
// NXDOMAIN for zones this host is supposed to hold, which is worse than not
// answering at all, and reporting ready before the API is up would tell a
// supervisor the control plane exists when it does not.
func runServe(
	ctx context.Context, opts *options, cfg *config.Config, join joinFlags, resetCertificate bool,
	firstToken *api.TokenHash,
) (err error) {
	if rerr := refuseLoneMember(cfg); rerr != nil {
		return rerr
	}
	st, err := sqlite.Open(ctx, sqlite.Options{Path: cfg.Database.Value})
	if err != nil {
		return err
	}
	// Registered first so it runs last: the store outlives everything that
	// reads it, including a shutdown that is still draining.
	defer func() { err = errors.Join(err, st.Close()) }()

	if merr := st.Migrate(ctx); merr != nil {
		return fmt.Errorf("bring the database up to date: %w", merr)
	}

	p := opts.Printer()
	log := newLogger(p, cfg.LogLevel.Value)
	report := faultReporter(log)

	// Before anything else in the start uses the database, so that a reset
	// refused there has changed nothing in it but what opening it did.
	if resetCertificate {
		if rerr := resetCertificateState(ctx, st, cfg, log); rerr != nil {
			return rerr
		}
	}

	met := metrics.New()
	tail := stream.NewHub(stream.Options{})

	// Who asks for what, over the last day (D62). It asks the server which
	// zone covers a name, and the server is built with its observer in it.
	var srv *dns.Server
	asked, err := traffic.New(func(n zone.Name) (zone.Name, bool) { return srv.Snapshot().Covering(n) }, time.Now)
	if err != nil {
		return err
	}

	// A node with a cluster section listens on its cluster port from here on,
	// and its writes go through the member that serves there once it is one
	// (docs/decisions/d44-starting-and-joining.md).
	var port *clusterPort
	if cfg.Cluster != nil {
		if port, err = openClusterPort(ctx, cfg.Cluster, st, log); err != nil {
			return err
		}
		defer func() { err = errors.Join(err, port.mux.Close()) }()
	}

	// The applier tells the publisher what every batch changed, and the
	// publisher holds the query path that the applier's history feeds, so one
	// of the two is built first and reaches the other late. Nothing is applied
	// before pub is set below, and what the store held before then is read by
	// the first load in any case.
	var pub *publish.Publisher

	// Reverse automation is on unless a zone says otherwise; see [apply.Options].
	applyOpts := apply.Options{
		OnApplied: func(ctx context.Context, done apply.Applied) { pub.Applied(ctx, done) },
		OnWrite:   func(s apply.Spent) { met.ObserveWrite(s.Queue, s.Log, s.Work) },
	}
	if port != nil {
		applyOpts.Replication = port.repl
	}
	applier, err := apply.New(st, applyOpts)
	if err != nil {
		return err
	}
	met.SetOldestWriteSource(applier.Oldest)

	srv = dns.NewServer(dns.Config{
		Addr:          cfg.DNSListen.Value,
		Limits:        dns.Limits{MaxUDPResponse: cfg.UDPResponseSize.Value},
		MaxTCPClients: cfg.MaxTCPClients.Value,
		MaxTransfers:  cfg.MaxTransfers.Value,
		OnError:       report,
		// An incremental transfer replays the journal; everything else the
		// server answers comes out of the snapshot (invariant 2).
		// Keys and cookie secrets are copied from the store with everything
		// else the query path holds, when the publisher first loads.
		History: applier,
		// The consumers of the one hook. Composing them is the wiring's job:
		// the query path answers queries and does not know what anybody wants
		// to count or watch (architecture §2.9).
		Observe: func(ev dns.Event) {
			met.Observe(ev)
			tail.Observe(ev)
			asked.Observe(ev)
		},
	})

	// What the load gauge reads. The server holds the state and the metrics
	// hold the scrape, and neither can be built before the other without this.
	met.SetLoadSource(srv.UnderLoad)

	// Every publish goes through the pair rather than through the server, so
	// that what the metrics report is what queries are actually answered from,
	// including the first one, which no write is responsible for.
	snapshots := &observedSnapshots{server: srv, metrics: met}

	probes := dns.ProbeConfig{
		Snapshots: srv,
		OnError:   report, Observe: met.ObserveProbe, Forget: met.ForgetProbe,
	}
	if port != nil {
		probes.Asking = port.repl.Leads
	}
	prober := dns.NewProber(probes)
	notifier := dns.NewNotifier(dns.NotifyConfig{
		OnError: report,
		// Two consumers of one stream of steps: the metrics count them, and
		// the prober schedules from them. Asking a secondary what it holds means
		// something a moment after it has answered a notification, or been given
		// up on (docs/decisions/, D36, D73).
		Observe: func(ev dns.NotifyEvent) {
			met.ObserveNotify(ev)
			prober.Notified(ev)
		},
	})

	// What the query path answers from, and every list and secret it keeps
	// beside that, is copied out of the store here and again after each batch
	// that touches it, whichever way the batch arrived (docs/decisions/, D41).
	proxies := new(proxy.List)
	pub, err = publish.New(publish.Config{
		Store:     st,
		Snapshots: snapshots,
		Transfers: srv,
		Keyring:   keyPublishers{server: srv, notifier: notifier},
		Notify:    notifyPublishers{notifier: notifier, prober: prober},
		Cookies:   srv,
		Resolvers: srv,
		Proxies:   proxies,
		OnError:   report,
	})
	if err != nil {
		return err
	}

	if lerr := pub.Load(ctx); lerr != nil {
		return lerr
	}

	// The member comes up after the first load, so that what it applies on
	// the way in reaches a query path that already holds everything else. A
	// node that joins waits here until the log has reached it, so that it
	// never answers from an empty database.
	var node *cluster.Node
	if port != nil {
		node, err = startMember(ctx, cfg.Cluster, port, join, st, applier, pub, met, log, report)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, node.Close()) }()
	}
	// A member's credentials and secrets are the cluster's, and arrive in its
	// log. Only a node that is no member mints its own.
	replicating := node != nil && node.Replicating()

	// A cookie is a hash under a secret this installation minted, so the first
	// start is where it comes into existence, and every hour after that is a
	// rotation. The minted secret reaches the query path the way every other
	// write does.
	if !replicating {
		if _, _, rerr := applier.RotateCookieSecrets(ctx); rerr != nil {
			return fmt.Errorf("mint the cookie secret: %w", rerr)
		}
		// A browser session is sealed under a key minted the same way, for the
		// same reason (docs/decisions/d51-accounts-come-from-an-identity-provider.md).
		if _, _, rerr := applier.RotateSessionKeys(ctx); rerr != nil {
			return fmt.Errorf("mint the session key: %w", rerr)
		}
	}

	if nerr := notifier.Start(); nerr != nil {
		return nerr
	}
	defer func() { err = errors.Join(err, stopNotifier(notifier)) }()

	if perr := prober.Start(); perr != nil {
		return perr
	}
	defer func() { err = errors.Join(err, stopProber(prober)) }()

	// The secrets turn over for as long as the server runs. Stopped before the
	// store closes, because they are written through it.
	rotations, stopRotating := context.WithCancel(ctx)
	var rotating sync.WaitGroup
	rotating.Go(func() {
		rotate(rotations, "the cookie secret", apply.CookieRotation, func(ctx context.Context) (time.Time, error) {
			secrets, _, rerr := applier.RotateCookieSecrets(ctx)
			return secrets.RotatedAt, rerr
		}, report)
	})
	rotating.Go(func() {
		rotate(rotations, "the session key", apply.SessionRotation, func(ctx context.Context) (time.Time, error) {
			keys, _, rerr := applier.RotateSessionKeys(ctx)
			return keys.RotatedAt, rerr
		}, report)
	})
	defer func() {
		stopRotating()
		rotating.Wait()
	}()

	if serr := srv.Start(); serr != nil {
		return serr
	}
	defer func() { err = errors.Join(err, shutdown(srv)) }()

	// An interface holding a nil node is not a nil interface, and the API
	// tells "no cluster section" from "a member" by exactly that.
	var member api.Cluster
	if node != nil {
		member = node
	}
	// The certificate the API answers under, made on a first start and kept in
	// the node-local settings (D55).
	certManager, err := certs.Open(ctx, st, cfg.APIListen.Value, time.Now)
	if err != nil {
		return err
	}
	met.SetCertificateSource(func() time.Time { return certManager.Current().NotAfter })
	cert := certManager.Current()
	log.Info("API certificate", "source", string(cert.Source), "fingerprint", cert.Fingerprint, "expires", cert.NotAfter)

	// What the server did, kept for a year (D59). Stopped before the store
	// closes and waited for, because what is still open is written on the
	// way out.
	recorder, err := trends.Open(ctx, st)
	if err != nil {
		return err
	}
	// What is wrong in them, judged on every point (D60).
	watcher, err := findings.Open(ctx, st)
	if err != nil {
		return err
	}
	met.SetFindingsSource(func() []metrics.Active {
		open := watcher.Active()
		out := make([]metrics.Active, len(open))
		for i := range open {
			out[i] = metrics.Active{Rule: open[i].Rule, Severity: open[i].Severity}
		}
		return out
	})
	raftDir := ""
	if cfg.Cluster != nil {
		raftDir = cfg.Cluster.Dir
	}
	recording, stopRecording := context.WithCancel(ctx)
	observe := func(at time.Time, p trends.Point) {
		if oerr := watcher.Observe(recording, at, p); oerr != nil && recording.Err() == nil {
			report(oerr)
		}
	}
	var recorded sync.WaitGroup
	recorded.Go(func() {
		recorder.Run(recording, trendEvery, met.Cumulative, trends.Files(cfg.Database.Value, raftDir),
			asked.TakeZones, observe, report)
	})
	recorded.Go(func() { asked.Run(recording) })
	defer func() {
		stopRecording()
		recorded.Wait()
	}()

	apiSrv, handler, err := api.New(api.Config{
		Store:       st,
		Applier:     applier,
		Snapshots:   snapshots,
		Notifier:    notifyPublishers{notifier: notifier, prober: prober},
		Secondaries: prober,
		Cluster:     member,
		Certs:       certManager,
		Trends:      recorder,
		Findings:    watcher,
		Traffic:     asked,
		Proxies:     proxies,
		Metrics:     met,
		Stream:      tail,
		UI:          cfg.APIUI.Value,
		OnError:     report,
	})
	if err != nil {
		return err
	}
	// Registered before the listener, so it runs after it: what the API is
	// holding is written out once nothing more can arrive.
	defer func() { err = errors.Join(err, apiSrv.Close()) }()

	// A member takes the writes the others forward to it on its cluster port,
	// for whenever it leads (docs/decisions/d40-a-write-reaches-the-leader.md).
	if node != nil {
		fwdSrv := &http.Server{Handler: apiSrv.Forwarded(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
		go func() {
			if serr := fwdSrv.Serve(port.mux.Listener(cluster.StreamForward)); serr != nil &&
				!errors.Is(serr, http.ErrServerClosed) {
				report(fmt.Errorf("serve forwarded writes: %w", serr))
			}
		}()
		defer func() {
			drain, cancel := context.WithTimeout(context.WithoutCancel(ctx), drainTimeout)
			defer cancel()
			err = errors.Join(err, fwdSrv.Shutdown(drain))
		}()
	}

	apiListener, lerr := new(net.ListenConfig).Listen(ctx, "tcp", cfg.APIListen.Value)
	if lerr != nil {
		return fmt.Errorf("listen on %s for the API: %w", cfg.APIListen.Value, lerr)
	}

	// The first start mints an administrator token and shows it once. What is
	// stored is its hash, so this is the only moment it exists in readable
	// form (docs/decisions/ D5), and it comes after everything that can still
	// fail: a start that ends here would take the token with it. A member never
	// does: a token it minted would be one the cluster never issued
	// (docs/decisions/ D32).
	var secret string
	if !replicating {
		if secret, err = api.EnsureBootstrapToken(ctx, st, applier, time.Now(), firstToken); err != nil {
			return errors.Join(err, apiListener.Close())
		}
	}

	httpSrv := &http.Server{
		Handler: certs.Redirecting(handler, proxies, api.HealthPath),
		// A request that never finishes arriving is how a connection is held
		// open for free.
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       api.RequestTimeout,
		IdleTimeout:       2 * time.Minute,
		// A connection keeps what its last request began with for as long as it
		// is open, and nobody has to have signed in for that.
		MaxHeaderBytes: 64 << 10,
	}
	httpSrv.RegisterOnShutdown(tail.Close)
	go func() {
		if serr := httpSrv.Serve(certs.Listen(apiListener, certManager.TLSConfig())); serr != nil && !errors.Is(serr, http.ErrServerClosed) {
			report(serr)
		}
	}()
	defer func() {
		drain, cancel := context.WithTimeout(context.WithoutCancel(ctx), drainTimeout)
		defer cancel()
		err = errors.Join(err, httpSrv.Shutdown(drain))
	}()

	// ACME orders and renews the certificate when it is set up, answering the
	// challenges through the API (D55). Stopped before anything it writes
	// through, and waited for: an order cancelled by the shutdown still takes
	// its records away.
	ordering, stopOrdering := context.WithCancel(ctx)
	var acme sync.WaitGroup
	acme.Go(func() { certManager.Run(ordering, apiSrv.ACMEPresenter(), report) })
	defer func() {
		stopOrdering()
		acme.Wait()
	}()

	// What the first load built, which is what the server is answering from.
	first := snapshots.Snapshot()
	status := serveStatus{
		Address:    srv.Addr().String(),
		APIAddress: apiListener.Addr().String(),
		Database:   cfg.Database.Value,
		Zones:      first.Zones(),
		Records:    first.Records(),
	}
	if port != nil {
		status.Cluster = &memberStatus{
			Member: port.id, Advertise: cfg.Cluster.Advertise.Value,
			Replicating: replicating, RaftDir: cfg.Cluster.Dir,
		}
	}
	apiURL := apiURLFor(status.APIAddress)
	where := "the API is on " + apiURL
	if cfg.APIUI.Value {
		where = "the API and the web interface are on " + apiURL
	}
	if err := p.Print(status, func(w io.Writer) error {
		if _, werr := fmt.Fprintf(w, "weg is answering on %s — %s from %s\n%s\n",
			status.Address, zonesAndRecords(status.Zones, status.Records), status.Database, where); werr != nil {
			return werr
		}
		return printMemberStatus(w, status.Cluster)
	}); err != nil {
		return err
	}
	if secret != "" {
		// Shown as the line that puts it to use, because the next thing
		// anybody types is a weg command in another shell. Still once: the
		// secret is in this output a single time, whatever else it says.
		use := tokenEnv + "=" + secret
		if apiURL != defaultServer {
			use = serverEnv + "=" + apiURL + " " + use
		}
		fmt.Fprintf(p.ErrOut(),
			"weg: this is the first start. The administrator token is shown once, as the\n"+
				"line that hands it to weg in another shell:\n\n    export %s\n\n"+
				"Store it now; only its hash is kept.\n", use)
		if cfg.APIUI.Value {
			fmt.Fprintf(p.ErrOut(), "The web interface at %s signs in with it too.\n", apiURL)
		}
	}

	<-ctx.Done()
	log.Info("stopping, draining the queries in flight")

	// A clean stop is a success. Returning the cancellation would make every
	// SIGTERM look like a failure to whatever supervises the process. The
	// listeners are brought down by the deferred shutdowns above, in the
	// reverse of the order they came up.
	return nil
}

// apiURLFor is the URL the API listening at addr is reached at, as weg and a
// browser take it: plain HTTP on the machine itself, where it is still served,
// and HTTPS everywhere else (D55). An API on every address is named by its
// loopback one, which is where the next command most likely runs, and which
// needs no pin. That is 127.0.0.1 whichever family addr names: Go binds every
// wildcard address dual-stack and reports it as [::], and a host without IPv6
// has no ::1 to offer.
func apiURLFor(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "https://" + addr
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		return "http://" + net.JoinHostPort("127.0.0.1", port)
	}
	if isLoopback(host) {
		return "http://" + addr
	}
	return "https://" + addr
}

// shutdown stops the DNS server, giving the queries in flight a deadline of
// their own: the context that got us here is already cancelled.
// rotate keeps a secret turning over for as long as the server runs: the
// cookie secret, or the key browser sessions are sealed under.
//
// It sleeps until the pair it holds is due rather than on a cadence of its
// own, so the schedule is the one in the database and a restart does not push
// the next rotation a whole period out. A failed rotation is reported and
// retried shortly: the secret in force stays valid, so there is nothing urgent
// about it, and what was handed out under it keeps working meanwhile.
func rotate(
	ctx context.Context, what string, every time.Duration,
	turn func(context.Context) (time.Time, error), report func(error),
) {
	const retry = time.Minute

	for {
		wait := retry
		// A rotation is a setting written through the applier, so the new
		// secret reaches whatever holds a copy the way every other change does.
		rotatedAt, err := turn(ctx)
		switch {
		case errors.Is(err, cluster.ErrNotLeader), errors.Is(err, cluster.ErrBehind),
			errors.Is(err, cluster.ErrRemoved):
			// Rotating publishes a fact to every client, so in a cluster the
			// leader does it alone (docs/decisions/d41-what-follows-applying-a-batch.md),
			// and a member that has left the cluster has said why already.
		case err != nil:
			report(fmt.Errorf("rotate %s: %w", what, err))
		default:
			wait = max(time.Until(rotatedAt.Add(every)), retry)
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// keyPublishers hands a new keyring to everything that holds one: the query
// path verifies signatures with it, and the notifier signs with it.
type keyPublishers struct {
	server   *dns.Server
	notifier *dns.Notifier
}

// SetKeys implements [publish.Keyring].
func (k keyPublishers) SetKeys(ring dns.Keyring) {
	k.server.SetKeys(ring)
	k.notifier.SetKeys(ring)
}

// notifyPublishers hands a new notify list to everything that holds one. The
// list is who is told a zone changed and who is asked what they hold: D36 takes
// the second from the first rather than adding a list to keep in step with it.
type notifyPublishers struct {
	notifier *dns.Notifier
	prober   *dns.Prober
}

// Notify implements [api.Notifier].
func (n notifyPublishers) Notify(snap *dns.Snapshot, apex zone.Name) {
	n.notifier.Notify(snap, apex)
}

// SetTargets implements [publish.NotifyList].
func (n notifyPublishers) SetTargets(targets []dns.NotifyTarget) {
	n.notifier.SetTargets(targets)
	n.prober.SetTargets(targets)
}

// stopNotifier gives the notifier the same grace a shutdown gives the server.
func stopNotifier(n *dns.Notifier) error {
	ctx, cancel := context.WithTimeout(context.Background(), drainTimeout)
	defer cancel()
	return n.Close(ctx)
}

// stopProber gives the prober the same grace a shutdown gives the server.
func stopProber(p *dns.Prober) error {
	ctx, cancel := context.WithTimeout(context.Background(), drainTimeout)
	defer cancel()
	return p.Close(ctx)
}

func shutdown(srv *dns.Server) error {
	ctx, cancel := context.WithTimeout(context.Background(), drainTimeout)
	defer cancel()
	return srv.Shutdown(ctx)
}

// newLogger returns the logger the running server reports through.
func newLogger(p *output.Printer, level string) *slog.Logger {
	opts := &slog.HandlerOptions{Level: logLevel(level)}
	if p.Format() == output.FormatText {
		return slog.New(slog.NewTextHandler(p.ErrOut(), opts))
	}
	return slog.New(slog.NewJSONHandler(p.ErrOut(), opts))
}

// logLevel turns the configured name into a level. The name has already been
// checked against the list, so anything else here is a programming error and
// info is the safe thing to be wrong with.
func logLevel(name string) slog.Level {
	switch name {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// faultReporter adapts the OnError hook that the server and the API take to
// the logger.
//
// The hook is called from every reader goroutine there is. A handler is safe
// for concurrent use and serialises its own writes, which is what this used to
// need a mutex for: two goroutines writing to one file without one is a data
// race, not merely untidy output.
func faultReporter(log *slog.Logger) func(error) {
	return func(err error) {
		if err != nil {
			log.Error(err.Error())
		}
	}
}

// observedSnapshots publishes a snapshot to the data plane and tells the
// metrics what is now being answered from.
type observedSnapshots struct {
	server  *dns.Server
	metrics *metrics.Metrics
}

func (o *observedSnapshots) Snapshot() *dns.Snapshot { return o.server.Snapshot() }

func (o *observedSnapshots) SetSnapshot(snap *dns.Snapshot) {
	o.server.SetSnapshot(snap)
	o.metrics.SetSnapshot(snap, time.Now())
}
