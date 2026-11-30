#!/bin/sh
# Release notes from merged pull request titles.
#
# Usage: release-notes.sh TAG [PREV_TAG]
#   Lists the commits in PREV_TAG..TAG whose subject ends in "(#N)" (the title a
#   squash merge leaves behind), grouped by conventional type. PREV_TAG defaults
#   to the newest other pm2go-v* tag; with none, all history up to TAG counts.
# Only titles scoped to pm2go ("feat(pm2go): ...") are listed, because the
# repository releases several components. PM2GO_NOTES_ALL=1 lists every title.
# Environment: PM2GO_REPO_URL (default https://github.com/rpsoftech/GolangServers).
set -eu

repo_url=${PM2GO_REPO_URL:-https://github.com/rpsoftech/GolangServers}

[ $# -ge 1 ] || {
	echo "usage: release-notes.sh TAG [PREV_TAG]" >&2
	exit 2
}
tag=$1
prev=${2:-}

if [ -z "$prev" ]; then
	prev=$(git tag --list 'pm2go-v*' --sort=-v:refname | grep -vxF "$tag" | head -n 1 || true)
fi
if [ -n "$prev" ]; then
	range="$prev..$tag"
else
	range=$tag
fi

subjects=$(mktemp)
trap 'rm -f "$subjects"' EXIT INT TERM
git log --first-parent --no-merges --format=%s "$range" >"$subjects"

# section TITLE REGEX: prints the matching PR titles as bullets.
section() {
	items=""
	nl='
'
	while IFS= read -r line; do
		n=${line##* (#}
		n=${n%)}
		title=${line% (#*}
		items="$items- $title ([#$n]($repo_url/pull/$n))$nl"
	done <<EOF_LINES
$(grep -E "$2" "$subjects" || true)
EOF_LINES
	if [ -n "$items" ]; then
		printf '### %s\n\n%s\n' "$1" "$items"
	fi
}

scope='\(pm2go[^)]*\)'
[ "${PM2GO_NOTES_ALL:-0}" = 1 ] && scope='(\([^)]*\))?'

echo "## $tag"
echo
if [ -n "$prev" ]; then
	echo "Changes since $prev."
else
	echo "First release."
fi
echo
grep -qE ' \(#[0-9]+\)$' "$subjects" || echo "No merged pull requests in this range."
section "Features" "^feat($scope)!?: .*\(#[0-9]+\)$"
section "Fixes" "^fix($scope)!?: .*\(#[0-9]+\)$"
section "Other changes" "^(perf|refactor|docs|test|ci|build|chore|style)($scope)!?: .*\(#[0-9]+\)$"
echo "Verify downloads against SHA256SUMS, or use install.sh from servers/pm2go/packaging."
