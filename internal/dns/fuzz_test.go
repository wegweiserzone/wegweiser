package dns

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/miekg/dns"

	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// A malformed packet that panics is a remote denial of service, so this is the
// one place in the codebase where "never panic" is a requirement rather than a
// goal. Both targets below therefore assert properties, not outputs: whatever
// comes back has to be a message a client can read, has to name the query it
// answers, and has to fit what the transport can carry.

// budgetFor is the largest response the fuzz targets accept for a query, worked
// out the same way the responder works it out. It mirrors production code
// deliberately: the property being defended is that no input makes a response
// exceed the ceiling, and an independent limit here would only test itself.
func budgetFor(query []byte, tr Transport) int {
	if tr == TCP {
		return wire.MaxMsgSize
	}

	m := new(wire.Msg)
	if err := m.Unpack(query); err != nil && m.IsEdns0() == nil {
		// It did not parse far enough to reach an OPT, so the unextended
		// datagram limit of RFC 1035 §4.2.1 applies. A query that only half
		// parses can still carry one, which is why the error alone does not
		// decide: the mirror has to look where the responder looks.
		return wire.MinMsgSize
	}

	opt := m.IsEdns0()
	if opt == nil {
		return wire.MinMsgSize
	}
	return min(max(int(opt.UDPSize()), wire.MinMsgSize), safeUDPResponse)
}

// checkResponse asserts everything that must hold of any response to any query.
func checkResponse(t *testing.T, query, packed []byte, tr Transport) {
	t.Helper()

	if len(packed) > budgetFor(query, tr) {
		t.Fatalf("the response is %d octets, above the %d this transport carries",
			len(packed), budgetFor(query, tr))
	}

	got := new(wire.Msg)
	if err := got.Unpack(packed); err != nil {
		t.Fatalf("the response this server built does not parse: %v", err)
	}
	if !got.Response {
		t.Fatal("the response does not have QR set, so a client would read it as a query")
	}
	if id := binary.BigEndian.Uint16(query[0:2]); got.Id != id {
		t.Fatalf("the response carries ID %#04x, want the query's %#04x", got.Id, id)
	}
	if opcode := int(query[2]>>3) & 0xF; got.Opcode != opcode {
		t.Fatalf("the response carries opcode %d, want the query's %d", got.Opcode, opcode)
	}
	if len(got.Question) > 1 {
		t.Fatalf("the response echoes %d questions, and a response never carries more than one",
			len(got.Question))
	}
	for _, rr := range got.Answer {
		if rr.Header().Name == "" {
			t.Fatal("a record in the answer has no owner name")
		}
	}
}

// qname returns the question name of a message as the octets it occupies on the
// wire. The question is the first thing after the header in both a query and a
// response, so the name there is never compressed.
func qname(t *testing.T, msg []byte) []byte {
	t.Helper()

	for off := headerLen; off < len(msg); {
		n := int(msg[off])
		switch {
		case n == 0:
			return msg[headerLen : off+1]
		case n&0xC0 != 0:
			t.Fatalf("the question name at offset %d is not a plain label", off)
		}
		off += 1 + n
	}
	t.Fatal("the question name is not terminated")
	return nil
}

// FuzzRespond feeds arbitrary bytes to the message layer. Most of them are not
// queries at all, which is the point: everything reachable from a socket has to
// end in either a readable response or a deliberate drop.
func FuzzRespond(f *testing.F) {
	snap := resolveFixture(f)

	seeds := [][]byte{
		nil,
		{},
		make([]byte, headerLen),
		make([]byte, headerLen-1),
	}
	for _, s := range []struct {
		name  string
		qtype zone.RRType
		edns  bool
	}{
		{"www.example.com.", zone.TypeA, false},
		{"www.example.com.", zone.TypeA, true},
		{"WwW.ExAmPlE.cOm.", zone.TypeAAAA, true},
		{"nothere.example.com.", zone.TypeA, false},
		{"sub2.example.com.", zone.TypeNS, true},
		{"alias.example.com.", zone.TypeA, false},
		{"loop1.example.com.", zone.TypeA, true},
		{"x.wild.example.com.", zone.TypeA, false},
		{"example.com.", zone.TypeANY, true},
		{"www.example.org.", zone.TypeA, false},
		{".", zone.TypeSOA, false},
		// The packer writes an empty name as no name at all, which produces a
		// question the unpacker cannot read back. It is not a query any client
		// sends, but it is a packet this server can be handed.
		{"", zone.TypeA, false},
	} {
		m := new(wire.Msg)
		m.SetQuestion(s.name, uint16(s.qtype))
		if s.edns {
			m.SetEdns0(4096, false)
		}
		if b, err := m.Pack(); err == nil {
			seeds = append(seeds, b)
		}
	}
	// A client subnet option, well formed in both families and with an
	// address one octet too long (D50), so the walk that measures it has
	// somewhere to start from.
	for _, option := range []wire.EDNS0{
		&wire.EDNS0_SUBNET{Code: wire.EDNS0SUBNET, Family: 1, SourceNetmask: 24, Address: []byte{198, 51, 100, 0}},
		&wire.EDNS0_SUBNET{Code: wire.EDNS0SUBNET, Family: 2, SourceNetmask: 56,
			Address: []byte{0x20, 0x01, 0x0d, 0xb8, 0x12, 0x34, 0x56, 0, 0, 0, 0, 0, 0, 0, 0, 0}},
		&wire.EDNS0_LOCAL{Code: wire.EDNS0SUBNET, Data: []byte{0, 1, 24, 0, 198, 51, 100, 0}},
	} {
		m := new(wire.Msg)
		m.SetQuestion("www.example.com.", wire.TypeA)
		m.SetEdns0(1232, false)
		m.IsEdns0().Option = append(m.IsEdns0().Option, option)
		if b, err := m.Pack(); err == nil {
			seeds = append(seeds, b)
		}
	}
	for _, s := range seeds {
		f.Add(s, false)
		f.Add(s, true)
	}

	f.Fuzz(func(t *testing.T, query []byte, overTCP bool) {
		// A responder per call rather than one for the whole target: it holds
		// scratch and is documented as belonging to a single goroutine, so
		// sharing one here would test something other than the code.
		respondChecked(t, NewResponder(DefaultLimits()), snap, query, overTCP)
	})
}

// respondChecked answers query with r and asserts what must hold of the
// outcome: a readable response, or a deliberate drop and nothing else.
func respondChecked(t *testing.T, r *Responder, snap *Snapshot, query []byte, overTCP bool) {
	t.Helper()

	tr := UDP
	if overTCP {
		tr = TCP
	}
	packed, err := r.Respond(snap, query, testClient, tr, make([]byte, wire.MaxMsgSize))
	if err != nil {
		if packed != nil {
			t.Fatalf("%d octets came back alongside the error %v", len(packed), err)
		}
		if !errors.Is(err, ErrUnanswerable) {
			t.Fatalf("a query failed for a reason other than being unanswerable: %v", err)
		}
		return
	}
	checkResponse(t, query, packed, tr)
}

// FuzzRespondSigned is FuzzRespond against a responder that holds TSIG keys
// and cookie secrets. Without them both checks return at once, and they are
// the two that read attacker-chosen bytes before anything is decided: a
// signature is verified, and a cookie recomputed, for anyone who sends one.
//
// Random bytes almost never make a TSIG record naming a key this server holds,
// so the seeds are real signed queries and spoiled copies of them. They are
// made at the start of each run, because a signature is only good for the
// fudge around its time and a Server Cookie for an hour: seeds kept from an
// earlier run would by then test only the refusals.
func FuzzRespondSigned(f *testing.F) {
	snap := resolveFixture(f)

	held := []TSIGKey{
		testKey("secondary.example.com.", zone.HMACSHA256),
		testKey("other.example.com.", zone.HMACSHA512),
	}
	keys := ring(held...)
	secrets := CookieSecrets{
		Current:  CookieSecret{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
		Previous: CookieSecret{16, 15, 14, 13, 12, 11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1},
	}

	sign := func(m *wire.Msg, key TSIGKey, at time.Time) []byte {
		m.SetTsig(key.Name.String(), key.Algorithm.String(), tsigFudge, at.Unix())
		b, _, err := wire.TsigGenerate(m, key.base64Secret(), "", false)
		if err != nil {
			f.Fatalf("sign a seed: %v", err)
		}
		return b
	}
	question := func(name string, qtype uint16) *wire.Msg {
		m := new(wire.Msg)
		m.SetQuestion(name, qtype)
		m.Id = queryID
		return m
	}

	var seeds [][]byte
	now := time.Now()
	stranger := testKey("stranger.example.com.", zone.HMACSHA256)
	for _, key := range held {
		seeds = append(seeds,
			sign(question("www.example.com.", wire.TypeA), key, now),
			sign(question("example.com.", wire.TypeSOA), key, now),
			sign(question("example.com.", wire.TypeAXFR), key, now),
			sign(question("www.example.com.", wire.TypeA), key, now.Add(-2*tsigFudge*time.Second)),
		)
		spoiled := sign(question("www.example.com.", wire.TypeA), key, now)
		spoiled[len(spoiled)-8] ^= 0xFF // inside the MAC, ahead of the original ID and error
		seeds = append(seeds, spoiled, spoiled[:len(spoiled)-12])
	}
	seeds = append(seeds, sign(question("www.example.com.", wire.TypeA), stranger, now))

	client := []byte{0xC1, 0x1E, 0x47, 0x00, 0xC0, 0x0C, 0x1E, 0x5A}
	elsewhere := netip.MustParseAddr("198.51.100.7")
	for _, cookie := range [][]byte{
		client,
		heldCookie(secrets.Current, client, testClient, 0),
		heldCookie(secrets.Previous, client, testClient, 0),
		heldCookie(secrets.Current, client, testClient, -2*cookieRenewAge),
		heldCookie(secrets.Current, client, testClient, 2*cookieMaxSkew),
		heldCookie(secrets.Current, client, elsewhere, 0),
	} {
		m := question("www.example.com.", wire.TypeA)
		withCookie(cookie)(m)
		if b, err := m.Pack(); err == nil {
			seeds = append(seeds, b)
		}
		signed := question("www.example.com.", wire.TypeA)
		withCookie(cookie)(signed)
		seeds = append(seeds, sign(signed, held[0], now))
	}
	// A cookie and no question: a client fetching a Server Cookie (RFC 7873 §5.4).
	fetch := new(wire.Msg)
	fetch.Id = queryID
	withCookie(client)(fetch)
	if b, err := fetch.Pack(); err == nil {
		seeds = append(seeds, b)
	}

	for _, s := range seeds {
		f.Add(s, false, false)
		f.Add(s, true, false)
		f.Add(s, false, true)
	}

	// underLoad is the state in which a query without a valid cookie is
	// refused rather than answered (D35), which only a datagram can be.
	f.Fuzz(func(t *testing.T, query []byte, overTCP, underLoad bool) {
		r := NewResponder(DefaultLimits())
		r.keys = keyHolderFor(keys)
		r.cookies = cookieHolderFor(secrets)
		if underLoad {
			r.load = meterUnderLoad()
		}
		respondChecked(t, r, snap, query, overTCP)
	})
}

// keyHolderFor publishes keys the way a server does, for a responder a test
// builds by hand.
func keyHolderFor(ring Keyring) *atomic.Pointer[keyHolder] {
	holder := new(atomic.Pointer[keyHolder])
	holder.Store(&keyHolder{ring: ring})
	return holder
}

// FuzzTransferQuery fuzzes the routing of a TCP query to the transfer path,
// which every query over TCP passes through before anything about it has been
// checked. Where the library reads the query as one question, the route has to
// agree with it: a transfer is a query, in class IN, of type AXFR or IXFR, for
// the name asked.
func FuzzTransferQuery(f *testing.F) {
	for _, s := range []struct {
		name  string
		qtype uint16
		shape func(*wire.Msg)
	}{
		{"example.com.", wire.TypeAXFR, nil},
		{"EXAMPLE.com.", wire.TypeAXFR, nil},
		{"example.com.", wire.TypeIXFR, func(m *wire.Msg) {
			m.Ns = append(m.Ns, &wire.SOA{
				Hdr: wire.RR_Header{Name: "example.com.", Rrtype: wire.TypeSOA, Class: wire.ClassINET},
				Ns:  "ns1.example.com.", Mbox: "hostmaster.example.com.", Serial: 7,
			})
		}},
		{"example.com.", wire.TypeAXFR, func(m *wire.Msg) { m.Question[0].Qclass = wire.ClassCHAOS }},
		{"example.com.", wire.TypeAXFR, func(m *wire.Msg) { m.Response = true }},
		{"example.com.", wire.TypeAXFR, func(m *wire.Msg) { m.Opcode = wire.OpcodeNotify }},
		{"www.example.com.", wire.TypeA, nil},
		{".", wire.TypeAXFR, nil},
	} {
		m := new(wire.Msg)
		m.SetQuestion(s.name, s.qtype)
		if s.shape != nil {
			s.shape(m)
		}
		if b, err := m.Pack(); err == nil {
			f.Add(b)
		}
	}
	f.Add(make([]byte, headerLen))

	f.Fuzz(func(t *testing.T, query []byte) {
		apex, qtype, ok := transferQuery(query)

		m := new(wire.Msg)
		if m.Unpack(query) != nil || len(m.Question) != 1 {
			if ok && qtype != zone.TypeAXFR && qtype != zone.TypeIXFR {
				t.Fatalf("routed as a transfer of type %d", qtype)
			}
			return
		}
		q := m.Question[0]
		name, nerr := zone.ParseName(q.Name)
		want := !m.Response && m.Opcode == wire.OpcodeQuery && q.Qclass == wire.ClassINET &&
			(q.Qtype == wire.TypeAXFR || q.Qtype == wire.TypeIXFR) && nerr == nil
		if ok != want {
			t.Fatalf("routed as a transfer %v, want %v for %s %s %s, opcode %d, QR %v",
				ok, want, q.Name, wire.ClassToString[q.Qclass], wire.TypeToString[q.Qtype],
				m.Opcode, m.Response)
		}
		if ok && (apex != name || uint16(qtype) != q.Qtype) {
			t.Fatalf("routed as %s %d, want %s %d", apex, qtype, name, q.Qtype)
		}
	})
}

// FuzzRespondQuestion fuzzes the question rather than the packet.
func FuzzRespondQuestion(f *testing.F) {
	snap := resolveFixture(f)

	for _, s := range []struct {
		name   string
		qtype  uint16
		qclass uint16
	}{
		{"www.example.com.", uint16(zone.TypeA), wire.ClassINET},
		{"WWW.EXAMPLE.COM.", uint16(zone.TypeA), wire.ClassINET},
		{"wWw.eXaMpLe.CoM.", uint16(zone.TypeANY), wire.ClassINET},
		{"x.wild.example.com.", uint16(zone.TypeA), wire.ClassINET},
		{"sub2.example.com.", uint16(zone.TypeNS), wire.ClassINET},
		{"alias.example.com.", uint16(zone.TypeA), wire.ClassINET},
		{"loop1.example.com.", uint16(zone.TypeA), wire.ClassINET},
		{"example.com.", uint16(zone.TypeAXFR), wire.ClassINET},
		{"example.com.", uint16(zone.TypeSOA), wire.ClassCHAOS},
		{`a\.b.example.com.`, uint16(zone.TypeA), wire.ClassINET},
		{`\065.example.com.`, uint16(zone.TypeA), wire.ClassINET},
		{".", uint16(zone.TypeSOA), wire.ClassINET},
		{"a.b.c.d.e.f.g.example.com.", uint16(zone.TypeTXT), wire.ClassINET},
	} {
		f.Add(s.name, s.qtype, s.qclass, false)
	}

	f.Fuzz(func(t *testing.T, name string, qtype, qclass uint16, edns bool) {
		m := new(wire.Msg)
		m.SetQuestion(name, qtype)
		m.Question[0].Qclass = qclass
		if edns {
			m.SetEdns0(1232, false)
		}
		query, err := m.Pack()
		if err != nil {
			return // not a question that can be asked in the first place
		}
		// What was built and what went on the wire are not always the same
		// question: the packer writes a name it cannot read back, an empty one
		// becomes no name at all, and the bytes after it then parse as some
		// other question entirely. The server owes an echo of what it received,
		// so that is what this reads the expectation from. A query the library
		// cannot read back at all is malformed input and belongs in
		// FuzzRespond instead.
		sent := new(wire.Msg)
		if sent.Unpack(query) != nil || len(sent.Question) != 1 {
			return
		}

		r := NewResponder(DefaultLimits())
		packed, err := r.Respond(snap, query, testClient, UDP, make([]byte, wire.MaxMsgSize))
		if err != nil {
			t.Fatalf("a well-formed query was refused a response: %v", err)
		}
		checkResponse(t, query, packed, UDP)

		got := new(wire.Msg)
		if err := got.Unpack(packed); err != nil {
			t.Fatalf("the response does not parse: %v", err)
		}
		if len(got.Question) != 1 {
			t.Fatalf("the response echoes %d questions, want the one that was asked",
				len(got.Question))
		}
		// The comparison is on the wire bytes, not on the printed names. Two
		// spellings can encode to the same name, "\065" and "A" are the same
		// octet, and it is the octets a resolver checks its 0x20 nonce
		// against. Comparing what the library printed would fail on a
		// difference the wire does not have.
		if want, echoed := qname(t, query), qname(t, packed); !bytes.Equal(want, echoed) {
			t.Fatalf("the query name came back as % x, want % x exactly", echoed, want)
		}
		if q, w := got.Question[0], sent.Question[0]; q.Qtype != w.Qtype || q.Qclass != w.Qclass {
			t.Fatalf("the question came back as type %d class %d, want %d and %d",
				q.Qtype, q.Qclass, w.Qtype, w.Qclass)
		}

		switch got.Rcode {
		case wire.RcodeSuccess, wire.RcodeNameError, wire.RcodeRefused,
			wire.RcodeNotImplemented, wire.RcodeServerFailure:
		default:
			t.Fatalf("rcode = %s, which is not one this server decides to send",
				wire.RcodeToString[got.Rcode])
		}
		if got.Rcode == wire.RcodeNameError && !got.Authoritative {
			t.Fatal("a denial was sent without AA, so it asserts nothing")
		}
	})
}
