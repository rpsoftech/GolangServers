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
if [ "\$1" = link ]; then
	cat >"$T/link.stdin"
	if [ -f "$T/link.fail" ] && [ ! -f "$T/link.failed" ]; then : >"$T/link.failed"; exit 1; fi
fi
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

new_case "pm2go release is on a later page"
seed_release
echo '[ { "tag_name": "bullion-v9.0.0" }, { "tag_name": "bullion-v8.0.0" } ]' >"$FAKE_DIR/remote/releases.json"
echo '[ { "tag_name": "soham-v1.0.0" } ]' >"$FAKE_DIR/remote/releases-p2.json"
echo '[ { "tag_name": "pm2go-v0.2.0" } ]' >"$FAKE_DIR/remote/releases-p3.json"
run_install --dir "$T/bin"
assert_rc "exit" 0 $RC
assert_has "paged" "$FAKE_LOG" "page=3"
assert_has "pm2go tag from page 3" "$FAKE_LOG" "releases/download/pm2go-v0.2.0/pm2go-linux-amd64"

new_case "no pm2go release in list"
seed_release
echo '[ { "tag_name": "bullion-v1.0.0" } ]' >"$FAKE_DIR/remote/releases.json"
run_install --dir "$T/bin"
assert_fails "must fail" $RC
assert_has "message" "$T/err" "no pm2go-v* release"


PM2GO_SKIP_ROOT_CHECK=1
export PM2GO_SKIP_ROOT_CHECK
new_case "--hub and --key install, start the service and link with the key on stdin"
seed_release
run_install --base-url "$BASE" --dir "$T/bin" --hub https://hub.example --key pm2go_ak_SECRET --name web-1
assert_rc "exit" 0 $RC
assert_has "startup daemon" "$T/ran.log" "pm2go startup daemon"
assert_has "link with hub and name" "$T/ran.log" "pm2go link --hub https://hub.example --key-stdin --name web-1"
assert_eq "key on stdin" "pm2go_ak_SECRET" "$(cat "$T/link.stdin")"
assert_lacks "key not on any command line" "$T/ran.log" "pm2go_ak_SECRET"
assert_lacks "key not printed" "$T/out" "pm2go_ak_SECRET"

new_case "--hub retries link until the daemon answers"
seed_release
: >"$T/link.fail"
run_install --base-url "$BASE" --dir "$T/bin" --hub https://hub.example --key k1 --name web-1
assert_rc "exit" 0 $RC
assert_file "failed once" "$T/link.failed"

new_case "--hub without --key is refused before any download"
seed_release
run_install --base-url "$BASE" --dir "$T/bin" --hub https://hub.example
assert_fails "must fail" $RC
assert_has "message" "$T/err" "--hub and --key go together"
assert_no_file "nothing installed" "$T/bin/pm2go"

new_case "--hub must be http or https"
seed_release
run_install --base-url "$BASE" --dir "$T/bin" --hub 'hub.example;rm' --key k
assert_fails "must fail" $RC
assert_has "message" "$T/err" "http:// or https://"

PM2GO_SKIP_ROOT_CHECK=0
export PM2GO_SKIP_ROOT_CHECK
new_case "--hub is refused for a non-root user"
seed_release
if [ "$(id -u)" -ne 0 ]; then
	run_install --base-url "$BASE" --dir "$T/bin" --hub https://hub.example --key k
	assert_fails "must fail" $RC
	assert_has "message" "$T/err" "run as root"
else
	pass
	pass
fi
new_case "bad arguments and help"
run_install --bogus
assert_fails "must fail" $RC
assert_has "message" "$T/err" "unknown argument"
run_install --help
assert_rc "help exit" 0 $RC
assert_has "usage" "$T/out" "--startup"

summary
