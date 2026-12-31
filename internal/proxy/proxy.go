// Package proxy works out where a request came from when a reverse proxy
// passed it on (docs/decisions/d68-a-proxy-is-believed-when-it-is-named.md).
package proxy

import (
	"iter"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
)

const (
	forHeader   = "X-Forwarded-For"
	protoHeader = "X-Forwarded-Proto"
)

// List holds the proxies that are believed. The zero value believes nobody.
type List struct {
	named atomic.Pointer[[]netip.Prefix]
}

// SetProxies replaces who is believed, for every request from here on.
func (l *List) SetProxies(named []netip.Prefix) {
	named = slices.Clone(named)
	l.named.Store(&named)
}

// has reports whether addr is a named proxy.
func (l *List) has(addr netip.Addr) bool {
	named := l.named.Load()
	if named == nil {
		return false
	}
	return slices.ContainsFunc(*named, func(p netip.Prefix) bool { return p.Contains(addr) })
}

// Arrival is how a request reached this server.
type Arrival struct {
	// Peer is who the connection came from. It is invalid where the request
	// does not say, which only happens in tests.
	Peer netip.Addr
	// Named reports whether the peer is a proxy that is believed.
	Named bool
	// For is who the peer says it asks for, and invalid where it says nothing
	// or nothing readable. It is a claim unless the peer is named.
	For netip.Addr
	// Proto is how the peer says it was reached: "https", "http", or empty
	// where it says neither. It is a claim unless the peer is named.
	Proto string
}

// Read works out how r got here. Nothing it returns depends on a header that
// a peer nobody named could have written, except the two marked as claims.
func (l *List) Read(r *http.Request) Arrival {
	var a Arrival
	if peer, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		a.Peer = plain(peer.Addr())
	}
	a.Named = l.has(a.Peer)
	a.For = l.client(r.Header.Values(forHeader))
	// The last one is the peer's own. What is before it was passed on.
	for said := range backward(r.Header.Values(protoHeader)) {
		if said = strings.ToLower(said); said == "https" || said == "http" {
			a.Proto = said
		}
		break
	}
	return a
}

// Forwarded reports whether the request says it was passed on.
func (a Arrival) Forwarded() bool { return a.For.IsValid() || a.Proto != "" }

// Client is the address the request counts as.
func (a Arrival) Client() netip.Addr {
	if a.Named && a.For.IsValid() {
		return a.For
	}
	return a.Peer
}

// client picks the client out of the addresses a request was passed on from.
//
// Every proxy adds the address that connected to it at the end, so read from
// there each entry is vouched for by the one behind it, up to the first that is
// not a named proxy. What stands in front of that one is whatever the client
// wrote. An entry that is no address ends the walk for the same reason.
func (l *List) client(headers []string) netip.Addr {
	var found netip.Addr
	for entry := range backward(headers) {
		addr, err := netip.ParseAddr(entry)
		if err != nil {
			// Some proxies write the port as well.
			withPort, perr := netip.ParseAddrPort(entry)
			if perr != nil {
				break
			}
			addr = withPort.Addr()
		}
		found = plain(addr)
		if !l.has(found) {
			break
		}
	}
	return found
}

// backward goes through the values of a header from the last one, whether they
// share a line or not. It splits as it goes, because anybody can send a header
// of thousands and the walk is usually over at the first.
func backward(headers []string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, h := range slices.Backward(headers) {
			for h != "" {
				i := strings.LastIndexByte(h, ',')
				e := strings.TrimSpace(h[i+1:])
				h = h[:max(i, 0)]
				if e != "" && !yield(e) {
					return
				}
			}
		}
	}
}

// plain is the form addresses are named and compared in: no IPv4 written as
// IPv6, and no zone, which a prefix never matches.
func plain(a netip.Addr) netip.Addr { return a.Unmap().WithZone("") }
