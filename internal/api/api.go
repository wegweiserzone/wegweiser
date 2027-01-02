// Package api is the HTTP interface every Wegweiser client speaks.
//
// The web interface and the weg command line are both clients of it, and
// neither reaches the database any other way (architecture invariant 1). What
// the API accepts is described in openapi.yaml, which is the source of truth:
// the models, the server interface and the client in gen/ are all generated
// from it, so an endpoint that is not written down there does not exist.
package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/wegweiserzone/wegweiser/internal/activity"
	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/apply"
	"github.com/wegweiserzone/wegweiser/internal/buildinfo"
	"github.com/wegweiserzone/wegweiser/internal/certs"
	"github.com/wegweiserzone/wegweiser/internal/cluster"
	"github.com/wegweiserzone/wegweiser/internal/dns"
	"github.com/wegweiserzone/wegweiser/internal/findings"
	"github.com/wegweiserzone/wegweiser/internal/metrics"
	"github.com/wegweiserzone/wegweiser/internal/proxy"
	"github.com/wegweiserzone/wegweiser/internal/store"
	"github.com/wegweiserzone/wegweiser/internal/stream"
	"github.com/wegweiserzone/wegweiser/internal/traffic"
	"github.com/wegweiserzone/wegweiser/internal/trends"
	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// basePath is where the API is mounted. It carries its version, so that a
// second one can exist beside it rather than instead of it.
const basePath = "/api/v1"

// healthPath is the one endpoint that needs no credential.
const healthPath = "/healthz"

// HealthPath is where a health check finds healthPath, the one route the
// listener answers over plain HTTP from anywhere (D55).
const HealthPath = basePath + healthPath

// RequestTimeout bounds how long a request may occupy a handler, and how long it
// may take to arrive. Every read this API makes is one indexed query, so a
// request that reaches this has hit something pathological rather than something
// slow.
const RequestTimeout = 30 * time.Second

// importTimeout is what an import gets instead. It writes a whole zone, and
// one of a hundred thousand records keeps a cluster busy for longer than any
// other request may take. `weg` waits as long.
const importTimeout = 5 * time.Minute

// maxRequestBody is the largest body accepted. A record is a line of text and a
// zone is a handful of fields; anything larger is a mistake or an attempt to
// make the server hold something for a while.
const maxRequestBody = 1 << 20 // 1 MiB

// maxImportBody is what a zonefile may be. A record is a line, so a zone of a
// hundred thousand records is a few megabytes and the ordinary limit would
// refuse every migration worth making. It is still a limit: what the file
// *becomes* is bounded separately, because thirty octets of $GENERATE expand
// to millions of records.
const maxImportBody = 32 << 20 // 32 MiB

// Snapshots is the data plane, as far as the API needs to know about it: what
// is being answered from. A *dns.Server is one.
//
// The API only reads it. What is answered from next is published by whatever
// applied the change, on every node, and a handler is not that
// (docs/decisions/d41-what-follows-applying-a-batch.md).
type Snapshots interface {
	Snapshot() *dns.Snapshot
}

// Notifier tells the secondaries that a zone has a new version. A
// *dns.Notifier is one. Who they are is copied from the store beside
// everything else the query path holds, not by the API.
type Notifier interface {
	Notify(snap *dns.Snapshot, apex zone.Name)
}

// Secondaries reports where each secondary stands on each zone, as the probes
// have found it. A *dns.Prober is one.
//
// It is optional. A server running without one knows nothing about any
// secondary and says so by having nothing to report, which is the same answer
// a server whose notify list is empty gives.
type Secondaries interface {
	Standing() []dns.ProbeStanding
}

// Cluster is this node's member of a cluster, as far as the API acts on it. A
// *cluster.Node is one.
//
// Of the cluster itself the API learns two things, whether this member leads
// and where the leader is, which is what forwarding a write takes
// (docs/decisions/d40-a-write-reaches-the-leader.md).
type Cluster interface {
	// Init starts a cluster with this node as its only member. The API runs
	// it with no write in flight, which is what it asks of its caller.
	Init(ctx context.Context) error
	// Member is the identifier this node is a member by, and the address the
	// others reach it at.
	Member() (id, addr string)
	// Status is what this member knows of the cluster and of itself.
	Status(ctx context.Context) (cluster.Status, error)
	// Replicating reports whether this node is a member of a cluster yet.
	Replicating() bool
	// Following says how closely this member follows its leader, false on
	// one that has left (docs/decisions/d61-every-member-says-how-closely-it-follows.md).
	Following() (cluster.Following, bool)
	// IsLeader reports whether this member leads.
	IsLeader() bool
	// Leader names the member leading, empty while none is.
	Leader() (id, addr string)
	// Remove takes a member out of the cluster. Only the leader can.
	Remove(id string) error
	// Left says why this member no longer takes part in the cluster, and is
	// nil while it does.
	Left() error
	// DialForward opens a stream to the member at addr that carries a
	// forwarded write.
	DialForward(ctx context.Context, addr string) (net.Conn, error)
}

// Config is what a [Server] needs.
type Config struct {
	// Store is the source of truth. It is read directly and written only
	// through the applier.
	Store store.Store

	// Applier is the write path. Everything this server stores goes through
	// it, zones and the tokens, keys and settings beside them, so that there
	// is one place a change is decided (architecture invariant 4).
	Applier *apply.Applier

	// Snapshots is what the query path answers from, read for /healthz and
	// for the version a notification announces. A nil one means the API is
	// running without a query path, which is what a test does.
	Snapshots Snapshots

	// Secondaries is where each secondary stands, for the status endpoint.
	// Optional; without it there is nothing to report.
	Secondaries Secondaries

	// Notifier tells the secondaries a zone changed, once the snapshot saying
	// so has been published (docs/decisions/d27-notify.md). May be nil, and then
	// nobody is told and a secondary waits out its refresh timer.
	Notifier Notifier

	// Metrics is what /metrics exports. It is required rather than optional:
	// an endpoint that answers with an empty registry when the process forgot
	// to build one would report a server that answers no queries, which is
	// worse than no endpoint at all.
	Metrics *metrics.Metrics

	// Stream is what the live query stream subscribes to. Required for the
	// same reason as Metrics: an endpoint that opens a stream nothing feeds
	// looks like a server nobody is querying.
	Stream *stream.Hub

	// Cluster is nil when the configuration file has no cluster section, and
	// then this node is a single server and every cluster endpoint says so.
	Cluster Cluster

	// Certs is the certificate this member answers under, which the
	// certificate routes manage (D55). Nil only where nothing serves one, a
	// test of something else, and then those routes say so.
	Certs *certs.Manager

	// Trends is what this member measured over the last year (D59). Nil only
	// where nothing keeps any, a test of something else, and then the route
	// says so.
	Trends *trends.Recorder

	// Findings is what this member found wrong in its trends (D60). Nil only
	// where nothing watches for it, and then the route says so.
	Findings *findings.Watcher

	// Traffic is who asked this member for what (D62). Nil only where nothing
	// counts it, and then the route says so.
	Traffic *traffic.Tally

	// Proxies are the reverse proxies whose word on a request is believed
	// (D68). Nil believes nobody.
	Proxies *proxy.List

	// UI decides whether the embedded web interface is served alongside the
	// API. False serves only the API and answers everything else with a
	// problem document saying so (docs/decisions/ D16).
	UI bool

	// OnError is called for failures the client is not told the detail of, so
	// that they reach an operator instead of nobody. It may be nil.
	OnError func(error)

	// Now supplies the current time. Nil picks [time.Now]; tests set it.
	Now func() time.Time

	// dialLDAP connects to a directory; nil is the real thing. A test stands
	// one in here.
	dialLDAP func(context.Context, *apply.IdentityProvider) (directory, error)
}

// Server implements the generated API.
type Server struct {
	store       store.Store
	applier     *apply.Applier
	snapshots   Snapshots
	notifier    Notifier
	secondaries Secondaries
	cluster     Cluster
	certs       *certs.Manager
	metrics     *metrics.Metrics
	trends      *trends.Recorder
	findings    *findings.Watcher
	traffic     *traffic.Tally
	proxies     *proxy.List
	unreached   unreached

	// forwardTransport carries writes to the leader; nil without a cluster.
	forwardTransport *http.Transport
	stream           *stream.Hub
	onError          func(error)
	now              func() time.Time
	streamBeat       time.Duration

	limiter *authLimiter

	// oidc holds what each OpenID Connect provider's discovery said.
	oidc oidcClients
	// dialLDAP connects to a directory; a test stands one in.
	dialLDAP func(context.Context, *apply.IdentityProvider) (directory, error)

	// ui is the embedded web interface, or nil when it is switched off.
	ui http.Handler

	// activity counts who calls the API (D63). It is built here rather than
	// handed in, because nothing outside this package feeds or reads it.
	activity *activity.Tally

	// tokenUse collects which tokens have authenticated a request, written
	// back in one transaction rather than one per request. See lastused.go.
	tokenUse  *tokenUse
	done      chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
}

// compile-time proof that every operation in the spec has an implementation.
var _ gen.StrictServerInterface = (*Server)(nil)

// New returns a server and the handler that serves it.
func New(cfg Config) (*Server, http.Handler, error) {
	if cfg.Store == nil {
		return nil, nil, errors.New("api: no store given")
	}
	if cfg.Applier == nil {
		return nil, nil, errors.New("api: no applier given")
	}
	if cfg.Metrics == nil {
		return nil, nil, errors.New("api: no metrics given")
	}
	if cfg.Stream == nil {
		return nil, nil, errors.New("api: no query stream given")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.dialLDAP == nil {
		cfg.dialLDAP = dialDirectory
	}
	if cfg.Proxies == nil {
		cfg.Proxies = new(proxy.List)
	}

	s := &Server{
		store:       cfg.Store,
		applier:     cfg.Applier,
		snapshots:   cfg.Snapshots,
		notifier:    cfg.Notifier,
		secondaries: cfg.Secondaries,
		cluster:     cfg.Cluster,
		certs:       cfg.Certs,
		metrics:     cfg.Metrics,
		trends:      cfg.Trends,
		findings:    cfg.Findings,
		traffic:     cfg.Traffic,
		proxies:     cfg.Proxies,
		stream:      cfg.Stream,
		onError:     cfg.OnError,
		now:         cfg.Now,
		streamBeat:  streamHeartbeat,
		limiter:     newAuthLimiter(),
		dialLDAP:    cfg.dialLDAP,
		activity:    activity.New(cfg.Now),
		tokenUse:    newTokenUse(),
		done:        make(chan struct{}),
	}
	if cfg.Cluster != nil {
		s.forwardTransport = newForwardTransport(cfg.Cluster)
	}
	if cfg.UI {
		ui, err := newWebUI()
		if err != nil {
			return nil, nil, err
		}
		s.ui = ui
	}

	s.wg.Add(1)
	go s.recordUse()

	handler := s.handler()
	return s, handler, nil
}

// handler builds what the listener serves.
//
// Two things live behind one socket: the API under its versioned prefix, and
// the web interface under everything else. They are siblings rather than
// nested, because the interface must load before anybody has authenticated —
// the login screen is the thing that gets you a credential, and the API's
// middleware chain demands one on every request it sees.
func (s *Server) handler() http.Handler {
	mux := http.NewServeMux()
	// Counted here and only here: the cluster port serves writes another
	// member already counted, and ACME's challenges are not API traffic.
	mux.Handle(basePath+"/", s.observe(s.apiHandler(s.authenticator, s.forwarding)))
	if s.ui != nil {
		mux.Handle("/", s.ui)
	} else {
		mux.HandleFunc("/", uiOff)
	}
	return mux
}

// apiHandler builds the API router.
//
// The two arguments are what differs between the API's own listener and the
// cluster port: who the caller is, and what happens once the route is known.
func (s *Server) apiHandler(authenticate, routed func(http.Handler) http.Handler) *chi.Mux {
	r := chi.NewRouter()
	// No RealIP here on purpose. It rewrites RemoteAddr from headers the
	// client sets, which would hand the rate limiter of D5 to whoever it is
	// meant to limit. withFacts believes them from the proxies an operator
	// named and from nobody else (D68).
	r.Use(
		middleware.RequestID,
		s.recoverer,
		boundedTime,
		limitBody,
		s.withFacts,
		authenticate,
		timeToArrive,
	)

	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		writeProblem(w, r, &apiError{
			status: http.StatusNotFound,
			kind:   typeNotFound,
			title:  "Not found",
			detail: "the API has nothing at this path",
		})
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, req *http.Request) {
		allowed := slices.DeleteFunc([]string{"GET", "POST", "PUT", "PATCH", "DELETE"}, func(m string) bool {
			return !r.Match(chi.NewRouteContext(), m, req.URL.Path)
		})
		w.Header().Set("Allow", strings.Join(allowed, ", "))
		writeProblem(w, req, &apiError{
			status: http.StatusMethodNotAllowed,
			kind:   typeInvalid,
			title:  "The method is not allowed here",
			detail: "this path takes " + strings.Join(allowed, ", "),
		})
	})

	strict := gen.NewStrictHandlerWithOptions(s, []gen.StrictMiddlewareFunc{knownFields}, gen.StrictHTTPServerOptions{
		// A body that does not match the spec is the client's mistake, and an
		// answer it cannot decode is not an improvement on the one it sent.
		RequestErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			writeProblem(w, r, unreadable(err))
		},
		// An error out of a handler is classified before it is answered with.
		// Wrapping every one of them as internal would turn "no such zone"
		// into a server fault, and bury the one case that really is one.
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			if problemOf(r, err).cause != nil {
				s.report(err)
			}
			writeProblem(w, r, err)
		},
	})

	// The last is the outermost, so a body that is forwarded is not kept here.
	perRoute := []gen.MiddlewareFunc{keepBody, timed}
	if routed != nil {
		perRoute = append(perRoute, routed)
	}
	gen.HandlerWithOptions(strict, gen.ChiServerOptions{
		BaseURL:     basePath,
		BaseRouter:  r,
		Middlewares: perRoute,
		ErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			writeProblem(w, r, badRequest("%v", err))
		},
	})
	return r
}

// Forwarded is what the cluster port serves writes forwarded to this member
// with. The member that forwarded one authenticated its caller and says who
// it was, and the cluster port is reached only by members holding the
// secret, which is what makes saying so enough (D40, D43). A write is never
// forwarded on from here: one that arrives after leadership moved is refused,
// and the member it came from answers with that.
func (s *Server) Forwarded() http.Handler {
	mux := http.NewServeMux()
	mux.Handle(basePath+"/", s.apiHandler(s.forwardedIdentity, nil))
	return mux
}

// recoverer turns a panic in a handler into a failed request rather than a
// dead process. The API is the control plane: losing it takes the operator's
// only way to fix whatever caused the panic.
func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				if err, ok := rec.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(rec) // the server's own signal, not a failure
				}
				err := fmt.Errorf("api: panic in %s %s: %v", r.Method, r.URL.Path, rec)
				s.report(err)
				writeProblem(w, r, internal(err))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// timeToArrive gives an import's file as long to arrive as an import may take.
// Everything else has the time the listener gives a request, and so has an import
// until it is known whose it is.
func timeToArrive(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == importPath {
			if err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(importTimeout)); err != nil {
				writeProblem(w, r, internal(err))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// boundedTime caps how long a request may occupy a handler.
func boundedTime(next http.Handler) http.Handler {
	bounded := middleware.Timeout(RequestTimeout)(next)
	importing := middleware.Timeout(importTimeout)(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case streamPath:
			next.ServeHTTP(w, r)
		case importPath:
			importing.ServeHTTP(w, r)
		default:
			bounded.ServeHTTP(w, r)
		}
	})
}

// limitBody caps what a request may send, before anything tries to read it.
func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit := int64(maxRequestBody)
		if r.URL.Path == importPath {
			limit = maxImportBody
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		next.ServeHTTP(w, r)
	})
}

// report hands a failure to the operator, if anybody is listening.
func (s *Server) report(err error) {
	if s.onError != nil && err != nil {
		s.onError(err)
	}
}

// GetHealth reports whether the server is fit to answer queries.
func (s *Server) GetHealth(_ context.Context, _ gen.GetHealthRequestObject) (gen.GetHealthResponseObject, error) {
	info := buildinfo.Get()

	var snap *dns.Snapshot
	if s.snapshots != nil {
		snap = s.snapshots.Snapshot()
	}
	if snap == nil {
		detail := "no snapshot has been published, so there is nothing to answer from yet"
		return gen.GetHealth503ApplicationProblemPlusJSONResponse{
			Type:   typeInternal,
			Title:  "Not ready",
			Status: http.StatusServiceUnavailable,
			Detail: &detail,
		}, nil
	}

	out := gen.GetHealth200JSONResponse{
		Status:  gen.HealthStatusServing,
		Version: info.Version,
		Zones:   snap.Zones(),
		Records: snap.Records(),
	}
	if c := s.cluster; c != nil && c.Replicating() {
		current := c.Left() == nil
		out.Current = &current
	}
	return out, nil
}
