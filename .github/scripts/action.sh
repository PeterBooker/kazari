#!/bin/sh
# The body of the Kazari action (action.yml): deploys a directory with the
# kazari CLI, posts the address as one pull request comment and a commit
# status, and marks the page stale when the pull request closes. It reads the
# action's inputs as INPUT_* and the event GitHub describes in the
# environment, and needs kazari, gh and jq on the PATH. Without KAZARI_TOKEN
# it exchanges the job's OIDC token for a key with kazari ci-key.
#
#   KAZARI_URL=... KAZARI_TOKEN=... GH_TOKEN=... INPUT_DIR=dist .github/scripts/action.sh
set -eu

# One stream: the runner reads the two apart and may take a line of one
# before an earlier line of the other, and the lines that switch its commands
# off and on have to stay around what they bracket.
exec 2>&1

# printf, never echo: a page's warning or a file's name may hold a
# backslash, which some shells' echo would turn into a line of its own, and
# a line is a command to the runner.
say() {
	printf '%s\n' "$*"
}

fail() {
	say "::error::$*" >&2
	exit 1
}

warn() {
	say "::warning::$*" >&2
}

nl='
'
cr=$(printf '\r')

# plain <what> <value> fails on a value that holds a line break or ##[: each
# line of the log may be a command to the runner, in either of its forms, and
# each line of GITHUB_OUTPUT is an output, and these values are the
# instance's to choose.
plain() {
	case "$2" in
	*"$nl"* | *"$cr"*) fail "$1 holds a line break" ;;
	*'##['*) fail "$1 holds ##[, which starts a command to the runner" ;;
	esac
}

# commands_off and commands_on go around what kazari writes to the log: it
# names the directory's files and repeats the page's warnings and the
# instance's errors.
commands_off() {
	resume=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
	[ -n "$resume" ] || fail "could not read /dev/urandom for the word that switches the runner's commands back on"
	say "::stop-commands::$resume"
}

commands_on() {
	say "::$resume::"
}

# deploy leaves kazari's output in result and its exit code in code.
deploy() {
	commands_off
	code=0
	result=$(kazari --json "$@") || code=$?
	commands_on
}

# slug_for <name> <suffix> prints a slug made of the name and the suffix,
# cut so that the suffix, which tells the pages of a repository apart, stays.
slug_for() {
	suffix=$2
	name=$(printf %s "$1" | tr '[:upper:]' '[:lower:]' | sed -e 's/[^a-z0-9]\{1,\}/-/g' -e 's/^-//' -e 's/-$//')
	name=$(printf %s "$name" | cut -c "1-$((63 - ${#suffix}))" | sed -e 's/-$//')
	# A name with no letter or digit leaves the suffix alone, less its hyphen.
	[ -n "$name" ] || suffix=${suffix#-}
	printf '%s%s' "$name" "$suffix"
}

# comment <body> creates the page's comment on the pull request, or updates
# the one an earlier run made, which the marker finds.
comment() {
	[ "${INPUT_COMMENT:-true}" = true ] && [ -n "$pr" ] || return 0
	marker="<!-- kazari:$slug -->"
	body="$marker
$1"
	id=$(gh api "repos/$GITHUB_REPOSITORY/issues/$pr/comments" --paginate \
		--jq ".[] | select(.body | startswith(\"$marker\")) | .id" | head -n 1) || id=""
	# A failed listing prints the API's error, which is no id.
	case "$id" in
	*[!0-9]*) id="" ;;
	esac
	if [ -n "$id" ]; then
		gh api -X PATCH "repos/$GITHUB_REPOSITORY/issues/comments/$id" -f body="$body" >/dev/null ||
			warn "could not update the pull request comment: the job needs pull-requests: write"
	else
		gh api -X POST "repos/$GITHUB_REPOSITORY/issues/$pr/comments" -f body="$body" >/dev/null ||
			warn "could not comment on the pull request: the job needs pull-requests: write"
	fi
}

# status <state> <description> [url] sets the page's status on the commit.
status() {
	[ "${INPUT_STATUS:-true}" = true ] && [ -n "$sha" ] || return 0
	set -- "$1" "$2" "${3:-}"
	if [ -n "$3" ]; then
		gh api -X POST "repos/$GITHUB_REPOSITORY/statuses/$sha" -f state="$1" -f context="kazari / $slug" \
			-f description="$2" -f target_url="$3" >/dev/null
	else
		gh api -X POST "repos/$GITHUB_REPOSITORY/statuses/$sha" -f state="$1" -f context="kazari / $slug" \
			-f description="$2" >/dev/null
	fi || warn "could not set the commit status: the job needs statuses: write"
}

for tool in kazari jq; do
	command -v "$tool" >/dev/null 2>&1 || fail "$tool is not on the PATH: the action needs kazari, jq and gh"
done
if ! command -v gh >/dev/null 2>&1; then
	warn "gh is not on the PATH, so no comment is posted and no status set"
	INPUT_COMMENT=false
	INPUT_STATUS=false
fi

[ -n "${KAZARI_URL:-}" ] || fail "the url input is empty: set it to the instance's API address, such as https://api.art.example.com"
if [ -z "${KAZARI_TOKEN:-}" ] && { [ -z "${ACTIONS_ID_TOKEN_REQUEST_URL:-}" ] || [ -z "${ACTIONS_ID_TOKEN_REQUEST_TOKEN:-}" ]; }; then
	fail "the token input is empty and the job has no OIDC token: pass an API key from a secret, or give the job the permission id-token: write for a repository that is a trusted publisher; a pull request from a fork gets neither"
fi

event=${GITHUB_EVENT_NAME:-}
payload=${GITHUB_EVENT_PATH:-/dev/null}
pr=""
change=""
sha=${GITHUB_SHA:-}
case "$event" in
pull_request | pull_request_target)
	pr=$(jq -r '.pull_request.number // empty' "$payload")
	change=$(jq -r '.action // empty' "$payload")
	head=$(jq -r '.pull_request.head.sha // empty' "$payload")
	[ -z "$head" ] || sha=$head
	;;
esac

slug=${INPUT_SLUG:-}
if [ -z "$slug" ]; then
	[ -n "$pr" ] || fail "the slug input is empty: outside a pull request there is no number to name the page by"
	slug=$(slug_for "${GITHUB_REPOSITORY#*/}" "-pr-$pr")
fi
say "slug=$slug" >>"$GITHUB_OUTPUT"

if [ -z "${KAZARI_TOKEN:-}" ]; then
	code=0
	KAZARI_TOKEN=$(kazari ci-key) || code=$?
	if [ "$code" != 0 ] || [ -z "$KAZARI_TOKEN" ]; then
		say "::error::kazari ci-key gave no key for the job's OIDC token: its message above says why" >&2
		[ "$code" != 0 ] || code=1
		exit "$code"
	fi
	plain "the key from kazari ci-key" "$KAZARI_TOKEN"
	say "::add-mask::$KAZARI_TOKEN"
	export KAZARI_TOKEN
fi

grace=${INPUT_GRACE:-3d}
if [ "$change" = closed ]; then
	commands_off
	code=0
	kazari stale "$slug" --grace "$grace" || code=$?
	commands_on
	case "$code" in
	0) comment "The preview \`$slug\` is retired: the pull request closed, and Kazari takes the page offline in $grace." ;;
	# Not found: the pull request closed before any run deployed.
	3) say "there is no page $slug to retire" ;;
	*) exit "$code" ;;
	esac
	exit 0
fi

dir=${INPUT_DIR:-.}
[ -e "$dir" ] || fail "the dir input names $dir, which does not exist: build the site before this step"
label=${INPUT_LABEL:-}
[ -n "$label" ] || label=$(printf %s "$sha" | cut -c 1-7)

set -- deploy "$dir" --slug "$slug"
[ -z "$label" ] || set -- "$@" --label "$label"
[ -z "${INPUT_VISIBILITY:-}" ] || set -- "$@" --visibility "$INPUT_VISIBILITY"
status pending "Deploying to Kazari"
deploy "$@"
# A conflict may be the page in the bin: a pull request that was closed, had
# its page deleted and is open again. Restoring fails for any other conflict.
if [ "$code" = 4 ] && kazari restore "$slug" >/dev/null 2>&1; then
	say "restored $slug from the bin"
	deploy "$@"
fi
if [ "$code" != 0 ]; then
	status failure "The deploy to Kazari failed"
	fail "kazari deploy failed"
fi
# A page reopened with the files it closed with gets no new version, which
# is what ends a grace period.
if [ "$change" = reopened ]; then
	kazari unstale "$slug" >/dev/null 2>&1 || true
fi

url=$(printf %s "$result" | jq -r '.url // empty')
version=$(printf %s "$result" | jq -r '.version // empty')
version_url=$(printf %s "$result" | jq -r '.version_url // empty')
if [ -z "$url" ]; then
	commands_off
	say "$result"
	commands_on
	fail "kazari deploy printed no address: what it printed is above"
fi
plain "the result of kazari deploy" "$url$version$version_url"
{
	say "url=$url"
	say "version=$version"
	say "version-url=$version_url"
} >>"$GITHUB_OUTPUT"

say "Deployed $slug version $version: $url"
say "Deployed \`$slug\` version $version: $url" >>"$GITHUB_STEP_SUMMARY"
printf %s "$result" | jq -r '.warnings // [] | .[]' | tr -d '\r' | while IFS= read -r line; do
	warn "$line"
done
comment "**Preview:** $url

Version $version of \`$slug\`, from $label. This version stays at $version_url."
status success "Version $version is deployed" "$url"
