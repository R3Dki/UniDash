#!/bin/sh
# s3.sh [go test arguments]: runs the object storage tests against a real S3-compatible server, Garage
# (dxflrs/garage:v2.1.0) in a container named unidash-test-garage, which it always removes after.
#   scripts/s3.sh                                 the bucket tests on one instance
#   UNIDASH_TEST_PG=postgres://… scripts/s3.sh    and the cluster's shared storage too
#   scripts/s3.sh -v -run TestRealS3Client        with go test arguments
# They test UniDash's own S3 client, so they're unit tests, in src.
set -eu
cd "$(dirname "$0")/.."
name=unidash-test-garage
conf=$(mktemp)
cleanup() {
	docker rm -f "$name" > /dev/null 2>&1 || true
	rm -f "$conf"
}
trap cleanup EXIT
trap 'exit 130' INT TERM
hex() { head -c "$1" /dev/urandom | od -An -tx1 | tr -d ' \n'; }
cat > "$conf" << EOF
metadata_dir = "/var/lib/garage/meta"
data_dir = "/var/lib/garage/data"
db_engine = "sqlite"
replication_factor = 1
rpc_bind_addr = "[::]:3901"
rpc_public_addr = "127.0.0.1:3901"
rpc_secret = "$(hex 32)"

[s3_api]
s3_region = "garage"
api_bind_addr = "[::]:3900"
root_domain = ".s3.garage.localhost"
EOF
docker rm -f "$name" > /dev/null 2>&1 || true
# The config goes in with docker cp, not a bind mount, which Docker Desktop allows only from shared folders.
docker create --name "$name" -p 127.0.0.1::3900 --tmpfs /var/lib/garage dxflrs/garage:v2.1.0 > /dev/null
docker cp "$conf" "$name:/etc/garage.toml"
docker start "$name" > /dev/null
garage() { docker exec "$name" /garage "$@" 2> /dev/null; }
for i in $(seq 30); do
	garage status > /dev/null && break
	[ "$i" = 30 ] && { echo "Garage didn't start" >&2; docker logs "$name" >&2; exit 1; }
	sleep 1
done
garage layout assign -z dc1 -c 1G "$(garage node id -q | cut -d@ -f1)" > /dev/null
garage layout apply --version 1 > /dev/null
key=GK$(hex 12)
secret=$(hex 32)
garage key import --yes -n unidash "$key" "$secret" > /dev/null
garage bucket create unidash > /dev/null
garage bucket allow --read --write --owner unidash --key unidash > /dev/null

export UNIDASH_TEST_S3="http://$(docker port "$name" 3900 | head -n 1)"
export UNIDASH_TEST_S3_KEY="$key" UNIDASH_TEST_S3_SECRET="$secret" UNIDASH_TEST_S3_BUCKET=unidash
export UNIDASH_TEST_S3_REGION=garage UNIDASH_TEST_S3_VHOST=s3.garage.localhost
echo "Garage at $UNIDASH_TEST_S3"
# A -run among the arguments replaces this one.
go test -p 1 -count=1 -run 'TestRealS3|TestObjectStore|TestS3Client|TestChunkCache|TestClusterLogsShared' "$@" ./src/
