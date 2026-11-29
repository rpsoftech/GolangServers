#!/bin/sh
# Fails when a workflow or compose file publishes or uses the :latest tag.
# Usage: check-no-latest.sh [FILE_OR_DIR...]   (default: .github/workflows)
# Comments are ignored. Looks for "image:latest", "tags: latest",
# "type=raw,value=latest", "latest=true" and "docker tag/push ... latest".
set -eu
[ $# -gt 0 ] || set -- .github/workflows
rc=0
for target in "$@"; do
	if [ -d "$target" ]; then
		files=$(find "$target" -type f \( -name '*.yml' -o -name '*.yaml' \) | sort)
	else
		files=$target
	fi
	for f in $files; do
		hits=$(sed -e 's/[[:space:]]#.*$//' -e '/^[[:space:]]*#/d' "$f" |
			grep -nE ':latest([^A-Za-z0-9._-]|$)|value=latest|latest=true|^[[:space:]-]*latest[[:space:]]*$|docker (tag|push)[^#]*[ :]latest' || true)
		if [ -n "$hits" ]; then
			echo "$f: the :latest tag must never be published or used:" >&2
			printf '%s\n' "$hits" | sed 's/^/    /' >&2
			rc=1
		fi
	done
done
exit "$rc"
