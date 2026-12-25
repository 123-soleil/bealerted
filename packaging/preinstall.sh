#!/bin/sh
# Runs before an installation or an upgrade.
#
# Until 0.5.0, the default options only had the file of an Alertmanager. An upgrade replaces
# them if nobody changed them, and the alerts of this file would be lost: postinstall.sh puts
# them back.
set -e

if [ -e /etc/bealerted/alertmanager.yml ] &&
	grep -qx 'ARGS="--alertmanager-config /etc/bealerted/alertmanager.yml"' /etc/default/bealerted 2>/dev/null; then
	touch /etc/bealerted/.keep-alertmanager
fi
