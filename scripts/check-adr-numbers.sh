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
# which file. A rename is read as a removal and an addition: one keeping its
# number is a retitle and passes, and any other loses a record's number, even
# one renumbered to the pull request's own. A record's file is never removed (a
# decision undone is superseded), so an old record keeps its number. Only
# numbers are compared, so two records swapping slugs passes: each keeps its
# number.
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
		die "'$ref' does not name a commit in this checkout." \
			"run:  git fetch --unshallow origin, or fetch the commit it names"
done

# The merge base, as check-signoff.sh judges: what the head adds, whatever the
# base has gained since.
fork_point="$(git merge-base "$base" "$head")"
want="$(printf '%04d' "$((10#$pr))")"
# Captured, not piped into the loop, so a failing git diff fails the gate.
changes="$(git diff --no-renames --diff-filter=AD --name-status "$fork_point" "$head" -- adr/)"
gone=() made=() gone_numbers=' ' made_numbers=' '
while IFS=$'\t' read -r status path; do
	name="${path#adr/}"
	case "$name" in
	'' | */* | README.md) continue ;;
	esac
	case "$status:$name" in
	D:[0-9][0-9][0-9][0-9]*-*.md) gone+=("$name") gone_numbers+="${name%%-*} " ;;
	A:*.md) made+=("$name") made_numbers+="${name%%-*} " ;;
	esac
done <<<"$changes"

# The ${a[@]+…} form: bash before 4.4 calls an empty array unbound under -u.
added=0 retitled=0 wrong=() removed=()
for name in ${gone[@]+"${gone[@]}"}; do
	case "$made_numbers" in
	*" ${name%%-*} "*) ;;
	*) removed+=("$name") ;;
	esac
done
for name in ${made[@]+"${made[@]}"}; do
	case "${name%%-*}" in
	"$want") added=$((added + 1)) ;;
	*) case "$gone_numbers" in
		*" ${name%%-*} "*) retitled=$((retitled + 1)) ;;
		*) wrong+=("$name") ;;
		esac ;;
	esac
done

[ "${#removed[@]}" -eq 0 ] ||
	die "this pull request removes ${removed[*]} from adr/, and a record keeps its number and its file." \
		"restore it; to undo a decision, supersede it with a record of this pull request's own;" \
		"a retitle keeps the number in the file's new name."
[ "${#wrong[@]}" -eq 0 ] ||
	die "this pull request adds ${wrong[*]} under adr/, and a record it adds takes its own number, $want." \
		"rename it adr/$want-<its slug>.md, its heading ADR-$want, and every citation of its old id." \
		"a second decision is a pull request of its own; an existing record keeps its number." \
		"the record of a piece this one builds on stays: once that piece is on main, take main in and push."
echo "check-adr-numbers.sh: $added record(s) added, numbered $want; $retitled retitled"
