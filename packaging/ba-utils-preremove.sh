#!/bin/sh
# Runs before a removal or an upgrade of ba-utils, by dpkg ("remove" or "upgrade") or by rpm
# ("0", or "1" for an upgrade).
set -e

case "${1:-}" in
remove | 0)
	if [ -d /run/systemd/system ]; then
		systemctl disable --now ba-dashboard.service ba-display.service ba-incident.service ba-status.service ba-inventory.service ba-action.service || true
	fi
	;;
esac
