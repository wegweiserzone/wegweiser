package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/apply"
	"github.com/wegweiserzone/wegweiser/internal/id"
	"github.com/wegweiserzone/wegweiser/internal/metrics"
	"github.com/wegweiserzone/wegweiser/internal/proxy"
	"github.com/wegweiserzone/wegweiser/internal/store"
)

// Scope is a permission a token carries.
type Scope string

// The scopes a token may carry. They are ordered: admin allows everything
// write allows, and write allows everything read allows. Three levels rather
// than a permission per endpoint, because a permission model nobody can hold
// in their head is one that gets granted wholesale.
const (
	ScopeRead  Scope = "read"
	ScopeWrite Scope = "write"
	ScopeAdmin Scope = "admin"
)

// rank orders the scopes so that a stronger one satisfies a weaker requirement.
func rank(s Scope) int {
	switch s {
	case ScopeRead:
		return 1
	case ScopeWrite:
		return 2
	case ScopeAdmin:
		return 3
	default:
		return 0
	}
}

// TokenPrefix marks a secret as one of ours, so that a token pasted into the
// wrong field is recognisable in a log and a secret scanner has something to
// match on.
const TokenPrefix = "weg_"

// tokenBytes is the length of the secret, in octets. 256 bits from crypto/rand
// is not brute-forceable, which is the whole reason the stored form is a plain
// SHA-256 rather than a slow password hash (docs/decisions/ D5).
const tokenBytes = 32

// prefixLen is how much of the secret is stored in the clear, so that the UI
// and the audit log can tell two tokens apart without holding either. Long
// enough to be distinctive, far too short to be guessed from.
const prefixLen = len(TokenPrefix) + 8

// ErrTokenInvalid is what every failed authentication returns.
//
// Unknown, revoked and expired are one error on purpose: three would let an
// attacker sort guesses into "wrong" and "used to be right" (D5).
var ErrTokenInvalid = errors.New("api: the token is not valid")

// MintToken creates a new token and the record that stores it.
func MintToken(name string, scopes []Scope, now time.Time) (secret string, tok store.Token, err error) {
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", store.Token{}, fmt.Errorf("api: generate a token: %w", err)
	}
	secret = TokenPrefix + base64.RawURLEncoding.EncodeToString(raw)

	granted := make([]string, 0, len(scopes))
	for _, s := range scopes {
		granted = append(granted, string(s))
	}

	h := HashToken(secret)
	return secret, store.Token{
		ID:        store.TokenID(id.New()),
		Name:      name,
		Prefix:    h.Prefix,
		Hash:      h.Hash,
		Scopes:    granted,
		CreatedAt: now,
	}, nil
}

// subject is the authenticated caller, carried on the request context.
type subject struct {
	tokenID store.TokenID
	name    string
	scopes  []Scope
	// system marks the server's own requests, which the journal records as
	// its own doing rather than a caller's. No credential sets it.
	system bool
}

// allows reports whether the subject may do something needing the given scope.
func (s *subject) allows(need Scope) bool {
	for _, held := range s.scopes {
		if rank(held) >= rank(need) {
			return true
		}
	}
	return false
}

// The context keys. Unexported types, so nothing another package stores can
// collide with them.
type (
	subjectKey struct{}
	sessionKey struct{}
	endingKey  struct{}
	factsKey   struct{}
)

// facts are the things about a request that a strict handler cannot see,
// because it is handed a decoded request object rather than an *http.Request.
type facts struct {
	// from is what the rate limiter counts against.
	from string
	// secure reports whether the client's own connection was over TLS, which
	// decides whether a cookie may be marked Secure.
	secure bool
	// local reports whether a connection without TLS stayed on one machine,
	// which is where a session may be opened over it all the same.
	local bool
	// came is what the request says about a proxy in front.
	came proxy.Arrival
	// weg reports whether the request says it comes from the weg command, which
	// is what a commit's source records. It is the caller's word, like any
	// User-Agent, and decides nothing but that label.
	weg bool
	// host is the address the browser asked at. It picks which of a
	// provider's registered redirect URIs a sign-in returns to, and nothing
	// outside that list, so a forged one sends a code nowhere new.
	host string
}

// withFacts records what the handlers below cannot work out for themselves.
func (s *Server) withFacts(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		came := s.proxies.Read(r)
		f := facts{
			from:   came.Client().String(),
			secure: r.TLS != nil,
			local:  came.Peer.IsLoopback(),
			came:   came,
			weg:    isWeg(r),
			host:   r.Host,
		}
		// A named proxy that says how it was reached speaks for the stretch the
		// cookie travels, whatever its own connection to here is. One that does
		// not say leaves the connection to speak, so that naming it shuts
		// nobody out who could sign in before (D68). Reached over HTTP it has to
		// name a client on this machine: one it does not name can be anybody.
		if came.Named && came.Proto != "" {
			f.secure = came.Proto == "https"
			f.local = came.For.IsLoopback()
		}
		ctx := context.WithValue(r.Context(), factsKey{}, f)
		// The sign-in under way, for the callback, which as a strict handler
		// is handed no cookies of its own.
		if c, err := r.Cookie(flowCookie); err == nil {
			ctx = context.WithValue(ctx, flowKey{}, c.Value)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// isWeg reports whether a request says it comes from the weg command.
func isWeg(r *http.Request) bool { return strings.HasPrefix(r.UserAgent(), "weg/") }

// sourceOf returns the address the request came from.
func sourceOf(ctx context.Context) string {
	f, ok := ctx.Value(factsKey{}).(facts)
	if !ok {
		return ""
	}
	return f.from
}

// hostOf returns the address the request was made to.
func hostOf(ctx context.Context) string {
	f, ok := ctx.Value(factsKey{}).(facts)
	if !ok {
		return ""
	}
	return f.host
}

// fromWeg reports whether the request came from the weg command.
func fromWeg(ctx context.Context) bool {
	f, ok := ctx.Value(factsKey{}).(facts)
	return ok && f.weg
}

// secureOf reports whether the client's own connection was over TLS.
func secureOf(ctx context.Context) bool {
	f, ok := ctx.Value(factsKey{}).(facts)
	return ok && f.secure
}

// viaOf is what the request says about a proxy in front, or nil where it says
// nothing.
func viaOf(ctx context.Context) *gen.Via {
	f, ok := ctx.Value(factsKey{}).(facts)
	if !ok || !f.came.Forwarded() {
		return nil
	}
	out := gen.Via{Address: f.came.Peer.String(), Trusted: f.came.Named}
	if f.came.For.IsValid() {
		out.For = ptr(f.came.For.String())
	}
	if f.came.Proto != "" {
		out.Proto = ptr(gen.ViaProto(f.came.Proto))
	}
	return &out
}

// sessionOf returns the browser session a request authenticated with, or nil
// when it authenticated with a bearer token.
func sessionOf(ctx context.Context) *session {
	s, ok := ctx.Value(sessionKey{}).(*session)
	if !ok {
		return nil
	}
	return s
}

// endingOf returns the session a request to end one names: the one it
// authenticated with, or the one another member forwarded. Nil otherwise.
func endingOf(ctx context.Context) *ending {
	e, ok := ctx.Value(endingKey{}).(*ending)
	if !ok {
		return nil
	}
	return e
}

// isTokenInvalid reports whether a failure was the credential rather than the
// server.
func isTokenInvalid(err error) bool { return errors.Is(err, ErrTokenInvalid) }

// tooManyAttempts is what an address that has been guessing gets.
func tooManyAttempts() *apiError {
	return &apiError{
		status: http.StatusTooManyRequests,
		kind:   typeRateLimited,
		title:  "Too many failed attempts",
		detail: "too many tokens have been rejected from this address recently",
	}
}

// subjectOf returns the caller a request was authenticated as, or nil.
func subjectOf(ctx context.Context) *subject {
	s, ok := ctx.Value(subjectKey{}).(*subject)
	if !ok {
		return nil
	}
	return s
}

// authenticate resolves a bearer secret to the caller holding it.
func (s *Server) authenticate(ctx context.Context, secret string) (*subject, error) {
	sum := sha256.Sum256([]byte(secret))

	var tok *store.Token
	err := s.store.View(ctx, func(r store.Reader) error {
		var verr error
		tok, verr = r.TokenByHash(ctx, sum[:])
		return verr
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrTokenInvalid
		}
		return nil, err
	}
	return s.tokenSubject(tok, sum[:])
}

// tokenSubject is the caller holding the token found by hash.
func (s *Server) tokenSubject(tok *store.Token, hash []byte) (*subject, error) {
	// The lookup already matched on the hash, so this compares two values that
	// are equal or the database is lying. It is here because D5 says token
	// comparison is constant-time, and a comparison that only happens to be
	// safe is one refactor away from not being.
	if subtle.ConstantTimeCompare(tok.Hash, hash) != 1 {
		return nil, ErrTokenInvalid
	}
	if !tok.Active(s.now()) {
		return nil, ErrTokenInvalid
	}

	held := make([]Scope, 0, len(tok.Scopes))
	for _, sc := range tok.Scopes {
		held = append(held, Scope(sc))
	}
	// Noted rather than written: the update happens off the request path, in
	// one transaction for every token seen since the last one (lastused.go).
	s.tokenUse.record(tok.ID, s.now())

	return &subject{tokenID: tok.ID, name: tok.Name, scopes: held}, nil
}

// authenticator is the middleware every request but the health check passes
// through.
func (s *Server) authenticator(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// An answer is for its caller alone, and some hold a secret.
		w.Header().Set("Cache-Control", "no-store")
		if s.unauthenticated(r) {
			// The posts that come without a credential are sign-ins, and each
			// answers with a session cookie. A form on another site can post
			// JSON as text/plain, and the browser would keep the cookie its
			// answer sets, signing whoever opened that site in as whoever wrote
			// it. A form cannot say application/json without asking first,
			// which nothing here answers.
			if r.Method == http.MethodPost && !sentJSON(r) {
				writeProblem(w, r, &apiError{
					status: http.StatusUnsupportedMediaType, kind: typeInvalid,
					title: "The request could not be used", detail: "a sign-in is sent as application/json",
				})
				return
			}
			next.ServeHTTP(w, r)
			return
		}

		// Nothing to verify is not the same as something that failed to
		// verify. The web interface asks who it is on every load, and with no
		// session that request carries no credential at all: counting it as a
		// rejected token let a browser lock its own user out by being opened
		// eleven times. A request with nothing in it is also nothing to guess
		// with, which is what the limiter exists to slow down.
		if !presented(r) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="wegweiser"`)
			writeProblem(w, r, unauthorized(missingOrInvalid(r)))
			return
		}

		// Only a token counts against the address, and only a token waits for
		// it, because only a token can be guessed. A session cookie that does
		// not open is sealed under a key this server no longer holds, has run
		// out, or was ended; counting it locked a browser out of its own server
		// after a restart, on nothing but reloads. One that opens is no guess
		// either, and making it wait let anybody behind the same proxy or NAT
		// shut out everybody who was signed in.
		from := sourceOf(r.Context())
		_, byToken := bearer(r)
		if byToken && !s.mayTry(from) {
			writeProblem(w, r, tooManyAttempts())
			return
		}

		ctx, sub, err := s.credential(r)
		if err != nil {
			if !isTokenInvalid(err) {
				writeProblem(w, r, err)
				return
			}
			if byToken {
				s.rejected(from)
			} else {
				// So that the browser stops sending it.
				clearSessionCookies(w, secureOf(r.Context()))
			}
			w.Header().Set("WWW-Authenticate", `Bearer realm="wegweiser"`)
			writeProblem(w, r, unauthorized(missingOrInvalid(r)))
			return
		}

		noteCaller(ctx, sub)

		if need := scopeNeeded(r); !sub.allows(need) {
			writeProblem(w, r, notAllowed(need))
			return
		}

		// A stream outlasts the moment its caller was let in by hours.
		if r.URL.Path == streamPath {
			ctx = context.WithValue(ctx, stillMayKey{}, func() bool {
				_, _, err := s.credential(r)
				return !isTokenInvalid(err)
			})
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// stillMayKey holds the question whether the caller of a request that goes on for
// long is still somebody this server lets in: the token may have been revoked
// since, or the session ended.
type stillMayKey struct{}

// unauthenticated reports whether a route may be reached without a credential:
// the health check, and the ways a browser comes to have one.
func (s *Server) unauthenticated(r *http.Request) bool {
	switch {
	case r.URL.Path == HealthPath:
		return true
	case r.Method == http.MethodPost && r.URL.Path == basePath+sessionPath:
		return true
	case r.Method == http.MethodGet && r.URL.Path == basePath+signInProvidersPath:
		return true
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, basePath+oidcPath+"/"):
		return true
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, basePath+ldapPath+"/"):
		return true
	}
	return false
}

// sentJSON reports whether the request says its body is JSON.
func sentJSON(r *http.Request) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && media == "application/json"
}

// presented reports whether the request carried a credential at all.
func presented(r *http.Request) bool {
	if _, ok := bearer(r); ok {
		return true
	}
	_, err := r.Cookie(sessionCookie)
	return err == nil
}

// credential resolves whichever of the two credentials the request carried,
// and returns the context the handlers below should see.
func (s *Server) credential(r *http.Request) (context.Context, *subject, error) {
	ctx := r.Context()

	if secret, ok := bearer(r); ok {
		sub, err := s.authenticate(ctx, secret)
		if err != nil {
			if !isTokenInvalid(err) {
				return nil, nil, internal(err)
			}
			return nil, nil, err
		}
		return context.WithValue(ctx, subjectKey{}, sub), sub, nil
	}

	c, cerr := r.Cookie(sessionCookie)
	if cerr != nil {
		return nil, nil, ErrTokenInvalid
	}
	sess, sub, err := s.openedSession(ctx, c.Value)
	if err != nil {
		if !isTokenInvalid(err) {
			return nil, nil, internal(err)
		}
		return nil, nil, err
	}

	// Only here. A bearer token is not ambient (a cross-site request cannot
	// make the browser attach one) so requiring the header of a program that
	// sends its own credential would protect nothing and break every client.
	if changesState(r.Method) {
		if err := checkCSRF(r, sess); err != nil {
			return nil, nil, err
		}
	}

	ctx = context.WithValue(ctx, subjectKey{}, sub)
	ctx = context.WithValue(ctx, sessionKey{}, sess)
	ctx = context.WithValue(ctx, endingKey{}, ptr(sess.ending(sub.tokenID)))
	return ctx, sub, nil
}

// openedSession opens a session cookie and resolves it to its caller.
//
// The key, the list of sessions ended early and the token are read in one
// transaction, so that a session is judged against one state of the store.
// The token is looked up every time: a session holds exactly what its token
// does, for as long as the token still does.
func (s *Server) openedSession(ctx context.Context, value string) (*session, *subject, error) {
	now := s.now()
	var (
		sess   *session
		tok    *store.Token
		person *subject
	)
	err := s.store.View(ctx, func(r store.Reader) error {
		keys, kerr := apply.StoredSessionKeys(ctx, r)
		if kerr != nil {
			return kerr
		}
		if sess = openSession(keys, value, now); sess == nil {
			return ErrTokenInvalid
		}
		var (
			by  store.TokenID
			err error
		)
		if sess.Provider != "" {
			person, err = personOf(ctx, r, sess)
		} else if tok, err = r.TokenByHash(ctx, sess.Token); err == nil {
			by = tok.ID
		}
		if err != nil {
			return err
		}
		ended, err := apply.StoredEndedSessions(ctx, r)
		if err != nil {
			return err
		}
		if this := sess.ending(by); slices.ContainsFunc(ended, func(e apply.EndedSession) bool { return e.Ends(this) }) {
			return ErrTokenInvalid
		}
		return nil
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, ErrTokenInvalid
	}
	if err != nil {
		return nil, nil, err
	}
	if person != nil {
		return sess, person, nil
	}
	sub, err := s.tokenSubject(tok, sess.Token)
	if err != nil {
		return nil, nil, err
	}
	return sess, sub, nil
}

// personOf is the caller a session opened through an identity provider is
// for. The provider has to be there still and never have been off since: removing
// it, or switching it off, is how its sessions are ended at once (D51).
func personOf(ctx context.Context, r store.Reader, sess *session) (*subject, error) {
	providers, err := apply.StoredIdentityProviders(ctx, r)
	if err != nil {
		return nil, err
	}
	for i := range providers {
		p := &providers[i]
		if p.ID != sess.Provider {
			continue
		}
		if !p.Enabled || !sess.Expires.After(p.OffAt.Add(apply.SessionLifetime)) {
			return nil, ErrTokenInvalid
		}
		return &subject{name: personName(sess.Name, p.Name), scopes: []Scope{sess.Scope}}, nil
	}
	return nil, ErrTokenInvalid
}

// personName is what a person is called in a commit: their name, and the
// provider that vouched for it, since two providers may each have an alice.
func personName(name, provider string) string {
	return name + " (" + provider + ")"
}

// notAllowed reports a caller whose token does not reach this far.
func notAllowed(need Scope) *apiError {
	return &apiError{
		status: http.StatusForbidden,
		kind:   typeForbidden,
		title:  "Not allowed",
		detail: fmt.Sprintf("this token does not carry the %q scope", need),
	}
}

// unauthorized reports a request that carried no usable credential.
func unauthorized(detail string) *apiError {
	return &apiError{
		status: http.StatusUnauthorized,
		kind:   typeUnauthorized,
		title:  "Not authenticated",
		detail: detail,
	}
}

// scopeNeeded returns the scope a request needs.
//
// From the method, with one exception: a caller managing its own session needs
// no permission beyond being authenticated at all. Ending a session takes
// access away rather than using it, and a read-only token that could not log
// out would be a read-only token that cannot stop being logged in.
func scopeNeeded(r *http.Request) Scope {
	if r.URL.Path == basePath+sessionPath {
		return ScopeRead
	}
	return scopeFor(r.Method)
}

// scopeFor returns the scope a method needs, from what it intends to do.
func scopeFor(method string) Scope {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return ScopeRead
	default:
		return ScopeWrite
	}
}

// missingOrInvalid tells a client that forgot a credential apart from one
// whose credential was refused.
//
// Which credential was refused, and why, is deliberately not said: unknown,
// revoked and expired are one answer, so that an attacker cannot sort guesses
// into "wrong" and "used to be right" (docs/decisions/ D5).
func missingOrInvalid(r *http.Request) string {
	if _, ok := bearer(r); ok {
		return "the credential is not valid"
	}
	if _, err := r.Cookie(sessionCookie); err == nil {
		return "the session is not valid; open a new one"
	}
	return "this endpoint needs a token or a session"
}

// bearer extracts the token from an Authorization header.
func bearer(r *http.Request) (string, bool) {
	const prefix = "Bearer "
	h := r.Header.Get("Authorization")
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return "", false
	}
	return strings.TrimSpace(h[len(prefix):]), true
}

// mayTry reports whether an address may present a credential, and counts it
// when it may not.
func (s *Server) mayTry(from string) bool {
	if s.limiter.allow(from, s.now()) {
		return true
	}
	s.blocked(from)
	return false
}

// blocked counts a credential that was not looked at.
func (s *Server) blocked(from string) {
	s.metrics.ObserveSignIn(metrics.SignInBlocked)
	s.activity.FailedSignIn(from, true)
}

// rejected counts a credential that did not fit against the address that
// presented it.
func (s *Server) rejected(from string) {
	s.limiter.spend(from, s.now())
	s.metrics.ObserveSignIn(metrics.SignInRejected)
	s.activity.FailedSignIn(from, false)
}

// Rate limiting of failed authentication (D5).
const (
	// authBurst is how many rejections one address may collect before it has
	// to wait. Enough for a person pasting the wrong token a few times.
	authBurst = 10
	// authRefill is how long it takes to earn one attempt back.
	authRefill = 6 * time.Second
)

// authLimiter caps failed authentication per source address.
type authLimiter struct {
	mu      sync.Mutex
	buckets map[string]*authBucket
	// walkAt is how many addresses there have to be before forget looks through
	// them again: twice as many as it last left. Looked through at every
	// rejection, a great many of them made each wait for all.
	walkAt int
}

type authBucket struct {
	// tokens is in units of authRefill, tracked as a time: the bucket is full
	// when its deadline is in the past, and every failure pushes the deadline
	// one refill further out.
	full time.Time
	// held is how many attempts are still waiting to be told whether they fit.
	held int
}

func newAuthLimiter() *authLimiter {
	return &authLimiter{buckets: make(map[string]*authBucket)}
}

// guesser is whom an address is counted as. An IPv6 host has its whole /64 to
// send from, so a limit for each address would be none.
func guesser(addr string) string {
	ip, err := netip.ParseAddr(addr)
	if err != nil || !ip.Is6() || ip.Is4In6() {
		return addr
	}
	return netip.PrefixFrom(ip.WithZone(""), 64).Masked().String()
}

// allow reports whether an address may try again.
func (l *authLimiter) allow(addr string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	b := l.buckets[guesser(addr)]
	return b == nil || !b.full.After(now.Add(authBurst*authRefill))
}

// hold is allow for an attempt that takes a while to check, and counts it as a
// rejection until [authLimiter.release]. Counted only once they had failed, any
// number sent at the same moment would be tried.
func (l *authLimiter) hold(addr string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	b := l.bucket(addr, now)
	if b.full.Add(time.Duration(b.held) * authRefill).After(now.Add(authBurst * authRefill)) {
		return false
	}
	b.held++
	return true
}

// release ends what hold began. What came of the attempt is for spend.
func (l *authLimiter) release(addr string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()

	who := guesser(addr)
	b := l.buckets[who]
	b.held--
	if b.idle(now) {
		delete(l.buckets, who)
	}
}

// spend records a rejection.
func (l *authLimiter) spend(addr string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.forget(now)

	b := l.bucket(addr, now)
	b.full = b.full.Add(authRefill)
	// Rejections that come all at once shut an address for no longer than the
	// same number one after the other.
	if last := now.Add((authBurst + 1) * authRefill); b.full.After(last) {
		b.full = last
	}
}

// bucket returns the state of an address, which is a full bucket for one that
// has none.
func (l *authLimiter) bucket(addr string, now time.Time) *authBucket {
	who := guesser(addr)
	b := l.buckets[who]
	if b == nil {
		b = &authBucket{}
		l.buckets[who] = b
	}
	if b.full.Before(now) {
		b.full = now
	}
	return b
}

// idle reports whether a bucket says no more than none at all would.
func (b *authBucket) idle(now time.Time) bool { return b.held == 0 && !b.full.After(now) }

// forget drops the addresses whose bucket is full again, so that the table is
// bounded by recent traffic rather than by every address that has ever guessed
// wrong.
func (l *authLimiter) forget(now time.Time) {
	if len(l.buckets) < l.walkAt {
		return
	}
	for who, b := range l.buckets {
		if b.idle(now) {
			delete(l.buckets, who)
		}
	}
	l.walkAt = 2 * len(l.buckets)
}

// BootstrapName is the name the first token carries, so that an operator
// listing tokens can see which one came from the installer rather than from a
// person.
const BootstrapName = "bootstrap"

// TokenHash is what the database holds of a token: the beginning that tells two
// apart, and the hash. Neither signs in, so it can be named where a token cannot
// (docs/decisions/ D69).
type TokenHash struct {
	Prefix string
	Hash   []byte
}

// HashToken is the TokenHash of a secret.
func HashToken(secret string) TokenHash {
	sum := sha256.Sum256([]byte(secret))
	return TokenHash{Prefix: secret[:min(prefixLen, len(secret))], Hash: sum[:]}
}

// String is how a TokenHash is written down.
func (h TokenHash) String() string { return h.Prefix + ":" + hex.EncodeToString(h.Hash) }

// ParseTokenHash reads what [TokenHash.String] wrote. What it refuses it does
// not repeat, because it may be the token itself.
func ParseTokenHash(s string) (TokenHash, error) {
	prefix, digits, _ := strings.Cut(strings.TrimSpace(s), ":")
	hash, err := hex.DecodeString(digits)
	if err != nil || len(hash) != sha256.Size || len(prefix) != prefixLen || !strings.HasPrefix(prefix, TokenPrefix) {
		return TokenHash{}, fmt.Errorf("not the hash of a token: it is the token's first %d characters, a colon, "+
			"and the SHA-256 of the whole token as 64 hexadecimal digits", prefixLen)
	}
	return TokenHash{Prefix: prefix, Hash: hash}, nil
}

// EnsureBootstrapToken creates the first admin token if the database has none,
// and returns the secret exactly once. With given, the token was made elsewhere:
// it is stored, and there is no secret to return.
//
// Otherwise an empty secret means tokens already existed and nothing was created. There
// is no way to ask for the secret again: what is stored is a hash, so a lost
// bootstrap token is replaced rather than recovered (docs/decisions/ D5).
func EnsureBootstrapToken(
	ctx context.Context, s store.Store, a *apply.Applier, now time.Time, given *TokenHash,
) (secret string, err error) {
	var existing []*store.Token
	if verr := s.View(ctx, func(r store.Reader) error {
		var lerr error
		existing, lerr = r.ListTokens(ctx)
		return lerr
	}); verr != nil {
		return "", fmt.Errorf("api: look for existing tokens: %w", verr)
	}
	if len(existing) > 0 {
		return "", nil
	}

	secret, tok, err := MintToken(BootstrapName, []Scope{ScopeAdmin}, now)
	if err != nil {
		return "", err
	}
	if given != nil {
		secret, tok.Prefix, tok.Hash = "", given.Prefix, given.Hash
	}
	if err := a.CreateToken(ctx, &tok); err != nil {
		return "", fmt.Errorf("api: store the bootstrap token: %w", err)
	}
	return secret, nil
}
