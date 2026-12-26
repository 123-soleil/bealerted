#!/bin/sh
# Runs after an installation or an upgrade of ba-utils, by dpkg or by rpm.
set -e

if command -v systemd-sysusers >/dev/null 2>&1; then
	systemd-sysusers ba-dashboard.conf ba-display.conf ba-incident.conf ba-status.conf ba-inventory.conf ba-action.conf
fi
# Before the first start, to restore a backup.
if id ba-incident >/dev/null 2>&1; then
	install -d -o ba-incident -g ba-incident -m 0700 /var/lib/ba-incident
fi
# Without systemd, for example in a container, there is no service.
if [ -d /run/systemd/system ]; then
	systemctl daemon-reload
	# Only those that run: nothing starts by itself.
	systemctl try-restart ba-dashboard.service ba-display.service ba-incident.service ba-status.service ba-inventory.service ba-action.service || true
fi
