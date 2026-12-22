#!/usr/bin/env bash
#
# page-runtime.sh — print the one directory under static/artifacts that main
# does not commit: the page runtime of the contract the source builds, which
# the build names in static/artifacts/runtime/.gitignore (dashboard/ignored.ts).
#
# Every gate and release script that handles the dashboard's build asks here
# rather than take static/artifacts whole: the kits and older contracts beside
# it are committed, and a release commit that changed one would ship it unread.
#
# Usage: scripts/page-runtime.sh [<commit>]
#   At the repository's root, or for a commit, as that commit names it.
set -euo pipefail

file=static/artifacts/runtime/.gitignore
[ $# -le 1 ] || {
	echo "usage: scripts/page-runtime.sh [<commit>]" >&2
	exit 2
}
if [ $# -eq 1 ]; then
	text="$(git show "$1:$file")"
else
	text="$(cat -- "$file")"
fi
# Exactly one rule, a version: anything else would widen what a gate lets past.
rules="$(grep -v -e '^#' -e '^$' <<<"$text" || true)"
[[ "$rules" =~ ^/([0-9]+\.[0-9]+\.[0-9]+)/$ ]] || {
	echo "page-runtime.sh: $file${1:+ at $1} must ignore one contract's directory, \`/<version>/\`, and nothing else; it reads '$rules'. Run: make dashboard" >&2
	exit 1
}
echo "static/artifacts/runtime/${BASH_REMATCH[1]}"
