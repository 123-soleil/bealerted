#!/bin/sh
# Runs after an installation or an upgrade of ba-utils, by dpkg or by rpm.
set -e

if command -v systemd-sysusers >/dev/null 2>&1; then
	systemd-sysusers ba-dashboard.conf ba-display.conf
fi
# Without systemd, for example in a container, there is no service.
if [ -d /run/systemd/system ]; then
	systemctl daemon-reload
	# Only those that run: nothing starts by itself.
	systemctl try-restart ba-dashboard.service ba-display.service || true
fi
