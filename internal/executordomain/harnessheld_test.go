package executordomain_test

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
)

// skillFile is a skill file's change from base to captured, nil for none.
func skillFile(path string, base, captured *string) executorkeep.FileChange {
	c := memory(path, base, captured)
	c.Kind = executorkeep.FileSkill
	return c
}

// beside is turn t naming what its box was given of the skills it changes and
// left as given, content by path.
func beside(t executordomain.HarnessTurn, given map[string]string) executordomain.HarnessTurn {
	t.Beside = map[string]string{}
	for path, content := range given {
		t.Beside[path] = executorkeep.FileDigest(content)
	}
	return t
}

// leaving is turn t whose take left path out for why.
func leaving(t executordomain.HarnessTurn, path string, why executorkeep.LeftOutReason) executordomain.HarnessTurn {
	t.LeftOut.Add(path, why)
	return t
}

// byPath is files sorted by path, then why.
func byPath(files []executorkeep.LeftOut) []executorkeep.LeftOut {
	return slices.SortedFunc(slices.Values(files), func(a, b executorkeep.LeftOut) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), strings.Compare(string(a.Why), string(b.Why)))
	})
}

// A TURN'S CHANGE IS JUDGED AS ONE WHERE ITS FILES HANG TOGETHER: what it
// removed stands, named removal_held, where a file it changed was not kept; an
// index's line stands with its file; and a skill stands whole where any file of
// it met another's change ([harnessPlanner]).
//
// Mutations, each red: hold no removal; hold no entry; hold for every reason;
// hold for a removal left out; hold for no naming of a take's; take a standing
// file's line; write the turn's line over it; judge a skill's files alone; read
// no file beside the turn's; pass a file another added; split a skill an older
// build does not say the rest of; hold for a state file; record a skill whose
// removal is held as archived; hold nothing for a merge past its bound; hold for a
// file of the harness's configuration, whether the take or the writer left it out.
func TestATurnsChangeIsJudgedAsOneWhereItsFilesHangTogether(t *testing.T) {
	t.Parallel()
	const (
		x, y, idx     = "memory/x.md", "memory/y.md", "MEMORY.md"
		page, script  = "skills/deploy/SKILL.md", "skills/deploy/run.sh"
		ref           = "skills/deploy/ref.md"
		usage         = "skills/.usage.json"
		notes         = "memories/MEMORY.md"
		xLine, yLine  = "- memory/x.md about x\n", "- memory/y.md about y\n"
		theirs, moved = "x, by another", "x, and y's text"
	)
	entries := func(base, captured *string) executorkeep.FileChange {
		return change(notes, executorkeep.HermesMemoryEntries, base, captured)
	}
	records := func(base, captured *string) executorkeep.FileChange {
		c := change(usage, executorkeep.HermesSkillUsage, base, captured)
		c.Kind = executorkeep.FileSkill
		return c
	}
	const dream = "projects/p/dream-baseline.json"
	state := func(base, captured *string) executorkeep.FileChange {
		c := memory(dream, base, captured)
		c.StateFile = true
		return c
	}
	const agent = ".claude/agents/review.md"
	config := func(base, captured *string) executorkeep.FileChange {
		c := memory(agent, base, captured)
		c.Kind = executorkeep.FileConfig
		return c
	}
	turn := func(files ...executorkeep.FileChange) executordomain.HarnessTurn {
		t := turnOf(newTurnID(), files...)
		t.Beside = executorkeep.SkillFilesBeside(nil, files)
		return t
	}
	// At a file's bound alone, and past it with any entry another added.
	full := "one\n§\n" + strings.Repeat("m", executorkeep.HarnessFileMaxBytes-len("one\n§\n"))
	two := turn(memory(x, nil, some("x")), memory(y, nil, some("y")), index(nil, some(xLine+yLine)))
	deploy := turn(skillFile(page, nil, some("page")), skillFile(script, nil, some("script")))
	met := func(path string, size int) executorkeep.LeftOut {
		return executorkeep.LeftOut{Path: path, Why: executorkeep.LeftChangedMeanwhile, Size: int64(size)}
	}
	held := func(path string) executorkeep.LeftOut {
		return executorkeep.LeftOut{Path: path, Why: executorkeep.LeftRemovalHeld}
	}
	unconfigured := func(t executordomain.HarnessTurn, why executorkeep.LeftOutReason) executordomain.HarnessTurn {
		t.LeftOut.Name(config(nil, some("mine")).Left(why, 0))
		return t
	}
	for _, c := range []struct {
		name   string
		stored []executordomain.HarnessTurn
		last   executordomain.HarnessTurn
		want   map[string]string // every file the set then holds
		left   []executorkeep.LeftOut
	}{
		{name: "text moved into a file another changed",
			stored: []executordomain.HarnessTurn{two, turn(memory(x, some("x"), some(theirs)))},
			last: turn(memory(x, some("x"), some(moved)), memory(y, some("y"), nil),
				index(some(xLine+yLine), some(xLine))),
			want: map[string]string{x: theirs, y: "y", idx: xLine + yLine}, left: []executorkeep.LeftOut{met(x, len(moved)), held(y)}},
		{name: "text moved into a file that landed", stored: []executordomain.HarnessTurn{two},
			last: turn(memory(x, some("x"), some(moved)), memory(y, some("y"), nil),
				index(some(xLine+yLine), some(xLine))),
			want: map[string]string{x: moved, idx: xLine}},
		{name: "text moved into a file the take left out", stored: []executordomain.HarnessTurn{two},
			last: leaving(turn(memory(y, some("y"), nil)), x, executorkeep.LeftTooLarge),
			want: map[string]string{x: "x", y: "y", idx: xLine + yLine},
			left: []executorkeep.LeftOut{{Path: x, Why: executorkeep.LeftTooLarge}, held(y)}},
		{name: "a removal beside another working directory's memory", stored: []executordomain.HarnessTurn{two},
			last: leaving(turn(memory(y, some("y"), nil)), "projects/-elsewhere", executorkeep.LeftOtherKey),
			want: map[string]string{x: "x", idx: xLine},
			left: []executorkeep.LeftOut{{Path: "projects/-elsewhere", Why: executorkeep.LeftOtherKey}}},
		{name: "two files removed, one changed meanwhile",
			stored: []executordomain.HarnessTurn{two, turn(memory(x, some("x"), some(theirs)))},
			last:   turn(memory(x, some("x"), nil), memory(y, some("y"), nil), index(some(xLine+yLine), nil)),
			want:   map[string]string{x: theirs, idx: xLine}, left: []executorkeep.LeftOut{met(x, len(theirs))}},
		{name: "one file made by both, each with its line",
			stored: []executordomain.HarnessTurn{turn(memory(x, nil, some(theirs)), index(nil, some("- memory/x.md theirs\n")))},
			last:   turn(memory(x, nil, some("x")), index(nil, some(xLine))),
			want:   map[string]string{x: theirs, idx: "- memory/x.md theirs\n"}, left: []executorkeep.LeftOut{met(x, 1)}},
		{name: "one file made by both, the first with no line",
			stored: []executordomain.HarnessTurn{turn(memory(x, nil, some(theirs)), index(nil, some(yLine)))},
			last:   turn(memory(x, nil, some("x")), index(nil, some(xLine))),
			want:   map[string]string{x: theirs, idx: yLine}, left: []executorkeep.LeftOut{met(x, 1)}},
		{name: "a line alone taken out", stored: []executordomain.HarnessTurn{two},
			last: turn(index(some(xLine+yLine), some(xLine))),
			want: map[string]string{x: "x", y: "y", idx: xLine}},
		{name: "a line alone taken out beside a file left out", stored: []executordomain.HarnessTurn{two},
			last: leaving(turn(index(some(xLine+yLine), some(xLine))), "memory/z.md", executorkeep.LeftNotText),
			want: map[string]string{x: "x", y: "y", idx: xLine + yLine},
			left: []executorkeep.LeftOut{held(idx), {Path: "memory/z.md", Why: executorkeep.LeftNotText}}},
		{name: "text moved into a file the plan leaves out for its path", stored: []executordomain.HarnessTurn{two},
			last: turn(memory("../z.md", nil, some("moved")), memory(y, some("y"), nil)),
			want: map[string]string{x: "x", y: "y", idx: xLine + yLine},
			left: []executorkeep.LeftOut{{Path: "../z.md", Why: executorkeep.LeftBadPath}, held(y)}},
		{name: "text moved into a file that is not text", stored: []executordomain.HarnessTurn{two},
			last: turn(memory("memory/z.md", nil, some("moved\xff")), memory(y, some("y"), nil)),
			want: map[string]string{x: "x", y: "y", idx: xLine + yLine},
			left: []executorkeep.LeftOut{held(y), {Path: "memory/z.md", Why: executorkeep.LeftNotText}}},
		{name: "text moved into a file past its bound", stored: []executordomain.HarnessTurn{two},
			last: turn(memory("memory/z.md", nil, some(strings.Repeat("z", executorkeep.HarnessFileMaxBytes+1))),
				memory(y, some("y"), nil)),
			want: map[string]string{x: "x", y: "y", idx: xLine + yLine},
			left: []executorkeep.LeftOut{held(y), {Path: "memory/z.md", Why: executorkeep.LeftTooLarge}}},
		{name: "text moved into a file merged past its bound",
			stored: []executordomain.HarnessTurn{two, turn(entries(nil, some("one"))),
				turn(entries(some("one"), some("one\n§\ntheirs")))},
			last: turn(entries(some("one"), some(full)), memory(y, some("y"), nil)),
			want: map[string]string{x: "x", y: "y", idx: xLine + yLine, notes: "one\n§\ntheirs"},
			left: []executorkeep.LeftOut{{Path: notes, Why: executorkeep.LeftTooLarge}, held(y)}},
		{name: "a note removed beside a state file another changed",
			stored: []executordomain.HarnessTurn{turn(state(nil, some("1")), memory(y, nil, some("y"))),
				turn(state(some("1"), some("2")))},
			last: turn(state(some("1"), some("3")), memory(y, some("y"), nil)),
			want: map[string]string{dream: "2"},
			left: []executorkeep.LeftOut{{Path: dream, Why: executorkeep.LeftStateFile}}},
		{name: "a note removed beside configuration the take left out", stored: []executordomain.HarnessTurn{two},
			last: unconfigured(turn(memory(y, some("y"), nil)), executorkeep.LeftHoldsSecret),
			want: map[string]string{x: "x", idx: xLine},
			left: []executorkeep.LeftOut{{Path: agent, Why: executorkeep.LeftHoldsSecret, Config: true}}},
		{name: "a note removed beside configuration another changed",
			stored: []executordomain.HarnessTurn{two, turn(config(nil, some("1"))), turn(config(some("1"), some("theirs")))},
			last:   turn(config(some("1"), some("mine")), memory(y, some("y"), nil)),
			want:   map[string]string{x: "x", idx: xLine, agent: "theirs"},
			left: []executorkeep.LeftOut{{Path: agent, Why: executorkeep.LeftChangedMeanwhile, Size: int64(len("mine")),
				Config: true}}},
		{name: "a note removed beside configuration that is not text", stored: []executordomain.HarnessTurn{two},
			last: turn(config(nil, some("mine\xff")), memory(y, some("y"), nil)),
			want: map[string]string{x: "x", idx: xLine},
			left: []executorkeep.LeftOut{{Path: agent, Why: executorkeep.LeftNotText, Config: true}}},
		{name: "configuration removed beside a note left out",
			stored: []executordomain.HarnessTurn{two, turn(config(nil, some("1")))},
			last:   leaving(turn(config(some("1"), nil)), "memory/z.md", executorkeep.LeftNotText),
			want:   map[string]string{x: "x", y: "y", idx: xLine + yLine, agent: "1"},
			left: []executorkeep.LeftOut{{Path: agent, Why: executorkeep.LeftRemovalHeld, Config: true},
				{Path: "memory/z.md", Why: executorkeep.LeftNotText}}},
		{name: "a skill archived, its removal held",
			stored: []executordomain.HarnessTurn{deploy, turn(records(nil, some(usageOf(1, "deploy", "review"))))},
			last: leaving(turn(skillFile(page, some("page"), nil), skillFile(script, some("script"), nil),
				records(some(usageOf(1, "deploy", "review")), some(usageOf(2, "deploy", "review")))),
				"skills/.archive/deploy/SKILL.md", executorkeep.LeftTooLarge),
			want: map[string]string{page: "page", script: "script",
				usage: strings.Replace(usageOf(2, "deploy", "review"), `"note": "nn"`, `"note": "n"`, 1)},
			left: []executorkeep.LeftOut{{Path: "skills/.archive/deploy/SKILL.md", Why: executorkeep.LeftTooLarge},
				held(page), held(script)}},
		{name: "an entry moved, another reworded, beside a file left out",
			stored: []executordomain.HarnessTurn{turn(entries(nil, some("one\n§\ntwo\n§\nthree")))},
			last: leaving(turn(entries(some("one\n§\ntwo\n§\nthree"), some("one\n§\nthree, reworded"))), page,
				executorkeep.LeftDelivered),
			want: map[string]string{notes: "one\n§\ntwo\n§\nthree\n§\nthree, reworded"},
			left: []executorkeep.LeftOut{held(notes), {Path: page, Why: executorkeep.LeftDelivered}}},
		{name: "a skill deleted, its page changed meanwhile",
			stored: []executordomain.HarnessTurn{deploy, turn(records(nil, some(usageOf(1, "deploy", "review")))),
				beside(turn(skillFile(page, some("page"), some("their page"))), map[string]string{script: "script"})},
			last: turn(skillFile(page, some("page"), nil), skillFile(script, some("script"), nil),
				records(some(usageOf(1, "deploy", "review")), some(usageOf(1, "review")))),
			want: map[string]string{page: "their page", script: "script", usage: usageOf(1, "deploy", "review")},
			left: []executorkeep.LeftOut{met(page, len("their page")), met(script, len("script"))}},
		{name: "a skill deleted, a file added to it meanwhile",
			stored: []executordomain.HarnessTurn{deploy, beside(turn(skillFile(ref, nil, some("ref"))),
				map[string]string{page: "page", script: "script"})},
			last: turn(skillFile(page, some("page"), nil), skillFile(script, some("script"), nil)),
			want: map[string]string{page: "page", script: "script", ref: "ref"},
			left: []executorkeep.LeftOut{met(page, len("page")), met(script, len("script"))}},
		{name: "a skill changed whole, its page changed meanwhile",
			stored: []executordomain.HarnessTurn{deploy, beside(turn(skillFile(page, some("page"), some("their page"))),
				map[string]string{script: "script"})},
			last: turn(skillFile(page, some("page"), some("my page")), skillFile(script, some("script"), some("my script")),
				skillFile(ref, nil, some("ref"))),
			want: map[string]string{page: "their page", script: "script"},
			left: []executorkeep.LeftOut{met(page, len("my page")), met(ref, len("ref")), met(script, len("my script"))}},
		{name: "a skill's page changed, its script changed meanwhile",
			stored: []executordomain.HarnessTurn{deploy, beside(turn(skillFile(script, some("script"), some("their script"))),
				map[string]string{page: "page"})},
			last: beside(turn(skillFile(page, some("page"), some("my page"))), map[string]string{script: "script"}),
			want: map[string]string{page: "page", script: "their script"},
			left: []executorkeep.LeftOut{met(page, len("my page"))}},
		{name: "a file added to a skill deleted meanwhile",
			stored: []executordomain.HarnessTurn{deploy,
				turn(skillFile(page, some("page"), nil), skillFile(script, some("script"), nil))},
			last: beside(turn(skillFile(ref, nil, some("ref"))), map[string]string{page: "page", script: "script"}),
			want: map[string]string{}, left: []executorkeep.LeftOut{met(ref, len("ref"))}},
		{name: "a skill's page changed by an older build, its script changed meanwhile",
			stored: []executordomain.HarnessTurn{deploy, beside(turn(skillFile(script, some("script"), some("their script"))),
				map[string]string{page: "page"})},
			last: turnOf(newTurnID(), skillFile(page, some("page"), some("my page"))),
			want: map[string]string{page: "my page", script: "their script"}},
		{name: "a skill changed beside another's own",
			stored: []executordomain.HarnessTurn{deploy, turn(skillFile("skills/review/SKILL.md", nil, some("review")))},
			last:   beside(turn(skillFile(page, some("page"), some("my page"))), map[string]string{script: "script"}),
			want:   map[string]string{page: "my page", script: "script", "skills/review/SKILL.md": "review"}},
	} {
		n := newWriteNode(t, openExecutorLog(t), "node-a")
		objects, _ := sessionStore(t, "k1")
		w := harnessWriter(t, n, objects)
		for _, s := range c.stored {
			if res := applyTurn(t, w, s); !res.LeftOut.Empty() {
				t.Fatalf("%s: the premise's turn left out %+v", c.name, res.LeftOut.Files)
			}
		}
		if res := applyTurn(t, w, c.last); !slices.Equal(byPath(res.LeftOut.Files), byPath(c.left)) {
			t.Errorf("%s: the apply left out %+v; want %+v", c.name, byPath(res.LeftOut.Files), byPath(c.left))
		}
		got := map[string]string{}
		for _, f := range harnessSet(t, n).Files {
			got[f.Path] = f.Content
		}
		if !mapsEqual(got, c.want) {
			t.Errorf("%s: the set holds %q; want %q", c.name, got, c.want)
		}
	}
}

// A REMOVAL HELD TAKES ITS ROOM BACK: files the set had no room for even with
// the removal's hold it, and the turn is planned again with the removed file
// counted, so what fitted in its room alone is left out too (over_set), what
// still fits is kept, and the set stays within its bound. A removed file its
// harness never loads stands as well: no newer file evicts it.
//
// Mutations, each red: judge the bound once, the removal's room freed; evict a
// file whose removal is held.
func TestARemovalHeldTakesItsRoomBack(t *testing.T) {
	t.Parallel()
	part := func(kib int) *string { return some(strings.Repeat("p", kib<<10)) }
	big, small := part(1000), part(1)
	for _, unloaded := range []bool{false, true} {
		n := newWriteNode(t, openExecutorLog(t), "node-a")
		objects, _ := sessionStore(t, "k1")
		w := harnessWriter(t, n, objects)
		old, gone := memory("memory/old.md", nil, big), memory("memory/old.md", big, nil)
		old.Unloaded, gone.Unloaded = unloaded, unloaded
		applyTurn(t, w, turnOf(newTurnID(), old, memory("memory/kept.md", nil, part(500))))
		res := applyTurn(t, w, turnOf(newTurnID(), gone, memory("memory/a.md", nil, big),
			memory("memory/b.md", nil, big), memory("memory/c.md", nil, small)))
		want := []executorkeep.LeftOut{{Path: "memory/a.md", Why: executorkeep.LeftOverSet},
			{Path: "memory/b.md", Why: executorkeep.LeftOverSet}, {Path: "memory/old.md", Why: executorkeep.LeftRemovalHeld}}
		if !slices.Equal(byPath(res.LeftOut.Files), want) {
			t.Errorf("unloaded %v: the apply left out %+v; want %+v", unloaded, byPath(res.LeftOut.Files), want)
		}
		var paths []string
		set := harnessSet(t, n)
		for _, f := range set.Files {
			paths = append(paths, f.Path)
		}
		slices.Sort(paths)
		if want := []string{"memory/c.md", "memory/kept.md", "memory/old.md"}; !slices.Equal(paths, want) ||
			set.Bytes() > executorkeep.HarnessSetMaxBytes {
			t.Errorf("unloaded %v: the set holds %v in %d bytes; want %v within %d", unloaded, paths, set.Bytes(), want,
				int64(executorkeep.HarnessSetMaxBytes))
		}
	}
}

// A HARNESS'S CONFIGURATION LEAVES ITS SEAT'S NOTES HALF OF THE SET: a turn that fills its
// harness's folder keeps what fits in the other half, the rest named, and the note it removed
// goes all the same, so the next turn's notes land. In a turn with more than the whole set
// holds, what is left out is configuration, though its paths come first.
//
// Mutations, each red: let configuration fill the set; rank it with the notes; hold the
// removal for what the bound left out of it.
func TestAHarnesssConfigurationLeavesItsNotesHalfTheSet(t *testing.T) {
	t.Parallel()
	const hooks, gone = ".claude/hooks/", "memory/gone.md"
	part := func(kib int) *string { return some(strings.Repeat("p", kib<<10)) }
	hook := func(name string, kib int) executorkeep.FileChange {
		c := memory(hooks+name, nil, part(kib))
		c.Kind = executorkeep.FileConfig
		return c
	}
	for name, c := range map[string]struct {
		turns [][]executorkeep.FileChange // after one that wrote gone
		left  string                      // what the first leaves out, and the second nothing
		want  []string
	}{
		"a folder filled, then a note": {
			turns: [][]executorkeep.FileChange{{hook("a.sh", 600), hook("b.sh", 600), hook("c.sh", 400), memory(gone, some("g"), nil)},
				{memory("memory/new.md", nil, part(1000))}},
			left: hooks + "b.sh", want: []string{hooks + "a.sh", hooks + "c.sh", "memory/new.md"}},
		"both past the set in one turn": {
			turns: [][]executorkeep.FileChange{{hook("a.sh", 900), memory("memory/big.md", nil, part(1000)),
				memory("memory/other.md", nil, part(200))}, {memory("memory/small.md", nil, part(1))}},
			left: hooks + "a.sh", want: []string{"memory/big.md", gone, "memory/other.md", "memory/small.md"}},
	} {
		n := newWriteNode(t, openExecutorLog(t), "node-a")
		objects, _ := sessionStore(t, "k1")
		w := harnessWriter(t, n, objects)
		applyTurn(t, w, turnOf(newTurnID(), memory(gone, nil, some("g"))))
		want := []executorkeep.LeftOut{{Path: c.left, Why: executorkeep.LeftOverSet, Config: true}}
		for _, files := range c.turns {
			if got := applyTurn(t, w, turnOf(newTurnID(), files...)).LeftOut.Files; !slices.Equal(got, want) {
				t.Errorf("%s: a turn left out %+v; want %+v", name, got, want)
			}
			want = nil
		}
		var kept []string
		for _, f := range harnessSet(t, n).Files {
			kept = append(kept, f.Path)
		}
		if slices.Sort(kept); !slices.Equal(kept, c.want) {
			t.Errorf("%s: the set holds %v; want %v", name, kept, c.want)
		}
	}
}

// A STATE FILE THE RECORD HAD NO ROOM FOR HOLDS NOTHING: it is left out as one
// (state_file), its facts no note's text, and the note the turn removed goes.
//
// Mutation: hold removals for whatever crowds the record.
func TestAStateFileThatCrowdsItsRecordHoldsNoRemoval(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	const gone = "memory/gone.md"
	applyTurn(t, w, turnOf(newTurnID(), memory(gone, nil, some("a note"))))
	var lines strings.Builder
	for i := range executorkeep.HarnessSetMaxEntries {
		fmt.Fprintf(&lines, "- t/%058d.md %s\n", i, strings.Repeat("n", 120))
	}
	state := index(nil, some(lines.String()))
	state.StateFile = true
	files := []executorkeep.FileChange{state, memory(gone, some("a note"), nil)}
	for i := range 60 {
		files = append(files, memory(fmt.Sprintf("memory/%s%03d.md", strings.Repeat("&", 240), i), nil, some("x")))
	}
	res := applyTurn(t, w, turnOf(newTurnID(), files...))
	if want := []executorkeep.LeftOut{{Path: state.Path, Why: executorkeep.LeftStateFile}}; !slices.Equal(res.LeftOut.Files, want) {
		t.Errorf("the apply left out %+v; want %+v", res.LeftOut.Files, want)
	}
	if _, ok := fileIn(harnessSet(t, n), gone); ok {
		t.Error("the note the turn removed is still kept")
	}
}

// FILES BESIDE A CAPTURE'S CHANGES ARE HELD TO WHAT A CAPTURE NAMES THERE: at
// most a set's files, each at a path, with a digest, in a skill the capture
// changes and not one of its changes. Mutation: drop any of the checks.
func TestFilesBesideACaptureAreHeldToWhatACaptureNames(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	const page = "skills/deploy/SKILL.md"
	digest := executorkeep.FileDigest("x")
	many := map[string]string{}
	for i := range executorkeep.HarnessSetMaxFiles + 1 {
		many[fmt.Sprintf("skills/deploy/%d.md", i)] = digest
	}
	for name, given := range map[string]map[string]string{"past a set's files": many,
		"of no digest":        {"skills/deploy/run.sh": "none"},
		"at no path":          {"skills/deploy/" + strings.Repeat("p", executorkeep.HarnessPathMaxBytes): digest},
		"of another skill":    {"skills/review/SKILL.md": digest},
		"among its changes":   {page: digest},
		"that are no skill's": {"memory/x.md": digest}} {
		turn := turnOf(newTurnID(), skillFile(page, nil, some("page")))
		turn.Beside = given
		if _, err := w.ApplyHarnessTurn(t.Context(), engineCall(), turn); !errors.Is(err, executordomain.ErrInvalid) {
			t.Errorf("a capture naming files beside it %s answered %v; want it refused", name, err)
		}
	}
}

// A CAPTURE NAMING SIXTEEN PLACES LEFT OUT AND THEN A FILE HOLDS WHAT IT
// REMOVED: the file is named past the bound, so the writer knows of it.
// Mutation: count the seventeenth alone.
func TestAFileLeftOutPastTheNamedStillHoldsRemovals(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	applyTurn(t, w, turnOf(newTurnID(), memory("memory/y.md", nil, some("y"))))
	turn := turnOf(newTurnID(), memory("memory/y.md", some("y"), nil))
	for i := range executorkeep.LeftOutNamedMax {
		turn = leaving(turn, fmt.Sprintf("projects/%d", i), executorkeep.LeftOtherKey)
	}
	applyTurn(t, w, leaving(turn, "memory/x.md", executorkeep.LeftTooLarge))
	if _, ok := fileIn(harnessSet(t, n), "memory/y.md"); !ok {
		t.Error("the removed file went, though a file the turn changed was not kept")
	}
}

// A STORE'S REMOVAL IS HELD AS A TEXT FILE'S IS: a store the turn removed while
// a file it changed was not kept stands as stored and is named. Mutation: judge
// a store's removal alone.
func TestAStoresRemovalIsHeldToo(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	const path = "memory/state.sqlite"
	content := storeBytes(1 << 10)
	applyTurn(t, w, turnOf(newTurnID(), storeChange(path, content, sealStore(t, objects, path, content))))
	gone := executorkeep.FileChange{Path: path, Kind: executorkeep.FileMemory, Format: executorkeep.WholeFile.Name(),
		Binary: true, Base: storeBase(content)}
	res := applyTurn(t, w, leaving(turnOf(newTurnID(), gone), "memory/x.md", executorkeep.LeftTooLarge))
	if _, ok := fileIn(harnessSet(t, n), path); !ok ||
		!slices.Contains(res.LeftOut.Files, executorkeep.LeftOut{Path: path, Why: executorkeep.LeftRemovalHeld}) {
		t.Errorf("the store is held %v and the apply left out %+v; want it held and named", ok, res.LeftOut.Files)
	}
}

// A STANDING SKILL WHOSE NAME CANNOT BE READ MAY BE ANY RECORD'S, so no record
// the turn removed goes: the record's skill may be the one that stands. The page
// is left out for a reason that holds no removal, so nothing else keeps them.
//
// Mutation: read an unknown name as another skill's.
func TestAStandingSkillOfNoReadableNameKeepsEveryRecord(t *testing.T) {
	t.Parallel()
	const page = "skills/deploy/SKILL.md"
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, backend := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	big := bigHermesSkillFile(page, "deploy")
	usage := func(base, captured *string) executorkeep.FileChange {
		c := change("skills/.usage.json", executorkeep.HermesSkillUsage, base, captured)
		c.Kind = executorkeep.FileSkill
		return c
	}
	both := some(usageOf(1, "deploy", "review"))
	applyTurn(t, w, turnOf(newTurnID(), big, usage(nil, both)))
	var names []string
	if err := backend.List(t.Context(), func(o objstore.Info) error {
		names = append(names, o.Name)
		return nil
	}); err != nil || len(names) == 0 {
		t.Fatalf("the page is in no object to lose (%v)", err)
	}
	if err := backend.DeleteBatch(t.Context(), names); err != nil {
		t.Fatal(err)
	}
	last := leaving(turnOf(newTurnID(), usage(both, some(usageOf(1, "review")))), page, executorkeep.LeftNeverCarried)
	last.Beside = executorkeep.SkillFilesBeside(nil, last.Files)
	applyTurn(t, w, last)
	for _, f := range harnessSet(t, n).Files {
		if f.Path == "skills/.usage.json" && f.Content != *both {
			t.Errorf("the records came to %q, want both kept", f.Content)
		}
	}
}
