#!/usr/bin/env bash
#
# release-commit_test.sh — the suite of a release's commit: release-commit.sh,
# which makes it, and check-release-tag.sh and check-release-build.sh, which
# hold a tag's place in history and its build's bytes to it; and of
# check-kept-runtime.sh, which holds a page runtime contract main stops building
# to main's build of it.
#
# All four work on git history, which no Go test reaches, and regress
# silently: a maker whose R misses part of B leaves a build on main, and a
# check that stops failing publishes a tag whose `go install` embeds no
# dashboard, or one its source never built. Each case builds a throwaway
# repository and runs the REAL scripts against it, with the person's git
# environment and configuration out of reach, as check-signoff_test.sh says why.
# The builds are stand-ins; release-check.yml rehearses the real one.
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
REBUILD="$SCRIPT_DIR/check-release-build.sh"
KEPT="$SCRIPT_DIR/check-kept-runtime.sh"

TMPROOT="$(mktemp -d)"
trap 'rm -rf "$TMPROOT"' EXIT
export HOME="$TMPROOT/home"
export XDG_CONFIG_HOME="$HOME/.config"
export GIT_CONFIG_NOSYSTEM=1 GIT_ATTR_NOSYSTEM=1
export GIT_AUTHOR_DATE='2026-01-01T00:00:00Z' GIT_COMMITTER_DATE='2026-01-01T00:00:00Z'
mkdir -p "$HOME"
git config --global user.name 'Release Bot'
git config --global user.email 'release-bot@example.com'

# The node the rebuild asks its version, whichever the machine has.
fakenode() { # <dir> <version>
	mkdir -p "$TMPROOT/$1"
	printf '#!/bin/sh\necho %s\n' "$2" >"$TMPROOT/$1/node"
	chmod +x "$TMPROOT/$1/node"
}
fakenode node v26.3.1
fakenode othernode v26.4.0
export PATH="$TMPROOT/node:$PATH"

pass=0
fail=0

# newrepo makes a repository whose main holds some source, a .gitignore keeping
# the dashboard build out, and a kit and an older page runtime committed, as
# main does.
newrepo() {
	local d="$TMPROOT/$1" art="$TMPROOT/$1/static/artifacts"
	mkdir -p "$d/static/dashboard" "$d/static/protocol" "$art/kit/0.1.0" "$art/runtime/0.9.0"
	git -C "$d" init -q -b main
	echo source >"$d/main.go"
	printf '*\n!.gitignore\n' >"$d/static/dashboard/.gitignore"
	printf '*\n!.gitignore\n' >"$d/static/protocol/.gitignore"
	printf '# built\n/1.0.0/\n' >"$art/runtime/.gitignore"
	echo kit >"$art/kit/0.1.0/kit.css"
	echo old >"$art/runtime/0.9.0/runtime.js"
	git -C "$d" add -A
	git -C "$d" commit -qm "chore: seed"
	echo "$d"
}

build() { # <repo>: the dashboard build, as `make dashboard` leaves it
	mkdir -p "$1/static/dashboard/assets" "$1/static/artifacts/runtime/1.0.0"
	echo runtime >"$1/static/artifacts/runtime/1.0.0/runtime.js"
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
	bash -c "cd '$r' && '$MAKE_IT' v0.2.0 main v26.3.1"
run "B adds the build" pass "static/dashboard/index.html" \
	git -C "$r" diff --name-only release/v0.2.0^^ release/v0.2.0^
run "B adds the page runtime" pass "static/artifacts/runtime/1.0.0/runtime.js" \
	git -C "$r" diff --name-only release/v0.2.0^^ release/v0.2.0^
run "R restores main's tree" pass "" \
	test "$(git -C "$r" rev-parse release/v0.2.0^{tree})" = "$(git -C "$r" rev-parse main^{tree})"
run "both commits are signed off" pass "2" \
	bash -c "git -C '$r' log --format=%B -2 release/v0.2.0 | grep -c '^Signed-off-by: Release Bot <release-bot@example.com>$'"
run "B names the Node that built it" pass "v26.3.1" \
	git -C "$r" log -1 --format='%(trailers:key=Node-Version,valueonly)' release/v0.2.0^
land "$r" v0.2.0
run "the tag it makes, landed as a merge commit, passes" pass "removes it on main" \
	bash -c "cd '$r' && '$CHECK' v0.2.0 main"
echo later >>"$r/main.go"
git -C "$r" commit -qam "feat: later work"
run "main moving on after the release keeps the tag valid" pass "removes it on main" \
	bash -c "cd '$r' && '$CHECK' v0.2.0 main"

git -C "$r" tag v0.3.0 release/v0.2.0
run "a tag on R fails" fail "never stood at" bash -c "cd '$r' && '$CHECK' v0.3.0 main"
git -C "$r" tag v0.4.0 main^
run "a tag on the release's merge commit fails" fail "has 2 parents" bash -c "cd '$r' && '$CHECK' v0.4.0 main"

# The rebuild. The good build is written out here as what `make dashboard`
# would write from C; each other one departs from it by one file.
rebuild() { # <name> <want> <says> <more of the build command>
	run "$1" "$2" "$3" bash -c "cd '$r' && '$REBUILD' v0.2.0 bash -c '
		mkdir -p static/dashboard/assets static/protocol static/artifacts/runtime/1.0.0
		echo runtime >static/artifacts/runtime/1.0.0/runtime.js
		echo shell >static/dashboard/index.html
		echo app >static/dashboard/assets/index-abc.js
		echo protocol >static/protocol/protocol.js
		printf \"*\\n!.gitignore\\n\" | tee static/dashboard/.gitignore >static/protocol/.gitignore
		$4'"
}
# Mutations, red: compare nothing; compare without the forced add; leave the
# trees as checked out before the build.
rebuild "a build its source reproduces passes" pass "is what" ""
rebuild "a byte that differs fails, naming the file" fail "M	static/dashboard/index.html" \
	"echo other >static/dashboard/index.html"
rebuild "a file only the tag has fails, naming it" fail "D	static/dashboard/assets/index-abc.js" \
	"rm static/dashboard/assets/index-abc.js"
rebuild "a file only the rebuild has fails, naming it" fail "A	static/protocol/extra.js" \
	"echo extra >static/protocol/extra.js"
rebuild "a page runtime that differs fails, naming it" fail "M	static/artifacts/runtime/1.0.0/runtime.js" \
	"echo other >static/artifacts/runtime/1.0.0/runtime.js"
rebuild "a build that writes no page runtime is not a match" fail "left one of these out" \
	"rm -r static/artifacts/runtime/1.0.0"
# Mutation, red: do not ask node its version.
run "a rebuild on another Node is refused, naming both" fail "Node 'v26.3.1' and the node on PATH is 'v26.4.0'" \
	bash -c "cd '$r' && PATH='$TMPROOT/othernode':\$PATH '$REBUILD' v0.2.0 true"
rebuild "a build that fails is not a match" fail "the build of" "exit 3"
run "the rebuild leaves the caller's checkout alone" pass "" \
	bash -c "cd '$r' && [ \"\$(git rev-parse --abbrev-ref HEAD)\" = main ] && git diff --quiet HEAD"

r="$(newrepo empty)"
build "$r"
git -C "$r" add -f static && git -C "$r" commit -qm "chore: a main that still commits the build"
run "a build main already carries makes an empty B" pass "on branch release/v0.2.0" \
	bash -c "cd '$r' && '$MAKE_IT' v0.2.0 main v26.3.1"
land "$r" v0.2.0
run "an empty B passes" pass "removes it on main" bash -c "cd '$r' && '$CHECK' v0.2.0 main"
run "a build main commits does not stand in for the rebuild" fail "D	static/dashboard/index.html" \
	bash -c "cd '$r' && '$REBUILD' v0.2.0 bash -c 'mkdir -p static/dashboard static/protocol; echo protocol >static/protocol/protocol.js; echo stray >static/dashboard/stray.js'"

r="$(newrepo refusals)"
run "an unbuilt checkout is refused" fail "make dashboard" bash -c "cd '$r' && '$MAKE_IT' v0.2.0 main v26.3.1"
build "$r"
rm -r "$r/static/artifacts/runtime/1.0.0"
run "a checkout with no page runtime is refused, naming it" fail "no static/artifacts/runtime/1.0.0/runtime.js" \
	bash -c "cd '$r' && '$MAKE_IT' v0.2.0 main v26.3.1"
build "$r"
run "a version that is not semver is refused" fail "not a release version" bash -c "cd '$r' && '$MAKE_IT' 0.2.0 main v26.3.1"
for version in v01.2.3 v1.2 v1.2.3-.. v1.2.3-01 v1.2.3+build; do
	run "$version is refused" fail "not a release version" \
		bash -c "cd '$r' && '$MAKE_IT' '$version' main v26.3.1"
done
run "a Node that is no release is refused" fail "not a Node release" \
	bash -c "cd '$r' && '$MAKE_IT' v0.2.0 main 'v26 (latest)'"
run "a pre-release version is accepted" pass "on branch release/v0.2.0-rc.1" \
	bash -c "cd '$r' && '$MAKE_IT' v0.2.0-rc.1 main v26.3.1"
git -C "$r" tag v0.1.0
run "a version already tagged is refused" fail "tagged already" bash -c "cd '$r' && '$MAKE_IT' v0.1.0 main v26.3.1"
git -C "$r" checkout -q -b side
echo side >>"$r/main.go" && git -C "$r" commit -qam "feat: unmerged"
run "a commit main has not merged is refused" fail "not one main has stood at" bash -c "cd '$r' && '$MAKE_IT' v0.2.0 main v26.3.1"

# Mutation, red: test ancestry, not main's first-parent line.
git -C "$r" commit -q --allow-empty -m "feat: the pull request's last commit"
git -C "$r" checkout -q main && git -C "$r" merge -q --no-ff --no-edit side
git -C "$r" checkout -q --detach side^
run "a commit inside a merged pull request is refused" fail "not one main has stood at" \
	bash -c "cd '$r' && '$MAKE_IT' v0.2.0 main v26.3.1"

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
	git -C "$r" commit -qam "build(release): B" -m "${node-Node-Version: v26.3.1}"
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

# Mutation, red: accept a B with no trailer.
r="$(newrepo no-node)"
node="" byhand "$r" : :
run "a release commit naming no Node fails" fail "names no Node" \
	bash -c "cd '$r' && '$CHECK' v0.2.0 main"

# Mutation, red: test ancestry, not main's first-parent line.
r="$(newrepo inside)"
git -C "$r" checkout -q -b side
echo half >>"$r/main.go" && git -C "$r" commit -qam "feat: half a pull request"
half="$(git -C "$r" rev-parse HEAD)"
echo whole >>"$r/main.go" && git -C "$r" commit -qam "feat: the rest of it"
git -C "$r" checkout -q main && git -C "$r" merge -q --no-ff --no-edit side
git -C "$r" checkout -q --detach "$half"
build "$r" && git -C "$r" add -f static
git -C "$r" commit -qm "build(release): B" -m "Node-Version: v26.3.1"
git -C "$r" tag v0.2.0
git -C "$r" read-tree -u --reset "$half"
git -C "$r" commit -qm "build(release): R"
git -C "$r" checkout -q main && git -C "$r" merge -q --no-ff --no-edit "HEAD@{1}"
run "a build on a commit inside a merged pull request fails" fail "never stood at" \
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

r="$(newrepo no-runtime)"
byhand "$r" "git rm -rq --cached static/artifacts/runtime/1.0.0" :
run "a release commit without the page runtime fails" fail "holds no static/artifacts/runtime/1.0.0/runtime.js" \
	bash -c "cd '$r' && '$CHECK' v0.2.0 main"

# Mutation, red: allow static/artifacts/*, or static/artifacts/runtime/*.
artifact() { # <repo> <path under static/artifacts>: a B that writes it too
	r="$(newrepo "$1")"
	byhand "$r" "mkdir -p 'static/artifacts/$(dirname "$2")' && echo sneaked >'static/artifacts/$2' && git add -f static" :
	run "a release commit writing static/artifacts/$2 fails, naming it" fail "changes static/artifacts/$2" \
		bash -c "cd '$r' && '$CHECK' v0.2.0 main"
}
artifact changed-kit kit/0.1.0/kit.css
artifact new-kit kit/0.2.0/kit.css
artifact old-contract runtime/0.9.0/runtime.js
artifact other-contract runtime/1.1.0/runtime.js
artifact moved-contract runtime/.gitignore

# The directory every script above asks for. Mutation, red: print whatever the
# file holds.
names() { # <name> <want> <says> <the .gitignore, as printf writes it>
	printf "$4" >"$r/static/artifacts/runtime/.gitignore"
	run "$1" "$2" "$3" bash -c "cd '$r' && '$SCRIPT_DIR/page-runtime.sh'"
}
r="$(newrepo names)"
names "the page runtime is the one directory ignored" pass "static/artifacts/runtime/2.10.0" '# a comment\n\n/2.10.0/\n'
names "ignoring two directories is refused" fail "one contract's directory" '/1.0.0/\n/2.0.0/\n'
names "ignoring everything is refused" fail "one contract's directory" '*\n!.gitignore\n'
names "ignoring nothing is refused" fail "one contract's directory" '# nothing\n'
run "a commit's own page runtime is read from it" pass "static/artifacts/runtime/1.0.0" \
	bash -c "cd '$r' && '$SCRIPT_DIR/page-runtime.sh' HEAD"

# A branch that moves the contract from 1.0.0 commits main's build of it. The
# stand-in build copies the source it finds at its root, so building the branch
# rather than main shows. Mutations, red: compare nothing; build the branch;
# build whether or not a contract is added; leave the copy no .git; refuse no
# edit; compare edits with main's tip; build a remote's main unfetched; read a
# listing git refuses as empty.
moved() { # <name> <the kept runtime.js> [<another file to commit>]
	r="$(newrepo "$1")"
	printf '/build/\n' >"$r/.gitignore"
	git -C "$r" add -A
	git -C "$r" commit -qm "build: ignore the scratch directory"
	git -C "$r" checkout -q -b move
	echo changed >"$r/main.go"
	printf '# built\n/1.1.0/\n' >"$r/static/artifacts/runtime/.gitignore"
	mkdir -p "$r/static/artifacts/runtime/1.0.0"
	echo "$2" >"$r/static/artifacts/runtime/1.0.0/runtime.js"
	if [ $# -eq 3 ]; then
		mkdir -p "$(dirname "$r/$3")"
		echo extra >"$r/$3"
	fi
	git -C "$r" add -A
	git -C "$r" commit -qm "feat: move the contract"
}
standin='mkdir -p static/artifacts/runtime/1.0.0 && cp main.go static/artifacts/runtime/1.0.0/runtime.js'
kept() { # <name> <want> <says> <the build> [<main>]
	run "$1" "$2" "$3" bash -c "cd '$r' && '$KEPT' '${5:-main}' sh -c '$4'"
}
commit() { # <subject>: everything in the case's repository
	git -C "$r" add -A
	git -C "$r" commit -qm "$1"
}
bump() { # what main builds for 1.0.0 changes on main, as a dependency bump does
	git -C "$r" checkout -q main
	echo bumped >"$r/main.go"
	commit "build(deps): bump"
}
moved kept-main source
kept "a build of main that fails is refused" fail "failed" false
kept "a build of main that writes no runtime is refused" fail "wrote no static/artifacts/runtime/1.0.0/runtime.js" true
kept "main's build of the contract a branch leaves is taken" pass "1.0.0 is what main's" "$standin"
run "the copy of main it builds in is a nested checkout" pass "" bash -c "ls -d '$r'/build/kept-runtime/*/.git"
kept "a file only main's build has is refused" fail "only main's build has static/artifacts/runtime/1.0.0/more.js" \
	"$standin && echo more >static/artifacts/runtime/1.0.0/more.js"
moved kept-branch changed
kept "the branch's own build of the contract it leaves is refused" fail "they differ in static/artifacts/runtime/1.0.0/runtime.js" "$standin"
moved kept-extra source static/artifacts/runtime/1.0.0/extra.js
kept "a file main's build has not is refused" fail "only this change has static/artifacts/runtime/1.0.0/extra.js" "$standin"
moved kept-other source static/artifacts/runtime/0.8.0/runtime.js
kept "a contract main does not build is refused" fail "static/artifacts/runtime/0.8.0/runtime.js" "$standin"
r="$(newrepo kept-none)"
kept "nothing is built where no contract is newly committed" pass "no page runtime contract is newly committed" false
run "a base this checkout lacks is refused" fail "does not name a commit" \
	bash -c "cd '$r' && '$KEPT' nowhere true"
git -C "$r" rm -rq -- static/artifacts/runtime/0.9.0
run "a checkout with no contract committed needs no base" pass "no page runtime contract is committed" \
	bash -c "cd '$r' && '$KEPT' nowhere false"

# HEAD^1, which ci.yml names, is the main a run merges with or the one before
# the merge. The event's base may be older, and builds other bytes.
moved kept-older bumped
git -C "$r" branch before main
git -C "$r" branch docs main
bump
git -C "$r" checkout -q --detach main
git -C "$r" merge -q --no-ff --no-edit -X theirs move >/dev/null
kept "the pull request that moves the contract is held to the main it merges with" pass "1.0.0 is what main's" "$standin" HEAD^1
kept "an older main would refuse the right bytes" fail "they differ in static/artifacts/runtime/1.0.0/runtime.js" "$standin" before
run "a checkout two commits deep has all of that" pass "1.0.0 is what main's" bash -c \
	"git clone -q --depth 2 'file://$r' '$r-shallow' && cd '$r-shallow' && '$KEPT' HEAD^1 sh -c '$standin'"
git -C "$r" checkout -q -B main
git -C "$r" checkout -q docs
echo page >"$r/page.md"
commit "docs: write a page"
git -C "$r" checkout -q --detach main
git -C "$r" merge -q --no-ff --no-edit docs
kept "a pull request older than the move builds nothing" pass "no page runtime contract is newly committed" false HEAD^1

# On main, after the merge.
moved kept-late source
bump
git -C "$r" merge -q --no-ff --no-edit -X theirs move >/dev/null
kept "a merge after main's own build moved is refused on main" fail "revert the pull request that moved the contract" "$standin" HEAD^1
moved kept-squash source
git -C "$r" checkout -q main
git -C "$r" merge -q --squash move >/dev/null
commit "feat: move the contract"
kept "a commit with one parent is held to that parent" pass "1.0.0 is what main's" "$standin" HEAD^1
git -C "$r" checkout -q -b revert
git -C "$r" revert --no-edit HEAD >/dev/null
kept "a revert of the move may drop the contract it kept" pass "no page runtime contract is newly committed" false

# A contract main holds, which the build of a branch never writes.
r="$(newrepo kept-edited)"
git -C "$r" checkout -q -b edit
echo renamed >"$r/static/artifacts/runtime/0.9.0/runtime.js"
commit "refactor: rename across the tree"
kept "an edit of a contract main holds is refused" fail "static/artifacts/runtime/0.9.0/runtime.js" false
git -C "$r" rm -rq -- static/artifacts/runtime/0.9.0
commit "chore: drop a contract"
kept "dropping a contract main holds is refused, with none left" fail "static/artifacts/runtime/0.9.0/runtime.js" false
moved kept-both source
echo renamed >"$r/static/artifacts/runtime/0.9.0/runtime.js"
commit "refactor: rename across the tree"
kept "a move that edits another contract is refused" fail "static/artifacts/runtime/0.9.0/runtime.js" "$standin"
r="$(newrepo kept-own)"
build "$r"
git -C "$r" add -f static/artifacts/runtime/1.0.0
commit "build: commit the page runtime"
git -C "$r" checkout -q -b untrack
git -C "$r" rm -rq --cached static/artifacts/runtime/1.0.0
git -C "$r" commit -qm "build: stop committing it"
kept "the contract this source builds is no kept one" pass "no page runtime contract is newly committed" false
r="$(newrepo kept-behind)"
git -C "$r" branch behind
mkdir -p "$r/static/artifacts/runtime/0.9.5"
echo old >"$r/static/artifacts/runtime/0.9.5/runtime.js"
commit "feat: keep another contract"
git -C "$r" checkout -q behind
kept "a branch behind main dropped nothing main has added since" pass "no page runtime contract is newly committed" false

# A remote's main this checkout last fetched before a bump.
moved kept-stale bumped
git clone -q "$r" "$r-clone"
bump
r="$r-clone"
git -C "$r" checkout -q move
kept "a remote's main is fetched before it is built" pass "1.0.0 is what main's" "$standin" origin/main

# A git that refuses the listing alone, where every other call answers.
moved kept-refused changed
mkdir "$TMPROOT/nolist"
printf '#!/bin/sh\n[ "$1" != ls-files ] || exit 128\nexec "%s" "$@"\n' "$(command -v git)" >"$TMPROOT/nolist/git"
chmod 755 "$TMPROOT/nolist/git"
run "a listing git refuses is no empty one" fail "" \
	bash -c "cd '$r' && PATH='$TMPROOT/nolist':\"\$PATH\" '$KEPT' nowhere false"

# Mutation, red: drop the tree comparison.
r="$(newrepo partial)"
byhand "$r" : "mkdir -p static/dashboard && echo shell >static/dashboard/index.html && git add -f static/dashboard/index.html"
run "a removal that leaves part of the build on main fails" fail "does not restore" \
	bash -c "cd '$r' && '$CHECK' v0.2.0 main"

r="$(newrepo unmerged)"
build "$r"
bash -c "cd '$r' && '$MAKE_IT' v0.2.0 main v26.3.1" >/dev/null
git -C "$r" tag v0.2.0 release/v0.2.0^
run "a tag whose release pull request is not merged fails" fail "merge its release pull request first" \
	bash -c "cd '$r' && '$CHECK' v0.2.0 main"

r="$(newrepo direct-merge)"
build "$r"
bash -c "cd '$r' && '$MAKE_IT' v0.2.0 main v26.3.1" >/dev/null
git -C "$r" merge -q --no-ff --no-edit "release/v0.2.0^"
git -C "$r" tag v0.2.0 release/v0.2.0^
run "B merged into main without its removal fails" fail "is a parent of the merge commit" \
	bash -c "cd '$r' && '$CHECK' v0.2.0 main"

echo
echo "release-commit_test.sh: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
