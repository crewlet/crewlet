#!/usr/bin/env bash
#
# check-tag.sh — fail unless a tag just pushed names the digest it was pushed
# at.
#
#   scripts/check-tag.sh <image:tag> <digest>
#
# A publishing workflow reads back with it each tag it has just moved, in the
# same second the push ended, so a read that ERRS is asked again (retry.sh). A
# read that ANSWERS is final: a tag naming another digest fails at once, since
# asking again would not change what the push did.
#
# crewlet/crewlet and crewlet/crewlet-operator hold this same file: change both.
set -euo pipefail

if [ "$#" -ne 2 ]; then
	echo "usage: check-tag.sh <image:tag> <digest>" >&2
	exit 2
fi
tag="$1" want="$2"

retry="$(dirname "${BASH_SOURCE[0]}")/retry.sh"
got="$("$retry" docker buildx imagetools inspect "$tag" --format '{{.Manifest.Digest}}')"
if [ "$got" != "$want" ]; then
	echo "::error::$tag names ${got:-no digest}, not $want" >&2
	exit 1
fi
