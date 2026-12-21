#!/usr/bin/env bash
#
# release-commit_test.sh — the suite of release-commit.sh and
# check-release-tag.sh, the two halves of a release's commit: one makes it,
# the other holds the tag to it.
#
# Both read and write git history, which no Go test reaches, and regress
# silently: a maker whose R misses part of B leaves a build on main, and a
# check that stops failing publishes a tag whose `go install` embeds no
# dashboard. Each case builds a throwaway repository and runs the REAL scripts
# against it, with the person's git environment and configuration out of
# reach, as check-signoff_test.sh says why.
set -euo pipefail

for name in $(compgen -e); do
	case "$name" in
	GIT_*) unset "$name" ;;
	esac
done
unset CDPATH
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
MAKE_IT="$SCRIPT_DIR/release-commit.sh"
CHECK="$SCRIPT_DIR/check-release-tag.sh"

TMPROOT="$(mktemp -d)"
trap 'rm -rf "$TMPROOT"' EXIT
export HOME="$TMPROOT/home"
export XDG_CONFIG_HOME="$HOME/.config"
export GIT_CONFIG_NOSYSTEM=1 GIT_ATTR_NOSYSTEM=1
export GIT_AUTHOR_DATE='2026-01-01T00:00:00Z' GIT_COMMITTER_DATE='2026-01-01T00:00:00Z'
mkdir -p "$HOME"
git config --global user.name 'Release Bot'
git config --global user.email 'release-bot@example.com'

pass=0
fail=0

# newrepo makes a repository whose main holds some source and a .gitignore
# keeping the dashboard build out, as main does.
newrepo() {
	local d="$TMPROOT/$1"
	mkdir -p "$d/static/dashboard" "$d/static/protocol"
	git -C "$d" init -q -b main
	echo source >"$d/main.go"
	printf '*\n!.gitignore\n' >"$d/static/dashboard/.gitignore"
	printf '*\n!.gitignore\n' >"$d/static/protocol/.gitignore"
	git -C "$d" add -A
	git -C "$d" commit -qm "chore: seed"
	echo "$d"
}

build() { # <repo>: the dashboard build, as `make dashboard` leaves it
	mkdir -p "$1/static/dashboard/assets"
	echo shell >"$1/static/dashboard/index.html"
	echo app >"$1/static/dashboard/assets/index-abc.js"
	echo protocol >"$1/static/protocol/protocol.js"
}

land() { # <repo> <version>: merge the release branch into main as a merge commit
	git -C "$1" checkout -q main
	git -C "$1" merge -q --no-ff --no-edit "release/$2"
	git -C "$1" tag "$2" "release/$2^"
}

run() { # <name> <want:pass|fail> <words the output says> <command…>
	local name="$1" want="$2" says="$3" out status got=pass
	shift 3
	out="$("$@" 2>&1)" && status=0 || status=$?
	[ "$status" -eq 0 ] || got=fail
	if [ "$got" = "$want" ] && grep -qF -- "$says" <<<"$out"; then
		pass=$((pass + 1))
		printf 'ok   %s\n' "$name"
	else
		fail=$((fail + 1))
		printf 'FAIL %s (wanted %s saying %q, got %s, exit %s)\n%s\n' "$name" "$want" "$says" "$got" "$status" "$out"
	fi
}

# Mutations, red: write R from B's tree; drop --force from the add.
r="$(newrepo made)"
build "$r"
run "a release commit is made on main's commit" pass "on branch release/v0.2.0" \
	bash -c "cd '$r' && '$MAKE_IT' v0.2.0 main"
run "B adds the build" pass "static/dashboard/index.html" \
	git -C "$r" diff --name-only release/v0.2.0^^ release/v0.2.0^
run "R restores main's tree" pass "" \
	test "$(git -C "$r" rev-parse release/v0.2.0^{tree})" = "$(git -C "$r" rev-parse main^{tree})"
run "both commits are signed off" pass "2" \
	bash -c "git -C '$r' log --format=%B -2 release/v0.2.0 | grep -c '^Signed-off-by: Release Bot <release-bot@example.com>$'"
land "$r" v0.2.0
run "the tag it makes, landed as a merge commit, passes" pass "removes it on main" \
	bash -c "cd '$r' && '$CHECK' v0.2.0 main"
echo later >>"$r/main.go"
git -C "$r" commit -qam "feat: later work"
run "main moving on after the release keeps the tag valid" pass "removes it on main" \
	bash -c "cd '$r' && '$CHECK' v0.2.0 main"

r="$(newrepo empty)"
build "$r"
git -C "$r" add -f static && git -C "$r" commit -qm "chore: a main that still commits the build"
run "a build main already carries makes an empty B" pass "on branch release/v0.2.0" \
	bash -c "cd '$r' && '$MAKE_IT' v0.2.0 main"
land "$r" v0.2.0
run "an empty B passes" pass "removes it on main" bash -c "cd '$r' && '$CHECK' v0.2.0 main"

r="$(newrepo refusals)"
run "an unbuilt checkout is refused" fail "make dashboard" bash -c "cd '$r' && '$MAKE_IT' v0.2.0 main"
build "$r"
run "a version that is not semver is refused" fail "not a release version" bash -c "cd '$r' && '$MAKE_IT' 0.2.0 main"
git -C "$r" tag v0.1.0
run "a version already tagged is refused" fail "tagged already" bash -c "cd '$r' && '$MAKE_IT' v0.1.0 main"
git -C "$r" checkout -q -b side
echo side >>"$r/main.go" && git -C "$r" commit -qam "feat: unmerged"
run "a commit main has not merged is refused" fail "not on main" bash -c "cd '$r' && '$MAKE_IT' v0.2.0 main"

# byhand <repo> <change in B> <change in R>: a release B and R made by hand
# on main's commit, landed as a merge commit and B tagged v0.2.0, for a case
# whose B or R is not what release-commit.sh makes.
byhand() {
	local r="$1" c b
	c="$(git -C "$r" rev-parse main)"
	git -C "$r" checkout -q --detach main
	build "$r"
	git -C "$r" add -f static
	(cd "$r" && eval "$2")
	git -C "$r" commit -qam "build(release): B"
	b="$(git -C "$r" rev-parse HEAD)"
	git -C "$r" read-tree -u --reset "$c"
	(cd "$r" && eval "$3")
	git -C "$r" commit -q --allow-empty -am "build(release): R"
	git -C "$r" checkout -q main
	git -C "$r" merge -q --no-ff --no-edit "HEAD@{1}"
	git -C "$r" tag v0.2.0 "$b"
}

r="$(newrepo byhand-ok)"
byhand "$r" : :
run "a B and R made by hand to the same shape pass" pass "removes it on main" \
	bash -c "cd '$r' && '$CHECK' v0.2.0 main"

# Mutation, red: accept any changed path.
r="$(newrepo old-style)"
echo more >>"$r/main.go" && git -C "$r" commit -qam "feat: more"
git -C "$r" tag v0.2.0
run "a tag on a plain main commit fails" fail "adds the dashboard build and nothing else" \
	bash -c "cd '$r' && '$CHECK' v0.2.0 main"

# Mutation, red: drop --force from the maker's add (the build is ignored, so
# git adds nothing), with the maker's own check dropped too.
r="$(newrepo unbuilt-tag)"
byhand "$r" "git rm -rq --cached static/dashboard/index.html" :
run "a release commit without the shell fails" fail "holds no static/dashboard/index.html" \
	bash -c "cd '$r' && '$CHECK' v0.2.0 main"

r="$(newrepo outside)"
byhand "$r" "echo sneaked >>main.go" :
run "a release commit changing source fails, naming it" fail "changes main.go" bash -c "cd '$r' && '$CHECK' v0.2.0 main"

# Mutation, red: drop the tree comparison.
r="$(newrepo partial)"
byhand "$r" : "mkdir -p static/dashboard && echo shell >static/dashboard/index.html && git add -f static/dashboard/index.html"
run "a removal that leaves part of the build on main fails" fail "does not restore" \
	bash -c "cd '$r' && '$CHECK' v0.2.0 main"

r="$(newrepo unmerged)"
build "$r"
bash -c "cd '$r' && '$MAKE_IT' v0.2.0 main" >/dev/null
git -C "$r" tag v0.2.0 release/v0.2.0^
run "a tag whose release pull request is not merged fails" fail "merge its release pull request first" \
	bash -c "cd '$r' && '$CHECK' v0.2.0 main"

r="$(newrepo direct-merge)"
build "$r"
bash -c "cd '$r' && '$MAKE_IT' v0.2.0 main" >/dev/null
git -C "$r" merge -q --no-ff --no-edit "release/v0.2.0^"
git -C "$r" tag v0.2.0 release/v0.2.0^
run "B merged into main without its removal fails" fail "is a parent of the merge commit" \
	bash -c "cd '$r' && '$CHECK' v0.2.0 main"

echo
echo "release-commit_test.sh: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
