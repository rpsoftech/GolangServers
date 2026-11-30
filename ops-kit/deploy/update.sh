#!/bin/sh
# ops-kit: update one docker compose service to the newest image of its tag.
#
# Behaviour (see ops-kit/README.md for the variables):
#   - takes a lock, so two runs never overlap
#   - pulls the image of the app service only and compares image ids
#   - prints nothing and exits 0 when the image did not change
#   - before a version change: backup (hub command or volume snapshot), and an
#     update is aborted when the backup fails
#   - restarts only the app service (up --no-deps), waits for the health check
#     and probes the health URL
#   - if the new container is not healthy, starts the previous image again
#
# Exit codes: 0 ok or nothing to do, 1 error before any change, 2 backup
# failed (nothing changed), 3 update failed and was rolled back, 4 update
# failed and the rollback failed too.
#
# Usage: update.sh [--dry-run] [--force] [--channel TAG] [-v|--verbose]
#
# Settings come from the environment, or from a KEY=VALUE env file
# (OPSKIT_ENV_FILE, default $OPSKIT_COMPOSE_DIR/.env). The environment wins.
# The script never prints the values of the env file.

set -eu

DRY=0
FORCE=0
VERBOSE=0
CHANNEL=
PENDING=
QUIET=1

now() { date -u +%Y-%m-%dT%H:%M:%SZ; }

emit() { printf '%s %s\n' "$(now)" "$*"; }

# Lines logged before the first change are held back, so a run that finds
# nothing to do prints nothing (unless --verbose).
log() {
	if [ "$QUIET" = 1 ] && [ "$VERBOSE" != 1 ]; then
		PENDING="${PENDING}$(now) $*
"
	else
		emit "$*"
	fi
}

flush() {
	if [ -n "$PENDING" ]; then
		printf '%s' "$PENDING"
		PENDING=
	fi
	QUIET=0
}

fail() {
	code=$1
	shift
	flush
	emit "ERROR: $*" >&2
	exit "$code"
}

usage() {
	sed -n '2,24p' "$0" | sed 's/^# \{0,1\}//'
	exit "${1:-0}"
}

# load_env FILE: export KEY=VALUE lines that are not set in the environment.
# Nothing in the file is evaluated as shell code.
load_env() {
	[ -f "$1" ] || return 0
	while IFS= read -r line || [ -n "$line" ]; do
		case $line in '' | '#'*) continue ;; esac
		case $line in *=*) ;; *) continue ;; esac
		k=${line%%=*}
		v=${line#*=}
		case $k in '' | [0-9]* | *[!A-Za-z0-9_]*) continue ;; esac
		case $v in
		\"*\") v=${v#\"} v=${v%\"} ;;
		\'*\') v=${v#\'} v=${v%\'} ;;
		esac
		if eval "[ -z \"\${$k+x}\" ]"; then
			export "$k=$v"
		fi
	done <"$1"
}

while [ $# -gt 0 ]; do
	case $1 in
	--dry-run) DRY=1 ;;
	--force) FORCE=1 ;;
	-v | --verbose) VERBOSE=1 ;;
	--channel)
		[ $# -ge 2 ] || fail 1 "--channel needs a value"
		CHANNEL=$2
		shift
		;;
	-h | --help) usage 0 ;;
	*) fail 1 "unknown argument: $1" ;;
	esac
	shift
done

command -v docker >/dev/null 2>&1 || fail 1 "docker not found"

COMPOSE_DIR=${OPSKIT_COMPOSE_DIR:-$PWD}
COMPOSE_DIR=$(cd "$COMPOSE_DIR" 2>/dev/null && pwd) || fail 1 "compose directory not found: ${OPSKIT_COMPOSE_DIR:-$PWD}"
load_env "${OPSKIT_ENV_FILE:-$COMPOSE_DIR/.env}"

SERVICE=${OPSKIT_SERVICE:-}
IMAGE_REPO=${OPSKIT_IMAGE_REPO:-}
IMAGE_VAR=${OPSKIT_IMAGE_VAR:-}
TAG_VAR=${OPSKIT_TAG_VAR:-}
TAG_DEFAULT=${OPSKIT_TAG_DEFAULT:-production}
COMPOSE_FILES=${OPSKIT_COMPOSE_FILES:-docker-compose.yml}
HEALTH_URL=${OPSKIT_HEALTH_URL:-}
HEALTH_EXPECT=${OPSKIT_HEALTH_EXPECT:-}
HEALTH_TRIES=${OPSKIT_HEALTH_TRIES:-30}
HEALTH_INTERVAL=${OPSKIT_HEALTH_INTERVAL:-2}
WAIT_TIMEOUT=${OPSKIT_WAIT_TIMEOUT:-120}
SLEEP=${OPSKIT_SLEEP:-sleep}
BACKUP=${OPSKIT_BACKUP:-auto}
BACKUP_COMMAND=${OPSKIT_BACKUP_COMMAND:-}
BACKUP_FALLBACK=${OPSKIT_BACKUP_FALLBACK:-none}
BACKUP_MOUNT=${OPSKIT_BACKUP_MOUNT:-/data}
BACKUP_DIR=${OPSKIT_BACKUP_DIR:-$COMPOSE_DIR/backups}
BACKUP_KEEP=${OPSKIT_BACKUP_KEEP:-5}
LOCK_FILE=${OPSKIT_LOCK_FILE:-$COMPOSE_DIR/.opskit-update.lock}
LOCK_MODE=${OPSKIT_LOCK_MODE:-auto}

[ -n "$SERVICE" ] || fail 1 "OPSKIT_SERVICE is not set"
[ -n "$IMAGE_REPO" ] || fail 1 "OPSKIT_IMAGE_REPO is not set"
[ -n "$IMAGE_VAR" ] || fail 1 "OPSKIT_IMAGE_VAR is not set"
[ -n "$TAG_VAR" ] || fail 1 "OPSKIT_TAG_VAR is not set"
for name in "$IMAGE_VAR" "$TAG_VAR"; do
	case $name in '' | [0-9]* | *[!A-Za-z0-9_]*) fail 1 "bad variable name: $name" ;; esac
done
case $SERVICE in *[!A-Za-z0-9_.-]*) fail 1 "bad service name: $SERVICE" ;; esac
case $BACKUP in auto | none) ;; *) fail 1 "OPSKIT_BACKUP must be auto or none" ;; esac
case $BACKUP_FALLBACK in none | snapshot) ;; *) fail 1 "OPSKIT_BACKUP_FALLBACK must be none or snapshot" ;; esac
# "hub" is the shorthand for the pm2go hub backup command (consistent snapshot of the running hub, no downtime).
[ "$BACKUP_COMMAND" != hub ] || BACKUP_COMMAND="exec -T $SERVICE pm2go hub backup"
case $HEALTH_TRIES$HEALTH_INTERVAL$WAIT_TIMEOUT$BACKUP_KEEP in *[!0-9]*) fail 1 "numeric setting is not a number" ;; esac

if [ -n "$CHANNEL" ]; then
	TAG=$CHANNEL
else
	eval "TAG=\${$TAG_VAR:-}"
	[ -n "$TAG" ] || TAG=$TAG_DEFAULT
fi
case $TAG in '' | *[!A-Za-z0-9._-]*) fail 1 "bad image tag: $TAG" ;; esac
NEW_REF="$IMAGE_REPO:$TAG"
# Compose reads the image from IMAGE_VAR (see the compose file), so the
# update and the rollback pick the image through the same variable.
export "$TAG_VAR=$TAG"
export "$IMAGE_VAR=$NEW_REF"

FILE_ARGS=
for f in $COMPOSE_FILES; do
	case $f in /*) FILE_ARGS="$FILE_ARGS -f $f" ;; *) FILE_ARGS="$FILE_ARGS -f $COMPOSE_DIR/$f" ;; esac
done

dc() {
	# shellcheck disable=SC2086
	docker compose --project-directory "$COMPOSE_DIR" $FILE_ARGS "$@"
}

mutate() {
	if [ "$DRY" = 1 ]; then
		shift
		log "dry-run: would run: docker compose $*"
		return 0
	fi
	"$@"
}

short() { printf '%s' "${1#sha256:}" | cut -c1-12; }

# ---- lock -----------------------------------------------------------------
LOCK_DIR=
# shellcheck disable=SC2317,SC2329  # called through the EXIT trap
cleanup() {
	if [ -n "$LOCK_DIR" ]; then
		rm -rf "${LOCK_DIR:?}"
	fi
}
trap cleanup EXIT
trap 'exit 1' INT TERM

if [ "$LOCK_MODE" = auto ]; then
	if command -v flock >/dev/null 2>&1; then LOCK_MODE="flock"; else LOCK_MODE="mkdir"; fi
fi
case $LOCK_MODE in
flock)
	exec 9>"$LOCK_FILE" || fail 1 "cannot open lock file $LOCK_FILE"
	if ! flock -n 9; then
		log "another update is running, nothing to do"
		exit 0
	fi
	;;
mkdir)
	d="$LOCK_FILE.d"
	if ! mkdir "$d" 2>/dev/null; then
		holder=$(cat "$d/pid" 2>/dev/null || true)
		if [ -n "$holder" ] && kill -0 "$holder" 2>/dev/null; then
			log "another update is running (pid $holder), nothing to do"
			exit 0
		fi
		log "removing stale lock of pid ${holder:-unknown}"
		rm -rf "${d:?}"
		mkdir "$d" 2>/dev/null || {
			log "another update is running, nothing to do"
			exit 0
		}
	fi
	LOCK_DIR=$d
	printf '%s\n' "$$" >"$d/pid"
	;;
*) fail 1 "OPSKIT_LOCK_MODE must be auto, flock or mkdir" ;;
esac

# ---- what runs now --------------------------------------------------------
log "service $SERVICE, image $NEW_REF"
CID=$(dc ps -q "$SERVICE" 2>/dev/null | sed -n 1p || true)
OLD_ID=
if [ -n "$CID" ]; then
	OLD_ID=$(docker inspect --format '{{.Image}}' "$CID") || fail 1 "cannot inspect container $CID"
	log "running image $(short "$OLD_ID")"
else
	log "service $SERVICE is not running"
fi

# ---- pull -----------------------------------------------------------------
NEW_ID=
if [ "$DRY" = 1 ]; then
	log "dry-run: would run: docker compose pull --quiet $SERVICE"
else
	if ! out=$(dc pull --quiet "$SERVICE" 2>&1); then
		fail 1 "pull failed: $out"
	fi
	NEW_ID=$(docker image inspect --format '{{.Id}}' "$NEW_REF") || fail 1 "cannot inspect pulled image $NEW_REF"
	log "pulled image $(short "$NEW_ID")"
	if [ -n "$OLD_ID" ] && [ "$OLD_ID" = "$NEW_ID" ] && [ "$FORCE" != 1 ]; then
		log "image did not change, nothing to do"
		exit 0
	fi
fi

flush
if [ "$DRY" = 1 ]; then
	log "dry-run: the image is compared after the pull; the steps below are what an update runs"
else
	if [ -n "$OLD_ID" ]; then old_s=$(short "$OLD_ID"); else old_s=none; fi
	log "image change: $old_s -> $(short "$NEW_ID")"
fi

# ---- backup ---------------------------------------------------------------
BACKUP_FILE=
if [ -z "$CID" ]; then
	log "backup skipped: the service was not running"
elif [ "$BACKUP" = none ]; then
	log "backup skipped: OPSKIT_BACKUP=none"
else
	SNAPSHOT=0
	if [ -n "$BACKUP_COMMAND" ]; then
		log "backup: docker compose $BACKUP_COMMAND"
		if [ "$DRY" = 1 ]; then
			log "dry-run: would run: docker compose $BACKUP_COMMAND"
		else
			# shellcheck disable=SC2086
			if out=$(dc $BACKUP_COMMAND); then
				log "backup done: $(printf '%s\n' "$out" | sed -n 1p)"
			elif [ "$BACKUP_FALLBACK" = snapshot ]; then
				log "backup command failed (an image older than the command?), using the volume snapshot fallback"
				SNAPSHOT=1
			else
				fail 2 "backup command failed, update aborted, nothing changed"
			fi
		fi
	else
		SNAPSHOT=1
		log "backup: OPSKIT_BACKUP_COMMAND is not set, using the volume snapshot fallback (the service is stopped for the copy)"
	fi
fi
if [ "${SNAPSHOT:-0}" = 1 ]; then
	VOL=$(docker inspect --format "{{range .Mounts}}{{if eq .Destination \"$BACKUP_MOUNT\"}}{{.Name}}{{end}}{{end}}" "$CID") || VOL=
	[ -n "$VOL" ] || fail 2 "backup failed: no named volume mounted at $BACKUP_MOUNT, update aborted, nothing changed"
	BACKUP_FILE="$SERVICE-$(date -u +%Y%m%dT%H%M%SZ)-$(short "$OLD_ID").tgz"
	if [ "$DRY" = 1 ]; then
		log "dry-run: would run: docker compose stop $SERVICE, then tar volume $VOL into $BACKUP_DIR/$BACKUP_FILE"
	else
		mkdir -p "$BACKUP_DIR" || fail 2 "backup failed: cannot create $BACKUP_DIR, update aborted, nothing changed"
		dc stop "$SERVICE" >/dev/null || fail 2 "backup failed: cannot stop $SERVICE, update aborted"
		if ! docker run --rm --user 0 --network none --entrypoint tar \
			-v "$VOL:$BACKUP_MOUNT:ro" -v "$BACKUP_DIR:/backup" "$OLD_ID" \
			czf "/backup/$BACKUP_FILE" -C "$BACKUP_MOUNT" .; then
			rm -f "${BACKUP_DIR:?}/${BACKUP_FILE:?}"
			dc start "$SERVICE" >/dev/null || true
			fail 2 "backup failed, update aborted, the previous service was started again"
		fi
		log "backup written to $BACKUP_DIR/$BACKUP_FILE"
		# Names sort by time; keep the newest BACKUP_KEEP.
		total=0
		for f in "$BACKUP_DIR/$SERVICE"-*.tgz; do [ -e "$f" ] && total=$((total + 1)); done
		drop=$((total - BACKUP_KEEP))
		for f in "$BACKUP_DIR/$SERVICE"-*.tgz; do
			[ "$drop" -gt 0 ] || break
			[ -e "$f" ] || continue
			rm -f "${f:?}"
			drop=$((drop - 1))
		done
	fi
fi

# ---- health probe ---------------------------------------------------------
healthy() {
	[ -n "$HEALTH_URL" ] || return 0
	n=0
	while [ "$n" -lt "$HEALTH_TRIES" ]; do
		if body=$(curl -fsS --max-time 5 "$HEALTH_URL" 2>/dev/null); then
			if [ -z "$HEALTH_EXPECT" ] || [ "$body" = "$HEALTH_EXPECT" ]; then
				return 0
			fi
		fi
		n=$((n + 1))
		"$SLEEP" "$HEALTH_INTERVAL"
	done
	return 1
}

# ---- start the new image --------------------------------------------------
FORCE_ARG=
[ "$FORCE" != 1 ] || FORCE_ARG=--force-recreate
log "starting $SERVICE only (up --no-deps --wait)"
ok=1
# shellcheck disable=SC2086
mutate dc up -d --no-deps --pull never --wait --wait-timeout "$WAIT_TIMEOUT" $FORCE_ARG "$SERVICE" || ok=0
if [ "$ok" = 1 ] && [ "$DRY" != 1 ]; then
	log "probing ${HEALTH_URL:-(no health URL set)}"
	healthy || ok=0
fi

if [ "$ok" = 1 ]; then
	if [ "$DRY" = 1 ]; then
		log "dry-run: would verify health and roll back to ${OLD_ID:-nothing} if it fails"
		exit 0
	fi
	log "updated $SERVICE to $(short "$NEW_ID")"
	exit 0
fi

# ---- rollback -------------------------------------------------------------
log "new container is not healthy"
if [ -z "$OLD_ID" ]; then
	fail 3 "update failed and there is no previous image to roll back to"
fi
log "rolling back to image $(short "$OLD_ID")"
export "$IMAGE_VAR=$OLD_ID"
if dc up -d --no-deps --pull never --force-recreate --wait --wait-timeout "$WAIT_TIMEOUT" "$SERVICE" && healthy; then
	log "rollback done: running image $(short "$OLD_ID")"
	[ -z "$BACKUP_FILE" ] || log "if the previous version cannot open its data after a schema change, restore $BACKUP_DIR/$BACKUP_FILE"
	fail 3 "update to $(short "$NEW_ID") failed, rolled back to $(short "$OLD_ID")"
fi
fail 4 "update failed and the rollback to $(short "$OLD_ID") failed too, fix $SERVICE by hand${BACKUP_FILE:+ (backup: $BACKUP_DIR/$BACKUP_FILE)}"
