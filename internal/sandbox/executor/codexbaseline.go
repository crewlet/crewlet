package executor

import "github.com/crewlet/crewlet/internal/shellword"

// codexMemoryDirs are the directories under Codex's home it keeps its memory
// in, by the format of it a person chose; codexMemoryDir is the newer one's,
// which Codex itself chooses in a home that holds no older one, and the one a
// seat's memory is carried in.
var codexMemoryDirs = []string{codexFirstMemoryDir, codexMemoryDir}

const (
	codexFirstMemoryDir = "memories"
	codexMemoryDir      = "memories_v2"
)

// codexBaselineFile is the stored path of the file naming that directory's
// baseline: the git tree Codex last consolidated, an id and no note's text.
// BESIDE THE DIRECTORY, never in it, where Codex would take the file for a
// memory of its own.
const (
	codexBaselineFile      = "crewlet-" + codexMemoryDir + "-baseline"
	codexFirstBaselineFile = "crewlet-" + codexFirstMemoryDir + "-baseline"
)

// codexMemoryStores are the databases Codex keeps the jobs of each in, beside its
// own state. A NEW ONE IS ADDED AND NONE IS TAKEN OUT: a home keeps the file its
// Codex used before, and every run there is marked for one missing here.
var codexMemoryStores = []string{codexFirstDatabase, codexMemoryDatabase}

// codexBaselineGit is the shell's git over the memory directory $m, for a
// repository of Codex's own form: none of the box's git settings apply, nor the
// attributes a home keeps, which git reads without any, so a file is stored by
// its bytes, as Codex stores it.
const codexBaselineGit = `unset $(git rev-parse --local-env-vars) GIT_TEMPLATE_DIR GIT_DEFAULT_HASH
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_ATTR_NOSYSTEM=1
g() { git --git-dir="$m/.git" --work-tree="$m" -c core.attributesFile=/dev/null "$@"; }
based() { [ -d "$m/.git" ] && [ ! -L "$m/.git" ] && [ "$(cat "$m/.git/codex-baseline-version" 2> /dev/null)" = 1 ] && g rev-parse -q --verify 'HEAD^{tree}' 2> /dev/null; }
`

// codexBaseline is the part of a run's script that gives Codex back what it
// last consolidated, before its server starts, so its next consolidation is
// told what changed since and what was deleted, where an empty baseline shows
// it every file as new and no deletion. Only for a launch that restored the
// memory, and never the run's end.
//
// ONLY A BASELINE WHOSE TREE IS THE ONE THE SEAT'S MEMORY NAMES: the one
// standing in a kept box, or one made of the restored files where they are that
// tree. Any other goes, and Codex starts from an empty one: a note added since,
// one left out or another run's. The version is written last, so Codex takes a
// baseline cut short for none (git-utils/src/baseline.rs at rust-v0.171.0).
func codexBaseline(paths Paths) string {
	return codexInMemory(paths, `want=$(head -c 64 "$at" 2> /dev/null | tr -cd 0-9a-f)
if [ -n "$want" ] && ! command -v git > /dev/null; then echo 'crewlet: the box has no git, so Codex is not told what changed in its memory since it last consolidated it' >&2; exit 0; fi
if [ -n "$want" ]; then
`+codexBaselineGit+`[ "$(based)" != "$want" ] || exit 0
fi
rm -rf "$m/.git"
[ -n "$want" ] || exit 0
git init -q --template= --object-format=sha1 "$m" && g add -A -f && [ "$(g write-tree)" = "$want" ] &&
c=$(echo 'Initialize Codex git baseline' | GIT_AUTHOR_NAME=Codex GIT_AUTHOR_EMAIL=noreply@openai.com GIT_COMMITTER_NAME=Codex GIT_COMMITTER_EMAIL=noreply@openai.com git --git-dir="$m/.git" commit-tree "$want") &&
g update-ref HEAD "$c" && echo 1 > "$m/.git/codex-baseline-version" || rm -rf "$m/.git"
`)
}

// codexBaselineKept is the part of finish that names the memory directory's
// baseline for the take, once nothing of Codex runs that could move it, and
// names none where there is none.
func codexBaselineKept(paths Paths) string {
	return codexInMemory(paths, `rm -f "$at"
command -v git > /dev/null || exit 0
`+codexBaselineGit+`if t=$(based); then printf '%s\n' "$t" > "$at"; fi
`)
}

// codexInMemory runs script for each format's memory directory the box holds, m
// naming it and at its baseline's file, in a shell of its own and saying nothing
// but its own words, where the launch restored Codex's memory: the first format's
// only where the launch found it used ([codexFirstFormat]), since its directory
// is not the seat's otherwise.
func codexInMemory(paths Paths, script string) string {
	each := func(dir, baseline string) string {
		return `(
m=` + shellword.Quote(paths.CodexHome()+"/"+dir) + ` at=` + shellword.Quote(paths.CodexHome()+"/"+baseline) + `
[ -d "$m" ] && [ ! -L "$m" ] || { rm -f "$at"; exit 0; }
` + script + `) || :
`
	}
	return `if [ -f ` + shellword.Quote(paths.CodexRemembered()) + ` ]; then
` + each(codexMemoryDir, codexBaselineFile) +
		`if grep -q '"used": *true' ` + shellword.Quote(paths.CodexFirstMemory()) + ` 2> /dev/null; then
` + each(codexFirstMemoryDir, codexFirstBaselineFile) + `fi
fi
`
}
