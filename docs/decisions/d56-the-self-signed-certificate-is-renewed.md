# D56 — The self-signed certificate lives 800 days and is renewed under its own key

- Decided: 2026-12-10
- Amends: [D55](d55-the-api-speaks-tls.md)

The certificate a member makes for itself is valid for 800 days. Once two thirds of that have
passed, the member signs it again under the same key and for the same names. One valid for
longer than 825 days, which is every one made under D55, is signed again at the next start.

D55 gave it ten years, on the reasoning that nothing renews it. That missed Apple. macOS and
iOS refuse a TLS server certificate valid for more than 825 days, even one the user has
chosen to trust. On macOS, `security verify-cert` with the certificate as its own anchor
rejects the ten-year one with `CSSMERR_TP_CERT_SUSPENDED` and accepts the same certificate at
800 days. Safari's exception for a single site still let the ten-year one through, so the
interface could be reached. Trusting it properly, in the keychain or through a profile on an
iPhone, could not be done at all.

**Why the same key.** `weg` pins the public key (D55), so a certificate signed again under the
key it already has is one no client notices. A new key would break every pin at every
renewal, and the self-signed certificate is the one a pin exists for. A browser told to accept
the certificate asks again, because its exception is for the certificate and not the key.
That happens about every eighteen months. Whoever wants no question at all gives the member a
certificate from a CA, through any of the three sources D55 names.

**Why two thirds.** It is the point at which ACME renews (D55), so one rule covers both. A
member that is stopped past that point renews at its next start, before it serves anything.

**Obligation.** The member checks at start and every hour while it runs, whether or not the
self-signed certificate is the one served, because it is what the member falls back to. The
names are the ones the certificate already has, so a host that has been renamed keeps its old
name in it, as it did under D55.
