package executor

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// measuredQwenKeys is testdata/qwen/0.28.4/key/measured.txt: each realpath a
// Qwen Code 0.28.4 session ran in, with its project scope pinned to the
// working directory, and the projects/ directory it made, "none" where the
// session made none.
func measuredQwenKeys(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.28.4", "key", "measured.txt"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		i := strings.LastIndexByte(line, '\t')
		if i < 0 {
			t.Fatalf("measured.txt line %q holds no tab", line)
		}
		out[line[:i]] = line[i+1:]
	}
	if len(out) < 12 {
		t.Fatalf("measured.txt holds %d keys; the fixture reads nothing", len(out))
	}
	return out
}

// qwenMemoryCase is one case of testdata/qwen/0.28.4/memory/measured.txt: the
// system tier it ran under, managed memory on or off, the guard's verdict,
// what else the box held, whether the main request named team memory, and the
// main request's tools.
type qwenMemoryCase struct {
	tier, memory, guard, held, team string
	tools                           []string
}

// qwenRootCase is one root line of testdata/qwen/0.28.4/memory/measured.txt:
// the tier, managed memory, the guard's verdict, what else the box or the
// harness's environment held, the project memory directory the main request's
// prompt named, and whether it read the seat's restored notes.
type qwenRootCase struct {
	tier, memory, guard, held, project, seat string
}

// qwenMemoryFixture is testdata/qwen/0.28.4/memory/measured.txt: each system
// tier its cases ran under, by its memory block with managed memory on, each
// case, and each root case.
type qwenMemoryFixture struct {
	tiers map[string]string
	cases []qwenMemoryCase
	roots []qwenRootCase
}

// measuredQwenMemory reads testdata/qwen/0.28.4/memory/measured.txt.
func measuredQwenMemory(t *testing.T) qwenMemoryFixture {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "qwen", "0.28.4", "memory", "measured.txt"))
	if err != nil {
		t.Fatal(err)
	}
	m := qwenMemoryFixture{tiers: map[string]string{}}
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		f := strings.Split(line, "\t")
		switch {
		case f[0] == "tier" && len(f) == 3:
			m.tiers[f[1]] = f[2]
		case f[0] == "case" && len(f) == 7:
			m.cases = append(m.cases, qwenMemoryCase{tier: f[1], memory: f[2], guard: f[3], held: f[4], team: f[5],
				tools: strings.Fields(f[6])})
		case f[0] == "root" && len(f) == 7:
			m.roots = append(m.roots, qwenRootCase{tier: f[1], memory: f[2], guard: f[3], held: f[4], project: f[5],
				seat: f[6]})
		case f[0] == "tier" || f[0] == "case" || f[0] == "root":
			t.Fatalf("measured.txt line %q has %d fields", line, len(f))
		}
	}
	if len(m.tiers) < 2 || len(m.cases) < 12 || len(m.roots) < 4 {
		t.Fatalf("measured.txt holds %d tiers, %d cases and %d root cases; the fixture reads nothing", len(m.tiers),
			len(m.cases), len(m.roots))
	}
	return m
}

// A QWEN RUN IS OFFERED THE MEMORY TOOLS ITS ROW DECLARES, NONE, AND NO TEAM
// MEMORY, WHATEVER ITS HOME OR WORKSPACE SETTINGS SAY: the run's settings are
// the measured "pinned" tier, under which every case the guard passed, a
// home's and a workspace's settings turning structured recall and team memory
// on among them, offered the main request no memory tool and named no team
// memory, where the same files under the tier without the two pins did both;
// every case the guard refused turned one of them on; and the row pins each
// switch that tier adds, and each memory variable the wrapper unsets.
//
// Mutations, each red: drop enableStructuredRecall or enableTeamMemory from
// qwenSettings; declare a memory tool on Qwen Code's row; drop a pin of either
// from the row.
func TestAQwenRunIsOfferedNoMemoryToolWhateverItsSettingsSay(t *testing.T) {
	t.Parallel()
	m := measuredQwenMemory(t)
	tiers, cases := m.tiers, m.cases
	var measured map[string]any
	if err := json.Unmarshal([]byte(tiers["pinned"]), &measured); err != nil {
		t.Fatalf("the pinned tier does not decode: %v", err)
	}
	want, _ := json.Marshal(measured)
	got, _ := json.Marshal(qwenSettings(sandbox.RunRequest{}, Paths{Home: "/home/crewlet"}, false, true)["memory"])
	if string(got) != string(want) {
		t.Errorf("the run's memory settings are %s, not the tier measured: %s", got, want)
	}
	memoryTools := func(tools []string) []string {
		return slices.DeleteFunc(slices.Clone(tools), func(tool string) bool { return !strings.Contains(tool, "memory") })
	}
	settingsFile := func(held string) string {
		file, _, _ := strings.Cut(held, " memory.")
		return file
	}
	turnedOn, keptOff := map[string]bool{}, map[string]bool{}
	for _, c := range cases {
		if c.tier == "before" && c.team == "team" && len(memoryTools(c.tools)) > 0 {
			turnedOn[settingsFile(c.held)] = true
		}
	}
	row := harnessMemory[QwenCodeName]
	for _, c := range cases {
		if c.tier != "pinned" {
			continue
		}
		offered := memoryTools(c.tools)
		switch c.guard {
		case "passed":
			if !slices.Equal(offered, row.Tools) || c.team != "-" {
				t.Errorf("under the run's settings, with %s, Qwen Code offered the memory tools %v and named team "+
					"memory: %q; its row declares %v", c.held, offered, c.team, row.Tools)
			}
			keptOff[settingsFile(c.held)] = turnedOn[settingsFile(c.held)]
		case "refused":
			if len(offered) == 0 && c.team == "-" {
				t.Errorf("the guard refused a run with %s, which turned no memory on", c.held)
			}
		default:
			t.Errorf("the case with %s under the run's settings says the guard %q", c.held, c.guard)
		}
	}
	for _, file := range []string{"<home>/.qwen/settings.json", "<ws>/.qwen/settings.json"} {
		if !keptOff[file] {
			t.Errorf("the premise: no case shows %s turning structured recall and team memory on, and the run's "+
				"settings keeping both off", file)
		}
	}
	var before map[string]any
	if err := json.Unmarshal([]byte(tiers["before"]), &before); err != nil {
		t.Fatalf("the tier before the pins does not decode: %v", err)
	}
	pins := map[string]memoryPin{}
	for _, p := range row.Pins {
		pins[p.Setting] = p
	}
	for key := range measured {
		if _, had := before[key]; !had {
			if p := pins["memory."+key]; p.Layer != layerSettingsFile || p.Value != "false" || !p.Off {
				t.Errorf("the row pins memory.%s as %+v; the measured tier holds it off at the run's settings", key, p)
			}
		}
	}
	for _, name := range (QwenCode{}).Output(Paths{}).Unset {
		if p := pins[name]; strings.Contains(name, "_MEMORY_") && (p.Layer != layerEnv || p.Value != "" || !p.Off) {
			t.Errorf("the row pins %s as %+v; the wrapper unsets it to keep memory off", name, p)
		}
	}
}

// A QWEN RUN KEEPS ITS PROJECT NOTES WHERE ITS ROW CARRIES THEM: under the
// run's settings, every measured case with managed memory on that the guard
// passed named the row's projects/<key>/memory as the project's and read the
// seat's notes restored there; one that named another directory was refused,
// or held the variable that moved it in the harness's environment, which the
// wrapper unsets; and with managed memory off no case named any.
//
// Mutations, each red: drop QWEN_CODE_MEMORY_LOCAL from Qwen's Unset; move
// the row's project index.
func TestAQwenRunKeepsItsProjectNotesWhereItsRowCarriesThem(t *testing.T) {
	t.Parallel()
	row := harnessMemory[QwenCodeName]
	var dir string
	for file, format := range row.Formats {
		under, ok := strings.CutPrefix(file, qwenMemoryDir+"/")
		if ok && strings.HasPrefix(under, "projects/") && format == executorkeep.QwenMemoryIndex.Name() {
			dir = "<base>/" + strings.ReplaceAll(path.Dir(under), memoryKeyToken, "<key>")
		}
	}
	unset := (QwenCode{}).Output(Paths{}).Unset
	kept, moved := 0, 0
	for _, c := range measuredQwenMemory(t).roots {
		switch {
		case c.tier != "pinned":
			t.Errorf("the root case with %s ran under the tier %q, not the run's", c.held, c.tier)
		case c.memory == "off":
			if c.project != "-" {
				t.Errorf("with managed memory off and %s, the prompt named %s as the project's notes", c.held, c.project)
			}
		case c.project == dir:
			kept++
			if c.seat != "read" {
				t.Errorf("with %s the prompt named the row's %s and did not read the seat's notes there", c.held, dir)
			}
		case c.guard == "passed":
			t.Errorf("the guard passed a run with %s, which kept the project's notes in %s, not the row's %s", c.held,
				c.project, dir)
		default:
			moved++
			name, inEnv := strings.CutSuffix(c.held, "=1 in the harness's environment")
			if c.guard != "refused" && (!inEnv || !slices.Contains(unset, name)) {
				t.Errorf("a run with %s kept the project's notes in %s: the wrapper does not unset it and the "+
					"guard did not refuse it", c.held, c.project)
			}
		}
	}
	if kept == 0 || moved == 0 {
		t.Fatalf("measured.txt holds %d runs keeping the project's notes in the row's %s and %d moving them; the "+
			"fixture reads nothing", kept, dir, moved)
	}
}

// QWEN'S PROJECT KEY IS THE MEASURED ONE, NONE IS GUESSED, AND A BOX IT DOES
// NOT FIT RUNS WITH MEMORY OFF: every directory Qwen 0.28.4 made for a
// measured realpath is the key computed for it, a realpath it made none for
// (its key past 255 bytes, where memory on ends the session) has no key and
// runs with memory off, every class the key covers has a measured example,
// and a path holding a character of no measured class has no key though its
// memory stays on.
//
// Mutation: hyphen a four-byte character once, keep a key past 255 bytes,
// turn memory off at a key of 255, or key a character no measurement covers,
// and a case goes red.
func TestQwensProjectKeyIsTheMeasuredOne(t *testing.T) {
	t.Parallel()
	measured := measuredQwenKeys(t)
	classes := map[string]bool{}
	atMax, past := false, false
	for realpath, dir := range measured {
		got, ok := qwenProjectKey(realpath)
		switch {
		case dir == "none":
			past = true
			if ok || qwenMemoryFits(realpath) {
				t.Errorf("%q has key %q (%v) and memory on (%v), though Qwen made no directory for it",
					realpath, got, ok, qwenMemoryFits(realpath))
			}
		case !ok || got != dir:
			t.Errorf("the key of %q is %q (%v), measured %q", realpath, got, ok, dir)
		case !qwenMemoryFits(realpath):
			t.Errorf("%q runs with memory off, though Qwen made its directory %q", realpath, dir)
		default:
			atMax = atMax || len(dir) == qwenKeyMax
		}
		for _, r := range realpath {
			classes[qwenKeyClass(r)] = true
		}
	}
	if !atMax || !past {
		t.Errorf("measured.txt holds a key of %d bytes: %v, and a realpath keyed past it: %v; the bound is a guess",
			qwenKeyMax, atMax, past)
	}
	for _, c := range qwenKeyClasses {
		if !classes[c] {
			t.Errorf("the key covers class %q, of which measured.txt holds no example", c)
		}
	}
	for _, realpath := range []string{"/tmp/new\nline/workspace", "/tmp/bell\a/workspace", "/tmp/del\x7f",
		"/tmp/euro€/workspace", "/tmp/not-utf8-\xff", "relative/workspace"} {
		if got, ok := qwenProjectKey(realpath); ok {
			t.Errorf("%q has key %q, though no measurement covers it", realpath, got)
		}
		if strings.HasPrefix(realpath, "/") && !qwenMemoryFits(realpath) {
			t.Errorf("%q runs with memory off, though its key fits", realpath)
		}
	}
}

// A QWEN BOX WHOSE KEY WOULD END ITS SESSION RUNS WITH MEMORY OFF AND NAMES
// ITS PROJECT NOTES UNKEYED: its workspace's realpath keys past 255 bytes, so
// its launch turns memory off ([qwenMemoryFits]), the seat's project notes
// are neither restored nor taken and the take names them `unkeyed`, while
// its user notes, which no key names, are restored as any box's.
//
// Mutation: key a path past 255 bytes, or keep memory on there, and the case
// goes red.
func TestAQwenBoxWhoseKeyWouldEndItsSessionLeavesItsProjectNotesUnkeyed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, box, _ := memoryBox(t)
	r, paths := NewQwenCode(), PathsFor(box)
	// Inside the home and named relative to it, as a direct box refuses a
	// workspace that escapes it.
	rel := filepath.Join(strings.Repeat("l", 120), strings.Repeat("m", 120))
	if err := os.MkdirAll(filepath.Join(paths.Home, rel), 0o755); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(paths.Home, sandbox.WorkspaceSubdir)
	if err := os.RemoveAll(ws); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rel, ws); err != nil {
		t.Fatal(err)
	}
	realpath, err := boxWorkspace(ctx, box, paths)
	if err != nil {
		t.Fatal(err)
	}
	if qwenMemoryFits(realpath) {
		t.Fatalf("the workspace %q keys within %d bytes; the case proves nothing", realpath, qwenKeyMax)
	}
	project := qwenMemoryDir + "/projects/" + memoryKeyToken + "/memory/MEMORY.md"
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: project, Content: "- [a](project/a.md) — a\n"},
		{Path: qwenMemoryDir + "/memories/MEMORY.md", Content: "- [b](user/b.md) — b\n"}}}
	req := sandbox.RunRequest{Memory: mem}
	setup, err := r.clearMemory(ctx, box, paths, req, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.restoreMemory(ctx, box, paths, req, setup); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(filepath.Join(paths.QwenMemoryDir(), "projects")); len(entries) != 0 {
		t.Errorf("a box whose key does not fit restored its project notes into %v", entries)
	}
	if got, err := os.ReadFile(filepath.Join(paths.QwenMemoryDir(), "memories", "MEMORY.md")); err != nil ||
		string(got) != "- [b](user/b.md) — b\n" {
		t.Errorf("the box's user notes read %q (%v), want the seat's", got, err)
	}
	take, err := r.TakeMemory(ctx, box, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if left := leftByPath(take); len(take.Changes) != 0 || left[qwenMemoryDir+"/projects/"+memoryKeyToken] != executorkeep.LeftUnkeyed {
		t.Errorf("the take changes %v and leaves out %v: want nothing taken and the project notes named unkeyed",
			keysOf(changesByPath(take)), left)
	}
}

// QWEN CODE'S SKILLS UNDER ITS WORKING DIRECTORY ARE THE SEAT'S, NEVER ONE OF
// THE RUN'S NAMESPACE (#2612): a skill the seat kept comes back where 0.28.4
// lists project skills, `workspace/.qwen/skills/`; one its skill review wrote
// there in the turn is taken as a skill; one whose name, frontmatter or
// directory, is the run's namespace's would hide the run's own skill of that
// name, and is left out as delivered; and the run's own skills, installed in
// its own directory, are never taken.
//
// Mutations, each red: drop the skills scope; drop the row's Reserved; take
// the namespace by directory name alone.
func TestQwensProjectSkillsAreTheSeatsNeverTheRunsNamespace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, box, _ := memoryBox(t)
	r, paths := NewQwenCode(), PathsFor(box)
	kept := qwenSkillsDir + "/kept/SKILL.md"
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: kept, Content: "---\nname: kept\ndescription: the seat's\n---\nKeep it.\n"}}}
	req := sandbox.RunRequest{Memory: mem, MemorySetup: sandbox.MemorySetup{Made: true}}
	setup, err := r.clearMemory(ctx, box, paths, req, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.restoreMemory(ctx, box, paths, req, setup); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(paths.Home, kept)); err != nil || !strings.Contains(string(got), "Keep it.") {
		t.Fatalf("the seat's skill came back as %q (%v)", got, err)
	}
	reviewed := qwenSkillsDir + "/auto-skill-probe-steps/SKILL.md"
	put(t, paths.Home, reviewed, "---\nname: probe-steps\ndescription: how\nsource: auto-skill\n---\nGlob.\n")
	put(t, paths.Home, qwenSkillsDir+"/crewlet-probe/SKILL.md", "no frontmatter\n")
	put(t, paths.Home, qwenSkillsDir+"/probe/SKILL.md", "---\nname: crewlet-probe\ndescription: d\n---\nx\n")
	put(t, paths.QwenSkills(), "crewlet-probe/SKILL.md", "---\nname: crewlet-probe\ndescription: the run's\n---\nx\n")
	take, err := r.TakeMemory(ctx, box, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	changes := changesByPath(take)
	if c, ok := changes[reviewed]; !ok || c.Kind != executorkeep.FileSkill || len(changes) != 1 {
		t.Errorf("the take changes %v, want the review's skill alone, as a skill", keysOf(changes))
	}
	left := leftByPath(take)
	for _, p := range []string{qwenSkillsDir + "/crewlet-probe/SKILL.md", qwenSkillsDir + "/probe/SKILL.md"} {
		if left[p] != executorkeep.LeftDelivered {
			t.Errorf("%s, of the run's namespace, is left out as %q, want delivered (left: %v)", p, left[p], left)
		}
	}
}

// QWEN CODE'S DREAM STATE TRAVELS WITH THE SEAT, ITS LOCKS AND CURSOR NEVER:
// each project's meta.json (its capacity dream's batch too) and
// dream-baseline.json and the home's user-memory-meta.json, so a launch restores
// each where Qwen Code reads it and a take hands back the run's rewrite, against
// its base, unloaded; the extractor's cursor, the dream's manifest, a project's
// consolidation.lock and user-memory-consolidation.lock never leave the box.
//
// Mutations, each red: put meta.json back in the row's Never; drop
// dream-baseline.json's Unloaded, or the user-memory-meta.json scope; list a
// file scope as a directory; mkdir a file scope's path at the restore.
func TestQwensDreamStateTravelsWithTheSeatAndItsLocksNever(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, box, _ := memoryBox(t)
	r, paths := NewQwenCode(), PathsFor(box)
	stored := qwenMemoryDir + "/projects/" + memoryKeyToken + "/"
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: stored + "meta.json", Content: "{\n  \"version\": 1,\n  \"lastDreamAt\": \"2026-12-20T09:00:00.000Z\"\n}\n"},
		{Path: stored + "dream-baseline.json", Content: `{"version":1,"topics":{},"sessions":{}}`},
		{Path: qwenUserMeta, Content: "{\n  \"dirtyMutations\": 2,\n  \"lastDreamAt\": \"2026-12-19T09:00:00.000Z\"\n}\n"},
		{Path: stored + "memory/MEMORY.md", Content: "- [a](project/a.md) — a\n"}}}
	req := sandbox.RunRequest{Memory: mem}
	setup, err := r.clearMemory(ctx, box, paths, req, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.restoreMemory(ctx, box, paths, req, setup); err != nil {
		t.Fatalf("restoreMemory: %v", err)
	}
	realpath, err := boxWorkspace(ctx, box, paths)
	if err != nil {
		t.Fatal(err)
	}
	key, ok := qwenProjectKey(realpath)
	if !ok {
		t.Fatalf("the box's workspace %q has no key", realpath)
	}
	project := filepath.Join(paths.QwenMemoryDir(), "projects", key)
	for at, want := range map[string]string{filepath.Join(project, "meta.json"): mem.Files[0].Content,
		filepath.Join(project, "dream-baseline.json"): mem.Files[1].Content,
		filepath.Join(paths.Home, qwenUserMeta):       mem.Files[2].Content} {
		if got, err := os.ReadFile(at); err != nil || string(got) != want {
			t.Errorf("%s restored as %q (%v), want the seat's %q", at, got, err, want)
		}
	}

	dreamt := "{\n  \"version\": 1,\n  \"lastDreamAt\": \"2026-12-20T09:00:00.000Z\",\n  \"lastCapacityDream\": {\n" +
		"    \"fingerprint\": \"f\",\n    \"pending\": {\n      \"startedAt\": \"2026-12-21T09:00:00.000Z\",\n" +
		"      \"inputHashes\": [\n        \"h\"\n      ]\n    }\n  }\n}\n"
	baseline := `{"version":1,"topics":{"project/a.md":"d"},"sessions":{}}`
	userDreamt := "{\n  \"dirtyMutations\": 0,\n  \"lastDreamAt\": \"2026-12-21T09:00:00.000Z\"\n}\n"
	rel, err := filepath.Rel(paths.Home, project)
	if err != nil {
		t.Fatal(err)
	}
	put(t, paths.Home, rel+"/meta.json", dreamt)
	put(t, paths.Home, rel+"/dream-baseline.json", baseline)
	put(t, paths.Home, rel+"/memory/.dream-operations.json", `{"version":1,"delete":[]}`)
	put(t, paths.Home, qwenUserMeta, userDreamt)
	put(t, paths.Home, rel+"/extract-cursor.json", `{"sessionId":"s","offset":9}`)
	put(t, paths.Home, rel+"/consolidation.lock", "4242\n")
	put(t, paths.Home, qwenMemoryDir+"/user-memory-consolidation.lock", "4242\n")
	take, err := r.TakeMemory(ctx, box, nil, nil)
	if err != nil {
		t.Fatalf("TakeMemory: %v", err)
	}
	changes := changesByPath(take)
	meta, whole := executorkeep.QwenMemoryMeta.Name(), executorkeep.WholeFile.Name()
	for p, want := range map[string][2]string{stored + "meta.json": {dreamt, meta},
		stored + "dream-baseline.json": {baseline, whole}, qwenUserMeta: {userDreamt, meta}} {
		c, ok := changes[p]
		switch {
		case !ok || c.Captured == nil || *c.Captured != want[0]:
			t.Errorf("the take hands back %s as %+v, want the run's %q", p, c, want[0])
		case c.Base == nil || c.Base.Unsplit || !c.Unloaded || c.Format != want[1]:
			t.Errorf("%s comes back with base %v, unloaded %v, format %q: want its keyed base, unloaded, %s",
				p, c.Base, c.Unloaded, c.Format, want[1])
		}
	}
	if len(changes) != 3 {
		t.Errorf("the take changes %v, want the dreams' three state files alone", keysOf(changes))
	}
	for _, f := range take.LeftOut.Files {
		if strings.Contains(f.Path, "lock") || strings.Contains(f.Path, "cursor") || strings.Contains(f.Path, "operations") {
			t.Errorf("the take names %s (%s): a lock, the cursor or a dream's manifest is never the seat's", f.Path, f.Why)
		}
	}
}
