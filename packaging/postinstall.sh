#!/bin/sh
# Runs after an installation or an upgrade, by dpkg ("configure <old version>") or by
# rpm ("1", or "2" for an upgrade).
set -e

if command -v systemd-sysusers >/dev/null 2>&1; then
	systemd-sysusers bealerted.conf
fi
# See preinstall.sh.
if [ -e /etc/bealerted/.keep-alertmanager ]; then
	rm /etc/bealerted/.keep-alertmanager
	sed -i 's|^ARGS="--config /etc/bealerted/bealerted.yml"$|ARGS="--alertmanager-config /etc/bealerted/alertmanager.yml"|' /etc/default/bealerted
fi
# Without systemd, for example in a container, there is no service.
if [ -d /run/systemd/system ]; then
	systemctl daemon-reload
	# Only after an upgrade: a new installation has no configuration yet.
	systemctl try-restart bealerted.service || true
fi
