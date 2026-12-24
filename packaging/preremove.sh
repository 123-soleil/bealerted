#!/bin/sh
# Runs before a removal or an upgrade, by dpkg ("remove" or "upgrade") or by rpm ("0", or
# "1" for an upgrade).
set -e

case "${1:-}" in
remove | 0)
	if [ -d /run/systemd/system ]; then
		systemctl disable --now bealerted.service || true
	fi
	;;
esac
