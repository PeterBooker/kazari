#!/bin/sh
# Tests tap.sh against a tap in a temporary directory: the first push adds
# the cask in one commit, the same cask again adds none, and a new one
# replaces it.
#
#   .github/scripts/tap-test.sh
set -eu

script=$(dirname "$(realpath "$0")")/tap.sh
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null

git init --quiet --bare --initial-branch=main "$work/tap.git"
git clone --quiet "$work/tap.git" "$work/seed" 2>/dev/null
(
	cd "$work/seed"
	echo "# tap" >README.md
	git add README.md
	git -c user.name=test -c user.email=test@example.com commit --quiet -m "start"
	git push --quiet origin HEAD:main
)

# As a URL, so that the script's shallow clone is one here too.
tap="file://$work/tap.git"

fail() {
	echo "FAIL: $*" >&2
	exit 1
}

commits() {
	git --git-dir="$work/tap.git" rev-list --count main
}

echo 'cask "kazari" do version "1.1.0" end' >"$work/kazari.rb"
"$script" "$work/kazari.rb" "$tap" 1.1.0 >"$work/log"
[ "$(commits)" = 2 ] || fail "the first push left $(commits) commits, want 2"
[ "$(git --git-dir="$work/tap.git" show main:Casks/kazari.rb)" = "$(cat "$work/kazari.rb")" ] || fail "the tap does not hold the cask"
[ "$(git --git-dir="$work/tap.git" log -1 --format=%s main)" = "kazari 1.1.0" ] || fail "the commit is not named for the version"

"$script" "$work/kazari.rb" "$tap" 1.1.0 >"$work/log"
[ "$(commits)" = 2 ] || fail "the same cask again left $(commits) commits, want 2"
grep -q "already holds" "$work/log" || fail "the second run does not say the tap holds the cask"

echo 'cask "kazari" do version "1.2.0" end' >"$work/kazari.rb"
"$script" "$work/kazari.rb" "$tap" 1.2.0 >"$work/log"
[ "$(commits)" = 3 ] || fail "a new cask left $(commits) commits, want 3"
git --git-dir="$work/tap.git" show main:Casks/kazari.rb | grep -q "1.2.0" || fail "the tap does not hold the new cask"

if "$script" "$work/kazari.rb" "file://$work/missing.git" 1.2.0 >"$work/log" 2>&1; then
	fail "a tap that is not there did not fail the script"
fi
echo "tap tests passed"
