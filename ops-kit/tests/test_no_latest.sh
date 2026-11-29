#!/bin/sh
# Tests for tests/check-no-latest.sh.
# shellcheck source=/dev/null
. "$(dirname "$0")/lib.sh"

CHECK=$KIT/tests/check-no-latest.sh
run_check() {
	sh "$CHECK" "$@" >"$T/out" 2>"$T/err"
	RC=$?
}

new_case "clean workflow passes"
cat >"$T/ok.yml" <<'YML'
jobs:
  a:
    steps:
      - uses: docker/build-push-action@v6
        with:
          # never :latest
          tags: |
            ghcr.io/x/y:staging
            ghcr.io/x/y:sha-abc
YML
run_check "$T/ok.yml"
assert_eq "exit code" 0 "$RC"

new_case "latest in tags fails"
printf '          tags: ghcr.io/x/y:latest\n' >"$T/bad1.yml"
run_check "$T/bad1.yml"
assert_eq "exit code" 1 "$RC"
assert_has "named" "$T/err" "bad1.yml"

new_case "latest on its own line, in metadata and in docker push fail"
printf '          tags: |\n            staging\n            latest\n' >"$T/bad2.yml"
run_check "$T/bad2.yml"
assert_eq "own line" 1 "$RC"
printf '          tags: type=raw,value=latest\n' >"$T/bad3.yml"
run_check "$T/bad3.yml"
assert_eq "metadata" 1 "$RC"
printf '        run: docker push ghcr.io/x/y:latest\n' >"$T/bad4.yml"
run_check "$T/bad4.yml"
assert_eq "push" 1 "$RC"

new_case "the repository workflows pass"
run_check "$KIT/../.github/workflows"
assert_eq "exit code" 0 "$RC"

summary
