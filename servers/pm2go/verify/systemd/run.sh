#!/usr/bin/env bash
# `pm2go startup` in a real systemd (Debian) container. Needs a privileged
# container with the host cgroup namespace; skipped with a message when Docker
# refuses that (rootless engines, some CI sandboxes).
cd "$(dirname "$0")" || exit 2
export MSYS_NO_PATHCONV=1
NAME=pm2go-verify-systemd
cleanup() { docker rm -f $NAME >/dev/null 2>&1; docker rmi $NAME >/dev/null 2>&1; }
trap cleanup EXIT
cp ../bin/pm2go ../bin/app . 2>/dev/null && mkdir -p bin && mv pm2go app bin/
docker build -q -t $NAME . >/dev/null || exit 1
rm -rf bin
docker run -d --name $NAME --privileged --cgroupns=host --tmpfs /run --tmpfs /run/lock \
  -v /sys/fs/cgroup:/sys/fs/cgroup:rw $NAME >/dev/null || { echo "SKIP systemd container could not start"; exit 0; }
docker cp check.sh $NAME:/check.sh
docker exec $NAME bash /check.sh
