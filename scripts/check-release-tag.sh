#!/usr/bin/env bash
#
# check-release-tag.sh — fail unless a release tag names the commit
# release-commit.sh makes: B, whose one parent C is a commit main has stood at,
# adding only the dashboard build and naming the Node that built it; and R, B's
# one child on main, whose tree is C's, so main keeps C's tree and B is in its
# history. release.yml runs this before it builds anything; that the build in B
# is what C's source builds is check-release-build.sh's, which needs npm.
#
# A tag on any other commit is refused, one on a plain main commit included:
# only a release commit is sure to hold the dashboard build `go install …@<tag>`
# embeds.
#
# Usage: scripts/check-release-tag.sh <tag> <main>
set -euo pipefail

die() {
	{
		echo "check-release-tag.sh: $1"
		shift
		for line in "$@"; do echo "  $line"; done
	} >&2
	exit 1
}

[ $# -eq 2 ] || die "usage: scripts/check-release-tag.sh <tag> <main>"
tag="$1" main="$2"
b="$(git rev-parse --verify --quiet "$tag^{commit}")" ||
	die "'$tag' does not name a commit in this checkout." "run:  git fetch --tags origin"
git rev-parse --verify --quiet "$main^{commit}" >/dev/null ||
	die "'$main' does not name a commit in this checkout." "run:  git fetch origin main"
remedy="cut the release with the release-commit workflow, merge its pull request as a merge commit, and tag the commit it names B (RELEASING.md)"

read -r -a parents <<<"$(git rev-list --parents -n 1 "$b")"
[ "${#parents[@]}" -eq 2 ] ||
	die "$tag's commit $b has $((${#parents[@]} - 1)) parents; a release commit has one, the main commit it builds." "$remedy"
c="${parents[1]}"
# First-parent, not ancestry: a commit inside a merged pull request is an
# ancestor too, and main never stood at it.
grep -qxF -- "$c" <<<"$(git rev-list --first-parent "$main")" ||
	die "$tag's commit builds $c, which $main never stood at: it is unmerged, or inside a merged pull request." "$remedy"

# C's own word for the page runtime it builds: the kits and older contracts
# beside that directory are committed, so B may not touch them.
runtime="$("$(dirname "${BASH_SOURCE[0]}")/page-runtime.sh" "$c")"
# Captured, not piped into the loop, so a failing git diff fails the check.
changed="$(git diff --no-renames --name-only "$c" "$b")"
outside=()
while IFS= read -r path; do
	case "$path" in
	'' | static/dashboard/* | static/protocol/* | "$runtime"/*) ;;
	*) outside+=("$path") ;;
	esac
done <<<"$changed"
[ "${#outside[@]}" -eq 0 ] ||
	die "$tag's commit changes ${outside[*]}; a release commit adds the dashboard build and nothing else." "$remedy"

for built in static/dashboard/index.html static/protocol/protocol.js "$runtime/runtime.js"; do
	git cat-file -e "$b:$built" 2>/dev/null ||
		die "$tag's commit holds no $built, so \`go install …@$tag\` would embed part of the build." "$remedy"
done

node="$(git log -1 --format='%(trailers:key=Node-Version,valueonly,separator=%x2C)' "$b")"
[[ "$node" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] ||
	die "$tag's commit names no Node it was built on (its Node-Version trailer reads '$node'), so nothing can rebuild it." "$remedy"

# R: the one commit on main with B as a parent. A merge commit naming B, or two
# children, is not the shape release-commit.sh makes.
children="$(git rev-list --ancestry-path --parents "$b..$main")"
r=""
while IFS=' ' read -r commit first rest; do
	[ -n "$commit" ] || continue
	case " $first $rest " in
	*" $b "*)
		[ -z "$r" ] || die "$tag's commit has two children on $main; release-commit.sh makes one." "$remedy"
		[ -z "$rest" ] || die "$tag's commit is a parent of the merge commit $commit; its one child is the commit removing its build." "$remedy"
		r="$commit"
		;;
	esac
done <<<"$children"
[ -n "$r" ] ||
	die "$tag's commit is not on $main, or nothing on $main follows it: merge its release pull request first." "$remedy"
[ "$(git rev-parse "$r^{tree}")" = "$(git rev-parse "$c^{tree}")" ] ||
	die "$r, which follows $tag's commit on $main, does not restore $c's tree, so main carries part of the build." "$remedy"
echo "check-release-tag.sh: $tag is $b, the dashboard build on $c; $r removes it on $main"
