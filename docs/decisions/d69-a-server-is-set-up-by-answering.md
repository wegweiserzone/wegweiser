# D69 — A server is set up by answering questions on its own machine

- Decided: 2026-12-31
- Amends: [D5](d05-tokens-and-sessions.md), [D52](d52-weg-login-holds-a-session.md),
  [D54](d54-installed-from-packages.md)

## Context

The package installs a server and starts nothing (D54). What comes next is a file to edit as root,
a service to enable, a token to find in the journal and to export in every shell, and then the
settings and the first zones. On Ubuntu and Fedora the start fails with the file as it comes,
because systemd-resolved holds port 53 on `127.0.0.53`. A cluster adds a secret, a section in every
member's file, a systemd drop-in for each join and `weg cluster init`. Every one of these steps is
documented and none is hard. Together they are the manual that the product thesis says nobody should
need.

## Decision

**`sudo weg setup` asks for what only the administrator knows and does the rest.** It runs in a
terminal on the machine itself, beside the service the package installed. It says what it is about to
change and asks once before it does. It asks how the server stands (alone, the first of a cluster, or
joining one), where it answers, who opens the web interface, for the first zone and the networks whose
reverse entries belong here, and for the servers in front of and behind it. A question whose default is
right for nearly everybody is left out. So nobody is asked what happens when two names share an
address, which takes [D3](d03-ptr-conflicts.md) to answer.

**It is a client, and it writes one file.** The bootstrap settings go into the configuration file, and
only those the answers change, with its comments kept and the old file beside it. Everything else goes
through the API with the calls any client has, so invariant 1 and
[D11](d11-config-holds-bootstrap-only.md) hold as they stand. It never opens the database. What has to
happen in a start, it does through the start of the service
([D58](d58-a-member-is-changed-through-its-own-start.md)): in a drop-in below `/run`, which is taken
away as soon as the server answers and would not survive a reboot anyway. A start that fails puts the
old file back, and a server that was running before runs again.

**The first token can be made outside the server, which is given its hash.** `--first-token-hash` or
`WEG_FIRST_TOKEN_HASH` holds the visible beginning of the token and its SHA-256, which is what the
database stores of any token. The server mints none then and prints none. D5 printed the token on
standard output, which under systemd is the journal. It stays there, and whoever may read the journal
can read it. A hash of 256 random bits is not worth hiding. A server that has a token already ignores it, so
one that was revoked does not come back.

**`weg` keeps a token as it keeps a session, and remembers the server.** `weg login --token` asks for
one, tries it, and puts it in the file D52 describes, readable by its owner alone. The server signed in
at last is the one asked from then on. A flag and the environment still come first, and the
configuration file and the default after it. This is a long-lived credential on disk, and whoever reads
the file holds the token's scope. The alternative people reach for is an `export` line in `.bashrc`,
which is the same token in a file others can often read. `weg login` through a provider stays the better
way for a person.

**Another server joins with a code.** The first member's `cluster.advertise` and the cluster's secret,
joined by a `#`, are pasted into the setup of the next. It is asked for without echo and never taken
from the command line, because whoever holds the secret can speak as any member
([D43](d43-the-cluster-transport.md)).

## What was turned down

**A setup in the browser.** Until it is done, whoever reaches the page first owns the server. Kept on
loopback, a machine without a screen cannot reach it. The service could not write its own
configuration either, since its file system is read-only.

**A command that only writes the file.** The token, the sign-in and the cluster would stay manual, and
those are the longer half.

**Changing other programs.** Setup says that systemd-resolved holds the port and which ports a firewall
has to let in. It changes neither.

## Consequences

`weg setup` needs systemd and the package's unit. A container is configured by its environment and its
volume, and `weg login --token` is the part of this that helps there.

Nothing here runs unattended. Configuration management writes the file, sets `WEG_FIRST_TOKEN_HASH` and
`WEG_JOIN`, and calls the API, which is what setup does.

An administrator who loses the only token and has no provider that grants `admin` still has no way back
in. Accepting a hash on a server that already has tokens would be one, and it would also bring back a
token somebody revoked, so it needs an argument of its own.

## Where this stands

Built. `weg setup` is `internal/cli/setup.go`, and what it does to the machine rather than through the
API is `setup_machine.go` beside it. `config.Set` changes the file. `scripts/setup-test.sh` runs it under
systemd, from the deb and from the rpm. A server that is a member already is asked nothing about its
cluster, and offers the code for the next one instead. One whose file has a cluster section while it is
stopped is refused, because only the running server says whether it is a member.

The first token is in `first-token` beside the configuration, readable by root alone, from before the
start until it has been shown. The server holds nothing but its hash, so a run cut off in between, by
a lost connection for one, would otherwise take the only way in with it. The next run goes on with it.

A command that is given a token does not ask the server `weg login` kept. That one has a credential of
its own, and the token may be another server's.
