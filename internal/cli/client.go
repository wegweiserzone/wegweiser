package cli

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/buildinfo"
	"github.com/wegweiserzone/wegweiser/internal/config"
)

// Where a command finds the server when nothing on the command line says.
//
// The precedence is D11's: the flag, then the environment, then the server weg
// login was last used with (D69), then the address the server on this machine is
// told to listen on, by $WEG_API_LISTEN or its configuration file, then the
// default. Where a command is given a
// token, what weg login kept is left out: that server has a credential of its
// own, and this one may be another server's. The token is not among the
// things the configuration file may hold: a
// credential in /etc is readable by whoever can read /etc, and D5 keeps it in
// the environment for the same reason it keeps it off the command line.
const (
	// serverEnv names the environment variable holding the server address.
	serverEnv = "WEG_SERVER"
	// tokenEnv names the environment variable holding the API token. A token
	// belongs in the environment rather than on the command line, where every
	// other process on the machine can read it out of the process table.
	tokenEnv = "WEG_TOKEN"

	// defaultServer is where weg serve puts the API unless told otherwise.
	defaultServer = "http://127.0.0.1:8053"
)

// clientTimeout bounds a request. Generous, because an import carries a whole
// zone and the server writes it in one transaction.
const clientTimeout = 5 * time.Minute

// clientFlags are the settings every command that talks to a server takes.
type clientFlags struct {
	server string
	token  string
	// takesToken is whether the command sends a token it is given.
	takesToken bool

	// fingerprint is the key to trust when the chain is not verified (D55).
	fingerprint string

	// roots verifies the server's chain; nil is the system's. Tests inject one.
	roots *x509.CertPool

	// opts says where the sessions weg login opened are kept.
	opts *options
}

// register adds the flags to a command. They are persistent, so a command
// group declares them once and every subcommand inherits them.
func (f *clientFlags) register(cmd *cobra.Command) {
	f.takesToken = true
	cmd.PersistentFlags().StringVar(&f.server, "server", "",
		"address of the Wegweiser API (default $"+serverEnv+", the one weg login kept, or "+defaultServer+")")
	cmd.PersistentFlags().StringVar(&f.token, "token", "",
		"API token (default $"+tokenEnv+", or what weg login kept)")
	f.registerFingerprint(cmd.PersistentFlags())
}

// registerFingerprint adds --fingerprint to a set of flags.
func (f *clientFlags) registerFingerprint(flags *pflag.FlagSet) {
	flags.StringVar(&f.fingerprint, "fingerprint", "",
		"key fingerprint of the server's own certificate to trust (default $"+fingerprintEnv+")")
}

// registerServer adds --server alone, for a command that opens or ends a
// session rather than authenticating with one.
func (f *clientFlags) registerServer(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.server, "server", "",
		"address of the Wegweiser API (default $"+serverEnv+", the one weg login kept, or "+defaultServer+")")
	f.registerFingerprint(cmd.Flags())
}

// client builds a client for the configured server.
func (f *clientFlags) client() (*gen.ClientWithResponses, error) {
	server, opts, err := f.dial(clientTimeout)
	if err != nil {
		return nil, err
	}
	return gen.NewClientWithResponses(server, opts...)
}

// streamClient builds a client for a request that is meant to stay open.
func (f *clientFlags) streamClient() (*gen.Client, error) {
	server, opts, err := f.dial(0)
	if err != nil {
		return nil, err
	}
	return gen.NewClient(server, opts...)
}

// openClient builds a client for the one endpoint that needs no credential.
//
// Health is what a container runtime and a load balancer ask, and neither has
// anywhere to put a token, which is why /healthz is unauthenticated in the
// first place (docs/decisions/ D5). Requiring one here would make the check
// fail for a reason unrelated to health, which is the whole thing that
// endpoint exists to avoid.
func (f *clientFlags) openClient(timeout time.Duration) (*gen.ClientWithResponses, error) {
	server, check := f.address()
	rt, err := f.transport(server)
	if err != nil {
		return nil, err
	}
	return gen.NewClientWithResponses(server+basePath,
		gen.WithHTTPClient(advising{httpClient(rt, timeout), server, check}))
}

// address is where the server is, by the precedence of D11, and what to check
// when nothing answers there: the advice depends on which source named it.
func (f *clientFlags) address() (server, check string) {
	env, held, file := os.Getenv(serverEnv), f.opts.currentServer(), configuredServer()
	if f.givenToken() != "" {
		held = ""
	}
	switch {
	case f.server != "":
		server, check = f.server, "is it running, and is --server right?"
	case env != "":
		server, check = env, "is it running, and is $"+serverEnv+" right?"
	case held != "":
		server, check = held, "is it running? weg login kept this address; --server or $"+serverEnv+" names another."
	case file != "":
		server, check = file, "is it running? The address is api.listen from the configuration file, or $WEG_API_LISTEN."
	default:
		server, check = defaultServer, "is it running? Name another with --server or $"+serverEnv+"."
	}
	if !strings.Contains(server, "://") {
		// HTTPS, because the API speaks it everywhere but on the machine itself (D55).
		server = "https://" + server
		if isLoopback(hostOf(server)) {
			server = "http://" + strings.TrimPrefix(server, "https://")
		}
	}
	return strings.TrimSuffix(server, "/"), check
}

// givenToken is the token this command was given, if it takes one.
func (f *clientFlags) givenToken() string {
	if !f.takesToken {
		return ""
	}
	return firstNonEmpty(f.token, os.Getenv(tokenEnv))
}

// dial works out where the server is and how to authenticate to it.
func (f *clientFlags) dial(timeout time.Duration) (string, []gen.ClientOption, error) {
	server, check := f.address()
	rt, err := f.transport(server)
	if err != nil {
		return "", nil, err
	}

	// A token named for this command beats a session opened earlier, because
	// it is what the person meant just now (D52).
	var authenticate func(r *http.Request)
	if token := f.givenToken(); token != "" {
		authenticate = func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }
	} else {
		held, serr := f.opts.sessionAt(server, time.Now())
		if serr != nil {
			return "", nil, serr
		}
		authenticate = held.attach
	}

	return server + basePath, []gen.ClientOption{
		gen.WithHTTPClient(advising{httpClient(rt, timeout), server, check}),
		gen.WithRequestEditorFn(func(_ context.Context, r *http.Request) error {
			authenticate(r)
			return nil
		}),
	}, nil
}

// httpClient is the client every command sends through.
func httpClient(rt http.RoundTripper, timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: rt, CheckRedirect: noUpgrade}
}

// noUpgrade follows a redirect only where it came from: the same scheme and
// the same host and port. Go would follow any other, and carry the token or
// session along to a subdomain, or in the clear to http:// on the same host.
//
// The one from http:// to https:// on the same host is what a server gives a
// plain request from another machine (D55). Followed, every later run would
// send its token in the clear first, and against a certificate no root vouches
// for the request would fail as if no server had answered. Refused, it says
// which address to use, and the next run goes through the pin.
func noUpgrade(r *http.Request, via []*http.Request) error {
	prev := via[len(via)-1].URL
	if prev.Scheme == "http" && r.URL.Scheme == "https" && r.URL.Hostname() == prev.Hostname() {
		// A loopback address without a scheme is read as http:// again.
		alternative := ", or give the address without a scheme"
		if isLoopback(prev.Hostname()) {
			alternative = ""
		}
		return &declinedError{msg: fmt.Sprintf(
			"the server at http://%s answers HTTPS: use https://%s%s. "+
				"This request already went out unencrypted, with any token it carried",
			prev.Host, r.URL.Host, alternative)}
	}
	if r.URL.Scheme != prev.Scheme || r.URL.Host != prev.Host {
		return &declinedError{msg: fmt.Sprintf(
			"the server at %s://%s redirects to %s://%s, and weg does not follow, since its token or session "+
				"would go along. If that is the server meant, name it with --server",
			prev.Scheme, prev.Host, r.URL.Scheme, r.URL.Host)}
	}
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	return nil
}

// isLoopback says whether the host is this machine's own: localhost or a
// loopback address, where plain HTTP is still served (D55).
func isLoopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

// configuredServer is where the API on this machine is told to listen, or
// nothing when neither the environment nor a file says.
func configuredServer() string {
	if addr, ok := config.LocalAPIAddress(); ok {
		return addr
	}
	return ""
}

// basePath is where the API is mounted. It is repeated from internal/api
// rather than imported, because a client should not need the server to know
// where to knock.
const basePath = "/api/v1"

// firstNonEmpty returns the first value that is not empty.
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// apiError turns a problem document into an error a person can act on.
//
// The server answers RFC 9457, which carries a sentence saying what went wrong
// with this particular request. Reporting the status code alone would throw
// that away and leave the operator with "400".
func apiError(status int, body []byte) error {
	var p gen.Problem
	if err := json.Unmarshal(body, &p); err == nil && p.Detail != nil && *p.Detail != "" {
		// The detail alone. The title is the same for every request that
		// failed this way, and in front of the detail it mostly said the same
		// thing twice.
		return errors.New(*p.Detail)
	}
	if len(body) > 0 {
		return fmt.Errorf("the server answered %d: %s", status, strings.TrimSpace(string(body)))
	}
	return fmt.Errorf("the server answered %d", status)
}

// advising is the HTTP client every command talks through. A request that
// reaches no server comes back as advice, because the dial error underneath
// says what failed and nothing about what to do.
type advising struct {
	client *http.Client
	server string
	check  string
}

// Do sends the request. An interrupt stays what it is, so that Execute still
// recognises it.
func (a advising) Do(r *http.Request) (*http.Response, error) {
	// Says it is weg, so that what it changes is recorded as the command's
	// doing rather than the API's.
	r.Header.Set("User-Agent", "weg/"+buildinfo.Get().Version)
	resp, err := a.client.Do(r) //nolint:gosec // G704: the server the operator named is where weg is meant to go
	var declined *declinedError
	if errors.As(err, &declined) {
		// The server did answer; it is its key or its redirect that is
		// refused, and the message says what to do about that.
		return nil, declined
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		return nil, fmt.Errorf("no Wegweiser server answered at %s (%s): %s",
			a.server, why(err), a.check)
	}
	return resp, err
}

// why is the part of a transport failure a person can act on.
func why(err error) string {
	var dnsErr *net.DNSError
	var netErr net.Error
	var urlErr *url.Error
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	case errors.As(err, &dnsErr):
		return dnsErr.Err
	case errors.As(err, &netErr) && netErr.Timeout():
		return "no answer in time"
	case errors.As(err, &urlErr):
		return urlErr.Err.Error()
	}
	return err.Error()
}
