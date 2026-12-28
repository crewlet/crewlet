package prompts

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/provenance"
)

// -- Phase user message --------------------------------------------------

// A turn that never self_iterates, most of them, gets the bare task.
func TestPhaseUserMessageWithoutLedgersIsJustTheTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ task, want string }{
		{"do the thing", "## Task\ndo the thing"},
		{"", "## Task\n(no description)"},
	} {
		if got := BuildPhaseUserMessage(UserMessage{TaskDescription: tc.task}).Text; got != tc.want {
			t.Errorf("BuildPhaseUserMessage(%q).Text = %q, want %q", tc.task, got, tc.want)
		}
	}
}

func TestPhaseUserMessageReadsChronologically(t *testing.T) {
	t.Parallel()
	msg := BuildPhaseUserMessage(UserMessage{
		TaskDescription: "THE-ASK",
		PriorWork:       "PRIOR-WORK",
		Endings:         turnWords.header + "\n\nHOW-EARLIER-TURNS-ENDED",
	}).Text
	// Earlier turns' endings, the ask, then this turn's rounds: the newest
	// sits nearest the model's answer.
	order(t, msg, "HOW-EARLIER-TURNS-ENDED", "THE-ASK", "PRIOR-WORK")
	if !strings.HasPrefix(msg, turnWords.header) {
		t.Error("how the conversation's earlier turns ended must lead the message")
	}
}

// A NOTE THE TURN HAS READ IS IN THE BRIEF, last, each its own section: a run
// is a fresh session with nowhere else to read it, so a turn sent back after a
// correction would otherwise run on the uncorrected task.
func TestPhaseUserMessageCarriesTheNotesTheTurnHasRead(t *testing.T) {
	t.Parallel()
	first := SteerMessage("founder", "post to #staging, not #general")
	second := SteerMessage("founder", "and tag the release")
	msg := BuildPhaseUserMessage(UserMessage{
		TaskDescription: "THE-ASK",
		PriorWork:       "PRIOR-WORK",
		Steered:         []string{first, second},
	})
	order(t, msg.Text, "THE-ASK", "PRIOR-WORK", "post to #staging", "tag the release")
	if !msg.Valid() {
		t.Fatalf("the outline does not tile the brief: %+v", msg.Sections)
	}
	var keys []string
	for _, s := range msg.Sections {
		keys = append(keys, s.Key)
	}
	if want := []string{"task", "prior_work", "steered_1", "steered_2"}; !slices.Equal(keys, want) {
		t.Errorf("sections = %v, want %v", keys, want)
	}
	if none := BuildPhaseUserMessage(UserMessage{TaskDescription: "THE-ASK"}).Text; strings.Contains(none, "A note from") {
		t.Errorf("a brief with no note read carries one:\n%s", none)
	}
}

// A NOTE READS THE SAME WHEREVER IT LANDS (a loop run's opening, an executor's
// brief, a hook's context in its run): it names who sent it and through what,
// that it is the later word, and never where it arrived, false in all but one.
// The note itself is last and verbatim.
func TestASteerMessageIsFactualWhereverItLands(t *testing.T) {
	t.Parallel()
	msg := SteerMessage("ada", "  post to #staging, not #general  ")
	contains(t, msg,
		"## A note from ada, sent while this turn was running",
		"ada sent this through Crewlet. It is not a new request",
		"it is the later word",
		"what is already done stays unless it says otherwise.")
	if !strings.HasSuffix(msg, "\n\npost to #staging, not #general") {
		t.Errorf("the note is not last and verbatim:\n%s", msg)
	}
	for _, where := range []string{"between rounds", "round", "tool result", "hook"} {
		if strings.Contains(strings.ToLower(msg), where) {
			t.Errorf("the message says where it arrived (%q), which is false in every "+
				"place but one:\n%s", where, msg)
		}
	}
	anonymous := SteerMessage(" ", "x")
	contains(t, anonymous, "## A note from a person who runs this company",
		"\nA person who runs this company sent this through Crewlet")
}

// A NOTE SENT BEFORE ONE ALREADY HANDED OVER SAYS SO, under the heading every
// note opens with: a reader handed it after a note filed later would take it
// as the later word, since it arrived last. The heading is what a captured
// session's reader finds a note by, so it is the same; the note is last and
// verbatim.
//
// Mutation: render it as SteerMessage, and it says nothing of the later note.
func TestANoteSentBeforeOneAlreadyHandedOverSaysSo(t *testing.T) {
	t.Parallel()
	msg := SteerMessageSentBefore("ada", "  post to #staging  ")
	head := "## A note from ada, sent while this turn was running\n"
	if !strings.HasPrefix(msg, head) || !strings.HasPrefix(SteerMessage("ada", "x"), head) {
		t.Errorf("the note does not open with every note's heading:\n%s", msg)
	}
	contains(t, msg, "before a later note this turn was already handed",
		"where the two disagree, the later one stands",
		"Otherwise this one corrects or adds to the work in hand and stands for the rest of this turn")
	if !strings.HasSuffix(msg, "\n\npost to #staging") {
		t.Errorf("the note is not last and verbatim:\n%s", msg)
	}
	contains(t, SteerMessageSentBefore("", "x"), "## A note from a person who runs this company")
}

func TestPhaseUserMessageCarriesTheLedgerRules(t *testing.T) {
	t.Parallel()
	withPrior := BuildPhaseUserMessage(UserMessage{
		TaskDescription: "post the summary",
		PriorWork:       "### Iteration 1\nExecute called:\n- post_message(...) → success",
	}).Text
	if !strings.HasPrefix(withPrior, "## Task\npost the summary") {
		t.Error("the ask must lead when no earlier turn's ending is told")
	}
	// The rule that prevents the double-post, and its counted-by-tool form
	// (the line a parked round leaves), read by the rules above it, the
	// unknown-outcome clause among them.
	contains(t, withPrior, "Already done earlier in this turn", "### Iteration 1", "ALREADY RAN",
		"**`→ error`**"+failedCall, "**A line counting calls by tool**",
		"read the same way: those it does not count as failed ran")

	endings, _ := BuildConversationEndings(provenance.NewBoundary(), ConversationEndings{Seat: "cto", Head: "t-1",
		Turns: []TurnEnding{{Turn: "t-1", Outcome: "completed", Delivered: true, DeliveredTo: "slack"}}})
	withEndings := BuildPhaseUserMessage(UserMessage{TaskDescription: "any update?", Endings: endings}).Text
	contains(t, withEndings,
		"Its reply reached the party waiting on `slack`.",
		// The block is worse than absent if the model reads it as a script
		// to re-run rather than as what already happened.
		"do not say it again", "may still be owed", "took effect: follow it up rather than redoing it",
		// Across turns the state has moved on by construction: the task
		// below is the word that counts.
		"the task wins")
	if !strings.HasSuffix(strings.TrimRight(withEndings, "\n"), "## Task\nany update?") {
		t.Error("the ask must sit last when there is no prior work")
	}
}

// A LATE CALL'S ACCOUNT STATES THE LATE SECTION'S FACTS, AS STATEMENTS: what the
// brief's late section tells ([lateCallsHeader], [earlierSubmission]), that its
// outcome stands whatever the session shows, that a success ran and a failure
// took no effect, that a successful `submit_work` is not the work's, and no more
// but what the run answers if it was finishing. In statements, never commands,
// as a person's note is ([SteerMessage]); its heading first, then the outcome
// before the call.
//
// Mutation: restore a command (`do NOT`, `call ... yourself`), drop a fact, or
// put the call before its outcome, and this goes red.
func TestALateCallArrivedStatesTheLateWordsFactsAsStatements(t *testing.T) {
	t.Parallel()
	msg := LateCallArrived("error: denied", "post_message({\"channel\":\"#eng\"})", true)
	if first, _, _ := strings.Cut(msg, "\n"); first != LateCallHead {
		t.Errorf("the account opens with %q, want its heading %q alone on its line", first, LateCallHead)
	}
	for _, fact := range []string{
		"It has finished since, and this is not a new request",
		"The outcome told here stands, whatever the session above shows",
		"a call that succeeded has already run", "one that failed did not take effect",
		"your next answer is this run's report", "It is not this work's submission",
	} {
		if !strings.Contains(msg, fact) {
			t.Errorf("the account does not say %q:\n%s", fact, msg)
		}
	}
	for _, command := range []string{"do NOT", "do not", "yourself", "Do not", "must", "Call `"} {
		if strings.Contains(msg, command) {
			t.Errorf("the account commands (%q) where it should state:\n%s", command, msg)
		}
	}
	outcome, call := strings.Index(msg, "Outcome: error: denied"), strings.Index(msg, "Call: post_message(")
	if outcome < 0 || call < outcome {
		t.Errorf("the account tells the call at %d and its outcome at %d, want the outcome first", call, outcome)
	}
	if plain := LateCallArrived("success", "read_page()", false); strings.Contains(plain, "submission") {
		t.Errorf("an account of a call that is no submission speaks of one:\n%s", plain)
	}
}
