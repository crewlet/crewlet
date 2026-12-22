package executor

import (
	"strings"

	"github.com/crewlet/crewlet/internal/shellword"
)

// hermesLinkedDirs and hermesLinkedFiles are what a home of the run's own links
// from the Hermes home the box's link leads to ([hermesOwnHome]): the person's
// settings, memories, skills and sign-ins, which Hermes writes through a link
// (measured on 0.23.3 and 0.23.4). A LIST, NEVER ALL THAT STANDS THERE: what a
// gateway is found by and answers from is the run's alone, gateway.lock above
// all, which as a link makes Hermes take the home it leads to for its own (read
// in its code). auth.json goes with auth.lock and shared, or two homes refresh
// one sign-in at once, which signed the person out (measured). No cron, whose
// jobs every run's gateway would start.
var (
	hermesLinkedDirs = []string{"memories", hermesSkillsDir, "plugin-data", "hooks", "skins", "shared", "mcp-tokens"}

	hermesLinkedFiles = []string{"config.yaml", ".env", "SOUL.md", "auth.json", "auth.lock", ".anthropic_oauth.json"}

	// hermesInstallDirs are linked where they stand: an account's own install of
	// Hermes keeps its programs there, and prepares them again in a home that has
	// none: 497 MB, and offline no start (measured on 0.23.3). Not `installs`
	// where the linked home has profiles: Hermes picks the environment there by the
	// plugins of the home and its profiles, so a run's start, which has no
	// profiles, would pick another for everybody (read in its code).
	hermesInstallDirs = []string{"installs", "tools"}
)

// hermesOwnHome is the part of a run's script that settles the Hermes home it
// runs in, once the release is read. Where [Paths.HermesHome] is a link out of
// the box ([homeInsideShell]), that is a home of the box's own at
// [Paths.HermesRunHome], so the run has a gateway of its own and its launch
// never edits the session store the link leads to; what
// [hermesLinkedDirs] names is linked in, and every plugin there but one of the
// name of the runner's. Everywhere else that path is a link to it. A box whose
// Hermes home moved across drops what was kept of the other store.
func hermesOwnHome(paths Paths) string {
	q := shellword.Quote
	return homeInsideShell(paths.Home) + strings.NewReplacer("%HOME%", q(paths.HermesHome()), "%RUN%", q(paths.HermesRunHome()),
		"%KEPT%", q(paths.HermesSessions())+" "+q(paths.HermesSearchedHeld()), "%PLUGIN%", hermesPluginName,
		"%DIRS%", strings.Join(hermesLinkedDirs, " "), "%FILES%", strings.Join(hermesLinkedFiles, " "),
		"%INSTALL%", strings.Join(hermesInstallDirs, " ")).Replace(hermesOwnHomeShell)
}

const hermesOwnHomeShell = `hhm=%HOME% hhr=%RUN%
hhno() { echo "crewlet: $1, so the run does not start" >&2; exit 1; }
hhlink() { [ "$(readlink "$hhr/$1")" = "$hhm/$1" ] || { rm -rf "$hhr/$1" && ln -s "$hhm/$1" "$hhr/$1"; } || hhno "$hhm/$1 could not be linked into the run's own Hermes home"; }
crinhome "$hhm"
if [ "$?" != 1 ]; then
  if [ -d "$hhr" ] && [ ! -L "$hhr" ]; then endgw; rm -rf "$hhr" %KEPT%; fi
  mkdir -p "$hhm" || hhno "the Hermes home $hhm could not be made"
  { rm -f "$hhr" && ln -s "$hhm" "$hhr"; } || hhno "the run's Hermes home could not be linked at $hhr"
else
  if [ -L "$hhr" ] || [ ! -d "$hhr" ]; then
    { rm -rf "$hhr" %KEPT% && mkdir -m 700 "$hhr"; } || hhno "the run's own Hermes home could not be made at $hhr"
  fi
  for hhf in %DIRS%; do
    [ -d "$hhm/$hhf" ] || ( umask 077; mkdir -p "$hhm/$hhf" ) || hhno "the Hermes home that $hhm links to has no $hhf, which could not be made there"
  done
  for hhf in %DIRS% %FILES%; do hhlink "$hhf"; done
  hhp=; for hhf in "$hhm"/profiles/*/; do [ ! -d "$hhf" ] || hhp=installs; done
  for hhf in %INSTALL%; do
    if [ -d "$hhm/$hhf" ] && [ "$hhf" != "$hhp" ]; then hhlink "$hhf"; elif [ -L "$hhr/$hhf" ]; then rm -f "$hhr/$hhf"; fi
  done
  mkdir -p "$hhr/plugins" || hhno "the run's own Hermes plugins could not be kept at $hhr/plugins"
  for hhf in "$hhr"/plugins/* "$hhr"/plugins/.[!.]*; do
    if [ -L "$hhf" ]; then case $(readlink "$hhf") in "$hhm"/plugins/*) rm -f "$hhf";; esac; fi
  done
  for hhf in "$hhm"/plugins/* "$hhm"/plugins/.[!.]*; do
    hhn=${hhf##*/}; [ -d "$hhf" ] || continue
    if [ "$hhn" = %PLUGIN% ]; then
      echo "crewlet: this run has a Hermes plugin of its own named %PLUGIN%, so the one at $hhf is not loaded" >&2
    elif [ ! -e "$hhr/plugins/$hhn" ] && [ ! -L "$hhr/plugins/$hhn" ]; then
      ln -s "$hhf" "$hhr/plugins/$hhn" || hhno "the plugin $hhf could not be linked into the run's own Hermes home"
    fi
  done
  HERMES_HOME=$hhr; export HERMES_HOME
fi
`
