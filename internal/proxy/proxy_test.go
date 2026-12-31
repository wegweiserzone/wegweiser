package proxy_test

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/wegweiserzone/wegweiser/internal/proxy"
)

// docs/decisions/d68-a-proxy-is-believed-when-it-is-named.md
func TestWhoARequestCountsAs(t *testing.T) {
	t.Parallel()

	l := new(proxy.List)
	l.SetProxies([]netip.Prefix{
		netip.MustParsePrefix("10.0.0.5/32"), netip.MustParsePrefix("10.1.0.0/24"),
		netip.MustParsePrefix("2001:db8:1::5/128"), netip.MustParsePrefix("fe80::5/128"),
	})

	for _, tt := range []struct {
		name   string
		peer   string
		header []string
		named  bool
		client string
	}{
		{"nobody in front", "192.0.2.31:5000", nil, false, "192.0.2.31"},
		{"a proxy nobody named", "10.0.0.6:5000", []string{"192.0.2.31"}, false, "10.0.0.6"},
		{"a named proxy", "10.0.0.5:5000", []string{"192.0.2.31"}, true, "192.0.2.31"},
		{"a named proxy that says nothing", "10.0.0.5:5000", nil, true, "10.0.0.5"},
		{"what the client wrote stands in front", "10.0.0.5:5000", []string{"127.0.0.1, 192.0.2.31"}, true, "192.0.2.31"},
		{"and on a line of its own", "10.0.0.5:5000", []string{"127.0.0.1", "192.0.2.31"}, true, "192.0.2.31"},
		{"a client claiming to be a proxy", "10.0.0.5:5000", []string{"192.0.2.99, 192.0.2.31"}, true, "192.0.2.31"},
		{"two named proxies", "10.0.0.5:5000", []string{"192.0.2.31, 10.1.0.7"}, true, "192.0.2.31"},
		{"a proxy in between that is not named", "10.0.0.5:5000", []string{"192.0.2.31, 10.9.0.7"}, true, "10.9.0.7"},
		{"a proxy asking for itself", "10.0.0.5:5000", []string{"10.0.0.5"}, true, "10.0.0.5"},
		{"no address at the end", "10.0.0.5:5000", []string{"192.0.2.31, unknown"}, true, "10.0.0.5"},
		{"no address behind a named one", "10.0.0.5:5000", []string{"192.0.2.31, unknown, 10.1.0.7"}, true, "10.1.0.7"},
		{"empty entries", "10.0.0.5:5000", []string{" , 192.0.2.31 , ,"}, true, "192.0.2.31"},
		{"with a port", "10.0.0.5:5000", []string{"192.0.2.31:4711"}, true, "192.0.2.31"},
		{"IPv6", "[2001:db8:1::5]:5000", []string{"2001:db8::31"}, true, "2001:db8::31"},
		{"IPv6 with a port", "[2001:db8:1::5]:5000", []string{"[2001:db8::31]:4711"}, true, "2001:db8::31"},
		{"IPv4 written as IPv6", "[::ffff:10.0.0.5]:5000", []string{"::ffff:192.0.2.31"}, true, "192.0.2.31"},
		{"over a link-local address", "[fe80::5%eth0]:5000", []string{"192.0.2.31"}, true, "192.0.2.31"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
			r.RemoteAddr = tt.peer
			r.Header["X-Forwarded-For"] = tt.header
			a := l.Read(r)
			if a.Named != tt.named || a.Client().String() != tt.client {
				t.Errorf("named = %v, client = %s, want %v and %s", a.Named, a.Client(), tt.named, tt.client)
			}
		})
	}
}

func TestHowAProxySaysItWasReached(t *testing.T) {
	t.Parallel()

	l := new(proxy.List)
	for _, tt := range []struct {
		header []string
		want   string
	}{
		{nil, ""},
		{[]string{"https"}, "https"},
		{[]string{"HTTP"}, "http"},
		{[]string{"https, http"}, "http"},
		{[]string{"https", "http"}, "http"},
		{[]string{"https, wss"}, ""},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
		r.Header["X-Forwarded-Proto"] = tt.header
		a := l.Read(r)
		if a.Proto != tt.want || a.Forwarded() != (tt.want != "") {
			t.Errorf("%v reads as %q, forwarded %v, want %q", tt.header, a.Proto, a.Forwarded(), tt.want)
		}
	}
}
