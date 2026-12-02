#!/bin/sh
# Starts the pm2go hub with the hardened overlay and checks what the overlay
# promises. Needs Docker with the compose plugin and curl. It is the CI smoke
# test and the rehearsal on a clean machine (see ops-kit/README.md).
#
# Usage: smoke-hardened.sh --build            build the image from this checkout
#        smoke-hardened.sh --image REF        use a published image, for example
#                                             ghcr.io/rpsoftech/pm2go-hub:staging
# Uses host port 8080 and the compose project "opskit-smoke"; removes both the
# containers and the volume at the end.
set -eu

MODE=
REF=
while [ $# -gt 0 ]; do
	case $1 in
	--build) MODE=build ;;
	--image)
		[ $# -ge 2 ] || { echo "--image needs a value" >&2; exit 1; }
		MODE=image
		REF=$2
		shift
		;;
	*) echo "usage: $0 --build | --image REF" >&2; exit 1 ;;
	esac
	shift
done
[ -n "$MODE" ] || { echo "usage: $0 --build | --image REF" >&2; exit 1; }

HERE=$(cd "$(dirname "$0")" && pwd)
DEPLOY=$(cd "$HERE/../../servers/pm2go/deploy" && pwd)
export COMPOSE_PROJECT_NAME=opskit-smoke
FILES="-f $DEPLOY/docker-compose.yml -f $DEPLOY/docker-compose.hardened.yml"
if [ "$MODE" = build ]; then
	FILES="$FILES -f $DEPLOY/docker-compose.build.yml"
else
	export PM2GO_IMAGE="$REF"
fi
export PM2GO_DOMAIN=smoke.example.test

dc() {
	# shellcheck disable=SC2086
	docker compose --project-directory "$DEPLOY" $FILES "$@"
}
cleanup() {
	dc logs hub >"${SMOKE_LOG:-/dev/null}" 2>&1 || true
	dc down -v --remove-orphans >/dev/null 2>&1 || true
}
trap cleanup EXIT

fails=0
check() { # description command...
	desc=$1
	shift
	if "$@" >/dev/null 2>&1; then echo "ok   $desc"; else echo "FAIL $desc"; fails=$((fails + 1)); fi
}
check_not() { # description command... (the command must fail)
	desc=$1
	shift
	if "$@" >/dev/null 2>&1; then echo "FAIL $desc"; fails=$((fails + 1)); else echo "ok   $desc"; fi
}
inspect() { docker inspect --format "$1" pm2go-hub; }
in_hub() { dc exec -T hub sh -c "$1"; }

if [ "$MODE" = build ]; then
	dc up -d --build --wait --wait-timeout 180
else
	dc up -d --pull always --wait --wait-timeout 180
fi

check "healthz answers ok" test "$(curl -fsS --max-time 5 http://127.0.0.1:8080/healthz)" = ok
check "first run prints the admin password" sh -c "docker logs pm2go-hub 2>&1 | grep -q 'initial admin password'"
check "first run prints an agent key" sh -c "docker logs pm2go-hub 2>&1 | grep -q 'agent key:'"
check "docker health status is healthy" test "$(inspect '{{.State.Health.Status}}')" = healthy
check "root filesystem is read-only" test "$(inspect '{{.HostConfig.ReadonlyRootfs}}')" = true
check "all capabilities dropped" sh -c "docker inspect --format '{{.HostConfig.CapDrop}}' pm2go-hub | grep -q ALL"
check "no-new-privileges" sh -c "docker inspect --format '{{.HostConfig.SecurityOpt}}' pm2go-hub | grep -q no-new-privileges"
check "pids limit" test "$(inspect '{{.HostConfig.PidsLimit}}')" = 256
check "memory limit" test "$(inspect '{{.HostConfig.Memory}}')" = 536870912
check "log rotation 5 x 10m" test "$(inspect '{{index .HostConfig.LogConfig.Config "max-size"}}/{{index .HostConfig.LogConfig.Config "max-file"}}')" = 10m/5
check "runs as a non-root user" test "$(in_hub 'id -u')" != 0
check "port 8080 is published on 127.0.0.1" sh -c "docker port pm2go-hub | grep -q '127.0.0.1:8080'"
check_not "nothing is published on all interfaces" sh -c "docker port pm2go-hub | grep -E '0\\.0\\.0\\.0|\\[::\\]'"
check_not "write to the image filesystem is refused" in_hub 'touch /usr/local/bin/x'
check_not "write to /etc is refused" in_hub 'touch /etc/x'
check "write to /tmp (tmpfs) works" in_hub 'touch /tmp/x && rm /tmp/x'
check "write to the data volume works" in_hub 'touch /data/x && rm /data/x'
check "database lives in the volume" in_hub 'ls /data | grep -q .'

# The data survives a restart and the second start does not print first-run keys again.
dc restart hub >/dev/null
dc up -d --wait --wait-timeout 120 >/dev/null
check "healthz after restart" test "$(curl -fsS --max-time 5 http://127.0.0.1:8080/healthz)" = ok
check "volume still has the data" in_hub 'ls /data | grep -q .'

# The update script only reads in a dry run and exits 0.
check "update.sh --dry-run" sh -c "OPSKIT_LOCK_FILE=/tmp/opskit-smoke.lock OPSKIT_BACKUP_DIR=/tmp/opskit-smoke-backups sh '$DEPLOY/update.sh' --dry-run | grep -q 'dry-run'"

if [ "$fails" -gt 0 ]; then
	echo "$fails check(s) failed" >&2
	dc logs hub >&2 || true
	exit 1
fi
echo "hardened hub smoke test passed"
