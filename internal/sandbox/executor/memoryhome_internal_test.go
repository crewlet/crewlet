package executor

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// inBox is text, as a seat keeps it, in the box of p.
func inBox(p Paths, text string) string {
	return strings.ReplaceAll(text, executorkeep.BoxHome, p.Home)
}

// A SEAT'S FILES NAME THE HOME OF THE BOX THEY ARE IN, whichever harness keeps them and wherever below the
// home it does: a launch gives each its own box's, one the run left alone is no change of its, and what
// the run wrote is kept naming no box's.
//
// Mutations, each red: give a box what is kept as it stands; keep what the box holds as it stands; judge
// by that whether the run changed it.
func TestASeatsFilesNameTheHomeOfTheBoxTheyAreIn(t *testing.T) {
	t.Parallel()
	places := 0
	for _, h := range Registered() {
		row, on := memoryOf(h.Name())
		if !on {
			continue
		}
		mem := &sandbox.HarnessMemory{}
		for _, s := range row.Scopes {
			f := sandbox.HarnessMemoryFile{Path: s.stored() + "/mapped.md", Content: "read ${BOX_HOME}/notes/a.md\n"}
			switch {
			case row.Formats[s.stored()] == executorkeep.ClaudeServers.Name(): // laid as its format lays it
				f = sandbox.HarnessMemoryFile{Path: s.stored(), Content: laidOut(t, `{"mcpServers":{"mapped":{"command":"${BOX_HOME}/notes/a.md"}}}`)}
			case row.Formats[s.stored()] == executorkeep.OpenCodeSettings.Name():
				f = sandbox.HarnessMemoryFile{Path: s.stored(), Content: laidOut(t, `{"shell":"${BOX_HOME}/notes/a.md"}`)}
			case s.File: // its harness's own state
				f = sandbox.HarnessMemoryFile{Path: s.stored(), Content: `{"read":"${BOX_HOME}/notes/a.md"}`}
			case s.Kind == executorkeep.FileSkill:
				f = sandbox.HarnessMemoryFile{Path: s.stored() + "/mapped/SKILL.md",
					Content: "---\nname: mapped\ndescription: d\n---\n\nread ${BOX_HOME}/notes/a.md\n"}
			}
			mem.Files = append(mem.Files, f)
		}
		places += len(mem.Files)
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			_, box, _ := memoryBox(t)
			r, paths := &Runner{harness: h}, PathsFor(box)
			setQwenRelease(t, paths, "0.30.9")
			launchMemory(t, r, box, mem, newBox.MemorySetup)
			rec := readLaunchRecord(t, box)
			at, _ := row.recordedPlaces(rec.Places, rec.Left)
			if got, left := taken(t, r, box); len(got) != 0 || !left.Empty() {
				t.Errorf("a run that left its files alone hands back %v and leaves out %+v", keysOf(got), left)
			}
			for _, f := range mem.Files {
				rel, placed := row.toBox(f.Path, at)
				if !placed {
					t.Fatalf("the launch placed %s nowhere", f.Path)
				}
				got := readBoxFile(row.Root(paths), rel)
				if s, _ := row.scopeOf(paths, f.Path); s.Part != nil {
					got, _ = s.Part.Of(paths, got)
				}
				if got != inBox(paths, f.Content) {
					t.Errorf("the box's %s holds\n%s\nof\n%s", rel, got, f.Content)
				}
				put(t, row.Root(paths), rel, strings.ReplaceAll(inBox(paths, f.Content), "a.md", "b.md"))
			}
			got, left := taken(t, r, box)
			if !left.Empty() {
				t.Errorf("left out are %+v", left)
			}
			for _, f := range mem.Files {
				if c := got[f.Path]; c.Captured == nil || *c.Captured != strings.ReplaceAll(f.Content, "a.md", "b.md") {
					t.Errorf("of %s, which names the home, the take hands back %+v", f.Path, c)
				}
			}
		})
	}
	if places < 15 {
		t.Errorf("%d places of memory were held to it: this holds nothing of a harness's others", places)
	}
}

// WHAT A RUN WROTE OF ITS HOME HOLDS IN THE SEAT'S NEXT BOX: a hook it set by its script's path, as a
// program writes one, runs there, from a file that reads another by its path. The harness that is asked
// about a setting is asked by its own box's paths.
//
// Mutations, each red: keep a setting, or lay one, naming the home as it stands; ask the harness of the
// kept text; split the box's settings before they are kept.
func TestAHookARunSetByItsPathRunsInTheSeatsNextBox(t *testing.T) {
	t.Parallel()
	r, box, dir, asked := settingsBox(t, "", "")
	launchSettings(t, r, box, "", newBox)
	put(t, dir, "hooks/words", "from the script\n")
	put(t, dir, "hooks/say.sh", "cat "+dir+"/hooks/words\n")
	hook := func(dir string) string {
		return laidOut(t, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"sh `+dir+`/hooks/say.sh"}]}]}}`)
	}
	put(t, dir, "settings.json", hook(dir))
	got, left := taken(t, r, box)
	stored := keptAfter(t, r, "", got)
	if !left.Empty() || stored != hook("${BOX_HOME}/.claude") {
		t.Fatalf("the set keeps\n%s\nand %+v is left out", stored, left)
	}
	if about := readBoxFile(asked, "about"); about != hook(dir) {
		t.Errorf("Claude Code was asked about\n%s\nwant the settings by its own box's path", about)
	}
	mem := folderOf(map[string]string{"settings.json": stored})
	for _, rel := range []string{"hooks/words", "hooks/say.sh"} {
		c := got[inFolder(rel)]
		if c.Captured == nil {
			t.Fatalf("the run's %s was not kept", rel)
		}
		mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: c.Path, Content: *c.Captured, Executable: c.Executable})
	}

	r, box, dir, _ = settingsBox(t, "", "")
	launchMemory(t, r, box, mem, newBox.MemorySetup)
	var laid struct {
		Hooks map[string][]struct{ Hooks []struct{ Command string } }
	}
	if err := json.Unmarshal([]byte(readBoxFile(dir, "settings.json")), &laid); err != nil || len(laid.Hooks["Stop"]) != 1 {
		t.Fatalf("the next box's settings are %+v (%v)", laid, err)
	}
	command := laid.Hooks["Stop"][0].Hooks[0].Command
	if out, err := exec.Command("sh", "-c", command).CombinedOutput(); err != nil || string(out) != "from the script\n" {
		t.Errorf("there `%s` says %q (%v)", command, out, err)
	}
	if got, left := taken(t, r, box); len(got) != 0 || !left.Empty() {
		t.Errorf("a run there that left them alone hands back %v and leaves out %+v", keysOf(got), left)
	}
}

// WHAT THE BOX'S SETUP LEFT IS THE SETUP'S THOUGH IT NAMES THE HOME: the file stands as it was, also in the
// next job's box, and a setting that is the seat's too stands once.
//
// Mutations, each red: record the setup's file as the seat would keep it; part the setup's settings as the
// box holds them; look for the seat's among those.
func TestASetupsFilesThatNameTheHomeStayTheSetups(t *testing.T) {
	t.Parallel()
	const seats = `"hooks":{"Stop":[{"hooks":[{"type":"command","command":"${BOX_HOME}/bin/both"}]}]}`
	r, box, dir := folderBox(t)
	paths := PathsFor(box)
	settings := inBox(paths, laidOut(t, `{"env":{"TOOLS":"${BOX_HOME}/tools"},`+seats+`}`))
	guide := inBox(paths, "read ${BOX_HOME}/guide.md\n")
	put(t, dir, "settings.json", settings)
	put(t, dir, "CLAUDE.md", guide)
	stored := laidOut(t, "{"+seats+"}")
	from := newBox
	for _, job := range []string{"the box's first", "its next"} {
		digest := launchSettings(t, r, box, stored, from)
		if got := readBoxFile(dir, "settings.json"); got != settings {
			t.Errorf("%s job has the settings\n%s\nwant the setup's, the hook of both once", job, got)
		}
		if got := readBoxFile(dir, "CLAUDE.md"); got != guide {
			t.Errorf("%s job has the setup's CLAUDE.md as %q", job, got)
		}
		if got, left := taken(t, r, box); len(got) != 0 || !left.Empty() {
			t.Errorf("%s job, which left them alone, hands back %v and leaves out %+v", job, keysOf(got), left)
		}
		from = sandbox.RunRequest{MemorySetup: sandbox.MemorySetup{From: digest}}
	}
	put(t, dir, "CLAUDE.md", guide+"and more\n")
	if got, left := taken(t, r, box); len(got) != 0 || len(left.Files) != 1 || left.Files[0].Why != executorkeep.LeftDelivered {
		t.Errorf("of a change to the setup's file the take hands back %v and leaves out %+v", keysOf(got), left)
	}
}

// A SEAT'S SKILL THE SETUP'S OF ITS NAME STANDS OVER IS NAMED ONLY ONCE THE RUN CHANGED IT, though it names
// the home: named at every take, it would hold back all the seat's runs remove.
//
// Mutation: judge it by the text as it is kept.
func TestAHiddenSkillThatNamesTheHomeIsNamedOnceItChanged(t *testing.T) {
	t.Parallel()
	_, box, _ := memoryBox(t)
	r, paths := NewAntigravityCLI(), PathsFor(box)
	const hidden = "skills/a-release/SKILL.md"
	put(t, paths.AgyCustomizations(), "skills/release/SKILL.md", "---\nname: release\ndescription: the setup's\n---\nTag it.\n")
	seats := "---\nname: release\ndescription: the seat's\n---\nRun ${BOX_HOME}/ship.\n"
	launchMemory(t, r, box, memoryOfFiles(sandbox.HarnessMemoryFile{Path: hidden, Content: seats}), newBox.MemorySetup)
	if got := readBoxFile(paths.AgyCustomizations(), hidden); got != inBox(paths, seats) {
		t.Fatalf("the premise: the launch lays the seat's, it reads %q", got)
	}
	if got, left := taken(t, r, box); len(got) != 0 || !left.Empty() {
		t.Errorf("left alone, it is taken as %v and left out as %+v", keysOf(got), left)
	}
	put(t, paths.AgyCustomizations(), hidden, inBox(paths, seats)+"And tell.\n")
	if got, left := taken(t, r, box); len(got) != 0 || len(left.Files) != 1 || left.Files[0].Why != executorkeep.LeftDelivered {
		t.Errorf("changed, it is taken as %v and left out as %+v, want it named the launch's", keysOf(got), left)
	}
}

// A HOME REACHED THROUGH A LINK IS NAMED EITHER WAY, by the path the engine made it under and by the one a
// harness reads its own directory as; both are the home, and the seat keeps one name for it.
//
// Mutation: leave the path its links resolve to as it stands.
func TestAHomeReachedThroughALinkIsKeptUnderOneName(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "link")
	link(t, t.TempDir(), state)
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: state})
	if err != nil {
		t.Fatal(err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { box.Close(t.Context()) })
	r, paths := NewClaudeCode(), PathsFor(box)
	resolved, err := filepath.EvalSymlinks(paths.Home)
	if err != nil || resolved == paths.Home {
		t.Fatalf("the premise: the box's home %s resolves to %s (%v)", paths.Home, resolved, err)
	}
	launchMemory(t, r, box, &sandbox.HarnessMemory{}, newBox.MemorySetup)
	put(t, paths.ClaudeConfigDir(), "CLAUDE.md", "read "+paths.Home+"/a.md, then "+resolved+"/b.md\n")
	got, left := taken(t, r, box)
	if c := got[inFolder("CLAUDE.md")]; c.Captured == nil || *c.Captured != "read ${BOX_HOME}/a.md, then ${BOX_HOME}/b.md\n" {
		t.Errorf("the set keeps %+v and leaves out %+v", c, left)
	}
}

// AN INDEX IS CUT BY WHAT ITS HARNESS READS, the home's own path in each line, however short the set names
// it; and one cut so that the run left alone is no change.
//
// Mutations, each red: cut what is kept; hold the halves to what is kept.
func TestAnIndexIsCutAsTheBoxHoldsIt(t *testing.T) {
	t.Parallel()
	r, box, dir := memoryBox(t)
	paths := PathsFor(box)
	var index strings.Builder
	for i := range executorkeep.ClaudeIndexLines - 10 {
		fmt.Fprintf(&index, "- [Note %d](n%d.md) — ${BOX_HOME}/%s\n", i, i,
			strings.Repeat("y", executorkeep.ClaudeIndexChars/executorkeep.ClaudeIndexLines-60))
	}
	stored := index.String()
	if first, more := executorkeep.CutClaudeIndex(stored); more != "" || first != stored {
		t.Fatalf("the premise: an index of %d characters is not cut", len(stored))
	}
	if _, more := executorkeep.CutClaudeIndex(inBox(paths, stored)); more == "" {
		t.Fatalf("the premise: with the home's %d characters it is", len(paths.Home))
	}
	seats := memoryOfFiles(sandbox.HarnessMemoryFile{Path: cm + claudeMemoryIndex, Content: stored})
	launchMemory(t, r, box, seats, newBox.MemorySetup)
	got := readBoxFile(dir, claudeMemoryIndex)
	if n := utf8.RuneCountInString(got); n > executorkeep.ClaudeIndexChars || !strings.Contains(got, paths.Home) {
		t.Errorf("the box's index is %d characters, past the %d its harness is given", n, executorkeep.ClaudeIndexChars)
	}
	if got := readBoxFile(dir, executorkeep.ClaudeIndexMore); got == "" {
		t.Error("the box holds no other half of it")
	}
	if got, left := taken(t, r, box); len(got) != 0 || !left.Empty() {
		t.Errorf("a run that left it alone hands back %v and leaves out %+v", keysOf(got), left)
	}
	put(t, dir, claudeMemoryIndex, "- [New](new.md) — "+paths.Home+"/new\n"+got)
	changes, _ := taken(t, r, box)
	if c := changes[cm+claudeMemoryIndex]; c.Captured == nil || strings.Contains(*c.Captured, paths.Home) ||
		!strings.Contains(*c.Captured, "- [New](new.md) — ${BOX_HOME}/new\n") {
		t.Errorf("with a line more the take hands back %+v", c)
	}
}

// A SAVE KEEPS WHAT A TAKE DOES of a note that names the home, and a text the run is given to merge into it
// names the run's own box.
//
// Mutations, each red: save it as it was sent; give the run the text as it is kept.
func TestASavedNoteNamesNoBoxsHome(t *testing.T) {
	t.Parallel()
	r, box, dir, _ := restoredBox(t, map[string]string{"a.md": "at ${BOX_HOME}/a\n"})
	paths := PathsFor(box)
	content := inBox(paths, "at ${BOX_HOME}/b\n")
	put(t, dir, "a.md", content)
	got, _ := taken(t, r, box)
	sent := []sandbox.MemorySent{{Path: cm + "a.md", Content: content}}
	saved, err := r.SaveMemory(t.Context(), box, nil, sandbox.MemorySave{Files: sent})
	if err != nil || len(saved.Changes) != 1 {
		t.Fatalf("the save read %+v (%v)", saved.Changes, err)
	}
	c, take := saved.Changes[0], got[cm+"a.md"]
	if *c.Captured != "at ${BOX_HOME}/b\n" || take.Captured == nil || *take.Captured != *c.Captured || take.Digest != c.Digest ||
		take.Base.Digest != c.Base.Digest {
		t.Errorf("the save keeps %+v where the take keeps %+v", c, take)
	}
	open := sandbox.MemoryOpenText{MemoryText: sandbox.MemoryText{Path: cm + "b.md", Digest: "d"}, Content: "at ${BOX_HOME}/c\n"}
	req := sandbox.RunRequest{MemorySaves: "https://engine.example.com/memory",
		Memory: &sandbox.HarnessMemory{Open: []sandbox.MemoryOpenText{open}}}
	if err := writeClaudeMemorySaves(t.Context(), box, req, Session{ID: "s"}, paths); err != nil {
		t.Fatal(err)
	}
	if got := readBoxFile(paths.memoryMerge(), "1-"+path.Base(open.Path)); got != inBox(paths, open.Content) {
		t.Errorf("the run is given %q to merge", got)
	}
}

// A SECRET THAT IS A PATH BELOW THE HOME IS KEPT IN NO SETTING, though a kept setting names the home by
// another word than the box and the engine's own value do.
//
// Mutation: look for the engine's values as they were handed alone.
func TestASecretBelowTheHomeIsKeptInNoSetting(t *testing.T) {
	t.Parallel()
	r, box, dir, _ := settingsBox(t, "", "")
	secret := PathsFor(box).Home + "/keys/5f0c9d1e7a"
	launchSettings(t, r, box, "", newBox)
	put(t, dir, "settings.json", `{"env":{"KEY":"`+secret+`"},"outputStyle":"short"}`)
	got, left := taken(t, r, box, secret)
	if now := keptAfter(t, r, "", got); now != laidOut(t, `{"outputStyle":"short"}`) {
		t.Errorf("the set keeps\n%s", now)
	}
	if said := leftSettings(t, r, left); !slices.Equal(said, []string{"env.KEY holds_secret"}) {
		t.Errorf("left out are %q", said)
	}
}
