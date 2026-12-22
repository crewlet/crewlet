package executor

import (
	"fmt"
	"maps"
	"slices"
	"strings"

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
	// the mapping, is off; and after an attempt that found it leaked (nm).
	line(`  gm=; rm -rf %s %s`, dir, q(paths.CopilotMapSeen()))
	line(`  [ -z "$nm" ] && [ -n "$cs" ] && [ -n "${%[1]s-}" ] && [ -z "${%[2]s+set}" ] && [ -z "${COPILOT_PROVIDER_BASE_URL-}" ] && [ ! -e %[3]s ] && [ ! -e %[4]s ] || return 0`,
		sandbox.GitURLVar, copilotMapVar, q(paths.CopilotMemoryOff()), q(paths.CopilotExtensionOff()))
	line(`  case ${cs##*/} in`)
	for _, name := range slices.Sorted(maps.Keys(mirrors)) {
		line(`  %s) mu=%s;;`, q(name), q(mirrors[name]))
	}
	line(`  *) return 0;;`)
	line(`  esac`)
	// ORIGIN AS IT STANDS: one URL, this company's Gitlet's, where git pushes
	// too. Several lines are several URLs; an @ is a user, no address.
	line(`  gu=$(git config --get-all remote.origin.url 2> /dev/null) || return 0`)
	line(`  case $gu in *[[:space:]@]*) return 0;; "$%s"/*) ;; *) return 0;; esac`, sandbox.GitURLVar)
	line(`  [ "$(git remote get-url --push --all origin 2> /dev/null)" = "$gu" ] || return 0`)
	// A PATTERN'S OWN CHARACTERS in the path would name other checkouts.
	line(`  gd=$(git rev-parse --absolute-git-dir 2> /dev/null) || return 0`)
	line(`  case $gd in *[]*?[\\]*) return 0;; esac`)
	line(`  mkdir -p %s && gw=$(mktemp -d %s/XXXXXXXXXXXX) || return 0`, dir, dir)
	line(`  { [ "$(git config --type=bool --get remote.origin.promisor)" != true ] || {`)
	line(`      git config --file "$gw/origin" remote.%[1]s.url "$gu" && git config --file "$gw/origin" remote.%[1]s.promisor true; }`,
		copilotMapRemote)
	line(`  } 2> /dev/null && git config --file "$gw/origin" remote.origin.url "$mu" && git config --file "$gw/origin" remote.origin.pushurl "$gu" &&`)
	// GIT'S OWN TWO USER FILES, in its order; one missing is passed over.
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
// the release, and starts the run again without the mapping. NEVER ONE THAT WENT
// ON: a launch that answered did its work, whatever the mark says. A wrapper
// between Copilot and its extension, which 1.0.129 has none of, would take the
// signal in Copilot's place.
func copilotMapSeen(paths Paths) string {
	return fmt.Sprintf(`if [ -z "$endedas" ] && [ -z "$nm" ] && [ -f %s ] && [ "$code" != 0 ] && ! fresh | grep -qF '"type":"assistant.message"'; then nm=1; `+
		`printf '{"type":"%s","data":{"mirror":true,"release":"%%s"}}\n' "$mr"; `+
		`printf 'crewlet: GitHub Copilot CLI %%s does not keep %s from what it starts, so this run is not offered the memory of its repository'"'"'s GitHub mirror\n' "$mr" >&2; `+
		`continue; fi`+"\n", shellword.Quote(paths.CopilotMapSeen()), copilotRelaunchMark, copilotMapVar)
}
