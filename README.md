<div align="center">

# Wegweiser

**An authoritative DNS server with a web interface you don't need a manual for.**

[![Release](https://img.shields.io/github/v/release/wegweiserzone/wegweiser)](https://github.com/wegweiserzone/wegweiser/releases/latest)
[![CI](https://github.com/wegweiserzone/wegweiser/actions/workflows/ci.yml/badge.svg)](https://github.com/wegweiserzone/wegweiser/actions/workflows/ci.yml)
[![Fuzz](https://github.com/wegweiserzone/wegweiser/actions/workflows/fuzz.yml/badge.svg)](https://github.com/wegweiserzone/wegweiser/actions/workflows/fuzz.yml)
[![License: AGPL v3 or later](https://img.shields.io/badge/license-AGPL--3.0--or--later-blue.svg)](LICENSE)

</div>

Wegweiser answers DNS queries for your own zones: the names in a home network, a lab or a company, or
a domain on the internet. It is one static binary for Linux with the web interface inside, and a zone
is set up in the browser or with one command, without editing zone files. *Wegweiser* is German for
signpost.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/wegweiserzone/wegweiser.zone/main/assets/img/overview-dark.webp">
  <img src="https://raw.githubusercontent.com/wegweiserzone/wegweiser.zone/main/assets/img/overview-light.webp" alt="The overview of the web interface: the state of the server and its cluster, and queries, failed answers and latency over the last day">
</picture>

## What it does

- **Reverse zones fill themselves.** An `A` or `AAAA` record writes the matching `PTR`, IPv6 and
  RFC 2317 zones included, and takes it along when it is changed or deleted. Where two names claim one
  address, you are told.
- **Every change can be taken back.** Each edit is kept with who made it, shown as a diff, and a zone
  goes back to any earlier state.
- **Several servers work as one.** A cluster keeps the same zones on every server and takes changes on
  any of them, with no database beside it.
- **It says what is wrong.** Queries can be watched as they arrive. Trends, reports and lists of who
  asks for what are built in, findings name what stands out, and Prometheus can read the metrics.
- **One API for everything.** The web interface and `weg` on the command line are both clients of the
  REST API that your own programs use.
- **Sign-in and HTTPS.** People sign in through OpenID Connect or LDAP, programs with tokens. Other
  machines reach the API over HTTPS from the first start, with a self-signed certificate until one
  from ACME, an upload or a signing request replaces it.
- **Works with other name servers.** Zone files are imported and exported. Secondaries such as BIND and
  Knot are sent NOTIFY and fetch zones with AXFR or IXFR, signed with TSIG if you set a key.

**It does not resolve.** No recursion, no forwarding, no cache
([D17](docs/decisions/d17-no-recursion.md)): a name outside its zones is answered with `REFUSED`. A
network that also needs the internet [runs a resolver in front](https://wegweiser.zone/docs/resolver-in-front/).
It does not sign zones with DNSSEC either.

What else is in, out or waiting is listed in [docs/conventions.md](docs/conventions.md).

## Install

Debian, Ubuntu, RHEL and its rebuilds, Fedora and openSUSE install it from the package repository at
`pkg.wegweiser.zone`. [The commands](https://wegweiser.zone/docs/deployment/#packages) add the repository, which is signed
with this key:

```
1B12 102F 15DD 28E0 A9D0  10C1 BC11 6760 1CAC C922
```

Then `weg setup` asks what it has to know, from the address to answer on to the first zone, and ends
with a running server. On further machines it joins them to a cluster.

```console
$ sudo weg setup
```

Or as a container:

```console
$ podman run --rm --cap-add=NET_BIND_SERVICE -p 53:53/udp -p 53:53/tcp \
    -p 127.0.0.1:8053:8053 -v weg:/var/lib/wegweiser ghcr.io/wegweiserzone/wegweiser:latest
```

The web interface is then at `https://127.0.0.1:8053`, and the container's output has the token to sign
in with.

Or as a static binary for linux/amd64 and linux/arm64 from the
[latest release](https://github.com/wegweiserzone/wegweiser/releases/latest):

```console
$ sha256sum -c --ignore-missing checksums.txt
$ tar xzf weg_*_linux_amd64.tar.gz
```

## Try it

The binary runs without being installed, here on ports that need no privileges:

```console
$ ./weg serve --listen 127.0.0.1:5300 --api-listen 127.0.0.1:8053 --db ./weg.db
weg is answering on 127.0.0.1:5300 — 0 zones, 0 records from ./weg.db
the API and the web interface are on http://127.0.0.1:8053
weg: this is the first start. The administrator token is shown once, as the
line that hands it to weg in another shell:

    export WEG_TOKEN=weg_...
```

The token signs in to the web interface at that address, and the `export` line hands it to `weg` in a
second terminal:

```console
$ ./weg zone create example.com
$ ./weg zone create 192.168.0.0/24        # becomes 0.168.192.in-addr.arpa
$ ./weg record add example.com www A 192.168.0.10
added www.example.com. 3600 IN A 192.168.0.10
  generated 10.0.168.192.in-addr.arpa. 3600 IN PTR www.example.com.
$ dig +short @127.0.0.1 -p 5300 -x 192.168.0.10
www.example.com.
```

The reverse entry is written because the reverse zone exists. Wegweiser fills the reverse zones it
holds and creates none on its own.

`make demo` shows more: three servers as a cluster on unprivileged ports, filled with the zones of a
small network and asked two questions a second. `make demo-stop` takes it away again, and
`scripts/demo.sh help` lists the rest.

## Documentation

| On [wegweiser.zone](https://wegweiser.zone/docs/) | |
| --- | --- |
| [Getting started](https://wegweiser.zone/docs/getting-started/) | From an empty machine to a zone that answers |
| [Running Wegweiser](https://wegweiser.zone/docs/deployment/) | Packages, systemd, containers, and the database file |
| [Configuration](https://wegweiser.zone/docs/configuration/) | The settings a server starts with |
| [A cluster](https://wegweiser.zone/docs/cluster/) | Starting one, joining servers, upgrading. Two servers take a [witness](https://github.com/wegweiserzone/wegwitness) as the third vote |
| [Signing in](https://wegweiser.zone/docs/sign-in/) | OpenID Connect and LDAP, and which group may do what |
| [HTTPS and certificates](https://wegweiser.zone/docs/certificates/) | The self-signed certificate, and replacing it |
| [Monitoring](https://wegweiser.zone/docs/monitoring/) | Findings, trends, reports and metrics |

| In this repository | |
| --- | --- |
| [Configuration](docs/wegweiser.example.yaml) | Every setting of the configuration file. The environment overrides the file, and a flag overrides both |
| [Conventions](docs/conventions.md) | What the project is for, its architecture rules and its scope |
| [Decisions](docs/decisions/) | Every settled question, one record each, with the reasons |
| [Diagrams](docs/diagrams.md) | The server, a cluster and the witness, and how a query and a change pass through |
| [Design](docs/design.md) | How the web interface and the command line are built |
| [Changelog](CHANGELOG.md) | What each release changed, and what to know before upgrading |

## Building

Needs the Go version in [go.mod](go.mod), or newer. No cgo, no C toolchain.

```console
$ git clone https://github.com/wegweiserzone/wegweiser
$ cd wegweiser
$ make build     # bin/weg
$ make check     # format, tidy, vet, lint, tests, web interface
$ make help      # all targets
```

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

If you run a modified Wegweiser as a service, its users are entitled to the source.

The web interface embeds three typefaces of other people's, Barlow, Barlow Condensed and
JetBrains Mono, which are under the SIL Open Font License 1.1. Their licences are built
into the binary beside them, and a running server serves them at `/licenses/`.
