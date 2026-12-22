#!/usr/bin/env bash
#
# release-commit.sh — make a release's two commits on the checked-out main
# commit C: B, which adds the dashboard build already in the working tree, and
# R, which restores C's tree. B is what the release tag names; R lands on main
# with B, as a merge commit, so main's tree stays C's and B is in main's
# history.
#
# Why a tag needs the build in its own commit: `go install …@<tag>` builds the
# module's tree at the tag, and package static embeds whatever static/dashboard
# and static/artifacts hold there. Main does not commit the build (a committed
# one is rewritten by every pull request that touches the dashboard), so the
# tag's commit carries it: static/dashboard, static/protocol and the one page
# runtime page-runtime.sh names, never the rest of static/artifacts. Why
# B stays in main's history rather than off it: `git tag --merged` (the shipped
# check), Go's pseudo-versions (a later main commit names its newest ancestor
# tag) and `git describe` all read ancestry.
#
# R is written from C's own tree, so it removes exactly what B added. B's
# Node-Version trailer names the Node that built it, for release.yml to rebuild
# on: a newer one may write other bytes. check-release-tag.sh and
# check-release-build.sh hold a pushed tag to all of it. RELEASING.md has the
# runbook; the release-commit workflow runs this.
#
# Usage: scripts/release-commit.sh <version> <main> <node version>
#   with C checked out, its dashboard built (`make dashboard`) on the Node whose
#   `node --version` is given, and git's user.name and user.email set to the
#   identity that signs both commits off.
# Leaves branch release/<version> at R, and prints B and R.
set -euo pipefail

die() {
	{
		echo "release-commit.sh: $1"
		shift
		for line in "$@"; do echo "  $line"; done
	} >&2
	exit 1
}

[ $# -eq 3 ] || die "usage: scripts/release-commit.sh <version> <main> <node version>"
version="$1" main="$2" node="$3"
# Semver's own grammar, less build metadata: an image tag cannot hold its `+`.
number='(0|[1-9][0-9]*)'
identifier='(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)'
[[ "$version" =~ ^v$number\.$number\.$number(-$identifier(\.$identifier)*)?$ ]] ||
	die "'$version' is not a release version: v<major>.<minor>.<patch>, with an optional -<pre-release>, as semver writes them."
[[ "$node" =~ ^v$number\.$number\.$number$ ]] ||
	die "'$node' is not a Node release: give what \`node --version\` printed where the dashboard was built."
git rev-parse --verify --quiet "refs/tags/$version" >/dev/null &&
	die "$version is tagged already; a release version is never reused."
c="$(git rev-parse --verify HEAD)"
git rev-parse --verify --quiet "$main^{commit}" >/dev/null ||
	die "'$main' does not name a commit in this checkout." "run:  git fetch origin main"
# First-parent, not ancestry: a commit inside a merged pull request is an
# ancestor too, and main never stood at it, so nothing tested its tree.
grep -qxF -- "$c" <<<"$(git rev-list --first-parent "$main")" ||
	die "the checked-out commit $c is not one $main has stood at: a release is cut from main's own line, never from inside a pull request."
[ -z "$(git status --porcelain --untracked-files=no)" ] ||
	die "the checkout has changes to tracked files; check out the commit clean, then build."
runtime="$("$(dirname "${BASH_SOURCE[0]}")/page-runtime.sh" "$c")"
for built in static/dashboard/index.html static/protocol/protocol.js "$runtime/runtime.js"; do
	[ -f "$built" ] || die "no $built: build the dashboard first." "run:  make dashboard"
done
name="$(git config user.name)" email="$(git config user.email)"
[ -n "$name" ] && [ -n "$email" ] ||
	die "git's user.name and user.email are unset: both commits are signed off by that identity."

# Both commits through commit-tree, so neither the checkout's branch nor HEAD
# moves: the index takes the build only long enough to write B's tree.
git add --force -- static/dashboard static/protocol "$runtime"
tree="$(git write-tree)"
git read-tree HEAD
for built in static/dashboard/index.html static/protocol/protocol.js "$runtime/runtime.js"; do
	git cat-file -e "$tree:$built" 2>/dev/null ||
		die "the commit would not hold $built: check that git adds the build (git check-ignore -v)."
done
b="$(git commit-tree "$tree" -p "$c" -F - <<EOF
build(release): build the dashboard into $version

The commit $version's tag names: $c with the dashboard build that
\`go install …@$version\` embeds. The next commit restores $c's tree,
so main's stays as it was (RELEASING.md).

Node-Version: $node
Signed-off-by: $name <$email>
EOF
)"
r="$(git commit-tree "$c^{tree}" -p "$b" -F - <<EOF
build(release): remove $version's dashboard build from main

This commit's tree is $c's, so it removes exactly what the previous
one added, and that one stays in main's history for $version's tag.

Signed-off-by: $name <$email>
EOF
)"
git branch --force "release/$version" "$r"
echo "release-commit.sh: B $b (tag $version here), R $r, on branch release/$version"
