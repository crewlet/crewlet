package executor

import (
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/shellword"
)

// hermesReleaseRead sets v to what the box's `hermes --version` prints: `Hermes
// Agent v0.23.3 (2026.9.24) · upstream …` and lines about the install. It is
// asked in a home of the question's own ([hermesReleaseShell]).
//
// A HOME HERMES HAS NOT STARTED IN PRINTS NOTHING, where Hermes's own installer
// put it on the machine: each home has a Python environment of its own, which its
// first start makes and `--version` only looks for (0.23.3 and 1.0.8). So Hermes
// is started once in the run's home, by its profile's prepare_args, and asked
// again: 11 to 15 s, measured. v stays empty where that start failed, and hve
// holds why.
func hermesReleaseRead(paths Paths) string {
	q := shellword.Quote
	profile, _ := harnessprofile.Builtin(HermesName)
	start := make([]string, 0, len(profile.PrepareArgs))
	for _, arg := range profile.PrepareArgs {
		start = append(start, q(arg))
	}
	return strings.NewReplacer("%HOME%", q(paths.HermesReleaseHome()), "%RUN%", q(paths.HermesRunHome()),
		"%SAID%", q(paths.HermesReleaseSaid()), "%START%", strings.Join(start, " ")).Replace(hermesReleaseShell)
}

// hermesReleaseShell is [hermesReleaseRead]'s shell.
//
// ITS OWN HOME FOR THE QUESTION (hvask), with the update check off and the run's
// home's environments linked in: Hermes ends `--version` by looking for an update,
// up to a minute in a home that has not looked for a day (15 to 61 s measured,
// 0.2 s without), and only the home's own config.yaml turns that off. The run's is
// the person's or the agent's to write.
//
// THE ACCOUNT'S PACKAGES ARE COPIED IN FOR THE START (hvpackages), where its
// install kept them, so a new home starts offline too. A copy, since the
// environment's files are hard links to them and an agent's edit would be the
// person's; removed after it, so a home prepared again gets the account's newest.
const hermesReleaseShell = `hvh=%HOME% hvr=%RUN% hve=%SAID%
hvask() {
  rm -rf "$hvh"
  ( umask 077; mkdir -p "$hvh" && printf 'updates:\n  check: false\n' > "$hvh/config.yaml" ) &&
    { [ ! -d "$hvr/installs" ] || ln -s "$hvr/installs" "$hvh/installs"; }
  HERMES_HOME=$hvh hermes --version < /dev/null 2> "$hve"
}
hvpackages() {
  ` + hermesAccountPackages + `  [ -d "$hvu" ] && [ ! -e "$hvr/cache/uv" ] || return 1
  ( umask 077; cp -R -P "$hvu" "$hvh/uv" && mkdir -p "$hvr/cache" && mv "$hvh/uv" "$hvr/cache/uv" ) 2> /dev/null ||
    { rm -rf "$hvh/uv"; return 1; }
}
v=$(hvask)
if [ -z "$v" ]; then
  hvp=; ! hvpackages || hvp=1
  if hermes %START% < /dev/null > /dev/null 2> "$hve"; then
    v=$(hvask); [ -n "$v" ] || v=$(hermes --version < /dev/null 2> "$hve")
  fi
  [ -z "$hvp" ] || mv "$hvr/cache/uv" "$hvh/uv" 2> /dev/null
fi
rm -rf "$hvh"
`

// hermesAccountPackages sets hvu to where the account the box runs as has the
// packages Hermes's installer fetched, and returns from its function where the
// machine names no such account. BY THE MACHINE'S WORD, HOME being the box's: the
// account's name after a tilde, which eval reads, so one of a name's characters.
const hermesAccountPackages = `hvu=$(id -un 2> /dev/null); case $hvu in '' | [0-9-]* | *[!A-Za-z0-9._-]*) return 1;; esac
  eval "hvu=~$hvu/.hermes/cache/uv"
`

// hermesReleaseWhy sets hvw to one line of what Hermes said ([hermesReleaseShell]'s
// hve): the first that names what failed, `error: Failed to download …` or
// `hermes: source-update completion failed: …`, else its last. Its own last only
// has the reader run `hermes pm repair`.
const hermesReleaseWhy = `hvw=$(grep -E '^ *error: |^hermes: .*failed' "$hve" | head -n 1 | sed 's/^ *//')
  [ -n "$hvw" ] || hvw=$(grep . "$hve" | tail -n 1)
`

// hermesReleaseUnread ends a run whose box's Hermes names no release at all, the
// end of what Hermes said before the line that says so ([hermesStderrShown]).
var hermesReleaseUnread = `if [ -z "$v" ]; then
  ` + hermesReleaseWhy + fmt.Sprintf(`  echo 'crewlet: hermes said:' >&2; %s < "$hve" >&2`, saidEnd(hermesStderrShown)) + `
  printf '%s\n' "crewlet: this box's hermes --version printed nothing, so the run does not start. Hermes Agent prepares a new home when it first starts there, from the network or the packages its installer keeps in ~/.hermes/cache/uv: $hvw" >&2; exit 1
fi
`

// releaseShell is a read of the box's release outside a run's script
// ([releaseReader]), in the home its runs have, since any `hermes` writes in its
// home: the box's own where it has one, else as a run's script settles it
// ([hermesOwnHome]). That makes the link of a home in the box anew each time, so
// for a moment there is none: no read of the release runs beside a live run.
func (Hermes) releaseShell(paths Paths) string {
	return hermesInRunHome(paths) + hermesReleaseRead(paths) + `if [ -z "$v" ]; then
  ` + hermesReleaseWhy + `  printf '%s\n' "$hvw" >&2; exit 1
fi
printf '%s\n' "$v"
`
}

// hermesInRunHome is the part of [Hermes.releaseShell] that settles the home, for any
// other question of a box's Hermes with no run beside it.
func hermesInRunHome(paths Paths) string {
	q := shellword.Quote
	return hermesStopGateway(paths, hermesGatewayStop) + "( umask 077; mkdir -p " + q(paths.WorkDir()) + " )\n" +
		"if [ -d " + q(paths.HermesRunHome()) + " ] && [ ! -L " + q(paths.HermesRunHome()) + " ]; then HERMES_HOME=" +
		q(paths.HermesRunHome()) + "; export HERMES_HOME; else\n" + hermesOwnHome(paths) + "fi\n"
}

// releaseWait is every read's wait, and a first start's in the box's home.
func (Hermes) releaseWait() time.Duration { return harnessVersionWait + harnessprofile.PrepareWait }
