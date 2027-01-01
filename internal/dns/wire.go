package dns

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	wire "github.com/miekg/dns"

	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// headerLen is the fixed size of a message header, in octets (RFC 1035 §4.1.1).
// A message shorter than this carries no question and no ID to answer with.
const headerLen = 12

// safeUDPResponse is the largest UDP response this server sends unless it is
// configured otherwise.
const safeUDPResponse = 1232

// ErrUnanswerable reports a query that no response can be built for, so the
// only correct action is to drop it.
var ErrUnanswerable = errors.New("dns: the query cannot be answered and must be dropped")

// Transport is how a query reached the server.
//
// It decides how large a response may grow and whether truncation applies at
// all: RFC 1035 §4.2.1 caps an unextended datagram at 512 octets, while §4.2.2
// frames a stream message with a two-octet length instead.
type Transport uint8

const (
	// UDP is a datagram. A response too large for the requestor's buffer is
	// truncated and marked, so the client retries over TCP.
	UDP Transport = iota
	// TCP is a stream, where a response is not truncated for size.
	TCP
)

// Limits bound what the message layer will send.
type Limits struct {
	// MaxUDPResponse caps a UDP response however large a buffer the requestor
	// advertises. A requestor may claim to accept 4096 octets; whether the path
	// between us carries them is not something it can know.
	MaxUDPResponse uint16
}

// DefaultLimits returns the limits a server runs with unless an operator says
// otherwise.
func DefaultLimits() Limits { return Limits{MaxUDPResponse: safeUDPResponse} }

// Responder turns the bytes of a query into the bytes of a response.
//
// It holds the scratch one exchange needs (the parsed query, the response
// being assembled, the resolved answer) and reuses all of it, so a Responder
// belongs to a single worker goroutine and is **not** safe for concurrent use.
// A server keeps one per reader.
type Responder struct {
	limits Limits

	// keys is where the server publishes its TSIG keys, or nil for a responder
	// nobody wired one into. A pointer to the holder rather than a copy of the
	// ring, so that a key created while this responder is alive is seen by the
	// next query it answers.
	keys *atomic.Pointer[keyHolder]

	// cookies is where the server publishes its cookie secrets, and is nil for
	// a responder nobody wired one into. A pointer for the reason keys is one:
	// a rotation reaches the next query rather than the next restart.
	cookies *atomic.Pointer[cookieHolder]

	// signer signs the response to a signed query, and is nil for the ordinary
	// unsigned one.
	signer *tsigSigner

	req  wire.Msg
	resp wire.Msg
	ans  Answer

	// opt is the OPT record of the response, and ede the extended error inside
	// it. Both are fields rather than values built per query, so that attaching
	// them costs no allocation.
	opt    wire.OPT
	ede    wire.EDNS0_EDE
	hasEDE bool

	// cookie is the cookie option of the response and cookieOut the octets in
	// it; cookieIn is where the query's own is decoded to. hasCookie says
	// whether one is going back at all, which it is only when the query
	// brought one.
	cookie      wire.EDNS0_COOKIE
	cookieIn    [clientCookieLen + maxServerCookie]byte
	cookieOut   [cookieLen]byte
	hasCookie   bool
	cookieValid bool

	// subnet is the client subnet option of the response, the query's own
	// with a scope of 0, and hasSubnet whether one is going back, which it is
	// only when the query brought one (RFC 7871 §7.2.1, docs/decisions/ D50).
	subnet    wire.EDNS0_SUBNET
	hasSubnet bool

	// resolvers is where the server publishes the resolvers whose word on a
	// client is believed, and is nil for a responder nobody wired one into.
	resolvers *atomic.Pointer[resolverHolder]

	// load reports whether the datagram readers are keeping up, and is nil on
	// a path that is never refused: a stream client has proved its address by
	// completing a handshake, which is what a cookie is for.
	load *loadMeter

	// ev is what the last exchange looked like, for whoever is watching. It is
	// filled as the exchange goes rather than reconstructed afterwards,
	// because by then the responder has been handed the next query.
	ev Event
}

// NewResponder returns a responder bound to the given limits.
//
// A zero MaxUDPResponse means "unset" and takes the default. One below the 512
// octets of RFC 1035 §4.2.1 is raised to 512, because RFC 6891 §6.2.3 says a
// smaller advertised value is to be read as 512 and there is no reason for our
// own ceiling to behave differently.
func NewResponder(limits Limits) *Responder {
	switch {
	case limits.MaxUDPResponse == 0:
		limits.MaxUDPResponse = safeUDPResponse
	case limits.MaxUDPResponse < wire.MinMsgSize:
		limits.MaxUDPResponse = wire.MinMsgSize
	}
	return &Responder{limits: limits}
}

// Respond answers query from snap and returns the response as bytes.
//
// from is the address the query arrived from. A Server Cookie is computed over
// it (RFC 9018 §4.4), so a cookie handed to one client is worthless to any
// other, and an address nobody can forge is the whole point of the exchange.
//
// The response is packed into out when it fits; otherwise a new buffer is
// allocated, so a caller that wants neither should hand over a buffer of the
// largest message it is willing to send. The returned slice aliases out, and is
// only valid until the next call.
func (r *Responder) Respond(
	snap *Snapshot, query []byte, from netip.Addr, tr Transport, out []byte,
) ([]byte, error) {
	// Cleared first: the responder is reused, and an event left over from the
	// previous query would describe this one wrongly on every path that gives
	// up before filling it in.
	r.ev = Event{Dropped: true}

	if len(query) < headerLen {
		return nil, ErrUnanswerable
	}

	// A header this long always parses, so whatever else fails below, the ID
	// and the flags are readable and a response can name the query it answers.
	//
	// It fills the sections up to the one that fails and leaves the rest as they
	// are, which is as the query before this one had them.
	r.req.Answer, r.req.Ns, r.req.Extra = nil, nil, nil
	unpackErr := r.req.Unpack(query)
	if len(r.req.Question) == 1 {
		q := r.req.Question[0]
		r.ev.Name, r.ev.Type, r.ev.Class = q.Name, zone.RRType(q.Qtype), zone.Class(q.Qclass)
	}
	if r.req.Response {
		return nil, ErrUnanswerable
	}
	reqOPT := r.req.IsEdns0()

	r.begin()

	// A signed query is answered signed, whatever the answer turns out to be
	// (RFC 8945 §5.3). This is not a transfer-only concern: BIND signs the SOA
	// refresh it sends before asking for a zone, and discards an unsigned
	// answer to it, so a secondary configured with a key never gets as far as
	// the transfer.
	// Only a message that parsed: whatever survived a failed unpack is not
	// something to verify a MAC against, and the table below has an answer for
	// it already.
	if unpackErr == nil {
		if err := r.checkTSIG(query); err != nil {
			var refusal *tsigError
			if errors.As(err, &refusal) {
				return r.refuseTSIG(refusal, out)
			}
			// A TSIG that cannot be read makes the message corrupt (RFC 8945
			// §5.2), and the table below answers it as one that did not parse.
			unpackErr = err
		}
	}

	// The cookie is read before the table below rather than inside it: a
	// malformed one is one of the answers there, and a well formed one has to
	// be answered with a cookie whatever the rest of the query turns out to
	// be.
	cookieOK := unpackErr != nil || r.readCookie(reqOPT, from)
	subnetOK := unpackErr != nil || r.readSubnet(reqOPT, query, from)

	// The order is the table in architecture §2.2, and it is an order
	// rather than a set: a query can be wrong in several ways at once, and the
	// first answer is the one that tells the client the most about what to fix.
	switch {
	case unpackErr != nil:
		// RFC 1035 §4.1.1 has no code for "the rest of your message did not
		// parse". Whatever of the question survived is echoed by begin, so the
		// client can still tell which query went wrong.
		r.fail(wire.RcodeFormatError, wire.ExtendedErrorCodeOther,
			"the query is malformed past its header")

	case r.req.Opcode != wire.OpcodeQuery:
		// NOTIFY is addressed to a secondary and UPDATE to a server that takes
		// dynamic updates. Nothing transfers into this one, so it is never
		// either, and answering would be a claim (docs/decisions/ D27).
		r.fail(wire.RcodeNotImplemented, wire.ExtendedErrorCodeNotSupported,
			"this server implements the QUERY opcode only")

	case len(r.req.Question) != 1 && !r.cookieQuery():
		r.fail(wire.RcodeFormatError, wire.ExtendedErrorCodeOther,
			"a query carries exactly one question")

	case moreThanOneOPT(&r.req):
		r.fail(wire.RcodeFormatError, wire.ExtendedErrorCodeOther,
			"a query carries one OPT record at most")

	case !cookieOK:
		// RFC 7873 §5.2.2: a cookie option of any other length is malformed,
		// and there is nothing to answer it with but the code that says so.
		r.fail(wire.RcodeFormatError, wire.ExtendedErrorCodeOther,
			"the cookie option is not 8 octets, or 16 to 40")

	case reqOPT != nil && reqOPT.Version() != 0:
		// RFC 6891 §6.1.3: answer the version we do implement rather than
		// guessing at one we do not.
		r.fail(wire.RcodeBadVers, wire.ExtendedErrorCodeOther,
			"this server implements EDNS version 0")

	case !subnetOK:
		// RFC 7871 §6: an address in more or fewer octets than its source
		// prefix needs is a malformed option.
		r.fail(wire.RcodeFormatError, wire.ExtendedErrorCodeOther,
			"the client subnet option's address is not as long as its source prefix calls for")

	// Guarded, because the case above no longer guarantees a question: the
	// cookie query of RFC 7873 §5.4 reaches here with none, and asks about no
	// class at all.
	case len(r.req.Question) == 1 && zone.Class(r.req.Question[0].Qclass) != zone.ClassIN:
		// TODO: CH is where version.bind and friends live (RFC 4892). Until
		// they exist there is nothing to say in that class, and saying nothing
		// is what REFUSED means.
		r.fail(wire.RcodeRefused, wire.ExtendedErrorCodeNotSupported,
			"this server answers questions in class IN only")

	case r.refuseCookieless(tr):
		// Nothing is resolved: while the server cannot keep up, a client that
		// has not shown it can receive what it is sent goes first (D35, D38).

	case r.cookieQuery():
		// Nothing was asked, so nothing is answered. The cookie the response
		// carries is what the client came for (RFC 7873 §5.4).

	default:
		r.answer(snap)
	}

	return r.finish(reqOPT, tr, out)
}

// moreThanOneOPT reports what RFC 6891 §6.1.1 has answered with FORMERR.
func moreThanOneOPT(m *wire.Msg) bool {
	n := 0
	for _, rr := range m.Extra {
		if rr.Header().Rrtype == wire.TypeOPT {
			n++
		}
	}
	return n > 1
}

// begin prepares the response for one exchange.
func (r *Responder) begin() {
	r.resp.Id = r.req.Id
	r.resp.Response = true
	r.resp.Opcode = r.req.Opcode
	r.resp.Rcode = wire.RcodeSuccess
	r.resp.Authoritative = false
	r.resp.Truncated = false
	r.resp.Zero = false
	r.resp.AuthenticatedData = false

	// RD is echoed because RFC 1035 §4.1.1 says it is copied into the response;
	// RA stays clear because this server does not recurse and never will
	// (D17).
	r.resp.RecursionDesired = r.req.RecursionDesired
	r.resp.RecursionAvailable = false
	r.resp.CheckingDisabled = r.req.CheckingDisabled

	r.resp.Question = r.resp.Question[:0]
	if len(r.req.Question) == 1 {
		r.resp.Question = append(r.resp.Question, r.req.Question[0])
	}
	r.resp.Answer = r.resp.Answer[:0]
	r.resp.Ns = r.resp.Ns[:0]
	r.resp.Extra = r.resp.Extra[:0]

	r.ede = wire.EDNS0_EDE{}
	r.hasEDE = false
	r.hasCookie = false
	r.cookieValid = false
	r.hasSubnet = false
	r.ev.Refused = NotRefused
	r.signer = nil
}

// checkTSIG verifies a signature the query carries, and reports the refusal
// RFC 8945 §5.2 asks for where it does not hold.
//
// A query carrying none is the ordinary case and costs a nil check.
func (r *Responder) checkTSIG(query []byte) error {
	// Without any key a signature is refused as one by an unknown key is.
	var ring Keyring
	if r.keys != nil {
		if holder := r.keys.Load(); holder != nil {
			ring = holder.ring
		}
	}

	signed, err := verifyTSIG(ring, query, &r.req)
	if err != nil {
		return err
	}
	r.signer = signed.signer
	return nil
}

// refuseTSIG answers a query whose signature did not hold.
//
// Nothing is resolved: a request this server cannot attribute gets the refusal
// and no data, whatever it asked for.
func (r *Responder) refuseTSIG(refusal *tsigError, out []byte) ([]byte, error) {
	r.resp.Rcode = wire.RcodeNotAuth

	packed, err := signRefusal(&r.resp, refusal.rr, refusal.key, refusal.code, time.Now())
	if err != nil {
		return nil, err
	}
	r.ev.Rcode = r.resp.Rcode
	r.ev.Dropped = false
	return append(out[:0], packed...), nil
}

// fail sets the response code and the extended error that explains it.
func (r *Responder) fail(rcode int, code uint16, text string) {
	r.resp.Rcode = rcode
	r.ede = wire.EDNS0_EDE{InfoCode: code, ExtraText: text}
	r.hasEDE = true
}

// answer resolves the question and copies the result into the response.
func (r *Responder) answer(snap *Snapshot) {
	q := r.req.Question[0]

	// Two of an exchange's four allocations are here: the wire library decodes
	// the name out of the packet into presentation form, and ParseName encodes
	// that string straight back to the wire form it came from. Reading the name
	// out of the query bytes with a zone.NameFromWire would leave one.
	//
	// Measured and left alone (docs/decisions/ D12). The kernel is about 95%
	// of what a query costs; these 128 octets are a fraction of the rest, and
	// buying them means a hand-written name parser in the path a malformed
	// packet reaches first. Revisit only if a benchmark on a real interface
	// shows allocation pressure mattering.
	name, err := zone.ParseName(q.Name)
	if err != nil {
		// The wire library accepted this name and we cannot read it, which
		// means the two disagree about what a name is. That is a bug on one
		// side or the other, and the safe reply is the one that does not
		// pretend to have looked the name up.
		r.fail(wire.RcodeFormatError, wire.ExtendedErrorCodeOther,
			"the query name is not one this server can read")
		return
	}

	snap.Resolve(Question{
		Name:  name,
		Class: zone.Class(q.Qclass),
		Type:  zone.RRType(q.Qtype),
	}, &r.ans)

	r.resp.Rcode = r.ans.Rcode
	r.resp.Authoritative = r.ans.Authoritative
	r.resp.Answer = append(r.resp.Answer, r.ans.Answer...)
	r.resp.Ns = append(r.resp.Ns, r.ans.Authority...)
	r.resp.Extra = append(r.resp.Extra, r.ans.Additional...)
	if r.ans.Extended.Present {
		r.ede = wire.EDNS0_EDE{InfoCode: r.ans.Extended.Code, ExtraText: r.ans.Extended.Text}
		r.hasEDE = true
	}

	r.echoCase(q.Name)
}

// echoCase rewrites the owner names in the answer section to the casing the
// client used, wherever they are the name it asked about (0x20 encoding).
func (r *Responder) echoCase(qname string) {
	if !hasUpper(qname) {
		return
	}
	for i, rr := range r.resp.Answer {
		if strings.EqualFold(rr.Header().Name, qname) {
			echoed := wire.Copy(rr)
			echoed.Header().Name = qname
			r.resp.Answer[i] = echoed
		}
	}
}

// hasUpper reports whether s holds an unescaped US-ASCII capital, which is the
// only way a query name can differ from the lowercase form everything is stored
// in (RFC 4343).
func hasUpper(s string) bool {
	for i := range len(s) {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			return true
		}
	}
	return false
}

// askAgainOverTCP cuts the response down to what RFC 8945 §5.3 leaves of one
// that has no room for its signature: the question, and NOERROR with TC set. An
// OPT stays, since a query that brought one is owed one (RFC 6891 §6.1.1).
func (r *Responder) askAgainOverTCP() {
	r.resp.Rcode, r.resp.Truncated = wire.RcodeSuccess, true
	r.resp.Answer, r.resp.Ns = r.resp.Answer[:0], r.resp.Ns[:0]
	r.resp.Extra = slices.DeleteFunc(r.resp.Extra, func(rr wire.RR) bool {
		return rr.Header().Rrtype != wire.TypeOPT
	})
}

// finish attaches EDNS0 where the query asked for it, cuts the response down to
// what the transport carries, and packs it.
func (r *Responder) finish(reqOPT *wire.OPT, tr Transport, out []byte) ([]byte, error) {
	budget := wire.MaxMsgSize
	if tr == UDP {
		budget = wire.MinMsgSize
	}

	if reqOPT != nil {
		// RFC 6891 §6.1.1: a response to a query carrying an OPT carries one.
		// The size in it is what we are willing to receive, which is our own
		// ceiling and has nothing to do with what the requestor advertised.
		r.opt.Hdr = wire.RR_Header{Name: ".", Rrtype: wire.TypeOPT}
		r.opt.SetUDPSize(r.limits.MaxUDPResponse)
		r.opt.SetVersion(0)
		// DO stays clear. Claiming DNSSEC awareness while sending no signatures
		// is how a validating resolver is taught to distrust us.
		r.opt.Option = r.opt.Option[:0]
		if r.hasEDE {
			r.opt.Option = append(r.opt.Option, &r.ede)
		}
		if r.hasCookie {
			// The wire library carries a cookie as hex and decodes it again to
			// pack the response, so a cookie costs this exchange two
			// allocations the ones counted in D12 do not include. Both are
			// inside the library, and the alternative is packing the option
			// ourselves.
			r.cookie.Cookie = hex.EncodeToString(r.cookieOut[:])
			r.opt.Option = append(r.opt.Option, &r.cookie)
		}
		if r.hasSubnet {
			r.opt.Option = append(r.opt.Option, &r.subnet)
		}
		r.resp.Extra = append(r.resp.Extra, &r.opt)

		if tr == UDP {
			advertised := int(reqOPT.UDPSize())
			if advertised < wire.MinMsgSize {
				// RFC 6891 §6.2.3: anything smaller is read as 512.
				advertised = wire.MinMsgSize
			}
			budget = min(advertised, int(r.limits.MaxUDPResponse))
		}
	}

	// Truncate drops the additional section first, then the authority section,
	// then answers, and sets TC only if it had to drop something, which is the
	// order RFC 1035 §4.1.1 and architecture §2.7 ask for. It also
	// decides whether to compress: off for a message that already fits, so the
	// common answer neither compresses nor allocates the map that would take,
	// and on only where compression is what makes the response fit. Setting
	// Compress here would be overwritten either way.
	//
	// On TCP the budget is the largest message a two-octet length prefix can
	// frame (RFC 1035 §4.2.2). It is not a truncation policy: nothing this
	// server builds approaches 64 KiB, and the call is there so that an RRset
	// that somehow did could still be sent as something rather than as garbage.
	if r.signer != nil {
		// A signature is not itself something to truncate, so the room it needs
		// comes off the budget before the sections are cut to fit.
		budget -= r.signer.room()
	}
	r.resp.Truncate(budget)
	// Truncate takes no budget below the 512 octets every client has room for, and
	// does not compress what fits in that.
	if r.signer != nil && r.resp.Len() > budget {
		r.resp.Compress = true
		if r.resp.Len() > budget {
			r.askAgainOverTCP()
		}
	}

	if r.signer != nil {
		signed, serr := r.signer.sign(&r.resp)
		if serr != nil {
			return nil, serr
		}
		r.ev.Rcode = r.resp.Rcode
		r.ev.Truncated = r.resp.Truncated
		r.ev.Dropped = false
		return append(out[:0], signed...), nil
	}

	packed, err := r.resp.PackBuffer(out)
	if err != nil {
		// Everything in the response was either built here or came out of the
		// wire library, so a failure is a bug on this side rather than
		// something a client did.
		return nil, fmt.Errorf("pack the response: %w", err)
	}

	r.ev.Rcode = r.resp.Rcode
	r.ev.Truncated = r.resp.Truncated
	r.ev.Dropped = false

	return packed, nil
}
