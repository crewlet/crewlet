package executor

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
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
	hermesLinkedDirs = []string{"memories", hermesSkillsDir, "skill-bundles", "plugin-data", "hooks", "skins", "shared",
		"mcp-tokens", "vault", "pending"}

	// shell-hooks-allowlist.json holds the person's word on each hook config.yaml
	// names, a hook without it skipped, a guard too; with its lock, or two homes
	// writing it lose an approval; .env.lock is `.env`'s. ESTOP is `hermes
	// pause`, which holds every new turn (all read in its code). NO config.yaml,
	// which the run's home has a copy of ([hermesOwnConfig]).
	hermesLinkedFiles = []string{".env", ".env.lock", ".op.env", "SOUL.md", "auth.json", "auth.lock", ".anthropic_oauth.json",
		"shell-hooks-allowlist.json", "shell-hooks-allowlist.json.lock", "ESTOP", "memory_store.db"}

	// hermesFoundLinks are linked only where they stand. An account's own install
	// of Hermes keeps its programs in installs and tools, and prepares them again
	// in a home that has none: 497 MB, and offline no start (measured on 0.23.3).
	// Not `installs` where the linked home has profiles: Hermes picks the
	// environment there by the plugins of the home and its profiles, so a run's
	// start, which has no profiles, would pick another for everybody (read in its
	// code). The Google skill puts a new file in its link's place (read in its
	// code), so a sign-in made in a box whose linked home has none stays there.
	// `home` is the HOME of the commands Hermes runs in a container. The rest is
	// what a memory provider, a managed local model, npm, the language servers, a
	// Google sign-in (`auth`), a scheduled job's script and Hermes's relay keep at
	// the top of a Hermes home, and the windows it learned of models.
	hermesFoundLinks = []string{"installs", "tools", "google_token.json", "google_client_secret.json", "honcho.json",
		"mem0.json", "supermemory.json", "hindsight", "byterover", "models", "runtimes", "npmrc", "lsp", "auth",
		"home", "scripts", "relay-plugins.toml", "context_length_cache.yaml", "context_length_cache.yaml.lock"}
)

// hermesOwnHome is the part of a run's script that settles the Hermes home it
// runs in, before Hermes runs at all. Where [Paths.HermesHome], or its state.db,
// config.yaml or .env, is a link out of the box ([homeInsideShell]), that is a
// home of the box's own at [Paths.HermesRunHome], so the run has a gateway of its
// own and its launch never edits the session store a link leads to; what
// [hermesLinkedDirs] names is linked in, and every plugin there but one of the
// name of the runner's; config.yaml is copied ([hermesOwnConfig]). `hhown` gives
// the carry script the linked home, and has that gateway connect to no chat
// platform. Everywhere else that path is a link to it. A box
// whose Hermes home moved across drops what was kept of the other store; where
// a link cannot be followed, or leads out of the box into a directory that is not
// there, the run is refused first, and the box keeps it.
func hermesOwnHome(paths Paths) string {
	q := shellword.Quote
	return homeInsideShell(paths.Home) + homeFileShell + strings.NewReplacer("%HOME%", q(paths.HermesHome()), "%RUN%", q(paths.HermesRunHome()),
		"%KEPT%", q(paths.HermesSessions())+" "+q(paths.HermesSearchedHeld())+" "+q(paths.HermesLastWord()),
		"%WORD%", q(paths.HermesLastWord()), "%PLUGIN%", hermesPluginName,
		"%DIRS%", strings.Join(hermesLinkedDirs, " "), "%FILES%", strings.Join(hermesLinkedFiles, " "),
		"%FOUND%", strings.Join(hermesFoundLinks, " ")).Replace(hermesOwnHomeShell)
}

// hermesSignIn is what a run says that signs in with its linked Hermes home's
// login in place of the company's ([hermesSignInSaid]).
const hermesSignIn = "this box's Hermes home is a link out of it, so the run uses the sign-in kept there, not the login the company set for the seat"

// hermesNotGiven opens what a run says whose Hermes home is the box's own and which
// has not all of the company's Hermes login ([hermesSignInSaid]).
const hermesNotGiven = "not given to the run, of the login the company set for the seat: "

// hermesSignInSaid is the part of a run's script that says whose sign-in the run
// uses, in its record too (`unchecked`, [hermesCarryRun]): where the box is meant to
// hold the company's Hermes login and its Hermes home itself is a link out of it,
// since the engine writes no login through that link and a setup step that made it
// took the place of one written before. THE SCRIPT SAYS IT, NOT THE SEED'S LOG: the
// seed runs before the setup steps, and fails only where the link stood already.
//
// In a home of the box's own, where a file of that login is a link, it names each
// login file the run was not given and what is there. All are written or none, so
// it names those the box lacks too, and a link that is a settings file alone as the
// reason. A FILE THAT IS THERE IS NOT NAMED: the seed may have written it before a
// setup step made the link. NEVER WHOSE SIGN-IN WINS, which the files decide.
func hermesSignInSaid(req sandbox.RunRequest, paths Paths) string {
	home := paths.HermesHome() + "/"
	elsewhere := func(rel string) bool { return !strings.HasPrefix(paths.Home+"/"+rel, home) }
	logins := slices.DeleteFunc(slices.Clone(req.Logins), elsewhere)
	if len(logins) == 0 {
		return ""
	}
	beside := ""
	if settings := slices.DeleteFunc(slices.Clone(req.LoginFiles), func(rel string) bool {
		return elsewhere(rel) || slices.Contains(logins, rel)
	}); len(settings) > 0 {
		beside = strings.NewReplacer("%BOX%", shellword.Quote(paths.Home), "%SETTINGS%", shellQuoteAll(settings)).Replace(
			`  [ -n "$hhl" ] || [ -z "$hhk" ] || for hhf in %SETTINGS%; do
    if [ -L %BOX%/"$hhf" ] || ! crocin %BOX%/"$hhf"; then hhl="${hhk#, }, since $hhf is a link that leads elsewhere and a login's files are given whole or not at all" hhk=; break; fi
  done
`)
	}
	return strings.NewReplacer("%SIGNIN%", shellword.Quote(hermesSignIn), "%NOT%", shellword.Quote(hermesNotGiven),
		"%BOX%", shellword.Quote(paths.Home), "%LOGINS%", shellQuoteAll(logins), "%BESIDE%", beside).Replace(`if [ "$hhin" = 1 ]; then unchecked %SIGNIN%; else hhl= hhk=
  for hhf in %LOGINS%; do
    if [ -L %BOX%/"$hhf" ] || ! crocin %BOX%/"$hhf"; then hhl="$hhl${hhl:+, }$hhf (a link there leads elsewhere, and Hermes finds what stands where it leads)"
    elif [ ! -e %BOX%/"$hhf" ]; then hhk="$hhk, $hhf (not in this box)"; fi
  done
%BESIDE%  [ -z "$hhl" ] || unchecked %NOT%"$hhl$hhk"
fi
`)
}

// startsFrom has a read of the box's release run in the home its runs have
// ([startsFrom]), since any `hermes` writes in its home: the box's own where it has
// one, else as a run's script settles it ([hermesOwnHome]). That makes the link of a
// home in the box anew each time, so for a moment there is none: no read of the release
// runs beside a live run.
func (Hermes) startsFrom(paths Paths) string {
	q := shellword.Quote
	return hermesStopGateway(paths, hermesGatewayStop) + "( umask 077; mkdir -p " + q(paths.WorkDir()) + " )\n" +
		"if [ -d " + q(paths.HermesRunHome()) + " ] && [ ! -L " + q(paths.HermesRunHome()) + " ]; then HERMES_HOME=" +
		q(paths.HermesRunHome()) + "; export HERMES_HOME; else\n" + hermesOwnHome(paths) + "fi\n"
}

// hermesOwnConfig keeps the config.yaml of a home of the run's own, A COPY OF THE
// LINKED HOME'S, in which the runner's plugin is enabled and Hermes saves what
// the run sets. What it was copied from is kept beside it (hhs): the copy stays,
// with what was set in it, while the linked home's file reads as that does, and
// is made anew once it reads otherwise. That record goes with the old copy and is
// written last, so a launch killed between has the next one make the copy anew,
// and hhs.next says a file there is a copy meanwhile. Where the linked home has
// none, none is made, and one Hermes or the agent made in the box stays; a file
// behind a directory the box cannot enter is not taken for none. What the box kept of
// the file's words ([Paths.HermesLastWord]) goes with a copy the linked home's
// replaces.
const hermesOwnConfig = `  hhc=$hhr/config.yaml hhs=$hhr/.crewlet-config hho=$hhm/config.yaml
  crocin "$hho"; [ -x "${crof%/*}/" ] || hhno "$hho cannot be read, and the run's own Hermes home keeps a copy of it"
  if [ -e "$hho" ]; then
    [ -f "$hho" ] && hhv=$(cat "$hho" && echo .) || hhno "$hho cannot be read, and the run's own Hermes home keeps a copy of it"
    if [ -L "$hhc" ] || [ ! -f "$hhc" ] || [ "$(cat "$hhs" 2> /dev/null && echo .)" != "$hhv" ]; then
      ( umask 077; rm -rf "$hhs.next" "$hhc.next" && cat "$hho" > "$hhs.next" && rm -rf "$hhc" "$hhs" %WORD% &&
        cat "$hhs.next" > "$hhc.next" && mv -f "$hhc.next" "$hhc" && mv -f "$hhs.next" "$hhs"
      ) || hhno "$hho could not be copied to $hhc, the run's own"
    fi
  elif [ -e "$hhs" ] || [ -e "$hhs.next" ]; then
    rm -rf "$hhc" "$hhs" "$hhs.next" %WORD% || hhno "$hhc, a copy of $hho, which is gone, could not be removed"
  fi
`

const hermesOwnHomeShell = `hhm=%HOME% hhr=%RUN% hhown=
hhno() { echo "crewlet: $1, so the run does not start" >&2; exit 1; }
hhlink() { [ "$(readlink "$hhr/$1")" = "$hhm/$1" ] || { rm -rf "$hhr/$1" && ln -s "$hhm/$1" "$hhr/$1"; } || hhno "$hhm/$1 could not be linked into the run's own Hermes home"; }
crinhome "$hhm"; hhin=$?
[ "$hhin" != 2 ] || hhno "the Hermes home $hhm is a link this box cannot follow"
hhout=$hhin; for hhf in state.db config.yaml .env; do
  [ "$hhin$hhf" != 1state.db ] || continue
  crocin "$hhm/$hhf"; hhd=$?; [ "$hhd" != 1 ] || [ ! -L "$hhm/$hhf" ] || [ -d "${crof%/*}/" ] || hhd=2 # its disk not mounted
  case $hhd in 0) ;; 1) hhout=1;; *) hhno "$hhm/$hhf is a link this box cannot follow";; esac
done
if [ "$hhout" = 0 ]; then
  if [ -d "$hhr" ] && [ ! -L "$hhr" ]; then endgw; rm -rf "$hhr" %KEPT%; fi
  mkdir -p "$hhm" || hhno "the Hermes home $hhm could not be made"
  { rm -f "$hhr" && ln -s "$hhm" "$hhr"; } || hhno "the run's Hermes home could not be linked at $hhr"
else
  if [ -L "$hhr" ] || [ ! -d "$hhr" ]; then
    [ "$hhin" = 1 ] || endgw
    { rm -rf "$hhr" %KEPT% && mkdir -m 700 "$hhr"; } || hhno "the run's own Hermes home could not be made at $hhr"
  fi
  for hhf in %DIRS%; do
    [ -d "$hhm/$hhf" ] || ( umask 077; mkdir -p "$hhm/$hhf" ) || hhno "the Hermes home $hhm has no $hhf, which could not be made there for the run's own to link"
  done
  for hhf in %DIRS% %FILES%; do hhlink "$hhf"; done
` + hermesOwnConfig + `  hhp=; for hhf in "$hhm"/profiles/*/; do [ ! -d "$hhf" ] || hhp=installs; done
  hhl=" $(cat "$hhr/.crewlet-linked" 2> /dev/null) " hhk=
  for hhf in %FOUND%; do
    if [ -e "$hhm/$hhf" ] && [ "$hhf" != "$hhp" ]; then hhlink "$hhf"; hhk="$hhk $hhf"; continue; fi
    case $hhl in *" $hhf "*) rm -rf "$hhr/$hhf";; *) [ ! -L "$hhr/$hhf" ] || rm -f "$hhr/$hhf";; esac
  done
  printf '%s\n' "$hhk" > "$hhr/.crewlet-linked" || hhno "what is linked into the run's own Hermes home could not be kept"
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
  HERMES_HOME=$hhr hhown=$hhm; export HERMES_HOME
fi
`
