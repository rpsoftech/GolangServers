#!/bin/sh
# Tests for install.sh with fake curl and uname (real sha256sum).
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"

INSTALL=$PKG/install.sh
BASE=https://example.invalid/dl

# seed_release [MODE]: puts fake binaries and SHA256SUMS into the fake remote.
# MODE good (default), bad (wrong hash), nosum (no entry for the binaries).
seed_release() {
	mode=${1:-good}
	for a in amd64 arm64; do
		cat >"$FAKE_DIR/remote/pm2go-linux-$a" <<EOF
#!/bin/sh
echo "pm2go \$*" >>"$T/ran.log"
echo "pm2go test-$a"
EOF
	done
	(
		cd "$FAKE_DIR/remote" || exit 1
		sha256sum pm2go-linux-amd64 pm2go-linux-arm64 >SHA256SUMS
		case $mode in
		bad) sed 's/^[0-9a-f]\{64\}/ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff/' SHA256SUMS >SHA256SUMS.x && mv SHA256SUMS.x SHA256SUMS ;;
		nosum)
			echo "0000000000000000000000000000000000000000000000000000000000000000  other-file" >SHA256SUMS
			;;
		esac
	)
}

run_install() { # args...; sets RC
	: >"$T/ran.log"
	sh "$INSTALL" "$@" >"$T/out" 2>"$T/err"
	RC=$?
}

new_case "installs and verifies on x86_64"
seed_release
run_install --base-url "$BASE" --dir "$T/bin"
assert_rc "exit" 0 $RC
assert_file "binary installed" "$T/bin/pm2go"
assert_has "checksum reported" "$T/out" "checksum ok"
assert_has "version run" "$T/ran.log" "pm2go version"
assert_has "amd64 asset fetched" "$FAKE_LOG" "pm2go-linux-amd64"
assert_has "sums fetched" "$FAKE_LOG" "SHA256SUMS"
assert_no_file "no temp file left" "$T/bin/.pm2go.new"
if [ -x "$T/bin/pm2go" ]; then pass; else fail "binary executable"; fi

new_case "picks arm64 on aarch64"
seed_release
FAKE_UNAME_M=aarch64
export FAKE_UNAME_M
run_install --base-url "$BASE" --dir "$T/bin"
assert_rc "exit" 0 $RC
assert_has "arm64 asset fetched" "$FAKE_LOG" "pm2go-linux-arm64"
assert_lacks "amd64 asset not fetched" "$FAKE_LOG" "pm2go-linux-amd64"

new_case "checksum mismatch installs nothing"
seed_release bad
run_install --base-url "$BASE" --dir "$T/bin"
assert_fails "must fail on mismatch" $RC
assert_has "mismatch reported" "$T/err" "checksum mismatch"
assert_no_file "binary absent" "$T/bin/pm2go"

new_case "mismatch keeps an existing install"
seed_release bad
echo old >"$T/bin/pm2go"
run_install --base-url "$BASE" --dir "$T/bin"
assert_fails "must fail on mismatch" $RC
assert_eq "old binary untouched" old "$(cat "$T/bin/pm2go")"

new_case "missing checksum entry fails"
seed_release nosum
run_install --base-url "$BASE" --dir "$T/bin"
assert_fails "must fail without entry" $RC
assert_has "message" "$T/err" "no entry"
assert_no_file "binary absent" "$T/bin/pm2go"

new_case "download failure fails"
seed_release
echo pm2go-linux-amd64 >"$FAKE_DIR/fail_urls"
run_install --base-url "$BASE" --dir "$T/bin"
assert_fails "must fail on download error" $RC
assert_has "message" "$T/err" "download failed"
assert_no_file "binary absent" "$T/bin/pm2go"

new_case "unsupported cpu"
seed_release
FAKE_UNAME_M=riscv64
export FAKE_UNAME_M
run_install --base-url "$BASE" --dir "$T/bin"
assert_fails "must fail" $RC
assert_has "message" "$T/err" "unsupported CPU"

new_case "non linux"
seed_release
FAKE_UNAME_S=Darwin
export FAKE_UNAME_S
run_install --base-url "$BASE" --dir "$T/bin"
assert_fails "must fail" $RC
assert_has "message" "$T/err" "only Linux"

new_case "--startup runs pm2go startup daemon"
seed_release
run_install --base-url "$BASE" --dir "$T/bin" --startup
assert_rc "exit" 0 $RC
assert_has "startup daemon" "$T/ran.log" "pm2go startup daemon"

new_case "--startup hub"
seed_release
run_install --base-url "$BASE" --dir "$T/bin" --startup hub
assert_rc "exit" 0 $RC
assert_has "startup hub" "$T/ran.log" "pm2go startup hub"

new_case "no --startup, no startup call"
seed_release
run_install --base-url "$BASE" --dir "$T/bin"
assert_lacks "no startup" "$T/ran.log" "startup"

new_case "--dry-run verifies but does not install"
seed_release
run_install --base-url "$BASE" --dir "$T/bin" --dry-run
assert_rc "exit" 0 $RC
assert_has "verified" "$T/out" "checksum ok"
assert_no_file "binary absent" "$T/bin/pm2go"

new_case "--version builds the release url"
seed_release
run_install --version 1.2.3 --dir "$T/bin"
assert_rc "exit" 0 $RC
assert_has "url" "$FAKE_LOG" "releases/download/pm2go-v1.2.3/SHA256SUMS"

new_case "latest release is read from the release list"
seed_release
cat >"$FAKE_DIR/remote/releases.json" <<'EOF'
[
  { "tag_name": "bullion-v9.9.9" },
  { "tag_name": "pm2go-v0.4.0" },
  { "tag_name": "pm2go-v0.3.0" }
]
EOF
run_install --dir "$T/bin"
assert_rc "exit" 0 $RC
assert_has "newest pm2go tag" "$FAKE_LOG" "releases/download/pm2go-v0.4.0/pm2go-linux-amd64"

new_case "no pm2go release in list"
seed_release
echo '[ { "tag_name": "bullion-v1.0.0" } ]' >"$FAKE_DIR/remote/releases.json"
run_install --dir "$T/bin"
assert_fails "must fail" $RC
assert_has "message" "$T/err" "no pm2go-v* release"

new_case "bad arguments and help"
run_install --bogus
assert_fails "must fail" $RC
assert_has "message" "$T/err" "unknown argument"
run_install --help
assert_rc "help exit" 0 $RC
assert_has "usage" "$T/out" "--startup"

summary
