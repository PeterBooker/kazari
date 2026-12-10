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
printf '%s\n' "kazari $*" >>"$CALLS"
case "$*" in
ci-key)
	[ -z "${KAZARI_CIKEY_CODE:-}" ] || exit "$KAZARI_CIKEY_CODE"
	printf '%s\n' "${KAZARI_CIKEY:-kzk_cijob}"
	exit 0
	;;
esac
printf '%s\n' "with ${KAZARI_TOKEN:-no token}" >>"$CALLS"
case "$*" in
*deploy*)
	[ -z "${KAZARI_STDERR:-}" ] || printf '%s\n' "$KAZARI_STDERR" >&2
	# KAZARI_DEPLOY_CODES lists the exit code of each deploy in turn.
	n=$(grep -c 'deploy' "$CALLS")
	code=$(printf '%s' "${KAZARI_DEPLOY_CODES:-0}" | cut -d ' ' -f "$n")
	[ "${code:-0}" = 0 ] || exit "$code"
	if [ -n "${KAZARI_RESULT:-}" ]; then
		printf '%s\n' "$KAZARI_RESULT"
	else
		cat "$(dirname "$0")/../result.json"
	fi
	;;
*restore*) exit "${KAZARI_RESTORE_CODE:-0}" ;;
*unstale*) ;;
*stale*)
	[ -z "${KAZARI_STDERR:-}" ] || printf '%s\n' "$KAZARI_STDERR" >&2
	exit "${KAZARI_STALE_CODE:-0}"
	;;
esac
STUB
cat >"$work/bin/gh" <<'STUB'
#!/bin/sh
printf '%s\n' "gh $*" >>"$CALLS"
[ -z "${GH_FAILS:-}" ] || {
	echo '{"message":"Resource not accessible by integration"}'
	exit 1
}
# The listing answers as gh does: the comments, through the --jq filter.
jq=""
while [ $# -gt 0 ]; do
	[ "$1" != --jq ] || jq=$2
	shift
done
[ -z "$jq" ] || printf '%s' "${GH_COMMENTS:-[]}" | jq -r "$jq"
STUB
chmod +x "$work/bin/kazari" "$work/bin/gh"
cat >"$work/result.json" <<'JSON'
{"url":"https://demo-pr-7.art.example.com/","version":3,"version_url":"https://demo-pr-7--v3.art.example.com/",
 "warnings":["index.html refers to a\\nb.png, which is not in this version"]}
JSON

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

report() {
	echo "FAIL $name: $1" >&2
	sed 's/^/    /' "$work/$2" >&2
	failed=1
}

# want <file> <text> fails the case unless the file holds the text.
want() {
	grep -qF -- "$2" "$work/$1" || report "$1 lacks: $2" "$1"
}

# wantline <file> <line> fails the case unless the file holds that whole line.
wantline() {
	grep -qxF -- "$2" "$work/$1" || report "$1 lacks the line: $2" "$1"
}

# wantnot <file> <text> fails the case if the file holds the text.
wantnot() {
	! grep -qF -- "$2" "$work/$1" || report "$1 holds: $2" "$1"
}

# wantquiet <line> fails the case unless the log holds the line between a
# line that switches the runner's commands off and the line that ends it.
wantquiet() {
	awk -v want="$1" '
		word == "" && /^::stop-commands::[0-9a-f]+$/ { word = substr($0, 18); next }
		word != "" && $0 == "::" word "::" { word = ""; next }
		word != "" && $0 == want { found = 1 }
		END { exit !found }
	' "$work/log" || report "the log lacks, with the runner's commands off, the line: $1" log
}

wantcode() {
	[ "$code" = "$1" ] || report "exit code $code, want $1" log
}

pull() {
	printf '{"action":"%s","pull_request":{"number":7,"head":{"sha":"fedcba9876543210"}}}' "$1"
}
others='[{"id":11,"body":"Looks good"},{"id":12,"body":"<!-- kazari:other-pr-7 -->\nold"},{"id":13,"body":"see <!-- kazari:demo-pr-7 -->"}]'
mine='[{"id":11,"body":"Looks good"},{"id":4242,"body":"<!-- kazari:demo-pr-7 -->\n**Preview:** x"},{"id":4243,"body":"<!-- kazari:demo-pr-7 -->\nlater"}]'

run "a push to a pull request" pull_request "$(pull synchronize)" GH_COMMENTS="$others"
wantcode 0
wantline calls "kazari --json deploy $work/dist --slug demo-pr-7 --label fedcba9"
want calls "gh api -X POST repos/acme/Demo/statuses/fedcba9876543210 -f state=pending"
wantline calls "gh api -X POST repos/acme/Demo/issues/7/comments -f body=<!-- kazari:demo-pr-7 -->"
wantline calls "**Preview:** https://demo-pr-7.art.example.com/"
wantline calls "gh api -X POST repos/acme/Demo/statuses/fedcba9876543210 -f state=success -f context=kazari / demo-pr-7 -f description=Version 3 is deployed -f target_url=https://demo-pr-7.art.example.com/"
wantline output "slug=demo-pr-7"
wantline output "url=https://demo-pr-7.art.example.com/"
wantline output "version=3"
wantline output "version-url=https://demo-pr-7--v3.art.example.com/"
want summary "https://demo-pr-7.art.example.com/"
# A backslash in a page's warning stays in its line, whatever the shell.
wantline log '::warning::index.html refers to a\nb.png, which is not in this version'
wantnot calls "unstale"
wantnot calls "restore"
wantnot calls "PATCH"

run "a second push updates the comment" pull_request "$(pull synchronize)" GH_COMMENTS="$mine"
wantcode 0
wantline calls "gh api -X PATCH repos/acme/Demo/issues/comments/4242 -f body=<!-- kazari:demo-pr-7 -->"
wantnot calls "issues/7/comments -f body"

run "the same from pull_request_target" pull_request_target "$(pull opened)"
wantcode 0
wantline calls "kazari --json deploy $work/dist --slug demo-pr-7 --label fedcba9"
want calls "repos/acme/Demo/issues/7/comments -f body"

run "a reopened pull request" pull_request "$(pull reopened)"
wantcode 0
wantline calls "kazari unstale demo-pr-7"

run "a reopened pull request whose page is in the bin" pull_request "$(pull reopened)" KAZARI_DEPLOY_CODES="4 0"
wantcode 0
wantline calls "kazari restore demo-pr-7"
wantline log "restored demo-pr-7 from the bin"
wantline output "url=https://demo-pr-7.art.example.com/"
want calls "-f state=success"

run "a conflict that is not the bin" pull_request "$(pull synchronize)" KAZARI_DEPLOY_CODES="4 0" KAZARI_RESTORE_CODE=4
wantcode 1
want calls "-f state=failure"
wantnot output "url="

run "a closed pull request" pull_request "$(pull closed)" INPUT_GRACE=2w GH_COMMENTS="$mine"
wantcode 0
wantline calls "kazari stale demo-pr-7 --grace 2w"
wantline calls "gh api -X PATCH repos/acme/Demo/issues/comments/4242 -f body=<!-- kazari:demo-pr-7 -->"
want calls "The preview \`demo-pr-7\` is retired"
wantnot calls "deploy"
wantnot calls "statuses"

run "a closed pull request that never deployed" pull_request "$(pull closed)" KAZARI_STALE_CODE=3
wantcode 0
wantline log "there is no page demo-pr-7 to retire"
wantnot calls "gh api"

run "a closed pull request the key may not retire" pull_request "$(pull closed)" KAZARI_STALE_CODE=6
wantcode 6

run "a push to a branch" push '{"ref":"refs/heads/main"}' INPUT_SLUG=demo INPUT_VISIBILITY=members INPUT_LABEL=nightly
wantcode 0
wantline calls "kazari --json deploy $work/dist --slug demo --label nightly --visibility members"
want calls "repos/acme/Demo/statuses/0123456789abcdef -f state=success -f context=kazari / demo"
wantnot calls "comments"

run "a push without a slug" push '{"ref":"refs/heads/main"}'
wantcode 1
want log "::error::the slug input is empty"
wantnot calls "kazari"

run "comment and status turned off" pull_request "$(pull synchronize)" INPUT_COMMENT=false INPUT_STATUS=false
wantcode 0
want calls "kazari --json deploy"
wantnot calls "gh api"

run "a deploy that fails" pull_request "$(pull synchronize)" KAZARI_DEPLOY_CODES=1
wantcode 1
want calls "-f state=failure -f context=kazari / demo-pr-7 -f description=The deploy to Kazari failed"
wantnot calls "comments -f body"
wantnot calls "restore"

run "a deploy that prints no address" pull_request "$(pull synchronize)" KAZARI_RESULT='{}'
wantcode 1
want log "::error::kazari deploy printed no address"

run "a deploy that prints an address of two lines" pull_request "$(pull synchronize)" \
	KAZARI_RESULT='{"url":"https://demo-pr-7.art.example.com/\nslug=other\n::add-mask::e","version":3}'
wantcode 1
want log "::error::the result of kazari deploy holds a line break"
wantnot output "url="
wantnot output "slug=other"
wantnot log "::add-mask::e"
wantnot summary "Deployed"

run "a deploy that prints an address with a command in it" pull_request "$(pull synchronize)" \
	KAZARI_RESULT='{"url":"https://demo-pr-7.art.example.com/##[add-mask]e","version":3}'
wantcode 1
want log "::error::the result of kazari deploy holds ##["
wantnot output "url="
wantnot summary "Deployed"

run "a deploy that prints no address but a command" pull_request "$(pull synchronize)" KAZARI_RESULT='{"x":"##[add-mask]e"}'
wantcode 1
wantquiet '{"x":"##[add-mask]e"}'
want log "::error::kazari deploy printed no address"

run "a warning that holds a carriage return" pull_request "$(pull synchronize)" \
	KAZARI_RESULT='{"url":"https://demo-pr-7.art.example.com/","version":3,"warnings":["index.html refers to a\r::add-mask::e"]}'
wantcode 0
wantline log "::warning::index.html refers to a::add-mask::e"

# What kazari itself writes to the log is no command to the runner.
run "a deploy that writes a command to the log" pull_request "$(pull synchronize)" KAZARI_STDERR="::add-mask::e"
wantcode 0
wantquiet "::add-mask::e"

run "a retirement that writes a command to the log" pull_request "$(pull closed)" KAZARI_STDERR="::add-mask::e" KAZARI_STALE_CODE=6
wantcode 6
wantquiet "::add-mask::e"

run "a token that may not comment" pull_request "$(pull synchronize)" GH_FAILS=1
wantcode 0
wantline output "url=https://demo-pr-7.art.example.com/"
want log "::warning::could not comment on the pull request"
want log "::warning::could not set the commit status"
wantnot calls "PATCH"

run "no token and no OIDC token" pull_request "$(pull synchronize)" KAZARI_TOKEN=
wantcode 1
want log "::error::the token input is empty and the job has no OIDC token"
want log "id-token: write"
wantnot calls "kazari"

oidc_url=https://runner.example/idtoken

# keyless <name> <event> <payload> [VAR=value ...] runs the script as a job
# with no token input and the permission id-token: write.
keyless() {
	n=$1 e=$2 p=$3
	shift 3
	run "$n" "$e" "$p" KAZARI_TOKEN= ACTIONS_ID_TOKEN_REQUEST_URL="$oidc_url" ACTIONS_ID_TOKEN_REQUEST_TOKEN=runner_test "$@"
}

run "half an OIDC request" pull_request "$(pull synchronize)" KAZARI_TOKEN= ACTIONS_ID_TOKEN_REQUEST_URL="$oidc_url"
wantcode 1
want log "::error::the token input is empty and the job has no OIDC token"
wantnot calls "kazari"

keyless "no token, with an OIDC token" pull_request "$(pull reopened)" KAZARI_DEPLOY_CODES="4 0"
wantcode 0
wantline calls "kazari ci-key"
wantline log "::add-mask::kzk_cijob"
wantline calls "kazari restore demo-pr-7"
wantline calls "kazari unstale demo-pr-7"
wantline calls "with kzk_cijob"
wantnot calls "with no token"
wantline output "url=https://demo-pr-7.art.example.com/"
[ "$(grep -c '^kazari ci-key$' "$work/calls")" = 1 ] || report "ci-key ran more than once" calls

keyless "a keyless closed pull request" pull_request "$(pull closed)"
wantcode 0
wantline calls "kazari ci-key"
wantline calls "kazari stale demo-pr-7 --grace 3d"
wantline calls "with kzk_cijob"
wantnot calls "with no token"

keyless "a key of two lines" pull_request "$(pull synchronize)" KAZARI_CIKEY='kzk_cijob
::add-mask::e'
wantcode 1
want log "::error::the key from kazari ci-key holds a line break"
wantnot log "::add-mask::"
wantnot calls "deploy"

keyless "a repository that is no trusted publisher" pull_request "$(pull synchronize)" KAZARI_CIKEY_CODE=6
wantcode 6
want log "::error::kazari ci-key gave no key"
wantnot calls "deploy"
wantnot calls "gh api"

run "a token goes without ci-key" pull_request "$(pull synchronize)" \
	ACTIONS_ID_TOKEN_REQUEST_URL="$oidc_url" ACTIONS_ID_TOKEN_REQUEST_TOKEN=runner_test
wantcode 0
wantnot calls "ci-key"
wantline calls "with kzk_test"

run "a directory that is not there" pull_request "$(pull synchronize)" INPUT_DIR="$work/missing"
wantcode 1
want log "which does not exist"

run "a long repository name" pull_request "$(pull synchronize)" GITHUB_REPOSITORY="acme/A_Very.Long--Repository__Name-that-goes-on-and-on-past-the-limit-of-a-slug"
wantcode 0
wantline output "slug=a-very-long-repository-name-that-goes-on-and-on-past-the-l-pr-7"

run "a name cut at a hyphen" pull_request "$(pull synchronize)" GITHUB_REPOSITORY="acme/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-bbbb"
wantcode 0
wantline output "slug=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-pr-7"

run "a name with no letter" pull_request "$(pull synchronize)" GITHUB_REPOSITORY="acme/_"
wantcode 0
wantline output "slug=pr-7"

if [ "$failed" != 0 ]; then
	exit 1
fi
echo "action tests passed"
