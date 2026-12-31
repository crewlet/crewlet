package executordomain

import (
	"database/sql"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// everyEmail is the sight of a turn that sees every conversation of its agent's emails.
var everyEmail = executorkeep.EmailSight{Scope: executorkeep.EmailsAll}

// THE STATEMENT AND THE CODE HOLD ONE RULE OF WHAT A TURN SEES: the pages leave a row out in SQL, and every other
// read asks [executorkeep.EmailSight.Shows]. Two rules that differ on one word show a session by one way in that the
// other hides. Over every word a row may hold, a newer build's among them, and every bound, none at all included.
// SO DO THE TWO OF WHAT A TURN GOES ON WITH ([HeadSight]), over whom each worked for, and over whose words came with it;
// and the two of what a meet's turn does ([MeetSight]), over the conversation it is in.
//
// Mutation: drop any one branch of SeenSQL, or answer a sight without a scope as no bound, or compare a name without
// its kind in one of [HeadSight]'s two, or whose words without who is an outsider themselves, and a pair differs.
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
	goesOn := `SELECT ` + goesOnSQL("") + ` FROM (SELECT ? AS turn_id, ? AS emails, ? AS worked_for_kind, ? AS worked_for,
		? AS worked_for_words)`
	meets := `SELECT ` + meetsSQL + ` FROM (SELECT ? AS conversation_key, ? AS turn_id, ? AS emails, ? AS worked_for_kind,
		? AS worked_for, ? AS worked_for_words)`
	came := []executorkeep.WorkedFor{{}, {Kind: "mayor"}}
	for _, kind := range []executorkeep.WorkedForKind{executorkeep.WorkedForOwn, executorkeep.WorkedForSeat, executorkeep.WorkedForStranger,
		executorkeep.WorkedForOutsider} {
		for _, of := range []string{"", bob, carol, types.WordsUntold} {
			came = append(came, executorkeep.WorkedFor{Kind: kind, WordsOf: of})
		}
	}
	if err := e.db.Read(t.Context(), func(tx *sql.Tx) error {
		var shown bool
		for i, word := range words {
			for _, sight := range sights {
				turn := []string{"t-1", "t-2", "t-3"}[i%3]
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
							[]any{turn, string(word), string(was.Kind), was.Name, was.WordsOf})...).Scan(&shown); err != nil {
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
		for _, next := range came {
			for _, was := range came {
				seen := HeadSight{Emails: everyEmail, CameWith: next}
				if err := tx.QueryRowContext(t.Context(), goesOn, slices.Concat(seen.args(),
					[]any{"t-1", "", string(was.Kind), was.Name, was.WordsOf})...).Scan(&shown); err != nil {
					return err
				}
				if want := seen.Shows("t-1", "", &was); shown != want {
					t.Errorf("work for %+v after a turn for %+v: the statement says %v and the code %v", next, was, shown, want)
				}
			}
		}
		// AND WHAT A MEET'S TURN GOES ON WITH, by whose conversation it is: each of the two bounds may show it or not.
		none := HeadSight{Emails: executorkeep.EmailSight{Scope: executorkeep.EmailsNone}}
		every := HeadSight{Emails: everyEmail}
		for _, own := range []string{"", "chat:a", bob} {
			for _, in := range []string{"", "chat:a", "chat:b", bob, carol, "emails", "email"} {
				for _, sight := range []MeetSight{{Own: own, There: every, Elsewhere: none}, {Own: own, There: none, Elsewhere: every},
					{Own: own, There: every, Elsewhere: every}} {
					if err := tx.QueryRowContext(t.Context(), meets, append(sight.args(), in, "t-1", bob,
						string(executorkeep.WorkedForSeat), "bob", "")...).Scan(&shown); err != nil {
						return err
					}
					was := &executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "bob"}
					if want := sight.GoesOn(in, "t-1", bob, was); shown != want {
						t.Errorf("a meet of %q over a turn in %q, bound by %+v: the statement says %v and the code %v", own, in, sight, shown, want)
					}
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
