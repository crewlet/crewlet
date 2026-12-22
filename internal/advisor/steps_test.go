package advisor_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/runstep"
)

// marks is problem marked with cause in each of turns, a turn named after its
// seat (`dev-1`), the newest first.
func marks(problem string, cause runstep.Cause, turns ...string) []advisor.MarkedStep {
	var out []advisor.MarkedStep
	for _, turn := range turns {
		seat, _, _ := strings.Cut(turn, "-")
		out = append(out, advisor.MarkedStep{Seat: seat, Turn: turn, Cause: cause, Problem: problem})
	}
	return out
}

// A STEP THAT KEEPS GOING WRONG IS ONE FINDING WITH ITS SEATS INSIDE IT: one per
// problem, from three turns, a turn once however many of its reviews marked it,
// under the cause the newest of them gave. A cause this build does not name is a
// newer one's, so a turn whose newest review gave one counts for none.
//
// Mutations, each red: count marks for turns; raise at two turns; raise at four;
// leave the problem out of the finding's key; count a turn under each cause its
// reviews gave, or under its oldest; count one whose newest review gave a cause
// this build does not name.
func TestAStepThatKeepsGoingWrongIsOneFindingWithItsSeats(t *testing.T) {
	t.Parallel()
	setup, agent := runstep.CauseSetup, runstep.CauseAgent
	found := stalls(t, stallShape, advisor.Evidence{Marks: slices.Concat(
		marks("both", setup, "dev-9", "dev-9", "qa-1"), marks("both", agent, "dev-9", "dev-2"),
		marks("many", agent, "ops-6", "ops-5", "ops-4", "ops-3", "ops-2", "ops-1"),
		marks("twice", setup, "dev-9", "dev-9", "dev-9", "dev-2"),
		marks("newer", "vendor", "dev-9"), marks("newer", setup, "dev-9", "dev-2", "qa-1"),
	)}, advisor.ClassStepRepeated)
	if len(found) != 2 {
		t.Fatalf("raised %d findings, want one for each problem of three turns: %+v", len(found), found)
	}
	both, many := found[0], found[1]
	if key := advisor.Key(both); key != "step.repeated:company#both" {
		t.Errorf("the finding's key is %q, want its problem's own", key)
	}
	if want := "The same step went wrong in 3 turns of 2 agents this week, and their reviews point to the setup (2) " +
		"and the agents (1)."; both.Headline != want {
		t.Errorf("leads with %q\nwant %q", both.Headline, want)
	}
	if want := "The same step went wrong in 6 turns of 1 agent this week, and their reviews point to the agent."; many.Headline != want {
		t.Errorf("leads with %q\nwant %q", many.Headline, want)
	}
	shares := []advisor.SeatShare{{Seat: "dev", Name: "Dev", Value: 2, Unit: advisor.UnitTurns},
		{Seat: "qa", Name: "QA", Value: 1, Unit: advisor.UnitTurns}}
	if !slices.Equal(both.Seats, shares) {
		t.Errorf("the seats inside are %+v, want %+v", both.Seats, shares)
	}
	turns := func(f advisor.Finding) []string {
		var out []string
		for _, r := range f.Records {
			out = append(out, string(r.Kind)+" "+r.ID)
		}
		return out
	}
	if got := turns(many); !slices.Equal(got, []string{"turn ops-6", "turn ops-5", "turn ops-4", "turn ops-3", "turn ops-2"}) {
		t.Errorf("names %v, want its five newest turns", got)
	}
}

// WHAT MOST REVIEWS CALL A BUG IN CREWLET IS AN ISSUE TO DRAFT, since no setting
// stops it, and the engine files nothing: the fix sends nothing, says so, and asks
// no model. Half of the turns are not most: there Ask Crewlet reads the steps
// first, told what each review put them down to.
//
// Mutations, each red: count no mark of Crewlet's; draft the issue at half the
// turns; never draft one; leave Crewlet out of what the reviews point to.
func TestAStepMostReviewsPutDownToCrewletIsAnIssueToDraft(t *testing.T) {
	t.Parallel()
	setup, crewlet := runstep.CauseSetup, runstep.CauseCrewlet
	found := stalls(t, stallShape, advisor.Evidence{Marks: slices.Concat(
		marks("half", crewlet, "dev-1", "qa-1"), marks("half", setup, "dev-2", "qa-2"),
		marks("most", crewlet, "dev-1", "dev-2"), marks("most", setup, "qa-1"),
		marks("ours", crewlet, "dev-1", "dev-2", "dev-3"),
	)}, advisor.ClassStepRepeated)
	if len(found) != 3 {
		t.Fatalf("raised %d findings, want one a problem: %+v", len(found), found)
	}
	half, most, ours := found[0], found[1], found[2]
	if half.Fix.Kind != advisor.FixAskCrewlet || !strings.Contains(half.Fix.Prompt,
		"their reviews point to the setup (2) and a bug in Crewlet (2)") {
		t.Errorf("with the reviews split the fix is %+v, want Ask Crewlet told of both", half.Fix)
	}
	for _, f := range []advisor.Finding{most, ours} {
		if f.Fix.Kind != advisor.FixDraftIssue || len(f.Fix.Options) != 0 || f.Fix.Prompt != "" ||
			f.Fix.Unchanged != "Crewlet files nothing itself." {
			t.Errorf("%s: the fix is %+v, want an issue to draft and nothing sent", f.Focus, f.Fix)
		}
	}
	if want := "The same step went wrong in 3 turns of 1 agent this week, and their reviews point to a bug in " +
		"Crewlet."; ours.Headline != want {
		t.Errorf("leads with %q\nwant %q", ours.Headline, want)
	}
}

// A REVIEW'S MARK IS A MODEL'S READING, SO THE FINDING OFFERS NO CHANGE: it says
// whose reading it is and asks Ask Crewlet to read the steps, whose own preview
// a person approves; and with the marks unread it says so and raises nothing.
//
// Mutations, each red: offer the change as an option; drop whose reading it is;
// raise the class off marks that could not all be read.
func TestAMarkIsNeverAChangeToSend(t *testing.T) {
	t.Parallel()
	ev := advisor.Evidence{Until: monday, Marks: marks("one", runstep.CauseSetup, "dev-1", "dev-2", "qa-1")}
	found := stalls(t, stallShape, ev, advisor.ClassStepRepeated)
	if len(found) != 1 {
		t.Fatalf("raised %+v, want one finding", found)
	}
	f := found[0]
	if f.Fix.Kind != advisor.FixAskCrewlet || len(f.Fix.Options) != 0 || f.Fix.Unchanged == "" {
		t.Errorf("the fix is %+v, want Ask Crewlet's to draft and nothing to send", f.Fix)
	}
	if !strings.Contains(f.Fix.Prompt, "Read this finding's steps") || !strings.Contains(f.Fix.Prompt, "before making it") {
		t.Errorf("the prompt is %q, want the steps read and the change shown first", f.Fix.Prompt)
	}
	if !strings.Contains(f.Why, "a model wrote that") {
		t.Errorf("the why is %q, want it to say whose reading it is", f.Why)
	}
	ev.MarksUnread = true
	answer := advisor.ReadWithEvidence(advisor.Inputs{Company: company(t, stallShape), Revision: "r1",
		Integrations: []integration.State{}}, ev)
	if hasClass(answer, advisor.ClassStepRepeated) || !slices.Equal(answer.Unread, []string{advisor.UnreadMarks}) {
		t.Errorf("with the marks unread: %+v, unread %v", answer.Findings, answer.Unread)
	}
}
