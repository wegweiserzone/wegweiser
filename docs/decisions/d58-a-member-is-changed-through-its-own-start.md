# D58 — A member is changed through its own start

- Decided: 2026-12-17
- Amends: [D44](d44-starting-and-joining.md), [D55](d55-the-api-speaks-tls.md)

Some things about a member cannot go through the API, because they happen before it serves
one: joining a cluster ([D44](d44-starting-and-joining.md)), and replacing certificate state
the member cannot start with ([D55](d55-the-api-speaks-tls.md)). Each is an action of
`weg serve`, and it is taken in the start of the service itself, with the configuration, the
database and the user the service runs with. Every such action can be given as a flag or as
an environment variable, the flag winning, the same order [D11](d11-config-holds-bootstrap-only.md)
gives the settings. None of them is read from the file.

**Why not a command beside the service.** `weg` started from a shell has the shell's
environment. Under the package's unit the configuration is readable by root alone, so without
it the database is the default, `wegweiser.db` in whatever directory the shell is in. A reset
there resets a database nothing serves, and a join there makes a member out of it. With
`sudo` it finds the right database and runs a second server on it. Neither says that anything
is wrong.

**Why a variable as well as the flag.** A flag reaches the service only through its command
line. To add one, a systemd drop-in has to clear `ExecStart` and copy the package's whole
line, and an upgrade that changes that line leaves the copy behind. A variable is one
`Environment=` line in a drop-in, and `-e` on a container started with the same volume.

**Why not the file.** The file holds what a member keeps, and an action is not something
kept. A variable forgotten in a drop-in is read at every start all the same, so each action
does nothing the second time. A member ignores a join once it is one (D44). A reset replaces
only state the member cannot start with, and after one start there is none.

**A reset refuses a database with no certificate in it.** A member stores one on its first
start, so a database without one is not one a member has run on. That is the shell mistake
above, and resetting there would report success.

**Checked, and not built: refusing a database another user owns.** The worry was that a start
as root beside a service with a dynamic user would leave files the service cannot open. It
does not. SQLite removes its write-ahead log on a clean close, and the service started
normally again afterwards. The check would refuse only legitimate starts.

`weg config show` keeps showing what a start from where it runs would use, and says so.

The witness follows the same rule with `WEGWITNESS_JOIN`, in its own repository.

## Where this stands

Built. `weg serve` reads `WEG_JOIN`, `WEG_ROLE` and `WEG_RESET_CERTIFICATE` beside its
flags, in `internal/cli/serve.go` and `serve_cluster.go`. The reset is `certs.Reset`, which
tries `certs.Open` to learn whether the member can start with what it stored. It runs once
the database is open, before anything else in the start uses it. `weg config show` ends its
table with a line saying that it shows a start from where it runs. The witness reads
`WEGWITNESS_JOIN`.
