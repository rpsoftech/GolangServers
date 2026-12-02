#!/bin/sh
# Tests for deploy/update.sh with fake docker, curl and flock on PATH.
# shellcheck source=/dev/null
. "$(dirname "$0")/lib.sh"

UPDATE=$KIT/deploy/update.sh

# setup_update: a running service with image aaa and a registry that has bbb.
setup_update() {
	echo c1 >"$FAKE_DIR/container_id"
	echo sha256:aaaaaaaaaaaa0000 >"$FAKE_DIR/running_image"
	echo sha256:bbbbbbbbbbbb1111 >"$FAKE_DIR/pulled_id"
	echo pm2go-hub-data >"$FAKE_DIR/volume"
	EXTRA=
}

# run_update ARGS...: run the script in a clean environment.
run_update() {
	# shellcheck disable=SC2086
	env -i PATH="$PATH" HOME="$T" FAKE_DIR="$FAKE_DIR" FAKE_LOG="$FAKE_LOG" \
		OPSKIT_COMPOSE_DIR="$T/compose" OPSKIT_SERVICE=hub \
		OPSKIT_IMAGE_REPO=example.test/hub OPSKIT_IMAGE_VAR=PM2GO_IMAGE \
		OPSKIT_TAG_VAR=PM2GO_IMAGE_TAG OPSKIT_COMPOSE_FILES="docker-compose.yml docker-compose.hardened.yml" \
		OPSKIT_HEALTH_URL=http://127.0.0.1:8080/healthz OPSKIT_HEALTH_EXPECT=ok \
		OPSKIT_SLEEP=true OPSKIT_HEALTH_TRIES=3 OPSKIT_BACKUP_DIR="$T/backups" \
		OPSKIT_LOCK_FILE="$T/lock" $EXTRA \
		sh "$UPDATE" "$@" >"$T/out" 2>"$T/err"
	RC=$?
}

UP='up -d --no-deps --pull never --wait --wait-timeout 120 hub'

# 1. nothing changed: quiet, no restart, no backup
new_case "no change is a quiet no-op"
setup_update
echo sha256:aaaaaaaaaaaa0000 >"$FAKE_DIR/pulled_id"
run_update
assert_eq "exit code" 0 "$RC"
assert_empty "stdout" "$T/out"
assert_empty "stderr" "$T/err"
assert_lacks "no restart" "$FAKE_LOG" " up "
assert_lacks "no stop" "$FAKE_LOG" " stop "
assert_lacks "no backup" "$FAKE_LOG" "docker run"
assert_has "pulled the app service only" "$FAKE_LOG" "pull --quiet hub"
run_update -v
assert_has "verbose says why" "$T/out" "image did not change"

# 2. change, healthy: backup first, then only the app service restarts
new_case "healthy update with backup"
setup_update
run_update
assert_eq "exit code" 0 "$RC"
assert_has "restart command" "$FAKE_LOG" "$UP"
assert_has "backup uses the volume" "$FAKE_LOG" "-v pm2go-hub-data:/data:ro"
assert_before "stop, backup, start" "$FAKE_LOG" " stop hub" "docker run"
assert_before "backup before restart" "$FAKE_LOG" "docker run" "$UP"
assert_eq "new image runs" "sha256:bbbbbbbbbbbb1111" "$(cat "$FAKE_DIR/running_image")"
assert_eq "one backup file" 1 "$(find "$T/backups" -name 'hub-*.tgz' | wc -l | tr -d ' ')"
assert_has "log says fallback" "$T/out" "volume snapshot fallback"
assert_has "log says updated" "$T/out" "updated hub to bbbbbbbbbbbb"
assert_has "log has timestamps" "$T/out" "Z image change: aaaaaaaaaaaa -> bbbbbbbbbbbb"

# 3. backup failure aborts, old service is started again
new_case "backup failure aborts the update"
setup_update
: >"$FAKE_DIR/backup_fail"
run_update
assert_eq "exit code" 2 "$RC"
assert_lacks "no restart" "$FAKE_LOG" " up "
assert_has "old service started again" "$FAKE_LOG" " start hub"
assert_has "message" "$T/err" "backup failed, update aborted"
assert_eq "old image still runs" "sha256:aaaaaaaaaaaa0000" "$(cat "$FAKE_DIR/running_image")"

# 3b. hub backup command replaces the fallback; its failure aborts too
new_case "backup command is used and aborts on failure"
setup_update
EXTRA="OPSKIT_BACKUP_COMMAND=exec"
run_update
assert_eq "exit code" 0 "$RC"
assert_has "hub backup call" "$FAKE_LOG" " exec"
assert_lacks "no volume snapshot" "$FAKE_LOG" "docker run"
assert_lacks "no stop" "$FAKE_LOG" " stop "
new_case "backup command failure"
setup_update
EXTRA="OPSKIT_BACKUP_COMMAND=exec"
: >"$FAKE_DIR/backup_cmd_fail"
run_update
assert_eq "exit code" 2 "$RC"
assert_lacks "no restart" "$FAKE_LOG" " up "

# 3c. "hub" shorthand runs pm2go hub backup inside the service, no stop, no volume snapshot
new_case "hub backup shorthand"
setup_update
EXTRA="OPSKIT_BACKUP_COMMAND=hub"
run_update
assert_eq "exit code" 0 "$RC"
assert_has "hub backup call" "$FAKE_LOG" " exec -T hub pm2go hub backup"
assert_lacks "no volume snapshot" "$FAKE_LOG" "docker run"
assert_lacks "no stop" "$FAKE_LOG" " stop "
assert_before "backup before restart" "$FAKE_LOG" " exec -T hub pm2go hub backup" "$UP"

# 3d. an image without the command: abort by default, snapshot only when asked
new_case "hub backup shorthand failure aborts"
setup_update
EXTRA="OPSKIT_BACKUP_COMMAND=hub"
: >"$FAKE_DIR/backup_cmd_fail"
run_update
assert_eq "exit code" 2 "$RC"
assert_lacks "no volume snapshot" "$FAKE_LOG" "docker run"
assert_lacks "no restart" "$FAKE_LOG" " up "
new_case "hub backup failure falls back to the volume snapshot when asked"
setup_update
EXTRA="OPSKIT_BACKUP_COMMAND=hub OPSKIT_BACKUP_FALLBACK=snapshot"
: >"$FAKE_DIR/backup_cmd_fail"
run_update
assert_eq "exit code" 0 "$RC"
assert_has "command tried first" "$FAKE_LOG" " exec -T hub pm2go hub backup"
assert_has "snapshot used" "$FAKE_LOG" "docker run"
assert_before "command before snapshot" "$FAKE_LOG" " exec -T hub pm2go hub backup" "docker run"
assert_eq "one snapshot file" 1 "$(find "$T/backups" -name 'hub-*.tgz' | wc -l | tr -d ' ')"

# 4. new image unhealthy: roll back to the previous image
new_case "unhealthy new image rolls back"
setup_update
echo sha256:bbbbbbbbbbbb1111 >"$FAKE_DIR/bad_image"
run_update
assert_eq "exit code" 3 "$RC"
assert_has "new image tried" "$FAKE_LOG" "env image=example.test/hub:production"
assert_has "rollback by image id" "$FAKE_LOG" "env image=sha256:aaaaaaaaaaaa0000"
assert_eq "old image runs again" "sha256:aaaaaaaaaaaa0000" "$(cat "$FAKE_DIR/running_image")"
assert_has "reported" "$T/err" "rolled back to aaaaaaaaaaaa"
assert_has "mentions the backup" "$T/out" "restore"

new_case "up failure rolls back"
setup_update
: >"$FAKE_DIR/up_fail"
run_update
assert_eq "exit code" 3 "$RC"
assert_eq "old image runs" "sha256:aaaaaaaaaaaa0000" "$(cat "$FAKE_DIR/running_image")"

new_case "failed rollback is reported"
setup_update
: >"$FAKE_DIR/up_fail"
: >"$FAKE_DIR/up_fail_rollback"
run_update
assert_eq "exit code" 4 "$RC"
assert_has "message" "$T/err" "rollback to aaaaaaaaaaaa failed"

# 5. lock
new_case "flock held by another run"
setup_update
: >"$FAKE_DIR/flock_busy"
run_update
assert_eq "exit code" 0 "$RC"
assert_lacks "no docker call" "$FAKE_LOG" "docker "
run_update -v
assert_has "says why" "$T/out" "another update is running"

new_case "mkdir lock held by a live pid"
setup_update
EXTRA="OPSKIT_LOCK_MODE=mkdir"
mkdir "$T/lock.d"
sleep 30 &
HOLDER=$!
echo "$HOLDER" >"$T/lock.d/pid"
run_update
kill "$HOLDER" 2>/dev/null
wait "$HOLDER" 2>/dev/null
assert_eq "exit code" 0 "$RC"
assert_lacks "no docker call" "$FAKE_LOG" "docker "

new_case "mkdir lock with a stale pid is replaced"
setup_update
EXTRA="OPSKIT_LOCK_MODE=mkdir"
mkdir "$T/lock.d"
echo 999999 >"$T/lock.d/pid"
run_update
assert_eq "exit code" 0 "$RC"
assert_has "update ran" "$FAKE_LOG" "$UP"
assert_has "stale lock reported" "$T/out" "stale lock"
if [ ! -d "$T/lock.d" ]; then pass; else fail "lock released"; fi

# 6. only the app service is touched: every docker call is on the allow list
new_case "only allowed docker commands"
setup_update
run_update
assert_eq "exit code" 0 "$RC"
bad=
while IFS= read -r line; do
	case $line in
	"  env "* | "flock -n 9" | "curl -fsS --max-time 5 http://127.0.0.1:8080/healthz") continue ;;
	"docker compose --project-directory "*" -f "*"docker-compose.yml -f "*"docker-compose.hardened.yml "*)
		rest=${line#*docker-compose.hardened.yml }
		case $rest in
		"ps -q hub" | "pull --quiet hub" | "stop hub" | "start hub" | "$UP") ;;
		*) bad="$bad|$line" ;;
		esac
		;;
	"docker inspect --format "*) ;;
	"docker image inspect --format {{.Id}} example.test/hub:production") ;;
	"docker run --rm --user 0 --network none --entrypoint tar -v pm2go-hub-data:/data:ro -v "*":/backup sha256:aaaaaaaaaaaa0000 czf /backup/hub-"*".tgz -C /data .") ;;
	*) bad="$bad|$line" ;;
	esac
done <"$FAKE_LOG"
assert_eq "unexpected docker commands" "" "$bad"
assert_lacks "never down" "$FAKE_LOG" " down"
assert_lacks "never rm" "$FAKE_LOG" " rm "
assert_lacks "never volume" "$FAKE_LOG" "docker volume"

# 7. options
new_case "dry run changes nothing"
setup_update
run_update --dry-run
assert_eq "exit code" 0 "$RC"
assert_lacks "no pull" "$FAKE_LOG" " pull "
assert_lacks "no up" "$FAKE_LOG" " up "
assert_lacks "no stop" "$FAKE_LOG" " stop "
assert_lacks "no backup" "$FAKE_LOG" "docker run"
assert_has "plans the restart" "$T/out" "dry-run: would run: docker compose up -d --no-deps"
assert_eq "old image runs" "sha256:aaaaaaaaaaaa0000" "$(cat "$FAKE_DIR/running_image")"

new_case "force restarts an unchanged image"
setup_update
echo sha256:aaaaaaaaaaaa0000 >"$FAKE_DIR/pulled_id"
run_update --force
assert_eq "exit code" 0 "$RC"
assert_has "recreate" "$FAKE_LOG" "--force-recreate hub"

new_case "channel selects the tag"
setup_update
run_update --channel staging
assert_eq "exit code" 0 "$RC"
assert_has "pulled staging" "$FAKE_LOG" "image inspect --format {{.Id}} example.test/hub:staging"
assert_has "compose gets the image" "$FAKE_LOG" "env image=example.test/hub:staging"

new_case "tag from the env file, secrets stay out of the output"
setup_update
printf 'PM2GO_IMAGE_TAG=1.4.0\nPM2GO_TELEGRAM_TOKEN="super-secret-value"\n# comment\n' >"$T/compose/.env"
run_update -v
assert_eq "exit code" 0 "$RC"
assert_has "tag from .env" "$FAKE_LOG" "env image=example.test/hub:1.4.0"
assert_lacks "no secret in stdout" "$T/out" "super-secret-value"
assert_lacks "no secret in stderr" "$T/err" "super-secret-value"
assert_lacks "no secret in commands" "$FAKE_LOG" "super-secret-value"

new_case "first deploy: nothing running, no backup"
setup_update
: >"$FAKE_DIR/container_id"
run_update
assert_eq "exit code" 0 "$RC"
assert_has "started" "$FAKE_LOG" "$UP"
assert_lacks "no backup" "$FAKE_LOG" "docker run"
assert_has "says so" "$T/out" "backup skipped"

new_case "pull failure changes nothing"
setup_update
: >"$FAKE_DIR/pull_fail"
run_update
assert_eq "exit code" 1 "$RC"
assert_lacks "no restart" "$FAKE_LOG" " up "
assert_has "message" "$T/err" "pull failed"

new_case "backup retention keeps the newest"
setup_update
for d in 20200101T000000Z 20200102T000000Z 20200103T000000Z; do : >"$T/backups/hub-$d-x.tgz"; done
EXTRA="OPSKIT_BACKUP_KEEP=2"
run_update
assert_eq "exit code" 0 "$RC"
assert_eq "two backups left" 2 "$(find "$T/backups" -name 'hub-*.tgz' | wc -l | tr -d ' ')"
if [ ! -e "$T/backups/hub-20200101T000000Z-x.tgz" ]; then pass; else fail "oldest removed"; fi

new_case "bad settings are refused before any docker call"
setup_update
EXTRA="OPSKIT_SERVICE=hub;rm"
run_update
assert_eq "exit code" 1 "$RC"

summary
