#!/usr/bin/env bash
#
# check-kept-runtime.sh — fail unless a page runtime contract this change newly
# commits is what main builds for it. Moving the contract commits the old one's
# directory, which no build writes again and every page published on it keeps
# running. A build of the branch itself, made before its constant moved, already
# holds the branch's behaviour under the old contract's name, and passes every
# other gate.
#
# It builds only where there is such a directory: main's commit, in a copy of its
# tree under build/, which git ignores and `make clean` empties. It reads the
# index, as `make dashboard-check` does, which on CI's checkout is the commit.
#
# Usage: scripts/check-kept-runtime.sh <main's commit> <build command…>
#   The command runs at the copy's root and writes the page runtime, as `npm ci
#   && npm run build` in dashboard/ does.
set -euo pipefail

die() {
	{
		echo "check-kept-runtime.sh: $1"
		shift
		for line in "$@"; do echo "  $line"; done
	} >&2
	exit 1
}

[ $# -ge 2 ] || die "usage: scripts/check-kept-runtime.sh <main's commit> <build command…>"
scripts="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
main="$1"
shift
cd "$(git rev-parse --show-toplevel)"

# Asked of the index first, so a checkout with no contract to hold needs no main.
contracts=':(glob)static/artifacts/runtime/*/**'
[ -n "$(git ls-files -- "$contracts")" ] || {
	echo "check-kept-runtime.sh: no page runtime contract is committed"
	exit 0
}
base="$(git rev-parse --verify --quiet "$main^{commit}")" ||
	die "'$main' does not name a commit in this checkout." "run:  git fetch origin"
added="$(git diff --cached --no-renames --diff-filter=A --name-only "$base" -- "$contracts")"
[ -n "$added" ] || {
	echo "check-kept-runtime.sh: no page runtime contract is newly committed"
	exit 0
}
kept="$("$scripts/page-runtime.sh" "$base")"
other="$(grep -v -F -e "$kept/" <<<"$added" || true)"
[ -z "$other" ] ||
	die "main builds $kept, so nothing says what these are:" "$other" "commit only the contract main builds"

# A repository of its own, so the source gates that walk this checkout step over
# it as over any nested one (internal/sourcetree).
copy="build/kept-runtime/$base"
git init -q "$copy"
git archive "$base" | tar -x -C "$copy"
(cd "$copy" && "$@") || die "the build of $base failed: $*"
[ -f "$copy/$kept/runtime.js" ] || die "the build of $base wrote no $kept/runtime.js"

differ=()
while IFS= read -r file; do
	if ! git cat-file -e ":$file" 2>/dev/null; then
		differ+=("only main's build has $file")
	elif [ ! -f "$copy/$file" ]; then
		differ+=("only this change has $file")
	elif ! git show ":$file" | cmp -s - "$copy/$file"; then
		differ+=("they differ in $file")
	fi
done < <({
	git ls-files -- "$kept"
	(cd "$copy" && find "$kept" -type f)
} | LC_ALL=C sort -u)
[ "${#differ[@]}" -eq 0 ] ||
	die "$kept is not what main's $base builds:" "${differ[@]}" \
		"In a checkout of that commit run \`make dashboard\`, and copy its $kept here; never build it from this branch."
echo "check-kept-runtime.sh: $kept is what main's $base builds"
