#!/usr/bin/env bash
#
# check-adr-numbers_test.sh — the ADR number gate's own suite.
#
# The gate reads git history, which no Go test reaches, and regresses silently
# both ways: one that stops failing lets two pull requests take one number,
# and one that starts failing wedges every pull request. Each case builds a
# throwaway repository and runs the REAL script against it, with the person's
# git environment and configuration out of reach, as check-signoff_test.sh
# says why.
set -euo pipefail

for name in $(compgen -e); do
	case "$name" in
	GIT_*) unset "$name" ;;
	esac
done
unset CDPATH
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHECK="$SCRIPT_DIR/check-adr-numbers.sh"

TMPROOT="$(mktemp -d)"
trap 'rm -rf "$TMPROOT"' EXIT
export HOME="$TMPROOT/home"
export XDG_CONFIG_HOME="$HOME/.config"
export GIT_CONFIG_NOSYSTEM=1 GIT_ATTR_NOSYSTEM=1
export GIT_AUTHOR_NAME='Test Author' GIT_AUTHOR_EMAIL='author@example.com'
export GIT_COMMITTER_NAME='Test Author' GIT_COMMITTER_EMAIL='author@example.com'
export GIT_AUTHOR_DATE='2026-01-01T00:00:00Z' GIT_COMMITTER_DATE='2026-01-01T00:00:00Z'
mkdir -p "$HOME"

pass=0
fail=0

# newrepo makes a repository whose main holds adr/README.md and record 0216,
# and checks out a branch for the case to add to.
newrepo() {
	local d="$TMPROOT/$1"
	mkdir -p "$d/adr"
	git -C "$d" init -q -b main
	echo index >"$d/adr/README.md"
	echo old >"$d/adr/0216-an-old-decision.md"
	git -C "$d" add -A
	git -C "$d" commit -qm "chore: seed"
	git -C "$d" checkout -q -b change
	echo "$d"
}

commit() { # <repo> <message>
	git -C "$1" add -A
	git -C "$1" commit -qm "$2"
}

ask() { "$CHECK" main HEAD "$1"; } # <pull request>

check() { # <name> <want:pass|fail> <repo> <pull request> [<words the failure says>]
	local name="$1" want="$2" repo="$3" pr="$4" says="${5-}" out status got=pass
	out="$(cd "$repo" && ask "$pr" 2>&1)" && status=0 || status=$?
	[ "$status" -eq 0 ] || got=fail
	if [ "$got" = "$want" ] && { [ -z "$says" ] || grep -qF -- "$says" <<<"$out"; }; then
		pass=$((pass + 1))
		printf 'ok   %s\n' "$name"
	else
		fail=$((fail + 1))
		printf 'FAIL %s (wanted %s saying %q, got %s, exit %s)\n%s\n' "$name" "$want" "$says" "$got" "$status" "$out"
	fi
}

# Mutation, red: accept any number.
r="$(newrepo own)"
echo new >"$r/adr/2950-a-new-decision.md"
commit "$r" "docs(adr): add a record"
check "a record numbered by its pull request passes" pass "$r" 2950
check "the same record judged as another pull request's fails, naming the number" fail "$r" 2951 \
	"adr/2951-<its slug>.md"

r="$(newrepo next)"
echo new >"$r/adr/0217-a-new-decision.md"
commit "$r" "docs(adr): add a record"
check "a record taking the next free number fails, naming it" fail "$r" 2950 "0217-a-new-decision.md"

# Mutation, red: drop --no-renames.
r="$(newrepo renumber)"
git -C "$r" mv adr/0216-an-old-decision.md adr/0217-an-old-decision.md
commit "$r" "docs(adr): renumber a record"
check "a renumbered record fails" fail "$r" 2950 "removes 0216-an-old-decision.md"

r="$(newrepo own-number)"
git -C "$r" mv adr/0216-an-old-decision.md adr/2950-an-old-decision.md
commit "$r" "docs(adr): renumber a record"
check "a record renumbered to its own pull request's number fails" fail "$r" 2950 \
	"removes 0216-an-old-decision.md"

r="$(newrepo retitle)"
git -C "$r" mv adr/0216-an-old-decision.md adr/0216-a-retitled-decision.md
commit "$r" "docs(adr): retitle a record"
check "a retitle keeps its number and passes" pass "$r" 2950

r="$(newrepo retitle-and-own)"
git -C "$r" mv adr/0216-an-old-decision.md adr/0216-a-retitled-decision.md
echo new >"$r/adr/2950-a-new-decision.md"
commit "$r" "docs(adr): add a record and retitle the one it supersedes"
check "a retitle beside the pull request's own record passes" pass "$r" 2950

r="$(newrepo retitle-renumber)"
git -C "$r" mv adr/0216-an-old-decision.md adr/2951-a-retitled-decision.md
commit "$r" "docs(adr): retitle and renumber a record"
check "a retitle plus renumber fails" fail "$r" 2950 "removes 0216-an-old-decision.md"

r="$(newrepo removed)"
git -C "$r" rm -q adr/0216-an-old-decision.md
commit "$r" "docs(adr): remove a record"
check "a removed record fails, naming it" fail "$r" 2950 "removes 0216-an-old-decision.md"

r="$(newrepo edits)"
echo edited >>"$r/adr/0216-an-old-decision.md"
echo edited >>"$r/adr/README.md"
mkdir -p "$r/adr/assets" && echo x >"$r/adr/assets/0001-figure.md"
echo x >"$r/adr/notes.txt"
commit "$r" "docs(adr): edit"
check "edits, the README, a subdirectory and other files pass" pass "$r" 2950

r="$(newrepo wide)"
echo new >"$r/adr/12345-a-new-decision.md"
commit "$r" "docs(adr): add a record"
check "a five-digit pull request numbers its record with five digits" pass "$r" 12345

r="$(newrepo moved)"
git -C "$r" checkout -q main
echo other >"$r/adr/2949-another-decision.md"
commit "$r" "docs(adr): another pull request's record"
git -C "$r" checkout -q change
echo new >"$r/adr/2950-a-new-decision.md"
commit "$r" "docs(adr): add a record"
check "a record the base gained since is not this pull request's" pass "$r" 2950

# Mutation, red: diff from the base rather than the merge base.
r="$(newrepo base-renamed)"
git -C "$r" checkout -q main
git -C "$r" mv adr/0216-an-old-decision.md adr/0216-a-retitled-decision.md
commit "$r" "docs(adr): another pull request retitles a record"
git -C "$r" checkout -q change
echo edited >>"$r/adr/0216-an-old-decision.md"
commit "$r" "docs(adr): edit"
check "a record the base retitled since is not this pull request's" pass "$r" 2950

# Mutation, red: drop the README skip.
r="$(newrepo readme)"
git -C "$r" checkout -q main
git -C "$r" rm -q adr/README.md
commit "$r" "docs(adr): drop the README"
git -C "$r" checkout -q -B change main
echo index >"$r/adr/README.md"
commit "$r" "docs(adr): add the README"
check "adding the README passes" pass "$r" 2950

r="$(newrepo usage)"
check "a pull request that is not a number fails" fail "$r" "abc" "not a pull request number"

# ci.yml's OWN COMMAND, read from it and run where the job stands: on the commit
# GitHub makes of a pull request and main. A piece built on one that has not
# merged carries its record too, which is the lower piece's own once main has it.
# Mutations, red: name the event's base again, which a push leaves behind main;
# name the two sides the other way round, which judges nothing.
job="$(sed -n 's|^ *run: \(scripts/check-adr-numbers\.sh .*\)$|\1|p' "$SCRIPT_DIR/../.github/workflows/ci.yml")"
ask() { PR_NUMBER="$1" bash -euc "$job"; }
merged() { # <repo> <branch>: stand on the merge of branch into main
	git -C "$1" checkout -q --detach main
	git -C "$1" merge -q --no-ff --no-edit "$2"
}
r="$(newrepo series)"
echo new >"$r/adr/2949-a-lower-pieces-decision.md"
commit "$r" "docs(adr): add the lower piece's record"
git -C "$r" checkout -q -b above
echo new >"$r/adr/2950-a-new-decision.md"
commit "$r" "docs(adr): add a record"
ln -s "$SCRIPT_DIR" "$r/scripts"
merged "$r" above
check "a lower piece's record fails until main has it, saying what to wait for" fail "$r" 2950 \
	"once that piece is on main"
git -C "$r" checkout -q main
git -C "$r" merge -q --no-ff --no-edit change
merged "$r" above
check "the job judges no record main holds already" pass "$r" 2950
check "the job judges the pull request's own record" fail "$r" 2951 "2950-a-new-decision.md"

echo
echo "check-adr-numbers_test.sh: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
