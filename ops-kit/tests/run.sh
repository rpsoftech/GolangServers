#!/bin/sh
# Runs every ops-kit shell test. Usage: ops-kit/tests/run.sh [SHELL]
# SHELL defaults to sh; CI also runs it with dash to catch bashisms.
set -u
SH=${1:-sh}
HERE=$(cd "$(dirname "$0")" && pwd)
rc=0
for t in "$HERE"/test_*.sh; do
	"$SH" "$t" || rc=1
done
if [ "$rc" -eq 0 ]; then echo "all ops-kit tests passed"; else echo "ops-kit tests FAILED" >&2; fi
exit "$rc"
