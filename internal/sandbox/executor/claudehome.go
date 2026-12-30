package executor

import (
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// claudeSignInFloor is the oldest Claude Code release a run over a linked
// `~/.claude` starts on: the first that reads CLAUDE_SECURESTORAGE_CONFIG_DIR,
// which keeps the sign-in and the lock on its refresh in that directory while
// the state is in another ([claudeHome]).
//
// THE VARIABLE IS UNDOCUMENTED, so a later release may drop it: a run then ends
// as not signed in and says why ([claudeHomeEnded]), and the sign-in it does not
// find stays as it was (measured with the variable left out). What nothing here
// sees is a release that takes the sign-in there and its lock elsewhere, so
// repeat by hand for a new one: two runs at once over an expired sign-in send one
// refresh, which lands in that directory (measured on 2.1.330 and 2.1.355).
const claudeSignInFloor = "2.1.144"

// claudeMadeDirs, claudeLinkedDirs and claudeLinkedFiles are what a directory of
// the box's own links from the `~/.claude` the box's link leads to
// ([claudeHome]). A LIST, NEVER ALL THAT STANDS THERE: `.claude.json`, its
// backups and every cache are the box's, and `.credentials.json`, which Claude
// Code replaces by a rename, would part from the sign-in it links to.
var (
	// claudeMadeDirs are made where they are missing: Claude Code makes none
	// through a link to nothing, and loses what it would keep there (measured for
	// plugins, read for the others).
	claudeMadeDirs = []string{"projects", "tasks", "plans", "file-history", "agent-memory", "skills", "plugins"}

	// claudeLinkedDirs are a person's alone to make, so nothing empty is left in
	// their directory: the link comes to life once one stands there, as a write by
	// its path in `~/.claude` makes it (measured for agents). One by the box's own
	// path fails until then, and says so.
	claudeLinkedDirs = []string{"rules", "commands", "agents", "output-styles", "workflows", "hooks"}

	// claudeLinkedFiles are linked to the file their own links lead to: Claude
	// Code writes settings.json through one link, and would replace a person's
	// second one by a file (measured).
	claudeLinkedFiles = []string{"settings.json", "CLAUDE.md"}
)

// claudeHome is the part of a Claude Code script that settles the directory the
// harness keeps its state in, before it starts. Where [Paths.ClaudeConfigDir]
// really lies outside the box's home ([homeInsideShell]), that is a directory of
// the box's own, [Paths.ClaudeRunConfig], with the entries above linked in and
// CLAUDE_SECURESTORAGE_CONFIG_DIR on the linked one; everywhere else it is the
// home's, its state linked ([claudeStateLink]). It leaves the linked directory as
// chout ("" for none) and the state file the harness reads as chs.
//
// THE QUESTION BEFORE A LAUNCH (launch false) REMOVES NOTHING: its error stream is
// not the run's, so what stands in a link's place, or a directory of the box's own
// that nothing uses any more, is the launch's to remove and to name.
func claudeHome(paths Paths, launch bool) string {
	q := shellword.Quote
	keep, own, signIn, servers := `[ -L "$cho/$1" ] || [ ! -e "$cho/$1" ] || return 1; `, "", "", ""
	if launch {
		keep, own, signIn, servers = "", claudeOwnGone, claudeOwnSignIn, claudeServersUnread
	}
	return homeInsideShell(paths.Home) + homeFileShell + linkPlaceShell + strings.NewReplacer("%DIR%", q(paths.ClaudeConfigDir()),
		"%OWN%", q(paths.ClaudeRunConfig()), "%STATE%", q(paths.ClaudeState()), "%MADE%", strings.Join(claudeMadeDirs, " "),
		"%DIRS%", strings.Join(claudeLinkedDirs, " "), "%FILES%", strings.Join(claudeLinkedFiles, " "),
		"%KEEP%", keep, "%OWNGONE%", own, "%SIGNIN%", signIn, "%SERVERS%", servers,
		"%STATELINK%", claudeStateLink(paths)).Replace(claudeHomeShell)
}

// The launch's parts of [claudeHomeShell], which each remove or say something.
const (
	claudeOwnGone = `if [ -d "$cho" ] && [ ! -L "$cho" ]; then
  rm -rf "$cho" && echo "crewlet: $chd lies in the box's home again, so the run uses it, and the box's own $cho was removed" >&2
fi`
	claudeOwnSignIn     = `rm -rf "$cho/.credentials.json" || chno "$cho/.credentials.json could not be removed"`
	claudeServersUnread = `[ "$chs" = "$chh" ] || ! grep -qE '"mcpServers"[[:space:]]*:[[:space:]]*[{][[:space:]]*([^}[:space:]]|$)' "$chh" 2> /dev/null ||
    echo "crewlet: the run reads $chs, so none of the MCP servers $chh names" >&2`
)

const claudeHomeShell = `chd=%DIR% cho=%OWN% chh=%STATE% chs= chout=
chno() { echo "crewlet: $1, so the run does not start" >&2; exit 1; }
chfree() { %KEEP%crgone "$cho/$1" || chno "$cho/$1 could not be removed"; }
chlink() { ! [ -L "$cho/$1" ] || [ "$(readlink "$cho/$1")" != "$2" ] || return 0
! chfree "$1" || ln -s "$2" "$cho/$1" || chno "$2 could not be linked at $cho/$1"; }
crinhome "$chd"; case $? in
0)
  %STATELINK%  chs=$chd/.claude.json; [ ! -L "$chs" ] || chs=$chh
  [ ! -f "$chd/.config.json" ] || chs=$chd/.config.json
  %OWNGONE%
  ;;
1)
  chout=$chd
  if [ -L "$cho" ] || [ ! -d "$cho" ]; then
    { rm -rf "$cho" && ( umask 077; mkdir -p "$cho" ); } || chno "the box's own $cho could not be made"
  fi
  for chn in %MADE%; do
    [ -d "$chd/$chn" ] || ( umask 077; mkdir "$chd/$chn" ) 2> /dev/null ||
      echo "crewlet: $chd has no $chn, and it could not be made there, so the run keeps nothing in it" >&2
    chlink "$chn" "$chd/$chn"
  done
  for chn in %DIRS%; do chlink "$chn" "$chd/$chn"; done
  for chn in %FILES%; do crocin "$chd/$chn"; [ ! -L "$crof" ] || crof=$chd/$chn; chlink "$chn" "$crof"; done
  for chn in .config.json .claude.json; do
    if [ -f "$chd/$chn" ] && [ ! -L "$chd/$chn" ]; then chs=${chs:-$chd/$chn}; chlink "$chn" "$chd/$chn"
    elif [ "$chn" = .claude.json ]; then chlink "$chn" "$chh"
    else chfree "$chn"; fi
  done
  chs=${chs:-$chh}
  %SERVERS%
  %SIGNIN%
  CLAUDE_CONFIG_DIR=$cho CLAUDE_SECURESTORAGE_CONFIG_DIR=$chd; export CLAUDE_CONFIG_DIR CLAUDE_SECURESTORAGE_CONFIG_DIR
  ;;
*) chno "$chd is a link this box cannot follow" ;;
esac
`

// claudeSignInNames is every variable that signs Claude Code in, or may, with none
// of the switches of a cloud on: those switches, and each key, token or identity
// its profile names for its own service.
var claudeSignInNames = sync.OnceValue(func() []string {
	p, _ := harnessprofile.Builtin(ClaudeCodeName)
	names := p.CredentialEnvNames(nil)
	for _, r := range p.SignInRoutes {
		if r.Switch == "" {
			names = append(names, r.MaySign...)
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(names)))
})

// claudeSignInSaid is the part of a run's script that says whose sign-in the run
// uses, where the company set a Claude Code login for the seat and the run was not
// given it: the linked directory's ([signInKept]), by the one look that started the
// harness on it (chout, [claudeHome]), or, in a directory of the home, what a link
// at the login's file leads to ([loginLinksSaid]).
//
// ONLY WHERE A LOGIN FILE CAN SIGN THE RUN IN: a key, a token or a cloud goes
// before one, so where the environment, the start directory's settings, the managed
// ones or those of the home's own directory hold any ([claudeSignInNames],
// apiKeyHelper) it says nothing. One in the linked directory's is kept there too.
func claudeSignInSaid(req sandbox.RunRequest, paths Paths) string {
	if len(loginsBelow(req.Logins, paths, paths.ClaudeConfigDir())) == 0 {
		return ""
	}
	names := claudeSignInNames()
	return `chk= chg=$chd/settings.json; [ -z "$chout" ] || chg=
for chn in ` + strings.Join(names, " ") + `; do eval "chv=\${$chn:-}"
  case $chv in '' | 0 | [Nn][Oo] | [Oo][Ff][Ff] | [Ff][Aa][Ll][Ss][Ee]) ;; *) chk=1 ;; esac; done
for chf in ` + strings.Join(claudeManagedSettings, " ") + ` ` + claudeStartSettingsFiles + ` "$chg"; do
  ! grep -qE '"(apiKeyHelper|` + strings.Join(names, "|") + `)"[[:space:]]*:' "$chf" 2> /dev/null || chk=1; done
if [ -n "$chk" ]; then :
elif [ -n "$chout" ]; then unchecked ` + shellword.Quote(signInKept("Claude Code directory")) + `
else ` + loginLinksSaid(req, paths, paths.ClaudeConfigDir(), "Claude Code") + `fi
`
}

// claudeHomeEnded is the part of a run's script that says, its harness over, where
// the release did not keep its sign-in in the linked `~/.claude` ([claudeHome]):
// it wrote one in the directory of the box's own, which the next launch removes,
// or ended as not signed in while the linked directory holds one.
func claudeHomeEnded(paths Paths) string {
	return `if [ -n "$chout" ]; then
  chr=$(grep ` + claudeResultLine + ` ` + shellword.Quote(ClaudeCode{}.Output(paths).Stdout) + ` 2> /dev/null | tail -n 1)
  chv="Claude Code ${n:-(its release unread)}"
  if [ -e "$cho/.credentials.json" ]; then
    echo "crewlet: $chv kept a sign-in in $cho and not in $chout, where CLAUDE_SECURESTORAGE_CONFIG_DIR puts it; the next run removes it, so sign in to $chout" >&2
  else case $chr in *'"is_error":true'*) case $chr in *'"result":"Not logged in'*)
    ! grep -q '"claudeAiOauth"' "$chout/.credentials.json" 2> /dev/null ||
      echo "crewlet: $chv did not take the sign-in in $chout, where CLAUDE_SECURESTORAGE_CONFIG_DIR puts it, so the run ended as not signed in" >&2 ;; esac ;; esac
  fi
fi
`
}
