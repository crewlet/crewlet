package executor

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// restoredBox is [memoryBox] with files, by name, restored as the seat's notes.
func restoredBox(t *testing.T, files map[string]string) (*Runner, sandbox.Sandbox, string, string) {
	t.Helper()
	r, box, dir := memoryBox(t)
	mem := &sandbox.HarnessMemory{}
	for name, content := range files {
		mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: cm + name, Content: content})
	}
	req := sandbox.RunRequest{Memory: mem}
	cleared, err := r.clearMemory(t.Context(), box, PathsFor(box), req, "")
	if err != nil {
		t.Fatal(err)
	}
	digest, err := r.restoreMemory(t.Context(), box, PathsFor(box), req, cleared)
	if err != nil {
		t.Fatal(err)
	}
	return r, box, dir, digest
}

// A SAVE IS READ AS A TAKE OF THE SAME FILES IS: scrubbed of what the job was handed and
// of a password written in it, a script that only names where its password is whole, each
// against what the launch restored, and a file outside the directory saved, or that no set
// may hold, passed over.
//
// Mutations, each red: skip the scrub; redact a file as what people are shown is; judge it
// without its name; hand back no base; take a file of another directory.
func TestASaveIsReadAsATakeIs(t *testing.T) {
	t.Parallel()
	r, box, dir, digest := restoredBox(t, map[string]string{"build.md": "make build\n", "gone.md": "old\n"})
	const secret = "sk-test-handed-to-the-job-0123456789"
	text := "make build\nmake test, token " + secret + "\nPASSWORD=hunter2 PGPASSWORD=$DB_PASSWORD ./run\n"
	const script = "password = chosen\nlogin(password)\n"
	got, err := r.SaveMemory(t.Context(), box, []string{secret}, sandbox.MemorySave{Files: []sandbox.MemorySent{
		{Path: cm + "gone.md", Removed: true}, {Path: cm + "build.md", Content: text}, {Path: cm + "new.md", Content: "new"},
		{Path: cm + "login.py", Content: script}, {Path: ".claude/settings.json", Content: "{}"}, {Path: cm + "../../settings.json", Content: "{}"},
		{Path: claudeUserAgentStored + "/x/a.md", Content: "a"}, {Path: cm + "new.md.tmp.41.0a1b2c3d", Content: "ne"}, {Path: cm + "binary.md", Content: "\xff"}}})
	if err != nil || got.Launch != digest {
		t.Fatalf("SaveMemory = launch %q, %v, want %q", got.Launch, err, digest)
	}
	put(t, dir, "build.md", text)
	put(t, dir, "new.md", "new")
	put(t, dir, "login.py", script)
	if err := os.Remove(filepath.Join(dir, "gone.md")); err != nil {
		t.Fatal(err)
	}
	take, err := r.TakeMemory(t.Context(), box, []string{secret}, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	asJSON := func(files []executorkeep.FileChange) string {
		slices.SortFunc(files, func(a, b executorkeep.FileChange) int { return strings.Compare(a.Path, b.Path) })
		raw, _ := json.Marshal(files)
		return string(raw)
	}
	saved, taken := asJSON(got.Changes), asJSON(take.Changes)
	if saved != taken || strings.Contains(saved, secret) {
		t.Errorf("a save read\n%s\nwhere a take reads\n%s", saved, taken)
	}
	want := strings.NewReplacer(secret, scrubMarker, "hunter2", redact.Marker+"password]").Replace(text)
	for _, c := range got.Changes {
		if c.Path == cm+"build.md" && *c.Captured != want || c.Path == cm+"login.py" && *c.Captured != script {
			t.Errorf("%s is kept as\n%s", c.Path, *c.Captured)
		}
	}
}

// OVER A `~/.claude` LINKED OUT OF THE BOX a run saves the notes its launch moved into
// the box's home: that directory is the one its script is told of, and a save of it is
// read as any other.
//
// Mutation, red: name the directory below the link to the script.
func TestARunOverALinkedDirectorySavesTheNotesOfItsBox(t *testing.T) {
	t.Parallel()
	r, box, _ := memoryBox(t)
	paths, theirs := PathsFor(box), t.TempDir()
	put(t, theirs, "projects/"+claudeProjectDir+"/memory/own.md", theOwnText)
	if err := os.RemoveAll(paths.ClaudeConfigDir()); err != nil {
		t.Fatal(err)
	}
	link(t, theirs, paths.ClaudeConfigDir())
	before := treeOf(t, theirs)
	launchClaudeMemory(t, r, box, memoryOfFiles(sandbox.HarnessMemoryFile{Path: cm + "a.md", Content: "one\n"}))
	if said, _, _ := strings.Cut(readBoxFile(paths.WorkDir(), path.Base(paths.memoryAnnounced())), "\n"); said != paths.Home+"/"+claudeMovedMemory {
		t.Errorf("the script is told of the notes in %q, want the box's own directory", said)
	}
	got, err := r.SaveMemory(t.Context(), box, nil, sandbox.MemorySave{Files: []sandbox.MemorySent{{Path: cm + "a.md", Content: "two\n"}}})
	if err != nil || len(got.Changes) != 1 || got.Changes[0].Path != cm+"a.md" || got.Changes[0].Base == nil {
		t.Errorf("the save read %+v (%v), want the note against what the launch restored", got.Changes, err)
	}
	if !maps.Equal(treeOf(t, theirs), before) {
		t.Error("the linked directory changed")
	}
}

// A TAKE OF A JOB THAT SAVED IS OF WHAT CHANGED SINCE: a file as it was saved is no
// change, one saved as removed is new when it is back, and one never saved is judged
// against what the launch restored.
//
// Mutation: judge every file against what the launch restored.
func TestATakeIsOfWhatChangedSinceTheLastSave(t *testing.T) {
	t.Parallel()
	r, box, dir, _ := restoredBox(t, map[string]string{"a.md": "one\n", "b.md": "one\n", "c.md": "one\n"})
	put(t, dir, "a.md", "two\n")
	put(t, dir, "b.md", "back\n")
	put(t, dir, "c.md", "changed\n")
	take, err := r.TakeSavedMemory(t.Context(), box, nil, nil, true, map[string]*executorkeep.FileBase{
		cm + "a.md": {Digest: executorkeep.FileDigest("two\n")}, cm + "b.md": nil})
	if err != nil {
		t.Fatal(err)
	}
	got := changesByPath(take)
	if _, again := got[cm+"a.md"]; again || len(got) != 2 {
		t.Errorf("the take handed back %+v, want what changed since the save alone", got)
	}
	if b := got[cm+"b.md"]; b.Base != nil {
		t.Errorf("a file saved as removed came back against %+v", b.Base)
	}
	if c := got[cm+"c.md"]; c.Base == nil || c.Base.Digest != executorkeep.FileDigest("one\n") {
		t.Errorf("a file never saved came back against %+v", c.Base)
	}
}

// ONLY A RUN WHOSE LAUNCH GAVE IT A ROUTE AND ITS NOTES SAVES, and only where its box
// runs the hook: anywhere else it starts as it did, and its end keeps every note.
//
// Mutations, each red: start the plugin where the helper could not look; where hooks
// are off; on an older release; where the notes lie outside the box's home; where the
// launch left the directory its harness reads alone.
func TestARunSavesItsNotesOnlyWhereItsBoxCan(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		version string
		edit    func(t *testing.T, p Paths, req *sandbox.RunRequest)
		starts  bool
	}{
		"it can":           {starts: true},
		"an older release": {version: "2.1.309 (Claude Code)"},
		"no route":         {edit: func(_ *testing.T, _ Paths, req *sandbox.RunRequest) { req.MemorySaves = "" }},
		"no memory":        {edit: func(_ *testing.T, _ Paths, req *sandbox.RunRequest) { req.Memory = nil }},
		"hooks are off":    {edit: func(t *testing.T, p Paths, _ *sandbox.RunRequest) { put(t, "/", p.ClaudeHooksOffBy(), "settings") }},
		"no helper":        {edit: func(t *testing.T, p Paths, _ *sandbox.RunRequest) { remove(t, p.ClaudeNoteHelper()) }},
		"no directory of the seat's": {edit: func(t *testing.T, p Paths, _ *sandbox.RunRequest) {
			remove(t, p.memorySavesDir())
			put(t, "/", p.memoryAnnounced(), p.Home+"/notes\n")
		}},
		"notes outside the home": {edit: func(t *testing.T, p Paths, _ *sandbox.RunRequest) {
			link(t, t.TempDir(), p.Home+"/theirs")
			put(t, "/", p.memorySavesDir(), p.Home+"/theirs/memory\n")
		}},
		"notes behind a link in the home": {starts: true, edit: func(t *testing.T, p Paths, _ *sandbox.RunRequest) {
			put(t, p.Home, "dot/a.md", "a")
			link(t, p.Home+"/dot", p.Home+"/linked")
			put(t, "/", p.memorySavesDir(), p.Home+"/linked/memory\n")
		}},
		"it could not look": {edit: func(t *testing.T, p Paths, _ *sandbox.RunRequest) { helperStub(t, p, "exit 1") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := Paths{Home: t.TempDir()}
			put(t, "/", p.memorySavesDir(), p.Home+"/notes\n")
			helperStub(t, p, "exit 0")
			req := sandbox.RunRequest{Brief: "x", MemorySaves: "https://engine.example.com/memory",
				Memory: &sandbox.HarnessMemory{}}
			if tc.edit != nil {
				tc.edit(t, p, &req)
			}
			version := tc.version
			if version == "" {
				version = "2.1.330 (Claude Code)"
			}
			bin := t.TempDir()
			put(t, bin, "claude", "#!/bin/sh\n[ \"$1\" != --version ] || { echo '"+version+"'; exit 0; }\nprintf '%s\\n' \"$@\" > '"+
				bin+"/argv'\n")
			if err := os.Chmod(filepath.Join(bin, "claude"), 0o700); err != nil { //nolint:gosec // the stand-in runs
				t.Fatal(err)
			}
			cmd := exec.Command("sh", scriptFile(t, claudeScript(req, Session{ID: "s"}, p, "", sandbox.JobStopGrace))) //nolint:gosec // the script under test
			cmd.Env, cmd.Stdin = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + p.Home}, strings.NewReader("x")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("the script: %v\n%s", err, out)
			}
			argv, err := os.ReadFile(filepath.Join(bin, "argv")) //nolint:gosec // the case's own dir
			if err != nil {
				t.Fatal(err)
			}
			if starts := strings.Contains(string(argv), p.claudeMemoryPlugin()); starts != tc.starts {
				t.Errorf("the plugin started: %t, want %t", starts, tc.starts)
			}
		})
	}
}

func remove(t *testing.T, p string) {
	t.Helper()
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
}

// helperStub is a note helper that does does for the memory adapter and nothing else.
func helperStub(t *testing.T, p Paths, does string) {
	t.Helper()
	put(t, "/", p.ClaudeNoteHelper(), "#!/bin/sh\n[ \"$2\" != claude-memory ] || "+does+"\nexit 0\n")
	if err := os.Chmod(p.ClaudeNoteHelper(), 0o700); err != nil { //nolint:gosec // the stand-in runs
		t.Fatal(err)
	}
}

// THE HELPER A LAUNCH WRITES SAVES A RUN'S NOTES AND HANDS IT WHAT TO MERGE, and the
// take reads back what the agent did: an earlier run's text whose file it removed is
// past, one it left was shown, and another run's text it merged after its last save is
// handed with the take.
//
// Mutations, each red: write the texts by the path the set names; read a text whose
// file is still there as merged; pass over one the agent was never told of; read a
// deleted note the agent left alone as written again; read a note a person deleted as
// written by an agent that knows, though it wrote it before it was told; read a merge
// directory that is gone as every text merged; an index the job lacked nothing of as
// unmerged; say nothing of a text merged while a note waited.
func TestTheTakeReadsBackWhatTheAgentMerged(t *testing.T) {
	t.Parallel()
	r, box, dir, _ := restoredBox(t, map[string]string{"deploy.md": "as restored\n"})
	p := PathsFor(box)
	var saves []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		saves = append(saves, string(raw))
		_, _ = io.WriteString(w, `{"standing":[{"path":"deploy.md","wrote":"mine","stored":"abcdef0123","content":"theirs"},
			{"path":"alone.md","wrote":"`+executorkeep.FileDigest("alone\n")+`"},
			{"path":"again.md","wrote":"`+executorkeep.FileDigest("at first\n")+`"},
			{"path":"person.md","wrote":"mine","deleted":7},{"path":"unread.md","wrote":"mine","deleted":8}]}`)
	}))
	t.Cleanup(server.Close)
	open := func(name, digest string) sandbox.MemoryOpenText {
		return sandbox.MemoryOpenText{MemoryText: sandbox.MemoryText{Path: name, Digest: digest}, Content: "text " + digest}
	}
	req := sandbox.RunRequest{MemorySaves: server.URL, Memory: &sandbox.HarnessMemory{Open: []sandbox.MemoryOpenText{
		open(cm+"a.md", "d1"), open(cm+"a.md", "d2"), open(".claude/skills/x/SKILL.md", "d3")}}}
	if err := writeNoteHelper(t.Context(), box, p.ClaudeNoteHelper()); err != nil {
		t.Fatal(err)
	}
	if err := writeClaudeMemorySaves(t.Context(), box, req, Session{ID: "s"}, p); err != nil {
		t.Fatal(err)
	}
	// said is all the helper says on its error stream, its line that marks the
	// hook's answer as the run's own where it tells the agent something.
	fire := func(stdin, what, said string) string {
		t.Helper()
		cmd := exec.Command("sh", "-c", "chmod 700 "+p.ClaudeNoteHelper()+" && "+claudeMemoryHelper(p)+" "+what) //nolint:gosec // the hook's own command
		var errs strings.Builder
		cmd.Stdin, cmd.Stderr = strings.NewReader(stdin), &errs
		out, err := cmd.Output()
		if err != nil || errs.String() != said {
			t.Fatalf("the helper: %v, saying %q, want %q", err, errs.String(), said)
		}
		return string(out)
	}
	fire("", "-left", "")
	put(t, dir, "deploy.md", "ours, longer\n")
	put(t, dir, "alone.md", "alone\n")
	put(t, dir, "again.md", "at first\n")
	put(t, dir, "person.md", "at first\n")
	put(t, dir, "unread.md", "at first\n")
	told := fire(`{}`, "-event "+claudeEventFinish, "notehelper: the agent was told of its notes\n")
	if len(saves) != 1 || !strings.Contains(saves[0], "ours, longer") {
		t.Fatalf("the notes were saved as %q", saves)
	}
	for _, want := range []string{"text d1", "text d2", "theirs"} {
		if !strings.Contains(told, want) {
			t.Errorf("the agent was not handed %q: %s", want, told)
		}
	}
	if strings.Contains(told, "text d3") {
		t.Error("the agent was handed a text of a file no save covers")
	}
	// ONE THE AGENT WAS NEVER TOLD OF, its file lost, is no merge; an index whose lines
	// the job's own all had is one, and has no file.
	raw, err := box.ReadFile(t.Context(), p.memorySavesState())
	if err != nil {
		t.Fatal(err)
	}
	untold := strings.Replace(string(raw), `"texts":[`, `"texts":[{"path":"a.md","digest":"d4","file":"9-a.md","kept":true},
		{"path":"MEMORY.md","digest":"d5","wrote":"w5","told":true,"merged":true},`, 1)
	untold = strings.Replace(untold, `{`, `{"over":[{"path":"waited.md","digest":"d6","said":true}],`, 1)
	if err = box.WriteFile(t.Context(), p.memorySavesState(), []byte(untold)); err != nil || untold == string(raw) {
		t.Fatalf("add a text to the state %s: %v", raw, err)
	}
	remove(t, path.Join(p.memoryMerge(), "1-a.md"))
	remove(t, path.Join(p.memoryMerge(), "deploy.abcdef01.md"))
	put(t, dir, "again.md", "again, somebody asked\n")
	put(t, dir, "person.md", "again, somebody asked\n")
	fire(`{}`, "-event "+claudeEventToolBatch, "") // within the pause: it saves nothing, and sees the note written
	put(t, dir, "unread.md", "written since, unseen\n")
	if len(saves) != 1 {
		t.Fatalf("the notes were saved %d times", len(saves))
	}
	take, err := r.TakeSavedMemory(t.Context(), box, nil, nil, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(take.Past, []sandbox.MemoryText{{Path: cm + "waited.md", Digest: "d6"}, {Path: cm + "MEMORY.md", Digest: "w5"},
		{Path: cm + "a.md", Digest: "d1"}, {Path: cm + "deploy.md", Digest: "mine"},
		{Path: cm + "again.md", Digest: executorkeep.FileDigest("at first\n")}}) ||
		!slices.Equal(take.Shown, []sandbox.MemoryText{{Path: cm + "a.md", Digest: "d2"}}) ||
		!maps.Equal(take.Handed, map[string]sandbox.MemoryHanded{cm + "deploy.md": {Digest: "abcdef0123", Merged: true},
			cm + "MEMORY.md": {Digest: "d5", Merged: true}, cm + "again.md": {Merged: true}, cm + "person.md": {Merged: true}}) ||
		!maps.Equal(take.Deleted, map[string]int64{cm + "person.md": 7}) {
		t.Errorf("the take says past %+v, shown %+v, handed %+v, deleted %+v", take.Past, take.Shown, take.Handed,
			take.Deleted)
	}
	if err = os.RemoveAll(p.memoryMerge()); err != nil {
		t.Fatal(err)
	}
	if take, err = r.TakeSavedMemory(t.Context(), box, nil, nil, true, nil); err != nil || len(take.Past) != 3 ||
		len(take.Handed) != 3 || len(take.Shown) != 2 {
		t.Errorf("with its texts' directory gone the take says past %+v, shown %+v, handed %+v (%v); want no more of them merged",
			take.Past, take.Shown, take.Handed, err)
	}
}

// A SESSION THE SCRIPT STARTS OF ITS OWN SAVES UNDER ITS OWN TOKEN, as it asks and is
// steered under it; a wiring with no route for it is refused.
func TestASessionOfItsOwnSavesUnderItsOwnToken(t *testing.T) {
	t.Parallel()
	box := sandbox.NewFakeSandbox("b")
	p := PathsFor(box)
	continued := Session{ID: "s", Continues: true, Fresh: "f"}
	req := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}, MemorySaves: "https://engine.example.com/a/memory",
		FreshWiring: &sandbox.Wiring{MemorySaves: "https://engine.example.com/b/memory"}}
	if err := writeClaudeMemorySaves(t.Context(), box, req, continued, p); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{p.memorySavesURL(): req.MemorySaves,
		p.memorySavesURLFresh(): req.FreshWiring.MemorySaves} {
		if got, err := box.ReadFile(t.Context(), file); err != nil || string(got) != want {
			t.Errorf("%s holds %q (%v), want %q", file, got, err, want)
		}
	}
	if gate := claudeMemorySavesRoute(req, continued, p); gate != freshRoute(p.memorySavesURL(), p.memorySavesURLFresh()) {
		t.Errorf("the gate is %q", gate)
	}
	req.FreshWiring.MemorySaves = ""
	if err := writeClaudeMemorySaves(t.Context(), box, req, continued, p); err == nil {
		t.Error("a wiring with no route for the session's own token was taken")
	}
}

// AN INDEX THE LAUNCH LAID IN TWO FILES IS SAVED AS THE ONE THE SEAT STORES, as a take
// of the same box reads it: the lines of both, neither the pointer's nor the second
// file; a file of the two that is gone drops no line, nor do both.
//
// Mutations, each red: save each half as a file; send the box's own digest as the
// base's; read a half that was not sent as emptied.
func TestAnIndexInTwoFilesIsSavedAsOne(t *testing.T) {
	t.Parallel()
	stored, laid := laidIndex(300)
	r, box, dir := memoryBox(t)
	req := sandbox.RunRequest{Memory: &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{laid}}}
	cleared, err := r.clearMemory(t.Context(), box, PathsFor(box), req, "")
	if err == nil {
		_, err = r.restoreMemory(t.Context(), box, PathsFor(box), req, cleared)
	}
	if err != nil {
		t.Fatal(err)
	}
	const added = "- [New](new.md) — new\n"
	halves := []string{claudeMemoryIndex, executorkeep.ClaudeIndexMore}
	for _, step := range []struct {
		name string
		edit func()
		want string // what the set holds then, "" for no index
	}{
		{"a line added to the first", func() {
			raw, err := os.ReadFile(filepath.Join(dir, claudeMemoryIndex)) //nolint:gosec // the case's own dir
			if err != nil {
				t.Fatal(err)
			}
			put(t, dir, claudeMemoryIndex, added+string(raw))
		}, stored + added},
		{"the second gone", func() { remove(t, filepath.Join(dir, executorkeep.ClaudeIndexMore)) }, stored + added},
		{"both gone", func() { remove(t, filepath.Join(dir, claudeMemoryIndex)) }, stored},
	} {
		step.edit()
		var sent []sandbox.MemorySent
		for _, half := range halves {
			raw, err := os.ReadFile(filepath.Join(dir, half)) //nolint:gosec // the case's own dir
			sent = append(sent, sandbox.MemorySent{Path: cm + half, Content: string(raw), Removed: err != nil})
		}
		got, err := r.SaveMemory(t.Context(), box, nil, sandbox.MemorySave{Files: sent})
		if err != nil || len(got.Changes) != 1 || got.Changes[0].Path != cm+claudeMemoryIndex {
			t.Fatalf("%s: saved %+v, %v", step.name, got.Changes, err)
		}
		change := got.Changes[0]
		if taken, _ := takenIndex(t, r, box, stored, false); change.Base.Digest != laid.Stored ||
			taken == nil && change.Digest != executorkeep.FileDigest(laid.Content) || // as laid, which a take names no change
			taken != nil && (taken.Digest != change.Digest || taken.Base.Digest != change.Base.Digest) {
			t.Errorf("%s: the save is %s on %s, not as the take's", step.name, change.Digest, change.Base.Digest)
		}
		m, err := executorkeep.MergeOn(executorkeep.ClaudeMemoryIndex, &stored, change.Base, change.Captured)
		if err != nil {
			t.Fatal(err)
		}
		kept := ""
		if m.Content != nil {
			kept = *m.Content
		}
		lines := func(s string) []string { return slices.Sorted(strings.SplitSeq(s, "\n")) }
		if !slices.Equal(lines(kept), lines(step.want)) {
			t.Errorf("%s: the set would hold %d lines, want %d", step.name, len(lines(kept)), len(lines(step.want)))
		}
	}
}

// A SAVE'S INDEX LOSES THE LINE OF A NOTE THAT IS GONE AND OF NO OTHER, whatever the run
// has written of it so far: the notes the save says are there are those that stand.
//
// Mutations, each red: read the index as a run's that ended; leave the notes the save
// names out of what stands; have every note stand; look for the note itself alone.
func TestASavesIndexKeepsTheLinesOfNotesThatAreThere(t *testing.T) {
	t.Parallel()
	const a, b = "- [A](a.md)\n", "- [B](team/b.md)\n"
	r, box, _, _ := restoredBox(t, map[string]string{claudeMemoryIndex: a + b, "a.md": "a", "team/b.md": "b"})
	both := []string{cm + "a.md", cm + "team/b.md"}
	for name, tc := range map[string]struct {
		says  string
		there []string
		want  string
	}{
		"a line left out":      {a, both, a + b},
		"cut inside a line":    {a + "- [B](te", both, a + b},
		"emptied":              {"", both, a + b},
		"its note gone":        {a, both[:1], a},
		"its note linked away": {a, []string{cm + "a.md", cm + "team"}, a + b},
		"a line of a new one":  {a + b + "- [C](c.md)\n", append(both, cm+"c.md"), a + b + "- [C](c.md)\n"},
	} {
		got, err := r.SaveMemory(t.Context(), box, nil, sandbox.MemorySave{There: tc.there,
			Files: []sandbox.MemorySent{{Path: cm + claudeMemoryIndex, Content: tc.says}}})
		if err != nil || len(got.Changes) != 1 || got.Changes[0].Captured == nil || *got.Changes[0].Captured != tc.want {
			t.Errorf("%s: saved %+v, %v; want the index %q", name, got.Changes, err, tc.want)
		}
	}
}

// A NOTE THE JOB SAVED AND THEN PUT BEHIND A LINK IS KEPT AT ITS END, as one the launch
// restored is: what the take cannot read is no removal.
//
// Mutation: look behind the link for what the launch restored alone.
func TestATakeKeepsASavedNoteBehindALink(t *testing.T) {
	t.Parallel()
	r, box, dir, _ := restoredBox(t, map[string]string{"a.md": "a"})
	away := t.TempDir()
	put(t, away, "new.md", "new")
	if err := os.Symlink(away, filepath.Join(dir, "team")); err != nil {
		t.Fatal(err)
	}
	take, err := r.TakeSavedMemory(t.Context(), box, nil, nil, true, map[string]*executorkeep.FileBase{
		cm + "team/new.md": {Digest: executorkeep.FileDigest("new")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(take.Changes) != 0 {
		t.Errorf("the take says %+v; want nothing of a note behind a link", take.Changes)
	}
}

// A NOTE THE JOB SAVED AS REMOVED IS GONE TO A CUT RUN'S INDEX: its line is not put
// back, though what the job saved last no longer names the note.
//
// Mutation: judge the index's lines by what the job saved instead of what the launch
// restored.
func TestACutRunsIndexLosesTheLineOfANoteItSavedAsRemoved(t *testing.T) {
	t.Parallel()
	const a, b = "- [A](a.md)\n", "- [B](b.md)\n"
	r, box, dir, _ := restoredBox(t, map[string]string{claudeMemoryIndex: a + b, "a.md": "a", "b.md": "b"})
	put(t, dir, claudeMemoryIndex, a)
	remove(t, filepath.Join(dir, "b.md"))
	take, err := r.TakeSavedMemory(t.Context(), box, nil, nil, false, map[string]*executorkeep.FileBase{cm + "b.md": nil})
	if err != nil {
		t.Fatal(err)
	}
	index := changesByPath(take)[cm+claudeMemoryIndex]
	if index.Captured == nil || *index.Captured != a {
		t.Errorf("the take read the index as %+v, want %q", index, a)
	}
}

// THE POSITION THE LAUNCH READ THE SET AS OF RIDES EACH SAVE AND THE TAKE, from the box's
// record of the launch. A run with a round cap has its helper hand it nothing at its
// finish.
//
// Mutations, each red: leave it off a save; off the take; cap no run's helper; name a text
// of a file no save covers as handed.
func TestASaveAndATakeSayWhatTheLaunchRead(t *testing.T) {
	t.Parallel()
	r, box, dir := memoryBox(t)
	p := PathsFor(box)
	req := sandbox.RunRequest{MemorySaves: "https://engine.example.com/memory", Limits: sandbox.Limits{MaxTurns: 9},
		Memory: &sandbox.HarnessMemory{At: 7, Files: []sandbox.HarnessMemoryFile{{Path: cm + "a.md", Content: "a"}},
			Open: []sandbox.MemoryOpenText{{MemoryText: sandbox.MemoryText{Path: cm + "b.md", Digest: "d"}, Content: "b"},
				{MemoryText: sandbox.MemoryText{Path: ".claude/skills/x/SKILL.md", Digest: "s"}, Content: "s"}}}}
	cleared, err := r.clearMemory(t.Context(), box, p, req, "")
	if err == nil {
		_, err = r.restoreMemory(t.Context(), box, p, req, cleared)
	}
	if err == nil {
		err = writeClaudeMemorySaves(t.Context(), box, req, Session{ID: "s"}, p)
	}
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, "a.md", "a, more")
	saved, err := r.SaveMemory(t.Context(), box, nil, sandbox.MemorySave{Files: []sandbox.MemorySent{{Path: cm + "a.md",
		Content: "a, more"}}})
	if err != nil || saved.SetAt != 7 || !slices.Equal(saved.Open, []string{cm + "b.md"}) {
		t.Errorf("the save says the launch read the set as of %d and handed %q (%v), want 7 and b.md", saved.SetAt, saved.Open, err)
	}
	take, err := r.TakeSavedMemory(t.Context(), box, nil, nil, true, nil)
	if err != nil || take.SetAt != 7 || !slices.Equal(take.Open, []string{cm + "b.md"}) {
		t.Errorf("the take says the launch read the set as of %d and handed %q (%v), want 7 and b.md", take.SetAt, take.Open, err)
	}
	raw, err := box.ReadFile(t.Context(), p.memorySaves()+"/config.json")
	if err != nil || !strings.Contains(string(raw), `"capped": true`) {
		t.Errorf("the helper of a run held to 9 rounds is set up as %s (%v)", raw, err)
	}
}

// A SAVING JOB'S TAKE HOLDS ITS INDEX BESIDE EACH NOTE IT CHANGED SINCE, changed or not:
// the set may have lost the note's line. One that changed nothing takes nothing.
//
// Mutations, each red: leave an unchanged index out; take it alone.
func TestATakeHoldsTheIndexBesideANoteItsJobWrote(t *testing.T) {
	t.Parallel()
	const line = "- [A](a.md)\n"
	r, box, dir, _ := restoredBox(t, map[string]string{claudeMemoryIndex: line, "a.md": "a"})
	base := executorkeep.BaseOf(executorkeep.ClaudeMemoryIndex, line)
	saved := map[string]*executorkeep.FileBase{cm + claudeMemoryIndex: &base}
	for _, writes := range []bool{false, true} {
		var want []string
		if writes {
			put(t, dir, "a.md", "a, more")
			want = []string{cm + "a.md", cm + claudeMemoryIndex}
		}
		take, err := r.TakeSavedMemory(t.Context(), box, nil, nil, true, saved)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, f := range take.Changes {
			got = append(got, f.Path)
		}
		if !slices.Equal(got, want) {
			t.Errorf("the take of a run that wrote a note: %t holds %v, want %v", writes, got, want)
		}
	}
}

// NO TEXT IS SAID TO BE MERGED WHERE THE SEAT KEEPS NO NOTE: in a repository's directory a
// setting names, or where the harness said it keeps its notes and the launch restored
// none, whose changed ones stay there. A save is then declined and the take says nothing of
// the text, so it waits for the seat's next run.
//
// Mutations, each red: take a save of a directory the launch left alone; of one the
// harness keeps no notes in; say what was merged at a place first found.
func TestNoTextIsSaidMergedWhereTheSeatKeepsNoNote(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		settings, said string // where the harness keeps them, under the home
		keeps          bool
	}{
		"where the launch restored them": {said: ".claude/projects/" + claudeProjectDir + "/memory", keeps: true},
		"in a repository's directory":    {settings: "workspace/repo/notes", said: "workspace/repo/notes"},
		"elsewhere than the launch":      {said: "moved"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, _ := memoryBox(t)
			p := PathsFor(box)
			put(t, p.Home, "workspace/repo/.git/HEAD", "ref: refs/heads/main\n")
			if tc.settings != "" {
				put(t, p.ClaudeConfigDir(), "settings.json", `{"autoMemoryDirectory":"~/`+tc.settings+`"}`)
			}
			launchMemory(t, r, box, memoryOfFiles(sandbox.HarnessMemoryFile{Path: cm + "deploy.md", Content: "the set's\n"}),
				sandbox.MemorySetup{Made: true})
			saidAt(t, box, p.Home+"/"+tc.said)
			put(t, p.Home, tc.said+"/deploy.md", "the set's\nand the text\n")
			put(t, p.memoryMerge(), "2-other.md", "another text, not merged yet\n")
			put(t, "/", p.memorySavesState(), `{"texts":[{"path":"deploy.md","digest":"d1","file":"`+p.memoryMerge()+
				`/1-deploy.md","kept":true,"told":true}]}`)
			text := sandbox.MemoryText{Path: cm + "deploy.md", Digest: "d1"}
			saved, err := r.SaveMemory(t.Context(), box, nil, sandbox.MemorySave{Past: []sandbox.MemoryText{text},
				Files: []sandbox.MemorySent{{Path: cm + "deploy.md", Content: "the set's\nand the text\n"}}})
			if declined := errors.Is(err, sandbox.ErrMemoryNotSaved); declined == tc.keeps || (len(saved.Changes) == 1) != tc.keeps {
				t.Errorf("the save changes %v (%v), want it kept: %t", takenPaths(saved), err, tc.keeps)
			}
			take, err := r.TakeSavedMemory(t.Context(), box, nil, nil, true, nil)
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(take.Past, text) != tc.keeps || slices.Contains(takenPaths(take), text.Path) != tc.keeps {
				t.Errorf("the take changes %v and says merged %v, want both of the note: %t", takenPaths(take), take.Past, tc.keeps)
			}
		})
	}
}
