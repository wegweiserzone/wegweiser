# System diagrams

How Wegweiser (`weg`) and its witness (`wegwitness`) are built and what they connect to. The
reasons are in [decisions/](decisions/).

| | Diagram | Shows |
| --- | --- | --- |
| 1 | [Context](#1-context) | Every external system, and who connects to whom |
| 2 | [A cluster](#2-a-cluster) | Machines, ports and files of two servers and a witness |
| 3 | [Inside weg serve](#3-inside-weg-serve) | The server's components |
| 4 | [Inside wegwitness](#4-inside-wegwitness) | The witness's components |
| 5 | [Where data lives](#5-where-data-lives) | Replicated, node-local, memory only |
| 6 | [A query](#6-a-query) | From the packet to the answer |
| 7 | [A write in a cluster](#7-a-write-in-a-cluster) | From the request to the secondaries |
| 8 | [Joining a cluster](#8-joining-a-cluster) | How a server or a witness becomes a member |
| 9 | [The witness hands over](#9-the-witness-hands-over) | The failure a witness repairs |
| 10 | [Signing in](#10-signing-in) | OpenID Connect and LDAP |
| 11 | [A certificate through ACME](#11-a-certificate-through-acme) | DNS-01, answered by the server itself |
| 12 | [Release and installation](#12-release-and-installation) | From a tag to a package or an image |

Blue is part of `weg`, purple part of `wegwitness`, green is stored data and grey is everything
outside.

## 1. Context

Source: [`internal/cli/serve.go`](../internal/cli/serve.go),
[`internal/api/openapi.yaml`](../internal/api/openapi.yaml)

Dashed connections are optional.

```mermaid
flowchart LR
  subgraph people["Who uses it"]
    browser["Browser<br/>web interface"]:::ext
    cli["weg<br/>command line"]:::own
    scripts["Scripts and tools<br/>REST with a token"]:::ext
    prom["Prometheus"]:::ext
    probe["Health check<br/>container, load balancer"]:::ext
  end

  rproxy["Reverse proxy<br/>optional"]:::ext

  subgraph asking["Who asks for names"]
    resolver["Resolver<br/>Unbound, BIND, public ones"]:::ext
    clients["DNS clients"]:::ext
  end

  subgraph project["This project"]
    weg["weg serve<br/>authoritative DNS, API, web interface"]:::own
    peers["Other weg members"]:::own
    witness["wegwitness<br/>third vote, no data served"]:::wit
  end

  secondary["Secondaries<br/>BIND, Knot, others"]:::ext
  oidc["OpenID Connect provider<br/>Authentik, Keycloak, Dex"]:::ext
  ldap["LDAP directory<br/>FreeIPA, Active Directory"]:::ext
  ca["ACME CA<br/>Let's Encrypt or your own"]:::ext

  browser -->|"HTTPS 8053"| weg
  cli -->|"HTTPS 8053<br/>HTTP on loopback"| weg
  scripts -->|"HTTPS 8053"| weg
  prom -->|"GET /api/v1/metrics<br/>with a token"| weg
  probe -->|"GET /api/v1/healthz"| weg
  browser -.-> rproxy
  rproxy -.->|"X-Forwarded-For, -Proto"| weg

  clients --> resolver
  resolver -->|"DNS, UDP and TCP 53"| weg
  clients -->|"DNS, UDP and TCP 53"| weg

  weg <-.->|"cluster port, TCP 8054"| peers
  weg <-.->|"cluster port, TCP 8054"| witness

  weg -.->|"NOTIFY and SOA query, UDP"| secondary
  secondary -.->|"AXFR, IXFR, TCP 53"| weg
  weg -.->|"HTTPS: discovery, token"| oidc
  browser -.->|"signs in there"| oidc
  weg -.->|"LDAPS or StartTLS"| ldap
  weg -.->|"HTTPS: order"| ca
  ca -.->|"DNS: _acme-challenge TXT"| weg

  classDef own fill:#1d4ed8,stroke:#93c5fd,color:#ffffff
  classDef wit fill:#7e22ce,stroke:#d8b4fe,color:#ffffff
  classDef data fill:#15803d,stroke:#86efac,color:#ffffff
  classDef ext fill:#475569,stroke:#cbd5e1,color:#ffffff
```

| From | To | Protocol | Secured by | Needed | Decision |
| --- | --- | --- | --- | --- | --- |
| Resolver, client | server `:53` | DNS over UDP and TCP | DNS cookies | always | [D35](decisions/d35-cookieless-under-load.md) |
| Browser, `weg`, scripts | server `:8053` | HTTP API, server-sent events | TLS; token or session cookie | always | [D5](decisions/d05-tokens-and-sessions.md), [D55](decisions/d55-the-api-speaks-tls.md) |
| Reverse proxy | server `:8053` | HTTP or HTTPS | the proxy's address, named in the settings | optional | [D68](decisions/d68-a-proxy-is-believed-when-it-is-named.md) |
| Prometheus | server `:8053` | `GET /api/v1/metrics` | TLS and a read token | optional | [D15](decisions/d15-prometheus-client-library.md) |
| Member, witness | member, witness `:8054` | Raft, forwarded requests, joins | TLS 1.3 and the cluster's secret | cluster | [D43](decisions/d43-the-cluster-transport.md) |
| Leader | secondary | NOTIFY, SOA query over UDP | TSIG, where a key is named | optional | [D27](decisions/d27-notify.md), [D36](decisions/d36-probing-a-secondary.md) |
| Secondary | server `:53` | AXFR, IXFR over TCP | address list or TSIG | optional | [D26](decisions/d26-outbound-zone-transfer.md), [D28](decisions/d28-tsig.md) |
| Server | OpenID Connect provider | HTTPS | TLS, client secret | optional | [D51](decisions/d51-accounts-come-from-an-identity-provider.md) |
| Server | LDAP directory | LDAP | LDAPS or StartTLS, bind password | optional | [D51](decisions/d51-accounts-come-from-an-identity-provider.md) |
| Server | ACME CA | HTTPS | account key | optional | [D55](decisions/d55-the-api-speaks-tls.md) |

## 2. A cluster

Source: [`docs/wegweiser.example.yaml`](wegweiser.example.yaml),
[`internal/cluster/transport.go`](../internal/cluster/transport.go),
[wegwitness `docs/wegwitness.example.yaml`](https://github.com/wegweiserzone/wegwitness/blob/main/docs/wegwitness.example.yaml)

The smallest cluster that survives the loss of a machine. A single server has no cluster port and no
Raft directory. A large cluster has three or five voters, and its other servers have no vote
([D25](decisions/d25-cluster-shape.md)).

```mermaid
flowchart TB
  resolver["Resolvers and clients"]:::ext
  admin["Browser, weg, scripts"]:::ext
  secondary["Secondaries"]:::ext

  subgraph ns1["Server ns1, leading"]
    weg1["weg serve<br/>:53 DNS, :8053 API, :8054 cluster"]:::own
    db1[("wegweiser.db<br/>SQLite")]:::data
    raft1[("wegweiser.raft/<br/>log and snapshots")]:::data
    weg1 --- db1
    weg1 --- raft1
  end

  subgraph ns2["Server ns2, following"]
    weg2["weg serve<br/>:53 DNS, :8053 API, :8054 cluster"]:::own
    db2[("wegweiser.db<br/>SQLite")]:::data
    raft2[("wegweiser.raft/<br/>log and snapshots")]:::data
    weg2 --- db2
    weg2 --- raft2
  end

  subgraph tie["Small third machine"]
    witness["wegwitness serve<br/>:8054 cluster, nothing else"]:::wit
    wraft[("/var/lib/wegwitness<br/>log, empty snapshots")]:::data
    witness --- wraft
  end

  resolver -->|"53: every server answers"| weg1
  resolver -->|"53"| weg2
  admin -->|"8053: any server takes a write"| weg1
  admin -->|"8053"| weg2

  weg1 <-->|"8054: Raft, writes to the leader"| weg2
  weg1 <-->|"8054: Raft"| witness
  weg2 <-->|"8054: Raft votes"| witness

  weg1 -->|"NOTIFY, SOA: leader only"| secondary
  secondary -->|"53: AXFR, IXFR"| weg1

  classDef own fill:#1d4ed8,stroke:#93c5fd,color:#ffffff
  classDef wit fill:#7e22ce,stroke:#d8b4fe,color:#ffffff
  classDef data fill:#15803d,stroke:#86efac,color:#ffffff
  classDef ext fill:#475569,stroke:#cbd5e1,color:#ffffff
```

The first octet after the handshake on the cluster port names the stream:

| Octet | Stream | A server | A witness |
| --- | --- | --- | --- |
| `r` | Raft: votes, log entries, log snapshots | takes part | takes part, applies nothing |
| `f` | HTTP between members: forwarded writes, and questions about status, findings and top lists | answers | answers its status only |
| `j` | A node asking to join | adds it, or names the leader | names the leader |

Without a majority the cluster takes no writes. Queries are still answered
([D10](decisions/d10-quorum-loss-is-read-only.md)).

## 3. Inside weg serve

Source: `runServe` in [`internal/cli/serve.go`](../internal/cli/serve.go)

Queries are answered from the snapshot. A change replaces the snapshot as a whole.

```mermaid
flowchart TB
  udp(["UDP and TCP :53"]):::ext
  http(["HTTP and HTTPS :8053"]):::ext
  port(["Cluster port :8054"]):::ext
  secondary(["Secondaries"]):::ext
  idp(["Identity providers"]):::ext
  ca(["ACME CA"]):::ext

  subgraph dataplane["Data plane: answers queries"]
    dns["internal/dns Server<br/>parse, cookies, resolve, transfers"]:::own
    snap[("Snapshot<br/>all zones, immutable")]:::data
    dns -->|"reads"| snap
  end

  subgraph watching["Observation"]
    metrics["internal/metrics<br/>Prometheus collectors"]:::own
    stream["internal/stream<br/>live query stream"]:::own
    traffic["internal/traffic<br/>who asked, last day"]:::own
    trends["internal/trends<br/>measurements over time"]:::own
    findings["internal/findings<br/>what looks wrong"]:::own
    metrics -->|"every 10 s"| trends
    trends --> findings
  end

  subgraph controlplane["Control plane: takes changes"]
    certs["internal/certs<br/>TLS listener, ACME"]:::own
    api["internal/api<br/>REST, sign-in, embedded web interface"]:::own
    activity["internal/activity<br/>who called the API, last day"]:::own
    apply["internal/apply<br/>the one write path: validate, PTRs, serial, journal"]:::own
    cluster["internal/cluster<br/>Raft member, forwarding, joins"]:::own
    publish["internal/publish<br/>copies the store into the data plane"]:::own
  end

  subgraph outbound["Towards the secondaries"]
    notifier["dns.Notifier<br/>NOTIFY"]:::own
    prober["dns.Prober<br/>which serial do they hold"]:::own
    notifier -->|"ask a moment later"| prober
  end

  store[("internal/store<br/>SQLite, the source of truth")]:::data
  raftlog[("Raft log<br/>BoltDB")]:::data

  udp --> dns
  http --> certs --> api
  port --> cluster
  cluster -->|"forwarded requests"| api

  dns -->|"one event per query"| metrics
  dns --> stream
  dns --> traffic
  dns -->|"IXFR: reads the journal"| apply

  api --> activity
  api -->|"every change"| apply
  api -->|"reads"| store
  api -->|"weg ask"| snap
  api -->|"after a change"| notifier
  api --> idp

  apply -->|"no cluster: writes"| store
  apply -->|"cluster: proposes"| cluster
  cluster --> raftlog
  cluster -->|"committed entry"| apply
  apply -->|"what changed"| publish
  publish -->|"reads back"| store
  publish -->|"swaps"| snap

  trends --> store
  findings --> store
  certs -->|"this node's certificate"| store
  certs --> ca
  notifier --> secondary
  prober --> secondary

  classDef own fill:#1d4ed8,stroke:#93c5fd,color:#ffffff
  classDef wit fill:#7e22ce,stroke:#d8b4fe,color:#ffffff
  classDef data fill:#15803d,stroke:#86efac,color:#ffffff
  classDef ext fill:#475569,stroke:#cbd5e1,color:#ffffff
```

Not shown, among others:

| Package | |
| --- | --- |
| `internal/cli` | The commands of `weg` |
| `internal/zone` | The zone model |
| `internal/zonefile` | Reads and writes zone files |
| `internal/secondary` | Writes the configuration for a BIND or Knot secondary ([D34](decisions/d34-generated-secondary-configuration.md)) |

## 4. Inside wegwitness

Source: [`cmd/wegwitness/main.go`](https://github.com/wegweiserzone/wegwitness/blob/main/cmd/wegwitness/main.go),
[`internal/witness`](https://github.com/wegweiserzone/wegwitness/tree/main/internal/witness),
[`internal/transport`](https://github.com/wegweiserzone/wegwitness/tree/main/internal/transport)

```mermaid
flowchart TB
  members(["weg members"]):::own
  check(["wegwitness health"]):::wit

  subgraph witness["wegwitness serve"]
    config["internal/config<br/>listen, advertise, secret, dir"]:::wit
    transport["internal/transport<br/>TLS 1.3, proof of the secret, stream kinds"]:::wit
    raft["hashicorp/raft<br/>votes and keeps the log"]:::wit
    fsm["fsm<br/>notes the position, discards the entry"]:::wit
    handover["handOver<br/>gives leadership to a server"]:::wit
    joins["serveJoins<br/>names the leader"]:::wit
    status["serveForwards<br/>answers GET /api/v1/cluster, refuses the rest"]:::wit
  end

  log[("raft.db<br/>about a million entries kept")]:::data
  snaps[("snapshots<br/>empty, marked as a witness's")]:::data

  members <-->|":8054"| transport
  check -->|":8054, stream f"| transport
  config --> transport
  transport -->|"stream r"| raft
  transport -->|"stream j"| joins
  transport -->|"stream f"| status
  raft --> log
  raft --> snaps
  raft -->|"committed entry"| fsm
  raft -->|"won an election"| handover
  handover -->|"transfer leadership"| raft

  classDef own fill:#1d4ed8,stroke:#93c5fd,color:#ffffff
  classDef wit fill:#7e22ce,stroke:#d8b4fe,color:#ffffff
  classDef data fill:#15803d,stroke:#86efac,color:#ffffff
  classDef ext fill:#475569,stroke:#cbd5e1,color:#ffffff
```

Defined in both repositories, and changed in both together:

| Contract | In wegweiser | In wegwitness |
| --- | --- | --- |
| Handshake, ALPN, stream octets | `internal/cluster/transport.go` | `internal/transport/transport.go` |
| Join messages | `internal/cluster/join.go` | `internal/witness/join.go` |
| Header of a log snapshot | `internal/apply/snapshot.go` | `internal/witness/fsm.go` |
| `witness-` at the start of an identifier | `internal/cluster/witness.go` | `internal/witness/identity.go` |
| Shape of the cluster status | `internal/api/openapi.yaml` | `internal/witness/http.go` |

The CI of each repository tests the two against each other.

## 5. Where data lives

Source: [`internal/store/sqlite/migrations`](../internal/store/sqlite/migrations),
[`internal/store/replicated.go`](../internal/store/replicated.go)

```mermaid
flowchart LR
  subgraph everywhere["Same on every server, through the Raft log"]
    zones[("zones, records")]:::data
    journal[("journal_commits, journal_events<br/>history, rollback, IXFR")]:::data
    creds[("api_tokens, tsig_keys")]:::data
    settings[("settings<br/>PTR policy, transfers, NOTIFY, resolvers, proxies,<br/>identity providers, cookie and session keys")]:::data
  end

  subgraph here["This server only, in the same database"]
    identity[("node_identity, applied_index")]:::data
    nodesettings[("node_settings<br/>certificate, ACME account")]:::data
    trendrows[("trends, findings")]:::data
  end

  subgraph memory["Memory only, gone after a restart"]
    snap["Snapshot<br/>built from the database"]:::own
    lists["Top lists of queries and API calls<br/>one day"]:::own
    live["Live query stream"]:::own
  end

  raftlog[("Raft log on every server")]:::data
  witlog[("Raft log on the witness<br/>holds the same secrets in the clear")]:::wit

  raftlog -->|"applied in order"| everywhere
  raftlog <-.->|"same entries"| witlog
  zones -->|"rebuilt after each change"| snap

  classDef own fill:#1d4ed8,stroke:#93c5fd,color:#ffffff
  classDef wit fill:#7e22ce,stroke:#d8b4fe,color:#ffffff
  classDef data fill:#15803d,stroke:#86efac,color:#ffffff
  classDef ext fill:#475569,stroke:#cbd5e1,color:#ffffff
```

A server without a cluster has no Raft log. When a token was last used is kept by each server for
itself ([D32](decisions/d32-what-else-the-cluster-replicates.md)).

## 6. A query

Source: [`internal/dns/server.go`](../internal/dns/server.go),
[`resolve.go`](../internal/dns/resolve.go), [`cookie.go`](../internal/dns/cookie.go),
[`transfer.go`](../internal/dns/transfer.go)

```mermaid
flowchart TB
  packet(["Packet on :53"]):::ext --> parse{"Readable query?"}:::own
  parse -->|"too broken to answer"| drop(["Dropped"]):::ext
  parse -->|"malformed"| formerr(["FORMERR"]):::ext
  parse -->|"AXFR, IXFR"| allowed{"Address or TSIG key<br/>allowed?"}:::own
  allowed -->|"no"| refused(["REFUSED"]):::ext
  allowed -->|"yes"| transfer(["Zone, or its changes from the journal"]):::ext
  parse -->|"query"| load{"UDP, under load,<br/>no valid cookie?"}:::own
  load -->|"yes"| cookie(["BADCOOKIE with a fresh cookie,<br/>or REFUSED if it speaks none"]):::ext
  load -->|"no"| snap[("Load the current snapshot")]:::data
  snap --> zone{"Name in a zone<br/>held here?"}:::own
  zone -->|"no"| refused
  zone -->|"yes"| find{"What is at the name?"}:::own
  find -->|"delegated"| referral(["Referral with glue"]):::ext
  find -->|"the type asked for"| answer(["Answer"]):::ext
  find -->|"CNAME"| follow["Follow it, 8 steps at most"]:::own --> zone2(["Answer with the chain"]):::ext
  find -->|"another type, or only names below"| nodata(["NODATA with the SOA"]):::ext
  find -->|"nothing"| wild{"Wildcard above it?"}:::own
  wild -->|"yes: as if it were the name"| find
  wild -->|"no"| nx(["NXDOMAIN with the SOA"]):::ext

  classDef own fill:#1d4ed8,stroke:#93c5fd,color:#ffffff
  classDef wit fill:#7e22ce,stroke:#d8b4fe,color:#ffffff
  classDef data fill:#15803d,stroke:#86efac,color:#ffffff
  classDef ext fill:#475569,stroke:#cbd5e1,color:#ffffff
```

Only an incremental transfer (IXFR) reads the database.

## 7. A write in a cluster

Source: [`internal/api/forward.go`](../internal/api/forward.go),
[`internal/apply/applier.go`](../internal/apply/applier.go),
[`internal/cluster/fsm.go`](../internal/cluster/fsm.go),
[`internal/publish`](../internal/publish)

Without a cluster there is no Raft log, and the server that takes the request does the leader's part.

```mermaid
sequenceDiagram
  autonumber
  actor user as Browser, weg, script
  participant follower as weg, following
  participant leader as weg, leading
  participant others as Other voters,<br/>witness included
  participant secondary as Secondary

  user->>follower: Change a record
  follower->>follower: Check the token or session
  follower->>leader: The same request and who sent it (stream f)
  Note over leader: One change at a time
  leader->>leader: Plan: validate, add PTRs, next serial, commit
  leader->>leader: Write the batch to its own log
  leader->>others: The batch (stream r)
  others-->>leader: On disk
  Note over leader,others: Committed once a majority holds it
  leader->>leader: Apply to the store in one transaction
  leader->>leader: Rebuild the zone, swap the snapshot
  leader-->>follower: Result
  follower-->>user: Result
  leader-)others: How far is committed
  Note over others: Servers apply it and swap their snapshot,<br/>a witness only notes the position
  leader-)secondary: NOTIFY
  secondary->>leader: IXFR, or AXFR
  leader->>secondary: SOA query: has it arrived?
```

## 8. Joining a cluster

Source: [`internal/cluster/join.go`](../internal/cluster/join.go),
[wegwitness `internal/witness/join.go`](https://github.com/wegweiserzone/wegwitness/blob/main/internal/witness/join.go)

`weg cluster init` starts a cluster on its first server. Every other member is started with `--join`
and the cluster address of any member.

```mermaid
sequenceDiagram
  autonumber
  participant new as New server or witness
  participant member as Any member
  participant leader as Leader

  new->>member: Join as voter or witness (stream j)
  member-->>new: Ask the leader, at this address
  new->>leader: Join as voter or witness
  leader->>new: Who answers at the address you gave?
  new-->>leader: Its answer
  leader->>leader: Name free? Witnesses still a minority?
  leader->>leader: Add it without a vote
  leader-->>new: Added, without a vote
  leader->>new: Log snapshot and entries (stream r)
  new->>new: Wait until the log has arrived
  new->>leader: I hold the log
  leader->>leader: Make it a voter
  leader-->>new: Done
  Note over new: A server now opens port 53,<br/>a witness only votes
```

With `--role nonvoter` a server gets the log and no vote.

## 9. The witness hands over

Source: [wegwitness `handOver`](https://github.com/wegweiserzone/wegwitness/blob/main/internal/witness/node.go),
[D39](decisions/d39-the-witness.md)

```mermaid
sequenceDiagram
  autonumber
  participant ns1 as ns1
  participant ns2 as ns2
  participant witness as Witness

  Note over ns2: ns2 is down
  ns1->>witness: A change (stream r)
  witness-->>ns1: On disk
  Note over ns1,witness: Two of three hold it: committed
  Note over ns1: ns1 goes down
  Note over ns2: ns2 is back, without that change
  ns2->>witness: Vote for me
  witness-->>ns2: No, your log is older than mine
  witness->>ns2: Vote for me
  ns2-->>witness: Yes
  Note over witness: Leads, and refuses to keep it
  witness->>ns2: The missing entries
  witness->>ns2: Take over now
  Note over ns2: Leads with everything that was committed
```

While the witness leads, writes are refused.

## 10. Signing in

Source: [`internal/api/oidc.go`](../internal/api/oidc.go),
[`ldap.go`](../internal/api/ldap.go), [`session.go`](../internal/api/session.go)

```mermaid
sequenceDiagram
  autonumber
  actor person as Person
  participant api as weg, internal/api
  participant oidc as OpenID Connect provider
  participant ldap as LDAP directory

  alt OpenID Connect
    person->>api: Sign in through this provider
    api->>oidc: Discovery, if not known yet
    api-->>person: Redirect to the provider
    person->>oidc: Sign in there
    oidc-->>person: Redirect back with a code
    person->>api: Callback with the code
    api->>oidc: Code for an ID token
    opt Groups are not in the ID token
      api->>oidc: User info
    end
  else LDAP
    person->>api: Name and password
    api->>ldap: Bind as the service account, find the person
    api->>ldap: Bind as the person
    api->>ldap: Read the groups
  end
  api->>api: Groups decide: read, write, admin or no access
  api-->>person: Session in a sealed cookie
```

The session is stored on no server. Every member holds the key that seals the cookie, so it is valid
on all of them. With OpenID Connect, `weg login` receives the session on a port of `127.0.0.1`
([D52](decisions/d52-weg-login-holds-a-session.md)).

## 11. A certificate through ACME

Source: [`internal/certs/acme.go`](../internal/certs/acme.go),
[`internal/api/acme.go`](../internal/api/acme.go)

Each member orders its own certificate. Without ACME it is self-signed, uploaded, or issued for a
signing request.

```mermaid
sequenceDiagram
  autonumber
  participant certs as internal/certs
  participant api as internal/api
  participant leader as Leader
  participant secondary as Secondaries
  participant ca as ACME CA

  certs->>ca: Order for these names
  ca-->>certs: DNS-01 challenge
  certs->>api: Publish the challenge
  api->>leader: TXT record at _acme-challenge, an ordinary write
  leader-)secondary: NOTIFY
  api->>leader: Do the secondaries hold it? (2 minutes at most)
  leader-->>api: In step
  certs->>ca: Ready
  ca->>secondary: TXT query to any name server of the zone
  ca-->>certs: Certificate
  certs->>api: Take the record away
  certs->>certs: Store it for this node, serve it from the next handshake
```

## 12. Release and installation

Source: [`release.yml`](../.github/workflows/release.yml),
[wegweiser.zone `packages.yml`](https://github.com/wegweiserzone/wegweiser.zone/blob/main/.github/workflows/packages.yml),
[D54](decisions/d54-installed-from-packages.md)

```mermaid
flowchart LR
  subgraph repos["GitHub, wegweiserzone"]
    wegrepo["wegweiser<br/>tag v*"]:::own
    witrepo["wegwitness<br/>tag v*"]:::wit
    siterepo["wegweiser.zone"]:::own
  end

  subgraph actions["GitHub Actions"]
    release["Release, in each repository<br/>CI first, then build"]:::own
    packages["Packages<br/>started by hand, approved, signs"]:::own
    deploy["Site<br/>on push to main"]:::own
  end

  ghrel[("GitHub Releases<br/>tar.gz, deb, rpm, checksums")]:::data
  ghcr[("ghcr.io<br/>container images")]:::data
  pkg[("pkg.wegweiser.zone<br/>signed apt and dnf repository")]:::data
  site[("wegweiser.zone<br/>documentation")]:::data

  host["Linux host<br/>systemd unit"]:::ext
  container["Container runtime<br/>Podman, Docker"]:::ext

  wegrepo --> release
  witrepo --> release
  release --> ghrel
  release --> ghcr
  siterepo --> packages
  siterepo --> deploy
  ghrel -->|"every release"| packages
  packages -->|"SFTP"| pkg
  deploy -->|"SFTP"| site
  pkg -->|"apt, dnf"| host
  ghrel -->|"binary by hand"| host
  ghcr --> container

  classDef own fill:#1d4ed8,stroke:#93c5fd,color:#ffffff
  classDef wit fill:#7e22ce,stroke:#d8b4fe,color:#ffffff
  classDef data fill:#15803d,stroke:#86efac,color:#ffffff
  classDef ext fill:#475569,stroke:#cbd5e1,color:#ffffff
```
