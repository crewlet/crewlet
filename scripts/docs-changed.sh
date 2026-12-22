#!/usr/bin/env bash
#
# docs-changed.sh IMAGE: whether the docs site's copy of main (/engine/next/)
# would change if it were rebuilt from IMAGE. docs-publish.yml asks it after
# each image of main. Prints `yes` or `no` on stdout and why on stderr; fails
# when IMAGE cannot be read, since no answer would then be true.
#
# The site publishes what it last built from: the commit, and the SHA-256 of each
# generated reference page. It is `yes` when that record cannot be read, when
# docs/, README.md, schema/ or skills/ differ between that commit and the
# image's, and when `crewlet reference` prints something else: a metric or an
# alarm added, or a memory line moved, in Go alone changes a page and none of
# those paths.
#
# Compared with what is PUBLISHED, never with the commit before: a site build
# that failed or was superseded is then asked for again by the next image.
#
# One `no` is wrong: while the site still builds a docs change, an image that
# reverts it is compared with the build before and matches. The reverted text then
# stays up until the next image is compared.
#
# DOCS_PUBLISHED names another record; the suite's (docs-changed_test.sh).
set -euo pipefail

image="${1:?usage: docs-changed.sh IMAGE}"
published="${DOCS_PUBLISHED:-https://docs.crewlet.com/engine/next/reference.json}"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

say() { echo "$*" >&2; }
answer() { say "$2"; echo "$1"; exit 0; }
fail() { say "::error title=Docs not compared::$*"; exit 1; }
commit='^[0-9a-f]{40}$'

# The image by its digest, so every read below is of one image although the tag
# moves with each push to main.
docker pull --quiet "$image" >/dev/null
pinned="$(docker image inspect --format '{{index .RepoDigests 0}}' "$image")"
[[ "$pinned" =~ @sha256:[0-9a-f]{64}$ ]] || fail "$image has no digest to read it by"
built="$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$pinned")"
[[ "$built" =~ $commit ]] || fail "$pinned names no commit in its revision label"
say "the image is $pinned, built from $built"

if ! curl -q --fail --silent --show-error --location --max-time 60 --retry 3 \
	--max-filesize 65536 --output "$work/published.json" "$published"; then
	answer yes "$published could not be read, so nothing says what the site holds"
fi
# Checked here, once: past this line the record is a commit id and lines of
# `<page> <sha256>`. python3 -I, so nothing beside the script is imported.
if ! python3 -I - "$work/published.json" >"$work/published" <<'PY'; then
import json, re, sys
try:
    record = json.load(open(sys.argv[1], encoding="utf-8"))
    revision, pages = record["revision"], record["pages"]
    ok = re.fullmatch("[0-9a-f]{40}", revision) and all(
        re.fullmatch("[a-z-]+", page) and re.fullmatch("[0-9a-f]{64}", digest)
        for page, digest in pages.items())
except (ValueError, KeyError, TypeError, AttributeError):
    ok = False
if not ok:
    sys.exit(1)
print(revision)
for page in sorted(pages):
    print(page, pages[page])
PY
	answer yes "$published is not a record of a commit and its pages' hashes"
fi
{ read -r last; cat >"$work/pages-published"; } <"$work/published"
say "the site was last built from $last"

for revision in "$last" "$built"; do
	git cat-file -e "$revision^{commit}" 2>/dev/null ||
		answer yes "git does not know $revision, so the two cannot be compared"
done
status=0
git diff --quiet --no-renames --no-ext-diff --no-textconv "$last" "$built" -- \
	:/docs :/README.md :/schema :/skills || status=$?
case "$status" in
0) ;;
1) answer yes "docs/, README.md, schema/ or skills/ changed between the two" ;;
*) fail "git diff exited $status" ;;
esac

# As the site's build runs it: the image is ours, and gets nothing it does not need.
reference() {
	docker run --rm --pull never --network none --read-only --cap-drop ALL \
		--security-opt no-new-privileges --user 65534:65534 "$pinned" reference "$@"
}
sha256() {
	if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1
}
reference >"$work/names"
: >"$work/pages"
while read -r page; do
	[[ "$page" =~ ^[a-z-]+$ ]] || fail "$pinned lists \"$page\", which is no page's name"
	reference "$page" </dev/null >"$work/page"
	echo "$page $(sha256 "$work/page")" >>"$work/pages"
done <"$work/names"
if ! LC_ALL=C sort "$work/pages" | cmp -s - "$work/pages-published"; then
	answer yes "a generated reference page changed"
fi
answer no "the site already holds everything this image would publish"
