#!/bin/sh
# Runs every packaging shell test. Usage: servers/pm2go/packaging/tests/run.sh [SHELL]
# SHELL defaults to sh; CI also runs it with dash and bash to catch bashisms.
set -u
SH=${1:-sh}
HERE=$(cd "$(dirname "$0")" && pwd)
rc=0
for t in "$HERE"/test_*.sh; do
	"$SH" "$t" || rc=1
done
if [ "$rc" -eq 0 ]; then echo "all packaging tests passed"; else echo "packaging tests FAILED" >&2; fi
exit "$rc"
