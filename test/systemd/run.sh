#!/usr/bin/env bash
# Checks the Debian package under a real systemd. It installs the package and removes it:
# run it as root on a machine that can be thrown away, such as a runner of the CI.
#
#   sudo test/systemd/run.sh <package of bealerted> <package of ba-utils>
set -euo pipefail

PACKAGE=$(realpath "${1:?usage: run.sh <bealerted> <ba-utils>}")
UTILS=$(realpath "${2:?usage: run.sh <bealerted> <ba-utils>}")
# shellcheck source=test/lib.sh
. "$(dirname "$0")/../lib.sh"
logs() { journalctl -u bealerted --no-pager -n 100; }
trap 'kill "${RECEIVER:-}" 2>/dev/null || true; rm -rf "$WORK"' EXIT
if [ -e /usr/bin/bealerted ] || [ -e /etc/bealerted ]; then
	echo "bealerted is already installed: use a machine that can be thrown away" >&2
	exit 1
fi

step "Install"
apt-get install -y "$PACKAGE" "$UTILS"
id bealerted
if systemctl is-active --quiet bealerted; then fail "it starts without a configuration"; fi

step "Start"
SOCKET=/run/bealerted/bealerted.sock
configuration before >"$WORK/bealerted.yml"
install -m 0640 -g bealerted "$WORK/bealerted.yml" /etc/bealerted/bealerted.yml
ba-tool check --config /etc/bealerted/bealerted.yml
echo '# Changed' >>/etc/default/bealerted
receiver
systemctl enable --now bealerted
wait_for "healthy" healthy
silence
send A Muted
wait_for "notification" notified A
pid=$(systemctl show -p MainPID --value bealerted)
[ "$(ps -o user= -p "$pid")" = bealerted ] || fail "wrong user"
grep -q '^CapEff:	0000000000000000$' "/proc/$pid/status" || fail "it has capabilities"
curl -fsS --unix-socket "$SOCKET" http://localhost/-/healthy
[ "$(stat -c '%a %U:%G' "$SOCKET")" = "660 bealerted:bealerted" ] || fail "wrong permissions of the socket"
systemd-analyze security bealerted --no-pager | tail -1

step "Reload"
configuration after >"$WORK/bealerted.yml"
install -m 0640 -g bealerted "$WORK/bealerted.yml" /etc/bealerted/bealerted.yml
systemctl reload bealerted
wait_for "new configuration" reloaded after
[ "$(systemctl show -p MainPID --value bealerted)" = "$pid" ] || fail "it restarted"

step "Upgrade"
apt-get install -y --reinstall "$PACKAGE"
wait_for "healthy" healthy
[ "$(systemctl show -p MainPID --value bealerted)" != "$pid" ] || fail "the old version still runs"
grep -q '^# Changed$' /etc/default/bealerted || fail "the settings are lost"
wait_for "the silence remains" silenced
sleep 3
notifications 1

step "Remove"
apt-get remove -y ba-utils
healthy || fail "bealerted needs ba-utils"
apt-get remove -y bealerted
if systemctl is-active --quiet bealerted; then fail "it still runs"; fi
[ -e /var/lib/bealerted/data/silences.json ] || fail "the state is lost"
echo "ok: the package works"
