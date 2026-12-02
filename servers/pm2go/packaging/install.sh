#!/bin/sh
# pm2go installer: downloads a release binary, verifies it against the release's
# SHA256SUMS and installs it to /usr/local/bin. POSIX sh.
#
#   curl -fsSL <url>/install.sh | sh
#   sh install.sh [--version pm2go-v1.2.3] [--dir /usr/local/bin]
#                 [--startup [daemon|hub]] [--base-url URL] [--dry-run]
#   curl -fsSL <hub>/install.sh | sudo sh -s -- --hub <hub> --key <key> --name <machine>
#
# Without --version the newest pm2go-v* release is used. The checksum file and
# the binary come from the same release; a missing entry or a mismatch stops
# the install before anything is written to the target directory.
# --startup runs "pm2go startup [daemon|hub]" afterwards (needs root).
# --hub URL --key KEY [--name MACHINE] (the add-server command of the hub dashboard)
# installs, then runs "pm2go startup daemon" and "pm2go link" (needs root). The key
# goes to link on standard input, never on its command line.
# Environment: PM2GO_VERSION, PM2GO_DIR, PM2GO_BASE_URL, PM2GO_REPO
# (default rpsoftech/GolangServers).
set -eu

REPO=${PM2GO_REPO:-rpsoftech/GolangServers}
version=${PM2GO_VERSION:-}
dir=${PM2GO_DIR:-/usr/local/bin}
base=${PM2GO_BASE_URL:-}
startup=
hub=
key=
machine=
dry=0

die() {
	echo "install.sh: $*" >&2
	exit 1
}

usage() {
	sed -n '2,18p' "$0" | sed 's/^# \{0,1\}//'
}

while [ $# -gt 0 ]; do
	case $1 in
	--version)
		[ $# -ge 2 ] || die "--version needs a value"
		version=$2
		shift 2
		;;
	--dir)
		[ $# -ge 2 ] || die "--dir needs a value"
		dir=$2
		shift 2
		;;
	--base-url)
		[ $# -ge 2 ] || die "--base-url needs a value"
		base=$2
		shift 2
		;;
	--startup)
		startup=daemon
		shift
		case ${1:-} in
		daemon | hub)
			startup=$1
			shift
			;;
		esac
		;;
	--hub)
		[ $# -ge 2 ] || die "--hub needs a value"
		hub=$2
		shift 2
		;;
	--key)
		[ $# -ge 2 ] || die "--key needs a value"
		key=$2
		shift 2
		;;
	--name)
		[ $# -ge 2 ] || die "--name needs a value"
		machine=$2
		shift 2
		;;
	--dry-run)
		dry=1
		shift
		;;
	-h | --help)
		usage
		exit 0
		;;
	*) die "unknown argument: $1 (try --help)" ;;
	esac
done


if [ -n "$hub" ] || [ -n "$key" ]; then
	if [ -z "$hub" ] || [ -z "$key" ]; then die "--hub and --key go together"; fi
	case $hub in
	http://* | https://*) ;;
	*) die "--hub must be an http:// or https:// address" ;;
	esac
	[ -z "$startup" ] || die "--startup and --hub cannot be combined (--hub installs the agent service itself)"
	if [ "$dry" -eq 0 ] && [ "${PM2GO_SKIP_ROOT_CHECK:-0}" != 1 ] && [ "$(id -u)" -ne 0 ]; then
		die "linking a host installs a system service: run as root (curl ... | sudo sh -s -- ...)"
	fi
fi
[ "$(uname -s)" = Linux ] || die "only Linux is supported (got $(uname -s))"
case $(uname -m) in
x86_64 | amd64) arch=amd64 ;;
aarch64 | arm64) arch=arm64 ;;
*) die "unsupported CPU: $(uname -m)" ;;
esac

if command -v sha256sum >/dev/null 2>&1; then
	hash_of() { sha256sum "$1" | cut -d ' ' -f 1; }
elif command -v shasum >/dev/null 2>&1; then
	hash_of() { shasum -a 256 "$1" | cut -d ' ' -f 1; }
else
	die "need sha256sum or shasum to verify the download"
fi
command -v curl >/dev/null 2>&1 || die "need curl"

fetch() { # URL DEST
	curl -fsSL --retry 3 -o "$2" "$1" || die "download failed: $1"
}

if [ -z "$base" ]; then
	if [ -z "$version" ]; then
		# The repo shares releases with other components, so the newest pm2go-v*
		# release can be many pages down. Walk the pages, newest first, until one
		# shows up; stop at an empty page or after MAX_PAGES.
		list=$(mktemp)
		page=1
		max_pages=10
		while [ -z "$version" ] && [ "$page" -le "$max_pages" ]; do
			if ! curl -fsSL -o "$list" "https://api.github.com/repos/$REPO/releases?per_page=100&page=$page"; then
				rm -f "$list"
				die "cannot list releases of $REPO (pass --version)"
			fi
			grep -q '"tag_name"' "$list" || break
			version=$(sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\(pm2go-v[^"]*\)".*/\1/p' "$list" | head -n 1)
			page=$((page + 1))
		done
		rm -f "$list"
		[ -n "$version" ] || die "no pm2go-v* release found in the newest $((page - 1)) page(s) of releases of $REPO (pass --version)"
	fi
	case $version in
	pm2go-v*) ;;
	v[0-9]*) version=pm2go-$version ;;
	[0-9]*) version=pm2go-v$version ;;
	*) die "version '$version' is not like pm2go-v1.2.3" ;;
	esac
	base=https://github.com/$REPO/releases/download/$version
fi

asset=pm2go-linux-$arch
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM

echo "installing $asset from $base"
fetch "$base/SHA256SUMS" "$tmp/SHA256SUMS"
fetch "$base/$asset" "$tmp/$asset"

want=$(awk -v f="$asset" '$2 == f || $2 == "*" f { print $1; exit }' "$tmp/SHA256SUMS")
[ -n "$want" ] || die "SHA256SUMS has no entry for $asset"
got=$(hash_of "$tmp/$asset")
if [ "$want" != "$got" ]; then
	die "checksum mismatch for $asset: expected $want, got $got; nothing installed"
fi
echo "checksum ok ($got)"

if [ "$dry" -eq 1 ]; then
	echo "dry run: would install to $dir/pm2go"
	exit 0
fi

mkdir -p "$dir" || die "cannot create $dir (run as root or pass --dir)"
chmod 0755 "$tmp/$asset"
# Copy next to the target, then rename: a running pm2go is never overwritten in place.
cp "$tmp/$asset" "$dir/.pm2go.new" || die "cannot write to $dir (run as root or pass --dir)"
mv -f "$dir/.pm2go.new" "$dir/pm2go"
echo "installed $dir/pm2go"
"$dir/pm2go" version || echo "warning: $dir/pm2go did not report a version" >&2

if [ -n "$startup" ]; then
	echo "running: pm2go startup $startup"
	"$dir/pm2go" startup "$startup"
fi

if [ -n "$hub" ]; then
	echo "running: pm2go startup daemon"
	"$dir/pm2go" startup daemon || die "could not install the agent service"
	n=0
	until printf '%s\n' "$key" | "$dir/pm2go" link --hub "$hub" --key-stdin ${machine:+--name "$machine"}; do
		n=$((n + 1))
		[ "$n" -lt 20 ] || die "pm2go link failed; the binary is installed, run pm2go link yourself"
		sleep 1
	done
fi
