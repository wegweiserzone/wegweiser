# Changelog

All notable changes to this project are documented here.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project
adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html). Until v1.0.0 the
public API is unstable and may change without a deprecation period.

## [Unreleased]

Nothing yet.

## [0.19.0] - 2027-01-02

### Upgrading

- The API refuses a request body with a field the operation does not have. It used to ignore one, so a
  client that sends back whole objects it has read, `id` and all, has to leave out what cannot be set.
- Changing who may transfer a zone takes the `admin` scope, in the API, with
  `weg settings set --transfer-allow` and on the settings page. A script that does it with a `write`
  token needs another one. What is on the list stays as it is.

### Changed

#### Server and API

- A field the operation does not have is refused with a 400 that names it. A misspelled `disabled`
  published the record it was meant to hold back.
- A `limit` outside 1 to 1000 on the lists of zones, records and changes is refused with a 400, as on
  the top lists. It was adjusted without a word.
- Changing `transferAllow` in the settings takes the `admin` scope, as `proxies` does. Somebody with a
  `write` token could name their own address and go on copying every zone after the token was revoked.

#### CLI

- `weg tsig create` takes a secret of your own with `--secret-file`, or from standard input with `-`.
  `--secret` still works and is deprecated, because every process on the machine can read it there.
- `weg history list` has a column with the identifier `weg history show` takes.

### Fixed

#### Server and API

- `PUT /zones/{zoneId}/rrsets` refuses a request that names one set twice. The two were mixed, or the
  request failed with a 404.
- The configuration written for BIND gives a classless reverse zone such as `0/26.2.0.192.in-addr.arpa`
  a file name with `_` in place of the slash. BIND took it for a directory, which is not there.
- A `kind` of zone or change, or a `source`, that does not exist is refused with a 400 instead of
  answered with an empty list.
- The API answers a path it does not have, and a method a path does not take, with a problem document as
  it does everything else. A body over the size limit is answered with 413 instead of 400 or 422.
- `TLSA`, `SMIMEA`, `HIP`, `ZONEMD` and unknown types keep their hex digits in lower case, so the same
  data in the other case is no longer a second record. What is stored already stays as it is until it is
  written again.
- A zone whose `SOA` mailbox has a blank in it, as in `john\ doe.example.com.`, can be imported and rolled
  back.
- A zone file with an `IPSECKEY` record anywhere but on its last line can be imported. That includes the
  ones exported here.
- A zone file with a line that ends after the type, as one that was cut off has, is refused with the
  number of the line. `TLSA` and some other types were imported with zeros for data.
- A `$GENERATE` may be 4096 octets long, and all of a file's may make 64 MiB of names and data. One
  long line could keep the server busy for minutes, and a file of a few kilobytes fill its memory.
- The live view stays at the 200 queries a second it is meant to show. In the first second of a flood it
  sent several times that, and in the first second after one it left out most of a few queries.
- Who asked and who called the API is forgotten after a day on a server whose clock was ahead when it
  started and was then put right. It was kept until a day after the wrong time had come.
- When a token was last used is no longer lost when the database cannot be written at that moment.
- A finding that begins in the last seconds before the server stops is kept.

#### CLI

- Control characters in comments, names of tokens and the like are shown as `�`. They reached the
  terminal, and could move the cursor or paint over other lines. `weg zone export` writes the file as it is.
- `weg record delete` and the other commands that name a record refuse empty DATA, as from a variable
  that is not set. It was read as left out, and the only record of that name and type was deleted.
- `weg record delete` deletes nothing when the record was changed while its question was open.
- `weg idp set` keeps what somebody else changed while a secret was being typed.
- `--map` of `weg idp` takes a group named by its DN, as in `cn=admins,dc=example,dc=com=admin`.
- A second Ctrl-C ends `weg` at once, at a question too, and so does a second `SIGTERM`. It did nothing,
  and a server that hung while stopping had to be killed.
- `weg record canonical` says so when it wrote no reverse entry. It claimed the record was the reverse
  answer either way.
- `weg zone create --ns` with a name server outside the zone no longer advises adding its address to the
  zone, which is refused.
- A rollback to a state the zone is already in names the serial the zone is at.
- `weg settings` and `weg completion` end with exit code 2 on a word they do not know, as the other groups
  do. They printed their help and ended with 0.
- `weg cluster status --watch -o yaml` starts each answer with `---`.
- `weg history show -o json` has an empty list of events where a commit changed no record, not `null`.
- Coloured cells no longer push the columns after them out of line.
- Completion offers values for `--type A` and other ones typed in capitals.
- `weg setup` keeps the comments of a configuration file that holds nothing else.

#### Web interface

- Changing or deleting a record stays on the page of the listing it was on. It went back to the first
  one and read the records twice.
- Ctrl+K and the other keys do nothing while a dialog is open. The command palette opened behind it, and
  Enter ran its first command.
- Ask and History follow a link or a command that leads to the page they are already on.
- "Did you mean" leads to a zone with a slash in its name, such as `0/26.2.0.192.in-addr.arpa`.
- A tab left open over an upgrade loads the new interface when the next page is opened, instead of
  showing "Internal Error" until it is reloaded.
- What has been typed into a form is still there after the session ended and the same account signed in
  again. An identity provider opens in a new tab then.
- Tab leaves the type of a record for the next field. It went through the list of suggestions first.

## [0.18.1] - 2027-01-02

### Fixed

#### Server and API

- A server that listens on every address, as with `:53`, answers a query over UDP from the address the
  query was sent to. On a host with several addresses of one family, such as one that keepalived gives
  an address to, the answer could come from another of them, and the client dropped it.
- Strangers can no longer fill the log of the DNS server. What a packet or a connection from anybody can
  bring about is logged once a minute at most, and a client that hangs up before its answer not at all.
  A request for a transfer that does not parse is answered with `FORMERR`.
- Bytes outside ASCII in `NAPTR`, `CAA` and `X25` records are stored as `\DDD`, as in `TXT`. In a cluster
  a zone file with such bytes that are not UTF-8 put other ones in their place.
- Strangers who open connections to the cluster port and say nothing no longer keep its members from
  each other. Sixty-four of them were enough. A connection turned away there is logged once a minute
  at most.
- Importing a large zone, and creating a reverse zone over addresses that exist, takes time in
  proportion to the number of records rather than to its square: 40,000 addresses with their reverse
  entries are in after 5 seconds instead of 37, and 150,000 no longer run into the time limit. Every
  other change waits meanwhile, and one that had waited for 30 seconds failed with a 500.
- The live view ends within ten seconds once its token is revoked or has run out, or its session has
  ended. It used to go on showing who asks for what. One that is no longer read from ends as well and
  gives its place to somebody else.
- Changes made at the same time to zones whose addresses share a reverse zone no longer fail with a
  409 on a server that is in no cluster. It makes them one after another now, as a cluster does.
- A request whose client hangs up is no longer logged or counted as a server error, and no longer
  raises the finding that the API is failing. In the metrics it has the code 499. One that runs out of
  time, which is mostly a change waiting behind a large import, is answered with a 503 that says so
  instead of a 500.
- An address whose reverse name is delegated, or is a CNAME as in RFC 2317, is accepted. It used to be
  refused, and so was an import or a reverse zone that came across one. It gets no reverse entry here,
  and the answer, `weg` and the web interface say where the entry belongs. In the API that is
  `heldBy` in the conflict.
- A zone that is deleted and then created or imported again goes on from the serial it ended at, unless
  the serial it is given is newer. It used to start at 1, and secondaries that still had the old copy
  took no notice of the new one.
- An `AAAA` record that holds an IPv4 address, such as `::ffff:192.0.2.1`, no longer keeps the
  reverse zone of that network from being filled.
- The `ETag` after `POST /records/{recordId}/canonical` and `POST /zones/{zoneId}/reconcile` is the
  one of the zone the request was about. It could be that of the reverse zone, and the next change with
  it in `If-Match` failed with 412. `removed` lists the entry that was taken over, and a new reverse
  zone is answered with the serial it has once its entries are filled in.
- A new database can be read by the user the server runs as and by nobody else. Started by hand,
  `weg serve` created it readable by everybody on the machine, and it holds the TLS key, the TSIG
  secrets and the keys of the sessions. One that exists keeps its permissions, so run `chmod 600` on
  the database and the `-wal` and `-shm` files beside it. Installed from the packages it was never open.
- A change that was confirmed survives a power cut. On a server that is in no cluster, everything since
  the last time the database was brought in order could be missing afterwards. Each change now waits for
  the disk once more, which takes a few milliseconds.
- Signing in and out over and over, which a token that may only read is enough for, no longer makes
  every request of the web interface slower. The list of ended sessions grew with each round. Once 200
  sessions of one token or person have been ended within twelve hours, the next sign-out ends all that
  are open.
- The last `NS` record at the apex of a zone can no longer be disabled, as it cannot be deleted: the zone
  named no server any more. The warning about a name server without an address is no longer silenced by
  an address that is disabled.
- Records that `$GENERATE` makes in an imported zone file take the `$TTL` of the file where the line names
  none. They were given 3600 whatever the file said.
- In a cluster whose members advertise host names, the others reach the leader under its name. The leader
  handed them the address its own machine looked up, which on Debian is `127.0.1.1`, and writes sent to
  another member then failed.
- A server that joins a cluster as a voter, and is stopped or cut off before it has its vote, gets it on
  the next start with the same `--join`. It stayed without one, and the cluster had a voter fewer than
  it was meant to. The same gives a vote to a member that joined as `nonvoter` and is now started with
  `--join` and the role `voter`, which is the default.
- `weg serve` refuses to start a cluster member without its cluster section, as when `--config` is
  forgotten. The server ran on its own, and what was written there stayed on that member alone once it was
  back in the cluster. To run a former member alone, discard its Raft directory, as before.
- A secondary this server has no route to is reported as not answering. It kept the state it was last
  found in, which could be in step, for as long as it was gone.
- After a change, a secondary is asked for its serial once it has had five seconds to fetch the zone. It
  was asked at once, and so was reported as behind for half a minute after nearly every change. An ACME
  order for a zone with secondaries takes these five seconds longer.
- The findings and trends about secondaries count a zone once, whichever number of secondaries it is
  behind on. Three zones behind on two secondaries were "6 zones".
- A secondary that holds a newer serial than this server is reported as that, in the gauge
  `weg_secondary_zones_ahead`, the signal `secondary.ahead` and a finding after ten minutes. It was
  counted among the secondaries that do not answer, in `weg_secondary_zones_unanswered`.
- In a cluster only the leader asks the secondaries what they hold, as was decided for it. Every member
  did, so a fault at one secondary was found once for each of them. A member that does not lead has no
  `weg_secondary_*` gauges any more, and passes `GET /secondary-status` on to the leader. One that
  comes to lead has asked about every zone within five minutes, and so has a server after a restart,
  which took up to an hour.
- The trends and findings go on while a large import is being written. They stood still until it was done,
  and then recorded all of that time as one point: queries, requests and CPU ten times as high as they
  were. A write that hangs for more than 30 seconds turns critical now while it hangs.
- The lists on the *Traffic* page and the zones in a report are called an estimate only where queries
  were left out of the count, above 2,000 a second. On a busy server they nearly always were.
- CPU in the trends is as exact as it is measured. It was recorded in steps of 10 %.
- Wrong tokens and passwords from IPv6 are counted for each network of 64 bits, as one host can send from
  any address in it. Each address had ten tries of its own. Very many addresses failing at once no longer
  slow down every other request.
- A request without a token for something called `healthz`, as in `DELETE /zones/healthz`, is answered
  with 401. It was let past the sign-in, found nothing there, and on a cluster member that does not lead
  it ended in a 500 and an error in the log.
- While an OpenID Connect provider is down, the sign-in page says so in a sentence, and the log of the
  server why. The page showed whatever the provider had answered, with the names of hosts in it, and
  nothing was logged. Some answers were too long for a proxy to pass on.
- Switching an identity provider off ends the sessions opened through it for good. They were open again
  as soon as the provider was switched back on.
- Every answer of the API says `Cache-Control: no-store`. Without it a browser could keep one that holds
  a secret, such as that of a TSIG key, on the disk.
- Stopping the server no longer waits for a client on port 53 that does not read its answer over TCP. It
  took the full five seconds and ended in an error in the log.
- A secondary that answers a notification within microseconds, as one on the same machine does, is asked
  for its serial afterwards. Now and then it was not asked about that zone again until the next change,
  and was shown in the state of before.
- A secondary that is off is reported as not answering also for a zone that changes every few minutes. As
  long as the changes went on, it was shown in the state it was last found in.
- A secondary whose clock is off can check the signature of the refusal that tells it so, `BADTIME`, and
  says that the clock is the cause. The signature left out that of the request.
- A signed answer over UDP is never larger than what the client takes. With a long key name or
  `hmac-sha512` it could be, and where such a packet is dropped on the way no answer came at all.
- A signed query to a server without any TSIG key is refused with `NOTAUTH` and `BADKEY`, as one signed
  with an unknown key is. It was answered without a signature, which the client discards without saying
  that the key is missing here.
- A query with more than one `OPT` record is answered with `FORMERR`, as RFC 6891 asks for. The server
  took the last of them.
- The `FORMERR` for a query that cannot be read no longer carries an `OPT` record left from the query
  before it.
- A referral to a delegated zone carries the addresses of all its name servers, or is marked as truncated
  where they do not fit. It stopped at 16, so with nine servers that have an IPv4 and an IPv6 address
  each, the ninth was left out without a word.
- `DNAME` records are refused, also in an import. They were stored, but names below one were answered
  with `NXDOMAIN`. One that exists can still be deleted, and a change to it is refused.
- With the reverse policy `multi`, an address that has an entry already is accepted after the default TTL
  of the reverse zone was changed. The new entry takes the TTL of the one beside it. It had another one,
  which an RRset must not have, and the address was refused over it.
- An address at a wildcard, as in `*.example.com. A 192.0.2.10`, no longer gets a reverse entry. It was
  answered in reverse as `*.example.com.`, and a host with the same address got no entry of its own. An
  entry made before goes once its address record is changed or deleted.
- Every member of a cluster has the same dates for when a zone or a record was made and last changed: those
  of the change. Each took its own clock, and one that had been away dated what it caught up on to its
  return.
- A `cursor` that is not one of the listing it is given to is answered with 400. It ended in a 500 and an
  error in the log.
- The zones after the root zone, and the records after those at its apex, are listed. Where a page ended
  at the root, the next one was empty. The record listing with `under=.` no longer leaves the other
  filters out.
- `weg serve` refuses to start on a database it may not write to, as after a backup was put back by
  `root`, and names the file. It started and answered queries, and every change and sign-in failed.
- When the leader of a cluster cannot carry out a change that the cluster has taken, the answer is a 503
  saying that the change may have been made. It could be a 409 or a 404, as if the change had been
  refused, while the other members made it.

#### CLI

- `weg record delete`, `update`, `enable`, `disable`, `detach` and `canonical` find a record by its data
  as `weg record add` takes it: a text without its quotes, an IPv6 address written out. Of two texts that
  differ only in upper and lower case they take the one that was typed, where they took the first.
- Completing a command with Tab no longer waits for an answer nobody sees when the certificate of the
  server is not trusted yet. It suggests nothing until a command has asked about the certificate.
- `weg zone import` and `weg zone reconcile` say which addresses already answer with another name and so
  got no reverse entry. They left it out, and so did the import in the web interface.
- `weg idp set` refuses a flag that belongs to the other kind of provider, such as `--client-secret-file`
  for a directory, and a call without any setting. It reported the provider as changed.
- `weg health`, and every other command on the server's own machine, finds the API at the address in
  `WEG_API_LISTEN`. They read only the configuration file, and a container that set the port with the
  variable was reported as unhealthy.
- `weg zone create` checks `--ns-address` before it creates the zone, and says that the zone was created when
  adding the address fails after that. The new zone dialog in the web interface checks the address as well.
  Both reported an error and left the zone behind, so a second try said that it exists.

#### Web

- A TTL or timer that is left empty or is not a whole number of seconds is refused where it is typed. An
  empty TTL was saved as 0, and one like `1h` was dropped without a word.
- The records of a zone, the list of zones and the history show the answer to what was asked last. After a
  quick change of the zone, the search or a filter, an older answer could arrive later and take its place:
  the records of one zone stood under another, with the buttons that edit and delete them.
- Editing a record writes only the fields that were changed. After a refusal because somebody else had
  changed the zone, *Reload* kept the old values in the dialog, and saving put them back over that change.
  The dialog now shows the record as it is.
- *Try again* on the query stream starts one stream. The one before kept running under the next filter,
  showed what the filter left out, and broke the page once both had the same query.
- A link or bookmark to a zone opens it after signing in. It ended on an error page until the page was
  loaded again.
- The settings of a zone can be saved right after a change made on its *Check* page. They were refused as if
  somebody else had changed the zone.

## [0.18.0] - 2027-01-01

### Upgrading

- The history in the database gains columns. A server of an earlier release refuses to start on a
  database that has them and says so, so take a backup before upgrading; going back means restoring
  that backup.

### Added

#### Server and API

- The setting `proxies` lists the reverse proxies this server trusts. A request from one of them
  counts as the client in its `X-Forwarded-For`: failed sign-ins are limited and listed for that
  address rather than for everybody behind the proxy. With `X-Forwarded-Proto: https` the session
  cookies are `Secure`, and the proxy may speak plain HTTP to this server from another host or a
  container. With `http` no session is opened. The list starts empty, and from anywhere else both
  headers are ignored. Changing it takes the `admin` scope.
- `GET /auth/session` says in `via` which proxy the request came through, whether it is trusted, and
  what it says about the client.
- `weg serve --first-token-hash`, or `WEG_FIRST_TOKEN_HASH`, takes the hash of an administrator token
  made elsewhere. A first start with it stores that token and prints none, so none is in the journal.
- In the history, each event of a commit says in `disabled` and `generated` whether the record was
  disabled and whether the server had generated it. Both are absent in history from before the
  upgrade. The answer to a rollback counts in `stateUnknown` the records it brought back from there.

#### CLI

- `sudo weg setup` leads from an installed package to a server that answers. It explains what it asks,
  lists the answers where there is a choice, and says what Enter does: whether the server stands alone
  or in a cluster, where it answers and who opens the web interface, the first zone and the reverse
  lookups, and the servers around it. It shows what it will change, asks once, writes the
  configuration, starts the service, signs `weg` in and creates the zones. The first server of a
  cluster ends with a code that the others join with. Run again, it starts from what is set now, and
  a start that fails puts the old configuration back.
- `weg login --token` keeps an API token until `weg logout`, in the file only you can read that
  sessions are kept in. The commands that follow need neither `--token` nor `WEG_TOKEN`.
- `weg history show` marks a disabled record with `; disabled`. Disabling one used to show the same
  line twice, once removed and once added. `weg zone rollback` says how many records came back
  without the history knowing whether they were disabled.
- `weg settings set --proxies` sets the trusted proxies, and `weg settings show` lists them. The line
  there for the resolvers now reads *trusted resolvers*, before *a client is named by*.

#### Web

- *Settings* has a section for the proxy in front. It says when the one you came through is not
  trusted yet, adds it with one click, and points out what a trusted one leaves out. The *Overview*
  says so too, and *Certificate* says when the browser shows the proxy's certificate instead of this
  one.
- *History* marks a disabled record in what a change did, and restoring a serial says how many records
  came back without the history knowing whether they were disabled.

### Changed

#### Server and API

- A year's report is compared with the year before. For that every server keeps what each day added
  up to for 800 days instead of 400, and its findings as long, 2000 at most. The first comparison is
  there once both years were recorded.
- A report leaves out the comparison where one in thirty of the days before or more was not
  recorded. For a year that leaves room for twelve, and for 7 and 30 days it stays at none.
- `GET /findings` and `weg findings --since` reach back 800 days.
- A proxy on another host that is reached over HTTPS and speaks plain HTTP to this server gets an
  error saying what to change, where the redirect to HTTPS used to send the browser round in
  circles.
- A sign-in through a provider that lists no redirect URI for the address asked for now says that a
  proxy in front has to pass on the `Host` header. nginx does not do so by itself.

#### CLI

- `weg` asks the server `weg login` was last used with when neither `--server` nor `WEG_SERVER` names
  one. That comes before the address in the configuration file and the default. A command that is
  given a token, in `--token` or `WEG_TOKEN`, does not send it there and goes on with those two.
- `weg login --fingerprint` keeps the fingerprint with the login, so the commands that follow reach a
  server with a self-signed certificate without it.

#### Packaging

- The package points at `sudo weg setup` once it is installed, and purging the deb also removes the copy
  of the old configuration that `weg setup` keeps.

#### Web

- In a year's *Report* each week has the same week of the year before marked across it.

### Fixed

#### Server and API

- An open session is no longer turned away with 429 because somebody else tried wrong tokens from
  the same address. Behind a proxy on the same host that address is everybody's, so ten wrong
  tokens shut the interface for all who were signed in, and one more every six seconds kept it
  shut.
- A first start that fails because the port for the API is taken no longer uses up the administrator
  token. It was stored and never shown, and the next start printed none.
- In a cluster, creating a TSIG key under a name that is taken answers 409, and deleting one that is
  gone answers 404, as on a single server. Either one stopped every member before.
- `weg cluster init` on a server that was in a cluster earlier, or on a backup of one, keeps the
  changes made after it. They were confirmed and then dropped.
- A record whose data cannot be read no longer keeps the server from starting or its zone from being
  updated. The server leaves it out, names it in the log and answers with the rest.
- Record data that could never be sent is refused with the reason, such as a `TLSA` digest with
  colons in it or an `OPENPGPKEY` that is not base64. It was accepted, and then questions for it got
  no answer and transfers of the zone broke off. A record like that from before has to be corrected
  or deleted.
- Requests with an unknown HTTP method are counted together, as `other`. Counting each by itself let
  the memory of the server grow without anybody signing in.
- A server that has run out of file descriptors logs that its cluster port takes no connections. It
  used to crash there.
- The leader turns away a server that wants to join at an address without a machine in it, such as
  `:8054` or `0.0.0.0:8054`, or at one where it reaches another member. `weg cluster init` refuses
  the first kind too. One such join left the cluster without a leader for good.
- The leader turns away a server whose name another member has. It used to take over that member's
  address, and the member missed every change from then on. To move a member to a new address, run
  `weg cluster remove` for it first.
- A server whose join was turned down can be given another `cluster.id`. It was held to the first one
  although it had been in no cluster.
- `weg cluster init` finishes when `weg` is stopped in the middle of it. Servers that joined after
  such a start came up without the zones that were there before.
- Where the reverse automation is off, an address that is changed, disabled or deleted still takes
  along the PTR that was generated for it, and the reverse zone gets a new serial. The PTR used to be
  gone from the database only: this server answered with it until its next start, and the secondaries
  kept it.
- Two changes made at the same time to the settings of one zone, or to one record, both last. Each
  was confirmed, and the later one put back what the earlier one had changed.
- In `HTTPS`, `IPSECKEY`, `AMTRELAY` and `HIP` records a name without its final dot is refused, as in
  every other type. It was stored and answered with `origin-probe-a.invalid.` at its end. A record
  like that from before has to be corrected.
- A record that is disabled goes from the secondaries too. An incremental transfer gave it back to
  them, and they went on answering with it. The first change to a zone after the upgrade reaches each
  secondary as the whole zone, which puts right what it holds. To have that at once, transfer the zone
  by hand, in BIND with `rndc retransfer`.
- A rollback restores whether a record was disabled. One disabled since stayed disabled, and one
  deleted while it was disabled came back and was answered with. History from before the upgrade does
  not say which were disabled, so what was deleted there comes back enabled.
- Rolling back a reverse zone no longer brings back the PTRs of hosts that are gone. They came back as
  if somebody had written them, and the automation never took them away again.
- Datagrams that arrive broken no longer count as load. One of them a second, sent by anybody, made the
  server refuse every query without a DNS cookie.
- DNS over TCP comes back by itself after the server had run out of file descriptors. It used to stay
  silent until the next start.
- Passwords for an LDAP provider that are sent at the same moment count towards the limit on failed
  sign-ins. All of them used to be tried. And many wrong tokens at once now shut their address for
  seconds, as the same number one after the other does. It used to be minutes.
- A web page can no longer lock its visitor out by having the browser ask for the OpenID Connect
  callback. Each such request counted as a failed sign-in.
- A request has 30 seconds to arrive, and an import five minutes. One that never finished held its
  connection for good, without anybody signing in.
- A request whose method or headers are larger than 64 KB is refused with 431. An open connection kept
  up to 1 MB of them in the server's memory, without anybody signing in.
- Every signed query on one TCP connection is answered with its own ID. From the second one on the answer
  carried another, and the client dropped it.
- An RRset sent to `PUT /zones/{zoneId}/rrsets` without `records`, or with `null` there, is refused
  with 400. It was deleted, and a misspelled field was enough for that. An empty list still deletes it.
- The server stops at once while somebody watches the live queries. One open tab used to hold it for
  five seconds and made it end with an error. `weg query tail` says that the server ended the stream.

#### CLI

- `weg serve` stops as it does on Ctrl+C when the terminal it runs in is closed. It used to be cut off
  in the middle of what it was doing.
- The command that `weg tsig create` and `weg tsig show` print for the transfer list keeps what is on
  it. It used to put the new key in place of the whole list, which shut out the other secondaries.

#### Web

- In a window lower than its list of sections, the rail on the left scrolls. Its foot with the way
  to sign out used to be cut off, and a jump to a part of *Settings* pushed the whole page up.
- A `TXT` record longer than 255 characters, such as a DKIM key, or one with characters outside ASCII
  can be edited in its field. An edit used to leave quotation marks in the middle of the text. A value
  the fields cannot show in full is edited as one line.
- *Settings* opens when one of its lists names an address or a key twice, such as `192.0.2.1` and
  `192.0.2.1/32`. It showed an error instead on every visit. The server now keeps such an entry once.

## [0.17.0] - 2026-12-31

### Added

#### Server and API

- `GET /report` reports on the last 7 or 30 whole days beside as many before, or on the last 365:
  the queries and how they were answered, the zones asked for most, the API and the writes, what
  went wrong and for how long, who changed how much, and how each member got through it. In a
  cluster it is the sum over the members, and names those that did not answer. For it every server
  keeps what each day added up to, for 400 days, with the queries of its hundred most asked zones
  and no address or name. The first report covers the day of the upgrade, once that day is over.

#### CLI

- `weg report` prints that report for the last 7 days, or with `--range` for 30 days or a year.

#### Web

- *Report* shows the same report: the queries of each day with those of the days before marked
  across them, and under it the findings, the zones, the API, the changes and the servers. *Print*
  puts it on paper or into a PDF, without the rest of the interface and in the light theme.

### Changed

#### Server and API

- Findings are kept for 400 days instead of 30, still 1000 at most, and `GET /findings` and
  `weg findings --since` reach back as far.

### Fixed

#### Server and API

- The trends weigh the shares of the DNS answers, and the parts of a write's time, by how much
  there was of each. One wrong name in a quiet ten seconds counted as much as a thousand good
  answers in a busy one, so on a quiet server the failed answers of a week, a month or a year stood
  far too high in *Trends* and `weg trends`. What was recorded before keeps its old value.

## [0.16.1] - 2026-12-31

### Changed

#### Server and API

- A write in a cluster goes through the cluster's log once instead of twice. Three members on one
  machine took about 125 writes a second where they took 66, and `write.log` in the trends drops
  accordingly.

### Fixed

#### Server and API

- A leader that lost the lead in the middle of a write and won it back after another member had
  written no longer puts its outdated change into the cluster's log. That change could be applied
  nowhere, so one member after another left the cluster until no majority was left to write. Such a
  write is now answered with a 503, and nothing is written.
- A write that is under way when the leader loses the lead is answered with a 503 rather than a 500.
  If the change was already on its way to the other members, the answer says that it may have been
  made all the same: the next leader decides that.
- A member that has passed a write on and gets no answer says that the change may have been made. It
  said that the leader could not be reached, as if nothing had been sent.

## [0.16.0] - 2026-12-31

### Added

#### Server and API

- A write says where its time went: waiting in line for the writes before it, on the cluster's
  log, or on the change itself. The trends have it as `write.queue`, `write.log` and
  `write.work`, beside `write.rate`, `write.p50`, `write.p99` and `write.oldest`, which is how
  long a write that has not ended yet has been under way. Every member of a cluster measures
  its own disk under the log as `write.disk`. `/metrics` has the same as
  `weg_write_duration_seconds`, `weg_write_spent_seconds_total`, `weg_write_oldest_seconds` and
  `weg_cluster_log_write_duration_seconds`.
- A write under way for more than ten seconds is a finding, critical after thirty. So is a disk
  that takes more than 100 ms for the cluster's log, and a write latency far above its last
  hour.
- The answer to a write has a `Server-Timing` header with the three parts, also where a member
  forwarded the write to the leader. The slowest requests in `GET /requests/top` have them as
  `spent`.

#### CLI

- `weg api top` says what most of the time of a slow write went on.

#### Web

- *Trends* draws how long writes take, where their time goes and how long the oldest one has
  been under way, and for a member of a cluster the disk under its log. *Slowest requests* on
  the *API* tab of *Traffic* says what most of a write's time went on, and a finding about
  writes leads there.

### Changed

#### Web

- The charts of *Trends* and the overview draw a range as about a hundred points rather than
  everything the server kept, with round times and a value at the middle of the axis. Queries,
  requests, writes and what waits are columns. The pale part reaches up to the highest value, and
  pointing at it says how high. A rate below one a second is given per minute, and a chart with
  nothing to draw says what there was none of.
- The axes no longer shrink to fit whatever is there: a CPU at 0.6 % reads as idle rather than
  filling its chart. *Leader contact* on *Cluster* reaches to 500 ms at least, for the same reason.

### Fixed

#### Server and API

- A write that went through is answered as one, however long it took. One that ended after the
  30 seconds a request may take was answered with a 500 although it was made. On a single server
  it could also be missing from the DNS answers until the next change to its zone, and so could
  one whose client hung up just after it was stored.
- An import may take five minutes, which is how long `weg zone import` waits for it. After 30
  seconds the server gave up, so a zone of a hundred thousand records could not be relied on to
  arrive, and a member that forwarded it said that the leader could not be reached.
- On a server that is asked very little, three wrong names within half a minute no longer make a
  finding. The shares of NXDOMAIN and REFUSED are judged from one answer a second on.
- With the reverse conflict policy `last-wins`, creating a reverse zone answered 404 when two names
  shared an address, and left the zone behind without entries. Filling one in, checking it with
  `--reverse` and adding two such names in one change or import failed the same way. Filling a zone
  in also no longer takes an entry from the name that has it.
- A reverse entry in a classless zone (RFC 2317) that goes to another name keeps its delegation in
  the parent zone. *Make canonical* and `last-wins` lost it, and the address stopped answering in
  reverse with the parent zone's next change or the server's next start. Filling the zone in
  brings back one that was lost.
- Under `reject`, creating a reverse zone answered 409 when two names shared an address, and left
  the zone behind without entries. It is filled now, with one name for each address, and the check
  reports the others.
- A `/24` that is created after its classless zone gets its delegations, and filling a zone in
  writes any that are missing. Where a record in the `/24` is in the way, the check names it.
- A classless zone created under a `/24` takes its entries over with the names they have. An
  address that several names share could go to another of them and stop answering in reverse.
- Deleting a zone records the delegations that go with it in the history of the `/24`, so that its
  secondaries drop them as well.
- A write that leaves a hand-written reverse entry in place under `last-wins` says so: the conflict
  carries `first-wins` as its policy. `weg` reported that the address now answered with the new name.
- Stopping the server no longer waits for a TCP connection that has nothing more to ask. When the
  stop came just after an answer on one, it could take five seconds and end with an error.

#### Web

- *DNS answers that failed*, *DNS latency* and *API latency* are drawn over a hundred answers at
  least. On a server asked a few times a minute they jumped with every single one.
- *Queries per second* on the query stream goes back to 0 when nothing is asked any more. The
  chart stood still at the last rate until the next query came.
- Restoring a zone in the history shows what came of it, also where several addresses lack the same
  reverse zone or several names want the same address. The zone was restored, but the page
  said *Something went wrong*.
- A name that takes an address over under `last-wins` is shown as *Taken over*. The zone's page said
  that nothing was overwritten.
- *Routes* and *Slowest requests* on the *API* tab of *Traffic* fit beside the other lists. In a
  window 1300 pixels wide the times at their end were cut off.

## [0.15.0] - 2026-12-30

### Added

#### Server and API

- Every server counts who calls its API over the last day: the routes and the callers with
  the most requests, how long they took, the slowest, the last that failed, and the addresses
  that failed to sign in. `GET /requests/top` answers with it for 15 minutes, an hour or 24
  hours, to a token with the `admin` scope, and in a cluster with the sum over every member.
  Like the lists of who asks, these are kept in memory alone.

#### CLI

- `weg api top` lists who called the API, what was slow, what failed and where sign-ins fail.

#### Web

- *Traffic* has two tabs, *DNS* and *API*. The second shows the routes and callers with the
  most requests, the slowest requests, the last failures and the addresses that failed to
  sign in. A finding about the API on the overview leads there with *Who called*.

### Changed

#### Web

- *As a zonefile writes it*, on the *Ask* page, is in sentence case and a size larger, like the
  text around it.

### Fixed

#### Server and API

- Somebody guessing tokens or passwords from one address is a finding. *Refused sign-ins*
  counted only the guesses the server answered with a 401, and after ten of them it turns the
  address away with a 429 instead, so a hundred guesses a second read as one every six
  seconds. Requests without any credential no longer count as failed sign-ins.
  `weg_api_failed_sign_ins_total` and the signals `api.rejected` and `api.blocked` have the
  numbers.

### Upgrading

- An alert on `weg_findings_active{rule="unusual.api.401"}` no longer fires, because that rule
  is gone. Use `api.blocked` for one address that keeps guessing, and `unusual.api.rejected` for
  many of them.

## [0.14.0] - 2026-12-25

### Added

#### Server and API

- Every server counts who asks it, and for what, over the last day: the clients, zones and
  names asked for most, how the queries ended, and which client asked which zone for which
  type. `GET /queries/top` answers with it for 15 minutes, an hour or 24 hours, and in a
  cluster with the sum over every member. The lists hold client addresses, so they are kept
  in memory alone: they are in no database and no backup, and a restart empties them.

#### CLI

- `weg query top` lists who asked for what most.

#### Web

- *Traffic* shows who asks, for which zones and names, and with what result, over every
  server together. A row opens the same queries in the query stream, and a finding about DNS
  on the overview leads to the lists with *Who asked*.
- The query stream takes its filter from the address, so a filtered stream can be linked to.

### Changed

#### Web

- The two links in the record editor, *Edit as one line* and *Back to the fields*, are in
  sentence case and a size larger, like the text around them.

### Fixed

#### Web

- While the query stream samples, *Queries per second* counts every query that matched the
  filter. It counted only the ones sent to the page, so a flood of thousands a second was
  drawn as a few hundred.
- A row of the query stream stays one line high where it names a client and the resolver that
  asked for it. On a small laptop the latency broke in two, with its unit below the number.

#### Server and API

- A sampled query stream picks the queries it shows at random. It took every nth, which could
  fall in step with traffic that repeats and show one of two clients and never the other.

## [0.13.1] - 2026-12-25

### Changed

#### CLI

- `weg cluster status` says where the member asked stands in the log in one phrase, with
  long numbers grouped: `current at entry 1,234,567`, or `7 entries behind: applied
  1,234,560 of 1,234,567`. It used to give both numbers every time.

#### Web

- The interface is easier to read. Text is a size larger, and the faintest grey text is now
  readable against every background. The greys are neutral instead of tinted blue, and the
  rail sits a shade behind the page. Buttons, field labels and chart titles are in sentence
  case, while capitals are kept for headings, column headers and chips. The numbers on the
  overview take the full width, and trend charts are taller.
- The *Cluster* page shows this server's log as *Current* or as so many entries behind. The
  exact entries are in the tooltip, where a log of millions of writes no longer crowds the
  page.
- At the *1h* range, the share of DNS answers that failed is drawn over the minute before
  each point, weighted by how many answers there were. With a handful of answers every ten
  seconds the line jumped between nothing and all of them.
- DNS latency, API latency and the failed answers are joined by a dashed line across steps
  in which nothing was asked, where they used to fall apart into dots. A step in which the
  server recorded nothing still breaks the line.

### Fixed

#### CLI

- `weg findings --help` names every rule it looks for; the leader contact was missing from
  the list.

#### Cluster

- A member back from a restart with no leader to hear from said it had applied more of the
  log than was committed, as in `applied 5 of 0`: in `weg cluster status`, on the *Cluster*
  page and as `committed` in `GET /api/v1/cluster`. What it has carried out now counts as
  committed.

#### Web

- On the leader, *Leader contact* in the trends says *Is the leader*. It used to show the
  last contact the member had while it still followed.
- On a phone the overview's five numbers stand in two rows. They used to run off the side of
  the screen, and the last two were reached only by scrolling the strip.

## [0.13.0] - 2026-12-25

### Added

#### API

- `GET /api/v1/trends` answers with what this member measured over the last hour, day, week,
  month or year: DNS and API traffic, error shares and latency, the secondaries, CPU, memory,
  disk, the certificate and the snapshot, and in a cluster how long ago the member last heard
  from its leader and how many committed entries it has yet to carry out. Every member
  records them every ten seconds by itself, with nothing to set up, and keeps them in its own
  database for 400 days at most. A restart empties the hour, which is kept in memory, and
  loses at most a minute of the rest. `?series=` picks signals by name, and an unknown name
  is refused with the one probably meant (D59, D61).
- `GET /api/v1/findings` answers with what the servers found wrong in their own trends: a
  certificate close to expiring, a disk running full, secondaries behind or not answering,
  DNS under load or dropping queries, failing API requests, a cluster member that has not
  heard from its leader for more than half a second, and anything unusual against the
  member's own last hour, such as a jump in NXDOMAIN answers or in latency. Each finding
  says when it started, when it ended and how bad it got, and `verdict` is the worst of those
  still open. In a cluster the member asked asks every other one, and lists one that does
  not answer within two seconds as a finding of its own, open since the first time it did
  not. A member from before findings were kept has none to give and is left out. `?since=`
  reaches back up to 30 days for findings that have ended (D60, D61).
- `GET /api/v1/cluster` says which version each member runs, as `version`, and how many
  milliseconds ago it last heard from its leader, as `leaderContactMs`. `answerMs` is how
  long a member took to answer the one asked. A witness gives the first two as a server
  does; a member or witness from before these fields leaves them out (D61).

#### CLI

- `weg trends [SIGNAL...] [--range 1h|1d|7d|30d|1y]` prints each signal's lowest, mean,
  highest and latest value over the range, for the member `--server` names (D59).
- `weg findings [--since 72h|DATE]` lists what each member found wrong in its own trends,
  newest first, with when it started and when it ended, or "still" while it lasts.
  `weg status` names the findings open now, the critical first, or says there is nothing
  unusual (D60).

#### Observation

- `weg_api_requests_total` counts the API's answers by route and status code, a request
  refused for want of a token included, and `weg_api_request_duration_seconds` times them.
  The route is the pattern it matched, such as `/api/v1/zones/{zoneId}`, so a zone's id never
  becomes a label. The query stream is counted but not timed, because it lasts as long as
  somebody watches it. Writes another member forwards to this one are counted where they
  came in.
- `weg_findings_active{rule,severity}` is 1 for each finding open now, so an alert can follow
  what the server finds wrong without anybody choosing thresholds (D60).
- `weg_cluster_leader_contact_seconds` says how long ago this member last heard from its
  leader, and `weg_cluster_unapplied_entries` how many committed entries it has not carried
  out yet. The leader has no contact to give, and a member that has left gives neither (D61).

#### Web interface

- *Trends* draws what the member it talks to measured over the last hour, day, week, month
  or year: DNS queries and the answers that failed, DNS and API latency, API requests, CPU,
  memory and storage, and in a cluster how closely the member follows its leader, with what
  the process has answered since it started below. A line is
  the mean of each step with the highest value shaded above it, except for latency, which
  draws the worst of each step. Pointing at a chart, or moving along it with the arrow keys,
  reads all of them at the same moment, and each one opens as a table. The range is in the
  address, so a reload or a link keeps it (D59).
- The overview leads with what is wrong. Every finding still open stands in its first line,
  the critical first and after the member that found it, or "Nothing unusual" when there is
  none. A list below, there only when something was found, names what was found over the
  last day, open or ended, and "Show in trends" opens *Trends* at the range and the moment a
  finding started (D60).

### Changed

#### CLI

- `weg cluster status` shows the version each member runs, with "(differs)" beside one that
  is not the version of the member asked, and how long ago each member last heard from its
  leader. A member behind reads "2 entries behind" where it read "2 behind" (D61).

#### Web interface

- *Cluster* shows the version each member runs, marked where it is not this server's, and
  how long ago each member last heard from its leader, marked late from half a second on.
  The leader, which has nobody to hear from, says so. Beside the contact stand how long the
  member took to answer and a line of the last five minutes, drawn from what the page was
  told each time it asked. A member behind reads "3 entries behind" where it read "3 behind"
  (D61).
- The overview fits on one screen: what is wrong, the numbers, DNS over the last day and the
  recent changes. What the process has answered since it started moved to *Trends*. The
  queries per second of the last two minutes are gone, and so is *This session* with the age
  of the snapshot: the rail names the session, and pointing at the name says when it ends.

### Fixed

#### Cluster

- A leader that took itself out, with `weg cluster leave` or `weg cluster remove`, could be
  told it had failed although it had left: the check whether it had already left came after
  the change it was checking for. It now comes before.

## [0.12.0] - 2026-12-17

### Added

#### CLI

- `weg serve` reads `WEG_JOIN` and `WEG_ROLE` when `--join` and `--role` are not given,
  so a packaged service or a container is told to join through its environment instead of a
  changed command line. A flag that is given still wins (D58).
- `weg serve --reset-certificate`, or `WEG_RESET_CERTIFICATE=1` in a service's environment,
  starts a member again whose stored API certificate it cannot start with. A new self-signed
  certificate, whose key no client has pinned yet, takes the place of that certificate, a
  waiting request and the ACME account. A certificate the member can start with is kept, so
  the variable can stay in a drop-in. A database with no certificate in it is refused and
  named, so a reset run from a shell on a database the service does not use fails rather
  than report success. The error such a member stops with names both ways, where it used to
  send you to SQL against the database (D58).

### Changed

#### CLI

- `weg config show` says that it shows a start from where it runs, as the user running it. A
  service under systemd or in a container has its own environment, and may read a file that
  user cannot (D58).

## [0.11.0] - 2026-12-17

### Added

#### API

- A write to a zone can carry `If-Match` with the zone's `ETag`, and is refused with 412
  rather than made if the zone has changed since it was read. Reading a zone, its records or
  one record answers with that `ETag`, and so does every write that changed the zone or
  carried `If-Match`, other than deleting one (D57).

#### Web interface

- Adding, editing, taking over or deleting a record, and saving a zone's settings, no longer
  writes over a change somebody else made to the zone after the page read it. The page says
  the zone has changed and offers to reload it. A record dialog keeps what was typed in it;
  reloading the settings shows the zone as it now is (D57).

### Fixed

#### DNS

- A query or a zone transfer request whose TSIG record carries no data is answered FORMERR,
  as RFC 8945 §5.2 asks. Before, a server holding keys refused it with a NOTAUTH whose own
  TSIG record no client could parse.

## [0.10.2] - 2026-12-16

### Fixed

#### CLI

- `weg serve` on every address names the API as `http://127.0.0.1` rather than
  `http://[::1]`, which a host without IPv6 does not have. On the default port the `export`
  line of the first start then needs no `WEG_SERVER`, and leaves it out.
- Stopped at a server's redirect to HTTPS, `weg` no longer suggests giving a loopback address
  without a scheme. It reads such an address as `http://` again.

## [0.10.1] - 2026-12-10

### Fixed

#### API

- On a member that does not lead, an ACME order waits until the zone's secondaries hold its
  challenge record. Before, a serial that other writes had moved was enough, and the CA
  could be sent to ask before the record was there.
- A server's own certificate is valid for 800 days rather than ten years, because macOS and
  iOS refuse one valid for longer than 825 days even when it is trusted by hand. Two thirds
  into that it is renewed under the same key, so a fingerprint `weg` keeps stays good; a
  browser told to accept the certificate asks again. One made by 0.10.0 is renewed at the
  next start.

### Security

#### CLI

- `weg` follows a redirect only to the address it came from. One to `http://`, to another
  host or to another port is refused and named, because the token or session would have
  gone along with it.

## [0.10.0] - 2026-12-10

### Added

#### API

- The API and the web interface answer over HTTPS on the port they already listen on, under a
  certificate each server makes for itself on its first start. Its fingerprint is written to
  the log at start.
- `/certificate` says which certificate a server answers under, replaces it with an uploaded
  one or with one signed from a request the server writes, and goes back to the server's own.
  A private key is never read back.
- A server orders its certificate through ACME, from Let's Encrypt or any directory named by
  its URL, with external account binding where the CA wants one, and renews it once a third
  of its lifetime is left. The challenge is answered from the server's own zones, as a commit
  that is taken away again, so every name has to be in a zone the server holds.
- `PUT /certificate/acme` sets it up, and `/certificate` says how the last attempt went.

#### CLI

- `weg certificate` shows and replaces the certificate a server answers under.
- `weg certificate acme` sets it up.
- `weg` trusts a server's own certificate once a person has compared its fingerprint, or when
  it is named with `--fingerprint` or `$WEG_FINGERPRINT`, and keeps it beside the sessions.

#### Web interface

- *Certificate* shows the certificate the server answers under and replaces it.

#### Observation

- `weg_api_certificate_expiry_timestamp_seconds` says when the certificate the API answers
  under runs out.

### Changed

#### API

- Plain HTTP to the API from another machine is answered with a redirect to HTTPS. A proxy or
  a Prometheus scraping `/metrics` on another machine has to speak HTTPS to it. On the same
  machine they keep working, and a health check of `/api/v1/healthz` keeps working from
  anywhere.

#### CLI

- `weg` takes an address without a scheme as HTTPS, unless it is a loopback one. A session
  `weg login` kept under such an address before is not found any more; sign in again.
- Given an `http://` address of another machine, such as a `$WEG_SERVER` exported earlier,
  `weg` stops at the server's redirect and names the address to use: `https://`, or no scheme
  at all. A server of an earlier release, met during a rolling upgrade, still needs `http://`.
- `weg serve` gives the API's address with `https://` when it listens on an address other than
  loopback, and as `http://127.0.0.1` (or `http://[::1]`) when it listens on every address, in
  the line saying where the API is and in the `export` line of the first start.

#### Storage

- The database gains a table, `node_settings`. A server of an earlier release refuses to start
  on a database that has it and says so, so take a backup before upgrading; going back means
  restoring that backup.

### Security

#### API

- A sign-in through OpenID Connect that reaches the server over HTTPS takes an `https://`
  redirect URI registered for the address the browser used, where there is one, so its code
  comes back over HTTPS. Otherwise the first one listed for that address is taken, as before.

## [0.9.0] - 2026-11-01

### Added

#### Packaging

- Every release carries deb and rpm packages for amd64 and arm64 beside the archives, listed
  in `checksums.txt`. They install `weg`, the systemd unit and shell completions for bash,
  zsh and fish. Installing starts nothing. The configuration file is written from the
  example only where there is none, and is never replaced afterwards. An upgrade restarts a
  server that was running and leaves a stopped one stopped. Purging takes the configuration
  and leaves the database.

### Security

#### Packaging

- The systemd unit reads `/etc/wegweiser/config.yaml` as a credential, so the file can be
  mode 0600 and owned by root, as one holding the cluster's secret should be. The service
  runs as a dynamic user, and until now could read the file only if every account on the
  host could. The service no longer starts without the file, rather than running on the
  defaults. A unit installed by hand has to be replaced to get this. Once the file is mode
  0600, `weg` run by anyone but root cannot read the API's address from it and asks
  `127.0.0.1:8053`, where the API listens unless told otherwise; an API moved elsewhere is
  named with `--server` or `$WEG_SERVER`.

## [0.8.0] - 2026-10-31

### Added

#### API

- `/identity-providers` holds the OpenID Connect providers and LDAP directories people are
  to sign in through, and which of their groups is given which scope. Managing them needs
  the `admin` scope, and a client secret or bind password is written and never read back.
  An update that leaves one out keeps it only while the provider's address and the account
  it is for stay the same.
- A person signs in through an OpenID Connect provider by being sent to
  `/auth/oidc/{providerId}/start`, with the authorization code flow and PKCE, and holds
  the strongest scope their groups map to. A person in no mapped group is refused.
  Switching the provider off or removing it ends the sessions opened through it, and a
  commit names the person and the provider. `/auth/providers` tells the sign-in page,
  without a credential, which providers are switched on.
- A person signs in through an LDAP directory with `POST /auth/ldap/{providerId}`, which
  finds their entry, binds as it with their password over TLS and forgets the password.
  A wrong password and a name nobody has are answered alike.
- `/auth/oidc/{providerId}/start` takes `loopback` and `key`, which `weg login` sends. The
  callback then sets no cookies in the browser and sends it to that port of 127.0.0.1
  instead, with the session sealed to the key, or with the reason there is none.
- `POST /identity-providers/check` tries what a sign-in through a provider needs, short of
  somebody signing in, for a saved provider by its id or for a draft before it is saved,
  and says at each step what it found or what is wrong: an OpenID Connect provider's
  discovery document, a directory's connection, bind and bases. Given a username, a
  directory also says who that is, which groups they are in and the scope those give them,
  without a password.
- `POST /identity-providers/{providerId}/end-sessions` ends every session one person holds
  through a provider, on every member, so that somebody taken out of a group upstream loses
  what it gave them at once rather than when their session runs out. They can sign in again.
- `POST /identity-providers/{providerId}/try-sign-in` gives an administrator the address of
  a sign-in that opens no session, at an OpenID Connect provider whether it is switched on
  or not. `POST /identity-providers/check` then says what it came to: whether the provider
  took the client secret, who signed in, the groups it sent and the scope those give them.

#### Web interface

- The sign-in page offers the identity providers that are switched on: a button for each
  OpenID Connect provider, and a directory's name and password beside the token. When a
  provider refuses somebody, the page says why.
- *Providers* adds, changes, switches off and removes the identity providers, each from
  its row in the list as well as from its page. Who each lets in is set per scope, admin,
  write and read, as the groups given each, and a provider that lets nobody in says so. A
  secret is typed in and never shown again, and the redirect URI for the address the page
  is served from is offered with one click.
- A provider's page checks it as its fields stand, saved or not, in a column beside the
  form, and says when the fields have changed since. Looking somebody up in a directory
  lists their groups, and a click gives one a scope.
- A provider's page ends every session one person holds through it, by the name a commit
  gives them.
- An OpenID Connect provider's page tries a sign-in before the provider is switched on, and
  its check column shows who came back and with which groups, each given a scope with a
  click.

#### CLI

- `weg idp` adds, lists, shows, changes and removes the identity providers and their group
  mappings. A client secret or bind password is read from a file, or from standard input
  with `-`, so that it stays out of the shell's history. `weg idp end-sessions PROVIDER NAME`
  ends every session one person holds through a provider. `weg idp check --sign-in` signs in
  at an OpenID Connect provider in a browser, opening no session, and says who came back,
  with which groups and the scope those give them.
- `weg login` signs a person in through an identity provider: a directory asks for the
  name and password in the terminal, without echo, and an OpenID Connect provider opens a
  browser that comes back to the command. The session is kept per server address in a
  file only its owner can read, and every command after it uses it unless `--token` or
  `$WEG_TOKEN` names a token. `weg logout` ends it.
- `weg idp check NAME` runs that check and shows each step, and `--username` looks
  somebody up in a directory. `weg idp add` and `weg idp set` take `--dry-run`, which
  checks the provider as it would be saved and saves nothing.

#### Observation

- `weg_process_start_timestamp_seconds` says when the server started. Unlike the process
  collector's `process_start_time_seconds`, it is there under the shipped systemd unit too,
  which hides the boot time that one is worked out from.

### Changed

#### Cluster

- A member that leads hands leadership to another before it stops, so a write is taken
  again at once rather than refused until the others notice it has gone. A witness is
  passed over, since it would only hand leadership on again.

#### Web interface

- The sign-in page is laid out anew: which server this is and how it stands on one side,
  and on the other the identity providers as the way in, each saying what it will ask for,
  with the API token folded away below them unless there is no provider.
- Settings, and a zone's settings, are laid out as rows: what a setting is on the left and
  its control on the right, in sections the settings page lists beside them.
- What can be done to a zone, a record, a token or a key is shown in its row all the time,
  not only while the pointer is over it.

### Fixed

#### API

- A sign-in, with a token at `POST /auth/session` or through a directory, has to say it is
  `application/json` and is answered 415 otherwise. A form on another site could post one
  as text/plain and sign a visitor's browser in as whoever wrote it.

#### Web interface

- Signing in holds on every member of a cluster and survives a restart. It used to hold
  on the member it was made on, and only until that member restarted. Signing out ends
  the session on every member while the cluster takes writes, and revoking a token ends
  the sessions opened with it.
- The overview shows the uptime again on a server run by the shipped systemd unit. It
  showed a dash there, because the start time it read was never exported.
- Reloading the interface with a session cookie from before a restart, or one that has run
  out, no longer locks the browser out of signing in. The server forgets such a cookie
  instead of counting it as a rejected token.

#### CLI

- `weg status --output json` carries `startedAt`, which it always meant to but never did.
- Flags that cannot be given together, such as `--enabled` and `--disabled`, and a required
  flag left out end with exit status 2 and a pointer to `--help`, as every other mistake on
  the command line does, rather than with 1.

## [0.7.0] - 2026-10-24

### Added

#### DNS

- A query carrying the client subnet option of RFC 7871, which a resolver in front sends
  to say whom it asks for, is answered with the option back and a scope of 0, as RFC 7871
  asks of an authority. The answer is the same for every client, and the scope says so,
  so a resolver keeps one cache for all of them. An option that cannot be read is answered
  FORMERR.

#### API

- The settings carry `resolvers`: the resolvers in front whose word on the client they ask
  for is believed, as addresses or prefixes. It starts empty, which believes nobody,
  because the option says whatever its sender wrote into it.

- A query event from one of them carries `for`, the client it asked for: an address, or
  the network the resolver cut it down to. `client` stays the address the query came
  from, and the stream's `client` filter matches either.

#### CLI

- `weg settings set --resolvers 127.0.0.1,::1` names them, and `weg settings show` says
  who they are.

- `weg query tail` shows the client a believed resolver asked for where it showed the
  resolver, with `via` and the resolver after the name, and `--client` finds it.

#### Web interface

- The settings have a panel for them, under *A resolver in front*.

- The query stream shows the client a believed resolver asked for in the *From* column,
  with the resolver beside it, so that behind Unbound a row no longer reads `127.0.0.1`.

### Fixed

#### CLI

- `weg history list --name` lists what the server wrote by itself at that name too, as the
  web interface does. A reverse entry was only ever written by the server, so its history
  used to say that no commits matched unless `--all` was given.

#### Web interface

- The fonts the interface ships, Barlow, Barlow Condensed and JetBrains Mono, now travel
  with the SIL Open Font License they are under, as that licence asks. The binary carries
  the text beside them and serves it at `/licenses/`, so it reaches a container image too.

## [0.6.0] - 2026-10-24

### Added

#### API

- `GET /cluster` says how close the cluster is to taking no writes: `quorum`
  counts the voters, how many make a majority, and how many of them answered
  the member that was asked.

- `GET /ask?name=…&type=…` says what this server answers for a question, as
  a query over TCP would be told: the response code, the AA bit, the three
  sections, which zone answered, the server's own reason where the code is
  not enough, and what kind of answer it is (an answer, an alias, no data, no
  such name, a referral, refused). It reads the snapshot the query path
  serves, so it never says anything the server would not (D49).

- A zone in a listing carries `records`, how many records the server answers
  from for it, counted as `/healthz` counts them.

- `GET /commits?name=…` lists the commits that added or removed a record at
  one name, in whichever zone: the history of a name rather than of a zone.

#### CLI

- `weg ask NAME [TYPE]` says what the server answers for a name, over the
  API, so it needs neither `dig` nor a route to the DNS port. It opens with
  the response code, the zone and the kind of answer in one line, as in
  `NOERROR from example.com.: an alias, 2 records starting with the CNAME`,
  and lists the sections below.

- `weg history list --name www.example.com` lists what happened to one name.

#### Web interface

- An **Ask** page (`g a`) says what the server answers for a name and a type:
  what kind of answer it is first, then the response code, the zone and the
  records, section by section. Every name in an answer asks about itself, so
  an alias or a delegation can be followed by clicking. Each record has a way
  to ask about it from its row, a name in the query stream leads to the same
  question, and a name typed into the palette can be asked about from there.

- The zone list says how many records each zone answers from and how many of
  its copies on secondaries are in step, with each state under the pointer.
  A disabled zone says so beside its name, and the column that said
  *Serving* on every other row is gone.

- A zone's page says how many records it answers from, where its copies on
  secondaries stand, and its last change: when, by whom and what.

- The history narrows to one name, from the clock on each record's row or
  from the Ask page, and shows everything that happened to it, the entries
  the server wrote by itself included.

#### Cluster

- `weg cluster status --watch` asks again every two seconds, so a member
  going or coming back shows as it happens.

### Changed

#### CLI

- `weg status` opens with how the server stands, a line each for what it
  serves, whether its cluster takes writes and how many voters it can lose, and
  how many copies on secondaries are known to be in step. With `--output json`
  these are two added fields, `cluster` and `secondaries`, and every field that
  was there before is where it was.

- `weg history list` lists what people did, as the web interface opens on it,
  and leaves out the entries the server wrote by itself because of them, such
  as a PTR kept in step with an address. `--all` brings those back, with
  `--output json` too.

- `weg record delete`, `weg record disable`, and an update that moves an
  address, say which PTR went with the record, as `add` and `enable` say which
  was generated.

- Colour is kept for what is not as it should be. A zone enabled, a token or
  key active, a cluster member current, a secondary in step, a NOERROR in
  `weg query tail` and a setting that is set are no longer green, so that
  what is yellow or red stands out from the rows around it.

- `weg zone disable` and `weg zone enable` answer in one line with the
  serial, as the record commands do, and `disable` says how to undo it. They
  used to print a block of settings that had not changed.

- `weg secondary status` opens with what the table adds up to, as
  `2 of 6 copies not known to be in step: 1 behind, 1 silent`, so the rows are
  read for the ones it names rather than scanned for them.

- On its first start `weg serve` shows the administrator token as the
  `export` line that hands it to `weg`, with `WEG_SERVER` in it when the API is
  not on its default address, and says that the web interface is at that
  address and signs in with the same token.

- `weg --help` lists the commands in groups by what they are for, and every
  command group has examples and a description beyond its one line. Help that pointed at `docs/decisions/`, which
  nobody holding only the binary has, points at the page on wegweiser.zone.
  `--yes` has `-y` beside it, `weg settings` takes `--server` and `--token`
  itself, `weg health` no longer offers a `--token` it has no use for (it
  still accepts one), and `--notify` and `--transfer-allow` show their value
  as `addresses` rather than a mangled `key:<name>`.

#### Cluster

- `weg cluster status` opens with whether the cluster takes writes and how
  many voters it can lose before it stops, as in `takes writes, and the next
  voter lost stops them: 2 of 3 voters answered, 2 needed`. Which member leads
  is said beside its name rather than in a column of its own.

- `weg cluster remove` and `weg cluster leave` say, before they ask, what the
  removal leaves of the majority, and say plainly when the cluster would take
  no writes afterwards: taking out a voter that answers while another is off
  is how that happens.

- The Cluster page opens with the same answer, beside the voters drawn as a
  row of seats with a mark where the majority is reached. Why a member was not
  reached is written under it rather than kept in a tooltip, the page asks
  again every five seconds while it is in view, and removing a member says
  what it leaves of the majority instead of a general warning. The button
  that takes a member out is there without hovering over its row, so it can be
  reached on a touch screen.

- *Add a server* on the Cluster page says what to write on the server that
  joins: its cluster section and the command that starts it, and how a
  witness joins instead.

- A cluster that has lost its majority is no longer news only on the Cluster
  page. Every page says so in a band across the top, with the counts, and
  offers no change it could not make: where a button would be it says *No
  writes*, as a session that may only read sees *Read only*. The rail says
  *takes no writes*, or *no voter to spare* while one more failure would stop
  them, where it already said that a server had left its cluster.

#### Web interface

- The overview opens with how the server stands, a line each for whether it
  answers, whether its cluster takes writes, and whether the secondaries hold
  what it holds, each leading to the page that explains it. It takes the place
  of the *Status* figure, which said `serving` whatever else was wrong. A
  server with no zones yet offers to create one or import a zonefile there,
  above charts that would otherwise be empty.

- The interface fits a phone. Below tablet width the rail waits behind a
  button in a bar across the top, which keeps the line about how the server
  stands, and a page's own bar wraps its buttons below its title instead of
  running off the side of the screen.

- On a phone every table keeps the columns that answer its question and
  leaves the rest out: a record's name, type and data, a query's name, type,
  answer and how long it took, a member's state. The history gives the list
  and the change it shows a share of the screen each, one above the other.

- Editing or deleting a record, and deleting a zone, revoking a token or
  withdrawing a key, were buttons that appeared only under a mouse pointer. On
  a touch screen, where nothing hovers, they are now always there.

- The command palette, Ctrl K, starts things as well as going places: a new
  zone, record, token or key, an import, and the check or history of the zone
  on the screen, which come first. It lists Secondaries, with `g 2`, and the
  rail and the palette list the sections in the same order.

- Zones, records and the history show the bar for paging through them only
  when there is more than one page.

- Colour is kept for what is not as it should be. A zone serving, a token
  usable, a key signing, a member current, a secondary in step and a NOERROR
  answer are no longer green on every row, so that a disabled zone, an
  expired token or an NXDOMAIN stands out from the rows around it.

- The zone list writes a primary name server inside its own zone as a
  zonefile does, `ns1` rather than the zone name a second time, and marks a
  reverse zone without the accent colour.

- The history's button for putting a zone back read *Revert to this state*,
  which could mean the state before the chosen change as easily as the one it
  made. It reads *Restore serial 15*, the state right after it. A row gives
  its width to the zone and the comment, with the serials and the time at its
  edge, and the zone filter keeps its width whichever zone is chosen.

- A zone's page opens with its facts on one line rather than a row of five
  tiles, and says *Disabled, not answered* only when it is. Whether a record
  was generated or is part of the zone itself is said beside its data, in
  place of a column of dashes.

- The record editor says an address is not one as the field is left, in the
  words the server would use, and holds back *Add record* until it is. An
  IPv6 address typed for an A record, or IPv4 for AAAA, is pointed at the
  other type. The note on the `TYPE65534` form of RFC 3597 appears only for a
  type the list does not know.

#### API

- Why a member was not reached is said in a few words, such as
  `not reached: connection refused`, rather than as the whole error chain
  with the URL and the dial in it.

- A problem's `detail` is the sentence about the request and nothing else. It
  used to begin with the name of the kind of error, as in
  `store: not found: no commit with the identifier …` or `invalid record data:
  bad A A: "1.2.3"`, which now reads `"1.2.3" is not an IPv4 address`.

- A record type that is not one is refused with the type it was probably
  meant to be: `"AAA" is not a record type; did you mean AAAA?`.

- A commit that adds, changes, enables, disables, detaches or deletes a record
  says which record and what happened to it, as in
  `change www A 192.0.2.10 → 192.0.2.11`. It used to say `update record` or
  `delete record`, or nothing at all for a record added, so a history listed
  without its changes could not tell one edit from the next.

- A record's write answers with `removed` beside `generated`: what the
  server took away by itself because of it, such as the PTR of an address
  that was changed or disabled. Deleting a record answers `200` with the
  record as it was and what went with it, where it answered `204` with
  nothing.

#### CLI

- An error from the server is that sentence alone. `weg` used to put the
  problem's title in front of it, which mostly said the same thing twice, as
  in `the cluster has no leader: no member is leading the cluster`.

- A command line `weg` cannot use is answered in one line, with the command
  or flag that was probably meant (`weg zoen list` asks whether you meant
  `weg zone`, `--serach` whether you meant `--search`) and the `--help` to read
  next. It used to print the whole usage text after the error, which pushed
  the line that mattered off the screen.

- A value a flag does not take, and a zone, token or key that is not there,
  are answered the same way: `weg zone show exmaple.com` asks whether you
  meant `example.com.`. A reverse conflict policy `weg settings set` does not
  know is now a usage error with exit status 2, like any other flag given a
  value it does not take.

### Fixed

#### Cluster

- `weg health` on a member that had been taken out of its cluster said it had
  stopped over a change it could not apply. `/healthz` cannot tell the two
  apart, so it now says only that the member no longer takes part and refuses
  writes, and `weg cluster status` says why.

- `weg cluster remove` on a witness said it went on answering queries with
  what it held. A witness answers none, and now it says so.

- A server joining a cluster could count itself in before it held the writes
  made just before it asked, when the log reached it in more than one piece.
  It now waits until it holds what the leader held when it let it in.

#### CLI

- When no server answered, the message left out the address it had tried
  whenever that address came from `$WEG_SERVER` or the configuration file, and
  always told you to check `--server`. It now names the address, says in a few
  words why the connection failed (refused, no such host, no answer in time)
  instead of quoting the whole error chain, and points at the setting the
  address came from.

- `weg zone rollback` said `1 record changes`, and `weg serve` and `weg
  health` said `1 zones`. They count in the singular when there is one.

#### Web interface

- The Check tab offered *Fill them in* for any reverse finding, including an
  address that another name already answers for, where there is nothing to
  fill in. It now offers it only when entries are missing. After *Make this the
  answer* the notice no longer says that missing entries were written.

- A session without the admin scope opened Tokens or Keys to three messages
  at once: that it may not manage them, that the list could not be read, and
  that there were none yet. It now gets the first, which says the list needs
  the admin scope too, and nothing else.

- On a server that had answered nothing yet, the overview claimed 100.00% of
  queries under 1 ms and drew seven empty latency rows. It now says nothing
  has been answered.

- Opening a zone this server does not hold ended the sentence on two dots and
  offered *Try again*, which could only ask for the same name. It now names
  the zone it most likely meant when one is a slip or two away, a swapped
  pair of letters counting as one slip, and leads to the list of zones.

- A session that may only read lost the buttons it could not use, on the zone
  list, a zone's records, its check and the history, and a zone's settings
  were greyed out without a word. Each of those places now says *Read only*.

- A dialog had no name a screen reader could announce. Each is now named by
  its title.

- On Settings, the *Ctrl K* hint sat beside the title. It is at the right
  edge, where every other page has it.

- When a session ends, and the exact time behind every "5 min ago", came in
  the browser's own format, where 10/8/2026 is one day to some readers and
  another to the rest. They are written year first, as 2026-10-08 05:23:25.

- An address with no page behind it said so on a bare screen, with no way on
  but back to the overview. The page now keeps the rail.

- The queries-per-second curves on the overview and the query stream drew the
  time before the page was open as a flat line at zero, a quiet minute nobody
  had measured. They start where measuring did.

- With a filter set, an empty query stream said nothing was being asked and
  suggested a `dig` without a port. It now says nothing has matched the filter
  yet and offers to clear it, and without one it names this server and says
  when `-p` is needed. The column headed *Tr* is headed *Proto*.

#### Observation

- A deleted zone stayed in the secondaries' standing, in `weg secondary
  status` and on the Secondaries page, until the next scheduled question,
  which can be an hour later. It now leaves the list when it leaves the server.

#### History

- Handing an address's reverse entry to another name (*Make this the answer*,
  `weg record canonical`) and filling in a forward zone's missing reverse
  entries were recorded as the server's own doing, so *What people did* and
  `--source api` left them out. They are now recorded as the change of whoever
  asked for them, with their comment. Entries that follow a change to an
  address record are still the server's.

- A change made with `weg` was recorded as made over the API, and so was a
  zonefile import, which left `weg history list --source cli` and `--source
  import` with nothing to find. `weg` now names itself in its User-Agent, and
  an import is recorded as one whichever client sent the file.

## [0.5.0] - 2026-10-06

### Added

#### Cluster

- The configuration file takes a `cluster` section: the address to listen on
  for other members, the address they reach this node at, the cluster's shared
  secret, and optionally the identifier this node is a member by. A node with
  one opens its cluster port and is otherwise an ordinary server until it is a
  member. `weg config show` says that a secret is set and how long it is, never
  what it is.

- `weg serve --join <address> --role voter|nonvoter` makes a new node a member
  by asking the one at that cluster port. The node starts answering queries only
  once the cluster's data has reached it, and mints no administrator token or
  cookie secret of its own. A node whose database already holds anything is
  refused and told what it holds. Once a node is a member the flag is ignored,
  so a unit file can keep it.

- `weg cluster init` starts a cluster with the server it is run against as the
  first member, bringing everything it holds: zones, tokens, keys and settings.
  It needs the admin scope, is done once, and is refused on a server without a
  cluster section. The API offers the same as `POST /cluster/init`.

- `weg cluster status` lists the members with the role each holds, which one
  leads, and how far each has got through the log. The server asked asks every
  other member as it answers, and one that does not answer within a couple of
  seconds is listed as not reached, with the reason. A member that has left the
  cluster over a change it could not apply says where it stopped and why. The
  API offers the same as `GET /cluster`, which answers 404 on a server without
  a cluster section.

- A write can be sent to any member. One that is not leading hands it to the
  leader over the cluster port and answers with what the leader answered, so a
  client never needs to know which member leads. Reads are answered by the
  member asked, and can trail the leader by a moment. Logging in to the web
  interface stays on the member it was made on. While no member leads, a write
  is refused with 503 and every member goes on answering queries.

- `weg cluster leave` takes the server it is run against out of its cluster,
  and `weg cluster remove <id>` takes out another member: one that is off, or
  has stopped over a change it could not apply. Both need the admin scope, ask
  first unless given `--yes`, and can be sent to any member. The cluster's
  only voter cannot be removed. The API offers the same as
  `DELETE /cluster/members/{memberId}`.

- A member that has been taken out goes on answering queries with what it
  held and refuses writes with 503. `weg cluster status` on it says so, and
  how to join it again or run it on its own.

- A cluster takes witnesses: voters that keep the log and answer no queries,
  for two servers that want a third vote without a third copy of the data. The
  witness is a program of its own,
  [wegwitness](https://github.com/wegweiserzone/wegwitness). It is known by an
  identifier beginning `witness-`, which a server holding data refuses for
  itself. Witnesses are kept fewer than half of the voters, on joining and on
  removal. While one leads, for the moment it takes to hand leadership to a
  server, a write is refused with 503. `weg cluster status` and the Cluster
  page name a witness as one.

#### Web interface

- A Cluster page lists the members with the role each holds, which one leads,
  and how far each has got, the same way `weg cluster status` does. A server in
  no cluster yet offers to start one, and then shows the line another server
  joins it with. A server without a cluster section says what that section
  needs.

- A member that has left its cluster says so in the rail, on every page, where
  the version is otherwise shown.

- The Cluster page takes a member out from its row, and a server leaves from
  its own. A voter's removal comes with a warning about the majority. A server
  that has been taken out says so, and how to join it again or run it on its
  own.

#### Observation

- `weg_cluster_behind` is 1 while this member has left its cluster, over a
  change it could not apply or by being taken out. It refuses writes then,
  answers queries with what it held, and stays so until it is joined again or
  run on its own.

- `/healthz` on a cluster member carries `current`, which is false in that same
  state, and `weg health` says so. The status stays `serving`, because the
  member still answers: taking it out of rotation is the operator's decision.

### Changed

#### Licence

- The licence is named the same way everywhere: the GNU AGPL, version 3 or any later
  version (`AGPL-3.0-or-later`). The web interface's package metadata said version 3 only,
  which disagreed with the API document and the container image. D45 says why "or later".

### Fixed

#### DNS

- Two changes to different zones made at the same moment no longer leave the
  server answering one of them as it was before. Each used to install its own
  copy of what the query path answers from, and the one installed second
  carried the other zone as it stood before either change. That zone stayed
  stale until it was next edited or the server restarted.

#### Observation

- The help text of `weg_dns_under_load` described the gauge by a signal the
  server no longer uses, the datagram readers no longer idling. It now says
  what the value follows: the kernel discarding queries on the server's sockets
  because nobody got to them in time.

## [0.4.0] - 2026-09-09

### Added

#### DNS

- A query carrying a DNS cookie is answered with one (RFC 7873, RFC 9018). The
  client opens the exchange, and what comes back is bound to the address that
  asked, so it is worth nothing from anywhere else. A cookie is kept until it
  is half an hour old and then quietly replaced, and one issued before the
  secret last changed is still taken. Nothing is refused for want of a cookie:
  that comes with the switch D35 describes, and this is the half that
  identifies a client.

- A client with nothing to ask can fetch a cookie anyway. A query with an
  empty question section and a cookie option is answered with an empty answer
  and a cookie in it (RFC 7873 §5.4). Every other message without exactly one
  question is still malformed.

- While the server cannot keep up, a query carrying no valid cookie is refused
  instead of answered. A client that brought a cookie gets BADCOOKIE with a
  fresh one in it, so coming back once is the whole cost; one that implements
  no cookies at all gets REFUSED, because there is nothing to hand it. A query
  over TCP is never refused this way, and neither is anything at all while the
  server is keeping up.

- The secret those cookies are computed under is minted on first start, stored
  with the other server settings, and rolled over every hour. Nothing about
  that is visible to a client: the secret a cookie was issued under is checked
  against for an hour after it is replaced, by which time the cookie itself has
  expired anyway.

#### Observation

- `weg_dns_under_load` is 1 while the server cannot keep up: while the kernel
  is discarding queries on its sockets because nobody got to them in time. The
  threshold is the machine's own capacity rather than a rate anybody
  configured, and it is the condition a cookieless query is refused under.

- `weg_dns_cookie_refusals_total` counts what those refusals turned away:
  `badcookie` for a client that can come back with the cookie it was handed,
  `cookieless` for one that implements none and cannot.

## [0.3.0] - 2026-09-04

### Added

#### API

- `GET /commits` takes `source`, so the history can be read for what people did
  without the reverse entries the server then kept in step with it. The causes
  are `api`, `cli`, `import` and `system`, and `system` is the server's own
  doing.

- `GET /secondary-status` says where each secondary stands: one entry per zone
  per address on the notify list, with the serial that secondary last reported,
  how many commits behind it is, and when it was last asked. A pair nothing has
  come back for yet reads `unasked` rather than passing for up to date.

#### Web interface

- The history opens on what people did. One change to an address record writes
  the reverse entry too, in a zone nobody named, and those commits were listed
  as peers of the change that caused them. Everything brings them back, marked
  as having followed and set below the change they came from.

- A Secondaries section, listing every zone on every address the notify list
  names, with the state each one is in, the serial it last reported and when it
  was last asked. Being in step is the only quiet state; a zone nothing has come
  back for reads Unasked, and hovering any state says what it means. Nothing
  here is red: a zone that has not arrived yet is something to look at rather
  than a failure of this server.

#### CLI

- `weg history list --source` narrows the history to what caused a change.
  `--source cli --source api` is what people did; `--source system` is what the
  server wrote by itself, which on a zone with reverse automation is most of the
  entries.

- `weg secondary status` says what each secondary holds: one line per zone per
  address on the notify list, with its serial, how many commits behind that
  leaves it, and when it was last asked. A zone nothing has come back for yet
  reads `unasked` rather than passing for up to date, and a dash rather than a
  zero says the same thing in the columns beside it.

#### Observation

- Whether a secondary is in step is asked rather than assumed. Once a zone has been notified,
  and at least hourly whether anything changed or not, the server asks every secondary in the
  notify list what serial it holds. `weg_secondary_serial_lag` is how many commits the
  furthest behind of that secondary's zones has yet to see, `weg_secondary_zones_behind` how
  many of them are behind at all, and `weg_secondary_probes_total` counts what the questions
  found. Nothing is reported while a notification is still outstanding: a secondary that has
  just been told and has not fetched yet is in flight, not behind.
- `weg_secondary_zones_unanswered` is how many zones a secondary said nothing useful about.
  One that has gone quiet reports nothing behind, because nothing about it is known, and
  without this that is indistinguishable from one that is up to date.

### Changed

#### Web interface

- Writing the configuration a secondary needs has moved from Settings to
  Secondaries, where the CLI has always kept it as `weg secondary config`. It is
  a tool rather than a setting, so it opens as a dialog from that page's bar
  instead of sitting on the settings screen.
- Settings is the three server-wide settings and nothing else, in a centred
  column, each in a panel of its own and grouped under what it belongs to: the
  reverse entries, and the zone transfer.

### Fixed

- The Knot configuration `weg secondary config knot` writes now accepts a
  notification that carries the transfer key. Knot matches an access rule naming
  a key only against a signed request and one naming none only against an
  unsigned one, and only the second was written, so a secondary set up from a
  key transferred the zone and then dropped every notification: correct data,
  a refresh interval late, and nothing anywhere saying so. Both rules are
  written now. A configuration for an arrangement without a key is unchanged.

- A filter in the interface that takes several values now sends them. A query
  parameter given a list was joined with commas into a single value, which the
  server reads as one name that matches nothing, so such a filter came back
  empty rather than wrong. Only single-valued filters existed until now, which
  is why nothing had shown it.

- A change and the reverse entries it causes are recorded at one time rather
  than at several a fraction of a millisecond apart. One command was accepted at
  one moment, and the clock was being read once per zone, which gave the history
  an order between those commits that nothing meant by it.

- A rollback no longer fails on a zone whose reverse entries live in an RFC 2317
  delegation. Putting one back means rebuilding a chain two links long, the
  entry in the classless child and the delegation the parent carries, and the
  rows were being written in an order the provenance link does not allow, so
  the change was refused with an error naming nothing an operator could act on.
  Any change rebuilding such a chain could hit it, not only a rollback; the
  order only happened to come out right for the shape an ordinary edit makes.

- `weg config show` reports `dns.maxTransfers`, and names `WEG_MAX_TRANSFERS` among the
  environment variables it lists. The setting has been read from the file, the environment
  and the flag since it existed; the one command whose job is to say what a server would
  start with and where each value came from was the only place it did not appear.

- The published container image carries its health check into Podman, not only into Docker.
  A `HEALTHCHECK` has no field in the OCI image configuration, so it travels as an extension
  that Docker reads and Podman does not, and the image was being pushed with OCI media
  types: `podman run` gave a container with no health state at all while `docker run` gave
  one with it. It is pushed in Docker's manifest format now, and a release that pushed the
  other format would fail rather than ship it, which the previous check could not see
  because it asked Docker.

## [0.2.0] - 2026-08-29

### Added

#### Zone transfer

- Outbound AXFR, served from the snapshot rather than the store: no lock, no journal, and a
  transfer that started at one serial sends exactly that zone however much is committed
  while it runs. It opens and closes with the SOA (RFC 5936 §2.2) and packs each message to
  what the message allows.
- IXFR, walked from the journal between the serial a client names and the one this server
  holds. D2's one step per commit makes that chain either contiguous or absent, and the
  moment it is absent the answer is a full transfer instead (RFC 1995 §2). A client already
  at or past the current serial is answered with a single SOA.
- Who may ask is a list that starts empty and has no wildcard: addresses and CIDR prefixes,
  and after TSIG below, key names. A server nobody has configured for transfers refuses
  every one. A disabled zone is not in the snapshot and is refused like any other name this
  server does not hold.
- A transfer leaves the connection loop that writes one response per query read, because it
  is one question and many answers.
- How many transfers may run at once is bounded on its own, at eight by default and settable
  as `maxTransfers`. A transfer is bounded by the size of a zone rather than of a question,
  so without a bound of their own a handful of slow clients take every connection and the
  server stops answering queries. One arriving when they are all in use is told to come back
  rather than refused, which is what a secondary retries after.

#### NOTIFY

- Who is told is a list of addresses, empty by default, held beside the transfer list. It is
  not derived from the NS RRset, because turning a name into an address is resolution and
  D17 rules that out, and not from the transfer list either, because nothing can be sent to
  a prefix.
- A notification goes out once the snapshot is published rather than when the commit lands
  (RFC 1996 §4.2), and carries the new start of authority as the hint §3.7 provides for.
  UDP, sixty seconds apart, five retransmissions, as the note under §3.6 recommends.
- One outstanding notification per zone. A publish arriving while an earlier one is still
  being retried replaces it, so a zonefile import of hundreds of commits produces one
  notification rather than hundreds.
- A notification nobody answered is not a failed write. The commit stands, the zone is being
  answered from, and the secondary falls back to the refresh timer it used before any of
  this existed.
- An inbound NOTIFY is still answered NOTIMP. Nothing transfers into this server, so
  receiving one would be a claim it cannot honour.

#### TSIG

- A key is a name, an algorithm and a secret, in a table of its own (migration
  `0002_tsig_keys`). hmac-sha256 by default, with hmac-sha384 and hmac-sha512 offered.
  hmac-sha1 and HMAC-MD5 are deliberately absent, which D28 argues against the
  MUST-implement of RFC 8945 §6.
- The secret is stored so it can be read back, because verifying a MAC needs the material
  and not a hash of it. It is the one thing in this database that survives being read, it
  never appears in a listing, and reading it is a request of its own.
- A key in the transfer list is matched by a request carrying a signature that verifies,
  from any address at all. Every message of a transfer is signed rather than spending the
  ninety-nine unsigned envelopes RFC 8945 §5.3.1 permits.
- A signed query is answered signed (RFC 8945 §5.3). BIND signs the SOA refresh it sends
  before asking for a zone and discards an unsigned answer to it, so without this a
  secondary configured with a key never reached the transfer at all.
- A refusal says which of the three failures it is. BADKEY and BADSIG go back unsigned;
  BADTIME goes back signed and carries this server's clock, because a clock difference is
  the one a client can diagnose from the answer it gets.
- Revoking a key clears its secret and frees the name, so rotating a key a secondary already
  has configured does not mean renaming it there.
- Keys are published to the query path the way the transfer list is, so a new one works
  without a restart and an unsigned query still costs a nil check.
- A notification to a secondary that names a key is signed on the way out.

#### API

- `/tsig-keys` and `/tsig-keys/{keyId}` create, list and withdraw a key, and
  `/tsig-keys/{keyId}/secret` reads one back.
- Settings gained `transferAllow` and `notifyTargets`. By D11 that is where they belong: in
  the database and reachable from every client, rather than in a file only whoever can log
  in to the machine can edit.
- `GET /zones/{zoneId}/check` says what is wrong with a zone as it stands, as a list rather
  than as a refusal. It applies the rules the write path enforces to what is already stored,
  which is how it reaches data the write path never saw: written before a rule existed, or
  put there by a hand on the database file. Each finding says whether the write path would
  refuse it or merely thinks it is a mistake, because a zone missing a glue record is not in
  the same condition as one holding a record nothing can answer. A name server this zone
  points at and has no address for is the first of the second kind: correct DNS, and a
  resolver sent to it is told the name does not exist (RFC 1912 §2.8).
- `GET /zones/{zoneId}` carries that same diagnosis, sentence included, so a client shows it
  without deriving it. Both clients used to work it out themselves, from one request per
  name server, and the two implementations were kept in step by hand.
- `GET /zones/{zoneId}/check?reverse=true` adds what reverse automation would generate for a
  zone and has not, and the addresses two names are claiming at once. Separate from the rest
  of the check because working it out plans the write that would fix it, which holds the
  zone while it runs. A conflict is worked out from the records every time rather than
  stored, so it stops being reported the moment it stops being true.
- `POST /records/{recordId}/canonical` hands the reverse entry for an address to the record
  it names, taking it from whatever generated one holds it. Several names on one address is
  ordinary and only one of them can be the reverse answer; this is how somebody says which.
  An entry written by hand is left alone, because detaching one is how a person says to
  leave it alone. A finding that names a record says which, so a client can offer it as one
  action.
- `POST /zones/{zoneId}/reconcile` writes those entries. A reverse zone created for a network
  already in use has no change to react to and so starts empty, however many addresses are
  already named in it; this is what fills it, in one commit. It only adds.
- `GET /secondary-config` writes the configuration the other end of a transfer needs, for
  BIND or for Knot: every zone this server holds, the reverse ones among them, and the
  transfer key with its secret and its algorithm spelled the way those programs spell it.
  The address this server is reached on is given rather than worked out, because a server
  does not know which of its addresses the world uses and a hidden primary is named by no
  record to ask. The output is deterministic, so regenerating it under configuration
  management produces no diff when nothing has changed. Beside it comes what will stop the
  arrangement working: a transfer list nobody is on, a key that was created and never
  granted anything, a secondary the notifications do not reach. It needs the `admin` scope,
  because it carries a secret.

#### CLI

- `weg tsig create|list|show|revoke`.
- `weg settings set --transfer-allow` and `--notify`, the second taking an optional
  `key:<name>` after an address.
- `weg zone reconcile` fills in the reverse entries a zone was missing, and
  `weg zone check --reverse` says what it would do without doing it.
- `weg record canonical` makes a record the name its address reverses to.
- Every command that takes a zone takes a network for it as well, so a zone created with
  `weg zone create 10.0.0.0/24` is reachable the same way afterwards. A bare address is
  refused with the network it probably meant, rather than looked up as a domain name and
  reported missing.
- `weg zone check` lists what is wrong with a zone as it stands, one block per finding,
  each headed by whether the server would have refused it. It exits zero either way: the
  findings are the answer rather than a failure of the command. `--output json` carries the
  list and the counts a script would otherwise tally itself.
- `weg secondary config bind|knot` writes the configuration for the second nameserver, so
  that setting one up stops being a matter of copying a block out of the documentation and
  filling in the addresses, the key and the algorithm by hand. `--primary` is required, and
  a refusal offers the host the API was reached at where that is an address a secondary
  could use. With `--output text` the file goes to standard output unchanged and what will
  stop the arrangement working goes to standard error, so redirecting it leaves a file with
  nothing in it to delete again.

#### Web interface

- A Check tab on a zone, listing what is wrong with it as it stands, told apart by whether
  the server would have refused it. The reverse entries a zone is missing are asked for
  rather than assumed, and can be written from the same screen; where two names claim one
  address, the answer can be handed to the other one there too.
- The settings screen writes the configuration the second nameserver needs, beneath the two
  lists it is the other half of. Pick BIND or Knot, give the address a secondary reaches
  this server at, and the file comes back with a copy button. Naming the secondary as well
  is what lets those two lists be checked against it: a key that grants nothing, an address
  on neither list, and each of them a file that is perfectly formed and does not work.
- A screen for the transfer keys, beside the settings that name them.

#### Observation

- `weg_dns_notifications_total`, labelled by outcome: one per datagram written,
  retransmissions included, and one per secondary answered or abandoned.

### Changed

- The write path is split in two. `Plan` resolves a command against the zone as it stands,
  mints every identifier and timestamp, and writes nothing that survives; `ApplyBatch`
  carries the plan out and makes no decisions. Applying one batch twice changes things once.
  Zone creation, update, deletion, rollback and reconciliation all plan first. This is the
  shape D24 asks for, and the batch is what a cluster would replicate.
- A batch that arrives from a replicated log records the position it arrived from, in the
  same transaction that carries it out (migration `0003_applied_index`). A node replays its
  log after a restart, and this is what lets it tell the entries it has already applied from
  the ones it has not, without asking the journal. Nothing writes an index yet: on a single
  node no batch travels, and the table stays empty.
- The decisions and the architecture decision records are now one numbered series in
  `docs/decisions/`. `docs/adr/` and `docs/decisions.md` are gone and links into them break:
  the twelve ADRs are D18 to D28, and ADR 0007 merged into D17, which was a summary of it.

### Fixed

- Creating a reverse zone for a network already in use left it empty, and switching reverse
  automation on for a zone that already had records generated nothing. Reverse automation
  reacts to changes, and in both cases there is no change to react to; each now writes what
  it implies, as a commit of its own. Switching automation off still takes nothing away.
- Delegating a name that already had records beneath it was accepted, and left those records
  in the zone with nothing ever answering them. A write is now checked against the names a
  new delegation puts out of reach as well as against the names it touches, so the rule holds
  whichever order the two records are written in.
- A rollback read its range of commits in the order they were recorded, and an identifier is
  random below the millisecond, so two commits inside one millisecond had no order at all.
  The range follows the serials now.
- A request refused for want of the `admin` scope said that managing tokens needed it,
  whatever had been attempted, so a refusal while listing transfer keys pointed at the wrong
  page. It names what it refused.

## [0.1.0] - 2026-08-22

### Added

#### DNS

- Authoritative UDP and TCP listeners. `SO_REUSEPORT` datagram sockets, one per processor,
  answered in the reading goroutine; connections read with an idle timeout and answered in
  order. Shutdown drains queries in flight. Measured against the wire library's own server
  over loopback: 1874 ns per query against 4751, four allocations against twenty-one.
- Query resolution as a pure function of a snapshot and a question: the canonical name
  search of RFC 1034 §4.3.2, referral before local data below a delegation, NODATA for an
  empty non-terminal, wildcards only where no closer name exists (RFC 4592), and the SOA at
  the negative-caching TTL of RFC 2308. `ANY` returns one RRset (RFC 8482), CNAME chains cap
  at eight, and NS, MX and SRV targets bring their addresses.
- Message layer with EDNS0 (RFC 6891), truncation, extended DNS errors (RFC 8914) and QNAME
  case echoed as asked (0x20). Malformed queries are answered in a fixed order of checks;
  only an unreadable header or a message that is already a response is dropped. Fuzzed from
  the first commit.
- Immutable snapshot published by atomic pointer swap, so a zone change never blocks a
  query. Empty non-terminals, delegations and wildcards are resolved at build time.
  `dns.Rebuild` builds one from a store, which is both startup and crash recovery.
- Connections bounded at 150, settable with `--max-tcp-clients`.

#### Zones and records

- Zone model in `internal/zone`: names, record types, classes, TTLs, canonical record data,
  RFC 1982 serial arithmetic and SOA parameters. Fuzzed from the first commit.
- Address-to-reverse-name mapping, including IPv6 nibble form (RFC 3596 §2.5) and RFC 2317
  classless delegation.
- Validation of zone and record aggregates, including RFC 2181 RRset semantics and one
  delegation rule (RFC 1034 §4.2.1) shared by the whole-zone check and the write path.
- Automatic reverse management: an address record generates the matching PTR in the
  responsible reverse zone and the entry follows the record it came from. RFC 2317
  parent-side CNAMEs are generated where this server holds both sides. Conflicts (D3) and
  missing reverse zones (D6) are returned as structured data, not logged. A generated record
  can be detached and taken over (D4). A reverse zone created for a network already in use
  is filled by reconciling it.

#### Storage and history

- ULID identifiers in `internal/id`; journal commit and event types in `internal/journal`.
- `Store` interface in `internal/store` with a SQLite implementation: embedded forward-only
  migrations, split read and write connection pools, connection settings verified at
  startup, cursor paging, longest-prefix reverse zone lookup, and `IterZones` for a snapshot
  rebuild. `internal/store/storetest` is the conformance suite every backend has to pass.
- Write path in `internal/apply`: commands become record changes, record changes become
  journal events, and the serial advances by one, in a single transaction. Zone creation,
  update and deletion take the same path, so no write bypasses the journal. A commit
  outlives the zone it describes.
- Rollback to an earlier serial, written forward as a new commit rather than rewound: a
  secondary that has seen a higher serial would refuse a jump back (RFC 1982).

#### Zonefiles

- RFC 1035 §5 reader: `$ORIGIN`, `$TTL`, parenthesised records, comments, `@`, relative
  names, omitted owners, classes and TTLs. `$INCLUDE` is refused, and the number of records
  a file may become is bounded.
- Writer: absolute names, explicit TTL and class, canonical order of RFC 4034 §6.1.
  Exporting the same zone twice produces the same bytes, and `named-checkzone` reads it.
- Whole-zone import. The incoming SOA serial is the serial the zone starts at (D2). Records
  a delegation would make unanswerable are skipped and reported rather than failing the file.

#### API

- OpenAPI specification in `internal/api/openapi.yaml` as the single source of truth, with
  models, server interface and client generated from it. CI fails if the generated code
  drifts.
- Zones and records: create, list, read, update, delete. A write is answering on the wire
  before the response reaches the client. RRset replacement sends the intended contents and
  the server computes the difference; several sets in one request become one commit.
- History: commits listed newest first, filtered by zone, kind, actor or time, each carrying
  the records it removed and added. The history of a deleted zone survives under the name it
  had. Rollback exposed as an endpoint.
- Failures are RFC 9457 problem documents.
- Bearer tokens with `read`, `write` and `admin` scopes, rate-limited per source address on
  failure. The first start mints an administrator token and prints it once. Managing tokens
  needs `admin`, and revoking the last administering token is refused.
- Browser sessions: a token exchanged once for an `httpOnly` cookie, with a CSRF header on
  state-changing requests (D5). Refused over plain HTTP from another machine.
- Zonefile import and export over HTTP, with a body limit of their own.
- Zone lookup by exact name, because `search` also matches `notexample.com`.
- `GET` and `PATCH /settings` for what the server does when nobody has said otherwise. The
  reverse conflict policy of D3 lives there: it was a constant no client could reach, and is
  now read inside the write transaction, so a change takes effect without a restart. A
  conflict also carries the policy that decided it.
- `GET /api/v1/metrics`; `/healthz` is the only endpoint needing no credential.
- `GET /api/v1/queries/stream` as Server-Sent Events, with a `status` message before
  anything happens and again whenever sampling or drops change. Exempt from the request
  timeout.

#### Observation

- Every exchange is offered to one observer hook: question, answer, size, transport, source
  and duration. 63 ns with something watching, 2 ns without, no allocations.
- Prometheus metrics in `internal/metrics`: queries by transport, type and response code, a
  latency histogram bracketing the sub-millisecond target of D12, response sizes, drops,
  truncations, snapshot contents and build info, alongside the Go runtime and process
  collectors. QTYPEs with no assigned mnemonic are counted together. 87 ns per query, no
  allocations.
- Live query stream in `internal/stream`. A watcher subscribes with a filter (name and
  below, type, response code, client network) applied before anything is buffered. Under
  burst it samples and reports the ratio rather than dropping silently (D9); a watcher that
  falls behind loses its oldest events. 2 ns per query unwatched, 10 to 43 ns per watcher.

#### CLI

- `weg serve`, `weg health`, `weg version`, `weg config show`.
- `weg zone list|show|create|delete|update|enable|disable|import|export|rollback`.
  `--email` is turned into the RNAME of RFC 1035 §3.3.13 with the local part escaped.
  `--ns-address` writes the name server's address record while the zone is created.
  `--auto-reverse on|off|server` spells out the third state.
- `weg record list|add|delete|update|enable|disable|detach`, written the way a zonefile is:
  names relative to the zone unless dotted, `@` for the apex, record data as the rest of the
  line. Deleting by name and type alone is refused where several records share them.
  A `TXT` whose quotes the shell ate is quoted again.
- `weg history list|show`, `weg token list|create|revoke`, `weg query tail`.
- `weg settings show|set`, with completion for the four policies.
- `weg status`: what the server has been asked and how it answered, by response code and
  question type, with the share inside a millisecond. It reads the same metrics the web
  overview does, which is the only place that knows what has been *asked* rather than what
  is *there*.
- `--output text|json|yaml` on every command, colour off without a TTY, `NO_COLOR` honoured.
  `weg token create` puts the secret alone on stdout.
- Shell completion for bash, zsh and fish, with zone names, owner names and record types
  fetched from the API and a two-second bound.

#### Configuration

- `/etc/wegweiser/config.yaml`, movable with `--config` or `$WEG_CONFIG`, holding bootstrap
  settings only (D11). A flag beats an environment variable, which beats the file, which
  beats the default, and every value records which of the four it came from.
- A misspelt key is refused, naming the key. Tokens may not be set in the file.
- `--log-level` and the `log.level` setting.
- A client on the server's own machine reads the API address from the file.

#### Packaging

- systemd unit and container image, both unprivileged with `CAP_NET_BIND_SERVICE` alone. The
  unit scores 1.4 on `systemd-analyze security`; `make unit-check` runs the verifier.
- Image is `scratch` with one static binary, about 21 MB, uid 65532, carrying its own
  configuration file and using `weg health` as its health check.
- `make demo` brings a server up on unprivileged ports with a temporary database and sample
  zones; `make demo-stop` removes it.

#### Web interface

- SvelteKit 5, TypeScript and Tailwind v4, built statically and embedded with `embed.FS`,
  served at the root beside the API (D16). `api.ui: false` serves the API alone and says so.
  Costs the binary 436 kB, 2.1 per cent.
- Signal design system: one accent colour enforced by clearing Tailwind's palette, three
  self-hosted faces (149 kB, latin subset), tabular figures for addresses, TTLs and serials,
  dark first with light applied before the first paint. `/design` renders it as a reference.
- Typed API client generated from the spec, with no HTTP library under it. The
  `@ts-expect-error` directives in `client.types.test.ts` are the test.
- Zone list and zone settings, with automatic reverse as a three-state control.
- Record editor grouped by owner name, showing what a write caused: the PTR written, the one
  refused for a conflict (D3), and the reverse zone that would be needed (D6). A generated
  record is not edited in place; the dialog offers to detach it (D4).
- Per-type record data fields (SRV, TXT, CAA and the rest) with the assembled line shown
  underneath. An unknown type still gets one box.
- Server-side paging with the filters as query parameters. No total row count, by design.
- A zone can be created from a network: `192.168.0.0/16`, the classless form of RFC 2317,
  and `2001:db8::/32` as nibbles. A bare address is refused with the network it likely meant.
- Live query stream with source, name, type, response code and latency, over charts of
  queries per second and latency distribution, and what the stream is leaving out on screen.
- History with a diff per commit and revert to an earlier state.
- Token management, and a command palette on `Ctrl+K` with `g`-prefixed shortcuts and `/`
  to focus the current filter.
- Overview built from the server's own metrics: answers by response code, questions by type,
  latency against the D12 targets, recent changes and a query rate.
- A name server the zone points at with no address for it is called out, in both clients
  (RFC 1912 §2.8).
- Import and export a zonefile: export hands the file over as a download, import takes one
  and reports what it did, including the records a delegation left out and the reverse zones
  it would need. Both existed in the API and the CLI and in neither place here.
- A settings screen for the reverse conflict policy, describing each choice by what the
  server does rather than by what the value is called.
- 53 browser smoke tests driving a real `weg` through Firefox. A page that logs an error
  fails the test.

### Fixed

- CI built against the module's declared minimum rather than the newest patch release, so
  `govulncheck` reported the standard library of the oldest permitted Go. Every job now asks
  for the newest 1.26.x, and `go.mod` requires 1.26.5.
- The reverse conflict message described first-wins whatever the policy was, so under
  last-wins a write reported both what it had written and that it had written nothing.
- A configured DNS port of zero could fail to start. The kernel picks the datagram port
  without regard to the stream ports, so the number handed out could already be taken. Only
  an unchosen port is retried; an explicit one that is taken still fails.
- A token's "last used" is written. `TouchToken` existed with a conformance test and nothing
  called it, so every token read "never". Writes are batched into one transaction every
  thirty seconds rather than made per request.
- `CreateZone` takes only the start-of-authority fields the client has an opinion about.
  Requiring all of them meant sending five timers as zero and being refused for a refresh
  interval nobody had mentioned.
- TCP connections are bounded. Each costs a goroutine and buffers that grow to the largest
  message the client sent, over the transport a datagram client is told to use when an
  answer does not fit.
- Faults and lifecycle events go through `log/slog` with a level and a timestamp, in logfmt
  or JSON Lines depending on `--output`. Command results still go through the printer.
- One delegation rule for both the whole-zone check and an ordinary write. The same zone was
  legal or illegal depending on the order it was built in.
- Amplification is measured and held by a test rather than assumed behind four separate
  bounds. The worst case is 26.5× (D23).
- Looking a record up by owner name is an index seek rather than a zone scan. SQLite
  preferred the sort-order index because it alone satisfied `ORDER BY sort_key`. A
  single-record commit is now 243 µs and stays there at forty thousand records, against
  1.3 ms and climbing.
- A database that cannot be opened fails immediately, naming what to check, instead of
  retrying until the busy timeout expires.
- Reverse automation is on for an applier that was never told either way. As a plain `bool`
  its zero value switched the headline feature off; it is a `*bool` now, nil meaning on.

[Unreleased]: https://github.com/wegweiserzone/wegweiser/compare/v0.19.0...HEAD
[0.19.0]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.19.0
[0.18.1]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.18.1
[0.18.0]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.18.0
[0.17.0]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.17.0
[0.16.1]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.16.1
[0.16.0]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.16.0
[0.15.0]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.15.0
[0.14.0]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.14.0
[0.13.1]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.13.1
[0.13.0]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.13.0
[0.12.0]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.12.0
[0.11.0]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.11.0
[0.10.2]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.10.2
[0.10.1]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.10.1
[0.10.0]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.10.0
[0.9.0]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.9.0
[0.8.0]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.8.0
[0.7.0]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.7.0
[0.6.0]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.6.0
[0.5.0]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.5.0
[0.4.0]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.4.0
[0.3.0]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.3.0
[0.2.0]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.2.0
[0.1.0]: https://github.com/wegweiserzone/wegweiser/releases/tag/v0.1.0
