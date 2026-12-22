package executor

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// copilotMapVar is the variable git reads its user configuration's place from.
// `--secret-env-vars` leaves it to Copilot and a language server it starts, and
// takes it from the shell and from an extension (measured on 1.0.129; package
// doc, "Copilot's memory of a mirrored repository").
const copilotMapVar = "GIT_CONFIG_GLOBAL"

// copilotMapRemote is the promisor remote the mapping declares for Gitlet,
// ahead of origin: a seat's clone holds no file contents until git asks a
// promisor for them, and a mirror may be private, or behind.
const copilotMapRemote = "crewlet-gitlet"

// copilotMapped is what a launch of Copilot carries for the mapping, before
// its name and after its arguments: nothing where gm, the mapping's file, is
// empty. `env` becomes Copilot, so the script still holds Copilot's own pid.
const (
	copilotMappedEnv  = `${gm:+env "` + copilotMapVar + `=$gm"} `
	copilotMappedFlag = ` ${gm:+--secret-env-vars ` + copilotMapVar + `}`
)

// copilotMapDelete is the most the extension waits on Copilot's delete of a
// leaking launch's new session, a call inside one process, before it ends
// Copilot whatever became of it: a session not deleted by then may be resumed
// by the next launch, which records no kept checkouts in it and does not delete
// it where Copilot refuses it for its budget. copilotMapLeave is how long
// Copilot then has to leave on SIGTERM, many times the 2 s 1.0.129 takes, before
// SIGKILL. That covers a Copilot that ignores SIGTERM; one that ends its
// extensions and then hangs is ended by the run's deadline.
const (
	copilotMapDelete = 5 * time.Second
	copilotMapLeave  = 30 * time.Second
)

// copilotMapWatchOf is what a launch's extension watches the mapping by.
func copilotMapWatchOf(paths Paths) *copilotMapWatch {
	return &copilotMapWatch{Var: copilotMapVar, Dir: paths.CopilotMirror(), Seen: paths.CopilotMapSeen(),
		DeleteMs: copilotMapDelete.Milliseconds(), LeaveMs: copilotMapLeave.Milliseconds()}
}

// copilotMap is the shell function mapped, run by each launch attempt in the
// directory it starts in: gm is the mapping's file, "" for none.
//
// EVERY PUSH STILL GOES TO GITLET: only this checkout's origin is mapped, by a
// [remote] whose pushurl is Gitlet's, never `url.<mirror>.insteadOf`, which git
// applies to a pushurl too. The box's git is then asked where origin leads,
// and any other answer than these two URLs is no mapping.
//
// THE FILE'S NAME IS DRAWN FOR THE RUN: Copilot masks a secret's value
// wherever its stream shows it, so it must be in nothing the run is told.
func copilotMap(paths Paths, mirrors map[string]string) string {
	q := shellword.Quote
	dir := q(paths.CopilotMirror())
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line(`nm= gm= mr=${v#"${v%%%%[0-9]*}"}; mr=${mr%%.}; case $mr in *[!0-9.]*|'') mr='of an unread release';; esac`)
	line(`mapped() {`)
	// NONE where the seat's environment names a git configuration of its own,
	// which the flag would take from its shell; where Copilot's memory is off,
	// or a provider's address keeps it off; where the extension, which watches
	// the mapping, is off; and after an attempt that found it leaked (nm). A run
	// that starts in no checkout names no repository below.
	line(`  gm=; rm -rf %s %s`, dir, q(paths.CopilotMapSeen()))
	line(`  [ -z "$nm" ] && [ -z "${%[1]s+set}" ] && [ -z "${COPILOT_PROVIDER_BASE_URL-}" ] && [ ! -e %[2]s ] && [ ! -e %[3]s ] || return 0`,
		copilotMapVar, q(paths.CopilotMemoryOff()), q(paths.CopilotExtensionOff()))
	line(`  case ${cs##*/} in`)
	for _, name := range slices.Sorted(maps.Keys(mirrors)) {
		line(`  %s) mu=%s;;`, q(name), q(mirrors[name]))
	}
	line(`  *) return 0;;`)
	line(`  esac`)
	// ORIGIN AS IT STANDS: one URL, the one [sandbox.CloneRecipe] cloned this
	// directory's repository from, where git pushes too. A directory whose
	// origin is another repository of Gitlet's is not the mirrored one.
	line(`  gu=$(git config --get-all remote.origin.url 2> /dev/null) || return 0`)
	line(`  [ "$gu" = "${%s-}/${cs##*/}.git" ] || return 0`, sandbox.GitURLVar)
	line(`  [ "$(git remote get-url --push --all origin 2> /dev/null)" = "$gu" ] || return 0`)
	// A PATTERN'S OWN CHARACTERS in the path would name other checkouts.
	line(`  gd=$(git rev-parse --absolute-git-dir 2> /dev/null) || return 0`)
	line(`  case $gd in *[]*?[\\]*) return 0;; esac`)
	line(`  mkdir -p %s && gw=$(mktemp -d %s/XXXXXXXXXXXX) || return 0`, dir, dir)
	line(`  { [ "$(git config --type=bool --get remote.origin.promisor)" != true ] || {`)
	line(`      git config --file "$gw/origin" remote.%[1]s.url "$gu" && git config --file "$gw/origin" remote.%[1]s.promisor true; }`,
		copilotMapRemote)
	line(`  } 2> /dev/null && git config --file "$gw/origin" remote.origin.url "$mu" && git config --file "$gw/origin" remote.origin.pushurl "$gu" &&`)
	// AND WHAT NAMES THE MIRROR ITSELF: a push to its address is Gitlet's too,
	// where a checkout's later empty pushurl drops the one above; and the
	// credential helpers of the box's git files are not asked for the mirror.
	line(`    git config --file "$gw/origin" "url.$gu.pushInsteadOf" "$mu" && git config --file "$gw/origin" "credential.$mu.helper" '' &&`)
	// GIT'S OWN TWO USER FILES, in its order; one missing is passed over. Git
	// follows no include for `git config --global`, which here reads nothing of
	// theirs and writes what goes with the run: Copilot's own process alone.
	line(`    git config --file "$gw/git" --add include.path "${XDG_CONFIG_HOME:-$HOME/.config}/git/config" &&`)
	line(`    git config --file "$gw/git" --add include.path "$HOME/.gitconfig" &&`)
	line(`    git config --file "$gw/git" "includeIf.gitdir:$gd.path" "$gw/origin" || return 0`)
	line(`  [ "$(%[1]s="$gw/git" git remote get-url origin 2> /dev/null)" = "$mu" ] &&`, copilotMapVar)
	line(`    [ "$(%[1]s="$gw/git" git remote get-url --push --all origin 2> /dev/null)" = "$gu" ] || return 0`, copilotMapVar)
	line(`  gm=$gw/git`)
	line(`}`)
	return b.String()
}

// copilotMapSeen is the shell of one launch attempt's end where its extension
// found the variable outside Copilot and ended it before its first request
// (copilot_steer.js, THE MIRROR'S CONFIGURATION SEEN): it says so once, with
// the release, and starts the run again without the mapping, whatever status
// Copilot left with. NEVER ONE THAT ANSWERED: a tool runs only after an
// answer, so a launch with none did no work, and one with any is not repeated.
// A wrapper between Copilot and its extension, which 1.0.129 has none of,
// would take the signals in Copilot's place. The ended launch's own line,
// "session not found" for the session deleted under it, stays above ours on the
// error stream: no limit or sign-in marker of Copilot's profile matches it.
func copilotMapSeen(paths Paths) string {
	return fmt.Sprintf(`if [ -z "$endedas" ] && [ -z "$nm" ] && [ -f %s ] && ! fresh | grep -qF '"type":"assistant.message"'; then nm=1; `+
		`printf '{"type":"%s","data":{"mirror":true,"release":"%%s"}}\n' "$mr"; `+
		`printf 'crewlet: GitHub Copilot CLI %%s does not keep %s from what it starts, so this run is not offered the memory of its repository'"'"'s GitHub mirror\n' "$mr" >&2; `+
		`continue; fi`+"\n", shellword.Quote(paths.CopilotMapSeen()), copilotRelaunchMark, copilotMapVar)
}
