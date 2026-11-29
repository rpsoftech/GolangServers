#!/usr/bin/env bash
# Runs govulncheck (pinned, through "go run ...@version" so go.mod stays untouched)
# and fails on every vulnerability the code really calls, except the entries in
# ops-kit/ci/govulncheck-allow.txt (one per line: ID | reason | expires YYYY-MM).
# An entry whose expiry month has passed fails the job, so it cannot be forgotten.
set -euo pipefail

version="v1.10.0"
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
allow="$here/govulncheck-allow.txt"
out="$(mktemp)"
trap 'rm -f "$out"' EXIT

# -format json exits 0 even with findings; we decide below.
go run "golang.org/x/vuln/cmd/govulncheck@$version" -format json "${@:-./...}" >"$out"

# A finding whose first trace frame has a function is a vulnerability the code calls.
found="$(jq -r 'select(.finding != null) | .finding | select(.trace[0].function != null) | .osv' "$out" | sort -u)"

allowed=""
now="$(date -u +%Y-%m)"
if [ -f "$allow" ]; then
  while IFS='|' read -r id reason expires; do
    id="$(echo "$id" | xargs)"
    case "$id" in "" | \#*) continue ;; esac
    exp="$(echo "$expires" | sed 's/[^0-9-]//g')"
    if [ -z "$(echo "$reason" | xargs)" ] || [ -z "$exp" ]; then
      echo "::error::allow-list entry $id needs a reason and an expiry month" >&2
      exit 1
    fi
    if [[ "$now" > "$exp" ]]; then
      echo "::error::allow-list entry $id expired in $exp: fix it or renew with a new reason" >&2
      exit 1
    fi
    allowed="$allowed $id"
  done <"$allow"
fi

bad=""
for id in $found; do
  case " $allowed " in
    *" $id "*) echo "allowed (see govulncheck-allow.txt): $id" ;;
    *) bad="$bad $id" ;;
  esac
done

if [ -n "$bad" ]; then
  echo "::error::vulnerabilities called by the code:$bad (details: go run golang.org/x/vuln/cmd/govulncheck@$version ./...)"
  exit 1
fi
echo "govulncheck: no unexpected vulnerabilities"
