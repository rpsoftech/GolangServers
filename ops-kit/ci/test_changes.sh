#!/usr/bin/env bash
# Tests for changes.sh with fixture file lists (no git needed).
# Each case: a name, the file list, and the expected flag line
# "docs_only pm2go utility servers_other workflows pm2go_runtime repo_wide".
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
fail=0

run_case() {
  local name="$1" files="$2" want="$3" out got
  out="$(printf '%s' "$files" | "$here/changes.sh" --stdin)"
  got="$(printf '%s\n' "$out" | head -7 | sed 's/^[a-z0-9_]*=//' | paste -sd' ' -)"
  if [ "$got" = "$want" ]; then
    echo "ok   $name"
  else
    echo "FAIL $name: want [$want] got [$got]"
    fail=1
  fi
}

# The eighth flag, pm2go_api, is checked on its own: it decides whether the Postman collection is regenerated.
run_api() {
  local name="$1" files="$2" want="$3" got
  got="$(printf '%s' "$files" | "$here/changes.sh" --stdin | sed -n 's/^pm2go_api=//p')"
  if [ "$got" = "$want" ]; then
    echo "ok   $name"
  else
    echo "FAIL $name: want pm2go_api=$want got [$got]"
    fail=1
  fi
}
run_api "api: docs only"            $'docs/knowledge-base/pm2go-api.md\n'                 "false"
run_api "api: hub code"             $'servers/pm2go/hub/api.go\n'                          "false"
run_api "api: spec"                 $'servers/pm2go/hub/openapi.yaml\n'                    "true"
run_api "api: collection"           $'servers/pm2go/hub/postman/pm2go-hub.postman_collection.json\n' "true"
run_api "api: generator"            $'servers/pm2go/hub/tools/postmangen/main.go\n'        "true"
run_api "api: go.mod forces it"     $'go.mod\n'                                            "true"
run_api "api: empty list"           ''                                                     "true"

#              name                 files                                          docs pm2go util other wf runtime repo
run_case "docs only"          $'docs/knowledge-base/lessons.md\nREADME.md\n'        "true false false false false false false"
run_case "pm2go code"         $'servers/pm2go/hub/api.go\n'                        "false true false false false true false"
run_case "pm2go docs"         $'docs/knowledge-base/pm2go-ota.md\n'                "true true false false false false false"
run_case "utility code"       $'utility/mysql/mysql.go\n'                          "false false true false false false true"
run_case "other server"       $'servers/bullion/main-server/main.go\n'             "false false false true false false true"
run_case "apps"               $'apps/foo/main.go\n'                                "false false false true false false true"
run_case "workflow only"      $'.github/workflows/ci.yml\n'                        "false true true true true true true"
run_case "go.mod"             $'go.mod\n'                                          "false true true true false true true"
run_case "go.sum"             $'go.sum\n'                                          "false true true true false true true"
run_case "utility/deploy"     $'utility/deploy/main.go\n'                          "false true true true false true true"
run_case "docs plus code"     $'README.md\nservers/pm2go/main.go\n'                "false true false false false true false"
run_case "ops-kit script"     $'ops-kit/ci/changes.sh\n'                           "false false false false false false false"
run_case "template only"      $'.github/pull_request_template.md\n'                "true false false false false false false"
run_case "dependabot only"    $'.github/dependabot.yml\n'                          "false false false false false false false"
run_case "empty list"         ''                                                   "false true true true false true true"
run_case "blank lines only"   $'\n\n'                                              "false true true true false true true"
run_case "pm2go sdk only"     $'servers/pm2go/sdk/runtime/x.go\n'                  "false true false false false false false"
run_case "pm2go cli"          $'servers/pm2go/cli/startup.go\n'                   "false true false false false true false"
run_case "pm2go deploy"       $'servers/pm2go/deploy/Dockerfile\n'                "false true false false false true false"
run_case "top level file"     $'Makefile\n'                                       "false false false false false false true"
run_case "docs and go.mod"    $'docs/a.md\ngo.mod\n'                               "false true true true false true true"

# git mode: build a throwaway repo and diff two commits.
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
(
  cd "$tmp"
  git init -q .
  git config user.email t@example.invalid
  git config user.name t
  mkdir -p docs servers/pm2go
  echo a > docs/a.md; echo b > servers/pm2go/b.go
  git add . && git commit -q -m base
  git branch -M main
  git checkout -q -b topic
  echo c >> docs/a.md
  git commit -qam docs
  got="$("$here/changes.sh" main topic | head -7 | paste -sd" " -)"
  want="docs_only=true pm2go=false utility=false servers_other=false workflows=false pm2go_runtime=false repo_wide=false"
  if [ "$got" = "$want" ]; then echo "ok   git mode docs"; else echo "FAIL git mode docs: [$got]"; exit 1; fi
  echo d >> servers/pm2go/b.go
  git commit -qam code
  got="$("$here/changes.sh" main topic | head -7 | paste -sd" " -)"
  want="docs_only=false pm2go=true utility=false servers_other=false workflows=false pm2go_runtime=false repo_wide=false"
  if [ "$got" = "$want" ]; then echo "ok   git mode code"; else echo "FAIL git mode code: [$got]"; exit 1; fi
) || fail=1

exit "$fail"
