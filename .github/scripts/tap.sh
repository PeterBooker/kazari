#!/bin/sh
# Puts the Homebrew cask goreleaser wrote into the tap: one commit with the
# cask at Casks/kazari.rb, or none when the tap holds it already. Git must be
# able to push to the tap, as it can after gh auth setup-git.
#
#   .github/scripts/tap.sh dist/homebrew/Casks/kazari.rb https://github.com/PeterBooker/homebrew-tap.git 1.1.0
set -eu

cask=$(realpath "$1")
tap=$2
version=$3

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
git clone --quiet --depth 1 "$tap" "$work/tap"
cd "$work/tap"
mkdir -p Casks
cp "$cask" Casks/kazari.rb
git add Casks/kazari.rb
if git diff --cached --quiet; then
	echo "the tap already holds the cask of $version"
	exit 0
fi
git -c user.name="github-actions[bot]" -c user.email="41898282+github-actions[bot]@users.noreply.github.com" \
	commit --quiet -m "kazari $version"
git push --quiet origin HEAD
echo "pushed the cask of $version to the tap"
