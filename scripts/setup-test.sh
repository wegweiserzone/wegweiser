#!/bin/sh
# Answers what weg setup asks, on a machine with the package just installed and
# never started, and checks what D69 promises under a running systemd.
#
#   sudo scripts/setup-test.sh
#
# It leaves a running server with a zone behind, so it is for a machine that is
# thrown away. scripts/systemd-test.sh runs it for the deb, CI in a container
# of each rpm distribution.
set -eu

config=/etc/wegweiser/config.yaml
person=wegsetuptest

if [ -e /var/lib/private/wegweiser ]; then
	echo "setup-test: this machine has a database; this is for one that never started a server" >&2
	exit 2
fi

fail() {
	echo "FAIL: $*" >&2
	journalctl -u wegweiser --no-pager -n 30 >&2 || true
	exit 1
}

said=$(mktemp -d)
cleanup() {
	userdel -r "$person" >/dev/null 2>&1 || true
	rm -rf "$said"
}
trap cleanup EXIT
useradd -m "$person"

# What sudo would leave: whose session it is. Root's own login goes to a
# directory of its own.
export SUDO_USER="$person" XDG_CONFIG_HOME="$said/root"

# One answer per line, an empty one takes what is suggested.
setup() {
	printf '%s\n' "$@" | weg setup --output json >"$said/report" 2>"$said/questions" || {
		cat "$said/questions" >&2
		return 1
	}
}
sum() { sha256sum <"$config"; }
as_person() { runuser -u "$person" -- env -u XDG_CONFIG_HOME -u SUDO_USER HOME="/home/$person" "$@"; }

echo "--- weg setup leads from the package to an answering zone"
# Alone, on the address it suggests, for this machine, with a zone and its name
# server at the address it suggests.
before=$(sum)
setup "" "" "" example.com "" "" "" "" y || fail "weg setup ended with an error"
systemctl is-active --quiet wegweiser || fail "the service does not run"
systemctl is-enabled --quiet wegweiser || fail "the service does not start at boot"
token=$(sed -n 's/.*"token": *"\(weg_[^"]*\)".*/\1/p' "$said/report")
[ -n "$token" ] || fail "no token in the report"
[ "$(stat -c '%a %U' "$config")" = "600 root" ] || fail "$config is $(stat -c '%a %U' "$config")"
[ "$(sum)" = "$before" ] || [ -f "$config.old" ] || fail "no copy of the old file"
echo ok

echo "--- weg is signed in for whoever called sudo, and for root"
as_person weg zone list | grep -q example.com || fail "not for $person"
weg zone list | grep -q example.com || fail "not for root"
echo ok

echo "--- the token is not in the journal, nor anything in the unit"
if journalctl -u wegweiser --no-pager | grep -qF "$token"; then fail "the journal has the token"; fi
[ -z "$(systemctl show wegweiser --property Environment --value)" ] || fail "the unit kept an environment"
[ ! -e /run/systemd/system/wegweiser.service.d ] || fail "the drop-in is still there"
echo ok

echo "--- again, with nothing to change, it restarts nothing"
pid=$(systemctl show wegweiser --property MainPID --value)
setup "" "" "" "" "" || fail "weg setup ended with an error"
grep -q "Nothing to change" "$said/questions" || fail "it wanted to change something: $(cat "$said/questions")"
[ "$(systemctl show wegweiser --property MainPID --value)" = "$pid" ] || fail "the service was restarted"
echo ok

echo "--- a start that fails puts the old configuration back"
before=$(sum)
if setup "" "192.0.2.1:53" "" "" "" y 2>/dev/null; then fail "it started on an address this machine has not"; fi
[ "$(sum)" = "$before" ] || fail "the configuration is not the old one"
as_person weg zone list | grep -q example.com || fail "the server does not answer again"
echo ok
