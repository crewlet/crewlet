package prompts

import (
	"strings"
	"testing"
	"time"
)

// LEADS TOLD AGAIN ARE ONES THE SESSION MAY ALREADY SHOW. The header says the
// session may already show them, that one shown twice is one message sent once,
// and of several, their count, that they are in sent order and the later of two
// that differ stands. Earlier ones not kept are counted, even with none left to
// tell, never as ones the engine no longer keeps (a failed read counts them
// all). Nothing is no section. NEVER WHY the session may not show them: the
// section before says that, as the record bears out, not "cut off".
//
// Mutation: drop the count, say one message as several, leave the cut out, say
// it as no longer kept, leave a cut with nothing to tell unsaid, or say the run
// may have been cut off, and a case goes red.
func TestLeadsToldAgainAreOnesTheSessionMayAlreadyShow(t *testing.T) {
	t.Parallel()
	answer := "### An answer to a question this work asked\nA run of this work asked: which branch?"
	review := "### Your work was reviewed and sent back"
	if got := LeadsToldAgain(nil, 0); got != "" {
		t.Errorf("nothing to tell again is told as %q, want no section", got)
	}
	for name, tc := range map[string]struct {
		leads       []string
		cut         int
		says, never []string
	}{
		"one message": {leads: []string{answer},
			says:  []string{leadsAgainHeader, "the message below is ONE message, sent once", answer},
			never: []string{"messages below", "earlier message", "the later one stands"}},
		"two messages, in order": {leads: []string{review, answer},
			says: []string{leadsAgainHeader, "The 2 messages below", "in the order they were sent",
				"ONE message, sent once", "the later one stands", review + "\n\n" + answer}},
		"a cut beside them": {leads: []string{answer}, cut: 3,
			says: []string{"(+3 earlier messages, not kept to tell again.)"}},
		"one cut": {leads: []string{answer}, cut: 1,
			says: []string{"(+1 earlier message, not kept to tell again.)"}},
		"a cut and nothing left": {cut: 2,
			says:  []string{leadsAgainHeader, "may not show every message", "(+2 earlier messages"},
			never: []string{"below"}},
	} {
		got := LeadsToldAgain(tc.leads, tc.cut)
		if strings.Contains(got, "cut off") {
			t.Errorf("%s: the section says why the session may not show them, that it was cut off:\n%s", name, got)
		}
		for _, want := range tc.says {
			if !strings.Contains(got, want) {
				t.Errorf("%s: the section does not say %q:\n%s", name, want, got)
			}
		}
		for _, never := range tc.never {
			if strings.Contains(got, never) {
				t.Errorf("%s: the section says %q:\n%s", name, never, got)
			}
		}
		if cutAt, firstAt := strings.Index(got, "earlier message"), strings.Index(got, "###"); tc.cut > 0 &&
			len(tc.leads) > 0 && (cutAt < 0 || cutAt > firstAt) {
			t.Errorf("%s: the cut is not said before the messages it stands beside:\n%s", name, got)
		}
	}
}

// A TURN TOLD AGAIN KEEPS ITS BOUNDARY AND NOT ITS BOX. A continued turn's lead,
// told again, says where the turn began (after which turn, ended or lost, a fire
// in a schedule's words) and what that makes stale. Every word of the earlier
// turns' session (its box's files, where it was kept, a cut-off call) follows
// the line making it conditional: the session may be another lineage's. NEVER
// a new box, a fresh checkout or the earlier box's paths, stale where a later
// job continues.
//
// Mutation: tell the lead again as BuildNextTurn renders it, keep its new-box
// section, lose the boundary of a turn that went on or was lost, say that the
// session above began as the earlier turns left it, or say a word of that
// session before the line that makes it conditional, and a case goes red.
func TestATurnToldAgainKeepsItsBoundaryAndNotItsBox(t *testing.T) {
	t.Parallel()
	ended := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	newBox := []string{"new box", "FRESH checkout", "code_checkout", "/boxes/4f2a", "$HOME", "pwd",
		"begins here", "Everything above", "The session above began", "the session above may not hold"}
	const where = "Where the session above began as the one those turns left:"
	for name, tc := range map[string]struct {
		m             NextTurn
		says, ofThere []string
	}{
		"a turn that ended": {m: NextTurn{BaseTurn: "t-1", EndedAt: ended, Home: "/boxes/4f2a",
			Checkout: "code_checkout"},
			says: []string{"### A new turn of this conversation began here", "It began after your earlier " +
				"turns of this conversation, through turn `t-1`, which ended at 2026-11-03T09:00:00Z.",
				"What was read before it began may be stale", "a skill loaded before it is to be loaded again"},
			ofThere: []string{"files on disk from before this turn is of an earlier box."}},
		"a turn that went on past its session": {m: NextTurn{BaseTurn: "t-1", WentOn: true, Lost: true,
			CapturedAt: ended},
			says: []string{"through turn `t-1`, which was lost. How they ended is told below"},
			ofThere: []string{"It was kept while turn `t-1` still worked, at 2026-11-03T09:00:00Z: what that " +
				"turn did after it is not in it."}},
		"a lost turn": {m: NextTurn{BaseTurn: "t-1", Lost: true, EndedAt: ended},
			says:    []string{"which was lost and ended at 2026-11-03T09:00:00Z"},
			ofThere: []string{"It may not hold the last of what turn `t-1` did, which was lost."}},
		"a schedule's fire": {m: NextTurn{BaseTurn: "f-9", Fire: true},
			says: []string{"### A new fire of this schedule began here", "It began after your earlier " +
				"fires of this schedule, through fire `f-9`"},
			ofThere: []string{"Where the session above began as the one those fires left"}},
		"a session cut off when it was kept": {m: NextTurn{BaseTurn: "t-1", Interrupted: true},
			ofThere: []string{"It was cut off when it was kept: a call in it from before this turn with no result " +
				"may or may not have run"}},
	} {
		got := NextTurnAgain(tc.m)
		for _, want := range tc.says {
			if !strings.Contains(got, want) {
				t.Errorf("%s: the turn told again does not say %q:\n%s", name, want, got)
			}
		}
		at := strings.Index(got, where)
		if tc.m.Fire {
			at = strings.Index(got, "Where the session above began as")
		}
		for _, want := range tc.ofThere {
			if said := strings.Index(got, want); said < 0 || at < 0 || said < at {
				t.Errorf("%s: the turn told again does not say %q of a session that began as the earlier "+
					"turns left it alone:\n%s", name, want, got)
			}
		}
		for _, never := range newBox {
			if strings.Contains(got, never) {
				t.Errorf("%s: the turn told again says %q, a claim of a box, or a session, it may not be in:\n%s",
					name, never, got)
			}
		}
	}
}

// A SEND-BACK TOLD AGAIN SAYS NOTHING OF THE SESSION ABOVE. Told again, it may
// reach a session it was not sent to, so it says the work was sent back and the
// rules for the earlier rounds' calls whether or not the session shows them,
// never that this is the same session or that those rounds are in it. The
// original send-back says both, which is true of it.
//
// Mutation: tell a send-back again in its own words, or lose the rules or the
// review, and a check goes red.
func TestASendBackToldAgainSaysNothingOfTheSessionAbove(t *testing.T) {
	t.Parallel()
	sent := BuildContinuedRound(ContinuedRound{Task: "post the summary", Review: "add a label"})
	again := BuildContinuedRound(ContinuedRound{Task: "post the summary", Review: "add a label", Again: true})
	for _, says := range []string{"the same session", "the work above", "your earlier rounds above"} {
		if !strings.Contains(sent.Text, says) {
			t.Errorf("the send-back to the session that did the round does not say %q:\n%s", says, sent.Text)
		}
		if strings.Contains(again.Text, says) {
			t.Errorf("the send-back told again says %q, true only of the session it was sent to:\n%s", says,
				again.Text)
		}
	}
	for _, says := range []string{"## Your work was reviewed and sent back\nThis is the same turn:",
		"Every call of your earlier rounds that succeeded ALREADY RAN, whether or not the session above shows it:",
		"**Everything else** is not made again", "post the summary", "add a label"} {
		if !strings.Contains(again.Text, says) {
			t.Errorf("the send-back told again does not say %q:\n%s", says, again.Text)
		}
	}
	if !again.Valid() {
		t.Errorf("the send-back told again's outline does not tile it: %+v", again.Sections)
	}
}

// EARLIER ANSWERS ARE TOLD IN THE ORDER THEY CAME. The header says so, that each
// is in its heading's round and that the later of two that differ stands, and,
// to a fresh session, that it holds none; earlier messages not kept are counted,
// even with no answer left, never as ones the engine no longer keeps. Told again
// inside a task, the words hold for any session and carry no cut. Nothing is no
// section, and it nests by its own headings alone.
//
// Mutation: drop the order, the rule that the later stands, or the word that the
// fresh session holds none of them; say it of a session told them again; leave a
// cut unsaid, or a cut alone, or say one as no longer kept; or nest a line no
// builder wrote, and a case goes red.
func TestEarlierAnswersAreToldInTheOrderTheyCame(t *testing.T) {
	t.Parallel()
	first := "### An answer to a question this work asked (in round 1, which a review sent back)\nfirst"
	second := "### An answer to a question this work asked (in this round)\n# not a heading of ours\nsecond"
	for _, empty := range []Prompt{EarlierAnswers(nil, 0, true), EarlierAnswers(nil, 3, false)} {
		if empty.Text != "" || len(empty.Sections) != 0 {
			t.Errorf("nothing to tell is told as %q, want no section", empty.Text)
		}
	}
	for name, tc := range map[string]struct {
		answers     []string
		cut         int
		fresh       bool
		says, never []string
	}{
		"one, to a fresh run": {answers: []string{first}, fresh: true,
			says: []string{messagesBeforeHeader, "in the round its heading names", "Your session holds none of them.",
				first},
			never: []string{"the later one stands", "not kept"}},
		"two, to a fresh run": {answers: []string{first, second}, fresh: true,
			says: []string{"In the order they came", "Your session holds none of them.",
				"Where two answers differ, the later one stands.", first + "\n\n" + second}},
		"two, told again": {answers: []string{first, second},
			says: []string{"In the order they came", "Where two answers differ, the later one stands.",
				first + "\n\n" + second},
			never: []string{"Your session"}},
		"a cut beside them": {answers: []string{first}, cut: 2, fresh: true,
			says: []string{"The 2 earliest are not kept to tell."}},
		"one cut beside them": {answers: []string{first}, cut: 1, fresh: true,
			says: []string{"The earliest is not kept to tell."}},
		"a cut and nothing left": {cut: 3, fresh: true,
			says:  []string{messagesBeforeHeader, "The 3 earliest are not kept to tell."},
			never: []string{"In the order", "holds none", "no longer"}},
	} {
		got := EarlierAnswers(tc.answers, tc.cut, tc.fresh)
		for _, want := range tc.says {
			if !strings.Contains(got.Text, want) {
				t.Errorf("%s: the section does not say %q:\n%s", name, want, got.Text)
			}
		}
		for _, never := range tc.never {
			if strings.Contains(got.Text, never) {
				t.Errorf("%s: the section says %q:\n%s", name, never, got.Text)
			}
		}
		if !got.Valid() {
			t.Errorf("%s: the section's outline does not tile it: %+v", name, got.Sections)
		}
		if cutAt, firstAt := strings.Index(got.Text, "earliest"), strings.Index(got.Text, "###"); tc.cut > 0 &&
			len(tc.answers) > 0 && (cutAt < 0 || cutAt > firstAt) {
			t.Errorf("%s: the cut is not said before the answers it stands beside:\n%s", name, got.Text)
		}
	}
	nested := EarlierAnswers([]string{first, second}, 0, false).Nested().Text
	for _, want := range []string{"### Earlier messages that carried this work on",
		"#### An answer to a question this work asked (in round 1", "#### An answer to a question this work asked " +
			"(in this round)\n# not a heading of ours\nsecond"} {
		if !strings.Contains(nested, want) {
			t.Errorf("nested, the section does not say %q:\n%s", want, nested)
		}
	}
}

// AN ACCOUNT OF WHAT A RUN WAITED FOR IS NEVER INTRODUCED AS AN ANSWER. The
// engine carries a run on with the calls it parked on or the run it waited for,
// and nobody was asked anything. So the section introduces every lead as a
// message, whose own heading says what it is, fresh or told again.
//
// Mutation: introduce the leads as answers to questions the run asked, and this
// goes red.
func TestAnAccountOfWhatARunWaitedForIsNeverIntroducedAsAnAnswer(t *testing.T) {
	t.Parallel()
	calls := "### Calls this work waited for (in this round)\nx"
	for _, fresh := range []bool{true, false} {
		got := EarlierAnswers([]string{calls}, 0, fresh).Text
		intro, _, _ := strings.Cut(got, "###")
		if !strings.HasPrefix(intro, messagesBeforeHeader+"\n") || strings.Contains(intro, "answer") ||
			strings.Contains(intro, "asked") {
			t.Errorf("fresh %v: the intro says the run was answered:\n%s", fresh, intro)
		}
	}
}

// AN ANSWER NAMES THE ROUND IT CAME IN: "this round", or an earlier round by
// number as one a review sent back (nothing else begins a later round), and the
// held call it approved is among that round's calls in the work already done.
// A round no record names is named not at all.
//
// Mutation: name an earlier round without its review, or this round by its
// number, or point a held call anywhere but its round's calls, and a case goes
// red.
func TestAnAnswerNamesTheRoundItCameIn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		round, current int
		want           string
	}{
		{round: 2, current: 2, want: " (in this round)"},
		{round: 1, current: 3, want: " (in round 1, which a review sent back)"},
		{round: 4, current: 3, want: " (in round 4)"},
		{round: 0, current: 3, want: ""},
	} {
		if got := AnswerRound(tc.round, tc.current); got != tc.want {
			t.Errorf("AnswerRound(%d, %d) = %q, want %q", tc.round, tc.current, got, tc.want)
		}
	}
	listed := "Iteration 2 of the work already done earlier in this turn says how it ended"
	if got := HeldCallListed(2); !strings.Contains(got, "made once") || !strings.Contains(got, listed) ||
		!strings.Contains(PriorWorkHeader, "Already done earlier in this turn") {
		t.Errorf("a held call of round 2 is pointed to as %q, not to its round's calls in the work already done", got)
	}
}

// A COUNTED HELD CALL IS ONE OF ITS ENTRY'S CALLS, TOLD HOW IT ENDED. Where an
// entry may count the approved call rather than list it, the answer names the
// entry (a round by number, a parked span by first "to" last, never a dash) and
// says that it may only count the call.
//
// Mutation: name a span by its first round alone, say a round alone as a span,
// name another round's calls, or leave out that the entry may count it, and a
// case goes red.
func TestACountedHeldCallIsOneOfItsEntrysCalls(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		round, first, last int
		says, never        []string
	}{
		{round: 2, first: 2, last: 0, says: []string{"one of round 2's, which Iteration 2 of the work already " +
			"done earlier in this turn may only count"}, never: []string{"Iterations"}},
		{round: 2, first: 2, last: 2, says: []string{"which Iteration 2 of the work already done"},
			never: []string{"Iterations"}},
		{round: 3, first: 2, last: 5, says: []string{"one of round 3's, which Iterations 2 to 5 of the work " +
			"already done earlier in this turn may only count"}, never: []string{"\u2013", "\u2014"}},
	} {
		got := HeldCallCounted(tc.round, tc.first, tc.last)
		for _, want := range tc.says {
			if !strings.Contains(got, want) {
				t.Errorf("HeldCallCounted(%d, %d, %d) does not say %q: %q", tc.round, tc.first, tc.last, want, got)
			}
		}
		for _, never := range tc.never {
			if strings.Contains(got, never) {
				t.Errorf("HeldCallCounted(%d, %d, %d) says %q: %q", tc.round, tc.first, tc.last, never, got)
			}
		}
	}
}

// A REVIEW NOT KEPT IS SAID AS GONE, NEVER AS A COPY THE ENGINE HOLDS. A review
// whose round a park dropped is said in its place, under its own lead-level
// heading: it sent the work back, it is not kept, and what it said is gone.
// Never as an unreadable copy, which claims the engine holds one.
//
// Mutation: say it in LeadUnread's words, or as a send-back, or leave out that
// it is not kept, and this goes red.
func TestAReviewNotKeptIsSaidAsGoneNeverAsACopyTheEngineHolds(t *testing.T) {
	t.Parallel()
	for _, want := range []string{"### A review that sent this work back, which is not kept\n",
		"What its reviewer said is gone"} {
		if !strings.Contains(ReviewNotKept, want) {
			t.Errorf("a review not kept does not say %q: %q", want, ReviewNotKept)
		}
	}
	for _, never := range []string{"copy", "cannot be read", "does not open", "Your work was reviewed"} {
		if strings.Contains(ReviewNotKept, never) {
			t.Errorf("a review not kept says %q: %q", never, ReviewNotKept)
		}
	}
}
