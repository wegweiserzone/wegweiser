package api

import (
	"net/http"
	"testing"

	"github.com/wegweiserzone/wegweiser/internal/api/gen"
	"github.com/wegweiserzone/wegweiser/internal/proxy"
	"github.com/wegweiserzone/wegweiser/internal/publish"
)

// through is a request a proxy passes on for client, whatever the client had
// written into the header itself.
func through(client string) func(*http.Request) {
	return func(r *http.Request) {
		r.Header.Add("X-Forwarded-For", client)
		r.Header.Set("X-Forwarded-Proto", "https")
	}
}

// Whoever names a proxy can name themselves, and then be anybody. Whoever says
// who may transfer can go on reading every zone without a token.
func TestOnlyAnAdministratorNamesAProxyOrASecondary(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var writer gen.TokenCreated
	h.decode(h.do(http.MethodPost, "/tokens", gen.CreateToken{
		Name: "a writer", Scopes: []gen.Scope{gen.ScopeWrite},
	}), http.StatusCreated, &writer)
	as := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+writer.Secret) }

	list := &[]string{"127.0.0.1"}
	for name, body := range map[string]gen.UpdateSettings{
		"a proxy": {Proxies: list, Resolvers: list}, "a secondary": {TransferAllow: list, Resolvers: list},
	} {
		if s := h.do(http.MethodPatch, "/settings", body, as).StatusCode; s != http.StatusForbidden {
			t.Errorf("a writer naming %s: status = %d, want 403", name, s)
		}
	}
	var got gen.Settings
	h.decode(h.do(http.MethodGet, "/settings", nil, as), http.StatusOK, &got)
	if len(got.Proxies)+len(got.TransferAllow)+len(got.Resolvers) != 0 {
		t.Errorf("what was refused is there: %+v", got)
	}
	h.decode(h.do(http.MethodPatch, "/settings", gen.UpdateSettings{Resolvers: list, NotifyTargets: list}, as), http.StatusOK, &got)
	if len(got.Resolvers)+len(got.NotifyTargets) != 2 {
		t.Errorf("a writer may still change the rest, got %+v", got)
	}
}

// docs/decisions/d68-a-proxy-is-believed-when-it-is-named.md
func TestClientsBehindANamedProxyCountOnTheirOwn(t *testing.T) {
	t.Parallel()
	proxies := new(proxy.List)
	h := startHarness(t, func(c *publish.Config) { c.Proxies = proxies }, func(c *Config) { c.Proxies = proxies })

	var got gen.Settings
	h.decode(h.do(http.MethodGet, "/settings", nil), http.StatusOK, &got)
	if len(got.Proxies) != 0 {
		t.Errorf("a fresh server believes %v, want nobody", got.Proxies)
	}

	// Nobody trusts the proxy yet, so what it says is reported and does not count.
	var sess gen.Session
	h.decode(h.do(http.MethodGet, sessionPath, nil, through("192.0.2.31")), http.StatusOK, &sess)
	if v := sess.Via; v == nil || v.Trusted || v.Address != "127.0.0.1" ||
		deref(v.For, "") != "192.0.2.31" || v.Proto == nil || *v.Proto != gen.ViaProtoHttps {
		t.Errorf("via = %+v, want what the proxy that is not trusted says", v)
	}

	resp := h.do(http.MethodPatch, "/settings", map[string]any{"proxies": []string{"front.example.com."}})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("a name as a proxy: status = %d, want 422", resp.StatusCode)
	}
	h.decode(h.do(http.MethodPatch, "/settings", gen.UpdateSettings{Proxies: &[]string{"127.0.0.1"}}), http.StatusOK, &got)
	if len(got.Proxies) != 1 || got.Proxies[0] != "127.0.0.1/32" {
		t.Errorf("the list came back as %v, want 127.0.0.1/32", got.Proxies)
	}

	// Whoever guesses is shut out, whatever it writes in front of what the
	// proxy says about it, and nobody else behind the proxy is.
	h.guessUntilRefused(through("192.0.2.66"))
	forged := func(r *http.Request) { r.Header.Add("X-Forwarded-For", "192.0.2.31") }
	if s := h.do(http.MethodGet, "/zones", nil, forged, through("192.0.2.66")).StatusCode; s != http.StatusTooManyRequests {
		t.Errorf("the guesser under a forged address: status = %d, want 429", s)
	}
	if s := h.do(http.MethodGet, "/zones", nil, through("192.0.2.31")).StatusCode; s != http.StatusOK {
		t.Errorf("another client: status = %d, want 200", s)
	}
	if s := h.do(http.MethodGet, "/zones", nil).StatusCode; s != http.StatusOK {
		t.Errorf("weg on the proxy's own machine: status = %d, want 200", s)
	}

	var top gen.TopRequests
	h.decode(h.do(http.MethodGet, "/requests/top", nil), http.StatusOK, &top)
	if len(top.Addresses) != 1 || top.Addresses[0].Address != "192.0.2.66" {
		t.Errorf("failed sign-ins are from %+v, want 192.0.2.66 alone", top.Addresses)
	}

	// The browser's own connection is HTTPS, so its cookies may say so.
	opened := h.do(http.MethodPost, sessionPath, gen.CreateSession{Token: h.token}, through("192.0.2.31"),
		func(r *http.Request) { r.Header.Del("Authorization") })
	h.decode(opened, http.StatusCreated, &sess)
	if sess.Via == nil || !sess.Via.Trusted {
		t.Errorf("signing in answers via = %+v, want the trusted proxy", sess.Via)
	}
	for _, c := range opened.Cookies() {
		if !c.Secure {
			t.Errorf("the cookie %s is not Secure", c.Name)
		}
	}

	h.decode(h.do(http.MethodPatch, "/settings", gen.UpdateSettings{Proxies: &[]string{}}), http.StatusOK, &got)
	if len(got.Proxies) != 0 {
		t.Errorf("the list is %v, want it emptied", got.Proxies)
	}
	var direct gen.Session
	h.decode(h.do(http.MethodGet, sessionPath, nil), http.StatusOK, &direct)
	if direct.Via != nil {
		t.Errorf("nobody in front, and via = %+v", direct.Via)
	}
}
