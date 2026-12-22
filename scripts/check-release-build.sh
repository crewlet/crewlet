#!/usr/bin/env bash
#
# check-release-build.sh — fail unless the dashboard build a release commit B
# carries is what its source builds: B's parent checked out afresh, the build's
# directories emptied, the build run, and every file of them compared with B's,
# one added or missing included. check-release-tag.sh holds B's place in history
# and that it changes nothing else; this holds its bytes, which nobody reviews
# in a pull request.
#
# In a clone of its own, so the caller's checkout, this script included, never
# moves. It shares this repository's objects and fetches nothing.
#
# Usage: scripts/check-release-build.sh <tag> <build command…>
#   The command runs at the clone's root and writes static/dashboard,
#   static/protocol and the page runtime page-runtime.sh names, as release.yml's
#   `npm ci && npm run build` does. The node on PATH must be the one B's
#   Node-Version trailer names: another may write other bytes, which would read
#   as a build its source never made.
set -euo pipefail

die() {
	{
		echo "check-release-build.sh: $1"
		shift
		for line in "$@"; do echo "  $line"; done
	} >&2
	exit 1
}

[ $# -ge 2 ] || die "usage: scripts/check-release-build.sh <tag> <build command…>"
tag="$1"
shift
b="$(git rev-parse --verify --quiet "$tag^{commit}")" ||
	die "'$tag' does not name a commit in this checkout." "run:  git fetch --tags origin"
c="$(git rev-parse --verify --quiet "$b^")" || die "$tag's commit $b has no parent to build."
trees=(static/dashboard static/protocol "$("$(dirname "${BASH_SOURCE[0]}")/page-runtime.sh" "$c")")
want="$(git log -1 --format='%(trailers:key=Node-Version,valueonly,separator=%x2C)' "$b")"
have="$(node --version 2>/dev/null)" || have="none"
[ "$have" = "$want" ] ||
	die "$tag's dashboard was built on Node '$want' and the node on PATH is '$have'." "rebuild it on the Node its commit names"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
git clone --quiet --shared --no-checkout "$(git rev-parse --show-toplevel)" "$tmp/source"
cd "$tmp/source"
git checkout --quiet --detach "$c"
rm -rf "${trees[@]}"
"$@" || die "the build of $c failed: $*"
git add --all --force -- "${trees[@]}" ||
	die "the build of $c left one of these out: ${trees[*]}"
changed="$(git diff --cached --no-renames --name-status "$b" -- "${trees[@]}")"
[ -z "$changed" ] ||
	die "$tag's dashboard build is not what its source $c builds (A: only the rebuild has it, D: only the tag, M: they differ):" \
		"$changed" "cut the release again with the release-commit workflow (RELEASING.md)"
echo "check-release-build.sh: $tag's dashboard build is what $c builds"
