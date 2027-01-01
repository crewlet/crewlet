package executorkeep

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"testing"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
)

// A LEDGER COUNTS EACH AUTHOR PAST THE NAMED ONCE, AND STOPS: an author read
// again changes nothing, one more is counted while it can still be told apart,
// and past TurnMoreAuthorsMax the count says "more than" that many and the
// ledger no longer changes, so its row is written no more.
//
// Mutations, each red: count each read past the named; keep counting past the
// stop; leave the count below the stop where the hashes ran out.
func TestALedgerCountsEachAuthorOnceAndStops(t *testing.T) {
	t.Parallel()
	seat := func(i int) provenance.Author {
		return provenance.Author{Kind: iam.ActorAgent, Seat: fmt.Sprintf("seat%d", i)}
	}
	var l AuthorLedger
	for i := range TurnAuthorsMax + 1 {
		if !l.Add(seat(i)) {
			t.Fatalf("author %d changed nothing", i)
		}
	}
	if l.Add(seat(TurnAuthorsMax)) || l.MoreAuthors != 1 {
		t.Fatalf("reading the first author past the named again changed the ledger to %d more", l.MoreAuthors)
	}
	for i := TurnAuthorsMax + 1; i < TurnAuthorsMax+TurnMoreAuthorsMax; i++ {
		l.Add(seat(i))
	}
	if l.MoreAuthors != TurnMoreAuthorsMax || l.MorePast() {
		t.Fatalf("the ledger counts %d more, want %d told apart", l.MoreAuthors, TurnMoreAuthorsMax)
	}
	if !l.Add(seat(TurnAuthorsMax+TurnMoreAuthorsMax)) || !l.MorePast() {
		t.Fatalf("an author past the hashes left the count at %d, want it past %d", l.MoreAuthors,
			TurnMoreAuthorsMax)
	}
	if l.Add(seat(1000)) || l.Add(seat(TurnAuthorsMax)) || l.MoreAuthors != TurnMoreAuthorsMax+1 {
		t.Errorf("a ledger past its stop changed to %d more", l.MoreAuthors)
	}
	if !l.Add(provenance.Author{Kind: iam.ActorHuman}) || !l.Outside {
		t.Error("an outside author past the stop was not said to be outside")
	}
}

// A LEDGER HOLDS ONLY WHAT A TAKE IS NOT REFUSED FOR: a writer whose seat no
// handle spells (a run's key) or whose kind no build names is held as what is left
// of it, so no name a read gives costs the turn its memory, and one nothing is left
// of is outside the company, which nothing can vouch against.
//
// Mutation: hold the writer as it came, or judge whether it is outside by the name
// that was dropped, and this goes red.
func TestALedgerHoldsOnlyWhatATakeIsNotRefusedFor(t *testing.T) {
	t.Parallel()
	const run = "engineer/01a2a5b3-f2b3-7e92-ae54-3fd8bdd203e1"
	for _, tc := range []struct {
		read    provenance.Author
		held    EntryAuthor
		outside bool
	}{
		{provenance.Author{Kind: iam.ActorAgent, Seat: "engineer"}, EntryAuthor{Kind: iam.ActorAgent, Seat: "engineer"},
			false},
		{provenance.Author{Kind: iam.ActorAgent, Seat: run}, EntryAuthor{Kind: iam.ActorAgent}, false},
		{provenance.Author{Kind: iam.ActorHuman, Seat: "Bo Lindqvist"}, EntryAuthor{Kind: iam.ActorHuman}, true},
		{provenance.Author{Kind: "robot", Seat: "engineer"}, EntryAuthor{Seat: "engineer"}, false},
		{provenance.Author{Kind: "robot", Seat: run}, EntryAuthor{}, true},
	} {
		got := NewTurnProvenance("turn-1", []provenance.Author{tc.read}, false)
		if err := got.Validate(); err != nil {
			t.Errorf("a turn that read %+v keeps no memory: %v", tc.read, err)
		}
		if !slices.Equal(got.Authors, []EntryAuthor{tc.held}) || got.Outside != tc.outside {
			t.Errorf("%+v is held as %+v, outside %v, want %+v, %v", tc.read, got.Authors, got.Outside, tc.held,
				tc.outside)
		}
	}
}

// A SKILL FILE BELONGS TO THE NEAREST DIRECTORY ABOVE IT THAT HOLDS A SKILL.md:
// a skill nested in a category is its own, a skill's SKILL.md is its own
// skill's, and a file with no SKILL.md above it belongs to none. The folder the skills
// stand in, or the archived ones, is no skill, whatever SKILL.md lies in it; one named as
// it, inside it, is.
//
// Mutation: take the farthest such directory, or start at the file's own path; let the
// folder be a skill, or OpenCode's other one, or the archive's; let no directory of its name be one.
func TestASkillFileBelongsToTheNearestSkillAboveIt(t *testing.T) {
	t.Parallel()
	kept := map[string]bool{"skills/deploy/SKILL.md": true, "skills/ops/SKILL.md": true,
		"skills/ops/release/SKILL.md": true, "SKILL.md": true, "skills/SKILL.md": true,
		"workspace/.qwen/skills/SKILL.md": true, "skills/skills/SKILL.md": true, ".qwen/archived-skills/SKILL.md": true,
		".qwen/archived-skills/old/SKILL.md": true, ".qwen/archived-skills/skills/SKILL.md": true,
		".opencode/skill/SKILL.md": true, ".opencode/skill/deploy/SKILL.md": true, ".opencode/skill/skill/SKILL.md": true}
	for _, c := range []struct{ path, dir string }{
		{"skills/deploy/scripts/go.sh", "skills/deploy"},
		{"skills/deploy/SKILL.md", "skills/deploy"},
		{"skills/ops/release/notes.md", "skills/ops/release"},
		{"skills/ops/runbook.md", "skills/ops"},
		{"skills/orphan/a.md", ""},
		{"skills/a.md", ""},
		{"skills/SKILL.md", ""},
		{"workspace/.qwen/skills/orphan/a.md", ""},
		{"skills/skills/a.md", "skills/skills"},
		{".qwen/archived-skills/orphan/a.md", ""},
		{".qwen/archived-skills/old/a.md", ".qwen/archived-skills/old"},
		{".qwen/archived-skills/skills/a.md", ".qwen/archived-skills/skills"},
		{".opencode/skill/orphan/a.md", ""},
		{".opencode/skill/deploy/a.md", ".opencode/skill/deploy"},
		{".opencode/skill/skill/a.md", ".opencode/skill/skill"},
		{"notes.md", ""},
	} {
		dir, ok := SkillDir(c.path, func(p string) bool { return kept[p] })
		if dir != c.dir || ok != (c.dir != "") {
			t.Errorf("%s belongs to (%q, %v), want %q", c.path, dir, ok, c.dir)
		}
	}
}

// EVERY REASON A FILE IS LEFT OUT FOR ANSWERS WHETHER IT HOLDS THE TURN'S
// REMOVALS, and is one of this build's: the constants are read out of their
// declaration, so a new one with no answer fails here. A newer build's holds.
//
// Mutations, each red: declare a reason and answer nothing for it; leave one
// out of LeftOutReasons; let an unknown reason hold nothing.
func TestEveryReasonAnswersWhetherItHoldsRemovals(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), "harnessfiles.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var declared []LeftOutReason
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		if typ, ok := spec.Type.(*ast.Ident); !ok || typ.Name != "LeftOutReason" {
			return true
		}
		for _, v := range spec.Values {
			lit, ok := v.(*ast.BasicLit)
			if !ok {
				t.Fatalf("%s is no literal", spec.Names[0].Name)
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatal(err)
			}
			declared = append(declared, LeftOutReason(s))
		}
		return true
	})
	if len(declared) == 0 {
		t.Fatal("no reason was read out of harnessfiles.go")
	}
	for _, r := range declared {
		if _, answered := leftOutHolds[r]; !answered || !r.Valid() {
			t.Errorf("reason %s answers whether it holds removals: %v; is among LeftOutReasons: %v", r, answered, r.Valid())
		}
	}
	if len(LeftOutReasons) != len(declared) || len(leftOutHolds) != len(declared) {
		t.Errorf("%d reasons are declared, %d listed and %d answered", len(declared), len(LeftOutReasons),
			len(leftOutHolds))
	}
	if !LeftOutReason("a newer build's").HoldsRemovals() {
		t.Error("a reason this build does not know holds nothing")
	}
}

// A STORE LEFT OUT IS NAMED WHATEVER CAME BEFORE IT, first, since what is kept with
// it goes by what became of it: past the bound the last named is counted in its
// place, or the one before where that alone holds the turn's removals, and a copy
// of the naming keeps its own.
//
// Mutations, each red: name it last; count it past the bound; count the one that
// holds the removals; or write it into the shared array.
func TestAStoreLeftOutIsNamedPastTheBound(t *testing.T) {
	t.Parallel()
	var l LeftOuts
	for i := range LeftOutNamedMax {
		l.Add(fmt.Sprintf("projects/%d", i), LeftOtherKey)
	}
	l.Add("memory/a.md", LeftTooLarge)
	before := l
	l.AddStore("memory.sqlite", LeftStoreRefused, 5)
	if len(l.Files) != LeftOutNamedMax || l.More != 2 || !l.HoldRemovals() ||
		l.Files[0] != (LeftOut{Path: "memory.sqlite", Why: LeftStoreRefused, Size: 5}) {
		t.Errorf("past the bound the naming is %+v, want the store first and the removals still held", l)
	}
	if before.More != 1 || before.Files[0].Path != "projects/0" || before.Files[LeftOutNamedMax-1].Path != "memory/a.md" {
		t.Errorf("the copy taken before is now %+v", before)
	}
}

// A FILE THAT HOLDS THE TURN'S REMOVALS IS NAMED WHATEVER CAME BEFORE IT: past
// the bound the first such takes a named one's place, the count unchanged, and
// a copy of the naming taken before keeps its own. Mutations, each red: count it
// alone; write it into the shared array.
func TestAFileHoldingRemovalsIsNamedPastTheBound(t *testing.T) {
	t.Parallel()
	var l LeftOuts
	for i := range LeftOutNamedMax {
		l.Add(fmt.Sprintf("projects/%d", i), LeftOtherKey)
	}
	before := l
	l.Add("memory/a.md", LeftTooLarge)
	l.Add("memory/b.md", LeftTooLarge)
	if !l.HoldRemovals() || len(l.Files) != LeftOutNamedMax || l.More != 2 ||
		!slices.Contains(l.Files, LeftOut{Path: "memory/a.md", Why: LeftTooLarge}) {
		t.Errorf("past the bound the naming is %+v", l)
	}
	if before.HoldRemovals() || before.More != 0 {
		t.Errorf("the copy taken before is now %+v", before)
	}
}

// NOTHING LEFT OUT OF A HARNESS'S CONFIGURATION HOLDS THE TURN'S REMOVALS, whatever for:
// a folder a program writes in may hold a picture or a log at every take, and a seat whose
// take always names one would never delete a note. Past the bound none takes a named one's
// place either. A file of any other kind goes by its reason.
//
// Mutations, each red: name a file without its kind's mark; let the reason alone decide;
// give a marked one a named one's place.
func TestNothingLeftOutOfTheConfigurationHoldsRemovals(t *testing.T) {
	t.Parallel()
	for _, why := range LeftOutReasons {
		for _, kind := range FileKinds {
			f := FileChange{Path: "a.md", Kind: kind}.Left(why, 3)
			if f.Holds() != (kind != FileConfig && why.HoldsRemovals()) || f.Path != "a.md" || f.Why != why || f.Size != 3 {
				t.Errorf("a %s file left out for %s is %+v, holding removals: %v", kind, why, f, f.Holds())
			}
		}
	}
	var l LeftOuts
	for i := range LeftOutNamedMax {
		l.Add(fmt.Sprintf("projects/%d", i), LeftOtherKey)
	}
	last := l.Files[LeftOutNamedMax-1]
	l.Name(FileChange{Path: ".claude/hooks/a.png", Kind: FileConfig}.Left(LeftNotText, 0))
	if l.HoldRemovals() || l.More != 1 || l.Files[LeftOutNamedMax-1] != last {
		t.Errorf("past the bound the naming is %+v, want %+v last and one more counted", l, last)
	}
}

// A SEAT'S NOTES KEEP ROOM IN ITS SET, whichever came first: its harness's configuration
// takes half at most, that and its skills three quarters, by files, bytes and keyed entries
// each, and its notes and instructions may fill all of it. A set already past a part, as one
// kept before that part was made smaller, takes every file the part is not of.
//
// Mutations, each red: let configuration, or skills, fill the set; count either's room apart
// from the other's; hold them by two of the three; hold a note, or a skill, to a part that is
// not its own; count what went out of the set as in it still.
func TestASeatsNotesKeepRoomInItsSet(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ half, quarter, more Room }{
		"files":   {Room{Files: HarnessSetMaxFiles / 2}, Room{Files: HarnessSetMaxFiles / 4}, Room{Files: 1}},
		"bytes":   {Room{Bytes: HarnessSetMaxBytes / 2}, Room{Bytes: HarnessSetMaxBytes / 4}, Room{Bytes: 1}},
		"entries": {Room{Entries: HarnessSetMaxEntries / 2}, Room{Entries: HarnessSetMaxEntries / 4}, Room{Entries: 1}},
	} {
		var set SetRoom
		fits := func(kind FileKind, of Room, want bool, where string) {
			t.Helper()
			if got := set.Fits(kind, of); got != want {
				t.Errorf("by its %s, a %s file of %+v fits %s: %v, want %v", name, kind, of, where, got, want)
			}
		}
		fits(FileConfig, c.half, true, "an empty set")
		set.Add(FileConfig, c.half, 1)
		fits(FileConfig, c.more, false, "beside half a set of configuration")
		fits(FileMemory, c.half, true, "beside half a set of configuration")
		fits(FileSkill, c.quarter, true, "beside half a set of configuration")
		set.Add(FileConfig, c.more, 1)
		fits(FileSkill, c.more, true, "beside more configuration than its part")
		set.Add(FileConfig, c.more, -1)
		set.Add(FileSkill, c.quarter, 1)
		fits(FileSkill, c.more, false, "beside three quarters of configuration and skills")
		set.Add(FileSkill, c.more, 1)
		fits(FileMemory, c.more, true, "beside more skills than their part")
		set.Add(FileSkill, c.more, -1)
		fits(FileInstructions, c.quarter, true, "beside three quarters of configuration and skills")
		set.Add(FileConfig, c.half, -1)
		fits(FileConfig, c.half, true, "where the configuration went")
		fits(FileSkill, c.half, true, "where the configuration went")
		set.Add(FileSkill, c.half, 1)
		fits(FileConfig, c.more, false, "beside three quarters of skills")
		set.Add(FileMemory, c.quarter, 1)
		fits(FileMemory, c.more, false, "a full set")
	}
}

// WHAT IS BESIDE A SKILL'S CHANGE IS NEVER NIL, which an apply reads as a build
// that does not say: a skill of one file, and a skill-kind file in no skill
// (Hermes's .usage.json), name none. A capture of no such file names nil.
//
// Mutation: answer nil where nothing is beside the change.
func TestWhatIsBesideASkillsChangeIsNeverNil(t *testing.T) {
	t.Parallel()
	x := "x"
	for path, c := range map[string]struct {
		kind FileKind
		none bool
	}{"skills/a/SKILL.md": {kind: FileSkill}, "skills/.usage.json": {kind: FileSkill},
		"MEMORY.md": {kind: FileMemory, none: true}} {
		got := SkillFilesBeside(map[string]string{"skills/b/SKILL.md": "d"},
			[]FileChange{{Path: path, Kind: c.kind, Captured: &x}})
		if (got == nil) != c.none || len(got) != 0 {
			t.Errorf("beside a change to %s is %#v, want none, nil %v", path, got, c.none)
		}
	}
}

// A REASON THIS BUILD DOES NOT NAME IS KEPT, NEVER REFUSED: an older
// node applies a newer one's left-outs as they came, held to their bounds and to
// saying why at all, so a reason is added with no record version moving. Each
// one this build names is its own word.
//
// Mutation: hold a left-out's reason to LeftOutReasons, or admit none.
func TestALeftOutReasonANewerBuildNamesIsWithinBounds(t *testing.T) {
	t.Parallel()
	var newer, none LeftOuts
	newer.Add("memory", "a_later_builds_reason")
	none.Add("memory", "")
	if !newer.Within() || none.Within() {
		t.Errorf("a newer build's reason is within bounds: %v, and none given: %v; want true and false",
			newer.Within(), none.Within())
	}
	seen := map[LeftOutReason]bool{}
	for _, r := range LeftOutReasons {
		if !r.Valid() || seen[r] {
			t.Errorf("reason %q is not valid, or named twice", r)
		}
		seen[r] = true
	}
	for _, s := range TakeStates {
		if !s.Valid() {
			t.Errorf("state %q is not valid", s)
		}
	}
	if !LeftUntaken.Valid() || TakeState("later").Valid() {
		t.Error("untaken is no reason of this build, or a state it does not know is one")
	}
}
