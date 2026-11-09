#!/bin/sh
# up.sh NAME: starts a test machine (copy dist/dashboard.tar.gz next to this script first; build the image with
#   docker build -t unidash-test:debian13 test/docker, and create the network with: docker network create udnet)
# It runs systemd, on the udnet network, with the release unpacked in /root/dash.
set -eu
name=$1
docker rm -f "$name" > /dev/null 2>&1 || true
docker run -d --name "$name" --hostname "$name" --network udnet --tmpfs /run --tmpfs /run/lock \
	--cap-add SYS_ADMIN --security-opt label=disable --cgroupns=private \
	--entrypoint sh unidash-test:debian13 -c 'mount -o remount,rw /sys/fs/cgroup && exec /sbin/init' > /dev/null
docker cp "$(dirname "$0")/dashboard.tar.gz" "$name:/root/dashboard.tar.gz"
docker exec "$name" sh -c 'mkdir -p /root/dash && tar -xzf /root/dashboard.tar.gz -C /root/dash'
for i in $(seq 30); do
	s=$(docker exec "$name" systemctl is-system-running 2> /dev/null || true)
	case $s in running | degraded) echo "$name: $s"; exit 0 ;; esac
	sleep 1
done
echo "$name didn't boot" >&2
exit 1
