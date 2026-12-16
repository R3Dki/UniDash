#!/bin/sh
# Removes the UniDash server or agent that install.sh set up.
#   sudo ./uninstall.sh server|agent [--purge]
# Without --purge it keeps the server's data (/var/lib/unidash), the modules and their approvals,
# so a reinstall picks up where you left off. --purge deletes those too.
set -eu

role=${1:-}
purge=${2:-}
case $role in
server) unit=unidash ;;
agent) unit=unidash-agent ;;
*) role= ;;
esac
if [ -z "$role" ] || { [ -n "$purge" ] && [ "$purge" != --purge ]; }; then
	echo "usage: $0 server|agent [--purge]" >&2
	exit 2
fi
[ "$(id -u)" = 0 ] || { echo "run this as root" >&2; exit 1; }

systemctl disable --now "$unit.service" 2> /dev/null || true
rm -f "/etc/systemd/system/$unit.service"
if [ "$role" = server ]; then # the floating address's helper, if installed
	systemctl disable --now unidash-vip.service 2> /dev/null || true
	rm -f /etc/systemd/system/unidash-vip.service
fi
if [ "$role" = agent ]; then
	systemctl disable --now unidash-agent-update.path 2> /dev/null || true
	rm -f /etc/systemd/system/unidash-agent-update.path /etc/systemd/system/unidash-agent-update.service
fi
systemctl daemon-reload

if [ "$role" = agent ]; then
	rm -f /etc/sudoers.d/unidash-agent /etc/unidash/agent.env
	rmdir /etc/unidash 2> /dev/null || true
	rm -rf /var/lib/unidash-agent
elif [ "$purge" = --purge ]; then
	rm -rf /var/lib/unidash
fi
userdel "$unit" 2> /dev/null || true

# The binary and modules are shared, so they go once neither the server nor the agent is installed.
if [ ! -e /etc/systemd/system/unidash.service ] && [ ! -e /etc/systemd/system/unidash-agent.service ]; then
	rm -f /usr/local/bin/unidash /usr/local/bin/unidash.old
	rm -rf /usr/local/lib/unidash/bin
	if [ "$purge" = --purge ]; then
		rm -rf /usr/local/lib/unidash /etc/unidash/policy.json
	fi # without it the modules stay, and so do their approvals
	rmdir /etc/unidash 2> /dev/null || true
fi
echo "Removed the UniDash $role."
if [ "$role" = server ] && [ "$purge" != --purge ]; then
	echo "Its data is still in /var/lib/unidash (run with --purge to delete it)."
fi
