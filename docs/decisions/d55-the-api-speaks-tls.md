# D55 — The API speaks TLS, under a certificate each member holds for itself

- Decided: 2026-11-13
- Amends: [D11](d11-config-holds-bootstrap-only.md), [D32](d32-what-else-the-cluster-replicates.md)
- Amended by: [D56](d56-the-self-signed-certificate-is-renewed.md), [D58](d58-a-member-is-changed-through-its-own-start.md), [D68](d68-a-proxy-is-believed-when-it-is-named.md)

## Context

The API and the interface are served over plain HTTP. [D5](d05-tokens-and-sessions.md)
refuses to open a session over plain HTTP from another machine, so since accounts arrived
the interface works from anywhere else only behind a proxy that terminates TLS. A directory sign-in sends the person's password in the request, and the
example configuration answers all of it with one line telling the operator to put a proxy
in front.

D11 names TLS material among what the configuration file holds. Nothing of it was built. The
conventions name three places a certificate comes from: ACME, an upload with its key, or a
request the server writes so that the key never leaves it.

## Decision

**Every member always has a certificate.** On first start it makes a self-signed one and
keeps it in its store. Unlike the cluster transport's ([D43](d43-the-cluster-transport.md)),
this one is written down, because a client that has checked it once has to find the same
one again. It names the host name, `localhost` and the loopback addresses, and the listen
address when that is a specific one. The key is ECDSA P-256. Nothing renews it, so its
validity is long. It is what is served until something replaces it, and what the member
falls back to when that is removed.

**One port speaks both, and plain HTTP only to the machine itself.** The listener looks at a
connection's first byte. A TLS handshake is served with the member's certificate. Plain HTTP
from a loopback address is served as it is today, which keeps `weg` on the server and a proxy
on the same host working unchanged. Plain HTTP from anywhere else is answered only with a
redirect to the same address over HTTPS, with one exception: a `GET` or `HEAD` of
`/api/v1/healthz` is served to anyone. It needs no credential and says only whether the member
serves, and a load balancer's check that counts a redirect as healthy would otherwise call
every member up. A server left at the default `127.0.0.1:8053` behaves as it did before.

**Three sources replace the self-signed certificate, and one of them is in force at a time.**

- An upload: a chain and its key.
- A request: the member makes a key and a CSR for the names it is given, the key stays where
  it was made, and the chain signed for it is uploaded later. A chain that does not match the
  waiting key is refused. One request waits at a time.
- ACME, against Let's Encrypt, its staging directory, or any directory named by URL, with an
  external account binding for a CA that wants one.

Replacing a certificate takes effect at the next connection, without a restart. A private key
is never read back. Every route that manages a certificate needs the `admin` scope.

**ACME is answered with DNS-01, from this server's own zones.** The challenge record is a
commit like any other, through `internal/apply`, so every member answers it and the journal
says why it was there. It is taken away once the order is settled. That means each name has
to sit in a zone this server is authoritative for, and the CA has to be able to ask it:
through a public delegation for Let's Encrypt, through its own resolver for a CA run inside
the network. HTTP-01 and TLS-ALPN-01 are not offered, because they need ports 80 and 443,
which belong to whatever else runs on the host. A name this server does not hold gets its
certificate through a request or an upload.

The client is `golang.org/x/crypto/acme`, whose module is already in the build. `lego` would
do the same and bring more than a hundred DNS providers along, none of which this server
needs.

A certificate from ACME is renewed once a third of its lifetime is left. A renewal that fails
is tried again, and the member says why it failed and when the certificate runs out. That
date is a metric whatever the source, so an alert can catch an uploaded certificate before it
expires as well.

**All of it is node-local.** The key, the certificate, a waiting request and the ACME account
and its settings stay on the member and are never replicated, because each member answers
under its own name. The routes describe the member that is asked and are not forwarded to the
leader ([D40](d40-a-write-reaches-the-leader.md)); another member's certificate is managed by
asking that member. The challenge record is the one exception, because it is zone data: a
member that does not lead hands it to the leader like any write, and while quorum is lost
([D10](d10-quorum-loss-is-read-only.md)) nothing is renewed through ACME. A third of the
lifetime is the margin for that.

**`weg` trusts what the system trusts, and otherwise a fingerprint it has been given.**
Against a certificate that does not verify, a person at a terminal is shown the SHA-256 of
its public key and asked once, and the answer is kept beside their sessions. A program names
it with `--fingerprint` or `$WEG_FINGERPRINT`. The member writes the fingerprint to its log
at start and the interface shows it, so it can be checked somewhere other than where it was
offered. It is the public key that is pinned, so a renewal that keeps the key keeps the pin.
An ACME order makes a new key every time, so a pin on an ACME certificate breaks at the next
renewal. A private ACME CA is trusted instead: its root goes into the system's store on the
machine running `weg`, or on Linux into a file named by `$SSL_CERT_FILE`, which then stands
in for the system's bundle.
An address given to `weg` without a scheme is taken as HTTPS unless it is a loopback one, so
a token is not sent across the network in the clear by default.

## Consequences

D11's list loses TLS material. The file keeps the listen address and nothing about
certificates, because a certificate managed only in a file exists only for whoever can reach
the file. D32's node-local list gains the certificate, its key, a waiting request and the
ACME account.

A proxy on another machine that speaks plain HTTP to the API stops working and has to speak
HTTPS to it, against the self-signed certificate or a real one. The changelog says so under
Changed.

A renewal through ACME adds its challenge records and takes them away again, which is two
commits to every zone its names sit in. Each moves that zone's serial, so the secondaries
transfer it twice at every renewal.

Not offered: HTTP-01 and TLS-ALPN-01, client certificates, OCSP stapling, and HSTS, which a
browser applies to every port of the host. Managing every member's
certificate from one member's interface is not built either; it would have to ask the others
the way [D47](d47-status-asks-every-member.md) does.

## Where this stands

Built. The state, the listener and ACME are in `internal/certs`, which imports the store and
`golang.org/x/crypto/acme` and never `internal/api`. The certificate, a waiting request and the
ACME account sit under the key `tls` in the table `node_settings`, which is never exported or
replicated. The routes are `GET`, `PUT` and `DELETE /certificate`, `POST`, `PUT` and `DELETE
/certificate/request`, and `PUT /certificate/acme`, in `internal/api`. `weg certificate`
(`show`, `upload`, `request`, `complete`, `acme`, `cancel`, `reset`) drives them, `weg serve`
wires the listener in, and the interface has a *Certificate* page. A member that will not
start on stored state it cannot read is started with `WEG_RESET_CERTIFICATE=1` or
`weg serve --reset-certificate`, which puts a new self-signed certificate in place of that
state ([D58](d58-a-member-is-changed-through-its-own-start.md)). The gauge
`weg_api_certificate_expiry_timestamp_seconds` carries the expiry.

The decision has the challenge record written through `internal/apply`. The `Presenter` in
`internal/api` calls the server's own record routes instead, so that forwarding to the leader,
NOTIFY and the journal happen as for any other write, and `internal/certs` stays out of the
API's way. Each challenge is a record of its own, commented with the member that wrote it, and
not the whole RRset: members ordering one name, a wildcard on every member say, would
otherwise overwrite each other's values, and the CA accepts any value the name holds. Before
it writes, `Present` takes away what its own member left at the name from an interrupted
order. `Present` returns once its member holds the record and the zone's secondaries are in
step at the serial beside it, after two minutes at most. A serial that has only moved is not
enough: on a member that does not lead, other writes can arrive ahead of the challenge. When
the secondaries have not caught up by then, it logs that the zone's secondaries are behind
and goes on with the order. A name and its wildcard share one record name, so authorizations
run one at a time. An attempt is bounded at 30 minutes, a failed one is tried again after an hour, and
the due check runs hourly.

Every certificate route needs the `admin` scope, so a person without it sees no certificate
state in the interface. The routes are node-local, so the page does not gate on how the
cluster stands: it describes the member the browser is talking to.

`weg` takes a scheme-less address as HTTPS unless it is a loopback one, and keeps a confirmed
fingerprint in `fingerprints.json` beside `sessions.json`; `--fingerprint` and
`$WEG_FINGERPRINT` name one instead. Sessions are kept under the address as written, so one
opened under `http://host` is not found once the address is read as `https://host`, and the
person signs in again. An explicit `http://` address to a remote server is not refused: the
request goes out in the clear with its token once, and the server answers it with the
redirect.

There is no `WEG_ACME_ROOTS`. `make acme-interop` orders a certificate from Pebble in a
container, gives the server Pebble's root through `SSL_CERT_FILE`, which Go reads for its
system roots, and checks the issuer the API then serves. It needs podman and is not part of
`make check`. The server has no setting of its own for an ACME-only root, so a CA inside the
network with a private root needs the same variable, which replaces the system roots for the
whole process.

Still not built: HTTP-01 and TLS-ALPN-01, client certificates, OCSP stapling, HSTS, and
managing another member's certificate from one member's page, as the decision already says.
