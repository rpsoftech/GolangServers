# shellcheck shell=sh
# Shared helpers for the packaging shell tests (sourced by test_*.sh).
# shellcheck disable=SC2034
# Plain POSIX sh. Fake curl, uname and nfpm in tests/fakes shadow the real
# commands through PATH; sha256sum stays real so checksums are really checked.

HERE=$(cd "$(dirname "$0")" && pwd)
PKG=$(cd "$HERE/.." && pwd)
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
	mkdir -p "$FAKE_DIR/remote" "$T/bin"
	: >"$FAKE_LOG"
	: >"$T/out"
	: >"$T/err"
	export FAKE_DIR FAKE_LOG
	FAKE_UNAME_S=Linux
	FAKE_UNAME_M=x86_64
	export FAKE_UNAME_S FAKE_UNAME_M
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

assert_file() { # desc path
	if [ -f "$2" ]; then pass; else fail "$1: $2 does not exist"; fi
}

assert_no_file() { # desc path
	if [ -e "$2" ]; then fail "$1: $2 exists"; else pass; fi
}

assert_rc() { # desc expected actual
	if [ "$2" -eq "$3" ]; then pass; else fail "$1: exit code expected $2, got $3"; fi
}

assert_fails() { # desc actual-exit-code
	if [ "$2" -ne 0 ]; then pass; else fail "$1: expected a non-zero exit code"; fi
}

summary() {
	printf '%s: %s checks passed, %s failed\n' "$(basename "$0")" "$PASS" "$FAILS"
	[ "$FAILS" -eq 0 ]
}
