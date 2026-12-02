#!/bin/sh
# ops-kit: install (or remove) the systemd units of the kit.
#
# Usage:
#   install.sh [options] update      timer that runs <deploy dir>/update.sh --channel staging
#   install.sh [options] watchdog    timer that runs the host watchdog every minute
#
# Options:
#   --deploy-dir DIR     directory with update.sh (required for "update")
#   --watchdog-dir DIR   directory with watchdog.sh (default: ../watchdog of this script)
#   --env-file FILE      watchdog settings file (default /etc/opskit/watchdog.env)
#   --unit-dir DIR       where the units go (default /etc/systemd/system)
#   --uninstall          disable the timer and remove the units
#   --dry-run            print what would happen, change nothing
#
# Run as root. The units are copied with the paths filled in, so editing the
# kit later does not change an installed unit until you run this again.

set -eu

HERE=$(cd "$(dirname "$0")" && pwd)
UNIT_DIR=/etc/systemd/system
DEPLOY_DIR=
WATCHDOG_DIR=$(cd "$HERE/../watchdog" 2>/dev/null && pwd || echo "")
ENV_FILE=/etc/opskit/watchdog.env
UNINSTALL=0
DRY=0
WHAT=

die() {
	echo "install.sh: $*" >&2
	exit 1
}

while [ $# -gt 0 ]; do
	case $1 in
	--deploy-dir) [ $# -ge 2 ] || die "--deploy-dir needs a value"; DEPLOY_DIR=$2; shift ;;
	--watchdog-dir) [ $# -ge 2 ] || die "--watchdog-dir needs a value"; WATCHDOG_DIR=$2; shift ;;
	--env-file) [ $# -ge 2 ] || die "--env-file needs a value"; ENV_FILE=$2; shift ;;
	--unit-dir) [ $# -ge 2 ] || die "--unit-dir needs a value"; UNIT_DIR=$2; shift ;;
	--uninstall) UNINSTALL=1 ;;
	--dry-run) DRY=1 ;;
	-h | --help)
		sed -n '2,19p' "$0" | sed 's/^# \{0,1\}//'
		exit 0
		;;
	update | watchdog) WHAT=$1 ;;
	*) die "unknown argument: $1" ;;
	esac
	shift
done
[ -n "$WHAT" ] || die "say what to install: update or watchdog"

case $WHAT in
update)
	NAME=pm2go-hub-update
	[ "$UNINSTALL" = 1 ] || [ -n "$DEPLOY_DIR" ] || die "--deploy-dir is required for update"
	;;
watchdog)
	NAME=opskit-watchdog
	[ "$UNINSTALL" = 1 ] || [ -n "$WATCHDOG_DIR" ] || die "--watchdog-dir is required"
	;;
esac

run() {
	if [ "$DRY" = 1 ]; then
		echo "dry-run: $*"
	else
		"$@"
	fi
}

# fill SRC DST: copy a unit and replace the @placeholders@. | is not allowed
# in the values, it is the sed delimiter.
fill() {
	case $DEPLOY_DIR$WATCHDOG_DIR$ENV_FILE in *'|'*) die "paths must not contain |" ;; esac
	if [ "$DRY" = 1 ]; then
		echo "dry-run: write $2"
		return 0
	fi
	sed -e "s|@DEPLOY_DIR@|$DEPLOY_DIR|g" -e "s|@WATCHDOG_DIR@|$WATCHDOG_DIR|g" -e "s|@ENV_FILE@|$ENV_FILE|g" "$1" >"$2"
	chmod 0644 "$2"
}

if [ "$UNINSTALL" = 1 ]; then
	run systemctl disable --now "$NAME.timer" || true
	for ext in timer service; do
		if [ "$DRY" = 1 ]; then
			echo "dry-run: remove $UNIT_DIR/$NAME.$ext"
		else
			rm -f "${UNIT_DIR:?}/$NAME.$ext"
		fi
	done
	run systemctl daemon-reload
	exit 0
fi

if [ "$WHAT" = watchdog ] && [ ! -f "$ENV_FILE" ]; then
	echo "note: $ENV_FILE does not exist yet; create it from ops-kit/watchdog/watchdog.env.example (mode 0600) before the first run" >&2
fi

if [ "$DRY" != 1 ]; then mkdir -p "$UNIT_DIR"; fi
fill "$HERE/$NAME.service" "$UNIT_DIR/$NAME.service"
fill "$HERE/$NAME.timer" "$UNIT_DIR/$NAME.timer"
run systemctl daemon-reload
run systemctl enable --now "$NAME.timer"
echo "installed $NAME.timer; check with: systemctl list-timers $NAME.timer"
