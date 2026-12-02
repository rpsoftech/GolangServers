# shellcheck shell=sh
# Shared helpers for the ops-kit shell tests (sourced by test_*.sh).
# shellcheck disable=SC2034
# Plain POSIX sh, no bats. Fake docker, curl, df, free, flock and systemctl in
# tests/fakes shadow the real commands through PATH.

HERE=$(cd "$(dirname "$0")" && pwd)
KIT=$(cd "$HERE/.." && pwd)
ROOT=$(mktemp -d)
ORIG_PATH=$PATH
PASS=0
FAILS=0
N=0
CASE=
trap 'rm -rf "${ROOT:?}"' EXIT

# new_case NAME: fresh sandbox with empty fake state.
new_case() {
	CASE=$1
	N=$((N + 1))
	T=$ROOT/$N
	FAKE_DIR=$T/fake
	FAKE_LOG=$T/commands.log
	mkdir -p "$FAKE_DIR" "$T/compose" "$T/backups"
	: >"$FAKE_LOG"
	: >"$T/compose/.env"
	export FAKE_DIR FAKE_LOG
	PATH=$HERE/fakes:$ORIG_PATH
	export PATH
}

pass() { PASS=$((PASS + 1)); }

fail() {
	FAILS=$((FAILS + 1))
	printf 'FAIL [%s] %s\n' "$CASE" "$1" >&2
	for f in "$T/out" "$T/err" "$FAKE_LOG"; do
		if [ -s "$f" ]; then
			printf -- '--- %s\n' "${f#"$ROOT"/}" >&2
			sed 's/^/    /' "$f" >&2
		fi
	done
}

assert_eq() { # desc expected actual
	if [ "$2" = "$3" ]; then pass; else fail "$1: expected '$2', got '$3'"; fi
}

assert_has() { # desc file string
	if grep -qF -- "$3" "$2" 2>/dev/null; then pass; else fail "$1: '$3' not found in ${2#"$ROOT"/}"; fi
}

assert_lacks() { # desc file string
	if grep -qF -- "$3" "$2" 2>/dev/null; then fail "$1: '$3' found in ${2#"$ROOT"/}"; else pass; fi
}

assert_empty() { # desc file
	if [ -s "$2" ]; then fail "$1: ${2#"$ROOT"/} is not empty"; else pass; fi
}

# line_of FILE STRING: number of the first line containing STRING (0 if none).
line_of() {
	n=$(grep -nF -- "$2" "$1" | head -n 1 | cut -d: -f1)
	echo "${n:-0}"
}

assert_before() { # desc file first second
	a=$(line_of "$2" "$3")
	b=$(line_of "$2" "$4")
	if [ "$a" -gt 0 ] && [ "$b" -gt "$a" ]; then pass; else fail "$1: '$3' (line $a) must come before '$4' (line $b)"; fi
}

summary() {
	printf '%s: %s checks passed, %s failed\n' "$(basename "$0")" "$PASS" "$FAILS"
	[ "$FAILS" -eq 0 ]
}
