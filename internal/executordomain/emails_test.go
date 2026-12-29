package executordomain_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/statelog"
)

// Two conversations of ana's emails, and the bounds that a turn of hers reads her past with.
const (
	bobsThread   = "email:0193f0c3-0d5e-7a14-8b2f-61c9e2d0a7f7"
	carolsThread = "email:0193f0c3-1111-7a14-8b2f-61c9e2d0a7f7"
)

var (
	bobsEmail = executorkeep.EmailSight{Scope: executorkeep.EmailsOfThread, Conversation: bobsThread}
	noEmail   = executorkeep.EmailSight{Scope: executorkeep.EmailsNone}
)

// keptHolding keeps and ends a turn of ana's in conversation that held emails, as the engine writes one.
func (n *writeNode) keptHolding(conversation string, emails executorkeep.EmailHeld) string {
	n.t.Helper()
	turn := newTurnID()
	c := newCaptureOf("ana", conversation, turn, 1, 1<<20, 64<<20)
	c.Harness, c.Emails = "hermes", emails
	n.recorded(c)
	n.endedHolding(turn, conversation, emails)
	return turn
}

// endedHolding ends ana's turn, which held emails.
func (n *writeNode) endedHolding(turn, conversation string, emails executorkeep.EmailHeld) {
	n.t.Helper()
	if _, err := n.writer.End(n.t.Context(), engineCall(), executordomain.NewEnd{Handle: "ana", Turn: turn,
		ConversationKey: conversation, Ask: "the zebra deploy", Emails: emails,
		Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}}); err != nil {
		n.t.Fatalf("end %s: %v", turn, err)
	}
}

// A TURN'S READ OF ITS AGENT'S PAST SHOWS WHAT IT MAY SEE OF THE EMAILS, AND SAYS NOTHING OF THE REST. By every
// way in: the list, its search, one session by its turn, what a searching harness is handed, and what ended while
// a run waited. A page's length and its cursor count the rows it shows, or they would tell that one was left out;
// a session it doesn't show is answered in the very words of a turn nobody has; and no row that it does show
// names one, as the turn that carries its conversation on. The turn itself is shown what it holds, a site's too.
//
// Mutation: leave a row out after its page was read, drop the sight from a statement, from headsOf or takenOf, or
// show what a site sent to a turn that sees every conversation, and a case goes red.
func TestAPastTurnThatHoldsEmailIsShownToWhoeverMaySeeThatEmail(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "n1")
	stale := statelog.Freshness{Level: statelog.ReadStale}
	names := map[string]string{}
	keep := func(name, conversation string, emails executorkeep.EmailHeld) string {
		turn := n.keptHolding(conversation, emails)
		names[turn] = name
		return turn
	}
	first := keep("before", "chat:before", "")
	after := n.session("ana", first).EndedAtPosition.Packed()
	keep("bob", bobsThread, "")
	keep("chat of bob", "chat:b", bobsThread)
	keep("carol", carolsThread, "")
	keep("both", "chat:c", executorkeep.EmailOfMany)
	keep("wrote", "chat:d", executorkeep.EmailWritten)
	site := keep("site", "chat:e", executorkeep.EmailOfSite)
	keep("newer build", "chat:f", "parcel")
	keep("none", "chat:g", "")

	named := func(turns ...string) []string {
		var out []string
		for _, turn := range turns {
			out = append(out, names[turn])
		}
		slices.Sort(out)
		return out
	}
	for _, tc := range []struct {
		name  string
		sight executorkeep.EmailSight
		shown []string
	}{
		{"a turn of the agent's own", allEmails, []string{"before", "bob", "both", "carol", "chat of bob", "none", "wrote"}},
		{"bob's conversation", bobsEmail, []string{"before", "bob", "chat of bob", "none"}},
		{"a colleague's turn", noEmail, []string{"before", "none"}},
		{"the very turn", executorkeep.EmailSight{Scope: executorkeep.EmailsNone, Turn: site},
			[]string{"before", "none", "site"}},
	} {
		var listed, found []string
		for cursor, pages := "", 0; ; pages++ {
			page, err := n.reader().SeenSessions(t.Context(), "ana", cursor, 2, tc.sight, stale)
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			for _, s := range page.Sessions {
				listed = append(listed, s.Turn)
			}
			if cursor = page.Next; cursor == "" {
				break
			}
			if len(page.Sessions) != 2 || pages > len(names) {
				t.Fatalf("%s: a page of %d goes on past %q: it tells that rows were left out", tc.name, len(page.Sessions), cursor)
			}
		}
		search, err := n.reader().Search(t.Context(), "ana", executordomain.SessionSearch{Query: "zebra", Sight: tc.sight}, stale)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		for _, hit := range search.Hits {
			found = append(found, hit.Session.Turn)
		}
		if got := named(listed...); !slices.Equal(got, tc.shown) {
			t.Errorf("%s: the list shows %q, want %q", tc.name, got, tc.shown)
		}
		if got := named(found...); !slices.Equal(got, tc.shown) || search.Scanned != len(tc.shown) {
			t.Errorf("%s: the search finds %q of %d examined, want %q alone", tc.name, got, search.Scanned, tc.shown)
		}

		stranger := newTurnID()
		_, nobodys := n.reader().SeenSession(t.Context(), "ana", stranger, tc.sight, stale)
		var read []string
		for turn, name := range names {
			got, err := n.reader().SeenSession(t.Context(), "ana", turn, tc.sight, stale)
			switch {
			case err == nil:
				read = append(read, turn)
			case !errors.Is(err, executordomain.ErrNotFound), got.Session.Turn != "",
				strings.ReplaceAll(err.Error(), turn, "T") != strings.ReplaceAll(nobodys.Error(), stranger, "T"):
				t.Errorf("%s: the turn of %s is answered (%+v, %v), and one that nobody has %v", tc.name, name, got.Session, err, nobodys)
			}
		}
		if got := named(read...); !slices.Equal(got, tc.shown) {
			t.Errorf("%s: one at a time it reads %q, want %q", tc.name, got, tc.shown)
		}

		handed, err := n.reader().Searched(t.Context(), "ana", "chat:launching", "hermes", executorkeep.SearchedKept{},
			tc.sight, executordomain.SearchedRead())
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var turns []string
		for _, s := range handed.Sessions {
			turns = append(turns, s.Turn)
		}
		if got := named(append(turns, handed.Cut...)...); !slices.Equal(got, tc.shown) || handed.CutUnread != 0 {
			t.Errorf("%s: a searching harness is handed %q and %d more, want %q", tc.name, got, handed.CutUnread, tc.shown)
		}
	}

	// A CONVERSATION OF CHAT, one of whose turns read bob's emails, as another turn of it is told what ended.
	quiet, read := n.keptHolding("chat:h", ""), n.keptHolding("chat:h", bobsThread)
	for sight, want := range map[executorkeep.EmailSight][]string{allEmails: {quiet, read}, bobsEmail: {quiet, read}, noEmail: {quiet}} {
		since, err := n.reader().EndedSince(t.Context(), executordomain.EndedSinceAsk{Handle: "ana",
			ConversationKey: "chat:h", After: after, Sight: sight}, stale)
		if err != nil {
			t.Fatal(err)
		}
		if got := turnsOf(since.Turns); !slices.Equal(got, want) || since.Total != len(want) || since.Unbriefed != len(want) {
			t.Errorf("a run that sees %s is told of %v, %d in all and %d new; want %v", sight.Scope, got, since.Total, since.Unbriefed, want)
		}
		one, err := n.reader().SeenSession(t.Context(), "ana", quiet, sight, stale)
		if err != nil || one.Head != want[len(want)-1] && (one.Head != "" || sight != noEmail) {
			t.Errorf("a turn that sees %s is told that %q carries the conversation on (%v), want one that it may read",
				sight.Scope, one.Head, err)
		}
	}
}

// A READ OF A TURN'S THAT NAMES NO BOUND IS REFUSED, by each way in: answered, it would hand every email to a turn
// whose bound was forgotten or lost on the way, and nobody would see it. A PERSON'S READ has none, and reads every
// row, a site's among them: their own right decides about the words.
//
// Mutation: take a zero sight for a bound in checkSight, and each read answers.
func TestATurnsReadOfItsPastNamesWhichEmailsItSees(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "n1")
	stale := statelog.Freshness{Level: statelog.ReadStale}
	turn := n.keptHolding("chat:a", executorkeep.EmailOfSite)
	for _, sight := range []executorkeep.EmailSight{{}, {Scope: "every"}, {Scope: executorkeep.EmailsOfThread}, {Turn: turn},
		{Scope: executorkeep.EmailsAll, Conversation: bobsThread}} {
		_, one := n.reader().SeenSession(t.Context(), "ana", turn, sight, stale)
		_, page := n.reader().SeenSessions(t.Context(), "ana", "", 0, sight, stale)
		_, search := n.reader().Search(t.Context(), "ana", executordomain.SessionSearch{Query: "zebra", Sight: sight}, stale)
		_, handed := n.reader().Searched(t.Context(), "ana", "chat:b", "hermes", executorkeep.SearchedKept{}, sight, executordomain.SearchedRead())
		_, since := n.reader().EndedSince(t.Context(), executordomain.EndedSinceAsk{Handle: "ana", ConversationKey: "chat:a", Sight: sight}, stale)
		for way, err := range map[string]error{"one": one, "page": page, "search": search, "handed": handed, "since": since} {
			if !errors.Is(err, executordomain.ErrInvalid) {
				t.Errorf("%s with %+v is answered (%v), want it refused", way, sight, err)
			}
		}
	}
	page, err := n.reader().Sessions(t.Context(), "ana", "", 0, stale)
	if err != nil || len(page.Sessions) != 1 || page.Sessions[0].Emails != executorkeep.EmailOfSite {
		t.Errorf("a person's list has %+v (%v), want the turn and what it holds", page.Sessions, err)
	}
}

// WHAT A TURN HOLDS ONLY GROWS, from its first record to its last, and its own conversation is in it without anybody
// saying so. A later record that says less takes nothing back, an end that kept no session says it too, and what is
// kept of a turn whose row a later one took still says it, or reading an email once and being absorbed would be a
// way to show it to everybody.
//
// Mutation: write a record's word over the row's, leave the conversation out of a row, or don't keep the word with
// the end that is taken, and a case goes red.
func TestWhatATurnHoldsOfEmailsStaysOnItsRow(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "n1")
	n.keptHolding("chat:first", "") // so that there is something for a begin to have read through
	begun := func(turn, conversation string, emails executorkeep.EmailHeld) {
		t.Helper()
		if _, err := n.writer.Begin(t.Context(), engineCall(), executordomain.NewBegin{Handle: "ana", Turn: turn,
			ConversationKey: conversation, ReadThrough: n.waiter.Reached(), Emails: emails}); err != nil {
			t.Fatal(err)
		}
	}
	turn := newTurnID()
	begun(turn, "chat:a", bobsThread)
	c := newCaptureOf("ana", "chat:a", turn, 1, 1<<20, 64<<20)
	n.recorded(c)
	if got := n.session("ana", turn).Emails; got != bobsThread {
		t.Errorf("after a capture that says nothing the turn holds %q, want bob's emails still", got)
	}
	c = newCaptureOf("ana", "chat:a", turn, 2, 1<<20, 64<<20)
	c.Emails = executorkeep.EmailWritten
	n.recorded(c)
	n.endedHolding(turn, "chat:a", "")
	if got := n.session("ana", turn).Emails; got != executorkeep.EmailOfMany {
		t.Errorf("having read bob's emails and begun one it holds %q, want both", got)
	}
	own, bare, late := newTurnID(), newTurnID(), newTurnID()
	n.endedHolding(own, carolsThread, "")
	n.endedHolding(bare, "chat:b", executorkeep.EmailOfSite)
	begun(late, "chat:c", "")
	n.endedHolding(late, "chat:c", bobsThread)
	for of, want := range map[string]executorkeep.EmailHeld{own: carolsThread, bare: executorkeep.EmailOfSite, late: bobsThread} {
		if got := n.session("ana", of).Emails; got != want {
			t.Errorf("the turn holds %q, want %q", got, want)
		}
	}

	// TAKEN: the conversation's next turn absorbs it, and its row is gone.
	was := n.keptHolding("chat:d", bobsThread)
	before := n.session("ana", was)
	next := n.launched("chat:d", "")
	stale := statelog.Freshness{Level: statelog.ReadStale}
	var taken *executordomain.TakenError
	if _, err := n.reader().Session(t.Context(), "ana", was, stale); !errors.As(err, &taken) || taken.CarriedIn != next {
		t.Fatalf("the turn before is answered %v, want its row taken by the next", err)
	}
	if _, err := n.reader().SeenSession(t.Context(), "ana", was, bobsEmail, stale); !errors.As(err, &taken) {
		t.Errorf("a turn that sees bob's emails is answered %v, want how the taken one ended", err)
	}
	if _, err := n.reader().SeenSession(t.Context(), "ana", was, noEmail, stale); errors.As(err, &taken) ||
		!errors.Is(err, executordomain.ErrNotFound) {
		t.Errorf("a turn that sees none is answered %v, want a turn nobody has", err)
	}
	since, err := n.reader().EndedSince(t.Context(), executordomain.EndedSinceAsk{Handle: "ana", ConversationKey: "chat:d",
		At: before.EndedAt.Add(-time.Second), Sight: noEmail}, stale)
	if err != nil || slices.Contains(turnsOf(since.Turns), was) {
		t.Errorf("a run that sees none is told of the taken turn: %v (%v)", turnsOf(since.Turns), err)
	}
}

// A FOLLOW-UP SAYS WHAT THE TURN THAT PLANNED IT HELD, its own conversation's emails among it: its task may say what
// an email said, and a list of an agent's follow-ups is read by every turn of the agent.
//
// Mutation: leave the conversation out in applyFollowUpSet, and the one planned in an email says nothing.
func TestAFollowUpSaysWhatItsTurnHeldOfEmails(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "n1")
	want := map[uuid.UUID]executorkeep.EmailHeld{}
	for conversation, held := range map[string]executorkeep.EmailHeld{bobsThread: "", "chat:a": executorkeep.EmailOfMany, "chat:b": ""} {
		f := oneShot("ana")
		f.ConversationKey, f.Emails = conversation, held
		want[n.scheduled(f).ID] = executorkeep.EmailOf(conversation).With(held)
	}
	got, err := n.reader().FollowUps(t.Context(), "ana", statelog.Freshness{Level: statelog.ReadStale})
	if err != nil || len(got) != len(want) {
		t.Fatalf("the follow-ups are %+v (%v)", got, err)
	}
	for _, f := range got {
		if f.Emails != want[f.ID] {
			t.Errorf("one planned in %s says %q, want %q", f.ConversationKey, f.Emails, want[f.ID])
		}
	}
}
