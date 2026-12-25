#!/usr/bin/env bash
# Checks the Debian packages under a real systemd. It installs the packages and removes them:
# run it as root on a machine that can be thrown away, such as a runner of the CI.
#
#   sudo test/systemd/run.sh <package of bealerted> <package of ba-utils>
set -euo pipefail

PACKAGE=$(realpath "${1:?usage: run.sh <bealerted> <ba-utils>}")
UTILS=$(realpath "${2:?usage: run.sh <bealerted> <ba-utils>}")
# shellcheck source=test/lib.sh
. "$(dirname "$0")/../lib.sh"
DASHBOARD=http://127.0.0.1:18882
logs() { journalctl -u bealerted -u ba-dashboard --no-pager -n 100; }
page() { curl -fsS --max-time 5 "$DASHBOARD/api/ba-dashboard/v1/alerts"; }
shows() { grep -qF "$1" <<<"$(page)"; }
trap 'kill "${RECEIVER:-}" 2>/dev/null || true; rm -rf "$WORK"' EXIT
if [ -e /usr/bin/bealerted ] || [ -e /etc/bealerted ] || [ -e /etc/ba-dashboard ]; then
	echo "bealerted is already installed: use a machine that can be thrown away" >&2
	exit 1
fi

step "Install"
apt-get install -y "$UTILS"
[ ! -e /usr/bin/bealerted ] || fail "ba-utils needs bealerted"
id ba-dashboard
if systemctl is-active --quiet ba-dashboard; then fail "ba-dashboard starts without a configuration"; fi
apt-get install -y "$PACKAGE"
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

step "ba-dashboard"
cat >"$WORK/ba-dashboard.yml" <<END
servers: [{name: here, url: "unix://$SOCKET"}]
refresh_interval: 1s
web: {listen: "127.0.0.1:18882", socket: /run/ba-dashboard/ba-dashboard.sock}
END
install -m 0640 -g ba-dashboard "$WORK/ba-dashboard.yml" /etc/ba-dashboard/ba-dashboard.yml
usermod -aG bealerted ba-dashboard # For the socket of bealerted.
systemctl enable --now ba-dashboard
wait_for "the alert is on the page" shows '"alertname":"Muted"'
dashboard=$(systemctl show -p MainPID --value ba-dashboard)
[ "$(ps -o user= -p "$dashboard")" = ba-dashboard ] || fail "wrong user"
grep -q '^CapEff:	0000000000000000$' "/proc/$dashboard/status" || fail "it has capabilities"
curl -fsS --unix-socket /run/ba-dashboard/ba-dashboard.sock http://localhost/-/healthy
systemd-analyze security ba-dashboard --no-pager | tail -1
sed -i 's/name: here/name: renamed/' /etc/ba-dashboard/ba-dashboard.yml
systemctl reload ba-dashboard
wait_for "new configuration of ba-dashboard" shows '"renamed"'
[ "$(systemctl show -p MainPID --value ba-dashboard)" = "$dashboard" ] || fail "ba-dashboard restarted"

step "Upgrade"
apt-get install -y --reinstall "$PACKAGE" "$UTILS"
wait_for "healthy" healthy
[ "$(systemctl show -p MainPID --value bealerted)" != "$pid" ] || fail "the old version still runs"
grep -q '^# Changed$' /etc/default/bealerted || fail "the settings are lost"
wait_for "the silence remains" silenced
wait_for "ba-dashboard still answers" shows '"renamed"'
[ "$(systemctl show -p MainPID --value ba-dashboard)" != "$dashboard" ] || fail "the old version of ba-dashboard still runs"
sleep 3
notifications 1

step "Remove"
apt-get remove -y ba-utils
if systemctl is-active --quiet ba-dashboard; then fail "ba-dashboard still runs"; fi
if systemctl is-enabled --quiet ba-dashboard 2>/dev/null; then fail "ba-dashboard is still enabled"; fi
[ -e /etc/ba-dashboard/ba-dashboard.yml ] || fail "the configuration of ba-dashboard is lost"
healthy || fail "bealerted needs ba-utils"
apt-get remove -y bealerted
if systemctl is-active --quiet bealerted; then fail "it still runs"; fi
[ -e /var/lib/bealerted/data/silences.json ] || fail "the state is lost"
echo "ok: the packages work"
