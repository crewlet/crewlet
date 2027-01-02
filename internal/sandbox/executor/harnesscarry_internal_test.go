package executor

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/programtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// memoryBox is a real box on the engine host, its Claude Code memory
// directory, and a Claude Code runner.
func memoryBox(t *testing.T) (*Runner, sandbox.Sandbox, string) {
	t.Helper()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { box.Close(t.Context()) })
	return NewClaudeCode(), box, PathsFor(box).claudeMemoryDir()
}

// cm is where a stored set keeps Claude Code's auto memory.
const cm = claudeAutoMemoryStored + "/"

// noSetup is the setup listing of a box whose setup left nothing: known,
// and empty.
var noSetup = memoryCleared{setupState: setupState{Files: map[string]setupFile{}}}

// put writes content at rel under dir on the host, as a harness or a config
// in the box would.
func put(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// changesByPath is a take's changes by path.
func changesByPath(take sandbox.MemoryTake) map[string]executorkeep.FileChange {
	out := map[string]executorkeep.FileChange{}
	for _, c := range take.Changes {
		out[c.Path] = c
	}
	return out
}

// leftByPath is a take's left-out files by path.
func leftByPath(take sandbox.MemoryTake) map[string]executorkeep.LeftOutReason {
	out := map[string]executorkeep.LeftOutReason{}
	for _, f := range take.LeftOut.Files {
		out[f.Path] = f.Why
	}
	return out
}

// THE SEAT'S MEMORY IS RESTORED, AND A TAKE HANDS BACK ONLY WHAT THE RUN
// CHANGED AGAINST IT. A launch empties the scope (an earlier job's file is
// gone), writes the stored set, and a take of a box the run did not touch
// hands back nothing. A run's edit comes back with its base, a new file with
// none, a deleted file as a removal, each scrubbed of what the job was
// handed; a file past the per-file bound and a link are named, never read.
//
// Mutations, each red: skip the clear; compare against no base (every file
// comes back); drop the removal pass; follow links; skip the scrub.
func TestTheSeatsMemoryIsRestoredAndATakeHandsBackWhatTheRunChanged(t *testing.T) {
	t.Parallel()
	r, box, dir := memoryBox(t)
	ctx := t.Context()
	paths := PathsFor(box)
	put(t, dir, "left-by-an-earlier-job.md", "stale")
	index := "# Memory\n- [Build](build.md) — how to build\n"
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: cm + claudeMemoryIndex, Content: index},
		{Path: cm + "build.md", Content: "make build\n"},
		{Path: cm + "gone.md", Content: "to be deleted\n"},
	}}
	req := sandbox.RunRequest{Memory: mem, MemorySetup: sandbox.MemorySetup{Made: true}}
	cleared, err := r.clearMemory(ctx, box, paths, req, "")
	if err != nil {
		t.Fatalf("clearMemory: %v", err)
	}
	digest, err := r.restoreMemory(ctx, box, paths, req, cleared)
	if err != nil || digest == "" {
		t.Fatalf("restoreMemory = %q, %v", digest, err)
	}
	if _, err = os.Stat(filepath.Join(dir, "left-by-an-earlier-job.md")); !os.IsNotExist(err) {
		t.Errorf("the launch left an earlier job's memory file in the scope (stat: %v)", err)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "build.md")); string(raw) != "make build\n" {
		t.Errorf("build.md restored as %q", raw)
	}
	untouched, err := r.TakeMemory(ctx, box, nil, nil, true)
	switch {
	case err != nil:
		t.Fatalf("TakeMemory: %v", err)
	case untouched.Launch != digest || !untouched.Empty():
		t.Fatalf("a take of an untouched box answers launch %q (want %q), %d changes and %+v left out",
			untouched.Launch, digest, len(untouched.Changes), untouched.LeftOut)
	}

	const secret = "sk-test-handed-to-the-job-0123456789"
	put(t, dir, "build.md", "make build\nmake test, token "+secret+"\n")
	put(t, dir, "deploy.md", "run deploy\n")
	if err = os.Remove(filepath.Join(dir, "gone.md")); err != nil {
		t.Fatal(err)
	}
	put(t, dir, "huge.md", strings.Repeat("x", executorkeep.HarnessFileMaxBytes+1))
	if err = os.Symlink("/etc/passwd", filepath.Join(dir, "link.md")); err != nil {
		t.Fatal(err)
	}
	take, err := r.TakeMemory(ctx, box, []string{secret}, nil, true)
	if err != nil {
		t.Fatalf("TakeMemory: %v", err)
	}
	changes := changesByPath(take)
	build, ok := changes[cm+"build.md"]
	switch {
	case !ok || build.Captured == nil:
		t.Fatalf("the run's edit of build.md came back as %+v", build)
	case build.Base == nil || build.Base.Digest != executorkeep.FileDigest("make build\n"):
		t.Errorf("build.md came back against base %+v, want the restored file's", build.Base)
	case strings.Contains(*build.Captured, secret):
		t.Errorf("build.md came back holding a value the job was handed: %q", *build.Captured)
	case build.Digest != executorkeep.FileDigest(*build.Captured):
		t.Errorf("build.md names digest %s of content it does not carry", build.Digest)
	}
	if d, ok := changes[cm+"deploy.md"]; !ok || d.Base != nil || d.Captured == nil {
		t.Errorf("the new deploy.md came back as %+v, want its content and no base", d)
	}
	if g, ok := changes[cm+"gone.md"]; !ok || !g.Removed() || g.Base == nil {
		t.Errorf("the deleted gone.md came back as %+v, want a removal against its base", g)
	}
	if _, ok := changes[cm+claudeMemoryIndex]; ok {
		t.Errorf("the untouched index came back as a change")
	}
	left := leftByPath(take)
	if left[cm+"huge.md"] != executorkeep.LeftTooLarge || left[cm+"link.md"] != executorkeep.LeftBadPath {
		t.Errorf("the take left out %v, want huge.md too large and link.md unread", left)
	}
	if _, ok := changes[cm+"link.md"]; ok {
		t.Error("the take followed a link out of the scope")
	}
}

// A FILE THE LAUNCH DELIVERED INTO A SCOPE IS NEVER THE SEAT'S: the restore
// leaves it as delivered, over a stored file of the same path, and a take
// skips it unchanged and names it changed. A launch carrying no memory
// empties nothing, records that it restored nothing, and its take is nothing.
//
// Mutations, each red: list the scope after the restore (the stored files
// read as delivered); write the stored copy over a delivered file; take a
// changed delivered file as the seat's.
func TestWhatALaunchDeliversIntoTheMemoryIsNeverTheSeats(t *testing.T) {
	t.Parallel()
	r, box, dir := memoryBox(t)
	ctx := t.Context()
	paths := PathsFor(box)
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: cm + "delivered.md", Content: "the seat's copy\n"},
		{Path: cm + "own.md", Content: "the seat's own\n"},
	}}
	req := sandbox.RunRequest{Memory: mem, MemorySetup: sandbox.MemorySetup{Made: true}}
	cleared, err := r.clearMemory(ctx, box, paths, req, "")
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, "delivered.md", "the launch's copy\n")
	if _, err = r.restoreMemory(ctx, box, paths, req, cleared); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "delivered.md")); string(raw) != "the launch's copy\n" {
		t.Errorf("the restore wrote over a file the launch delivered: %q", raw)
	}
	if take, err := r.TakeMemory(ctx, box, nil, nil, true); err != nil || !take.Empty() {
		t.Fatalf("a take of an untouched box with a delivered file = %+v, %v", take, err)
	}
	put(t, dir, "delivered.md", "rewritten by the run\n")
	take, err := r.TakeMemory(ctx, box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, taken := changesByPath(take)[cm+"delivered.md"]; taken {
		t.Error("the take handed back a delivered file as the seat's memory")
	}
	if why := leftByPath(take)[cm+"delivered.md"]; why != executorkeep.LeftDelivered {
		t.Errorf("the changed delivered file is left out as %q, want %q", why, executorkeep.LeftDelivered)
	}

	// NO MEMORY CARRIED: the scope stays as it is, and the record holds what the setup
	// left alone, for the jobs after it.
	r2, box2, dir2 := memoryBox(t)
	put(t, dir2, "kept.md", "the box's own\n")
	if _, err = r2.clearMemory(ctx, box2, PathsFor(box2), sandbox.RunRequest{}, ""); err != nil {
		t.Fatal(err)
	}
	if digest, err := r2.restoreMemory(ctx, box2, PathsFor(box2), sandbox.RunRequest{Memory: nil}, noSetup); err != nil || digest == "" ||
		!readLaunchRecord(t, box2).Unread {
		t.Fatalf("a launch carrying no memory recorded %q, %v, want a record of nothing restored", digest, err)
	}
	if _, err = os.Stat(filepath.Join(dir2, "kept.md")); err != nil {
		t.Errorf("a launch carrying no memory emptied the scope: %v", err)
	}
	if take, err := r2.TakeMemory(ctx, box2, nil, nil, true); err != nil || take.Launch != "" || !take.Empty() {
		t.Errorf("a take after a launch carrying no memory = %+v, %v", take, err)
	}
}

// A RUN'S OWN WEB TOOL MARKS ITS TAKE, ON EVERY HARNESS THAT KEEPS MEMORY: a stream holding a call
// to one flags the take as having read words from outside, one holding none does not, and the
// stream is the file that harness's own stdout goes to. WHERE THE STREAM LEAVES OUT A SUBAGENT'S
// CALLS, the file that says any session made one flags it too.
//
// Mutations, each red: drop a row's WebMarks; read one harness's stream where another's lands; ask
// the stream alone.
func TestARunsOwnWebToolMarksItsTake(t *testing.T) {
	t.Parallel()
	for _, h := range Registered() {
		row, on := memoryOf(h.Name())
		if !on {
			continue
		}
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			box, r := storesBox(t), New(h)
			launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
			for line, web := range webLines(row) {
				if err := box.WriteFile(t.Context(), h.Output(PathsFor(box)).Stdout, []byte(line+"\n")); err != nil {
					t.Fatal(err)
				}
				if take, err := r.TakeMemory(t.Context(), box, nil, nil, true); err != nil || take.Launch == "" || take.Web != web {
					t.Errorf("a run whose stream holds %s is flagged web %v (%v), want %v", line, take.Web, err, web)
				}
			}
			if row.WebSeen == nil {
				return
			}
			for file, text := range map[string]string{h.Output(PathsFor(box)).Stdout: "{}\n", row.WebSeen(PathsFor(box)): ""} {
				if err := box.WriteFile(t.Context(), file, []byte(text)); err != nil {
					t.Fatal(err)
				}
			}
			if take, err := r.TakeMemory(t.Context(), box, nil, nil, true); err != nil || !take.Web {
				t.Errorf("a run one of whose subagents read the web is flagged web %v (%v)", take.Web, err)
			}
		})
	}
}

// webLines are lines of a stream of row's harness, by whether each calls a web tool of its own.
func webLines(row memoryStore) map[string]bool {
	lines := map[string]bool{`{"type":"assistant","message":{"content":[]}}`: false}
	for _, mark := range row.WebMarks {
		if !strings.HasSuffix(mark, `"`) {
			mark += `exec"` // what the names of several open with
		}
		lines[`{"type":"tool_use",`+mark+`,"input":{}}`] = true
	}
	return lines
}

// A WEB MARK IS SPELLED AS ITS HARNESS SPELLS A TOOL: a recorded stream of each harness that keeps
// memory names a tool as its marks do, to the space between a key and its value.
//
// Mutation: take the space out of a mark of Hermes's, and nothing it writes is marked.
func TestAWebMarkIsSpelledAsItsHarnessSpellsATool(t *testing.T) {
	t.Parallel()
	recorded := map[string]string{AntigravityCLIName: "agy", ClaudeCodeName: "claude", CodexName: "codex", CopilotName: "copilot",
		GrokName: "grok", HermesName: "hermes", MuseName: "muse", OpenCodeName: "opencode", QwenCodeName: "qwen"}
	for _, h := range Registered() {
		row, on := memoryOf(h.Name())
		if !on {
			continue
		}
		var streams strings.Builder
		err := filepath.WalkDir(filepath.Join("testdata", recorded[h.Name()]), func(at string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(at, ".jsonl") || !strings.Contains(e.Name(), "stream") {
				return err
			}
			raw, err := os.ReadFile(at)
			streams.Write(raw)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, mark := range row.WebMarks {
			tool := mark[:strings.LastIndex(strings.TrimSuffix(mark, `"`), `"`)+1] // up to its name
			if !strings.Contains(streams.String(), tool) {
				t.Errorf("%s: no recorded stream names a tool as %s does", h.Name(), mark)
			}
		}
	}
}

// ANOTHER NODE'S TAKE SEES WHAT THE RUN SAW OF THE WEB: a loss is read by
// whichever node reaches the box, a runner of its own attaching to it, and
// its take reads the flag and the launch's record off the box alone.
//
// Mutation: keep the flag or the launch's record on the launching runner
// rather than in the box, and the other node's take loses them.
func TestAnotherNodesTakeSeesTheWebTheRunSaw(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	state := t.TempDir()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: state})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	box, err := local.Create(ctx, sandbox.Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { box.Close(t.Context()) })
	paths := PathsFor(box)
	launcher := NewClaudeCode()
	mem := &sandbox.HarnessMemory{}
	cleared, err := launcher.clearMemory(ctx, box, paths, sandbox.RunRequest{Memory: mem}, "")
	if err != nil {
		t.Fatal(err)
	}
	launch, err := launcher.restoreMemory(ctx, box, paths, sandbox.RunRequest{Memory: mem}, cleared)
	if err != nil {
		t.Fatal(err)
	}
	put(t, paths.claudeMemoryDir(), "notes.md", "what the run learned")
	if err := box.WriteFile(ctx, paths.Stream(), []byte(`{"type":"tool_use","id":"t1","name":"WebSearch","input":{}}`+"\n")); err != nil {
		t.Fatal(err)
	}
	other, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: state})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	attached, err := other.Attach(ctx, box.ID())
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	take, err := NewClaudeCode().TakeMemory(ctx, attached, nil, nil, true)
	if err != nil {
		t.Fatalf("TakeMemory: %v", err)
	}
	if !take.Web || take.Launch != launch || len(take.Changes) != 1 {
		t.Errorf("another node's take = %+v, want the web flag, launch %s and the one file", take, launch)
	}
}

// A LISTING READS ONLY ITS ROW'S SCOPES, never the rest of its root: a row
// whose root is the whole home (Muse Code's) would otherwise copy every
// checkout and session into the listing, past its bound, and a cut listing
// infers no removal.
//
// Mutation: list the whole root, and the file outside the scope is read.
func TestAMemoryListingReadsOnlyItsRowsScopes(t *testing.T) {
	t.Parallel()
	_, box, _ := memoryBox(t)
	paths := PathsFor(box)
	row := memoryStore{State: memoryOn, Root: func(p Paths) string { return p.Home },
		Scopes: []memoryScope{{Dir: "notes/mine", Kind: executorkeep.FileMemory}}}
	put(t, paths.Home, "notes/mine/kept.md", "kept\n")
	put(t, paths.Home, "notes/theirs/outside.md", "OUTSIDE-THE-SCOPE\n")
	read, err := listMemory(t.Context(), box, paths, row, nil, nil)
	if err != nil || len(read.unlisted) != 0 || len(read.files) != 1 || read.files["notes/mine/kept.md"] != "kept\n" {
		t.Fatalf("the listing read %v (unlisted %v, %v), want the scope's one file", read.files, read.unlisted, err)
	}
	listing, err := os.ReadFile(paths.memoryListing())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(listing), "OUTSIDE-THE-SCOPE") {
		t.Error("the listing copied a file outside every scope of its row")
	}
}

// A LISTING STARTS NO PROGRAM FOR WHAT IS NOT THERE, under every shell a box may have: a seat has over a dozen
// scopes, most of them missing, and a run's launch and its take list them several times.
//
// Mutations, each red: hand a missing scope to the walk as well; have [clearLaunchFiles] start rm whatever stands.
func TestAListingStartsNoProgramForAMissingScope(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		programs := func(missing int) []string {
			paths, started, numbers := Paths{Home: t.TempDir()}, t.TempDir()+"/started", t.TempDir()
			put(t, paths.Home, "kept/a.md", "a")
			put(t, paths.WorkDir(), "launched", "") // as in every box by then
			scopes := []memoryListScope{{dir: "kept", stored: "kept"}}
			for i := range missing {
				gone := fmt.Sprintf("gone%d", i)
				scopes = append(scopes, memoryListScope{dir: gone, stored: gone, above: i%2 == 1, file: i%4 > 1})
			}
			told := numberedPrograms(t, strings.Fields("cat chmod find head mkdir mv rm sed tr wc xargs"), numbers, ":", `echo "$name" >> `+started)
			code, _, said := saidUnder(t, argv, "", told+memoryListCommand(paths.Home, paths.WorkDir(), paths.memoryListing(),
				scopes, memoryListEach(memoryListBounds), memoryListBounds))
			if code != 0 {
				t.Fatalf("the listing exited %d saying %q", code, said)
			}
			for _, s := range scopes {
				if listing := readAt(paths.memoryListing()); !strings.Contains(listing, "E"+s.stored+"\x00") {
					t.Errorf("the listing does not end %s: %q", s.stored, listing)
				}
			}
			all := strings.Fields(readAt(started))
			slices.Sort(all)
			return all
		}
		none, many := programs(0), programs(12)
		if !slices.Equal(none, many) {
			t.Errorf("with twelve scopes missing a listing starts %q, with none %q", many, none)
		}
		if removals := len(many) - len(slices.DeleteFunc(slices.Clone(many), func(name string) bool { return name == "rm" })); removals != 1 {
			t.Errorf("a first listing starts rm %d times, want once, for what it staged", removals)
		}
	})
}

// A RESTORED FILE IS AS OLD AS THE SEAT'S LAST WRITE OF IT, under every shell and touch a box
// may have and in a box of any time zone: Claude Code and Qwen Code tell their model a note's
// age by its file's time and warn of an old one, so files as new as each launch would have no
// run ever warned. One whose time is not known stays as new as the launch, and so do all
// where touch can't set one, which fails no launch.
//
// Mutations, each red: leave the times as written; read one in the box's own zone; leave out
// the index's rest; give the harness's settings a time; fail the launch with the touch.
func TestARestoredFileIsAsOldAsTheSeatsLastWriteOfIt(t *testing.T) {
	t.Parallel()
	broken := t.TempDir()
	if err := programtest.WriteFile(broken+"/touch", []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	const none = "touch that fails"
	shells := append(boxShellsAndTools(t),
		shellHere{name: "a box of another zone", argv: []string{"env", "TZ=XYZ-5:45", "sh"}},
		shellHere{name: none, argv: []string{"env", "PATH=" + broken + ":" + os.Getenv("PATH"), "sh"}})
	index := "# Notes\n"
	for n := range executorkeep.ClaudeIndexLines {
		index += fmt.Sprintf("- [Note %d](n%d.md) — what it says\n", n, n)
	}
	const script, settings, unknown = claudeFolder + "/skills/deploy/run.sh", claudeFolder + "/settings.json", cm + "new.md"
	old, older := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC), time.Date(1999, 12, 31, 23, 59, 58, 0, time.UTC)
	want := map[string]time.Time{cm + claudeMemoryIndex: old, cm + executorkeep.ClaudeIndexMore: old,
		cm + "it's a note.md": older, script: older}
	for _, sh := range shells {
		t.Run(sh.name, func(t *testing.T) {
			t.Parallel()
			r, plain, _ := memoryBox(t)
			box := underShellBox{homeBox: asHomeBox(plain), argv: sh.argv}
			launchMemory(t, r, box, memoryOfFiles(
				sandbox.HarnessMemoryFile{Path: cm + claudeMemoryIndex, Content: index, WrittenAt: old},
				sandbox.HarnessMemoryFile{Path: cm + "it's a note.md", Content: "a\n", WrittenAt: older.In(time.FixedZone("", 3600))},
				sandbox.HarnessMemoryFile{Path: script, Content: "#!/bin/sh\n", Executable: true, WrittenAt: older},
				sandbox.HarnessMemoryFile{Path: settings, Content: `{"model":"opus"}`, WrittenAt: old},
				sandbox.HarnessMemoryFile{Path: unknown, Content: "b\n"}), newBox.MemorySetup)

			home := PathsFor(box).Home
			for _, rel := range append(slices.Sorted(maps.Keys(want)), settings, unknown) {
				info, err := os.Stat(filepath.Join(home, rel))
				if err != nil {
					t.Errorf("%s was not restored: %v", rel, err)
					continue
				}
				if when, dated := want[rel]; dated && sh.name != none {
					if !info.ModTime().Equal(when) {
						t.Errorf("%s is of %v in the box, want the seat's last write of it, %v", rel, info.ModTime().UTC(), when)
					}
				} else if info.ModTime().Year() <= old.Year() {
					t.Errorf("%s is of %v in the box, want it as new as the launch", rel, info.ModTime().UTC())
				}
				if rel == script && info.Mode().Perm() != 0o700 {
					t.Errorf("the script is restored at %v, want it to run", info.Mode())
				}
			}
			if got, _ := taken(t, r, box); len(got) != 0 {
				t.Errorf("a take of a box no run changed hands back %v", keysOf(got))
			}
		})
	}
}

// A CARRIED SKILL'S SCRIPT STILL RUNS WHERE THE SEAT'S NEXT TURN DOES, on each
// runner that carries skills: a take hands back the owner's executable bit, a
// launch in another box restores the script at 0700 and it runs by its path,
// while a plain file beside it comes back at 0600. Changing the bit alone is a
// change, either way, and leaving it is none.
//
// Mutations, each red: take no bit; restore with no chmod, or chmod every
// file; compare the content alone; record the base without its bit.
func TestACarriedSkillsScriptStillRunsAfterASeatMove(t *testing.T) {
	t.Parallel()
	carrying := 0
	for _, h := range Registered() {
		row, on := memoryOf(h.Name())
		i := slices.IndexFunc(row.Scopes, func(s memoryScope) bool { return s.Kind == executorkeep.FileSkill })
		if !on || i < 0 {
			continue
		}
		carrying++
		r := New(h)
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			skill := path.Join(row.Scopes[i].stored(), "deploy")
			script, page := skill+"/scripts/run it.sh", skill+"/SKILL.md"
			launch := func(mem *sandbox.HarnessMemory) (sandbox.Sandbox, string) {
				t.Helper()
				_, box, _ := memoryBox(t)
				req := sandbox.RunRequest{Memory: mem, MemorySetup: sandbox.MemorySetup{Made: true}}
				setup, err := r.clearMemory(t.Context(), box, PathsFor(box), req, "")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := r.restoreMemory(t.Context(), box, PathsFor(box), req, setup); err != nil {
					t.Fatal(err)
				}
				return box, row.Root(PathsFor(box))
			}
			taken := func(box sandbox.Sandbox) map[string]executorkeep.FileChange {
				t.Helper()
				take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
				if err != nil {
					t.Fatal(err)
				}
				return changesByPath(take)
			}
			mode := func(root, rel string, mode os.FileMode) {
				t.Helper()
				if err := os.Chmod(filepath.Join(root, rel), mode); err != nil {
					t.Fatal(err)
				}
			}

			box, root := launch(&sandbox.HarnessMemory{})
			put(t, root, page, hermesSkill("deploy"))
			put(t, root, script, "#!/bin/sh\necho deployed\n")
			mode(root, script, 0o755)
			got := taken(box)
			if len(got) != 2 || !got[script].Executable || got[page].Executable {
				t.Fatalf("the take hands back %v, the script executable %v and its SKILL.md %v; want the two, "+
					"the script alone executable", keysOf(got), got[script].Executable, got[page].Executable)
			}

			mem := &sandbox.HarnessMemory{}
			for _, p := range []string{page, script} {
				mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: p, Content: *got[p].Captured,
					Executable: got[p].Executable})
			}
			box, root = launch(mem)
			for rel, want := range map[string]os.FileMode{script: 0o700, page: 0o600} {
				if info, err := os.Stat(filepath.Join(root, rel)); err != nil || info.Mode().Perm() != want {
					t.Errorf("%s is restored at %v (%v), want %v", rel, info, err, want)
				}
			}
			res, err := box.Exec(t.Context(), shellword.Quote(path.Join(root, script)), sandbox.ExecOptions{})
			if err != nil || res.ExitCode != 0 || res.Stdout != "deployed\n" {
				t.Errorf("the restored script ran as (%+v, %v), want it to print deployed", res, err)
			}
			if got = taken(box); len(got) != 0 {
				t.Errorf("a take of an untouched box hands back %v", keysOf(got))
			}
			mode(root, script, 0o600)
			// THE SKILL'S OTHER FILE IS NAMED BESIDE THE ONE CHANGED, by the digest
			// its launch restored, so the apply judges the skill whole. Mutation:
			// name none.
			take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
			if want := map[string]string{page: executorkeep.FileDigest(mem.Files[0].Content)}; err != nil ||
				!maps.Equal(take.Beside, want) {
				t.Errorf("the take names %v beside the script (%v), want %v", take.Beside, err, want)
			}
			mode(root, page, 0o700)
			got = taken(box)
			if c := got[script]; c.Captured == nil || c.Executable || c.Base == nil || !c.Base.Executable {
				t.Errorf("the script whose bit the run cleared comes back as %+v", c)
			}
			if c := got[page]; c.Captured == nil || !c.Executable || c.Base == nil || c.Base.Executable {
				t.Errorf("the page whose bit the run set comes back as %+v", c)
			}
		})
	}
	if carrying == 0 {
		t.Error("no registered runner carries skills, so nothing above was checked")
	}
}

// EVERY READER OF A LISTING READS EVERY KIND ALIKE: an executable file's `X`
// record is a file to the clear's digests as to the take's listing, and a
// record past it starts where the writer started it. A kind no reader knows
// cuts the listing there, since nothing says whether bytes follow its name.
//
// Mutation, red: a reader that skips an `X` record by its name alone.
func TestEveryListingReaderReadsAnExecutableFileAsAFile(t *testing.T) {
	t.Parallel()
	record := func(kind, name, content string) string {
		return kind + name + "\x00" + strconv.Itoa(len(content)) + "\x00" + content
	}
	// The script's bytes would read as a file record of their own, were they
	// parsed as records.
	listing := record("X", "run.sh", record("F", "forged.md", "x")) + record("F", "after.md", "after\n") +
		"Bbig.md\x00" + "Llink\x00"
	got := readListedFiles(bufio.NewReader(strings.NewReader(listing)))
	want := map[string]setupFile{
		"run.sh":   {Digest: executorkeep.FileDigest(record("F", "forged.md", "x")), Executable: true},
		"after.md": {Digest: executorkeep.FileDigest("after\n")}}
	if !maps.Equal(got, want) {
		t.Errorf("the files read %v, want %v", got, want)
	}
	r := bufio.NewReader(strings.NewReader(record("X", "run.sh", "echo\n") + "Zodd\x00" + record("F", "after.md", "a")))
	if rec, err := nextListingRecord(r); err != nil || rec.kind != 'F' || !rec.executable || rec.content != "echo\n" {
		t.Errorf("an X record read as %+v (%v), want an executable file", rec, err)
	}
	if _, err := nextListingRecord(r); !errors.Is(err, errListingCut) {
		t.Errorf("a record of no known kind read with %v, want the listing cut there", err)
	}
}

// lockedDir is dir under home holding a file, its modes taken away until the
// test ends: a directory the box cannot enter.
func lockedDir(t *testing.T, home, dir string) {
	t.Helper()
	put(t, home, dir+"/f.md", "kept\n")
	p := filepath.Join(home, dir)
	if err := os.Chmod(p, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(p, 0o700) })
}

// THE CLEAR REMOVES EVERY PATH IT CAN, then exits 1 where one stayed: a path
// the box may not remove (in a directory it may not write, outside the work
// directory) keeps none listed after it, and a caller that reads the exit
// learns of it; the artefacts' clear does not, and Start learns at its write,
// which names the path. Below the work directory it opens what a run locked
// above a path, never through a link, and never by a `..` out of it.
//
// Mutations, each red: exit at the first path that stays; open nothing above
// a path; open through a link; walk a path naming `..`.
func TestTheClearRemovesEveryPathItCan(t *testing.T) {
	t.Parallel()
	_, box, _ := memoryBox(t)
	dir := t.TempDir()
	within := filepath.Join(dir, "work")
	put(t, dir, "held/stuck", "a\n")
	put(t, dir, "gone", "b\n")
	put(t, within, "a/b/nested", "c\n")
	put(t, dir, "elsewhere/linked", "d\n")
	put(t, dir, "escaped/out", "e\n")
	if err := os.Symlink(filepath.Join(dir, "elsewhere"), filepath.Join(within, "link")); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Join(dir, "held"), filepath.Join(dir, "elsewhere"), filepath.Join(within, "a", "b"),
		filepath.Join(within, "a"), within, filepath.Join(dir, "escaped")} {
		if err := os.Chmod(d, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(d, 0o700) })
	}
	stuck, gone := filepath.Join(dir, "held", "stuck"), filepath.Join(dir, "gone")
	nested, linked := filepath.Join(within, "a", "b", "nested"), filepath.Join(within, "link", "linked")
	escaped := within + "/../escaped/out" // joined by hand: filepath.Join would clean the `..` away
	res, err := box.Exec(t.Context(), clearLaunchFiles(within, stuck, gone, nested, linked, escaped), sandbox.ExecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 1 {
		t.Errorf("the clear of a path that stayed exited %d, want 1", res.ExitCode)
	}
	for _, p := range []string{gone, nested} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the clear kept %s, listed after one that stayed or below a locked directory: %v", p, err)
		}
	}
	for _, p := range []string{stuck, filepath.Join(dir, "elsewhere", "linked"), filepath.Join(dir, "escaped", "out")} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("the clear removed %s, from a directory it may not write, through a link or a `..`: %v", p, err)
		}
	}
	for _, d := range []string{"elsewhere", "escaped"} {
		if fi, err := os.Stat(filepath.Join(dir, d)); err != nil || fi.Mode().Perm() != 0o500 {
			t.Errorf("the clear changed %s, which a link or a `..` reached: %v, %v", d, fi, err)
		}
	}
}

// A RUN CANNOT BREAK A LAUNCH OR A KEEP BY WHAT IT LEAVES WHERE ONE STAGES
// ITS FILES: a directory, with one inside it the box cannot enter, at Grok
// Build's standing instructions, Antigravity's staged run directory or a kept
// box's session digests is cleared ([clearLaunchFiles]), and the launch or
// keep goes on.
//
// Mutation: remove any of them plainly.
func TestARunCannotBreakALaunchByWhatItLeavesWhereItsHarnessIsStaged(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		at func(Paths) string
		do func(context.Context, sandbox.Sandbox, Paths) error
	}{
		"grok's standing instructions": {Paths.GrokRules, func(ctx context.Context, box sandbox.Sandbox, p Paths) error {
			return writeGrokRules(ctx, box, p.WorkDir(), p.GrokRules(), "rule")
		}},
		"antigravity's staged run": {Paths.AgyStage, func(ctx context.Context, box sandbox.Sandbox, p Paths) error {
			_, err := AntigravityCLI{}.agyStage(ctx, box, sandbox.RunRequest{Brief: "x", Model: "m"}, nil,
				sandbox.SteerWiring{}, p.AgyStage(), "n", p)
			return err
		}},
		"a kept box's session digests": {Paths.SessionDigests, func(ctx context.Context, box sandbox.Sandbox, _ Paths) error {
			return NewClaudeCode().ForgetSessions(ctx, box)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, box, _ := memoryBox(t)
			p := PathsFor(box)
			inner := filepath.Join(c.at(p), "inner")
			put(t, inner, "deep", "x\n")
			if err := os.Chmod(inner, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(inner, 0o700) })
			if err := c.do(t.Context(), box, p); err != nil {
				t.Fatalf("what a run left at %s broke it: %v", c.at(p), err)
			}
			if _, err := os.Lstat(inner); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the run's directory at %s stands: %v", inner, err)
			}
		})
	}
}

// A RUN CANNOT BREAK A TAKE OR A LAUNCH BY WHAT IT LEAVES IN THE BOX: a
// directory, with one inside it the box cannot enter, where the engine keeps
// its record, stages a read or leaves an artefact is removed before the next
// write, as is one in a work directory the run locked; a file the box cannot
// read is read as none, the stream as showing web use, which it may have
// hidden. The take, a kept box's revert, the artefacts' clear, the next launch
// and its take go on. Hermes stages the owners' read and keeps a setup.
//
// Mutations, each red: remove them plainly, or with no parent opened; fail on
// a record that will not read; write each staged read without removing what
// stands there; clear the artefacts plainly; read an unreadable stream or
// owner's file.
func TestARunCannotBreakATakeOrALaunchByWhatItLeavesInTheWorkDirectory(t *testing.T) {
	t.Parallel()
	manifest := func(p Paths) string { return p.HermesHome() + "/" + hermesSkillsDir + "/.bundled_manifest" }
	const dir, unreadable, locked = "dir", "unreadable", "locked"
	for _, c := range []struct {
		name   string
		hermes bool
		at     func(p Paths) string
		left   string
	}{
		{"the record", false, Paths.memoryLaunchRecord, dir},
		{"the listing", false, Paths.memoryListing, dir},
		{"the owners' read", true, Paths.memoryOwnerRead, dir},
		{"the setup's read", true, Paths.memorySetupRead, dir},
		{"the settings' read", false, Paths.memorySettingsRead, dir},
		{"the announcement", false, Paths.memoryAnnounced, dir},
		{"an artefact", false, Paths.Brief, dir},
		{"an unreadable stream", false, Paths.Stream, unreadable},
		{"an unreadable manifest", true, manifest, unreadable},
		{"a locked work directory", false, Paths.WorkDir, locked},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, box, dir := memoryBox(t)
			stored, made := cm+"a.md", sandbox.MemorySetup{}
			if c.hermes {
				var home string
				r, box, home = hermesMemoryBox(t)
				dir, stored, made = filepath.Join(home, "memories"), "memories/a.md", sandbox.MemorySetup{Made: true}
				put(t, home, "skills/from-setup/SKILL.md", hermesSkill("from-setup"))
			}
			ctx, paths := t.Context(), PathsFor(box)
			mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{{Path: stored, Content: "a\n"}}}
			first := launchMemory(t, r, box, mem, made)
			at := c.at(paths)
			switch c.left {
			case locked:
				if err := os.Chmod(at, 0o500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(at, 0o700) })
			case unreadable:
				if err := os.RemoveAll(at); err != nil {
					t.Fatal(err)
				}
				put(t, filepath.Dir(at), filepath.Base(at), "unread\n")
				if err := os.Chmod(at, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(at, 0o600) })
			default:
				if err := os.RemoveAll(at); err != nil {
					t.Fatal(err)
				}
				rel, err := filepath.Rel(paths.Home, at)
				if err != nil {
					t.Fatal(err)
				}
				lockedDir(t, paths.Home, rel+"/locked")
			}
			take, err := r.TakeMemory(ctx, box, nil, nil, true)
			switch {
			case err != nil:
				t.Errorf("the take failed: %v", err)
			case c.left == unreadable && !c.hermes && !take.Web:
				t.Errorf("a stream that will not read shows no web use")
			}
			next := sandbox.MemorySetup{}
			if c.hermes {
				if _, err := r.RevertSetup(ctx, box, first); err != nil {
					t.Errorf("the kept box's revert failed: %v", err)
				}
				next = sandbox.MemorySetup{From: first}
			}
			if _, err := r.ClearArtifacts(ctx, box); err != nil {
				t.Errorf("the artefacts' clear failed: %v", err)
			}
			if err := box.WriteFile(ctx, paths.Brief(), []byte("brief\n")); err != nil {
				t.Errorf("Start could not write its brief after the clear: %v", err)
			}
			launchMemory(t, r, box, mem, next)
			if readBoxFile(dir, "a.md") != "a\n" {
				t.Errorf("the launch did not restore the seat's memory")
			}
			if _, err := r.TakeMemory(ctx, box, nil, nil, true); err != nil {
				t.Errorf("the take after the launch failed: %v", err)
			}
		})
	}
}

// A SCOPE THE TAKE CANNOT LIST WHOLE IS UNLISTED, NEVER THE TAKE'S FAILURE: a
// run that left a directory it cannot enter in one scope has that scope named
// [executorkeep.LeftUnlisted] and the others taken as ever.
//
// Mutation, red: fail the listing on find's failure.
func TestAScopeTheTakeCannotListIsUnlisted(t *testing.T) {
	t.Parallel()
	r, box, dir := memoryBox(t)
	paths := PathsFor(box)
	launchClaudeMemory(t, r, box, &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{
		{Path: cm + "a.md", Content: "a\n"},
		{Path: claudeUserAgentStored + "/r/MEMORY.md", Content: "r\n"},
	}})
	rel, err := filepath.Rel(paths.Home, dir)
	if err != nil {
		t.Fatal(err)
	}
	lockedDir(t, paths.Home, rel+"/locked")
	put(t, paths.Home, ".claude/agent-memory/r/MEMORY.md", "r, changed\n")
	take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
	if err != nil {
		t.Fatalf("the take failed: %v", err)
	}
	var taken []string
	for _, ch := range take.Changes {
		taken = append(taken, ch.Path)
	}
	switch {
	case leftByPath(take)[claudeAutoMemoryStored] != executorkeep.LeftUnlisted:
		t.Errorf("the scope is named %v, want %q", take.LeftOut, executorkeep.LeftUnlisted)
	case !slices.Contains(taken, claudeUserAgentStored+"/r/MEMORY.md"):
		t.Errorf("the other scope was not taken: %v", taken)
	}
}

// A FILE SCOPE IS ONE FILE AT EVERY SITE, never a directory ([memoryScope.File]):
// a listing reads its path alone, never a sibling, and reads a directory or a
// link there as no file, never walking or following it; a clear removes a
// link there and leaves its target, and leaves a directory standing whole, the
// scope then neither restored nor taken; a restore writes the file in place of
// a link the clear removed; a take names a link the run left there, never
// reading its target or taking the file as removed.
//
// Mutations, each red: list a file scope as a directory; clear it with
// `rm -rf`; mkdir its path at the restore; let it hold the paths under it.
func TestAFileScopeIsOneFileAtEverySite(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	// THE LISTING: the file read, its sibling not; a directory or a link unread.
	_, box, _ := memoryBox(t)
	paths := PathsFor(box)
	row := memoryStore{State: memoryOn, Root: func(p Paths) string { return p.Home },
		Scopes: []memoryScope{{Dir: "state/meta.json", Kind: executorkeep.FileMemory, File: true},
			{Dir: "state/dir.json", Kind: executorkeep.FileMemory, File: true},
			{Dir: "state/link.json", Kind: executorkeep.FileMemory, File: true}}}
	put(t, paths.Home, "state/meta.json", "{}\n")
	put(t, paths.Home, "state/meta.json.lock", "SIBLING\n")
	put(t, paths.Home, "state/dir.json/inner", "INSIDE-A-DIRECTORY\n")
	put(t, paths.Home, "outside.json", "THE-LINKS-TARGET\n")
	if err := os.Symlink(filepath.Join(paths.Home, "outside.json"), filepath.Join(paths.Home, "state/link.json")); err != nil {
		t.Fatal(err)
	}
	read, err := listMemory(ctx, box, paths, row, nil, nil)
	if err != nil || len(read.unlisted) != 0 {
		t.Fatalf("listMemory: %v, unlisted %v", err, read.unlisted)
	}
	if len(read.files) != 1 || read.files["state/meta.json"] != "{}\n" {
		t.Errorf("the listing read %v, want the file scope's one file", keysOf(read.files))
	}
	if !slices.Contains(read.unread, "state/dir.json") || !slices.Contains(read.unread, "state/link.json") {
		t.Errorf("the listing left unread %v, want the directory and the link at their scopes' paths", read.unread)
	}
	listing, err := os.ReadFile(paths.memoryListing())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"SIBLING", "INSIDE-A-DIRECTORY", "THE-LINKS-TARGET"} {
		if strings.Contains(string(listing), s) {
			t.Errorf("the listing read %s: a file scope is its one path, never walked or followed", s)
		}
	}
	if sc, in := row.scopeOf(paths, "state/dir.json/inner"); in {
		t.Errorf("a path under a file scope lies in scope %q: a file scope holds its one path", sc.Dir)
	}

	// THE CLEAR, THE RESTORE AND THE TAKE, on Qwen Code's user-memory-meta.json.
	mem := &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{{Path: qwenUserMeta, Content: `{"seat":1}`}}}
	req := sandbox.RunRequest{Memory: mem}
	r := NewQwenCode()
	_, dirBox, _ := memoryBox(t)
	dirPaths := PathsFor(dirBox)
	put(t, dirPaths.Home, qwenUserMeta+"/kept", "A-RUNS-DIRECTORY\n")
	setup, err := r.clearMemory(ctx, dirBox, dirPaths, req, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.restoreMemory(ctx, dirBox, dirPaths, req, setup); err != nil {
		t.Fatalf("restoreMemory over a directory at a file scope: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dirPaths.Home, qwenUserMeta, "kept")); err != nil ||
		string(got) != "A-RUNS-DIRECTORY\n" {
		t.Errorf("the directory at the file scope's path holds %q (%v): the clear emptied it", got, err)
	}
	take, err := r.TakeMemory(ctx, dirBox, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if why := leftByPath(take)[qwenUserMeta]; why != executorkeep.LeftPlaceUnusable || len(take.Changes) != 0 {
		t.Errorf("a take after a directory stood at the file scope names it %q and changes %v, want %q and none",
			why, keysOf(changesByPath(take)), executorkeep.LeftPlaceUnusable)
	}

	_, linkBox, _ := memoryBox(t)
	linkPaths := PathsFor(linkBox)
	target := filepath.Join(linkPaths.Home, "target.json")
	put(t, linkPaths.Home, "target.json", "THE-TARGET\n")
	at := filepath.Join(linkPaths.Home, qwenUserMeta)
	first := launchMemory(t, r, linkBox, req.Memory, sandbox.MemorySetup{Made: true})
	if err = os.Remove(at); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(target, at); err != nil { // the run's, no link of the setup's
		t.Fatal(err)
	}
	launchMemory(t, r, linkBox, req.Memory, sandbox.MemorySetup{From: first})
	if fi, err := os.Lstat(at); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("the file scope's path after the restore is %v (%v), want the seat's regular file", fi, err)
	}
	if got, _ := os.ReadFile(target); string(got) != "THE-TARGET\n" {
		t.Errorf("the link's target reads %q: the clear or the restore went through the link", got)
	}
	if err = os.Remove(at); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(target, at); err != nil {
		t.Fatal(err)
	}
	if take, err = r.TakeMemory(ctx, linkBox, nil, nil, true); err != nil {
		t.Fatal(err)
	}
	if why := leftByPath(take)[qwenUserMeta]; why != executorkeep.LeftStateFile || len(take.Changes) != 0 {
		t.Errorf("a take of a link the run left at the file scope names it %q and changes %v, want %q and none",
			why, keysOf(changesByPath(take)), executorkeep.LeftStateFile)
	}

	// The same link where the row declares no state file: named for being one.
	_, plainBox, _ := memoryBox(t)
	plainPaths := PathsFor(plainBox)
	if _, err = r.restoreRow(ctx, plainBox, plainPaths, sandbox.RunRequest{Memory: &sandbox.HarnessMemory{}},
		noSetup, row); err != nil {
		t.Fatal(err)
	}
	put(t, plainPaths.Home, "target.json", "THE-TARGET\n")
	at = filepath.Join(plainPaths.Home, "state/link.json")
	if err = os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(filepath.Join(plainPaths.Home, "target.json"), at); err != nil {
		t.Fatal(err)
	}
	if take, err = r.takeRow(ctx, plainBox, nil, nil, true, row, nil, ""); err != nil {
		t.Fatal(err)
	}
	if why := leftByPath(take)["state/link.json"]; why != executorkeep.LeftBadPath || len(take.Changes) != 0 {
		t.Errorf("a take of a link at a file scope of no state file names it %q and changes %v, want %q and none",
			why, keysOf(changesByPath(take)), executorkeep.LeftBadPath)
	}
}

// A TAKE CARRIES NO MORE THAN A SET MAY HOLD, WHAT ITS HARNESS LOADS FIRST: in
// path order alone an archived note would take the room of the index the
// harness reads, and a file it writes again from a store the room of one it does
// not, so that one is left out as rebuilt. What is past the text's bytes or the files is named over_set
// and carried nowhere, a skill whole; a store's bytes count against its own bound
// alone, and a removal, which frees room, against none.
//
// Mutations, each red: rank by path alone; count a store's bytes with the
// text's; count a removal; keep a skill's files that fit; count those of one left out;
// know a skill by the files the run changed alone; name what is beside the changes
// before the bound; leave the bound out of the take.
func TestATakeIsBoundedAsASetIsLoadedFilesFirst(t *testing.T) {
	t.Parallel()
	of := func(p string, size int64, with func(*executorkeep.FileChange)) executorkeep.FileChange {
		c := executorkeep.FileChange{Path: p, Digest: "d-" + p, Size: size}
		if with != nil {
			with(&c)
		}
		return c
	}
	unloaded := func(c *executorkeep.FileChange) { c.Unloaded = true }
	store := func(c *executorkeep.FileChange) { c.Binary = true }
	half := int64(executorkeep.HarnessSetMaxBytes / 2)
	got := boundTake(sandbox.MemoryTake{
		Changes: []executorkeep.FileChange{of("a-archived.md", half, unloaded), of("b.md", half, nil),
			of("c.md", half, nil), of("d.sqlite", 3*half, store), {Path: "e-gone.md"}},
		Stores: map[string]*sandbox.HarnessStore{"d.sqlite": {Size: 3 * half}}}, nil)
	if paths := slices.Sorted(maps.Keys(changesByPath(got))); !slices.Equal(paths, []string{"b.md", "c.md",
		"d.sqlite", "e-gone.md"}) || got.Stores["d.sqlite"] == nil {
		t.Errorf("the take carries %v with stores %v, want every loaded file, the store and the removal", paths,
			got.Stores)
	}
	if left := leftByPath(got); len(left) != 1 || left["a-archived.md"] != executorkeep.LeftOverSet {
		t.Errorf("the take leaves %v out, want the archived note alone over the set's bound", left)
	}

	var many sandbox.MemoryTake
	for i := range executorkeep.HarnessSetMaxFiles + 1 {
		many.Changes = append(many.Changes, of(fmt.Sprintf("%04d.md", i), 1, nil), executorkeep.FileChange{
			Path: fmt.Sprintf("gone-%04d.md", i)})
	}
	last := fmt.Sprintf("%04d.md", executorkeep.HarnessSetMaxFiles)
	if got = boundTake(many, nil); len(got.Changes) != 2*executorkeep.HarnessSetMaxFiles+1 ||
		!maps.Equal(leftByPath(got), map[string]executorkeep.LeftOutReason{last: executorkeep.LeftOverSet}) {
		t.Errorf("a take of one file too many carries %d changes and leaves %v out, want %s alone", len(got.Changes),
			got.LeftOut.Files, last)
	}

	again := sandbox.MemoryTake{Changes: many.Changes, Together: []executorkeep.Together{{Path: "z.sqlite",
		With: []string{"0002.md", "0003.md"}, Again: []string{"0003.md"}}}}
	if got = boundTake(again, nil); !maps.Equal(leftByPath(got),
		map[string]executorkeep.LeftOutReason{"0003.md": executorkeep.LeftRebuilt}) {
		t.Errorf("a take of one file too many leaves %v out, want the one its harness writes again", got.LeftOut.Files)
	}

	many.Changes = append(many.Changes, of("z.sqlite", 1, store))
	first := fmt.Sprintf("%04d.md", executorkeep.HarnessSetMaxFiles-1)
	if got = boundTake(many, nil); !maps.Equal(leftByPath(got), map[string]executorkeep.LeftOutReason{
		first: executorkeep.LeftOverSet, last: executorkeep.LeftOverSet}) {
		t.Errorf("a take with a store and two files too many leaves %v out, want %s and %s, never the store",
			got.LeftOut.Files, first, last)
	}

	skill := func(c *executorkeep.FileChange) { c.Kind = executorkeep.FileSkill }
	got = boundTake(sandbox.MemoryTake{Changes: []executorkeep.FileChange{of("skills/a/b.md", half, skill),
		of("skills/a/c.md", half, skill), of("skills/b/SKILL.md", half, skill), of("skills/b/d.md", 1, skill)}},
		map[string]string{"skills/a/SKILL.md": "given-page", "skills/b/run.sh": "given-run"})
	if paths := slices.Sorted(maps.Keys(changesByPath(got))); !slices.Equal(paths, []string{"skills/b/SKILL.md", "skills/b/d.md"}) ||
		!maps.Equal(leftByPath(got), map[string]executorkeep.LeftOutReason{"skills/a/b.md": executorkeep.LeftOverSet,
			"skills/a/c.md": executorkeep.LeftOverSet}) {
		t.Errorf("the take carries %v and leaves %v out, want the skill that fits, and nothing of the other", paths, leftByPath(got))
	}
	if !maps.Equal(got.Beside, map[string]string{"skills/b/run.sh": "given-run"}) {
		t.Errorf("beside the skills' changes the take names %v, want the kept one's file alone", got.Beside)
	}

	r, box, dir := memoryBox(t)
	launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
	for _, name := range []string{"a.md", "b.md", "c.md"} {
		put(t, dir, name, strings.Repeat("x", int(half)))
	}
	take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if left := leftByPath(take); len(take.Changes) != 2 || left[cm+"c.md"] != executorkeep.LeftOverSet {
		t.Errorf("a take of three files of half the set each carries %d and leaves %v out, want c.md over the set",
			len(take.Changes), left)
	}
}

// A RUNNER NAMES WHERE ITS HARNESS KEEPS THE SEAT'S MEMORY AS THE SET DOES: a
// directory filed under a box's key by its token, never a key, since no box
// need be read to name it; and nothing for a harness that carries none.
//
// Mutation: name a keyed scope by its bare directory, or answer a harness
// whose memory is off.
func TestAMemorysPlacesAreTheSetsOwn(t *testing.T) {
	t.Parallel()
	keyed := false
	for _, h := range Registered() {
		name := h.Name()
		row, places := harnessMemory[name], (&Runner{harness: h}).MemoryPlaces()
		if row.State != memoryOn {
			if places != nil {
				t.Errorf("%s carries no memory and names %v", name, places)
			}
			continue
		}
		if len(places) != len(row.Scopes) || len(places) == 0 {
			t.Errorf("%s names %d places of its %d scopes", name, len(places), len(row.Scopes))
			continue
		}
		for i, s := range row.Scopes {
			if s.Key != nil {
				keyed = true
				if !strings.HasSuffix(places[i], "/"+memoryKeyToken) {
					t.Errorf("%s names its keyed directory %q, want its token's", name, places[i])
				}
			}
			if !executorkeep.ValidHarnessPath(places[i]) {
				t.Errorf("%s names %q, which no set could hold", name, places[i])
			}
		}
	}
	if !keyed {
		t.Error("no harness's memory is keyed any more: this holds nothing of the token")
	}
}
