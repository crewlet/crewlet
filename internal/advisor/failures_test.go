package advisor_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/integration"
)

// failed is each of turns ending on kind, a turn named after its seat (`dev-1`),
// the first at the week's end and each of the rest apart before the one ahead.
func failed(kind string, apart time.Duration, turns ...string) []advisor.FailedTurn {
	var out []advisor.FailedTurn
	for i, turn := range turns {
		seat, _, _ := strings.Cut(turn, "-")
		out = append(out, advisor.FailedTurn{Seat: seat, Turn: turn, Kind: kind,
			At: monday.Add(-time.Duration(i) * apart)})
	}
	return out
}

// WORK THAT KEEPS ENDING ON FAILED TURNS IS ONE FINDING A CAUSE, from three
// pieces of work, with the seats whose work it was inside it and its newest
// turns named, whatever order they were read in. A kind that is not this class's
// is raised at no count.
//
// Mutations, each red: raise at two; raise at four; leave the cause out of the
// finding's key; name the oldest turns; raise a kind the class does not hold.
func TestWorkThatKeepsFailingIsOneFindingACause(t *testing.T) {
	t.Parallel()
	refused := failed("request_refused", time.Minute, "dev-6", "qa-5", "dev-4", "dev-3", "qa-2", "ops-1")
	slices.Reverse(refused)
	found := stalls(t, stallShape, advisor.Evidence{Failures: slices.Concat(refused,
		failed("depth_cap", time.Minute, "dev-9", "dev-8", "dev-7"),
		failed("oversize", time.Minute, "dev-9", "qa-8"),
		failed("out_of_memory", time.Hour, "dev-9", "dev-8", "dev-7", "dev-6"),
	)}, advisor.ClassTurnFailed)
	if len(found) != 2 {
		t.Fatalf("raised %d findings, want one for each cause of three turns: %+v", len(found), found)
	}
	depth, request := found[0], found[1]
	if key := advisor.Key(request); key != "turn.failed:company#request_refused" {
		t.Errorf("the finding's key is %q, want its cause's own", key)
	}
	if want := "6 turns of 3 agents failed this week because their model's provider refused the " +
		"request."; request.Headline != want {
		t.Errorf("leads with %q\nwant %q", request.Headline, want)
	}
	if want := "3 turns of 1 agent failed this week because the work had passed through too many " +
		"agents."; depth.Headline != want {
		t.Errorf("leads with %q\nwant %q", depth.Headline, want)
	}
	shares := []advisor.SeatShare{{Seat: "dev", Name: "Dev", Value: 3, Unit: advisor.UnitTurns},
		{Seat: "qa", Name: "QA", Value: 2, Unit: advisor.UnitTurns},
		{Seat: "ops", Name: "Ops", Value: 1, Unit: advisor.UnitTurns}}
	if !slices.Equal(request.Seats, shares) {
		t.Errorf("the seats inside are %+v, want %+v", request.Seats, shares)
	}
	var turns []string
	for _, r := range request.Records {
		turns = append(turns, string(r.Kind)+" "+r.ID)
	}
	if want := []string{"turn dev-6", "turn qa-5", "turn dev-4", "turn dev-3", "turn qa-2"}; !slices.Equal(turns, want) {
		t.Errorf("names %v, want its five newest turns", turns)
	}
}

// AN OUTAGE THAT IS OVER IS NOT A PATTERN: a cause a wait ends is raised only
// where its failures stand half a day apart, whatever their number, and one no
// wait ends is raised however close they fell.
//
// Mutations, each red: raise a passing cause at once; hold every cause to the
// half day; ask for more than half a day.
func TestAFailureAWaitEndsIsRaisedOnlyOnceItCameBack(t *testing.T) {
	t.Parallel()
	turns := []string{"dev-5", "qa-4", "dev-3", "qa-2", "dev-1"}
	for _, c := range []struct {
		kind   string
		apart  time.Duration
		raised int
	}{
		{"server", 3*time.Hour - time.Second, 0},
		{"server", 3 * time.Hour, 1},
		{"sandbox_provider_unavailable", time.Minute, 0},
		{"fatal", time.Minute, 1},
	} {
		ev := advisor.Evidence{Failures: failed(c.kind, c.apart, turns...)}
		if found := stalls(t, stallShape, ev, advisor.ClassTurnFailed); len(found) != c.raised {
			t.Errorf("five turns %s apart that failed on %s raised %+v, want %d", c.apart, c.kind, found, c.raised)
		}
	}
}

// WHAT WOULD STOP IT IS ASK CREWLET'S TO DRAFT, whatever the cause: the finding
// offers no change of its own, its prompt names the cause in words and as the
// record holds it, and asks for the change to be shown first. With the turns
// unread it says so and raises nothing.
//
// Mutations, each red: offer the change as an option; leave the kind out of the
// prompt; raise the class off turns that could not all be read.
func TestAFailuresFixIsAskCrewletsToDraft(t *testing.T) {
	t.Parallel()
	ev := advisor.Evidence{Until: monday}
	for _, kind := range advisor.FailureKinds() {
		ev.Failures = append(ev.Failures, failed(kind, 6*time.Hour, "dev-3", "qa-2", "dev-1")...)
	}
	found := stalls(t, stallShape, ev, advisor.ClassTurnFailed)
	if len(found) != len(advisor.FailureKinds()) {
		t.Fatalf("raised %d findings, want one for each of %v", len(found), advisor.FailureKinds())
	}
	for _, f := range found {
		_, because, said := strings.Cut(strings.TrimSuffix(f.Headline, "."), " because ")
		if !said || strings.Contains(f.Headline, f.Focus) {
			t.Errorf("%s leads with %q, want its cause in words", f.Focus, f.Headline)
		}
		if f.Fix.Kind != advisor.FixAskCrewlet || len(f.Fix.Options) != 0 || f.Fix.Unchanged == "" {
			t.Errorf("%s's fix is %+v, want Ask Crewlet's to draft and nothing to send", f.Focus, f.Fix)
		}
		for _, want := range []string{fmt.Sprintf("because %s (`%s`)", because, f.Focus), "before making it"} {
			if !strings.Contains(f.Fix.Prompt, want) {
				t.Errorf("%s's prompt is %q, want it to say %q", f.Focus, f.Fix.Prompt, want)
			}
		}
	}
	ev.FailuresUnread = true
	answer := advisor.ReadWithEvidence(advisor.Inputs{Company: company(t, stallShape), Revision: "r1",
		Integrations: []integration.State{}}, ev)
	if hasClass(answer, advisor.ClassTurnFailed) || !slices.Equal(answer.Unread, []string{advisor.UnreadFailures}) {
		t.Errorf("with the turns unread: %+v, unread %v", answer.Findings, answer.Unread)
	}
}
