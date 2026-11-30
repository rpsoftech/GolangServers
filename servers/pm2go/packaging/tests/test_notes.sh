#!/bin/sh
# Tests for release-notes.sh against throwaway git repositories.
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"

NOTES=$PKG/release-notes.sh

g() { git -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false "$@"; }

commit() { # subject
	g commit -q --allow-empty -m "$1"
}

new_repo() {
	mkdir -p "$T/repo"
	cd "$T/repo" || exit 1
	g init -q .
}

new_case "notes group titles and skip other scopes"
new_repo
commit "feat(pm2go): first release feature (#1)"
g tag pm2go-v0.1.0
commit "feat(pm2go): new thing (#10)"
commit "fix(pm2go): broken thing (#11)"
commit "docs(pm2go): explain (#12)"
commit "feat(bullion): other component (#13)"
commit "feat(pm2go): direct push without number"
commit "chore: unscoped (#14)"
g tag pm2go-v0.2.0
PM2GO_REPO_URL=https://example.invalid/r sh "$NOTES" pm2go-v0.2.0 >"$T/out" 2>"$T/err"
assert_rc "exit" 0 $?
assert_has "heading" "$T/out" "## pm2go-v0.2.0"
assert_has "range" "$T/out" "Changes since pm2go-v0.1.0."
assert_has "feature with link" "$T/out" "- feat(pm2go): new thing ([#10](https://example.invalid/r/pull/10))"
assert_has "fix section" "$T/out" "### Fixes"
assert_has "fix" "$T/out" "fix(pm2go): broken thing"
assert_has "other section" "$T/out" "### Other changes"
assert_has "docs" "$T/out" "docs(pm2go): explain"
assert_lacks "other component skipped" "$T/out" "bullion"
assert_lacks "no pr number skipped" "$T/out" "direct push"
assert_lacks "unscoped skipped" "$T/out" "unscoped"
assert_lacks "older release not repeated" "$T/out" "first release feature"

PM2GO_NOTES_ALL=1 sh "$NOTES" pm2go-v0.2.0 >"$T/out" 2>"$T/err"
assert_has "all mode lists other scopes" "$T/out" "feat(bullion): other component"
assert_has "all mode lists unscoped" "$T/out" "chore: unscoped"

new_case "first release uses all history"
new_repo
commit "feat(pm2go): one (#1)"
g tag pm2go-v0.1.0
sh "$NOTES" pm2go-v0.1.0 >"$T/out" 2>"$T/err"
assert_rc "exit" 0 $?
assert_has "first" "$T/out" "First release."
assert_has "title" "$T/out" "feat(pm2go): one"

new_case "empty range"
new_repo
commit "feat(pm2go): one (#1)"
g tag pm2go-v0.1.0
g tag pm2go-v0.2.0
sh "$NOTES" pm2go-v0.2.0 pm2go-v0.1.0 >"$T/out" 2>"$T/err"
assert_rc "exit" 0 $?
assert_has "message" "$T/out" "No merged pull requests"

new_case "usage"
sh "$NOTES" >"$T/out" 2>"$T/err"
assert_rc "exit" 2 $?

cd "$HERE" || exit 1
summary
