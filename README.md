<div align="center">

# Wegweiser

**An authoritative DNS server with a web interface you don't need a manual for.**

[![CI](https://github.com/wegweiserzone/wegweiser/actions/workflows/ci.yml/badge.svg)](https://github.com/wegweiserzone/wegweiser/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/wegweiserzone/wegweiser.svg)](https://pkg.go.dev/github.com/wegweiserzone/wegweiser)
[![License: AGPL v3 or later](https://img.shields.io/badge/license-AGPL--3.0--or--later-blue.svg)](LICENSE)

</div>

---

Wegweiser is a single static binary that runs an authoritative DNS server. Start it, open the
web interface, and have a working zone in five minutes without learning zonefile syntax
first. It is a side project, written by one person who got tired of editing zonefiles by
hand. *Wegweiser* is German for signpost.

Versions are semantic, and the [changelog](CHANGELOG.md) carries the compatibility note for
each release. Migrations run at startup and only ever go forward, so a database written by a
newer build is refused rather than downgraded and the way back is a backup.

## What it does

**Reverse zones manage themselves.** Add an `A` record and the matching `PTR` appears in the
reverse zone responsible for it, IPv6 nibble zones and RFC 2317 classless delegation
included. Delete the record and the `PTR` goes with it. A conflict is shown, never silently
overwritten.

**Every change is reversible.** Each edit is a journal event, so zone history, a diff of any
change, an audit trail and rollback to an earlier state all come out of one mechanism.

**Two clients, one API.** A dense, keyboard-driven web interface with a command palette and a
live query stream, and a CLI that reaches everything the interface does. Neither of them
touches the database: both are clients of the same REST API, and so is anything you write
yourself.

Also here: authoritative UDP and TCP with EDNS0, DNS cookies, zonefile import and export,
outbound zone transfer to the secondaries you name, signed with TSIG and announced with
NOTIFY, SQLite persistence, API tokens and sign-in through OpenID Connect and LDAP
providers, Prometheus metrics. One server, or a few of them as a cluster that keeps itself
in step without a database beside it.

## What it does not do

**It does not resolve.** No recursion, no forwarding, no cache. That one is settled rather
than pending ([D17](docs/decisions/d17-no-recursion.md)), and a name outside
its zones is answered with REFUSED. A network that wants both its own zones and the internet
runs a resolver, hands *that* out over DHCP, and points a stub zone at Wegweiser. Both fit on
one machine, on different ports.

Everything else it does not do yet is on the scope fence in
[docs/conventions.md](docs/conventions.md), which says what is in, what is out, and what each
pending item is waiting on. The fence moves with the code rather than with a tag, so it is
the list to trust.

## Getting started

### Install

Every release carries a static binary for linux/amd64 and linux/arm64, the licence beside it,
and a `checksums.txt` over the lot. Take the archive for your architecture and that checksum
file from the [latest release](https://github.com/wegweiserzone/wegweiser/releases/latest),
then:

```console
$ sha256sum -c --ignore-missing checksums.txt
$ tar xzf weg_*_linux_amd64.tar.gz
$ ./weg version
```

Or as a container, which is `scratch` with the one binary in it:

```console
$ podman run --rm --cap-add=NET_BIND_SERVICE -p 53:53/udp -p 53:53/tcp -p 8053:8053 \
    -v weg:/var/lib/wegweiser ghcr.io/wegweiserzone/wegweiser:latest
```

`--cap-add=NET_BIND_SERVICE` is what binding port 53 needs; the server never wants root.

There are [packages](https://wegweiser.zone/docs/deployment/) for Debian, Ubuntu, Fedora and RHEL as
well, with a service for systemd. `sudo weg setup` then asks what it has to know, from the address to
answer on to the first zone, and ends with a running server. On further machines it joins them to a
cluster.

### First start

Run it somewhere writable, on ports that need no capability at all:

```console
$ ./weg serve --listen 127.0.0.1:5300 --api-listen 127.0.0.1:8053 --db ./weg.db
weg is answering on 127.0.0.1:5300 — 0 zones, 0 records from ./weg.db
the API and the web interface are on http://127.0.0.1:8053
weg: this is the first start. The administrator token is shown once, as the
line that hands it to weg in another shell:

    export WEG_TOKEN=weg_...

Store it now; only its hash is kept.
The web interface at http://127.0.0.1:8053 signs in with it too.
```

Open that address in a browser and paste the token there, or have the CLI keep it:

```console
$ weg login --token
API token for http://127.0.0.1:8053:
signed in at http://127.0.0.1:8053 as bootstrap, with admin, until weg logout
$ weg zone create example.com
$ weg zone create 192.168.0.0/24        # becomes 0.168.192.in-addr.arpa
$ weg record add example.com www A 192.168.0.10
added www.example.com. 3600 IN A 192.168.0.10
  generated 10.0.168.192.in-addr.arpa. 3600 IN PTR www.example.com.
```

Nobody wrote that second line, and it is on the wire:

```console
$ dig +short @127.0.0.1 -p 5300 www.example.com
192.168.0.10
$ dig +short @127.0.0.1 -p 5300 -x 192.168.0.10
www.example.com.
```

The reverse zone had to exist first. Wegweiser fills the reverse zones it holds; it does not
conjure them behind your back.

To see a fuller instance without installing one, `make demo` builds the binary, starts three
servers as a cluster on unprivileged ports and fills it with what a small network actually
looks like, reverse zones and all. It keeps two questions a second going to them, so the
overview and the query stream have something to show without `dig` installed.
`WEG_DEMO_NODES=1 make demo` runs a single server instead, and `make demo-stop` takes either
away again. `scripts/demo.sh help` lists the rest, such as switching one server off to watch
the cluster do without it.

### Signing in as a person

The token from the first start is for programs, and for setting up whatever comes after it.
People sign in through an OpenID Connect provider such as Authentik or Keycloak, or through
a directory such as FreeIPA or Active Directory. Each provider says which of its groups get
which scope, and a person holds the strongest one their groups give them. Somebody in no
mapped group is refused, however well they signed in.

```console
$ weg idp add ldap FreeIPA --url ldaps://ipa.example.com \
      --user-base cn=users,cn=accounts,dc=example,dc=com --user-filter '(uid={username})' \
      --ca-file /etc/ipa/ca.crt --map admins=admin
$ weg idp check FreeIPA --username alice
$ weg login FreeIPA
```

The check looks alice up the way a sign-in would, without a password, and says which groups
they are in and what scope those give them. An OpenID Connect provider is added with its
issuer, its client and the redirect URI registered there. It only says who somebody is at the
end of a sign-in, so `weg idp check Authentik --sign-in` signs in at it once in a browser and
opens no session. The interface does all of this under *Providers*, and its sign-in page
offers each provider that is switched on. A session holds on every member of a cluster and
survives a restart, as [D51](docs/decisions/d51-accounts-come-from-an-identity-provider.md)
sets out.

### Running it for real

Debian, Ubuntu, RHEL and its rebuilds, Fedora and openSUSE install it from the project's
package repository at `pkg.wegweiser.zone`, signed with this key:

```
1B12 102F 15DD 28E0 A9D0  10C1 BC11 6760 1CAC C922
```

[Running Wegweiser](https://wegweiser.zone/docs/deployment/#packages) says how to add the
repository, what installing does and does not do, and how a cluster is upgraded.

Bootstrap settings come from a config file, the environment or a flag, in that order of
precedence. [docs/wegweiser.example.yaml](docs/wegweiser.example.yaml) documents every one of
them, the packaging looks for it at `/etc/wegweiser/config.yaml`, and `weg config show`
prints what a server would start with and where each value came from. Everything else lives
in the database and is reachable through the API.

The API listens on loopback by default, because it can change every zone this server answers
for. It speaks TLS itself: a self-signed certificate from the first start, until an upload, a
request the server writes or ACME replaces it. Plain HTTP is served only to the machine
itself, and [D55](docs/decisions/d55-the-api-speaks-tls.md) says why. A reverse proxy in front
is optional. `weg settings set --proxies` names it, so that the clients behind it are told apart
([D68](docs/decisions/d68-a-proxy-is-believed-when-it-is-named.md)). A sandboxed systemd unit is
in [packaging/systemd](packaging/systemd/wegweiser.service).

### Running a cluster

A cluster is three or more servers holding the same zones, each answering queries from its
own copy, with every change going through one log. Two servers make no honest cluster, and
in a large one only three or five of them vote; [D25](docs/decisions/d25-cluster-shape.md)
says why, and what to run instead.

Each member's configuration file needs a `cluster` section, with the same secret on every
one; the [example configuration](docs/wegweiser.example.yaml) describes it. One server
starts the cluster, and every other one joins from its first start, with an empty database:

```console
$ weg cluster init                               # on the first server, once
$ weg serve --join 192.0.2.1:8054                # on each of the others
$ weg cluster status                             # who the members are, and who leads
```

A write can be sent to any member, and reaches the one leading. `weg cluster leave` takes a
member out, and `weg cluster remove` takes out one that is off. A member that has left goes
on answering what it held; [D46](docs/decisions/d46-a-member-that-has-left.md) says how it
comes back.

Two servers can have their third vote from a witness instead of a third copy of everything:
[wegwitness](https://github.com/wegweiserzone/wegwitness) keeps the log, answers nothing, and
hands leadership to a server whenever it wins an election
([D39](docs/decisions/d39-the-witness.md)).

## Building

Needs the Go version in [go.mod](go.mod), or newer. No cgo, no C toolchain.

```console
$ git clone https://github.com/wegweiserzone/wegweiser
$ cd wegweiser
$ make build
$ ./bin/weg version
```

```console
$ make check     # the gate: format, tidy, vet, lint, tests, web interface
$ make test      # tests with the race detector
$ make help      # all targets
```

## Documentation

| Document | What it covers |
| --- | --- |
| [Conventions](docs/conventions.md) | Product thesis, architecture invariants, scope fence, the design bar |
| [Decisions](docs/decisions/) | Every settled question, one record each, and the reasoning |
| [Configuration](docs/wegweiser.example.yaml) | Every bootstrap setting, and what it is for |
| [Changelog](CHANGELOG.md) | What each release moved |

## How this is written

Parts of this repository were written with an AI assistant, and I would rather say so than
let you work it out. Not all of it. The direction is mine, so is every call recorded in
[docs/decisions/](docs/decisions/), and so is what goes in and what stays out. What I
hand over is the writing: the documentation and the decision records are drafted from a
paragraph I write first, and some of the code is too. I read what comes back, and the test
suite is what keeps it honest: the race detector, fuzz targets on the wire parser, a browser
suite over the web interface, and a linter that enforces the architecture mechanically. All
of it runs on every push, and it is the same gate the code I typed myself has to pass.

Two reasons. I am one person doing this in my spare time, and it saves an enormous amount of
it. And it gets me to a working answer on things I would otherwise have spent a fortnight
fighting through, which is time I would rather put into the parts that are actually hard to
get right.

That is settled, and not an invitation to argue about it. If it puts you off, fair enough,
though the issue tracker is not the place to tell me. If the software is useful to you
anyway, you are very welcome here.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Contributions are certified with a `Signed-off-by`
line ([DCO](https://developercertificate.org/)); there is no CLA.

Security issues: please follow [SECURITY.md](SECURITY.md) rather than opening a public issue.

## License

[GNU Affero General Public License v3.0](LICENSE) or any later version
(`AGPL-3.0-or-later`).

Chosen deliberately for a network-facing server: if you run a modified Wegweiser as a
service, its users are entitled to the source. Note that this is more restrictive than
PowerDNS (GPLv2), Knot DNS (GPLv3) and CoreDNS (Apache-2.0).

The web interface embeds three typefaces of other people's, Barlow, Barlow Condensed and
JetBrains Mono, which are under the SIL Open Font License 1.1. Their licences are built
into the binary beside them, and a running server serves them at `/licenses/`.
