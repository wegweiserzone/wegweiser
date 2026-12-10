#!/usr/bin/env bash
#
# Upgrade a cluster of the last release to this tree, one member at a time, and
# check that nothing was lost on the way.
#
# Two things no unit test sees happen at every upgrade. The database schema
# moves forward, and there is no way back but a backup. And for as long as a
# rolling upgrade lasts, the cluster holds members of two releases, which have
# to replicate to each other and forward writes to whichever of them leads.
# This runs both in the order that keeps an older member from meeting a batch
# it cannot read (docs/decisions/d29-a-node-that-cannot-apply.md and
# d54-installed-from-packages.md): the followers first, the leader last.
#
# The last release is the newest tag before HEAD, so on a release tag it is
# the release before. WEG_UPGRADE_FROM names another. It is built from
# `git archive`, so the checkout is left alone, and it fills its cluster with
# its own scripts/demo.sh, so the data is what that release wrote.
#
# Needs git with the tags, go, make, curl and python3, and installs nothing.
# Everything lives in a temporary directory and is removed at the end.

set -euo pipefail

cd "$(dirname "$0")/.."

for tool in git go make curl python3; do
  command -v "$tool" >/dev/null || { echo "$tool is not installed; this script installs nothing." >&2; exit 2; }
done

FROM=${WEG_UPGRADE_FROM:-$(git describe --tags --abbrev=0 HEAD^)}
WORK=$(mktemp -d)
OLD=$WORK/old
# Ports of their own, so a demo already running is left alone.
export WEG_DEMO_DIR=$WORK/demo WEG_DEMO_DNS=127.0.0.1:5320 WEG_DEMO_API=127.0.0.1:8253 WEG_DEMO_NODES=3
API=${WEG_DEMO_API%:*}
PORT=${WEG_DEMO_API##*:}

say() { echo "upgrade-test: $*"; }

fail() {
  echo "upgrade-test: FAILED: $*" >&2
  local log
  for log in "$WEG_DEMO_DIR"/ns*/log; do
    [[ -f $log ]] || continue
    echo "--- the end of $log" >&2
    tail -15 "$log" >&2
  done
  exit 1
}

cleanup() {
  scripts/demo.sh stop >/dev/null 2>&1 || true
  rm -rf "$WORK"
}
trap cleanup EXIT

api_of() { echo "http://$API:$((PORT + 10 * ($1 - 1)))"; }

# weg runs binary $1 against member $2.
weg() {
  local bin=$1 n=$2
  shift 2
  "$bin" --server "$(api_of "$n")" "$@"
}

# json prints what the Python expression $1 makes of the JSON on standard
# input, which it sees as d. The parentheses let the expression span lines.
json() { python3 -c 'import json, sys; d = json.load(sys.stdin); print(eval("(" + sys.argv[1] + ")"))' "$1"; }

# settled waits until member $1 sees all three voters answer and every member
# at the furthest commit.
settled() {
  local st
  for _ in $(seq 60); do
    st=$(weg bin/weg "$1" cluster status --output json 2>/dev/null) || st=
    if [[ -n $st ]] && [[ $(json '
      (d.get("quorum") or {}).get("answered") == 3 and
      all(m.get("progress") and not m["progress"].get("behind") and not m["progress"]["removed"]
          and m["progress"]["applied"] == max(x["progress"]["applied"] for x in d["members"] if x.get("progress"))
          for m in d["members"])' <<<"$st" 2>/dev/null) == True ]]; then
      return 0
    fi
    sleep 0.5
  done
  echo "$st" >&2
  fail "the cluster did not settle, as ns$1 sees it"
}

# leader is the number of the member that leads, as member $1 sees it.
leader() {
  weg bin/weg "$1" cluster status --output json |
    json 'next(m["id"] for m in d["members"] if m["leader"])' | tr -dc '0-9'
}

# snapshot writes every zone, as member $2 exports it with binary $1, to $3.
# Serials move with every write and the records this script adds are its own,
# so neither is compared.
snapshot() {
  local bin=$1 n=$2 z
  for z in $(weg "$bin" "$n" zone list --output json | json '" ".join(z["name"] for z in d)'); do
    weg "$bin" "$n" zone export "$z"
  done | grep -v '; serial$' | grep -v 'upgrade-test-' >"$3"
}

# written adds a record through member $1 and waits for all three to hold it.
written() {
  local through=$1 name="upgrade-test-$2" m
  weg bin/weg "$through" record add example.com "$name" TXT "\"through ns$through\"" >/dev/null ||
    fail "a write through ns$through was refused"
  for m in 1 2 3; do
    for _ in $(seq 40); do
      [[ $(weg bin/weg "$m" record list example.com --name "$name.example.com." --output json 2>/dev/null |
        json 'len(d)' 2>/dev/null) == 1 ]] && continue 2
      sleep 0.25
    done
    fail "a write through ns$through did not reach ns$m"
  done
}

say "from $FROM to $(git describe --tags --always --dirty)"
mkdir -p "$OLD"
git archive "$FROM" | tar -x -C "$OLD"
(cd "$OLD" && VERSION=$FROM scripts/demo.sh start) >"$WORK/start.log" 2>&1 ||
  { cat "$WORK/start.log" >&2; fail "the cluster of $FROM did not start"; }
make --no-print-directory build >/dev/null

WEG_TOKEN=$(grep -oE 'weg_[A-Za-z0-9_-]+' "$WEG_DEMO_DIR/ns1/log" | head -1)
export WEG_TOKEN
settled 1

for n in 1 2 3; do
  snapshot "$OLD/bin/weg" "$n" "$WORK/before-ns$n"
done
cmp -s "$WORK/before-ns1" "$WORK/before-ns2" && cmp -s "$WORK/before-ns1" "$WORK/before-ns3" ||
  fail "the members of $FROM disagree before the upgrade"
say "$FROM holds $(grep -c . "$WORK/before-ns1") lines of zone data on every member"

lead=$(leader 1)
order=()
for n in 1 2 3; do
  ((n == lead)) || order+=("$n")
done
order+=("$lead")

for n in "${order[@]}"; do
  scripts/demo.sh stop-node "$n" >/dev/null
  scripts/demo.sh start-node "$n" >/dev/null || fail "ns$n did not start on this tree"
  settled "$n"
  # A write through the member just upgraded, and one through another, which
  # until the last step is one of the release before.
  other=$((n % 3 + 1))
  written "$n" "$n"
  written "$other" "$n-$other"
  say "ns$n upgraded; ns$(leader "$n") leads, and writes through ns$n and ns$other reach every member"
done

for n in 1 2 3; do
  snapshot bin/weg "$n" "$WORK/after-ns$n"
  diff -u "$WORK/before-ns1" "$WORK/after-ns$n" >&2 || fail "ns$n holds other zone data after the upgrade"
done
say "every member holds the zone data it held before"

# The way back. A release that moved the schema refuses the database and says
# what to do instead; one that did not simply starts.
scripts/demo.sh stop-node 3 >/dev/null
mkdir "$WORK/back"
cp "$WEG_DEMO_DIR"/ns3/weg.db* "$WORK/back/"
"$OLD/bin/weg" serve --db "$WORK/back/weg.db" --listen 127.0.0.1:5329 --api-listen 127.0.0.1:8299 \
  >"$WORK/back.log" 2>&1 &
back=$!
for _ in $(seq 100); do
  kill -0 "$back" 2>/dev/null || break
  grep -qE 'the API( and the web interface)? (is|are) on' "$WORK/back.log" && break
  sleep 0.1
done
if kill -0 "$back" 2>/dev/null; then
  kill "$back"
  wait "$back" || true
  say "$FROM starts on the upgraded database: the schema did not move"
else
  wait "$back" && fail "$FROM exited on the upgraded database without saying why: $(cat "$WORK/back.log")"
  grep -q 'restore a backup' "$WORK/back.log" ||
    fail "$FROM refused the upgraded database without naming the way back: $(cat "$WORK/back.log")"
  say "$FROM refuses the upgraded database and names the way back"
fi

say "ok"
