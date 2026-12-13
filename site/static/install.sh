#!/bin/sh
# Installs the kazari binary from a GitHub release, verified against the
# release's checksums.txt. Usage:
#
#   curl -fsSL https://kazari.io/install.sh | sh
#
#   KAZARI_VERSION=<version> ...   installs that release instead of the latest
#   KAZARI_BINDIR=~/bin ...    installs there instead of /usr/local/bin
#
# It installs only the binary. The deb and rpm packages on the release
# page add the systemd unit and the configuration files; the guide at
# https://kazari.io/docs/install/ has the manual steps.
set -eu

main() {
	repo="PeterBooker/kazari"
	version="${KAZARI_VERSION:-}"
	bindir="${KAZARI_BINDIR:-/usr/local/bin}"

	for tool in curl tar; do
		command -v "$tool" >/dev/null 2>&1 || fail "$tool is required"
	done

	case "$(uname -s)" in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	*) fail "unsupported operating system $(uname -s): this script installs on Linux and macOS; on Windows, download the zip from https://github.com/$repo/releases" ;;
	esac
	case "$(uname -m)" in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) fail "unsupported architecture $(uname -m): releases are built for amd64 and arm64" ;;
	esac
	if [ "$os" = darwin ] && [ "$arch" = amd64 ]; then
		fail "releases are built for macOS on Apple silicon only"
	fi

	if [ -z "$version" ]; then
		latest=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$repo/releases/latest") || latest=""
		case "$latest" in
		*/releases/tag/?*) version=${latest##*/} ;;
		*) fail "could not find the latest release; set KAZARI_VERSION" ;;
		esac
	fi

	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	base="https://github.com/$repo/releases/download/$version"
	archive="kazari_${version}_${os}_${arch}.tar.gz"
	echo "Downloading kazari $version for $os/$arch"
	curl -fsSL -o "$tmp/$archive" "$base/$archive" || fail "no release $version for $os/$arch at $base/$archive"
	curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt" || fail "no checksums.txt for release $version"

	(
		cd "$tmp"
		grep " $archive\$" checksums.txt >expected.txt || fail "$archive is not in checksums.txt"
		if command -v sha256sum >/dev/null 2>&1; then
			sha256sum -c expected.txt >/dev/null
		else
			shasum -a 256 -c expected.txt >/dev/null
		fi
	) || fail "checksum of $archive does not match checksums.txt"
	tar -xzf "$tmp/$archive" -C "$tmp" kazari

	if [ -w "$bindir" ] || { [ ! -e "$bindir" ] && mkdir -p "$bindir" 2>/dev/null; }; then
		install -m 0755 "$tmp/kazari" "$bindir/kazari"
	else
		echo "Installing to $bindir needs sudo"
		sudo install -m 0755 "$tmp/kazari" "$bindir/kazari"
	fi

	echo "Installed $("$bindir/kazari" version) to $bindir/kazari"
	echo
	echo "To publish to an instance, sign in with a key from https://<base>/account/:"
	echo "  kazari login --url https://api.<base>"
	echo "or set KAZARI_URL=https://api.<base> and KAZARI_TOKEN=kzk_..."
	echo "On a laptop, to try it: kazari serve --local"
	echo
	echo "On a server, set it up next (https://kazari.io/docs/install/):"
	# Releases up to 1.6.0 have no init: their configuration is written by hand.
	if "$bindir/kazari" init --help >/dev/null 2>&1; then
		echo "  sudo kazari init"
	else
		echo "  put the configuration in /etc/kazari, then run: sudo kazari check"
	fi
}

fail() {
	echo "install.sh: $*" >&2
	exit 1
}

main "$@"
