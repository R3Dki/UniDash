#!/bin/sh
# Load test: one agent with a module printing as fast as it can (kept history, so every message is
# also written to the log database), one browser stream attached.
set -eu
bin=$1
scheme=${2:-http} # https uses the built-in TLS with the agent pinning the key
tls=-tls=false
[ "$scheme" = https ] && tls=
work=$(cd "$(dirname "$0")" && pwd)/lt
rm -rf "$work"
mkdir -p "$work/mods/flood" "$work/servermods"
line='{"msg":"'$(head -c 180 /dev/zero | tr '\0' 'x')'","level":"info"}'
printf '{"name":"Flood","keep":500,"table":{"msg":"text","level":"text"}}\n' > "$work/mods/flood/module.json"
printf '#!/bin/sh\nexec yes %s\n' "'$line'" > "$work/mods/flood/run"
chmod +x "$work/mods/flood/run"
echo "message size: $(printf '%s' "$line" | wc -c) bytes"

echo password123 | "$bin" passwd -data "$work/data" > /dev/null
"$bin" serve -addr 127.0.0.1:18080 -data "$work/data" -modules "$work/servermods" $tls 2> "$work/server.log" &
srv=$!
trap 'kill $srv ${agent:-} ${sse:-} 2>/dev/null || true' EXIT
sleep 0.5
api() { curl -kfsS -b "$work/jar" -c "$work/jar" -H 'Content-Type: application/json' "$@"; }
u=$scheme://127.0.0.1:18080/api
api -X POST -d '{"user":"admin","password":"password123"}' $u/login
created=$(api -X POST -d '{"name":"flood"}' $u/agents)
token=$(echo "$created" | sed 's/.*"token":"\([^"]*\)".*/\1/')
pin=$(echo "$created" | sed 's/.*"pin":"\([^"]*\)".*/\1/')
api -X PUT -d '{"maxRate":0,"maxMessage":4194304,"maxKeep":16777216,"agentRead":true,"maxLogDB":2147483648}' $u/rules
api -X POST -d '{"name":"Load"}' $u/dashboards > /dev/null
api -X PUT -d '{"name":"Load","theme":{},"widgets":[{"id":"a","feed":"flood/flood","x":0,"y":0,"w":6,"h":4}]}' $u/dashboards/load

DASHBOARD_SERVER=$scheme://127.0.0.1:18080 DASHBOARD_TOKEN=$token DASHBOARD_PIN=$pin "$bin" agent -modules "$work/mods" 2> "$work/agent.log" &
agent=$!
curl -ksN --max-time 20 -b "$work/jar" -o /dev/null -w "%{size_download}" $u/dashboards/load/events > "$work/sse-bytes" &
sse=$!

ticks() { awk '{ print $14 + $15 }' "/proc/$1/stat"; }
received() { api $u/agents | python3 -c 'import json, sys; print(json.load(sys.stdin)[0]["received"])'; }

measure() { # seconds label
	sleep 2
	r0=$(received) s0=$(ticks $srv) a0=$(ticks $agent) t0=$(date +%s.%N)
	sleep "$1"
	r1=$(received) s1=$(ticks $srv) a1=$(ticks $agent) t1=$(date +%s.%N)
	awk -v r=$((r1 - r0)) -v t0="$t0" -v t1="$t1" -v s=$((s1 - s0)) -v a=$((a1 - a0)) -v hz="$(getconf CLK_TCK)" -v l="$2" 'BEGIN {
		d = t1 - t0; mbs = r / d / 1048576
		printf "%s: %.0f MB/s = %.1f GB per minute (%.0f messages/s); CPU: server %.0f%%, agent %.0f%% of one core\n", l, mbs, mbs * 60 / 1024, r / d / 213, 100 * s / hz / d, 100 * a / hz / d }'
}

measure 15 "unlimited, saving to the log database"
wait $sse || true
echo "browser stream: $(($(cat "$work/sse-bytes") / 1048576 / 20)) MB/s over 20 s"
api -X PUT -d '{"maxRate":20971520,"maxMessage":4194304,"maxKeep":16777216,"agentRead":true,"maxLogDB":2147483648}' $u/rules
measure 10 "rule at 20 MB/s"
echo "server memory: $(awk '/VmRSS/ { print $2 / 1024 " MB" }' /proc/$srv/status), agent memory: $(awk '/VmRSS/ { print $2 / 1024 " MB" }' /proc/$agent/status)"
echo "log database on disk: $(du -ch "$work/data"/logdb.sqlite* | tail -1 | cut -f1) (limit 2 GiB)"
grep -ci error "$work/server.log" "$work/agent.log" || true
