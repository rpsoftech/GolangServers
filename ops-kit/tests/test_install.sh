#!/bin/sh
# Tests for systemd/install.sh with a fake systemctl on PATH.
# shellcheck source=/dev/null
. "$(dirname "$0")/lib.sh"

INSTALL=$KIT/systemd/install.sh

new_case "installs the hub update units"
env -i PATH="$PATH" FAKE_DIR="$FAKE_DIR" FAKE_LOG="$FAKE_LOG" \
	sh "$INSTALL" --unit-dir "$T/units" --deploy-dir /opt/pm2go-hub/deploy --env-file /etc/pm2go-hub.env update >"$T/out" 2>"$T/err"
assert_eq "exit code" 0 "$?"
assert_has "service" "$T/units/pm2go-hub-update.service" "ExecStart=/opt/pm2go-hub/deploy/update.sh --channel staging"
assert_has "timer" "$T/units/pm2go-hub-update.timer" "Persistent=true"
assert_has "timer jitter" "$T/units/pm2go-hub-update.timer" "RandomizedDelaySec="
assert_has "reload" "$FAKE_LOG" "systemctl daemon-reload"
assert_has "enable" "$FAKE_LOG" "systemctl enable --now pm2go-hub-update.timer"
assert_lacks "no placeholder left" "$T/units/pm2go-hub-update.service" "@"

new_case "installs the watchdog units"
env -i PATH="$PATH" FAKE_DIR="$FAKE_DIR" FAKE_LOG="$FAKE_LOG" \
	sh "$INSTALL" --unit-dir "$T/units" --watchdog-dir /opt/opskit/watchdog --env-file /etc/opskit/watchdog.env watchdog >"$T/out" 2>"$T/err"
assert_eq "exit code" 0 "$?"
assert_has "service" "$T/units/opskit-watchdog.service" "ExecStart=/opt/opskit/watchdog/watchdog.sh --env-file /etc/opskit/watchdog.env"
assert_has "enable" "$FAKE_LOG" "systemctl enable --now opskit-watchdog.timer"

new_case "dry run writes nothing"
env -i PATH="$PATH" FAKE_DIR="$FAKE_DIR" FAKE_LOG="$FAKE_LOG" \
	sh "$INSTALL" --unit-dir "$T/units" --dry-run update >"$T/out" 2>"$T/err"
if [ ! -e "$T/units" ]; then pass; else fail "no unit directory created"; fi
assert_lacks "no systemctl" "$FAKE_LOG" "systemctl"

new_case "uninstall"
mkdir -p "$T/units"
: >"$T/units/pm2go-hub-update.service"
: >"$T/units/pm2go-hub-update.timer"
env -i PATH="$PATH" FAKE_DIR="$FAKE_DIR" FAKE_LOG="$FAKE_LOG" \
	sh "$INSTALL" --unit-dir "$T/units" --uninstall update >"$T/out" 2>"$T/err"
assert_has "disable" "$FAKE_LOG" "systemctl disable --now pm2go-hub-update.timer"
if [ ! -e "$T/units/pm2go-hub-update.timer" ]; then pass; else fail "timer removed"; fi

summary
