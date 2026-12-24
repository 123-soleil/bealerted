#!/usr/bin/env bash
# Checks the Debian package under a real systemd. It installs the package and removes it:
# run it as root on a machine that can be thrown away, such as a runner of the CI.
#
#   sudo test/systemd/run.sh <package>
set -euo pipefail

PACKAGE=$(realpath "${1:?usage: run.sh <package>}")
# shellcheck source=test/lib.sh
. "$(dirname "$0")/../lib.sh"
logs() { journalctl -u bealerted --no-pager -n 100; }
trap 'kill "${RECEIVER:-}" 2>/dev/null || true; rm -rf "$WORK"' EXIT
if [ -e /usr/bin/bealerted ] || [ -e /etc/bealerted ]; then
	echo "bealerted is already installed: use a machine that can be thrown away" >&2
	exit 1
fi

step "Install"
apt-get install -y "$PACKAGE"
id bealerted
if systemctl is-active --quiet bealerted; then fail "it starts without a configuration"; fi

step "Start"
routing before >"$WORK/alertmanager.yml"
install -m 0640 -g bealerted "$WORK/alertmanager.yml" /etc/bealerted/alertmanager.yml
sed -i 's|^ARGS=.*|ARGS="--alertmanager-config /etc/bealerted/alertmanager.yml --listen 127.0.0.1:18880"|' /etc/default/bealerted
receiver
systemctl enable --now bealerted
wait_for "healthy" healthy
silence
send A Muted
wait_for "notification" notified A
pid=$(systemctl show -p MainPID --value bealerted)
[ "$(ps -o user= -p "$pid")" = bealerted ] || fail "wrong user"
grep -q '^CapEff:	0000000000000000$' "/proc/$pid/status" || fail "it has capabilities"
systemd-analyze security bealerted --no-pager | tail -1

step "Reload"
routing after >"$WORK/alertmanager.yml"
install -m 0640 -g bealerted "$WORK/alertmanager.yml" /etc/bealerted/alertmanager.yml
systemctl reload bealerted
wait_for "new configuration" reloaded after
[ "$(systemctl show -p MainPID --value bealerted)" = "$pid" ] || fail "it restarted"

step "Upgrade"
apt-get install -y --reinstall "$PACKAGE"
wait_for "healthy" healthy
[ "$(systemctl show -p MainPID --value bealerted)" != "$pid" ] || fail "the old version still runs"
grep -q 18880 /etc/default/bealerted || fail "the settings are lost"
wait_for "the silence remains" silenced
sleep 3
notifications 1

step "Remove"
apt-get remove -y bealerted
if systemctl is-active --quiet bealerted; then fail "it still runs"; fi
[ -e /var/lib/bealerted/data/silences.json ] || fail "the state is lost"
echo "ok: the package works"
