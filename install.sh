#!/bin/sh
# Installs or upgrades the UniDash server or agent as a systemd service with its own system user.
#   sudo ./install.sh server        (PORT=9000 for another port than 8080, TLS=off behind an HTTPS reverse proxy;
#   VIP=192.168.1.50/24 VIP_INTERFACE=eth0 also installs unidash-vip, the floating address's helper: docs/cluster.md)
#   sudo ./install.sh agent https://SERVER:8080 [PIN]   (asks for the agent's token; or pipe it in, or give a file
#   holding it as UNIDASH_TOKEN_FILE, or UNIDASH_TOKEN in a root shell. Never on the command line: ps, the shell's
#   history and sudo's log would keep it)
set -eu

role=${1:-}
if [ "$role" != server ] && [ "$role" != agent ]; then
	echo "usage: $0 server | agent SERVER_URL [PIN]" >&2
	exit 2
fi
if [ "$role" = agent ] && { [ $# -gt 3 ] || { [ -n "${3:-}" ] && [ "${3#sha256/}" = "$3" ]; }; }; then
	echo "the agent's token doesn't go on the command line, where ps, the shell's history and sudo's log keep it:" >&2
	echo "  $0 agent SERVER_URL [PIN], then paste the token when it asks (or pipe it in)" >&2
	exit 2
fi
[ "$(id -u)" = 0 ] || { echo "run this as root" >&2; exit 1; }
command -v systemctl > /dev/null || { echo "this needs systemd" >&2; exit 1; }
here=$(cd "$(dirname "$0")" && pwd)

case $(uname -m) in
x86_64 | amd64) arch=amd64 ;;
aarch64 | arm64) if [ "$(getconf LONG_BIT)" = 32 ]; then arch=arm; else arch=arm64; fi ;; # 32-bit OS on a 64-bit Pi
armv7* | armv8l) arch=arm ;;
*) echo "unsupported CPU: $(uname -m)" >&2; exit 1 ;;
esac

lib=/usr/local/lib/unidash
nologin=$(command -v nologin || echo /bin/false)

# make_user NAME HOME creates a system user that can't log in. The journal group and the agent's shutdown rule come
# from "unidash policy privileges", only while an installed module needs them.
make_user() {
	id -u "$1" > /dev/null 2>&1 || useradd --system --home-dir "$2" --no-create-home --shell "$nologin" "$1"
}

# The binary and the modules folder are shared by server and agent. Installed modules are kept.
install -m 755 "$here/bin/unidash-$arch" /usr/local/bin/unidash
mkdir -p "$lib/modules"

# Modules come separately. Module folders put in a modules folder next to this script are installed
# and approved now; later, "unidash module install FOLDER" adds or updates one.
install_modules() {
	set --
	for m in "$here"/modules/*/; do
		if [ -d "$m" ]; then set -- "$@" "$m"; fi
	done
	if [ $# -gt 0 ]; then
		/usr/local/bin/unidash module install -y -restart=false -modules "$lib/modules" "$@"
	fi
}
install_modules
chown -R root:root "$lib"
chmod -R go-w "$lib"
# The local policy: only modules approved here run. A fresh install turns it on; "unidash policy off" turns it off.
[ -e /etc/unidash/policy.json ] || /usr/local/bin/unidash policy on -restart=false

if [ "$role" = server ]; then
	# Every CPU's binary and the bundle's version, for agents that take updates from the server (docs/catalog.md).
	install -d -m 755 "$lib/bin"
	rm -f "$lib"/bin/unidash-*.sig # an older release's signatures; this bundle's, if it has any, come next
	install -m 644 "$here"/bin/unidash-* "$lib/bin/"
	if [ -e "$here/bin/VERSION" ]; then install -m 644 "$here/bin/VERSION" "$lib/bin/VERSION"; fi
	port=${PORT:-8080}
	scheme=https tls=
	if [ "${TLS:-on}" = off ]; then scheme=http tls=" -tls=false"; fi
	make_user unidash /var/lib/unidash
	/usr/local/bin/unidash policy privileges -modules "$lib/modules"
	install -d -m 750 /var/lib/unidash
	if [ ! -e /var/lib/unidash/state.json ]; then
		password=$(head -c 15 /dev/urandom | base64 | tr '+/' 'xy')
		printf '%s\n' "$password" | /usr/local/bin/unidash passwd -data /var/lib/unidash > /dev/null
	fi
	chown -R unidash:unidash /var/lib/unidash
	cat > /etc/systemd/system/unidash.service << EOF
[Unit]
Description=UniDash server
After=network-online.target
Wants=network-online.target

[Service]
User=unidash
ExecStart=/usr/local/bin/unidash serve -addr :$port -data /var/lib/unidash -modules $lib/modules$tls
Restart=on-failure
RestartSec=2
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
ReadWritePaths=/var/lib/unidash
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
EOF
	if [ -n "${VIP:-}" ]; then
		[ -n "${VIP_INTERFACE:-}" ] || { echo "VIP needs VIP_INTERFACE, the network interface to put it on" >&2; exit 2; }
		# The floating address's root part: it puts only this address on only this interface, when the server says.
		cat > /etc/systemd/system/unidash-vip.service << EOF
[Unit]
Description=UniDash floating address helper
After=network-online.target
Wants=network-online.target
Before=unidash.service

[Service]
ExecStart=/usr/local/bin/unidash vip-helper -vip $VIP -interface $VIP_INTERFACE -group unidash
Restart=always
RestartSec=1
CapabilityBoundingSet=CAP_NET_ADMIN CAP_NET_RAW CAP_CHOWN
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
RuntimeDirectory=unidash-vip
RuntimeDirectoryMode=0750
RestrictAddressFamilies=AF_UNIX AF_NETLINK AF_PACKET AF_INET AF_INET6

[Install]
WantedBy=multi-user.target
EOF
		systemctl daemon-reload
		systemctl enable unidash-vip.service
		systemctl restart unidash-vip.service
		echo "unidash-vip holds $VIP on $VIP_INTERFACE when this instance is chosen: start the server with UNIDASH_VIP=$VIP (docs/cluster.md)"
	fi
	systemctl daemon-reload
	systemctl enable unidash.service
	systemctl restart unidash.service
	ip=$(hostname -I 2> /dev/null | awk '{ print $1 }')
	echo "UniDash is running at $scheme://${ip:-$(hostname)}:$port"
	if [ "$scheme" = https ]; then
		echo "Its certificate is its own, not from an authority, so the browser warns once on each device: accept it to continue."
	fi
	if [ -n "${password:-}" ]; then
		echo "Log in as admin with the password: $password   (change it by clicking your name)"
	fi
	exit
fi

server=${2:-}
[ -n "$server" ] || { echo "usage: $0 agent SERVER_URL [PIN]" >&2; exit 2; }
pin=${3:-}
# The token: UNIDASH_TOKEN (a root shell's variable isn't on any command line), a file named by UNIDASH_TOKEN_FILE,
# a line piped in, or typed at the prompt without echo.
token=${UNIDASH_TOKEN:-}
if [ -z "$token" ] && [ -n "${UNIDASH_TOKEN_FILE:-}" ]; then
	token=$(head -n 1 "$UNIDASH_TOKEN_FILE" | tr -d '\r')
fi
if [ -z "$token" ]; then
	if [ -t 0 ]; then
		printf 'Agent token: '
		stty -echo 2> /dev/null || true
		read -r token || true
		stty echo 2> /dev/null || true
		echo
	else
		read -r token || true
	fi
fi
[ -n "$token" ] || { echo "no agent token: paste it when asked, or pipe it in" >&2; exit 2; }
make_user unidash-agent /var/lib/unidash-agent
/usr/local/bin/unidash policy privileges -modules "$lib/modules"

# systemd reads this file as root before starting the agent, so only root needs to read it.
mkdir -p /etc/unidash
(umask 077 && printf 'UNIDASH_SERVER=%s\nUNIDASH_TOKEN=%s\nUNIDASH_PIN=%s\n' "$server" "$token" "$pin" > /etc/unidash/agent.env)

cat > /etc/systemd/system/unidash-agent.service << EOF
[Unit]
Description=UniDash agent
# Stopped before the network and D-Bus at shutdown, so it can still ask systemd why and tell the server.
After=network-online.target dbus.service
Wants=network-online.target

[Service]
User=unidash-agent
EnvironmentFile=/etc/unidash/agent.env
ExecStart=/usr/local/bin/unidash agent -modules $lib/modules
StateDirectory=unidash-agent
Restart=always
RestartSec=5
# Only the agent gets the stop signal: it stops its modules itself, and what it runs while leaving survives.
KillMode=mixed
# No NoNewPrivileges here: the power module needs sudo to shut down.

[Install]
WantedBy=multi-user.target
EOF
# The root updater: the agent's user can't replace the binary, so when the server offers a new version the agent
# touches a file and this runs "unidash update" as root. It reads only root's files and asks the server itself, and
# does nothing unless the local policy says "updates": "server" (unidash policy updates server, as root).
cat > /etc/systemd/system/unidash-agent-update.service << EOF
[Unit]
Description=UniDash agent update, when the server offers one and the local policy takes it

[Service]
Type=oneshot
EnvironmentFile=/etc/unidash/agent.env
ExecStart=/usr/local/bin/unidash update
EOF
cat > /etc/systemd/system/unidash-agent-update.path << EOF
[Unit]
Description=Wakes the UniDash agent's root updater

[Path]
PathModified=/var/lib/unidash-agent/update-request

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable unidash-agent.service
systemctl enable --now unidash-agent-update.path
systemctl restart unidash-agent.service
echo "The agent is running and connecting to $server (logs: journalctl -u unidash-agent)"
