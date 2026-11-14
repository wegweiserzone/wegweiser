#!/usr/bin/env bash
#
# Order a certificate from Pebble, Let's Encrypt's test CA, and check the API
# serves it (D55, docs/decisions/d55-the-api-speaks-tls.md).
#
# The unit tests run ACME against a fake CA; this is the one place a real
# implementation answers. A server of ours holds the zone interop.test., Pebble
# is pointed at its DNS port, and the dns-01 challenge goes through the
# server's own zone API, as it does in production.
#
# Needs podman, go, make, curl and openssl, and installs nothing. Pebble runs in
# a rootless container on the host network, so its 127.0.0.1 is ours. Nothing
# here touches a system directory.
#
# The server reaches Pebble's directory over TLS, and Pebble's certificate comes
# from its own minica root. The server gets that root through SSL_CERT_FILE,
# which Go reads for its system roots, so no setting of the server's own is
# needed. It applies to this one process.

set -euo pipefail

# Pinned: a newer Pebble may change what it checks.
IMAGE=${WEG_PEBBLE_IMAGE:-ghcr.io/letsencrypt/pebble:2.9.0}
DNS=${WEG_INTEROP_DNS:-127.0.0.1:5390}
API=${WEG_INTEROP_API:-127.0.0.1:8093}
NAME=ns.interop.test
CONTAINER=weg-acme-interop-pebble

for tool in podman go make curl openssl; do
  command -v "$tool" >/dev/null || { echo "$tool is not installed; this script installs nothing." >&2; exit 2; }
done

DIR=$(mktemp -d)
SERVER_PID=

cleanup() {
  [[ -n "$SERVER_PID" ]] && kill "$SERVER_PID" 2>/dev/null && wait "$SERVER_PID" 2>/dev/null || true
  podman rm -f "$CONTAINER" >/dev/null 2>&1 || true
  rm -rf "$DIR"
}
trap cleanup EXIT

taken() {
  (exec 3<>"/dev/tcp/${1%:*}/${1##*:}") 2>/dev/null && exec 3<&- && return 0
  return 1
}

for where in "$API" 127.0.0.1:14000 127.0.0.1:15000; do
  if taken "$where"; then
    echo "something is already listening on $where." >&2
    exit 1
  fi
done

fail() {
  echo "FAIL: $*" >&2
  echo "--- server log" >&2
  tail -20 "$DIR/log" >&2 || true
  echo "--- pebble log" >&2
  podman logs --tail 20 "$CONTAINER" >&2 || true
  exit 1
}

make --no-print-directory build

# --- Pebble ---------------------------------------------------------------
# VA_NOSLEEP drops its artificial pauses between validation steps.
podman rm -f "$CONTAINER" >/dev/null 2>&1 || true
podman run -d --name "$CONTAINER" --network host -e PEBBLE_VA_NOSLEEP=1 \
  "$IMAGE" -config /test/config/pebble-config.json -dnsserver "$DNS" >/dev/null
podman cp "$CONTAINER:/test/certs/pebble.minica.pem" "$DIR/minica.pem"

for _ in $(seq 100); do
  curl -sf --cacert "$DIR/minica.pem" https://localhost:14000/dir >/dev/null && break
  sleep 0.1
done
curl -sf --cacert "$DIR/minica.pem" https://localhost:14000/dir >/dev/null || fail "Pebble's directory does not answer"

# --- the server -----------------------------------------------------------
SSL_CERT_FILE="$DIR/minica.pem" ./bin/weg serve --listen "$DNS" --api-listen "$API" --db "$DIR/weg.db" >"$DIR/log" 2>&1 &
SERVER_PID=$!
for _ in $(seq 100); do
  grep -qE 'the API( and the web interface)? (is|are) on' "$DIR/log" && break
  kill -0 "$SERVER_PID" 2>/dev/null || fail "the server did not start"
  sleep 0.1
done

# Loopback over plain HTTP, so the CLI needs no pin (D55).
export WEG_SERVER="http://$API"
WEG_TOKEN=$(grep -oE 'weg_[A-Za-z0-9_-]+' "$DIR/log" | head -1)
export WEG_TOKEN
weg() { ./bin/weg "$@"; }

weg zone create interop.test >/dev/null
weg record add interop.test ns A 127.0.0.1 >/dev/null

# --- the order ------------------------------------------------------------
weg certificate acme "$NAME" --directory https://localhost:14000/dir

source=
for _ in $(seq 300); do
  source=$(weg certificate show --output json | grep -oE '"source": *"[a-z-]+"' | grep -oE '[a-z-]+"$' | tr -d '"' || true)
  [[ "$source" == acme ]] && break
  sleep 0.2
done
[[ "$source" == acme ]] || fail "the certificate source is '$source', not acme"

# The directory's TLS trust and the issuer are separate questions: this is the
# second. Pebble's issuing root changes on every start, so the name is what
# identifies it.
issuer=$(openssl s_client -connect "$API" -servername "$NAME" </dev/null 2>/dev/null |
  openssl x509 -noout -issuer)
case $issuer in
  *Pebble*) echo "ok: the API serves a certificate issued by ${issuer#issuer=}" ;;
  *) fail "the served issuer is '$issuer', not Pebble's" ;;
esac
