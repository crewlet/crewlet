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
