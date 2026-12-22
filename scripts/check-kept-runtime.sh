#!/usr/bin/env bash
#
# check-kept-runtime.sh — hold the page runtime contracts main commits to main's
# own builds. Moving the contract commits the old one's directory, which no build
# writes again and every page published on it keeps running, so nothing else sees
# it go wrong:
#
#   - A NEW ONE is what main builds. A build of the branch itself, made before its
#     constant moved, already holds the branch's behaviour under the old name.
#   - ONE MAIN HOLDS never changes and is never dropped. The contract this source
#     builds is no kept one, so a revert of a move may drop it again.
#
# It builds only for a new one: main's commit, in a copy of its tree under build/,
# which git ignores and `make clean` empties. It reads the index, as `make
# dashboard-check` does, which on CI's checkout is the commit.
#
# Usage: scripts/check-kept-runtime.sh <main> <build command…>
#   <main> is main's commit, or a remote's branch, fetched before it is built
#   from. The command runs at the copy's root and writes the page runtime, as
#   `npm ci && npm run build` in dashboard/ does.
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
# A listing is always an assignment's: `set -e` stops at one git refuses, where
# inside a test it would read as an empty list.
top="$(git rev-parse --show-toplevel)"
cd "$top"
contracts=':(glob)static/artifacts/runtime/*/**'
again="If main already holds the wrong bytes, revert the pull request that moved the contract, and land it again."

held="$(git ls-files -- "$contracts")"
if ! base="$(git rev-parse --verify --quiet "$main^{commit}")"; then
	[ -z "$held" ] || die "'$main' does not name a commit in this checkout." "run:  git fetch origin"
	echo "check-kept-runtime.sh: no page runtime contract is committed, and no '$main' is here to say one was dropped, which static/runtime_test.go's ledger does"
	exit 0
fi

# Against where this change left main, so what main has added since is not read
# as dropped.
fork="$(git merge-base "$base" HEAD)" || die "HEAD shares no history with $main."
own="$("$scripts/page-runtime.sh")"
changed="$(git diff --cached --no-renames --diff-filter=a --name-only "$fork" -- "$contracts" ":(exclude)$own")"
[ -z "$changed" ] ||
	die "main holds these files of a kept page runtime contract, and this change edits or drops them:" "$changed" \
		"Put them back with \`git checkout $fork -- <file>\`. Pages published on a contract keep running" \
		"it, so none is ever edited or dropped." "$again"

added="$(git diff --cached --no-renames --diff-filter=A --name-only "$base" -- "$contracts")"
if [ -n "$added" ] && [[ "$main" == */* ]] && git config --get "remote.${main%%/*}.url" >/dev/null; then
	git fetch -q "${main%%/*}" "${main#*/}"
	base="$(git rev-parse --verify "$main^{commit}")"
	added="$(git diff --cached --no-renames --diff-filter=A --name-only "$base" -- "$contracts")"
fi
[ -n "$added" ] || {
	echo "check-kept-runtime.sh: no page runtime contract is newly committed, and main's are as they were"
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

ours="$(git ls-files -- "$kept")"
theirs="$(cd "$copy" && find "$kept" -type f)"
files="$(printf '%s\n' "$ours" "$theirs" | LC_ALL=C sort -u)"
differ=()
while IFS= read -r file; do
	if ! grep -qxF -e "$file" <<<"$ours"; then
		differ+=("only main's build has $file")
	elif [ ! -f "$copy/$file" ]; then
		differ+=("only this change has $file")
	elif ! git show ":$file" | cmp -s - "$copy/$file"; then
		differ+=("they differ in $file")
	fi
done <<<"$files"
[ "${#differ[@]}" -eq 0 ] ||
	die "$kept is not what main's $base builds:" "${differ[@]}" \
		"In a checkout of that commit run \`make dashboard\`, and copy its $kept here; never build it from this branch." \
		"$again"
echo "check-kept-runtime.sh: $kept is what main's $base builds"
