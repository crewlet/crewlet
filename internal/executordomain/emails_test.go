package executordomain_test

import (
	"errors"
	"fmt"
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
// Mutation: leave a row out after its page was read, drop the sight from a statement or from headsOf, or show what
// a site sent to a turn that sees every conversation, and a case goes red.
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
			ConversationKey: "chat:h", After: after, Seen: executordomain.HeadSight{Emails: sight}}, stale)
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
		_, since := n.reader().EndedSince(t.Context(), executordomain.EndedSinceAsk{Handle: "ana", ConversationKey: "chat:a", Seen: executordomain.HeadSight{Emails: sight}}, stale)
		_, next := n.reader().SeenHead(t.Context(), "ana", "chat:a", executordomain.HeadSight{Emails: sight}, stale)
		for way, err := range map[string]error{"one": one, "page": page, "search": search, "handed": handed, "since": since,
			"next": next} {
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

// A CONVERSATION'S NEXT TURN GOES ON WITH THE NEWEST TURN THAT IT MAY SEE, and learns nothing of the others: they are
// neither what it continues, nor told, nor offered, NOR COUNTED, however many there are. One that wrote emails for
// the very same goes on, or a chat would begin anew after each email it asks for; for another of the same name, or
// for nobody that has one, it doesn't. What a site sent goes on into no turn at all. A turn of another conversation
// that answered here is read by the same rule. The engine's own reading, which weighs the whole line, has them all.
//
// Mutations, each red: leave the bound out of the head's, the endings', the siblings' or a served statement, or
// compare the name of who a turn worked for without its kind.
func TestAConversationGoesOnWithTheTurnsItsNextOneMaySee(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "n1")
	stale := statelog.Freshness{Level: statelog.ReadStale}
	names := map[string]string{}
	keep := func(name, conversation string, emails executorkeep.EmailHeld, worked *executorkeep.WorkedFor, session bool,
		served ...string) {
		turn := newTurnID()
		names[turn] = name
		if session {
			c := newCaptureOf("ana", conversation, turn, 1, 1<<20, 64<<20)
			// READ AS IT BEGAN, so that the newest is the one that the line goes on with.
			c.Emails, c.ReadThrough = emails, n.waiter.Reached()
			n.recorded(c)
		}
		if _, err := n.writer.End(t.Context(), engineCall(), executordomain.NewEnd{Handle: "ana", Turn: turn, Emails: emails,
			ConversationKey: conversation, WorkedFor: worked, Served: served,
			Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}}); err != nil {
			t.Fatal(err)
		}
	}
	bob := &executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "bob"}
	keep("plain", "chat:a", "", bob, true)
	keep("told", "chat:a", "", bob, false)
	keep("served", "chat:b", "", bob, true, "chat:a")
	keep("served, of bob's email", "chat:c", bobsThread, bob, true, "chat:a")
	keep("wrote for bob", "chat:a", executorkeep.EmailWritten, bob, true)
	keep("wrote for the login bob", "chat:a", executorkeep.EmailWritten,
		&executorkeep.WorkedFor{Kind: executorkeep.WorkedForCredential, Name: "bob"}, true)
	keep("wrote for nobody named", "chat:a", executorkeep.EmailWritten, nil, true)
	keep("of bob's email", "chat:a", bobsThread, bob, true)
	for range executordomain.MaxEndings {
		keep("of both", "chat:a", executorkeep.EmailOfMany, bob, false)
	}
	keep("site", "chat:a", executorkeep.EmailOfSite, bob, true)

	both := slices.Repeat([]string{"of both"}, executordomain.MaxEndings)
	for _, tc := range []struct {
		name  string
		seen  executordomain.HeadSight
		head  string
		told  []string
		count int // of the turns beside the head, those told of and those left out
	}{
		{"a colleague's turn", executordomain.HeadSight{Emails: noEmail,
			WorksFor: executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "carol"}}, "served", []string{"plain", "told"}, 2},
		{"one for nobody named", executordomain.HeadSight{Emails: noEmail, WorksFor: executorkeep.WorkedFor{
			Kind: executorkeep.WorkedForStranger}}, "served", []string{"plain", "told"}, 2},
		{"one for bob", executordomain.HeadSight{Emails: noEmail, WorksFor: *bob}, "wrote for bob",
			[]string{"plain", "told", "served"}, 3},
		{"one of bob's emails", executordomain.HeadSight{Emails: bobsEmail}, "of bob's email",
			[]string{"plain", "told", "served", "served, of bob's email"}, 4},
		{"one of the agent's own", executordomain.HeadSight{Emails: allEmails}, "of bob's email", both, 7 + len(both)},
	} {
		got, err := n.reader().SeenHead(t.Context(), "ana", "chat:a", tc.seen, stale)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got.Session == nil || names[got.Session.Turn] != tc.head {
			t.Errorf("%s goes on with %+v, want %q", tc.name, got.Session, tc.head)
		}
		var told []string
		for _, s := range got.Endings {
			told = append(told, names[s.Turn])
		}
		if !slices.Equal(told, tc.told) || len(got.Endings)+got.EndingsOmitted != tc.count {
			t.Errorf("%s is told of %q and that there are %d, want %q and %d", tc.name, told, len(got.Endings)+got.EndingsOmitted,
				tc.told, tc.count)
		}
		kept := 0
		for _, s := range got.Siblings {
			if name := names[s.Turn]; tc.name != "one of the agent's own" && !slices.Contains(tc.told, name) {
				t.Errorf("%s is offered the session of %q", tc.name, name)
			}
			kept++
		}
		if want := map[string]int{"served": 1, "wrote for bob": 2, "of bob's email": 3}[tc.head]; tc.name != "one of the agent's own" &&
			kept+got.SiblingsOmitted != want {
			t.Errorf("%s is told of %d sessions beside its head, want %d", tc.name, kept+got.SiblingsOmitted, want)
		}
	}
	// WHAT IT WROTE TO SOMEBODY FOR BOB'S EMAIL IS PART OF BOB'S CONVERSATION, so his next email there goes on with it.
	keep("wrote for bob's email", bobsThread, executorkeep.EmailWrittenIn(bobsThread), bob, true)
	got, err := n.reader().SeenHead(t.Context(), "ana", bobsThread, executordomain.HeadSight{Emails: bobsEmail}, stale)
	if err != nil || got.Session == nil || names[got.Session.Turn] != "wrote for bob's email" {
		t.Errorf("bob's next email goes on with %+v (%v), want the turn that wrote to somebody for him", got.Session, err)
	}
	whole, err := n.reader().Head(t.Context(), "ana", "chat:a", stale)
	if err != nil || whole.Session == nil || names[whole.Session.Turn] != "site" || len(whole.Endings)+whole.EndingsOmitted != len(names)-2 {
		t.Errorf("the engine weighs the line by %+v and %d more (%v), want all of it", whole.Session, len(whole.Endings)+whole.EndingsOmitted, err)
	}
}

// A TURN THAT A MEET STARTS IN ANOTHER CONVERSATION GOES ON WITH NONE THAT CAME WITH OTHER WORDS from outside the
// company than its own work ([executordomain.HeadSight.CameWith]), HOWEVER MUCH NEWER THAT IS: it takes the newest that
// came with the same, and is neither told of the others nor counts them. So for one of another conversation that answered
// here, for what a run hears that ended since, whose row another took too, and for the sessions a meet may be about. An
// outsider's own turn is nobody else's, and one whose end could not say is nobody's. A turn that this conversation itself
// woke has no such bound.
//
// Mutations, each red: leave the words out of goesOnSQL or of cameWith, or out of what EndedSince reads of a turn; take
// an outsider's own for one with their words; or offer a meet a session that its conversation does not go on with.
func TestATurnStartedElsewhereGoesOnOnlyFromWorkWithTheSameWords(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "n1")
	stale := statelog.Freshness{Level: statelog.ReadStale}
	names := map[string]string{}
	keep := func(name, conversation string, worked *executorkeep.WorkedFor, served ...string) {
		turn := newTurnID()
		names[turn] = name
		c := newCaptureOf("ana", conversation, turn, 1, 1<<20, 64<<20)
		c.ReadThrough = n.waiter.Reached()
		n.recorded(c)
		if _, err := n.writer.End(t.Context(), engineCall(), executordomain.NewEnd{Handle: "ana", Turn: turn,
			ConversationKey: conversation, WorkedFor: worked, Served: served, WorkItem: "worklet:task/1",
			Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}}); err != nil {
			t.Fatal(err)
		}
	}
	seat, outsider := executorkeep.WorkedForSeat, executorkeep.WorkedForOutsider
	keep("clean", "chat:a", &executorkeep.WorkedFor{Kind: seat, Name: "cto"})
	keep("unsaid", "chat:a", nil)
	keep("with bob's", "chat:a", &executorkeep.WorkedFor{Kind: seat, Name: "cto", WordsOf: bobsThread})
	keep("bob's own", "chat:a", &executorkeep.WorkedFor{Kind: outsider, WordsOf: bobsThread})
	keep("clean, served", "chat:b", &executorkeep.WorkedFor{Kind: executorkeep.WorkedForOwn}, "chat:a")
	keep("with carol's, served", "chat:c", &executorkeep.WorkedFor{Kind: seat, Name: "qa", WordsOf: carolsThread}, "chat:a")

	for _, tc := range []struct {
		name string
		came executorkeep.WorkedFor
		// line is the turns of the conversation that it goes on from, in the order they ended.
		line []string
		// offered is the sessions of all three conversations that a meet for it may be about, the latest begun first: each
		// the one that its own conversation goes on with, so none of a turn's that another is gone on with before.
		offered []string
	}{
		{"one that the conversation woke", executorkeep.WorkedFor{}, []string{"clean", "unsaid", "with bob's", "bob's own",
			"clean, served", "with carol's, served"}, []string{"with carol's, served", "clean, served"}},
		{"work with nobody's words", executorkeep.WorkedFor{Kind: seat, Name: "dana"}, []string{"clean", "clean, served"},
			[]string{"clean, served"}},
		{"work with bob's words", executorkeep.WorkedFor{Kind: seat, WordsOf: bobsThread}, []string{"with bob's"}, []string{"with bob's"}},
		{"work with carol's words", executorkeep.WorkedFor{Kind: seat, WordsOf: carolsThread}, []string{"with carol's, served"},
			[]string{"with carol's, served"}},
		{"bob's own", executorkeep.WorkedFor{Kind: outsider, WordsOf: bobsThread}, []string{"bob's own"}, []string{"bob's own"}},
		{"carol's own", executorkeep.WorkedFor{Kind: outsider, WordsOf: carolsThread}, nil, nil},
		{"an outsider's of no thread", executorkeep.WorkedFor{Kind: outsider}, nil, nil},
	} {
		seen := executordomain.HeadSight{Emails: allEmails, CameWith: tc.came}
		named := func(sessions ...executordomain.Session) (out []string) {
			for _, s := range sessions {
				out = append(out, names[s.Turn])
			}
			return out
		}
		got, err := n.reader().SeenHead(t.Context(), "ana", "chat:a", seen, stale)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		line := named(got.Endings...)
		if got.Session != nil {
			line = append(line, named(*got.Session)...)
		}
		if !slices.Equal(line, tc.line) || got.EndingsOmitted != 0 {
			t.Errorf("%s goes on from %q and %d more, want %q", tc.name, line, got.EndingsOmitted, tc.line)
		}
		since, err := n.reader().EndedSince(t.Context(), executordomain.EndedSinceAsk{Handle: "ana", ConversationKey: "chat:a",
			At: time.Now().Add(-time.Hour), Seen: seen}, stale)
		if told := named(since.Turns...); err != nil || !slices.Equal(told, tc.line) || since.Total != len(tc.line) {
			t.Errorf("%s hears that %q ended since, %d in all (%v), want %q", tc.name, told, since.Total, err, tc.line)
		}
		kept, err := n.reader().SessionsFor(t.Context(), executordomain.SessionsForAsk{Handle: "ana", Limit: len(names),
			Sight: executordomain.MeetSight{Own: "chat:m", There: executordomain.HeadSight{Emails: allEmails}, Elsewhere: seen}}, stale)
		if offered := named(kept...); err != nil || !slices.Equal(offered, tc.offered) {
			t.Errorf("a meet for %s may be about %q (%v), want %q", tc.name, offered, err, tc.offered)
		}
	}

	// TAKEN: what is kept of a turn whose row the next one's end took says whose words came with it too.
	first, second := n.launched("chat:d", ""), n.launched("chat:d", "")
	for of, want := range map[string][]string{"": nil, bobsThread: {first, second}, carolsThread: nil} {
		since, err := n.reader().EndedSince(t.Context(), executordomain.EndedSinceAsk{Handle: "ana", ConversationKey: "chat:d",
			At: time.Now().Add(-time.Hour), Seen: executordomain.HeadSight{Emails: allEmails, CameWith: executorkeep.WorkedFor{Kind: seat, WordsOf: of}}}, stale)
		if err != nil || !slices.Equal(turnsOf(since.Turns), want) || since.Total != len(want) {
			t.Errorf("work with the words of %q hears that %v ended since (%v), want %v", of, turnsOf(since.Turns), err, want)
		}
	}
}

// WHOEVER HAD AN EMAIL WRITTEN IS TOLD OF THAT TURN, or their next one would write it again, AND NOBODY ELSE IS, nor
// that there is one: off the turn's own row as off what the end that took it keeps.
//
// Mutation: leave what a turn held, or whom it worked for, out of what EndedSince reads of either, and a case goes red.
func TestWhoeverHadAnEmailWrittenIsToldOfThatTurn(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "n1")
	bob := executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "bob"}
	carol := executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "carol"}
	wrote := newTurnID()
	c := newCaptureOf("ana", "chat:a", wrote, 1, 1<<20, 64<<20)
	c.Emails = executorkeep.EmailWritten
	n.recorded(c)
	if _, err := n.writer.End(t.Context(), engineCall(), executordomain.NewEnd{Handle: "ana", Turn: wrote,
		ConversationKey: "chat:a", WorkedFor: &bob, Emails: executorkeep.EmailWritten,
		Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}}); err != nil {
		t.Fatal(err)
	}
	told := func(row string, whom executorkeep.WorkedFor, want ...string) {
		t.Helper()
		got, err := n.reader().EndedSince(t.Context(), executordomain.EndedSinceAsk{Handle: "ana", ConversationKey: "chat:a",
			At: time.Now().Add(-time.Hour), Seen: executordomain.HeadSight{Emails: noEmail, WorksFor: whom}},
			statelog.Freshness{Level: statelog.ReadStale})
		if err != nil || !slices.Equal(turnsOf(got.Turns), want) || got.Total != len(want) || got.Unbriefed != len(want) {
			t.Errorf("off its %s row a run for %s hears of %v, %d in all and %d new (%v), want %v", row, whom.Name,
				turnsOf(got.Turns), got.Total, got.Unbriefed, err, want)
		}
	}
	told("standing", bob, wrote)
	told("standing", carol)
	next := n.launched("chat:a", "") // whose end takes its row
	told("taken", bob, wrote, next)
	told("taken", carol, next)
}

// WHAT A TURN HOLDS ONLY GROWS, from its first record to its last, and its own conversation is in it without anybody
// saying so. A later record that says less takes nothing back, an end that kept no session says it too, and what is
// kept of a turn whose row a later one took still says it, or reading an email once and being absorbed would be a
// way to show it to everybody. What such a turn took along, it took from everybody.
//
// Mutation: write a record's word over the row's, leave the conversation out of a row, don't keep the word with the
// end that is taken, or drop the sight from takenOf or from the turn that it names, and a case goes red.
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
		At: before.EndedAt.Add(-time.Second), Seen: executordomain.HeadSight{Emails: noEmail}}, stale)
	if err != nil || slices.Contains(turnsOf(since.Turns), was) {
		t.Errorf("a run that sees none is told of the taken turn: %v (%v)", turnsOf(since.Turns), err)
	}
	// WHERE ITS SESSION WENT ON is said only to whoever sees that turn too, though they see the taken one.
	plain, holds := n.keptHolding("chat:e", ""), newTurnID()
	head, err := n.reader().Head(t.Context(), "ana", "chat:e", stale)
	if err != nil {
		t.Fatal(err)
	}
	c = newCaptureOf("ana", "chat:e", holds, 1, 1<<20, 64<<20)
	c.ReadThrough, c.Absorbs, c.Emails = head.Position, head.Absorbs(), bobsThread
	n.recorded(c)
	n.endedHolding(holds, "chat:e", bobsThread)
	for sight, want := range map[executorkeep.EmailSight]string{noEmail: "", bobsEmail: holds} {
		if _, err := n.reader().SeenSession(t.Context(), "ana", plain, sight, stale); !errors.As(err, &taken) ||
			taken.Turn != plain || taken.CarriedIn != want {
			t.Errorf("a turn that sees %+v is answered %v, want the taken turn, carried on in %q", sight, err, want)
		}
	}
	// SO THE CONVERSATION STARTS ANEW for who may not see that turn (docs/concepts/conversation-sessions.md), told
	// of none and not of how many.
	head, err = n.reader().SeenHead(t.Context(), "ana", "chat:e", executordomain.HeadSight{Emails: noEmail}, stale)
	if err != nil || head.Session != nil || len(head.Endings)+head.EndingsOmitted+len(head.Siblings)+head.SiblingsOmitted != 0 {
		t.Errorf("a turn that sees none goes on with %+v (%v), want nothing at all", head, err)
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

// A ROW WITHOUT ITS EMAILS SAYS HOW ITS TURN ENDED, and no word of what it was asked, did or was told: of a failure it
// has the engine's own line. The row that was read is left as it was, since other readers are shown it whole.
//
// Mutation: leave any of the row's prose in [executordomain.Session.WithoutEmailWords], or cut the ending it was read with.
func TestARowWithoutItsEmailsSaysHowItsTurnEnded(t *testing.T) {
	t.Parallel()
	quoting := "the box refused it:\nzebra"
	read := executordomain.Session{Handle: "ana", Turn: newTurnID(), Emails: bobsThread, AskExcerpt: "zebra", HarnessVersion: "zebra",
		SessionID: "s1", ShedPlans: &executorkeep.ShedPlans{Files: []executorkeep.ShedPlan{{Path: "zebra.md", Bytes: 5}}}, Ending: &executorkeep.Ending{
			Outcome: executorkeep.OutcomeFailed, Decision: "iterate", DeliveredTo: "chatlet", CompletedWork: "zebra", BlockedOn: "zebra",
			StoppedBy: "bob", StopReason: "zebra", Failure: quoting,
			Unkept:       &executorkeep.Unkept{LaunchSeq: 1, CaptureSeq: 2, Reason: quoting},
			NotContinued: []executorkeep.NotContinued{{Detail: quoting}}}}
	before := fmt.Sprintf("%+v %+v", read, *read.Ending)
	for form, row := range map[string]executordomain.Session{"read": read, "redacted": read.Redacted()} {
		got := row.WithoutEmailWords()
		if left := fmt.Sprintf("%+v %+v %+v", got, *got.Ending, got.Ending.Unkept); strings.Contains(left, "zebra") {
			t.Errorf("the row as %s has an email's words left: %s", form, left)
		}
		if e := got.Ending; e.Outcome != executorkeep.OutcomeFailed || e.Decision != "iterate" || e.StoppedBy != "bob" ||
			e.Failure != "the box refused it" || got.Emails != bobsThread || got.SessionID != "s1" || got.Turn != read.Turn {
			t.Errorf("the row as %s doesn't say how its turn ended: %+v %+v", form, got, *e)
		}
	}
	if after := fmt.Sprintf("%+v %+v", read, *read.Ending); after != before || read.Ending.NotContinued[0].Detail != quoting {
		t.Errorf("the row that was read became %s", after)
	}
	if got := (executordomain.Session{AskExcerpt: "zebra"}).WithoutEmailWords(); got.AskExcerpt != "" || got.Ending != nil {
		t.Errorf("a turn that runs still is shown as %+v", got)
	}
}
