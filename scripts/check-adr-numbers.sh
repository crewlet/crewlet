#!/usr/bin/env bash
#
# check-adr-numbers.sh — fail unless every decision record a pull request adds
# under adr/ is numbered by that pull request.
#
# A record's number is its id, cited across the tree as ADR-NNNN. Numbered by
# the next free number, two pull requests open at once take the same one, and
# whichever merges second renumbers its record and every citation of it. A pull
# request's number is unique and known once it is open, so a record takes it,
# and one pull request adds one record. internal/adr refuses two records with
# one number; this is the half the tree cannot see: which pull request added
# which file. A rename counts as an addition, so an old record keeps its number.
#
# Usage: scripts/check-adr-numbers.sh <base> <head> <pull request number>
set -euo pipefail

die() {
	{
		echo "check-adr-numbers.sh: $1"
		shift
		for line in "$@"; do echo "  $line"; done
	} >&2
	exit 1
}

[ $# -eq 3 ] || die "usage: scripts/check-adr-numbers.sh <base> <head> <pull request number>"
base="$1" head="$2" pr="$3"
case "$pr" in
'' | *[!0-9]*) die "'$pr' is not a pull request number." ;;
esac
git rev-parse --git-dir >/dev/null 2>&1 ||
	die "not inside a git repository, so there is no pull request to judge."
for ref in "$base" "$head"; do
	git rev-parse --verify --quiet "$ref^{commit}" >/dev/null ||
		die "'$ref' does not name a commit in this checkout." "run:  git fetch --depth=0"
done

# The merge base, as check-signoff.sh judges: what the head adds, whatever the
# base has gained since.
fork_point="$(git merge-base "$base" "$head")"
want="$(printf '%04d' "$((10#$pr))")"
added=0
wrong=()
while IFS= read -r path; do
	name="${path#adr/}"
	case "$name" in
	*/* | README.md) continue ;;
	"$want"-*.md) added=$((added + 1)) ;;
	*.md) wrong+=("$name") ;;
	esac
done < <(git diff --no-renames --diff-filter=A --name-only "$fork_point" "$head" -- adr/)

[ "${#wrong[@]}" -eq 0 ] ||
	die "this pull request adds ${wrong[*]} under adr/, and a record it adds takes its own number, $want." \
		"rename it adr/$want-<its slug>.md, its heading ADR-$want, and every citation of its old id." \
		"a second decision is a pull request of its own; an existing record keeps its number."
echo "check-adr-numbers.sh: $added record(s) added, numbered $want"
