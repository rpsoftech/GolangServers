#!/bin/sh
# ops-kit: host watchdog. Run it from a timer (see ops-kit/systemd).
#
# Checks: disk used percent, memory available percent, docker containers that
# are not running or are unhealthy, and local health URLs. Sends one message
# per problem when it starts, again when the level changes, a reminder after
# WD_REMIND_HOURS, and a recovery message when it is gone. Prints nothing and
# sends nothing when all is fine.
#
# Usage: watchdog.sh [--test] [--dry-run] [--env-file FILE] [-h]
#   --test       send one test message and exit (state is not touched)
#   --dry-run    print the messages instead of sending them
#   --env-file   settings file (default $OPSKIT_WATCHDOG_ENV or
#                /etc/opskit/watchdog.env), KEY=VALUE lines, mode 0600
#
# Settings (environment or env file, the environment wins):
#   WD_NAME              server name in every message (default: hostname)
#   WD_DISK_PATHS        paths to check (default "/")
#   WD_DISK_WARN/CRIT    used percent (default 80 / 90)
#   WD_MEM_WARN/CRIT     available percent, below this is a problem (15 / 7)
#   WD_CONTAINERS        container names to watch (default: all)
#   WD_CONTAINERS_IGNORE container names to skip
#   WD_HEALTH_URLS       local URLs that must answer 2xx (default: none)
#   WD_REMIND_HOURS      reminder interval for a problem that stays (default 6)
#   WD_STATE_FILE        state file (default /var/lib/opskit/watchdog.state)
#   WD_TELEGRAM_TOKEN, WD_TELEGRAM_CHAT   Telegram bot and chat id
#   WD_WEBHOOK_URL       generic JSON webhook (POST)
# The token and the webhook URL are only read from the environment or the env
# file and are handed to curl on stdin, never on its command line.

set -eu

TEST=0
DRY=0
ENV_FILE=${OPSKIT_WATCHDOG_ENV:-/etc/opskit/watchdog.env}

while [ $# -gt 0 ]; do
	case $1 in
	--test) TEST=1 ;;
	--dry-run) DRY=1 ;;
	--env-file)
		[ $# -ge 2 ] || {
			echo "--env-file needs a value" >&2
			exit 1
		}
		ENV_FILE=$2
		shift
		;;
	-h | --help)
		sed -n '2,29p' "$0" | sed 's/^# \{0,1\}//'
		exit 0
		;;
	*)
		echo "unknown argument: $1" >&2
		exit 1
		;;
	esac
	shift
done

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

if [ -f "$ENV_FILE" ] && [ -n "$(find "$ENV_FILE" -prune -perm -004 2>/dev/null)" ]; then
	echo "warning: $ENV_FILE is world-readable, run: chmod 600 $ENV_FILE" >&2
fi
load_env "$ENV_FILE"

NAME=${WD_NAME:-$(hostname)}
DISK_PATHS=${WD_DISK_PATHS:-/}
DISK_WARN=${WD_DISK_WARN:-80}
DISK_CRIT=${WD_DISK_CRIT:-90}
MEM_WARN=${WD_MEM_WARN:-15}
MEM_CRIT=${WD_MEM_CRIT:-7}
CONTAINERS=${WD_CONTAINERS:-}
CONTAINERS_IGNORE=${WD_CONTAINERS_IGNORE:-}
HEALTH_URLS=${WD_HEALTH_URLS:-}
REMIND_HOURS=${WD_REMIND_HOURS:-6}
STATE_FILE=${WD_STATE_FILE:-/var/lib/opskit/watchdog.state}
TG_TOKEN=${WD_TELEGRAM_TOKEN:-}
TG_CHAT=${WD_TELEGRAM_CHAT:-}
WEBHOOK=${WD_WEBHOOK_URL:-}

case $DISK_WARN$DISK_CRIT$MEM_WARN$MEM_CRIT$REMIND_HOURS in '' | *[!0-9]*)
	echo "numeric setting is not a number" >&2
	exit 1
	;;
esac
case $TG_TOKEN in *[!A-Za-z0-9:_-]*)
	echo "WD_TELEGRAM_TOKEN has unexpected characters" >&2
	exit 1
	;;
esac
case $TG_CHAT in *[!0-9-]*)
	echo "WD_TELEGRAM_CHAT must be a numeric chat id" >&2
	exit 1
	;;
esac
case $WEBHOOK in *[\"\\]* | *'
'*)
	echo "WD_WEBHOOK_URL has unexpected characters" >&2
	exit 1
	;;
esac

if [ "$DRY" != 1 ] && { [ -z "$TG_TOKEN" ] || [ -z "$TG_CHAT" ]; } && [ -z "$WEBHOOK" ]; then
	echo "no notifier configured: set WD_TELEGRAM_TOKEN and WD_TELEGRAM_CHAT, or WD_WEBHOOK_URL" >&2
	exit 1
fi

NOW=${WD_NOW:-$(date +%s)}
TMP=$(mktemp -d)
# shellcheck disable=SC2317,SC2329  # called through the EXIT trap
cleanup() { rm -rf "${TMP:?}"; }
trap cleanup EXIT
trap 'exit 1' INT TERM

json_escape() {
	printf '%s' "$1" | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g' | tr '\n\t' '  '
}

# send LEVEL KIND KEY TEXT: deliver one message, return 0 when all notifiers took it.
send() {
	level=$1 kind=$2 key=$3 text=$4
	msg="[$(printf '%s' "$kind" | tr '[:lower:]' '[:upper:]')] $NAME: $text"
	if [ "$DRY" = 1 ]; then
		printf '%s\n' "$msg"
		return 0
	fi
	rc=0
	if [ -n "$TG_TOKEN" ] && [ -n "$TG_CHAT" ]; then
		printf 'url = "https://api.telegram.org/bot%s/sendMessage"\n' "$TG_TOKEN" |
			curl -fsS --max-time 20 -K - --data-urlencode "chat_id=$TG_CHAT" \
				--data-urlencode "text=$msg" -o /dev/null 2>/dev/null || {
			echo "telegram send failed for $key" >&2
			rc=1
		}
	fi
	if [ -n "$WEBHOOK" ]; then
		body=$(printf '{"server":"%s","level":"%s","status":"%s","key":"%s","message":"%s","time":%s}' \
			"$(json_escape "$NAME")" "$(json_escape "$level")" "$(json_escape "$kind")" \
			"$(json_escape "$key")" "$(json_escape "$msg")" "$NOW")
		printf 'url = "%s"\n' "$WEBHOOK" |
			curl -fsS --max-time 20 -K - -H 'Content-Type: application/json' \
				-d "$body" -o /dev/null 2>/dev/null || {
			echo "webhook send failed for $key" >&2
			rc=1
		}
	fi
	return "$rc"
}

if [ "$TEST" = 1 ]; then
	send info test test "watchdog test message" || exit 1
	exit 0
fi

# ---- checks ---------------------------------------------------------------
CUR=$TMP/current
: >"$CUR"

problem() { # key level text
	printf '%s|%s|%s\n' "$1" "$2" "$(printf '%s' "$3" | tr '|\n' '/ ')" >>"$CUR"
}

for p in $DISK_PATHS; do
	used=$(df -P "$p" 2>/dev/null | awk 'NR==2 { gsub("%", "", $5); print $5 }')
	case $used in '' | *[!0-9]*)
		problem "disk:$p" critical "cannot read disk usage of $p"
		continue
		;;
	esac
	if [ "$used" -ge "$DISK_CRIT" ]; then
		problem "disk:$p" critical "disk $p is ${used}% used (critical at ${DISK_CRIT}%)"
	elif [ "$used" -ge "$DISK_WARN" ]; then
		problem "disk:$p" warning "disk $p is ${used}% used (warning at ${DISK_WARN}%)"
	fi
done

avail=$(free -m 2>/dev/null | awk '/^Mem:/ { if ($2 > 0) printf "%d", $7 * 100 / $2 }')
case $avail in '' | *[!0-9]*) ;; *)
	if [ "$avail" -le "$MEM_CRIT" ]; then
		problem mem critical "memory available is ${avail}% (critical at ${MEM_CRIT}%)"
	elif [ "$avail" -le "$MEM_WARN" ]; then
		problem mem warning "memory available is ${avail}% (warning at ${MEM_WARN}%)"
	fi
	;;
esac

if command -v docker >/dev/null 2>&1; then
	if ps_out=$(docker ps -a --format '{{.Names}}|{{.State}}|{{.Status}}' 2>/dev/null); then
		printf '%s\n' "$ps_out" | while IFS='|' read -r cname cstate cstatus; do
			[ -n "$cname" ] || continue
			if [ -n "$CONTAINERS" ]; then
				case " $CONTAINERS " in *" $cname "*) ;; *) continue ;; esac
			fi
			case " $CONTAINERS_IGNORE " in *" $cname "*) continue ;; esac
			if [ "$cstate" != running ]; then
				problem "container:$cname" critical "container $cname is $cstate ($cstatus)"
			else
				case $cstatus in *"(unhealthy)"*) problem "container:$cname" critical "container $cname is unhealthy" ;; esac
			fi
		done
	else
		problem docker critical "docker does not answer"
	fi
fi

for u in $HEALTH_URLS; do
	if ! curl -fsS --max-time 10 -o /dev/null "$u" >/dev/null 2>&1; then
		problem "health:$u" critical "health check $u failed"
	fi
done

# ---- compare with the state -----------------------------------------------
mkdir -p "$(dirname "$STATE_FILE")"
[ -f "$STATE_FILE" ] || : >"$STATE_FILE"
NEW=$TMP/new
: >"$NEW"
sent_fail=0

hours() { # seconds -> "Nh" or "Nm"
	if [ "$1" -ge 3600 ]; then printf '%sh' "$(($1 / 3600))"; else printf '%sm' "$(($1 / 60))"; fi
}

while IFS='|' read -r key level text; do
	[ -n "$key" ] || continue
	old=$(awk -F'|' -v k="$key" '$1 == k { print; exit }' "$STATE_FILE")
	if [ -z "$old" ]; then
		if send "$level" "$level" "$key" "$text"; then
			printf '%s|%s|%s|%s|%s\n' "$key" "$level" "$NOW" "$NOW" "$text" >>"$NEW"
		else
			sent_fail=1
		fi
		continue
	fi
	prev_level=$(printf '%s' "$old" | cut -d'|' -f2)
	since=$(printf '%s' "$old" | cut -d'|' -f3)
	last=$(printf '%s' "$old" | cut -d'|' -f4)
	if [ "$level" != "$prev_level" ]; then
		if send "$level" "$level" "$key" "$text (was $prev_level)"; then
			last=$NOW
		else
			sent_fail=1
			level=$prev_level
		fi
	elif [ $((NOW - last)) -ge $((REMIND_HOURS * 3600)) ]; then
		if send "$level" "$level" "$key" "$text (reminder: failing for $(hours $((NOW - since))))"; then
			last=$NOW
		else
			sent_fail=1
		fi
	fi
	printf '%s|%s|%s|%s|%s\n' "$key" "$level" "$since" "$last" "$text" >>"$NEW"
done <"$CUR"

while IFS='|' read -r key level since last text; do
	[ -n "$key" ] || continue
	if awk -F'|' -v k="$key" '$1 == k { found = 1 } END { exit !found }' "$CUR"; then
		continue
	fi
	if send info recovered "$key" "$text (recovered after $(hours $((NOW - since))), was $level)"; then
		:
	else
		sent_fail=1
		printf '%s|%s|%s|%s|%s\n' "$key" "$level" "$since" "$last" "$text" >>"$NEW"
	fi
done <"$STATE_FILE"

if [ "$DRY" != 1 ]; then
	cp "$NEW" "$STATE_FILE.tmp.$$"
	mv "$STATE_FILE.tmp.$$" "$STATE_FILE"
fi
exit "$sent_fail"
