package executorkeep

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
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

// A SKILL FILE BELONGS TO THE NEAREST DIRECTORY ABOVE IT THAT HOLDS A SKILL.md:
// a skill nested in a category is its own, a skill's SKILL.md is its own
// skill's, and a file with no SKILL.md above it belongs to none.
//
// Mutation: take the farthest such directory, or start at the file's own path.
func TestASkillFileBelongsToTheNearestSkillAboveIt(t *testing.T) {
	t.Parallel()
	kept := map[string]bool{"skills/deploy/SKILL.md": true, "skills/ops/SKILL.md": true,
		"skills/ops/release/SKILL.md": true, "SKILL.md": true}
	for _, c := range []struct{ path, dir string }{
		{"skills/deploy/scripts/go.sh", "skills/deploy"},
		{"skills/deploy/SKILL.md", "skills/deploy"},
		{"skills/ops/release/notes.md", "skills/ops/release"},
		{"skills/ops/runbook.md", "skills/ops"},
		{"skills/orphan/a.md", ""},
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
		got := FilesBeside(map[string]string{"skills/b/SKILL.md": "d"},
			[]FileChange{{Path: path, Kind: c.kind, Captured: &x}}, nil)
		if (got == nil) != c.none || len(got) != 0 {
			t.Errorf("beside a change to %s is %#v, want none, nil %v", path, got, c.none)
		}
	}
}

// BESIDE A STORE'S CHANGE ARE THE FILES KEPT WITH IT THAT THE TURN LEFT, those its
// harness writes again too, and none of a store it left alone. One changed is among
// the changes, and is not named twice. Without the store's change they are named no
// more, and a turn that did not say still does not.
//
// Mutations, each red: name every store's files, or one of the changes; name none
// where no skill is changed; read nothing said as nothing given.
func TestBesideAStoresChangeAreTheFilesKeptWithIt(t *testing.T) {
	t.Parallel()
	given := map[string]string{"one.db": "d", "of/a.md": "a", "of/b.md": "b", "of/gen/x.md": "x", "two.db": "d",
		"by/a.md": "a", "free.md": "f"}
	kept := []Together{{Path: "one.db", With: []string{"of"}, Again: []string{"of/gen"}}, {Path: "two.db", With: []string{"by"}}}
	store, text := FileChange{Path: "one.db", Binary: true}, FileChange{Path: "of/a.md"}
	beside := FilesBeside(given, []FileChange{store, text}, kept)
	if want := map[string]string{"of/b.md": "b", "of/gen/x.md": "x"}; !maps.Equal(beside, want) {
		t.Errorf("beside the store and a file of it are %v, want %v", beside, want)
	}
	if got := FilesBeside(given, []FileChange{text}, kept); got != nil {
		t.Errorf("beside a file of a store left alone are %v, want none said", got)
	}
	if got := FilesBeside(nil, []FileChange{store}, kept); got == nil || len(got) != 0 {
		t.Errorf("beside a store given with nothing are %#v, want none and said so", got)
	}
	if got := StillBeside(beside, []FileChange{text}, kept); len(got) != 0 {
		t.Errorf("with the store's change gone %v are named still, want none", got)
	}
	if got := StillBeside(nil, []FileChange{store}, kept); got != nil {
		t.Errorf("a turn that did not say what it was given says %#v, want nil", got)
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
