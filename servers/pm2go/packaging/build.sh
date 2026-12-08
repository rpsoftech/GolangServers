#!/bin/sh
# Builds the deb and rpm packages for linux/amd64 and linux/arm64 and writes
# SHA256SUMS over the binaries, packages and (when pm2go-windows-amd64.exe is
# there) the Windows zip pm2go-VERSION-windows-amd64.zip in the directory.
#
# Usage: build.sh VERSION DISTDIR
#   VERSION  release tag (pm2go-v1.2.3), plain version (1.2.3) or a semver
#            prerelease such as 0.0.0-ci.gabc1234 (pull request builds)
#   DISTDIR  must hold pm2go-linux-amd64 and pm2go-linux-arm64 (the release
#            binaries); packages and SHA256SUMS are written next to them
# Environment: NFPM is the nfpm command (default nfpm). CI installs the version
# pinned in .github/workflows/pm2go-packages.yml.
set -eu

NFPM=${NFPM:-nfpm}

die() {
	echo "build.sh: $*" >&2
	exit 1
}

[ $# -eq 2 ] || die "usage: build.sh VERSION DISTDIR"
tag=$1
dist=$2
[ -d "$dist" ] || die "$dist is not a directory"

version=${tag#pm2go-}
version=${version#v}
case $version in
[0-9]*.[0-9]*.[0-9]*) ;;
*) die "version '$tag' is not like pm2go-v1.2.3 or 1.2.3" ;;
esac

here=$(cd "$(dirname "$0")" && pwd)
dist=$(cd "$dist" && pwd)

for arch in amd64 arm64; do
	[ -f "$dist/pm2go-linux-$arch" ] || die "missing $dist/pm2go-linux-$arch"
done

if command -v sha256sum >/dev/null 2>&1; then
	sum() { sha256sum "$@"; }
elif command -v shasum >/dev/null 2>&1; then
	sum() { shasum -a 256 "$@"; }
else
	die "need sha256sum or shasum"
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM

# render FILE ARCH: nfpm.yaml with the placeholders filled in. Rendering here
# instead of relying on nfpm's environment expansion (which does not cover
# file paths unless asked) keeps the tool's behaviour out of the picture.
esc() { printf '%s' "$1" | sed 's/[&|\\]/\\&/g'; }
render() {
	sed -e "s|\${VERSION}|$(esc "$version")|g" \
		-e "s|\${ARCH}|$1|g" \
		-e "s|\${BIN}|$(esc "$dist/pm2go-linux-$1")|g" \
		-e "s|\${README}|$(esc "$here/README.package")|g" \
		"$here/nfpm.yaml" >"$tmp/nfpm-$1.yaml"
}

for arch in amd64 arm64; do
	render "$arch"
	case $arch in
	amd64) rpmarch=x86_64 ;;
	*) rpmarch=aarch64 ;;
	esac
	for fmt in deb rpm; do
		case $fmt in
		deb) out="pm2go_${version}_${arch}.deb" ;;
		*) out="pm2go-${version}-1.${rpmarch}.rpm" ;;
		esac
		VERSION=$version ARCH=$arch BIN=$dist/pm2go-linux-$arch README=$here/README.package \
			"$NFPM" package --config "$tmp/nfpm-$arch.yaml" --packager "$fmt" --target "$dist/$out" ||
			die "nfpm failed for $out"
		[ -s "$dist/$out" ] || die "nfpm wrote no $out"
	done
done

# Windows zip: when the release job built pm2go-windows-amd64.exe, it is zipped
# as pm2go.exe (what install.ps1 expects) and listed in SHA256SUMS. The exe
# itself is not a release asset.
if [ -f "$dist/pm2go-windows-amd64.exe" ]; then
	command -v zip >/dev/null 2>&1 || die "need zip to build the Windows zip"
	mkdir "$tmp/win"
	cp "$dist/pm2go-windows-amd64.exe" "$tmp/win/pm2go.exe"
	out="pm2go-${version}-windows-amd64.zip"
	rm -f "$dist/$out"
	(cd "$tmp/win" && zip -q -X "$dist/$out" pm2go.exe) || die "zip failed for $out"
fi

# One checksum file for binaries, packages and the Windows zip, sorted so it is stable.
(
	cd "$dist"
	set -- pm2go-linux-* pm2go_*.deb pm2go-*.rpm
	for z in pm2go-*-windows-amd64.zip; do
		if [ -f "$z" ]; then set -- "$@" "$z"; fi
	done
	sum "$@" | sort -k2 >SHA256SUMS
)
echo "built in $dist:"
cat "$dist/SHA256SUMS"
