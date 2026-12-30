package executordomain

import (
	"database/sql"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// everyEmail is the sight of a turn that sees every conversation of its agent's emails.
var everyEmail = executorkeep.EmailSight{Scope: executorkeep.EmailsAll}

// THE STATEMENT AND THE CODE HOLD ONE RULE OF WHAT A TURN SEES: the pages leave a row out in SQL, and every other
// read asks [executorkeep.EmailSight.Shows]. Two rules that differ on one word show a session by one way in that the
// other hides. Over every word a row may hold, a newer build's among them, and every bound, none at all included.
// SO DO THE TWO OF WHAT A TURN GOES ON WITH ([HeadSight]), over whom each worked for.
//
// Mutation: drop any one branch of SeenSQL, or answer a sight without a scope as no bound, or compare a name without
// its kind in one of [HeadSight]'s two, and a pair differs.
func TestTheStatementShowsWhatTheCodeShows(t *testing.T) {
	t.Parallel()
	e := newEstate(t)
	const bob, carol = "email:0193f0c3-0d5e-7a14-8b2f-61c9e2d0a7f7", "email:0193f0c3-1111-7a14-8b2f-61c9e2d0a7f7"
	words := []executorkeep.EmailHeld{executorkeep.EmailNone, executorkeep.EmailWritten, executorkeep.EmailOfMany,
		executorkeep.EmailOfSite, bob, carol, "email:", "email;", "emails", "all", "none", "parcel", "'"}
	sights := []executorkeep.EmailSight{{}, everyEmail, {Scope: executorkeep.EmailsNone}, {Scope: "every"}, {Turn: "t-2"},
		{Scope: executorkeep.EmailsAll, Conversation: carol}, {Scope: executorkeep.EmailsNone, Conversation: carol},
		{Scope: executorkeep.EmailsOfThread, Conversation: bob}, {Scope: executorkeep.EmailsOfThread, Conversation: bob, Turn: "t-3"},
		{Scope: executorkeep.EmailsNone, Turn: "t-3"}, {Scope: executorkeep.EmailsOfThread}, {Conversation: bob}}
	workers := []executorkeep.WorkedFor{{}, {Kind: executorkeep.WorkedForSeat, Name: "bob"}, {Kind: executorkeep.WorkedForOwn},
		{Kind: executorkeep.WorkedForCredential, Name: "bob"}, {Kind: executorkeep.WorkedForSeat, Name: "carol"}}
	statement := `SELECT ` + executorkeep.SeenSQL("turn_id", "emails") + ` FROM (SELECT ? AS turn_id, ? AS emails)`
	goesOn := `SELECT ` + goesOnSQL("") + ` FROM (SELECT ? AS turn_id, ? AS emails, ? AS worked_for_kind, ? AS worked_for)`
	if err := e.db.Read(t.Context(), func(tx *sql.Tx) error {
		for i, word := range words {
			for _, sight := range sights {
				turn, shown := []string{"t-1", "t-2", "t-3"}[i%3], false
				if err := tx.QueryRowContext(t.Context(), statement,
					slices.Concat(sight.SeenArgs(), []any{turn, string(word)})...).Scan(&shown); err != nil {
					return err
				}
				if want := sight.Shows(turn, word); shown != want {
					t.Errorf("%+v over turn %s with %q: the statement says %v and the code %v", sight, turn, word, shown, want)
				}
				for _, next := range workers {
					for _, was := range workers {
						seen := HeadSight{Emails: sight, WorksFor: next}
						if err := tx.QueryRowContext(t.Context(), goesOn, slices.Concat(seen.args(),
							[]any{turn, string(word), string(was.Kind), was.Name})...).Scan(&shown); err != nil {
							return err
						}
						if want := seen.Shows(turn, word, &was); shown != want {
							t.Errorf("%+v over turn %s with %q for %+v: the statement says %v and the code %v", seen, turn,
								word, was, shown, want)
						}
					}
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
