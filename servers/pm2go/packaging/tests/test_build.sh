#!/bin/sh
# Tests for build.sh with a fake nfpm (real sha256sum).
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"

BUILD=$PKG/build.sh

seed_dist() {
	mkdir -p "$T/dist"
	echo amd64-binary >"$T/dist/pm2go-linux-amd64"
	echo arm64-binary >"$T/dist/pm2go-linux-arm64"
}

run_build() { # args...; sets RC
	sh "$BUILD" "$@" >"$T/out" 2>"$T/err"
	RC=$?
}

new_case "builds four packages and one SHA256SUMS"
seed_dist
run_build pm2go-v1.2.3 "$T/dist"
assert_rc "exit" 0 $RC
assert_file "deb amd64" "$T/dist/pm2go_1.2.3_amd64.deb"
assert_file "deb arm64" "$T/dist/pm2go_1.2.3_arm64.deb"
assert_file "rpm x86_64" "$T/dist/pm2go-1.2.3-1.x86_64.rpm"
assert_file "rpm aarch64" "$T/dist/pm2go-1.2.3-1.aarch64.rpm"
assert_has "version without tag prefix" "$FAKE_LOG" "env VERSION=1.2.3 ARCH=amd64"
assert_has "arm64 build" "$FAKE_LOG" "env VERSION=1.2.3 ARCH=arm64"
assert_has "config version filled" "$FAKE_LOG" "version: 1.2.3"
assert_has "config binary path filled" "$FAKE_LOG" "src: $T/dist/pm2go-linux-arm64"
# shellcheck disable=SC2016
assert_lacks "no placeholder left" "$FAKE_LOG" '${'
assert_has "deb packager" "$FAKE_LOG" "--packager deb"
assert_has "rpm packager" "$FAKE_LOG" "--packager rpm"
for f in pm2go-linux-amd64 pm2go-linux-arm64 pm2go_1.2.3_amd64.deb pm2go-1.2.3-1.aarch64.rpm; do
	assert_has "sums list $f" "$T/dist/SHA256SUMS" "$f"
done
(cd "$T/dist" && sha256sum -c SHA256SUMS >"$T/out" 2>&1)
assert_rc "SHA256SUMS verifies" 0 $?

new_case "prerelease version is accepted"
seed_dist
run_build 0.0.0-ci.gabc1234 "$T/dist"
assert_rc "exit" 0 $RC
assert_file "deb" "$T/dist/pm2go_0.0.0-ci.gabc1234_amd64.deb"

new_case "bad version"
seed_dist
run_build latest "$T/dist"
assert_fails "must fail" $RC
assert_has "message" "$T/err" "not like"

new_case "missing binary"
seed_dist
rm "$T/dist/pm2go-linux-arm64"
run_build 1.0.0 "$T/dist"
assert_fails "must fail" $RC
assert_has "message" "$T/err" "missing"

new_case "nfpm failure fails the build"
seed_dist
: >"$FAKE_DIR/nfpm_fail"
run_build 1.0.0 "$T/dist"
assert_fails "must fail" $RC
assert_has "message" "$T/err" "nfpm failed"
assert_no_file "no checksums for a failed build" "$T/dist/SHA256SUMS"

summary
