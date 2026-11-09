#!/bin/sh
# Removes the dashboard server or agent that install.sh set up.
#   sudo ./uninstall.sh server|agent [--purge]
# Without --purge it keeps the server's data (/var/lib/dashboard) and the modules folder,
# so a reinstall picks up where you left off. --purge deletes those too.
set -eu

role=${1:-}
purge=${2:-}
case $role in
server) unit=dashboard ;;
agent) unit=dashboard-agent ;;
*) role= ;;
esac
if [ -z "$role" ] || { [ -n "$purge" ] && [ "$purge" != --purge ]; }; then
	echo "usage: $0 server|agent [--purge]" >&2
	exit 2
fi
[ "$(id -u)" = 0 ] || { echo "run this as root" >&2; exit 1; }

systemctl disable --now "$unit.service" 2> /dev/null || true
rm -f "/etc/systemd/system/$unit.service"
systemctl daemon-reload

if [ "$role" = agent ]; then
	rm -f /etc/sudoers.d/dashboard-agent /etc/dashboard/agent.env
	rmdir /etc/dashboard 2> /dev/null || true
	rm -rf /var/lib/dashboard-agent
elif [ "$purge" = --purge ]; then
	rm -rf /var/lib/dashboard
fi
userdel "$unit" 2> /dev/null || true

# The binary and modules are shared, so they go once neither the server nor the agent is installed.
if [ ! -e /etc/systemd/system/dashboard.service ] && [ ! -e /etc/systemd/system/dashboard-agent.service ]; then
	rm -f /usr/local/bin/dashboard /etc/dashboard/policy.json # a reinstall approves the modules again
	rmdir /etc/dashboard 2> /dev/null || true
	if [ "$purge" = --purge ]; then
		rm -rf /usr/local/lib/dashboard
	fi
fi
echo "Removed the dashboard $role."
if [ "$role" = server ] && [ "$purge" != --purge ]; then
	echo "Its data is still in /var/lib/dashboard (run with --purge to delete it)."
fi
