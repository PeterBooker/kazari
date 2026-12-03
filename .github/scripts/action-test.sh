#!/bin/sh
# Tests action.sh against stand-ins for kazari and gh that record how they
# were called, one case per event the action answers.
#
#   .github/scripts/action-test.sh
set -eu

script=$(dirname "$(realpath "$0")")/action.sh
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
failed=0

mkdir "$work/bin" "$work/dist"
cat >"$work/bin/kazari" <<'STUB'
#!/bin/sh
echo "kazari $*" >>"$CALLS"
case "$*" in
*deploy*)
	[ "${KAZARI_FAILS:-}" != deploy ] || exit 1
	echo '{"url":"https://demo-pr-7.art.example.com/","version":3,"version_url":"https://demo-pr-7--v3.art.example.com/","warnings":["index.html refers to logo.png, which is not in this version"]}'
	;;
*stale*) exit "${KAZARI_STALE_CODE:-0}" ;;
esac
STUB
cat >"$work/bin/gh" <<'STUB'
#!/bin/sh
echo "gh $*" >>"$CALLS"
case "$*" in
*"--paginate"*) [ -z "${GH_COMMENT_ID:-}" ] || echo "$GH_COMMENT_ID" ;;
esac
STUB
chmod +x "$work/bin/kazari" "$work/bin/gh"

# run <name> <event> <payload> [VAR=value ...] runs the script once and
# leaves its calls, outputs, summary, log and exit code in $work.
run() {
	name=$1 event=$2
	printf '%s' "$3" >"$work/event.json"
	shift 3
	: >"$work/calls"
	: >"$work/output"
	: >"$work/summary"
	code=0
	env -i PATH="$work/bin:$PATH" CALLS="$work/calls" \
		KAZARI_URL=https://api.art.example.com KAZARI_TOKEN=kzk_test GH_TOKEN=ghs_test \
		GITHUB_EVENT_NAME="$event" GITHUB_EVENT_PATH="$work/event.json" GITHUB_REPOSITORY=acme/Demo \
		GITHUB_SHA=0123456789abcdef GITHUB_OUTPUT="$work/output" GITHUB_STEP_SUMMARY="$work/summary" \
		INPUT_DIR="$work/dist" "$@" sh "$script" >"$work/log" 2>&1 || code=$?
}

# want <file> <text> fails the case unless the file holds the text.
want() {
	if ! grep -qF -- "$2" "$work/$1"; then
		echo "FAIL $name: $1 lacks: $2" >&2
		sed 's/^/    /' "$work/$1" >&2
		failed=1
	fi
}

# wantnot <file> <text> fails the case if the file holds the text.
wantnot() {
	if grep -qF -- "$2" "$work/$1"; then
		echo "FAIL $name: $1 holds: $2" >&2
		failed=1
	fi
}

wantcode() {
	if [ "$code" != "$1" ]; then
		echo "FAIL $name: exit code $code, want $1" >&2
		sed 's/^/    /' "$work/log" >&2
		failed=1
	fi
}

opened='{"action":"synchronize","pull_request":{"number":7,"head":{"sha":"fedcba9876543210"}}}'

run "a push to a pull request" pull_request "$opened"
wantcode 0
want calls "kazari --json deploy $work/dist --slug demo-pr-7 --label fedcba9"
want calls "gh api -X POST repos/acme/Demo/statuses/fedcba9876543210 -f state=pending"
want calls "gh api -X POST repos/acme/Demo/issues/7/comments -f body=<!-- kazari:demo-pr-7 -->"
want calls "**Preview:** https://demo-pr-7.art.example.com/"
want calls "-f state=success -f context=kazari / demo-pr-7 -f description=Version 3 is deployed -f target_url=https://demo-pr-7.art.example.com/"
want output "slug=demo-pr-7"
want output "url=https://demo-pr-7.art.example.com/"
want output "version=3"
want output "version-url=https://demo-pr-7--v3.art.example.com/"
want summary "https://demo-pr-7.art.example.com/"
want log "::warning::index.html refers to logo.png, which is not in this version"
wantnot calls "unstale"

run "a second push updates the comment" pull_request "$opened" GH_COMMENT_ID=4242
wantcode 0
want calls "gh api -X PATCH repos/acme/Demo/issues/comments/4242 -f body=<!-- kazari:demo-pr-7 -->"
wantnot calls "issues/7/comments -f body"

run "a reopened pull request" pull_request '{"action":"reopened","pull_request":{"number":7,"head":{"sha":"fedcba9876543210"}}}'
wantcode 0
want calls "kazari unstale demo-pr-7"

run "a closed pull request" pull_request '{"action":"closed","pull_request":{"number":7,"head":{"sha":"fedcba9876543210"}}}' INPUT_GRACE=2w
wantcode 0
want calls "kazari stale demo-pr-7 --grace 2w"
want calls "The preview \`demo-pr-7\` is retired"
wantnot calls "deploy"
wantnot calls "statuses"

run "a closed pull request that never deployed" pull_request '{"action":"closed","pull_request":{"number":7,"head":{"sha":"f"}}}' KAZARI_STALE_CODE=3
wantcode 0
want log "there is no page demo-pr-7 to retire"
wantnot calls "gh api"

run "a closed pull request the key may not retire" pull_request '{"action":"closed","pull_request":{"number":7,"head":{"sha":"f"}}}' KAZARI_STALE_CODE=6
wantcode 6

run "a push to a branch" push '{"ref":"refs/heads/main"}' INPUT_SLUG=demo INPUT_VISIBILITY=members INPUT_LABEL=nightly
wantcode 0
want calls "kazari --json deploy $work/dist --slug demo --label nightly --visibility members"
want calls "repos/acme/Demo/statuses/0123456789abcdef -f state=success -f context=kazari / demo"
wantnot calls "comments"

run "a push without a slug" push '{"ref":"refs/heads/main"}'
wantcode 1
want log "::error::the slug input is empty"
wantnot calls "kazari"

run "comment and status turned off" pull_request "$opened" INPUT_COMMENT=false INPUT_STATUS=false
wantcode 0
want calls "kazari --json deploy"
wantnot calls "gh api"

run "a deploy that fails" pull_request "$opened" KAZARI_FAILS=deploy
wantcode 1
want calls "-f state=failure -f context=kazari / demo-pr-7 -f description=The deploy to Kazari failed"
wantnot calls "comments -f body"

run "no token" pull_request "$opened" KAZARI_TOKEN=
wantcode 1
want log "::error::the token input is empty"

run "a directory that is not there" pull_request "$opened" INPUT_DIR="$work/missing"
wantcode 1
want log "which does not exist"

run "a long repository name" pull_request "$opened" GITHUB_REPOSITORY="acme/A_Very.Long--Repository__Name-that-goes-on-and-on-past-the-limit-of-a-slug"
wantcode 0
want output "slug=a-very-long-repository-name-that-goes-on-and-on-past-the-l-pr-7"

if [ "$failed" != 0 ]; then
	exit 1
fi
echo "action tests passed"
