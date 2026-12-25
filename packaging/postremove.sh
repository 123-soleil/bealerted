#!/bin/sh
# Common to both packages. The configuration and the state in /var/lib remain.
set -e

if [ -d /run/systemd/system ]; then
	systemctl daemon-reload
fi
