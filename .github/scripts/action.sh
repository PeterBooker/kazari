#!/bin/sh
# The body of the Kazari action (action.yml): deploys a directory with the
# kazari CLI, posts the address as one pull request comment and a commit
# status, and marks the page stale when the pull request closes. It reads the
# action's inputs as INPUT_* and the event GitHub describes in the
# environment, and needs kazari, gh and jq on the PATH.
#
#   KAZARI_URL=... KAZARI_TOKEN=... GH_TOKEN=... INPUT_DIR=dist .github/scripts/action.sh
set -eu

fail() {
	echo "::error::$*" >&2
	exit 1
}

warn() {
	echo "::warning::$*" >&2
}

# slug_for <name> <suffix> prints a slug made of the name and the suffix,
# cut so that the suffix, which tells the pages of a repository apart, stays.
slug_for() {
	suffix=$2
	name=$(printf %s "$1" | tr '[:upper:]' '[:lower:]' | sed -e 's/[^a-z0-9]\{1,\}/-/g' -e 's/^-//' -e 's/-$//')
	name=$(printf %s "$name" | cut -c "1-$((63 - ${#suffix}))" | sed -e 's/-$//')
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

[ -n "${KAZARI_URL:-}" ] || fail "the url input is empty: set it to the instance's API address, such as https://api.art.example.com"
[ -n "${KAZARI_TOKEN:-}" ] || fail "the token input is empty: pass an API key from a secret; a pull request from a fork gets no secrets"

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
echo "slug=$slug" >>"$GITHUB_OUTPUT"

grace=${INPUT_GRACE:-3d}
if [ "$change" = closed ]; then
	code=0
	kazari stale "$slug" --grace "$grace" || code=$?
	case "$code" in
	0) comment "The preview \`$slug\` is retired: the pull request closed, and Kazari takes the page offline in $grace." ;;
	# Not found: the pull request closed before any run deployed.
	3) echo "there is no page $slug to retire" ;;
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
if ! result=$(kazari --json "$@"); then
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
[ -n "$url" ] || fail "kazari deploy printed no address: $result"
{
	echo "url=$url"
	echo "version=$version"
	echo "version-url=$version_url"
} >>"$GITHUB_OUTPUT"

echo "Deployed $slug version $version: $url"
echo "Deployed \`$slug\` version $version: $url" >>"$GITHUB_STEP_SUMMARY"
printf %s "$result" | jq -r '.warnings // [] | .[]' | while IFS= read -r line; do
	warn "$line"
done
comment "**Preview:** $url

Version $version of \`$slug\`, from $label. This version stays at $version_url."
status success "Version $version is deployed" "$url"
