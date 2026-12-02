#!/usr/bin/env bash
# Linux checks for pm2go in Docker. Run from anywhere:
#   servers/pm2go/verify/run.sh [node|acme|systemd|all]
# Needs Docker with Linux containers and Go. Cleans up what it creates.
# node: shared socket, wait_ready, /proc numbers, daemon restart (about 3 min)
# acme: hub TLS against a Pebble ACME test server
# systemd: pm2go startup in a systemd container
set -u
cd "$(dirname "$0")" || exit 2
ROOT=$(git rev-parse --show-toplevel)
WHAT=${1:-all}
TAG=pm2go-verify
NET=pm2go-verify-net
RC=0
export MSYS_NO_PATHCONV=1

build() {
  mkdir -p bin
  (cd "$ROOT" &&
    GOOS=linux GOARCH="${GOARCH:-amd64}" CGO_ENABLED=0 go build -o servers/pm2go/verify/bin/pm2go ./servers/pm2go &&
    GOOS=linux GOARCH="${GOARCH:-amd64}" CGO_ENABLED=0 go build -o servers/pm2go/verify/bin/app ./servers/pm2go/verify/app) || exit 2
}
cleanup() {
  docker rm -f pm2go-verify-peer pm2go-verify-node >/dev/null 2>&1
  docker network rm $NET >/dev/null 2>&1
  docker rmi $TAG-node >/dev/null 2>&1
}
trap cleanup EXIT

run_node() {
  docker network create $NET >/dev/null
  # the peer serves a 64 MiB file for the network check
  docker run -d --name pm2go-verify-peer --network $NET alpine:3.21 sh -c \
    'apk add --no-cache busybox-extras >/dev/null && mkdir -p /w && dd if=/dev/zero of=/w/f bs=1M count=64 2>/dev/null && busybox-extras httpd -f -p 80 -h /w' >/dev/null
  sleep 6
  docker build -q -f node.Dockerfile -t $TAG-node . >/dev/null || return 1
  docker run --rm --name pm2go-verify-node --network $NET -v pm2go-verify-data:/data \
    -e PEER_URL=http://pm2go-verify-peer/f $TAG-node
  local rc=$?
  docker volume rm pm2go-verify-data >/dev/null 2>&1
  return $rc
}

build
case $WHAT in node | all) run_node || RC=1 ;; esac
case $WHAT in acme | all) ./acme/run.sh || RC=1 ;; esac
case $WHAT in systemd | all) ./systemd/run.sh || RC=1 ;; esac
exit $RC
