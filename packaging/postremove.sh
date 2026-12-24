#!/bin/sh
# The state in /var/lib/bealerted and the configuration remain.
set -e

if [ -d /run/systemd/system ]; then
	systemctl daemon-reload
fi
