package executor

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A RUN'S PLUGIN IN A PLUGIN STORE THAT LIES OUT OF ITS BOX'S HOME, which other
// boxes' runs install theirs in too, has an id of the box's own, so no launch
// removes another run's between its install and its start. Muse Code runs every
// plugin installed and approved in every session over the store (measured on
// 1.4.25), so each hook of it goes through a script that answers in the run's
// own sessions alone ([museOwnHook]). A marker beside the store's record is the
// run's lease ([leased]): Muse itself takes a plugin out, so what a launch finds
// lapsed goes by `muse plugins remove`, and then its marker. A store in the home
// is the box's alone, and its runs' plugin is [museNotesPlugin].

// museOwnID matches the id of every run's notes plugin.
var museOwnID = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^` + museNotesPlugin + `(-[0-9a-f]{12})?$`)
})

// museMarked ends a marker's name, after its plugin's id.
const museMarked = ".crewlet"

// MuseOwnPlugin is the id of the run's notes plugin in a store out of the home.
func (p Paths) MuseOwnPlugin() string { return museNotesPlugin + "-" + p.boxTag() }

// MusePluginLeased names the marker of the run's plugin, for its script to keep
// live. It is there only where the store lies out of the home, which the script
// reads off it.
func (p Paths) MusePluginLeased() string { return p.WorkDir() + "/muse-plugin" + stagingRecord }

// MuseOwnHook is the script the plugin's hooks go through ([museOwnHook]).
func (p Paths) MuseOwnHook() string { return p.WorkDir() + "/muse-own-hook" }

// museLeasedPlugin is the marker of the run's plugin among every run's.
func museLeasedPlugin(p Paths) leased {
	return leased{record: p.MusePluginLeased(), dir: path.Dir(p.MuseInstalled()),
		names: museNotesPlugin + "-" + strings.Repeat("[0-9a-f]", 12) + museMarked}
}

// museOwnHook is the script `ID COMMAND...`, which runs COMMAND, a hook of the
// plugin ID, only where that is this box's plugin and the session Muse names is
// this run's, a subagent's being given the run's too (measured on 1.4.25). BOTH ARE
// ASKED: where two boxes have the same paths, another's plugin runs this box's
// script, and on one host another's session runs it with this box's records, as a
// person's own does. Else it takes the input and answers nothing, as it does where
// either can't be read or its shell fails: no hook of a run's blocks a person's session.
func museOwnHook(p Paths) string {
	return fmt.Sprintf(`#!/bin/sh
trap 'exit 0' EXIT
if [ "${1-}" = %s ] && [ -n "${MUSE_SESSION_ID-}" ]; then
  own=
  { IFS= read -r own < %s; } 2> /dev/null
  if [ "$own" = "id $MUSE_SESSION_ID" ]; then
    trap - EXIT
    shift
    exec "$@"
  fi
fi
cat > /dev/null
`, p.MuseOwnPlugin(), shellword.Quote(p.SessionRecord()))
}

// museAside is the shell functions that have Muse Code change A COPY OF THE SETTINGS, NEVER
// THE HOME'S OWN FILE: `musealone ARGS`, one command of its with its settings in the
// run's directory ([Paths.MuseWired]), `musewired`, which lays what the launch wrote there,
// and `musealoneover`, which removes it. `muse plugins approve` and `remove` drop from the file
// every key they don't know, of a server its `required`, `type` and `disabled` too (measured on
// 1.4.25 and 1.5.5), and what somebody changed meanwhile could not be told from that. The
// plugin store is the home's either way, and the approval the same.
func museAside(p Paths) string {
	return strings.NewReplacer("DIR", shellword.Quote(p.MuseWired()), "RECORD", shellword.Quote(p.LaunchedSettings())).Replace(
		`musealone() { ( umask 077; mkdir -p DIR/muse ) && XDG_CONFIG_HOME=DIR muse "$@" < /dev/null; }
musewired() { ( umask 077; mkdir -p DIR/muse && rm -f DIR/muse/settings.json && { [ ! -f RECORD ] || cat < RECORD > DIR/muse/settings.json; } ); }
musealoneover() { rm -rf DIR; }
`)
}

// museUnplug is the shell function `museunplug ID`, which has Muse Code take the
// plugin ID out and then removes its marker. The marker stays where the store
// still holds the plugin, for a later launch to try again.
func museUnplug(p Paths) string {
	own := museLeasedPlugin(p)
	return museAside(p) + strings.NewReplacer("STORE", shellword.Quote(p.MuseInstalled()), "DIR", shellword.Quote(own.dir), "MARKED", museMarked).Replace(
		`museunplug() { musealone plugins remove "$1" --json > /dev/null 2>&1; musealoneover; `+
			`grep -qF "\"$1\"" STORE 2> /dev/null || rm -f DIR/"$1"MARKED; }`)
}

// musePluginRelease is the shell taking the run's own plugin out of a store out of
// the home as the run ends. One it
// could not take out goes by its marker, touched no more.
func musePluginRelease(p Paths) string {
	return strings.NewReplacer("RECORD", shellword.Quote(p.MusePluginLeased()), "UNPLUG", museUnplug(p), "OWN", p.MuseOwnPlugin()).Replace(
		`( [ ! -f RECORD ] || { UNPLUG; museunplug OWN; rm -f RECORD; } )`)
}

// museLookOver takes out of a store out of the home every dead run's plugin
// ([leased.look]), and the box's own, whose run is over: a person's off for either
// counts no more ([museSwitchedOff]). One that stays never ends the launch.
func museLookOver(ctx context.Context, box sandbox.Sandbox, p Paths) error {
	own := museLeasedPlugin(p)
	script := strings.NewReplacer("BIN", shellword.Quote(p.BinDir()), "UNPLUG", museUnplug(p), "LOOK", own.look(`printf '%s\n' "${1##*/}"`),
		"MARK", shellword.Quote(own.dir+"/"+p.MuseOwnPlugin()+museMarked), "OWN", p.MuseOwnPlugin()+museMarked).Replace(
		`PATH=BIN:"$PATH"; export PATH
UNPLUG
musedead=$( LOOK; [ ! -e MARK ] || echo OWN)
for musedead in $musedead; do museunplug "${musedead%.crewlet}"; done
exit 0`)
	return execOK(ctx, box, shellword.Login(script), "looking over "+own.dir+" for what dead runs left")
}

// museLiveSettings is the home's settings as they stand, nil for none.
func museLiveSettings(ctx context.Context, box sandbox.Sandbox, p Paths) ([]byte, error) {
	res, err := box.Exec(ctx, "cat -- "+shellword.Quote(p.MuseSettings())+" 2> /dev/null; exit 0", sandbox.ExecOptions{})
	if err != nil {
		return nil, fmt.Errorf("executor: reading the box home's Muse Code settings (%s): %w", p.MuseSettings(), err)
	}
	return []byte(res.Stdout), nil
}

// museOffLasts is what a refusal says more where said names a run's own plugin,
// which goes as that run ends, and a person's off with it.
func museOffLasts(said []string) string {
	if !slices.ContainsFunc(said, func(s string) bool { return strings.Contains(s, museNotesPlugin+"-") }) {
		return ""
	}
	return fmt.Sprintf(". An off for a plugin named %s-<box> lasts only as long as the run that brought it: to keep "+
		"every run's off, set plugins.activation.%s to \"off\"", museNotesPlugin, museNotesPlugin)
}

// saidOnce is said in order, each of it once.
func saidOnce(said []string) []string {
	slices.Sort(said)
	return slices.Compact(said)
}

// musePlugged is [museAside] and the shell functions `museplug`, which installs and approves the
// run's plugin "$mn", and `museunplugged`, which says why it could not. OUT OF THE
// HOME ITS MARKER COMES FIRST, so a script killed before its install leaves nothing
// that no marker speaks for. THE APPROVAL ALONE GOES INTO WHAT THE LAUNCH WROTE, which keeps
// what Muse drops ([museAside]), by the note helper, which the plugin's hooks run anyway:
// it fails where the copy holds none, as under a Muse that wrote elsewhere.
func musePlugged(p Paths) string {
	own := museLeasedPlugin(p)
	return museAside(p) + strings.NewReplacer("RECORD", shellword.Quote(own.record), "DIR", shellword.Quote(own.dir), "MARKED", museMarked,
		"HELPER", shellword.Quote(p.MuseNoteHelper()), "WROTE", shellword.Quote(p.LaunchedSettings()), "WIRED", shellword.Quote(p.MuseWired()),
		"PACKAGE", shellword.Quote(p.MuseNotesPlugin()), "ANSWER", shellword.Quote(p.MuseNotesInstall()), "ERRS", shellword.Quote(p.MuseWiringError()), "SAID", saidStart(museSaidMax)).Replace(
		`museplug() { { [ ! -f RECORD ] || { mkdir -p DIR && touch DIR/"$mn"MARKED; }; } 2> ERRS && musewired && musealone plugins install PACKAGE --scope user --json > ANSWER 2>> ERRS && musealone plugins approve "$mn" --json > /dev/null 2>> ERRS && HELPER -adapter muse-approved -plugin "$mn" -kept WROTE -now WIRED/muse/settings.json -out WIRED/approved < /dev/null 2>> ERRS && mv -f WIRED/approved WIRED/muse/settings.json; }
museunplugged() { echo "crewlet: the run's notes plugin could not be installed, so the run takes no notes between its steps and hands a repository cloned during it nothing: $([ ! -f ERRS ] || SAID < ERRS)" >&2; }
`)
}

// musePluginStands is the part of a run's script that looks, as Muse Code starts,
// whether a plugin in a store out of the home is still installed: another box's install
// or removal rewrites the same record, and could have dropped it. Where it is not, it is put
// in ONCE MORE, its approval, the same for the same package, in the settings already.
func musePluginStands(p Paths) string {
	return strings.NewReplacer("RECORD", shellword.Quote(p.MusePluginLeased()), "ANSWER", shellword.Quote(p.MuseNotesInstall()),
		"STORE", shellword.Quote(p.MuseInstalled()), "OWN", p.MuseOwnPlugin()).Replace(
		`musestands() { grep -qF '"OWN"' STORE 2> /dev/null; }
if [ -f RECORD ] && [ -f ANSWER ] && ! musestands; then mn=OWN; museplug; musealoneover; musestands || { museunplugged; rm -f ANSWER; }; fi
`)
}
