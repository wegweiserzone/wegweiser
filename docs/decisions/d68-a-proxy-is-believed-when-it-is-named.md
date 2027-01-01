# D68 — A proxy is believed when it is named

- Decided: 2026-12-31
- Amends: [D5](d05-tokens-and-sessions.md), [D55](d55-the-api-speaks-tls.md)

## Context

Behind Caddy, nginx or Traefik this server sees one client, the proxy. Failed sign-ins are limited
per source address (D5), so ten wrong tokens from anywhere close the sign-in to everybody, and the
list of failed sign-ins names the proxy. A proxy on the same host that speaks plain HTTP gets
session cookies without `Secure`, although the browser came over HTTPS. One on another host is sent
to HTTPS by the redirect of D55. The browser follows it to where it came from, and goes round in
circles.

The proxy knows what is missing and says it in `X-Forwarded-For` and `X-Forwarded-Proto`. Anybody
else can write those two headers as well.

## Decision

**The proxies are a list, and it starts empty.** It is the setting `proxies`, addresses or CIDR
prefixes, replicated like the resolvers of [D50](d50-the-client-a-resolver-asked-for.md). What a
request claims is judged by where its connection came from, the one thing about it the sender did
not write. From any other address the two headers are not believed.

**A request counts as the last address in `X-Forwarded-For` that is not a named proxy itself.**
Every proxy adds the address that connected to it at the end, so read from there each entry is
vouched for by the one behind it. What stands in front of the first one nobody named was written by
the client. An entry that is no address ends the walk, and the request counts as the last proxy
before it. The limit on failed sign-ins and their list in *Traffic* go by the result.

**What the proxy says in `X-Forwarded-Proto` decides about sessions.** `https` makes the cookies
`Secure`. `http` means that they would cross the network in the clear, so no session is opened (D5),
even when the proxy itself speaks HTTPS to this server. Where it says neither, the connection
decides as before. A proxy that sends one of the two headers can therefore be named without locking
out whoever could sign in until then.

**A named proxy may speak plain HTTP from another host.** D55 allowed that for nobody. It is
served as long as the proxy says that it was reached over `https`, and what it passes on then
crosses the last stretch in the clear, passwords and tokens included. For two containers on one
host that is reasonable, and between two hosts it is the operator's call. The settings page says
what it means.

**Where the redirect would go in circles there is an error instead.** A plain request that says
`X-Forwarded-Proto: https` has already been over HTTPS, and sending it there again changes nothing.
The answer is a 403 that names the address the server sees and the two ways out: name the proxy, or
have it speak HTTPS to this server. A named proxy that does not say how it was reached is told to.

**The interface shows what its own request came through, and the server remembers nothing.**
`GET /auth/session` answers with `via`: the address, whether it is named, and what it says. A
warning kept from earlier requests could be set off by anybody who sends a header. This one shows
each person their own way to the server, which is where the headers are missing.

## Consequences

Naming a network names every machine in it. Each can claim to be any address, and can send what D55
would have redirected. The list is for the proxy's own address.

With 127.0.0.1 named, any program on the host can write `X-Forwarded-For` itself and get past the
limit on failed sign-ins.

Of two proxies in a row both are named, and the inner one has to keep what the outer one wrote.
Caddy replaces it unless its own `trusted_proxies` says otherwise, and then everybody counts as the
outer proxy.

The browser sees the proxy's certificate. The member keeps its own
([D55](d55-the-api-speaks-tls.md)), for `weg` and for a proxy that speaks HTTPS to it.

The proxy has to pass `Host` on. The redirect and the address a sign-in returns to
([D51](d51-accounts-come-from-an-identity-provider.md)) are built from it.

A proxy that sets neither header cannot be told from a client, so nothing warns about it.

Not offered: `Forwarded` of RFC 7239, `X-Forwarded-Host`, the PROXY protocol, and taking a header
of the proxy's for a sign-in.

## Where this stands

Built. A named proxy that was reached over `http` and names no client opens no session either, on the
same machine included. Only a browser on this machine, named in `X-Forwarded-For`, may still use one.

Changing the list takes the `admin` scope, where the other settings take `write`. Somebody who
may only write could otherwise name their own address, claim a new one with every request, and guess
an administrator's token without running into the limit.
