package executor

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/programtest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// settingsBox is a real box on the engine host whose setup left setups as Claude Code's settings,
// "" for none, a Claude Code runner, the folder those are in, and a stand-in for Claude Code whose
// `claude doctor` prints said and keeps, in the directory asked, the settings it was asked about and
// the environment it was asked in.
func settingsBox(t *testing.T, setups, said string) (r *Runner, box sandbox.Sandbox, dir, asked string) {
	t.Helper()
	r, box, dir = folderBox(t)
	if setups != "" {
		put(t, dir, "settings.json", setups)
	}
	paths := PathsFor(box)
	asked = filepath.Join(paths.Home, "asked")
	put(t, asked, "said", said)
	if err := errors.Join(os.MkdirAll(paths.BinDir(), 0o755), programtest.WriteFile(paths.BinDir()+"/claude", []byte(`#!/bin/sh
[ "$*" = doctor ] || exit 9
cd "$HOME" && cat settings.json > `+asked+`/about && env > `+asked+`/env && : > left-here && cat `+asked+`/said
`), 0o755)); err != nil {
		t.Fatal(err)
	}
	return r, box, dir, asked
}

// settingsOf is where a seat's set keeps r's settings, and their format.
func settingsOf(r *Runner) (string, executorkeep.Format) {
	switch r.harness.Name() {
	case CodexName:
		return codexConfigStored, executorkeep.CodexConfig
	case QwenCodeName:
		return qwenSettingsStored, executorkeep.QwenSettings
	case OpenCodeName:
		return openCodeSettingsStored[0], executorkeep.OpenCodeSettings
	}
	return claudeSettingsStored, executorkeep.ClaudeSettings
}

// launchSettings launches r in box over the seat's stored settings, "" for none, by req.
func launchSettings(t *testing.T, r *Runner, box sandbox.Sandbox, stored string, req sandbox.RunRequest) string {
	t.Helper()
	if req.Memory = (&sandbox.HarnessMemory{}); stored != "" {
		at, _ := settingsOf(r)
		req.Memory = memoryOfFiles(sandbox.HarnessMemoryFile{Path: at, Content: stored})
	}
	return launchBy(t, r, box, req)
}

// newBox is a box this launch is the first in.
var newBox = sandbox.RunRequest{MemorySetup: sandbox.MemorySetup{Made: true}}

// laidOut is settings as Claude Code lays them out.
func laidOut(t *testing.T, settings string) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Indent(&b, []byte(settings), "", "  "); err != nil {
		t.Fatal(err)
	}
	return b.String() + "\n"
}

// keptAfter is the settings a seat's set holds for r once a take's change is merged into those stored,
// "" for none.
func keptAfter(t *testing.T, r *Runner, stored string, got map[string]executorkeep.FileChange) string {
	t.Helper()
	at, format := settingsOf(r)
	c, changed := got[at]
	if !changed {
		return stored
	}
	if c.Format != format.Name() || c.Kind != executorkeep.FileConfig || c.Executable {
		t.Errorf("the settings came back as %+v, want configuration of their format, not executable", c)
	}
	var was *string
	if stored != "" {
		was = &stored
	}
	m, err := executorkeep.MergeOn(format, was, c.Base, c.Captured)
	if err != nil {
		t.Fatal(err)
	}
	if m.Content == nil {
		return ""
	}
	return *m.Content
}

// leftSettings are what a take of r names of the settings, by setting and why.
func leftSettings(t *testing.T, r *Runner, left executorkeep.LeftOuts) []string {
	t.Helper()
	at, _ := settingsOf(r)
	var out []string
	for _, f := range left.Files {
		if f.Path != at || !f.Config || f.Holds() {
			t.Errorf("left out is %+v, want settings alone, holding nothing back", f)
		}
		out = append(out, f.Entry+" "+string(f.Why))
	}
	if left.More != 0 {
		t.Errorf("%d more are left out unnamed", left.More)
	}
	slices.Sort(out)
	return out
}

// WHAT A RUN SETS IN ITS HOME IS SET IN THE SEAT'S LATER RUNS, over what the box's setup sets there:
// a hook of the seat's beside the setup's, and its value in the place of the setup's for one variable.
// The set holds the seat's settings alone. One the run takes out is the seat's no more, one of the
// setup's that it takes out is named and there again, and a run that changes none changes nothing.
//
// Mutations, each red: lay the seat's file in the place of the setup's, or beside it; keep the
// setup's settings with the seat's, or what the run changed of them for the setup's; leave the setup's
// changed file in a kept box; name nothing of the setup's; send a file the run left as it was.
func TestWhatARunSetsInItsHomeIsSetInTheSeatsLaterRuns(t *testing.T) {
	t.Parallel()
	const setups = `{"model":"opus","env":{"TEAM":"1","SHARED":"setup"},
		"hooks":{"Stop":[{"hooks":[{"type":"command","command":"setups"}]}]}}`
	r, box, dir, _ := settingsBox(t, setups, "")
	last := launchSettings(t, r, box, "", newBox)
	if got := readBoxFile(dir, "settings.json"); got != setups {
		t.Fatalf("with nothing of the seat's, the launch left\n%s", got)
	}
	if got, left := taken(t, r, box); len(got) != 0 || !left.Empty() {
		t.Fatalf("a run that set nothing hands back %v and leaves out %+v", keysOf(got), left)
	}
	put(t, dir, "settings.json", `{"env":{"TEAM":"1","SHARED":"seat","MINE":"1"},"permissions":{"deny":["Bash(rm *)"]},"model":"opus",
		"hooks":{"Stop":[{"hooks":[{"type":"command","command":"setups"},{"type":"command","command":"seats"}]}]}}`)
	got, left := taken(t, r, box)
	stored := keptAfter(t, r, "", got)
	const seats = `"env":{"SHARED":"seat","MINE":"1"},"permissions":{"deny":["Bash(rm *)"]},` +
		`"hooks":{"Stop":[{"hooks":[{"type":"command","command":"seats"}]}]}`
	if stored != laidOut(t, "{"+seats+"}") || len(got) != 1 || !left.Empty() {
		t.Errorf("of the run's settings the set keeps\n%s\nand %+v is left out; want the run's own and nothing", stored, left)
	}

	launchSettings(t, r, box, stored, sandbox.RunRequest{MemorySetup: sandbox.MemorySetup{From: last}})
	if got, want := readBoxFile(dir, "settings.json"), laidOut(t, `{"model":"opus","env":{"TEAM":"1","SHARED":"seat","MINE":"1"},
		"hooks":{"Stop":[{"hooks":[{"type":"command","command":"setups"},{"type":"command","command":"seats"}]}]},
		"permissions":{"deny":["Bash(rm *)"]}}`); got != want {
		t.Errorf("the seat's next run in the box has\n%s\nwant\n%s", got, want)
	}

	r, box, dir, _ = settingsBox(t, `{"env":{"SHARED":"other","THEIRS":"2"},"outputStyle":"short"}`, "")
	launchSettings(t, r, box, stored, newBox)
	if got, want := readBoxFile(dir, "settings.json"), laidOut(t, `{"env":{"SHARED":"seat","THEIRS":"2","MINE":"1"},
		"outputStyle":"short",`+strings.TrimPrefix(seats, `"env":{"SHARED":"seat","MINE":"1"},`)+"}"); got != want {
		t.Errorf("the seat's run in another box has\n%s\nwant\n%s", got, want)
	}
	if got, left = taken(t, r, box); len(got) != 0 || !left.Empty() {
		t.Errorf("a run that left its settings alone hands back %v and leaves out %+v", keysOf(got), left)
	}
	put(t, dir, "settings.json", `{"outputStyle":"short","env":{"SHARED":"seat","MINE":"1"},"permissions":{"deny":["Bash(rm *)"]}}`)
	got, left = taken(t, r, box)
	if now := keptAfter(t, r, stored, got); now != laidOut(t, `{"env":{"SHARED":"seat","MINE":"1"},"permissions":{"deny":["Bash(rm *)"]}}`) {
		t.Errorf("without the hook the run took out, the set keeps\n%s", now)
	}
	if said := leftSettings(t, r, left); !slices.Equal(said, []string{"env.THEIRS delivered"}) {
		t.Errorf("left out are %q, want the setup's variable the run took out", said)
	}
	if err := os.Remove(filepath.Join(dir, "settings.json")); err != nil {
		t.Fatal(err)
	}
	if got, left = taken(t, r, box); keptAfter(t, r, stored, got) != "" || !left.Empty() {
		t.Errorf("with the file gone the take hands back %+v and leaves out %+v, want the seat's settings gone", got, left)
	}
}

// A SETTING THE BOX'S SETUP BRINGS AND THE SEAT KEEPS AS WELL STANDS ONCE, or the hook would run twice on
// each event; so where an image takes up what a run once set for itself. The run that takes it out takes
// the seat's, and is told that the setup's is there again.
//
// Mutation: lay the seat's setting beside the setup's of its key.
func TestASettingTheSetupHoldsAsWellStandsOnce(t *testing.T) {
	t.Parallel()
	const rule = `"permissions":{"deny":["Bash(rm *)"]}`
	both := laidOut(t, `{`+rule+`,"hooks":{"Stop":[{"hooks":[{"type":"command","command":"both"}]}]}}`)
	r, box, dir, _ := settingsBox(t, both, "")
	launchSettings(t, r, box, both, newBox)
	if got := readBoxFile(dir, "settings.json"); got != both {
		t.Errorf("a hook and a rule that the setup and the seat both hold stand as\n%s\nwant each once", got)
	}
	if got, left := taken(t, r, box); len(got) != 0 || !left.Empty() {
		t.Errorf("a run that left them alone hands back %v and leaves out %+v", keysOf(got), left)
	}
	put(t, dir, "settings.json", `{`+rule+`}`)
	got, left := taken(t, r, box)
	if now := keptAfter(t, r, both, got); now != laidOut(t, `{`+rule+`}`) {
		t.Errorf("without the hook the run took out, the set keeps\n%s", now)
	}
	if said := leftSettings(t, r, left); !slices.Equal(said, []string{"hooks.Stop delivered"}) {
		t.Errorf("left out are %q, want the setup's hook alone", said)
	}
}

// A SETTING THAT IS NOT KEPT COSTS THE SEAT NOTHING ELSE: the others of its file are kept, and what
// is stored in its place stands, as does what the run took out of the list it wrote it in. Each is
// named once, for why, and never by a secret.
//
// Mutations, each red: leave the whole file out with one setting; drop the stored one the run changed;
// drop the rule it took out; judge a secret last; name a list's setting for each of its items; say a
// secret that is a setting's name.
func TestASettingThatIsNotKeptCostsTheSeatNothingElse(t *testing.T) {
	t.Parallel()
	r, box, dir, asked := settingsBox(t, "", "")
	stored := laidOut(t, `{"env":{"TOKEN_FILE":"/run/t"},"permissions":{"deny":["Bash(rm *)"],"ask":["Bash(git push *)"]}}`)
	launchSettings(t, r, box, stored, newBox)
	const secret = "sk-test-handed-to-the-job-0123456789"
	put(t, dir, "settings.json", `{"env":{"TOKEN_FILE":"`+secret+`","PATH":"/opt/x","NEW":"1","`+secret+`":"1","ANTHROPIC_AUTH_TOKEN":"`+secret+`"},
		"permissions":{"deny":["Skill","mcp__*"],"allow":["Bash(curl -H `+secret+` *)"]},"enabledPlugins":{"p@m":true},
		"pluginConfigs":{"p@m":{"options":{"key":"`+secret+`"}}},"extraKnownMarketplaces":{
		"n":{"source":{"source":"github","repo":"example/n"}},
		"m":{"source":{"source":"url","url":"https://example.com/m.json","headers":{"Authorization":"Bearer `+secret+`"}}}}}`)
	got, left := taken(t, r, box, secret)
	const added = `"enabledPlugins":{"p@m":true},"extraKnownMarketplaces":{"n":{"source":{"source":"github","repo":"example/n"}}}}`
	const kept = `{"env":{"TOKEN_FILE":"/run/t","NEW":"1"},"permissions":{"deny":["Bash(rm *)"]},` + added
	if now := keptAfter(t, r, stored, got); now != laidOut(t, kept) {
		t.Errorf("the set keeps\n%s\nwant the new variable, plugin and marketplace, the changed variable and the rule it replaced as "+
			"they stood, and no question", now)
	}
	if c := got[claudeSettingsStored]; c.Captured == nil || strings.Contains(*c.Captured, secret) {
		t.Errorf("the take sends %+v", c)
	}
	if said, want := leftSettings(t, r, left), []string{"env holds_secret", "env.ANTHROPIC_AUTH_TOKEN holds_secret",
		"env.PATH overrules_launch", "env.TOKEN_FILE holds_secret", "extraKnownMarketplaces.m holds_secret",
		"permissions.allow holds_secret", "permissions.deny overrules_launch",
		"pluginConfigs.p:m holds_secret"}; !slices.Equal(said, want) {
		t.Errorf("left out are %q, want %q", said, want)
	}
	if about := readBoxFile(asked, "about"); about != laidOut(t, `{"env":{"NEW":"1"},`+added) {
		t.Errorf("Claude Code was asked about\n%s\nwant what is kept alone", about)
	}

	put(t, dir, "settings.json", `{"env":{"TOKEN_FILE":"/run/t","PATH":"/opt/x"},"permissions":{"deny":["Bash(rm *)"],"ask":["Bash(git push *)"]}}`)
	if got, left = taken(t, r, box); len(got) != 0 || !slices.Equal(leftSettings(t, r, left), []string{"env.PATH overrules_launch"}) {
		t.Errorf("a run whose one change is not kept hands back %v and leaves out %+v", keysOf(got), left)
	}
}

// A SETTING ITS LAUNCH NOW MAKES ITSELF IS NOT GIVEN TO THE RUN, AND STANDS: the launch's holds
// there, the run is given the seat's others, each take of the run names it, and nothing the run does
// to them takes it from the seat, whose next launch may make none.
//
// Mutations, each red: lay it all the same; leave it out of the take's names; send it as removed;
// judge the change on what the run was given of the file.
func TestASettingItsLaunchMakesIsWithheldAndStands(t *testing.T) {
	t.Parallel()
	r, box, dir, _ := settingsBox(t, `{"env":{"SETUPS":"1"}}`, "")
	stored := laidOut(t, `{"env":{"REGION":"seat","MINE":"1"}}`)
	req := newBox
	req.Env = map[string]string{"REGION": "company"}
	launchSettings(t, r, box, stored, req)
	if got := readBoxFile(dir, "settings.json"); got != laidOut(t, `{"env":{"SETUPS":"1","MINE":"1"}}`) {
		t.Errorf("the run has\n%s\nwant it without the variable its launch sets", got)
	}
	withheld := []string{"env.REGION overrules_launch"}
	if got, left := taken(t, r, box); len(got) != 0 || !slices.Equal(leftSettings(t, r, left), withheld) {
		t.Errorf("a run that changed nothing hands back %v and leaves out %+v, want %q", keysOf(got), left, withheld)
	}
	put(t, dir, "settings.json", `{"env":{"SETUPS":"1","REGION":"run"}}`)
	got, left := taken(t, r, box)
	if now := keptAfter(t, r, stored, got); now != laidOut(t, `{"env":{"REGION":"seat"}}`) || !slices.Equal(leftSettings(t, r, left), withheld) {
		t.Errorf("the set keeps\n%s\nand %+v is left out, want the withheld one as it stood, named once", now, left)
	}
	if c := got[claudeSettingsStored]; c.Base == nil || c.Base.Digest != executorkeep.FileDigest(stored) {
		t.Errorf("the change is judged on %+v, want the file the seat holds, the withheld setting in it", c.Base)
	}
	r, box, dir, _ = settingsBox(t, "", "")
	launchSettings(t, r, box, stored, newBox)
	if got := readBoxFile(dir, "settings.json"); got != stored {
		t.Errorf("a launch that sets no such variable gives its run\n%s\nwant both", got)
	}
}

// A SETTING THE RUN LEFT AS IT WAS IS NOT JUDGED AGAIN, whatever the run did to what it needs: the
// file of the agent the seat's sessions run as, say, which this run deleted. The setting stands, and
// the next launch, which finds no such agent, withholds it, and its take says so.
//
// Mutation: judge every setting at a take, and this goes red.
func TestASettingTheRunLeftAsItWasIsNotJudgedAgain(t *testing.T) {
	t.Parallel()
	setting, setup := laidOut(t, `{"agent":"guide"}`), sandbox.MemorySetup{Made: true}
	r, box, dir, _ := settingsBox(t, "", "")
	launchMemory(t, r, box, folderOf(map[string]string{"settings.json": setting,
		"agents/guide.md": "---\nname: guide\ndescription: d\n---\nGuide.\n"}), setup)
	if got := readBoxFile(dir, "settings.json"); got != setting {
		t.Fatalf("beside its agent's file the run has\n%s\nwant the setting", got)
	}
	if err := os.Remove(filepath.Join(dir, "agents", "guide.md")); err != nil {
		t.Fatal(err)
	}
	got, left := taken(t, r, box)
	if c := got[inFolder("agents/guide.md")]; len(got) != 1 || !c.Removed() || c.Base == nil || !left.Empty() {
		t.Errorf("without its agent's file the take hands back %v and leaves out %+v, want that file's removal alone",
			keysOf(got), left)
	}
	r, box, dir, _ = settingsBox(t, "", "")
	launchMemory(t, r, box, folderOf(map[string]string{"settings.json": setting}), setup)
	if now := readBoxFile(dir, "settings.json"); now != "" {
		t.Errorf("with no such agent the next run has\n%s\nwant no setting", now)
	}
	if got, left = taken(t, r, box); len(got) != 0 || !slices.Equal(leftSettings(t, r, left), []string{"agent overrules_launch"}) {
		t.Errorf("the next run's take hands back %v and leaves out %+v, want the agent named", keysOf(got), left)
	}
}

// WHAT CLAUDE CODE CAN'T READ IS NOT KEPT, for one such value has it read nothing of the file, in
// every later run: the setting the run wrote is left out and what stood in its place stands, and one
// laid by the launch that this release can't read any more is the seat's no longer. WHERE CLAUDE CODE
// DOES NOT ANSWER every setting is kept. A file the run left as it was asks it nothing, nor does one of
// a run that still works, of which nothing is kept. It is asked under the switches every launch of it sets.
//
// Mutations, each red: keep what it names; leave the whole file out; ask of a file nothing changed
// in, or of a run's at work; ask under no switches; fail the take without an answer.
func TestWhatClaudeCodeCannotReadIsNotKept(t *testing.T) {
	t.Parallel()
	r, box, dir, asked := settingsBox(t, `{"env":{"SETUPS":"1"}}`, `
Invalid settings
- /home/x/settings.json › model: Expected string, but received number
- /home/x/settings.json › statusLine.command: Expected string, but received undefined
  Suggested fix: name one
`)
	stored := laidOut(t, `{"model":"opus","statusLine":{"type":"command"},"env":{"MINE":"1"}}`)
	launchSettings(t, r, box, stored, newBox)
	if got, left := taken(t, r, box); len(got) != 0 || !left.Empty() || readBoxFile(asked, "about") != "" {
		t.Errorf("a file as it was hands back %v, leaves out %+v and asks about %q", keysOf(got), left, readBoxFile(asked, "about"))
	}
	put(t, dir, "settings.json", `{"env":{"SETUPS":"1","MINE":"1","NEW":"1"},"model":5,"statusLine":{"type":"command"}}`)
	if _, err := r.TakeMemory(t.Context(), box, nil, nil, false); err != nil || readBoxFile(asked, "about") != "" {
		t.Errorf("of a run at work Claude Code is asked about %q (%v)", readBoxFile(asked, "about"), err)
	}
	got, left := taken(t, r, box)
	if now := keptAfter(t, r, stored, got); now != laidOut(t, `{"model":"opus","env":{"MINE":"1","NEW":"1"}}`) {
		t.Errorf("the set keeps\n%s\nwant the model as it stood, the new variable, and no status line", now)
	}
	if said := leftSettings(t, r, left); !slices.Equal(said, []string{"model invalid", "statusLine invalid"}) {
		t.Errorf("left out are %q, want the two Claude Code names", said)
	}
	if env := strings.Split(readBoxFile(asked, "env"), "\n"); !slices.Contains(env, "DISABLE_AUTOUPDATER=1") {
		t.Errorf("Claude Code was asked in the environment %q, without its launch's switches", env)
	}

	for name, answers := range map[string]string{"fails": "exit 1", "says nothing of settings": "echo Healthy"} {
		if err := programtest.WriteFile(PathsFor(box).BinDir()+"/claude", []byte("#!/bin/sh\n"+answers+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		got, left = taken(t, r, box)
		if now := keptAfter(t, r, stored, got); now != laidOut(t, `{"model":5,"statusLine":{"type":"command"},"env":{"MINE":"1","NEW":"1"}}`) ||
			!left.Empty() {
			t.Errorf("where Claude Code %s the set keeps\n%s\nand %+v is left out, want everything kept", name, now, left)
		}
	}
}

// A SETTINGS FILE NOTHING PARTS IS WHOSE IT WAS. One the setup left that Claude Code reads no setting
// in, a link or one past what a file may hold is the setup's: no launch lays a setting there, the
// seat's stand, and a run's change of it is named. One the run leaves so is the seat's, named for what
// it is, and the stored ones stand.
//
// Mutations, each red: lay the seat's over a file nothing splits; write through the setup's link; take
// a file of the setup's for the seat's; call a file the run broke its removal.
func TestASettingsFileNothingPartsIsWhoseItWas(t *testing.T) {
	t.Parallel()
	large := `{"x":"` + strings.Repeat("x", executorkeep.HarnessFileMaxBytes) + `"}`
	stored := laidOut(t, `{"env":{"MINE":"1"}}`)
	for name, leaves := range map[string]struct {
		why  executorkeep.LeftOutReason
		make func(dir string)
	}{
		"no JSON":    {executorkeep.LeftInvalid, func(dir string) { put(t, dir, "settings.json", "{// a comment\n}") }},
		"a link":     {executorkeep.LeftBadPath, func(dir string) { link(t, "mine.json", filepath.Join(dir, "settings.json")) }},
		"a long one": {executorkeep.LeftTooLarge, func(dir string) { put(t, dir, "settings.json", large) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			at := func(dir string) string {
				to, _ := os.Readlink(filepath.Join(dir, "settings.json"))
				return to + readBoxFile(dir, "settings.json")
			}
			r, box, dir, _ := settingsBox(t, "", "")
			leaves.make(dir)
			before := at(dir)
			launchSettings(t, r, box, stored, newBox)
			if at(dir) != before {
				t.Errorf("the launch laid the seat's settings over the setup's file: %.80q", at(dir))
			}
			if got, left := taken(t, r, box); len(got) != 0 || !left.Empty() {
				t.Errorf("the setup's file as it was hands back %v and leaves out %+v", keysOf(got), left)
			}
			if err := os.Remove(filepath.Join(dir, "settings.json")); err != nil {
				t.Fatal(err)
			}
			put(t, dir, "settings.json", `{"env":{"RUNS":"1"}}`)
			if got, left := taken(t, r, box); len(got) != 0 || !slices.Equal(leftSettings(t, r, left), []string{" delivered"}) {
				t.Errorf("the setup's file, written by the run, hands back %v and leaves out %+v", keysOf(got), left)
			}

			r, box, dir, _ = settingsBox(t, "", "")
			launchSettings(t, r, box, stored, newBox)
			if err := os.Remove(filepath.Join(dir, "settings.json")); err != nil {
				t.Fatal(err)
			}
			leaves.make(dir)
			if got, left := taken(t, r, box); len(got) != 0 || !slices.Equal(leftSettings(t, r, left), []string{" " + string(leaves.why)}) {
				t.Errorf("the run's own such file hands back %v and leaves out %+v, want %s alone", keysOf(got), left, leaves.why)
			}
		})
	}
}
