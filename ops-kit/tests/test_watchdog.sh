#!/bin/sh
# Tests for watchdog/watchdog.sh with fake docker, curl, df and free on PATH.
# shellcheck source=/dev/null
. "$(dirname "$0")/lib.sh"

WATCHDOG=$KIT/watchdog/watchdog.sh
TOKEN=123456:SECRET-token-value

setup_wd() {
	echo 40 >"$FAKE_DIR/df_used"
	echo 800 >"$FAKE_DIR/mem_avail"
	printf 'hub|running|Up 3 hours (healthy)\ncaddy|running|Up 3 hours\n' >"$FAKE_DIR/docker_ps"
	NOW=1000000
	EXTRA=
}

# run_wd ARGS...: one watchdog run at time $NOW in a clean environment.
run_wd() {
	# shellcheck disable=SC2086
	env -i PATH="$PATH" HOME="$T" FAKE_DIR="$FAKE_DIR" FAKE_LOG="$FAKE_LOG" \
		WD_NAME=testbox WD_STATE_FILE="$T/state" WD_TELEGRAM_TOKEN="$TOKEN" WD_TELEGRAM_CHAT=-100123 \
		WD_HEALTH_URLS=http://127.0.0.1:8080/healthz WD_REMIND_HOURS=6 WD_NOW="$NOW" $EXTRA \
		sh "$WATCHDOG" --env-file "$T/none.env" "$@" >"$T/out" 2>"$T/err"
	RC=$?
}

count_sent() { if [ -f "$FAKE_DIR/sent.log" ]; then wc -l <"$FAKE_DIR/sent.log" | tr -d ' '; else echo 0; fi; }

new_case "all fine is quiet"
setup_wd
run_wd
assert_eq "exit code" 0 "$RC"
assert_empty "stdout" "$T/out"
assert_empty "stderr" "$T/err"
assert_eq "no message" 0 "$(count_sent)"
assert_empty "state" "$T/state"

new_case "disk problem: one message, dedupe, reminder, escalation, recovery"
setup_wd
echo 85 >"$FAKE_DIR/df_used"
run_wd
assert_eq "exit code" 0 "$RC"
assert_eq "one message" 1 "$(count_sent)"
assert_has "level" "$FAKE_DIR/sent.log" "[WARNING] testbox: disk / is 85% used"
NOW=$((NOW + 300))
run_wd
assert_eq "same problem is not repeated" 1 "$(count_sent)"
NOW=$((NOW + 7 * 3600))
run_wd
assert_eq "reminder after 6 hours" 2 "$(count_sent)"
assert_has "reminder text" "$FAKE_DIR/sent.log" "reminder: failing for 7h"
NOW=$((NOW + 60))
echo 95 >"$FAKE_DIR/df_used"
run_wd
assert_eq "escalation" 3 "$(count_sent)"
assert_has "escalation text" "$FAKE_DIR/sent.log" "[CRITICAL] testbox: disk / is 95% used (critical at 90%) (was warning)"
NOW=$((NOW + 60))
echo 30 >"$FAKE_DIR/df_used"
run_wd
assert_eq "recovery message" 4 "$(count_sent)"
assert_has "recovery text" "$FAKE_DIR/sent.log" "[RECOVERED] testbox:"
assert_empty "state cleared" "$T/state"
NOW=$((NOW + 60))
run_wd
assert_eq "quiet again" 4 "$(count_sent)"

new_case "two problems give two messages"
setup_wd
echo 95 >"$FAKE_DIR/df_used"
echo 3 >"$FAKE_DIR/mem_avail"
run_wd
assert_eq "one message per problem" 2 "$(count_sent)"
assert_has "memory" "$FAKE_DIR/sent.log" "memory available is 0%"
echo 800 >"$FAKE_DIR/mem_avail"
NOW=$((NOW + 60))
run_wd
assert_eq "only the memory recovery is new" 3 "$(count_sent)"

new_case "stopped and unhealthy containers"
setup_wd
printf 'hub|running|Up 1 minute (unhealthy)\ncaddy|exited|Exited (1) 2 minutes ago\nold|exited|Exited (0) 1 day ago\n' >"$FAKE_DIR/docker_ps"
EXTRA="WD_CONTAINERS_IGNORE=old"
run_wd
assert_eq "two messages" 2 "$(count_sent)"
assert_has "unhealthy" "$FAKE_DIR/sent.log" "container hub is unhealthy"
assert_has "stopped" "$FAKE_DIR/sent.log" "container caddy is exited"
assert_lacks "ignored" "$FAKE_DIR/sent.log" "container old"

new_case "health URL failure"
setup_wd
echo http://127.0.0.1:8080/healthz >"$FAKE_DIR/health_fail_urls"
run_wd
assert_eq "one message" 1 "$(count_sent)"
assert_has "text" "$FAKE_DIR/sent.log" "health check http://127.0.0.1:8080/healthz failed"

new_case "token never on the command line"
setup_wd
echo 95 >"$FAKE_DIR/df_used"
run_wd
assert_lacks "not in curl arguments" "$FAKE_LOG" "SECRET-token-value"
assert_has "handed over on stdin" "$FAKE_DIR/curl_stdin.log" "SECRET-token-value"
assert_lacks "not in stdout" "$T/out" "SECRET-token-value"
assert_lacks "not in stderr" "$T/err" "SECRET-token-value"
assert_has "chat id sent" "$FAKE_LOG" "chat_id=-100123"

new_case "settings from an env file"
setup_wd
printf 'WD_NAME=filebox\nWD_TELEGRAM_TOKEN=999:from-file\nWD_TELEGRAM_CHAT=42\n' >"$T/wd.env"
echo 95 >"$FAKE_DIR/df_used"
env -i PATH="$PATH" HOME="$T" FAKE_DIR="$FAKE_DIR" FAKE_LOG="$FAKE_LOG" WD_STATE_FILE="$T/state" WD_NOW=1 \
	sh "$WATCHDOG" --env-file "$T/wd.env" >"$T/out" 2>"$T/err"
assert_has "name from file" "$FAKE_DIR/sent.log" "[CRITICAL] filebox:"
assert_has "token from file" "$FAKE_DIR/curl_stdin.log" "bot999:from-file"

new_case "--test sends a test message and leaves the state alone"
setup_wd
echo 95 >"$FAKE_DIR/df_used"
run_wd --test
assert_eq "exit code" 0 "$RC"
assert_has "test message" "$FAKE_DIR/sent.log" "[TEST] testbox: watchdog test message"
assert_eq "only the test message" 1 "$(count_sent)"
if [ ! -e "$T/state" ]; then pass; else fail "state untouched"; fi

new_case "json webhook"
setup_wd
EXTRA="WD_TELEGRAM_TOKEN= WD_TELEGRAM_CHAT= WD_WEBHOOK_URL=https://hooks.example.test/x?key=webhook-secret"
echo 95 >"$FAKE_DIR/df_used"
run_wd
assert_has "server" "$FAKE_DIR/sent.log" '"server":"testbox"'
assert_has "level" "$FAKE_DIR/sent.log" '"level":"critical"'
assert_has "status" "$FAKE_DIR/sent.log" '"status":"critical"'
assert_has "message" "$FAKE_DIR/sent.log" '"key":"disk:/"'
assert_lacks "url not on the command line" "$FAKE_LOG" "webhook-secret"
assert_has "url on stdin" "$FAKE_DIR/curl_stdin.log" "webhook-secret"

new_case "failed delivery is retried on the next run"
setup_wd
echo 95 >"$FAKE_DIR/df_used"
: >"$FAKE_DIR/notify_fail"
run_wd
assert_eq "exit code" 1 "$RC"
assert_eq "nothing delivered" 0 "$(count_sent)"
rm -f "${FAKE_DIR:?}/notify_fail"
NOW=$((NOW + 60))
run_wd
assert_eq "exit code" 0 "$RC"
assert_eq "delivered now" 1 "$(count_sent)"

new_case "no notifier configured"
setup_wd
EXTRA="WD_TELEGRAM_TOKEN= WD_TELEGRAM_CHAT="
run_wd
assert_eq "exit code" 1 "$RC"
assert_has "message" "$T/err" "no notifier configured"

new_case "dry run prints and does not record"
setup_wd
echo 95 >"$FAKE_DIR/df_used"
run_wd --dry-run
assert_has "printed" "$T/out" "[CRITICAL] testbox: disk / is 95% used"
assert_eq "nothing sent" 0 "$(count_sent)"
assert_empty "state" "$T/state"

summary
