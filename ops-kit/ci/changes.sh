#!/usr/bin/env bash
# Change detector: reads changed file paths and prints one "flag=true|false"
# line per area, in the format GitHub Actions expects in $GITHUB_OUTPUT.
#
# Usage:
#   changes.sh <base-ref> [head-ref]   file list from "git diff --name-only <base>...<head>"
#   changes.sh --stdin                 file list (one path per line) from standard input
#
# Flags:
#   docs_only      every changed file is documentation (docs/, *.md, LICENSE, .github templates)
#   pm2go          servers/pm2go, docs/knowledge-base/pm2go* or anything that counts as everything
#   utility        utility/, functions/, interfaces/, env/, validator/, middleware/, events/
#   servers_other  servers/ outside servers/pm2go, or apps/
#   workflows      .github/workflows/ or .github/actions/
#   everything     go.mod, go.sum, utility/deploy/ or a workflow changed: all other
#                  code flags are forced to true (a go.mod change releases every component)
#
# An empty file list (for example a force push with no diff) is treated as
# "everything": when in doubt, run all the checks.
set -euo pipefail

files=""
if [ "${1:-}" = "--stdin" ]; then
  files="$(cat)"
elif [ -n "${1:-}" ]; then
  files="$(git diff --name-only "$1...${2:-HEAD}")"
else
  echo "usage: changes.sh <base-ref> [head-ref] | --stdin" >&2
  exit 2
fi

docs_only=true
pm2go=false
utility=false
servers_other=false
workflows=false
everything=false
seen=false

while IFS= read -r f; do
  [ -n "$f" ] || continue
  seen=true
  case "$f" in
    go.mod | go.sum | utility/deploy/*) everything=true ;;
    .github/workflows/* | .github/actions/*) everything=true; workflows=true ;;
  esac
  case "$f" in
    docs/* | *.md | LICENSE | .github/pull_request_template.md | .github/ISSUE_TEMPLATE/*) ;;
    *) docs_only=false ;;
  esac
  case "$f" in
    servers/pm2go/*) pm2go=true ;;
    docs/knowledge-base/pm2go*) pm2go=true ;;
    servers/* | apps/*) servers_other=true ;;
    utility/* | functions/* | interfaces/* | env/* | validator/* | middleware/* | events/*) utility=true ;;
  esac
done <<EOF_FILES
$files
EOF_FILES

if [ "$seen" = false ]; then
  everything=true
  docs_only=false
fi

if [ "$everything" = true ]; then
  docs_only=false
  pm2go=true
  utility=true
  servers_other=true
fi

# Changes under ops-kit/ and the other .github files are not Go code: they are
# covered by the lint jobs, which run always, so no extra flag is needed.
echo "docs_only=$docs_only"
echo "pm2go=$pm2go"
echo "utility=$utility"
echo "servers_other=$servers_other"
echo "workflows=$workflows"
