package dns

import (
	"encoding/binary"
	"fmt"
	"net"
	"slices"
	"testing"
	"time"

	wire "github.com/miekg/dns"

	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// ring is the keys a test server holds.
func ring(keys ...TSIGKey) Keyring {
	out := make(Keyring, len(keys))
	for _, k := range keys {
		out[k.Name] = k
	}
	return out
}

// testKey is one key, with a secret long enough for its algorithm
// (RFC 8945 §8).
func testKey(name string, alg zone.TSIGAlgorithm) TSIGKey {
	secret := make([]byte, alg.SecretBytes())
	for i := range secret {
		secret[i] = byte(i * 7)
	}
	return TSIGKey{Name: zone.MustParseName(name), Algorithm: alg, Secret: secret}
}

// signedTransfer sends one transfer request signed with key and reads the whole
// answer back, verifying every message the way a secondary does.
//
// at is the moment the request claims to have been signed. The zero time means
// now, and anything else is how the clock refusal below is provoked.
func signedTransfer(t *testing.T, addr, apex string, key TSIGKey, at time.Time) []*wire.Msg {
	t.Helper()

	if at.IsZero() {
		at = time.Now()
	}
	m := new(wire.Msg)
	m.SetAxfr(apex)
	m.Id = queryID
	m.SetTsig(key.Name.String(), key.Algorithm.String(), tsigFudge, at.Unix())
	query, requestMAC, err := wire.TsigGenerate(m, key.base64Secret(), "", false)
	if err != nil {
		t.Fatalf("sign the request: %v", err)
	}

	conn := dialTCP(t, addr)
	writeFramed(t, conn, query)

	var (
		msgs []*wire.Msg
		soas int
		prev = requestMAC
	)
	for {
		raw := readFramed(t, conn)
		m := parse(t, raw)
		msgs = append(msgs, m)

		// Every message of an answer to a signed request is signed, and each
		// after the first covers the one before it (RFC 8945 §5.3.1).
		if m.IsTsig() != nil && m.IsTsig().Error == 0 {
			timersOnly := len(msgs) > 1
			if verr := wire.TsigVerify(raw, key.base64Secret(), prev, timersOnly); verr != nil {
				t.Errorf("message %d does not verify: %v", len(msgs), verr)
			}
			prev = m.IsTsig().MAC
		}
		// So is a refusal over the clock. The library verifies no NOTAUTH, which
		// leaves working the MAC out again.
		if sig := m.IsTsig(); sig != nil && sig.Error == wire.RcodeBadTime {
			if _, mac, gerr := wire.TsigGenerate(m.Copy(), key.base64Secret(), requestMAC, false); gerr != nil || mac != sig.MAC {
				t.Errorf("the MAC of the refusal is %s, want %s (%v)", sig.MAC, mac, gerr)
			}
		}

		if m.Rcode != wire.RcodeSuccess || len(m.Answer) == 0 {
			return msgs
		}
		for _, rr := range m.Answer {
			if _, ok := rr.(*wire.SOA); ok {
				soas++
			}
		}
		if soas >= 2 {
			return msgs
		}
	}
}

// tsigOf is the TSIG record on a message, or a failure saying there was none.
func tsigOf(t *testing.T, m *wire.Msg) *wire.TSIG {
	t.Helper()
	rr := m.IsTsig()
	if rr == nil {
		t.Fatalf("the message carries no TSIG: %v", m)
	}
	return rr
}

func TestTransferToAKeyFromAnyAddress(t *testing.T) {
	t.Parallel()

	// The point of a key: the address is not on any list, and the transfer is
	// served anyway (D28).
	key := testKey("secondary.example.com.", zone.HMACSHA256)
	snap := resolveFixture(t)
	s := startServer(t, snap, Config{
		Transfers: Allow{Keys: []zone.Name{key.Name}},
		Keys:      ring(key),
	})

	msgs := signedTransfer(t, s.Addr().String(), "example.com.", key, time.Time{})
	got := transferred(msgs)
	if want := snap.zoneAt(zone.MustParseName("example.com.")).count + 1; len(got) != want {
		t.Fatalf("the transfer carried %d records, want %d", len(got), want)
	}
	for i, m := range msgs {
		if m.IsTsig() == nil {
			t.Errorf("message %d of the transfer is unsigned", i)
		}
	}
}

func TestAnUnsignedRequestStillNeedsTheAddressList(t *testing.T) {
	t.Parallel()

	key := testKey("secondary.example.com.", zone.HMACSHA256)
	s := startServer(t, resolveFixture(t), Config{
		Transfers: Allow{Keys: []zone.Name{key.Name}},
		Keys:      ring(key),
	})

	// Naming a key does not open the door to everybody; an unsigned request
	// from the loopback is still refused.
	msgs := askAXFR(t, s.Addr().String(), "example.com.")
	if msgs[0].Rcode != wire.RcodeRefused {
		t.Errorf("rcode is %s, want REFUSED", wire.RcodeToString[msgs[0].Rcode])
	}
	if msgs[0].IsTsig() != nil {
		t.Error("an answer to an unsigned request carries a TSIG")
	}
}

func TestASignedRequestIsRefusedWhenTheKeyIsNotOnTheList(t *testing.T) {
	t.Parallel()

	// The signature verifies, so this is not a TSIG failure. It is the
	// ordinary refusal: this key may not transfer.
	key := testKey("stranger.example.com.", zone.HMACSHA256)
	s := startServer(t, resolveFixture(t), Config{
		Transfers: Allow{Keys: []zone.Name{zone.MustParseName("secondary.example.com.")}},
		Keys:      ring(key),
	})

	msgs := signedTransfer(t, s.Addr().String(), "example.com.", key, time.Time{})
	if msgs[0].Rcode != wire.RcodeRefused {
		t.Errorf("rcode is %s, want REFUSED", wire.RcodeToString[msgs[0].Rcode])
	}
}

func TestARequestSignedWithAKeyThisServerDoesNotHold(t *testing.T) {
	t.Parallel()

	key := testKey("stranger.example.com.", zone.HMACSHA256)
	s := startServer(t, resolveFixture(t), Config{Transfers: loopback})

	msgs := signedTransfer(t, s.Addr().String(), "example.com.", key, time.Time{})
	m := msgs[0]
	if m.Rcode != wire.RcodeNotAuth {
		t.Errorf("rcode is %s, want NOTAUTH (RFC 8945 §5.2.1)", wire.RcodeToString[m.Rcode])
	}
	rr := tsigOf(t, m)
	if rr.Error != wire.RcodeBadKey {
		t.Errorf("TSIG error is %d, want BADKEY", rr.Error)
	}
	// §5.2.1: the refusal goes back unsigned, because there is nothing to sign
	// it with.
	if rr.MAC != "" {
		t.Errorf("the refusal carries a MAC of %q, want none", rr.MAC)
	}
	// Unsigned is not the same as blank. A client reading back a zero where it
	// sent a time reports that the clocks disagree, which is not what happened.
	if rr.TimeSigned == 0 {
		t.Error("the refusal echoes no time signed, which reads as a clock problem")
	}
}

func TestARequestWhoseSignatureDoesNotVerify(t *testing.T) {
	t.Parallel()

	held := testKey("secondary.example.com.", zone.HMACSHA256)
	// Same name, different secret: this is what an operator who typed one of
	// the two ends wrong produces.
	wrong := held
	wrong.Secret = append([]byte("wrong"), held.Secret[5:]...)

	s := startServer(t, resolveFixture(t), Config{
		Transfers: Allow{Keys: []zone.Name{held.Name}},
		Keys:      ring(held),
	})

	msgs := signedTransfer(t, s.Addr().String(), "example.com.", wrong, time.Time{})
	m := msgs[0]
	if m.Rcode != wire.RcodeNotAuth {
		t.Errorf("rcode is %s, want NOTAUTH", wire.RcodeToString[m.Rcode])
	}
	rr := tsigOf(t, m)
	if rr.Error != wire.RcodeBadSig {
		t.Errorf("TSIG error is %d, want BADSIG (RFC 8945 §5.2.2)", rr.Error)
	}
	if rr.MAC != "" {
		t.Errorf("the refusal carries a MAC of %q, want none", rr.MAC)
	}
	if len(m.Answer) != 0 {
		t.Errorf("a refused request was answered with %d records", len(m.Answer))
	}
}

func TestARequestSignedTooLongAgo(t *testing.T) {
	t.Parallel()

	key := testKey("secondary.example.com.", zone.HMACSHA256)
	s := startServer(t, resolveFixture(t), Config{
		Transfers: Allow{Keys: []zone.Name{key.Name}},
		Keys:      ring(key),
	})

	// Well outside the fudge window in either direction.
	stale := time.Now().Add(-2 * tsigFudge * time.Second)
	msgs := signedTransfer(t, s.Addr().String(), "example.com.", key, stale)

	m := msgs[0]
	if m.Rcode != wire.RcodeNotAuth {
		t.Errorf("rcode is %s, want NOTAUTH", wire.RcodeToString[m.Rcode])
	}
	rr := tsigOf(t, m)
	if rr.Error != wire.RcodeBadTime {
		t.Errorf("TSIG error is %d, want BADTIME (RFC 8945 §5.2.3)", rr.Error)
	}
	// Unlike the other two this one is signed, and carries this server's clock,
	// which is what lets a client see how far apart the two are.
	if rr.MAC == "" {
		t.Error("the BADTIME refusal is unsigned; a client cannot trust the time in it")
	}
	if rr.OtherLen != 6 || rr.OtherData == "" {
		t.Errorf("other data is %d octets (%q), want six holding this server's clock",
			rr.OtherLen, rr.OtherData)
	}
}

func TestARequestSignedWithTheWrongAlgorithm(t *testing.T) {
	t.Parallel()

	held := testKey("secondary.example.com.", zone.HMACSHA256)
	other := testKey("secondary.example.com.", zone.HMACSHA512)

	s := startServer(t, resolveFixture(t), Config{
		Transfers: Allow{Keys: []zone.Name{held.Name}},
		Keys:      ring(held),
	})

	msgs := signedTransfer(t, s.Addr().String(), "example.com.", other, time.Time{})
	if rr := tsigOf(t, msgs[0]); rr.Error != wire.RcodeBadKey {
		t.Errorf("TSIG error is %d, want BADKEY: the key does not sign with that", rr.Error)
	}
}

func TestAServerWithNoKeysRefusesASignedRequest(t *testing.T) {
	t.Parallel()

	key := testKey("secondary.example.com.", zone.HMACSHA256)
	s := startServer(t, resolveFixture(t), Config{Transfers: loopback})

	msgs := signedTransfer(t, s.Addr().String(), "example.com.", key, time.Time{})
	if rr := tsigOf(t, msgs[0]); rr.Error != wire.RcodeBadKey {
		t.Errorf("TSIG error is %d, want BADKEY", rr.Error)
	}

	// A query for the serial comes first, and is no different.
	query := packQuery(t, "example.com.", zone.TypeSOA, func(m *wire.Msg) {
		m.SetTsig(key.Name.String(), key.Algorithm.String(), tsigFudge, time.Now().Unix())
	})
	m := parse(t, askUDP(t, s.Addr().String(), query))
	if rr := tsigOf(t, m); m.Rcode != wire.RcodeNotAuth || rr.Error != wire.RcodeBadKey || len(m.Answer) > 0 {
		t.Errorf("a signed query is answered %s with the TSIG error %d and %d records, want NOTAUTH, BADKEY and none",
			wire.RcodeToString[m.Rcode], rr.Error, len(m.Answer))
	}
}

func TestASignedTransferSpansMessages(t *testing.T) {
	t.Parallel()

	// The chain of MACs is what a multi-message answer needs, and it only
	// shows up once there is more than one message. signedTransfer verifies
	// each one against the last, so reaching the end is the assertion.
	key := testKey("secondary.example.com.", zone.HMACSHA256)
	z := newZone(t, "big.example.")
	lines := make([]string, 0, 4000)
	for i := range 4000 {
		lines = append(lines, hostLine(i))
	}
	snap := build(t, z, lines...)

	s := startServer(t, snap, Config{
		Transfers: Allow{Keys: []zone.Name{key.Name}},
		Keys:      ring(key),
	})

	msgs := signedTransfer(t, s.Addr().String(), "big.example.", key, time.Time{})
	if len(msgs) < 2 {
		t.Fatalf("the transfer fitted in %d message; this proves nothing about the chain", len(msgs))
	}
	if got, want := len(transferred(msgs)), snap.zoneAt(z.Name).count+1; got != want {
		t.Errorf("the transfer carried %d records, want %d", got, want)
	}
}

// hostLine is one A record, numbered so that four thousand of them do not fit
// in one message.
func hostLine(i int) string {
	return fmt.Sprintf("host%d.big.example. 300 IN A 192.0.2.%d", i, i%256)
}

// signedQuery asks one ordinary question, signed, and reads the answer back.
func signedQuery(t *testing.T, addr, name string, typ zone.RRType, key TSIGKey) *wire.Msg {
	t.Helper()
	return signedQueryOn(t, dialTCP(t, addr), queryID, name, typ, key)
}

// signedQueryOn is signedQuery on a connection that is there already.
func signedQueryOn(t *testing.T, conn net.Conn, id uint16, name string, typ zone.RRType, key TSIGKey) *wire.Msg {
	t.Helper()

	m := new(wire.Msg)
	m.SetQuestion(name, uint16(typ))
	m.Id = id
	m.SetTsig(key.Name.String(), key.Algorithm.String(), tsigFudge, time.Now().Unix())
	query, requestMAC, err := wire.TsigGenerate(m, key.base64Secret(), "", false)
	if err != nil {
		t.Fatalf("sign the query: %v", err)
	}

	writeFramed(t, conn, query)
	raw := readFramed(t, conn)
	got := parse(t, raw)

	// The way a secondary checks it, which is the whole point: BIND discards
	// an answer to a signed query that comes back unsigned.
	//
	// On a copy, because verifying rewrites the header count in place and the
	// message would then read as though it had never carried a signature.
	if verr := wire.TsigVerify(slices.Clone(raw), key.base64Secret(), requestMAC, false); verr != nil {
		t.Errorf("the answer does not verify: %v", verr)
	}
	return got
}

// A connection is there for more than one question (RFC 7766 §6.2.1), and the
// answer to each carries the ID of its own.
func TestSignedQueriesShareAConnection(t *testing.T) {
	t.Parallel()

	key := testKey("secondary.example.com.", zone.HMACSHA256)
	s := startServer(t, resolveFixture(t), Config{Keys: ring(key)})
	conn := dialTCP(t, s.Addr().String())
	for id := uint16(0xAB00); id < 0xAB03; id++ {
		if m := signedQueryOn(t, conn, id, "www.example.com.", zone.TypeA, key); m.Id != id || len(m.Answer) == 0 {
			t.Errorf("the answer to %#x has the ID %#x and %d records", id, m.Id, len(m.Answer))
		}
	}
}

// An ordinary query, not a transfer. BIND signs the SOA refresh it sends before
// asking for a zone whenever a key is configured for the primary, and discards
// an unsigned answer to it, so a secondary configured with a key never reaches
// the transfer at all. RFC 8945 §5.3 requires the response to be signed.
func TestASignedQueryIsAnsweredSigned(t *testing.T) {
	t.Parallel()

	key := testKey("secondary.example.com.", zone.HMACSHA256)
	s := startServer(t, resolveFixture(t), Config{Keys: ring(key)})

	m := signedQuery(t, s.Addr().String(), "example.com.", zone.TypeSOA, key)
	if m.Rcode != wire.RcodeSuccess {
		t.Errorf("rcode is %s, want NOERROR", wire.RcodeToString[m.Rcode])
	}
	if m.IsTsig() == nil {
		t.Fatal("the answer is unsigned")
	}
	if len(m.Answer) != 1 {
		t.Fatalf("it carries %d records, want the start of authority", len(m.Answer))
	}
	if _, ok := m.Answer[0].(*wire.SOA); !ok {
		t.Errorf("it answers with %s", m.Answer[0])
	}
}

// Signing a query grants nothing on the query path. It is answered the same
// way an unsigned one is, and the signature only says who asked.
func TestASignedQueryIsAnsweredLikeAnyOther(t *testing.T) {
	t.Parallel()

	key := testKey("secondary.example.com.", zone.HMACSHA256)
	s := startServer(t, resolveFixture(t), Config{Keys: ring(key)})

	m := signedQuery(t, s.Addr().String(), "www.example.invalid.", zone.TypeA, key)
	if m.Rcode != wire.RcodeRefused {
		t.Errorf("rcode is %s, want REFUSED for a zone this server does not hold",
			wire.RcodeToString[m.Rcode])
	}
	if m.IsTsig() == nil {
		t.Error("the refusal is unsigned")
	}
}

func TestAQueryWhoseSignatureDoesNotHold(t *testing.T) {
	t.Parallel()

	held := testKey("secondary.example.com.", zone.HMACSHA256)
	wrong := held
	wrong.Secret = append([]byte("wrong"), held.Secret[5:]...)
	s := startServer(t, resolveFixture(t), Config{Keys: ring(held)})

	m := new(wire.Msg)
	m.SetQuestion("www.example.com.", uint16(zone.TypeA))
	m.Id = queryID
	m.SetTsig(wrong.Name.String(), wrong.Algorithm.String(), tsigFudge, time.Now().Unix())
	query, _, err := wire.TsigGenerate(m, wrong.base64Secret(), "", false)
	if err != nil {
		t.Fatalf("sign the query: %v", err)
	}

	conn := dialTCP(t, addrOf(t, s))
	writeFramed(t, conn, query)
	got := parse(t, readFramed(t, conn))

	if got.Rcode != wire.RcodeNotAuth {
		t.Errorf("rcode is %s, want NOTAUTH", wire.RcodeToString[got.Rcode])
	}
	if rr := tsigOf(t, got); rr.Error != wire.RcodeBadSig {
		t.Errorf("TSIG error is %d, want BADSIG", rr.Error)
	}
	// Nothing is resolved for a request this server cannot attribute.
	if len(got.Answer) != 0 {
		t.Errorf("a refused query was answered with %d records", len(got.Answer))
	}
}

// addrOf is the address a test server is listening on.
func addrOf(t *testing.T, s *Server) string {
	t.Helper()
	return s.Addr().String()
}

// An unsigned query is what almost every query is, and nothing about it
// changes.
func TestAnUnsignedQueryIsUntouched(t *testing.T) {
	t.Parallel()

	key := testKey("secondary.example.com.", zone.HMACSHA256)
	s := startServer(t, resolveFixture(t), Config{Keys: ring(key)})

	conn := dialTCP(t, s.Addr().String())
	writeFramed(t, conn, packQuery(t, "www.example.com.", zone.TypeA))
	m := parse(t, readFramed(t, conn))

	if m.Rcode != wire.RcodeSuccess {
		t.Errorf("rcode is %s, want NOERROR", wire.RcodeToString[m.Rcode])
	}
	if m.IsTsig() != nil {
		t.Error("an unsigned query was answered with a signature")
	}
}

// withEmptyTSIG packs m and appends a TSIG record with no data at all. It is
// the one shape of the record that unpacks and still cannot be read: there is
// no algorithm, no time and no MAC, and echoing it back packs an algorithm name
// of no octets, which nothing can parse.
func withEmptyTSIG(t *testing.T, m *wire.Msg) []byte {
	t.Helper()

	query, err := m.Pack()
	if err != nil {
		t.Fatalf("pack the query: %v", err)
	}
	owner := make([]byte, 256)
	n, err := wire.PackDomainName("secondary.example.com.", owner, 0, nil, false)
	if err != nil {
		t.Fatalf("pack the key name: %v", err)
	}
	query = append(query, owner[:n]...)
	// Type TSIG, class ANY, a TTL of zero and no data.
	query = append(query, 0x00, 0xfa, 0x00, 0xff, 0, 0, 0, 0, 0, 0)
	binary.BigEndian.PutUint16(query[10:], binary.BigEndian.Uint16(query[10:])+1)
	return query
}

// RFC 8945 §5.2: a TSIG that cannot be interpreted makes the message corrupt,
// and the answer is FORMERR with no TSIG of its own. FuzzRespondSigned found it.
func TestASignatureWithNoDataIsMalformed(t *testing.T) {
	t.Parallel()

	key := testKey("secondary.example.com.", zone.HMACSHA256)
	s := startServer(t, resolveFixture(t), Config{
		Transfers: Allow{Keys: []zone.Name{key.Name}},
		Keys:      ring(key),
	})

	for name, typ := range map[string]zone.RRType{"query": zone.TypeA, "transfer": zone.TypeAXFR} {
		t.Run(name, func(t *testing.T) {
			m := new(wire.Msg)
			m.SetQuestion("example.com.", uint16(typ))
			m.Id = queryID

			conn := dialTCP(t, addrOf(t, s))
			writeFramed(t, conn, withEmptyTSIG(t, m))
			got := parse(t, readFramed(t, conn))

			if got.Rcode != wire.RcodeFormatError {
				t.Errorf("rcode is %s, want FORMERR", wire.RcodeToString[got.Rcode])
			}
			if got.IsTsig() != nil {
				t.Error("the answer carries a TSIG, and there is nothing to sign it with")
			}
			if len(got.Answer) != 0 {
				t.Errorf("a malformed request was answered with %d records", len(got.Answer))
			}
		})
	}
}

// The wire library verifies in place: it lowers the record count and writes the
// original ID over the header's. A forwarder that gave the query an ID of its
// own is the ordinary case where the two differ (RFC 8945 §4.2), and the query
// a responder was handed must come out of the check as it went in.
// FuzzRespondSigned found it.
func TestVerifyingASignatureLeavesTheQueryAlone(t *testing.T) {
	t.Parallel()

	key := testKey("secondary.example.com.", zone.HMACSHA256)
	m := new(wire.Msg)
	m.SetQuestion("example.com.", uint16(zone.TypeSOA))
	m.Id = queryID
	m.SetTsig(key.Name.String(), key.Algorithm.String(), tsigFudge, time.Now().Unix())
	query, _, err := wire.TsigGenerate(m, key.base64Secret(), "", false)
	if err != nil {
		t.Fatalf("sign the query: %v", err)
	}
	binary.BigEndian.PutUint16(query, queryID+1)

	req := new(wire.Msg)
	if err := req.Unpack(query); err != nil {
		t.Fatalf("unpack the query: %v", err)
	}
	before := slices.Clone(query)
	if _, err := verifyTSIG(ring(key), query, req); err != nil {
		t.Errorf("a query forwarded under another ID does not verify: %v", err)
	}
	if !slices.Equal(query, before) {
		t.Error("checking the signature rewrote the query")
	}
}

// A signature takes room as well, and a long key name or a long MAC a lot of
// it. What a client said it takes holds for the signed answer.
func TestASignedAnswerFitsTheClient(t *testing.T) {
	t.Parallel()

	key := testKey("a-rather-long-name-for-the-key-of-the-secondary.transfer.keys.example.com.", zone.HMACSHA512)
	lines := make([]string, 0, 210)
	for i := range 200 {
		lines = append(lines, fmt.Sprintf("many.example.com. 300 IN A 192.0.2.%d", i))
	}
	for i := range 10 {
		lines = append(lines, fmt.Sprintf("few.example.com. 300 IN A 192.0.2.%d", i))
	}
	s := startServer(t, build(t, newZone(t, "example.com."), lines...), Config{Keys: ring(key)})

	for _, tc := range []struct {
		name    string
		edns    uint16
		answers bool
		cut     bool
	}{
		{"many.example.com.", 0, false, true},
		{"many.example.com.", 512, false, true},
		{"many.example.com.", 1232, true, true},
		// What fits with its signature is not cut off over a guess at the room.
		{"few.example.com.", 0, true, false},
	} {
		t.Run(fmt.Sprintf("%s in %d", tc.name, tc.edns), func(t *testing.T) {
			t.Parallel()
			m := new(wire.Msg)
			m.SetQuestion(tc.name, wire.TypeA)
			m.Id = queryID
			if tc.edns > 0 {
				m.SetEdns0(tc.edns, false)
			}
			m.SetTsig(key.Name.String(), key.Algorithm.String(), tsigFudge, time.Now().Unix())
			query, requestMAC, err := wire.TsigGenerate(m, key.base64Secret(), "", false)
			if err != nil {
				t.Fatalf("sign the query: %v", err)
			}
			raw := askUDP(t, s.Addr().String(), query)
			got := parse(t, raw)

			if limit := max(int(tc.edns), wire.MinMsgSize); len(raw) > limit {
				t.Errorf("the answer is %d octets, and the client takes %d", len(raw), limit)
			}
			if got.Truncated != tc.cut || len(got.Answer) > 0 != tc.answers || got.Rcode != wire.RcodeSuccess {
				t.Errorf("%d answers, truncated %v, %s; want answers %v, truncated %v, NOERROR",
					len(got.Answer), got.Truncated, wire.RcodeToString[got.Rcode], tc.answers, tc.cut)
			}
			if len(got.Question) != 1 || (got.IsEdns0() != nil) != (tc.edns > 0) {
				t.Errorf("it carries %d questions and the OPT %v", len(got.Question), got.IsEdns0())
			}
			if verr := wire.TsigVerify(slices.Clone(raw), key.base64Secret(), requestMAC, false); verr != nil {
				t.Errorf("the answer does not verify: %v", verr)
			}
		})
	}
}
