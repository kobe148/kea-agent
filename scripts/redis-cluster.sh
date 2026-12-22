#!/bin/sh
# Start a disposable three-primary cluster entirely inside one network
# namespace. No host ports, user volumes, external network or image pulls.
set -eu
image=redis:7-alpine
arch=$(docker image inspect "$image" --format '{{.Architecture}}')
tmp=$(mktemp -d)
container=""
cleanup() {
  if [ -n "$container" ]; then docker stop -t 1 "$container" >/dev/null || true; fi
  if [ -f "$tmp/probe.test" ]; then unlink "$tmp/probe.test"; fi
  rmdir "$tmp"
}
trap cleanup EXIT
trap 'exit 1' INT TERM
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -p 3 -c -o "$tmp/probe.test" ./adapters
container=$(docker run --rm -d --pull never --network none --cpus 0.5 --memory 128m \
  --tmpfs /tmp:rw,nosuid,size=32m --tmpfs /data:rw,nosuid,size=32m \
  "$image" sh -c 'exec sleep 180')
docker cp "$tmp/probe.test" "$container:/probe.test"
docker exec "$container" sh -ec '
  for port in 7000 7001 7002; do
    mkdir /tmp/$port
    redis-server --port "$port" --bind 127.0.0.1 --dir "/tmp/$port" \
      --cluster-enabled yes --cluster-node-timeout 2000 --cluster-announce-ip 127.0.0.1 \
      --appendonly no --save "" --daemonize yes --pidfile "/tmp/$port/redis.pid"
  done
  for i in $(seq 1 20); do
    redis-cli -p 7000 ping 2>/dev/null | grep -q PONG && exit 0
    sleep 0.1
  done
  exit 1'
probe() {
  docker exec -e "KEA_DISPOSABLE_CLUSTER_EXPECT=$1" "$container" \
    /probe.test -test.v -test.timeout 10s -test.run '^TestDisposableCluster$'
}
probe cluster_degraded
docker exec "$container" redis-cli --cluster create \
  127.0.0.1:7000 127.0.0.1:7001 127.0.0.1:7002 --cluster-yes >/dev/null
docker exec "$container" sh -ec '
  for i in $(seq 1 20); do
    redis-cli -p 7000 cluster info | grep -q "cluster_state:ok" && exit 0
    sleep 0.5
  done
  exit 1'
probe slots_covered
