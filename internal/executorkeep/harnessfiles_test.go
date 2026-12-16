package executorkeep

import (
	"fmt"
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
