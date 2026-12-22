#!/usr/bin/env bash
#
# docs-changed_test.sh: the own suite of scripts/docs-changed.sh. A wrong `no`
# leaves the site behind with nothing red anywhere, so every reason for a `yes`
# has a case. It runs the real script in a throwaway repository, with a stand-in
# docker first on PATH and the site's record under file://: no network, no
# container, a few seconds.
set -euo pipefail

# None of the caller's git, curl or docker settings reach a case.
for name in $(compgen -e); do
	case "$name" in
	GIT_* | DOCKER_* | DOCS_*) unset "$name" ;;
	esac
done
unset CDPATH
script="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/docs-changed.sh"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
export HOME="$work/home" XDG_CONFIG_HOME="$work/home/.config" GIT_CONFIG_NOSYSTEM=1
mkdir -p "$HOME" "$work/bin" "$work/repo"

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1
}

# The stand-in image: its label is $work/revision and its pages the files of
# $work/pages. A run without the whole sandbox is refused.
cat >"$work/bin/docker" <<'DOCKER'
#!/usr/bin/env bash
set -euo pipefail
work="$(cd "$(dirname "$0")/.." && pwd)"
pinned="example.com/engine@sha256:$(printf '0%.0s' {1..64})"
case "$1 $2" in
"pull --quiet") [ ! -e "$work/no-image" ] || { echo "no such image" >&2; exit 1; } ;;
"image inspect")
	case "$4" in
	*RepoDigests*) echo "$pinned" ;;
	*revision*) [ "$5" = "$pinned" ] && cat "$work/revision" ;;
	esac
	;;
"run --rm")
	want="run --rm --pull never --network none --read-only --cap-drop ALL --security-opt no-new-privileges --user 65534:65534 $pinned reference"
	case "$*" in
	"$want") ls "$work/pages" ;;
	"$want "*) cat "$work/pages/${*: -1}" ;;
	*) echo "run outside the sandbox: $*" >&2; exit 1 ;;
	esac
	;;
*) echo "unexpected: docker $*" >&2; exit 1 ;;
esac
DOCKER
chmod +x "$work/bin/docker"
export PATH="$work/bin:$PATH"

cd "$work/repo"
git init -q
git config user.name suite
git config user.email suite@example.com
commit() { # commit PATH: change it, and print the new commit
	mkdir -p "$(dirname "$1")"
	echo "$RANDOM$RANDOM" >>"$1"
	git add -A
	git commit -q -m "change $1"
	git rev-parse HEAD
}
base="$(commit docs/index.md)"
code="$(commit internal/engine.go)"

record() { # record REVISION: the site's record of $work/pages as they stand
	local page sep=""
	printf '{"revision": "%s", "pages": {' "$1"
	for page in "$work"/pages/*; do
		printf '%s"%s": "%s"' "$sep" "$(basename "$page")" "$(sha256 "$page")"
		sep=", "
	done
	echo '}}'
}
reset() { # the site is level with an image built from a later, code-only commit
	rm -rf "$work/pages" "$work/no-image"
	mkdir "$work/pages"
	echo "an alarm" >"$work/pages/alarms"
	echo "a metric" >"$work/pages/metrics"
	echo "$code" >"$work/revision"
	record "$base" >"$work/reference.json"
}

failed=0
check() { # check NAME WANT WHY: WANT is yes, no or fail; WHY is said on stderr
	local got status=0
	got="$(DOCS_PUBLISHED="file://$work/reference.json" "$script" example.com/engine:main 2>"$work/err")" || status=$?
	[ "$status" -eq 0 ] || got="fail"
	if [ "$got" != "$2" ] || ! grep -qF -- "$3" "$work/err"; then
		echo "FAIL $1: \"$got\" (exit $status), want \"$2\" saying \"$3\"; it said:" >&2
		sed 's/^/	/' "$work/err" >&2
		failed=1
	else
		echo "ok   $1"
	fi
}

reset
check "code alone changed" no "already holds everything"
reset
echo "$base" >"$work/revision"
check "the same commit" no "already holds everything"

for path in docs/guides/a.md README.md schema/a.json skills/a/SKILL.md; do
	reset
	commit "$path" >"$work/revision"
	check "$path changed" yes "changed between the two"
	git reset -q --hard "$code"
done

reset
echo "another alarm" >>"$work/pages/alarms"
check "a page's text changed" yes "a generated reference page changed"
reset
echo "a figure" >"$work/pages/memory"
check "a page was added" yes "a generated reference page changed"
reset
rm "$work/pages/metrics"
check "a page was removed" yes "a generated reference page changed"

reset
rm "$work/reference.json"
check "no record is published" yes "could not be read"
for bad in 'not json' '[]' '{"revision": "main", "pages": {}}' '{"revision": 1, "pages": {}}' \
	"{\"revision\": \"$base\"}" "{\"revision\": \"$base\", \"pages\": {\"alarms\": \"x\"}}" \
	"{\"revision\": \"$base\\n\", \"pages\": {}}" "{\"revision\": \"--output=x\", \"pages\": {}}"; do
	reset
	echo "$bad" >"$work/reference.json"
	check "the record is $bad" yes "is not a record"
done
reset
record "$(printf 'a%.0s' {1..40})" >"$work/reference.json"
check "git does not know the published commit" yes "git does not know"
reset
printf 'b%.0s' {1..40} >"$work/revision"
check "git does not know the image's commit" yes "git does not know"
reset
tree="$(git rev-parse "$code^{tree}")"
tree=".git/objects/${tree:0:2}/${tree:2}"
mv "$tree" "$work/tree"
check "git cannot compare the two commits" fail "git diff exited"
mv "$work/tree" "$tree"

reset
: >"$work/no-image"
check "the image cannot be pulled" fail "no such image"
reset
echo "main" >"$work/revision"
check "the image names no commit" fail "names no commit"
reset
echo "x" >"$work/pages/Not A Page"
check "the image lists what is no page" fail "no page's name"
reset
mkdir "$work/pages/broken" # listed, and the stand-in cannot print it
check "a page cannot be printed" fail "pages/broken"
exit "$failed"
