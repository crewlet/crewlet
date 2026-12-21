package turn_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/toolname"
)

// fake is a scripted Phases. Each phase reads the round-th entry of its
// script, or the last one when the script runs short, so a test that only
// cares about round 1 does not have to spell out five identical rounds.
type fake struct {
	works    []turn.Work
	surfaces []turn.Surface
	reviews  []turn.Review

	workErr, revErr error

	workRounds, revRounds int
	resumeRounds          int
	resumeErr             error
	notesSeen             []string
	historySeen           [][]ledger.Iteration
	reviewedWork          []turn.Work

	// The round NUMBERS the loop drove each phase with, beside the counts
	// above. A resumed turn re-enters the round it parked in, so how many
	// passes ran and which rounds they were are two different answers.
	roundsSeen     []int
	reviewedRounds []int
}

func at[T any](s []T, round int) T {
	var zero T
	if len(s) == 0 {
		return zero
	}
	if round-1 < len(s) {
		return s[round-1]
	}
	return s[len(s)-1]
}

func (f *fake) Execute(_ context.Context, round int, notes string, h []ledger.Iteration) (turn.Work, turn.Surface, error) {
	f.workRounds++
	f.roundsSeen = append(f.roundsSeen, round)
	f.notesSeen = append(f.notesSeen, notes)
	f.historySeen = append(f.historySeen, h)
	// THE PARTIAL RECORD TRAVELS WITH THE ERROR, which is what the real
	// runner now does: a phase that broke halfway through its tool loop
	// hands back the calls it made before it broke. Returning an empty Work
	// here would model a contract the runner no longer has.
	return at(f.works, round), at(f.surfaces, round), f.workErr
}

func (f *fake) Resume(_ context.Context, h []ledger.Iteration) (turn.Work, turn.Surface, error) {
	f.resumeRounds++
	f.historySeen = append(f.historySeen, h)
	if f.resumeErr != nil {
		return at(f.works, 1), at(f.surfaces, 1), f.resumeErr
	}
	// THE FIRST SLOT, whatever round the loop is on. Resume takes no round
	// number — the real one reads it off the parked row rather than off the
	// loop — so the re-entry always reads slot one, while Execute's and
	// Review's slots stay indexed by the round.
	return at(f.works, 1), at(f.surfaces, 1), nil
}

func (f *fake) Review(_ context.Context, round int, w turn.Work, _ []ledger.Iteration) (turn.Review, error) {
	f.revRounds++
	f.reviewedRounds = append(f.reviewedRounds, round)
	f.reviewedWork = append(f.reviewedWork, w)
	if f.revErr != nil {
		return turn.Review{}, f.revErr
	}
	return at(f.reviews, round), nil
}

func settings() turn.Settings { return turn.Settings{MaxIterations: 5} }

// slackSurface is a plain one-write-tool surface, which most tests here only
// need as a backdrop for the delivery check.
func slackSurface() turn.Surface {
	return turn.Surface{
		Catalogue:  []string{"slack_post", "slack_history", "lookup_colleague"},
		Deliveries: map[string]string{"slack_post": "test"},
		KnownReads: []string{"slack_history"},
	}
}

// delivered is a work submission that says it delivered and has the call to
// back it up — the ordinary shape, and the backdrop for most tests here.
func delivered(text string) turn.Work {
	return turn.Work{
		Outcome: turn.OutcomeDelivered, Summary: "posted it", Text: text,
		Deliveries: []string{"slack_post"},
		Calls:      []ledger.Call{{Name: "slack_post"}},
	}
}

func TestADeliveredRoundReviewedDoneEndsTheTurn(t *testing.T) {
	t.Parallel()
	f := &fake{
		works:    []turn.Work{delivered("posted")},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.Done}},
	}
	res, err := turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Reply: turn.ToolReply("")})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Decision != phase.Done {
		t.Errorf("decision = %s, want done", res.Decision)
	}
	if res.Artifact != "posted" {
		t.Errorf("artifact = %q", res.Artifact)
	}
	if res.Rounds != 1 || f.workRounds != 1 || f.revRounds != 1 {
		t.Errorf("rounds = %d (executor %d, review %d), want one of each",
			res.Rounds, f.workRounds, f.revRounds)
	}
	// A done round ends the turn instead of appending, so the ledger stays
	// empty — and the last round reaches the caller through LastWork.
	if len(res.Iterations) != 0 {
		t.Errorf("a done round appended %d ledger entries", len(res.Iterations))
	}
	if res.LastWork == nil || res.LastWork.Summary != "posted it" {
		t.Errorf("LastWork = %+v, want the round's own submission", res.LastWork)
	}
	if res.LastReview == nil || res.LastReview.Decision != phase.Done {
		t.Errorf("LastReview = %+v", res.LastReview)
	}
}

func TestTheReviewersArtifactWinsOverTheExecutorsText(t *testing.T) {
	t.Parallel()
	f := &fake{
		works:    []turn.Work{delivered("draft")},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.Done, FinalArtifact: "polished"}},
	}
	res, _ := turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Reply: turn.ToolReply("")})
	if res.Artifact != "polished" {
		t.Errorf("artifact = %q, want the reviewer's", res.Artifact)
	}
}

// NOBODY ASKED, AND NOTHING HAPPENED. This is what makes triage cheap: a
// broadcast a seat merely observed ends without spending a review call.
func TestNoActionOnAnUnaddressedTurnSkipsWithoutAReview(t *testing.T) {
	t.Parallel()
	f := &fake{
		works: []turn.Work{{
			Outcome: turn.OutcomeNoAction, Summary: "this was addressed to someone else",
		}},
		surfaces: []turn.Surface{slackSurface()},
	}
	res, err := turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Reply: turn.NoReply()})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Decision != phase.Skipped {
		t.Errorf("decision = %s, want skipped", res.Decision)
	}
	if res.Artifact != "this was addressed to someone else" {
		t.Errorf("artifact = %q, want the executor's own reason", res.Artifact)
	}
	if f.revRounds != 0 {
		t.Errorf("the reviewer ran %d times on a skip", f.revRounds)
	}
}

// SILENCE IS NOT A DECLINE. The requester cannot tell it from a message that
// was lost, and the engine knows one arrived — so the round is sent back
// without spending a review call on it.
func TestNoActionOnAnAwaitedTurnIsCorrectedWithoutAReview(t *testing.T) {
	t.Parallel()
	for _, reply := range []turn.Reply{turn.ToolReply(""), turn.EngineReply()} {
		f := &fake{
			works:    []turn.Work{{Outcome: turn.OutcomeNoAction, Summary: "not for me"}},
			surfaces: []turn.Surface{slackSurface()},
			reviews:  []turn.Review{{Decision: phase.Done}},
		}
		res, err := turn.Run(context.Background(), f,
			turn.Settings{MaxIterations: 2}, turn.Input{RunID: "t1", Reply: reply})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if f.revRounds != 0 {
			t.Errorf("%s: the reviewer ran on a claim the engine could refuse itself", reply)
		}
		if res.Decision == phase.Skipped {
			t.Errorf("%s: a turn somebody asked for ended as skipped", reply)
		}
		if len(f.notesSeen) < 2 || !strings.Contains(f.notesSeen[1], "somebody is waiting") {
			t.Errorf("%s: the next round was not told why: %q", reply, f.notesSeen)
		}
	}
}

// A SILENT MEET TURN ENDS WITH NO CORRECTION LOOP. A turn a colleague in a
// meet waits on that said nothing there, claiming delivery or (past the live
// submission) no_action, is reviewed once and its done stands, recorded as
// not having answered: the engine tells the meet of its silence, and a meet
// closed under the run leaves it nothing to say. One that spoke is answered.
//
// Mutation: correct a meet's turn in Check, overturn its done, or record a
// silent one as answered, and this goes red.
func TestASilentMeetTurnEndsWithNoCorrectionLoop(t *testing.T) {
	t.Parallel()
	waited := []ledger.Call{{Name: toolname.WaitInMeet}}
	for _, tc := range []struct {
		work     turn.Work
		answered bool
	}{
		{turn.Work{Outcome: turn.OutcomeDelivered, Summary: "listened", Calls: waited}, false},
		{turn.Work{Outcome: turn.OutcomeNoAction, Summary: "the meet closed"}, false},
		{turn.Work{Outcome: turn.OutcomeDelivered, Summary: "answered",
			Calls: []ledger.Call{{Name: toolname.SpeakInMeet}}}, true},
	} {
		f := &fake{works: []turn.Work{tc.work}, surfaces: []turn.Surface{slackSurface()},
			reviews: []turn.Review{{Decision: phase.Done}}}
		res, err := turn.Run(context.Background(), f, settings(),
			turn.Input{RunID: "t1", Reply: turn.MeetReply()})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.Decision != phase.Done || f.workRounds != 1 || f.revRounds != 1 {
			t.Errorf("%s: decision %s after %d rounds and %d reviews, want done after one of each",
				tc.work.Summary, res.Decision, f.workRounds, f.revRounds)
		}
		if res.Delivered != tc.answered {
			t.Errorf("%s: recorded as answered %v, want %v", tc.work.Summary, res.Delivered, tc.answered)
		}
	}
}

// Something already reached the outside world. Ending the turn as "nobody was
// asking" would file a side effect nobody reviewed and leave the next turn on
// this thread with no record that it happened.
func TestNoActionAfterActingIsCorrected(t *testing.T) {
	t.Parallel()
	f := &fake{
		works: []turn.Work{{
			Outcome: turn.OutcomeNoAction, Summary: "nothing to do",
			Calls: []ledger.Call{{Name: "slack_post"}},
		}},
		surfaces: []turn.Surface{slackSurface()},
	}
	res, _ := turn.Run(context.Background(), f, turn.Settings{MaxIterations: 1},
		turn.Input{RunID: "t1", Reply: turn.NoReply()})
	if res.Decision == phase.Skipped {
		t.Error("a turn that had already called an outward tool ended as skipped")
	}
	if len(f.notesSeen) != 1 || f.revRounds != 0 {
		t.Errorf("notes %q / %d reviews", f.notesSeen, f.revRounds)
	}
}

// A NO_ACTION AFTER A COLLEAGUE ASK IS CORRECTED WITHOUT A REVIEW. Nothing was
// delivered — an ask answers nobody waiting on the turn — but a colleague was
// woken, so the round is sent back by the engine itself, without a review call,
// told what it called, and the next round reports what the turn did and is
// reviewed then.
//
// Mutation: read Delivered for Check's `acted` again, and the turn ends
// skipped in its first round.
func TestANoActionAfterAColleagueAskIsCorrectedWithoutAReview(t *testing.T) {
	t.Parallel()
	f := &fake{
		works: []turn.Work{
			{Outcome: turn.OutcomeNoAction, Summary: "nothing to do",
				Calls: []ledger.Call{{Name: "a2a_ask"}}},
			{Outcome: turn.OutcomeDelivered, Summary: "asked the lead to own the follow-up"},
		},
		surfaces: []turn.Surface{worldSurface()},
		reviews:  []turn.Review{{}, {Decision: phase.Done}},
	}
	res, err := turn.Run(context.Background(), f, turn.Settings{MaxIterations: 2},
		turn.Input{RunID: "t1", Reply: turn.NoReply()})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Decision != phase.Done {
		t.Errorf("decision = %s, want done: a turn that asked a colleague is reported, not skipped",
			res.Decision)
	}
	if !slices.Equal(f.reviewedRounds, []int{2}) {
		t.Errorf("the reviewer ran on rounds %v, want round 2 alone: the engine corrects "+
			"round 1 itself", f.reviewedRounds)
	}
	if len(f.notesSeen) != 2 || !strings.Contains(f.notesSeen[1], `called "a2a_ask"`) {
		t.Errorf("notes = %q, want round 2 told why round 1 came back, naming the ask", f.notesSeen)
	}
}

// WRITING ABOUT AN ACTION DOES NOT PERFORM IT. The claim is checked against
// the engine's own record before any model judges it.
func TestADeliveryClaimWithNoCallIsCorrectedWithoutAReview(t *testing.T) {
	t.Parallel()
	f := &fake{
		works: []turn.Work{{
			Outcome: turn.OutcomeDelivered, Summary: "replied",
			Text: "Here is the answer.", Calls: []ledger.Call{{Name: "slack_history"}},
		}},
		surfaces: []turn.Surface{slackSurface()},
	}
	turn.Run(context.Background(), f, turn.Settings{MaxIterations: 2},
		turn.Input{RunID: "t1", Reply: turn.ToolReply("")})
	if f.revRounds != 0 {
		t.Errorf("the reviewer ran %d times on a claim the record refutes", f.revRounds)
	}
	if len(f.notesSeen) < 2 || !strings.Contains(f.notesSeen[1], "no tool") {
		t.Errorf("the next round was not told what was missing: %q", f.notesSeen)
	}
}

// AN A2A TURN'S DELIVERY IS ITS ARTIFACT. The engine answers the asker on the
// channel the ask opened, so demanding a tool call would loop every colleague
// exchange to exhaustion.
func TestAnEngineDeliveredTurnNeedsNoToolCall(t *testing.T) {
	t.Parallel()
	f := &fake{
		works: []turn.Work{{
			Outcome: turn.OutcomeDelivered, Summary: "answered",
			Text: "Yes, ship it.",
		}},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.Done}},
	}
	res, err := turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Reply: turn.EngineReply()})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Decision != phase.Done {
		t.Errorf("decision = %s, want done", res.Decision)
	}
	if f.revRounds != 1 {
		t.Errorf("the reviewer ran %d times, want 1", f.revRounds)
	}
}

// A RESCUE TAKES NO FAST PATH. The engine wrote the outcome, so there is
// nothing anybody committed to — and every check above turns on a claim.
func TestARescuedRoundIsAlwaysReviewed(t *testing.T) {
	t.Parallel()
	f := &fake{
		works: []turn.Work{{
			Outcome: turn.OutcomeIncomplete, Summary: "ran out of rounds",
			Rescued: true, Text: "half an answer",
		}},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.Failed, Notes: "nothing usable"}},
	}
	res, err := turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Reply: turn.NoReply()})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if f.revRounds != 1 {
		t.Errorf("a rescued round was judged by the engine instead of the reviewer")
	}
	if res.Decision != phase.Failed {
		t.Errorf("decision = %s, want the reviewer's failed", res.Decision)
	}
	// And the reviewer is told it was rescued, or it grades a commitment
	// nobody made.
	if len(f.reviewedWork) != 1 || !f.reviewedWork[0].Rescued {
		t.Error("the rescue flag did not reach the reviewer")
	}
}

// THE LAST LAYER. The reviewer's model judges the produced TEXT, finds a good
// answer in it, and says done even though nothing put that answer anywhere a
// person can see.
func TestDoneIsOverturnedWhenNothingDelivered(t *testing.T) {
	t.Parallel()
	f := &fake{
		works: []turn.Work{{
			// `blocked` is what gets past the pre-review check with no
			// delivery: a delivery claim would be refused earlier.
			Outcome: turn.OutcomeBlocked, Summary: "could not post",
			Evidence: "the channel 404s", Text: "Here is what I would have said.",
			Calls: []ledger.Call{{Name: "slack_history"}},
		}},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.Done, Notes: "reads fine"}},
	}
	res, _ := turn.Run(context.Background(), f, turn.Settings{MaxIterations: 2},
		turn.Input{RunID: "t1", Reply: turn.ToolReply("")})
	if res.Decision == phase.Done {
		t.Error("a turn that delivered nothing was allowed to finish")
	}
	if len(f.notesSeen) < 2 {
		t.Fatalf("the turn did not loop back: %q", f.notesSeen)
	}
	// The reviewer's own notes survive, and the engine's correction goes
	// LAST because it is the one the next round must act on.
	if !strings.Contains(f.notesSeen[1], "reads fine") ||
		!strings.Contains(f.notesSeen[1], "requester will never see it") {
		t.Errorf("correction = %q", f.notesSeen[1])
	}
	if i := strings.Index(f.notesSeen[1], "reads fine"); i > strings.Index(f.notesSeen[1], "never see it") {
		t.Errorf("the engine's correction did not go last: %q", f.notesSeen[1])
	}
}

// The override fires only where a TOOL was the way to deliver. Nobody waiting
// means a research turn that legitimately ends in prose; waiting on the engine
// means the artifact reaches them either way.
func TestDoneIsNotOverturnedWhenNoToolWasOwed(t *testing.T) {
	t.Parallel()
	for _, reply := range []turn.Reply{turn.NoReply(), turn.EngineReply(), turn.MeetReply()} {
		f := &fake{
			works: []turn.Work{{
				Outcome: turn.OutcomeDelivered, Summary: "answered in prose",
				Text: "The answer.",
			}},
			surfaces: []turn.Surface{slackSurface()},
			reviews:  []turn.Review{{Decision: phase.Done}},
		}
		res, _ := turn.Run(context.Background(), f, settings(),
			turn.Input{RunID: "t1", Reply: reply})
		if res.Decision != phase.Done {
			t.Errorf("%s: decision = %s, want done", reply, res.Decision)
		}
	}
}

// A READ IS NOT A DELIVERY, and the annotation is what says so. Counting one
// would let a turn that only looked things up report itself delivered.
func TestAKnownReadIsNotADelivery(t *testing.T) {
	t.Parallel()
	f := &fake{
		works: []turn.Work{{
			Outcome: turn.OutcomeBlocked, Summary: "read only", Evidence: "no write tool",
			Calls: []ledger.Call{{Name: "slack_history"}},
		}},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.Done}},
	}
	res, _ := turn.Run(context.Background(), f, turn.Settings{MaxIterations: 1},
		turn.Input{RunID: "t1", Reply: turn.ToolReply("")})
	if res.Decision == phase.Done {
		t.Error("a turn whose only call was a known read finished as delivered")
	}
}

// FAIL-CLOSED ON ANNOTATIONS. A tool an MCP server never annotated counts as
// a possible delivery; the alternative exempts every tool a server forgot to
// classify.
func TestAnUnannotatedMCPToolCountsAsADelivery(t *testing.T) {
	t.Parallel()
	f := &fake{
		works: []turn.Work{{
			Outcome: turn.OutcomeDelivered, Summary: "filed it",
			Deliveries: []string{"tracker_do_thing"},
			Calls:      []ledger.Call{{Name: "tracker_do_thing"}},
		}},
		surfaces: []turn.Surface{{
			Catalogue:  []string{"tracker_do_thing"},
			Deliveries: map[string]string{"tracker_do_thing": "test"},
		}},
		reviews: []turn.Review{{Decision: phase.Done}},
	}
	res, _ := turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Reply: turn.ToolReply("")})
	if res.Decision != phase.Done {
		t.Errorf("decision = %s: an unannotated MCP tool did not count as a delivery", res.Decision)
	}
}

// A FIRST-PARTY BUILTIN NEVER DELIVERS, however much it writes: a seat's own
// pins are not an answer anybody is waiting for.
func TestABuiltinIsNeverADelivery(t *testing.T) {
	t.Parallel()
	f := &fake{
		works: []turn.Work{{
			Outcome: turn.OutcomeBlocked, Summary: "pinned the item", Evidence: "no channel tool",
			Calls: []ledger.Call{{Name: "set_pins"}},
		}},
		surfaces: []turn.Surface{{
			Catalogue:  []string{"set_pins", "slack_post"},
			Deliveries: map[string]string{"slack_post": "test"},
		}},
		reviews: []turn.Review{{Decision: phase.Done}},
	}
	res, _ := turn.Run(context.Background(), f, turn.Settings{MaxIterations: 1},
		turn.Input{RunID: "t1", Reply: turn.ToolReply("")})
	if res.Decision == phase.Done {
		t.Error("a builtin call was read as a delivery")
	}
}

// A FAILED CALL DID NOT DELIVER, and counting it would close the check on
// exactly the turn that needs to iterate.
func TestAFailedCallIsNotADelivery(t *testing.T) {
	t.Parallel()
	f := &fake{
		works: []turn.Work{{
			Outcome: turn.OutcomeBlocked, Summary: "post failed", Evidence: "429",
			Calls: []ledger.Call{{Name: "slack_post", Failed: true}},
		}},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.Done}},
	}
	res, _ := turn.Run(context.Background(), f, turn.Settings{MaxIterations: 1},
		turn.Input{RunID: "t1", Reply: turn.ToolReply("")})
	if res.Decision == phase.Done {
		t.Error("a failed post was read as a delivery")
	}
}

func TestTwoIdenticalRoundsAbortAsAStall(t *testing.T) {
	t.Parallel()
	f := &fake{
		works:    []turn.Work{delivered("same")},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.SelfIterate, Notes: "again"}},
	}
	res, _ := turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Reply: turn.ToolReply("")})
	if res.Decision != phase.Failed {
		t.Errorf("decision = %s, want failed", res.Decision)
	}
	if res.Breach == nil || res.Breach.Kind != types.GuardStall {
		t.Errorf("breach = %+v, want a stall", res.Breach)
	}
	if res.Rounds != 2 {
		t.Errorf("rounds = %d, want the stall caught on the second", res.Rounds)
	}
}

// A STALL SPANS THE TURN'S SEGMENTS. Every executor launch parks the turn, so
// the round after it is reviewed in a fresh segment — and a guard that counted
// only its own segment's rounds would see one at a time and never fire: a
// turn re-deriving the same artifact ran to its round budget, a whole run and
// a review each time. The closed rounds carry their artifact's hash, and the
// resumed segment is seeded from them.
//
// Mutation: drop the seeding in Run, and the resumed segment runs another
// round instead of stopping.
func TestAStallSpansTheTurnsSegments(t *testing.T) {
	t.Parallel()
	// Segment one: round 1 is reviewed and sent back, round 2 launches.
	first := &fake{
		works:    []turn.Work{delivered("same"), {Suspended: true}},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.SelfIterate, Notes: "again"}},
	}
	parked, err := turn.Run(context.Background(), first, settings(),
		turn.Input{RunID: "t1", Reply: turn.ToolReply("")})
	if err != nil || !parked.Suspended {
		t.Fatalf("segment one = %+v, %v; want it parked on round 2's launch", parked, err)
	}
	if len(parked.Iterations) != 1 || parked.Iterations[0].ArtifactHash == "" {
		t.Fatalf("the closed round carries no artifact hash: %+v", parked.Iterations)
	}

	// Segment two collects round 2 — the same artifact — and is sent back.
	second := &fake{
		works:    []turn.Work{delivered("same")},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.SelfIterate, Notes: "again"}},
	}
	res, err := turn.Run(context.Background(), second, settings(), turn.Input{
		RunID: "t1", Reply: turn.ToolReply(""),
		Resume: true, Round: 2, History: parked.Iterations,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Breach == nil || res.Breach.Kind != types.GuardStall {
		t.Fatalf("breach = %+v, want the stall the two segments make together", res.Breach)
	}
	if second.workRounds != 0 {
		t.Errorf("the resumed segment launched %d more runs past the stall", second.workRounds)
	}

	// The counterfactual: a different artifact in segment two is progress.
	moved := &fake{
		works:    []turn.Work{delivered("different"), {Suspended: true}},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.SelfIterate, Notes: "again"}},
	}
	res, err = turn.Run(context.Background(), moved, settings(), turn.Input{
		RunID: "t1", Reply: turn.ToolReply(""),
		Resume: true, Round: 2, History: parked.Iterations,
	})
	if err != nil || res.Breach != nil || !res.Suspended {
		t.Errorf("progress across segments = %+v, %v; want the next round launched", res, err)
	}
}

// THE STALL GUARD COMPARES A ROUND WITH THE ONE BEFORE IT ACROSS A SPAN A PARK
// DROPPED. A parked turn past its share folds whole closed rounds into one
// entry that keeps its last round's artifact hash (ledger.Iteration.Through),
// and the round after the span follows that round: the same artifact again is
// a stall, though the rounds before it went; and an artifact equal only to a
// round BEFORE the span is no stall, since the rounds between them changed it.
//
// Mutation: skip a span in the seed, and the repeat of the span's last round
// runs on while the echo of a round before it is taken for a stall.
func TestTheStallGuardComparesARoundWithTheOneBeforeItAcrossADroppedSpan(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		history []ledger.Iteration
		stall   bool
	}{
		"the span's last round repeated": {
			history: []ledger.Iteration{{Iteration: 1, Through: 3, ArtifactHash: turn.ArtifactHash("same")}},
			stall:   true,
		},
		"a round before the span echoed": {
			history: []ledger.Iteration{
				{Iteration: 1, ArtifactHash: turn.ArtifactHash("same")},
				{Iteration: 2, Through: 3, ArtifactHash: turn.ArtifactHash("moved")},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := &fake{
				works:    []turn.Work{delivered("same"), {Suspended: true}},
				surfaces: []turn.Surface{slackSurface()},
				reviews:  []turn.Review{{Decision: phase.SelfIterate, Notes: "again"}},
			}
			res, err := turn.Run(context.Background(), f, settings(), turn.Input{
				RunID: "t1", Reply: turn.ToolReply(""), Resume: true, Round: 4, History: tc.history,
			})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if stalled := res.Breach != nil && res.Breach.Kind == types.GuardStall; stalled != tc.stall {
				t.Errorf("the resumed round ended %+v (breach %+v): a stall %v, want %v", res.Decision,
					res.Breach, stalled, tc.stall)
			}
			if !tc.stall && !res.Suspended {
				t.Errorf("the round after the echo = %+v, want the next round launched", res)
			}
		})
	}
}

func TestProgressIsNotAStall(t *testing.T) {
	t.Parallel()
	f := &fake{
		works: []turn.Work{
			delivered("first"), delivered("second"), delivered("third"),
		},
		surfaces: []turn.Surface{slackSurface()},
		reviews: []turn.Review{
			{Decision: phase.SelfIterate, Notes: "more"},
			{Decision: phase.SelfIterate, Notes: "more"},
			{Decision: phase.Done},
		},
	}
	res, _ := turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Reply: turn.ToolReply("")})
	if res.Decision != phase.Done {
		t.Errorf("decision = %s, want done — changing artifacts are not a stall", res.Decision)
	}
	if res.Rounds != 3 {
		t.Errorf("rounds = %d, want 3", res.Rounds)
	}
}

func TestRunningOutOfRoundsIsAFailureThatSaysSo(t *testing.T) {
	t.Parallel()
	f := &fake{
		works: []turn.Work{
			delivered("a"), delivered("b"), delivered("c"),
		},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.SelfIterate, Notes: "again"}},
	}
	res, _ := turn.Run(context.Background(), f, turn.Settings{MaxIterations: 3},
		turn.Input{RunID: "t1", Reply: turn.ToolReply("")})
	if res.Decision != phase.Failed {
		t.Errorf("decision = %s, want failed", res.Decision)
	}
	if res.Breach == nil || res.Breach.Kind != types.GuardMaxIter {
		t.Fatalf("breach = %+v, want max_iterations", res.Breach)
	}
	if !strings.Contains(res.Breach.Detail, "3 rounds") {
		t.Errorf("detail = %q, want it to name the cap", res.Breach.Detail)
	}
}

func TestZeroIterationsStillRunsOneRound(t *testing.T) {
	t.Parallel()
	// A cap of zero cannot be what anyone configured, and treating it as
	// unbounded would let a misconfiguration spend a company's whole budget
	// on one trigger.
	f := &fake{
		works:    []turn.Work{delivered("x")},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.Done}},
	}
	res, _ := turn.Run(context.Background(), f, turn.Settings{},
		turn.Input{RunID: "t1", Reply: turn.ToolReply("")})
	if res.Rounds != 1 || res.Decision != phase.Done {
		t.Errorf("rounds = %d, decision = %s", res.Rounds, res.Decision)
	}
}

func TestTheLedgerCarriesWhatTheNextRoundNeeds(t *testing.T) {
	t.Parallel()
	f := &fake{
		works: []turn.Work{
			{
				Outcome: turn.OutcomeDelivered, Summary: "post the summary",
				Text: "posted", Deliveries: []string{"slack_post"},
				Calls: []ledger.Call{{Name: "slack_post"}, {Name: "slack_history"}},
			},
			delivered("second"),
		},
		surfaces: []turn.Surface{slackSurface()},
		reviews: []turn.Review{
			{Decision: phase.SelfIterate, Notes: "wrong link", CompletedWork: "the post landed"},
			{Decision: phase.Done},
		},
	}
	res, _ := turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Reply: turn.ToolReply("")})
	if len(res.Iterations) != 1 {
		t.Fatalf("ledger = %d entries, want the one closed round", len(res.Iterations))
	}
	rec := res.Iterations[0]
	if rec.Iteration != 1 || rec.Intent != "post the summary" || rec.Text != "posted" {
		t.Errorf("entry = %+v", rec)
	}
	if len(rec.Calls) != 2 {
		t.Errorf("calls = %+v, want both", rec.Calls)
	}
	if rec.ReviewNotes != "wrong link" || rec.CompletedWork != "the post landed" {
		t.Errorf("reviewer's words lost: %+v", rec)
	}
	// And the next round is handed the ledger, or it re-fires what landed.
	if len(f.historySeen) < 2 || len(f.historySeen[1]) != 1 {
		t.Errorf("the next round saw %v", f.historySeen)
	}
}

// A CLOSED ROUND KEEPS NO SUCCESSFUL CALL'S OUTPUT, and a failed call keeps its
// error: nothing reads a successful output once its round has closed — the
// prior-work ledger shows a failed call's error alone — and a parked turn
// carries every round it closed on its run's row. The round's own call list is
// left as it came.
//
// Mutation: close the round with its calls as they came, and the successful
// call's output is still on the record.
func TestAClosedRoundKeepsNoSuccessfulOutput(t *testing.T) {
	t.Parallel()
	first := delivered("first")
	first.Calls = []ledger.Call{
		{Name: "slack_post", Result: "posted at 12:00"},
		{Name: "slack_history", Result: "rate limited", Failed: true},
	}
	f := &fake{
		works:    []turn.Work{first, delivered("second")},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.SelfIterate, Notes: "again"}, {Decision: phase.Done}},
	}
	res, _ := turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Reply: turn.ToolReply("")})
	if len(res.Iterations) != 1 {
		t.Fatalf("ledger = %d entries, want the one closed round", len(res.Iterations))
	}
	want := []ledger.Call{{Name: "slack_post"}, {Name: "slack_history", Result: "rate limited", Failed: true}}
	if got := res.Iterations[0].Calls; len(got) != len(want) || got[0].Name != want[0].Name ||
		got[0].Result != want[0].Result || got[1].Result != want[1].Result || !got[1].Failed {
		t.Errorf("the closed round keeps %+v, want %+v", got, want)
	}
	if first.Calls[0].Result != "posted at 12:00" {
		t.Errorf("closing the round changed the round's own call list: %+v", first.Calls)
	}
}

// A CLOSED ROUND KEEPS THE CALLS ITS RECORD DID NOT LIST. A long round's run
// keeps its calls' head and tail and a tally of the middle it dropped (Elided):
// the round the loop closes carries it into the history every later round is
// handed, where the next segment's call log is seeded from it and a delivery
// check reads the dropped calls as calls the round made.
//
// Mutation: close the round without the tally, and the next round's seed
// is short of every call the record dropped — a later call derives an earlier
// one's operation id — and a reply among them is no delivery.
func TestAClosedRoundKeepsTheCallsItsRecordDidNotList(t *testing.T) {
	t.Parallel()
	elided := []ledger.Elided{{Name: "slack_post", Digest: "d1", Calls: 60, Failed: 2}}
	first := delivered("first")
	first.Elided = elided
	f := &fake{
		works:    []turn.Work{first, delivered("second")},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.SelfIterate, Notes: "again"}, {Decision: phase.Done}},
	}
	res, _ := turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Reply: turn.ToolReply("")})
	if len(res.Iterations) != 1 {
		t.Fatalf("ledger = %d entries, want the one closed round", len(res.Iterations))
	}
	if rec := res.Iterations[0]; !slices.Equal(rec.Elided, elided) {
		t.Errorf("the closed round carries %+v dropped, want %+v", rec.Elided, elided)
	}
	if len(f.historySeen) < 2 || len(f.historySeen[1]) != 1 || !slices.Equal(f.historySeen[1][0].Elided, elided) {
		t.Errorf("the next round was handed %+v, want the closed round with its tally", f.historySeen)
	}
}

// ONLY THE READS ACTUALLY USED. Rendering is a membership test either way, so
// the block reads the same — but the row is persisted across a park, and
// carrying every read-only tool on a large MCP surface makes it
// grow with the catalogue rather than with what the round did.
func TestOnlyTheReadsActuallyUsedAreRecorded(t *testing.T) {
	t.Parallel()
	f := &fake{
		works: []turn.Work{
			{
				Outcome: turn.OutcomeDelivered, Summary: "s", Deliveries: []string{"slack_post"},
				Calls: []ledger.Call{{Name: "slack_post"}, {Name: "slack_history"}},
			},
			delivered("second"),
		},
		surfaces: []turn.Surface{{
			Catalogue:  []string{"slack_post", "slack_history", "jira_get", "gh_get"},
			Deliveries: map[string]string{"slack_post": "test"},
			KnownReads: []string{"slack_history", "jira_get", "gh_get"},
		}},
		reviews: []turn.Review{{Decision: phase.SelfIterate, Notes: "again"}, {Decision: phase.Done}},
	}
	res, _ := turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Reply: turn.ToolReply("")})
	if len(res.Iterations) != 1 {
		t.Fatalf("ledger = %d entries", len(res.Iterations))
	}
	if got := res.Iterations[0].Reads; len(got) != 1 || got[0] != "slack_history" {
		t.Errorf("reads = %v, want only the one that was called", got)
	}
}

// A PARK IS NOT AN ENDING. The executor's run was launched and this round's
// review has not run, so appending the round would tell the resumed turn a
// delivery was judged when nothing judged it.
func TestASuspendHandsTheLedgerOutWithoutClosingTheRound(t *testing.T) {
	t.Parallel()
	prior := []ledger.Iteration{{Iteration: 1, Intent: "earlier"}}
	f := &fake{
		works:    []turn.Work{{Suspended: true}},
		surfaces: []turn.Surface{slackSurface()},
	}
	res, err := turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Reply: turn.ToolReply(""), History: prior})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Suspended {
		t.Error("the suspend was not reported")
	}
	if res.Decision != phase.SelfIterate {
		t.Errorf("decision = %s, want self_iterate", res.Decision)
	}
	if f.revRounds != 0 {
		t.Error("the reviewer ran on a round that has not finished")
	}
	if len(res.Iterations) != 1 || res.Iterations[0].Intent != "earlier" {
		t.Errorf("iterations = %+v, want only the rounds that actually closed", res.Iterations)
	}
}

func TestAResumedTurnRe_entersRatherThanRestarting(t *testing.T) {
	t.Parallel()
	f := &fake{
		works:    []turn.Work{delivered("finished the run")},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.Done}},
	}
	res, err := turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Reply: turn.ToolReply(""), Resume: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if f.resumeRounds != 1 || f.workRounds != 0 {
		t.Errorf("resume %d / execute %d — a resumed turn must not start over",
			f.resumeRounds, f.workRounds)
	}
	if res.Decision != phase.Done {
		t.Errorf("decision = %s", res.Decision)
	}
}

// ONLY THE FIRST ROUND. Everything after it is an ordinary round, or a resumed
// turn that looped would re-enter a conversation it has already finished.
func TestOnlyTheFirstRoundOfAResumedTurnResumes(t *testing.T) {
	t.Parallel()
	f := &fake{
		works:    []turn.Work{delivered("first"), delivered("second")},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.SelfIterate, Notes: "again"}, {Decision: phase.Done}},
	}
	turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Reply: turn.ToolReply(""), Resume: true})
	if f.resumeRounds != 1 || f.workRounds != 1 {
		t.Errorf("resume %d / execute %d, want one of each", f.resumeRounds, f.workRounds)
	}
}

func TestAResumedTurnInheritsTheLedgerItLeftBehind(t *testing.T) {
	t.Parallel()
	prior := []ledger.Iteration{{Iteration: 1, Intent: "before the run"}}
	f := &fake{
		works:    []turn.Work{delivered("done now")},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.Done}},
	}
	turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Reply: turn.ToolReply(""), Resume: true, History: prior})
	if len(f.historySeen) == 0 || len(f.historySeen[0]) != 1 {
		t.Fatalf("the resumed round saw %v", f.historySeen)
	}
	if f.historySeen[0][0].Intent != "before the run" {
		t.Errorf("the inherited ledger was not the suspended turn's: %+v", f.historySeen[0])
	}
}

// A RESUMED TURN PARKS AGAIN ON ITS NEXT LAUNCH. The collected round is
// reviewed like any other; when the reviewer sends it back, the next round's
// executor is a new run, and the turn parks on that one with the collected
// round closed into the ledger it carries.
func TestAResumedTurnParksAgainOnItsNextLaunch(t *testing.T) {
	t.Parallel()
	f := &fake{
		works:    []turn.Work{delivered("collected"), {Suspended: true}},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.SelfIterate, Notes: "again"}},
	}
	res, err := turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Reply: turn.ToolReply(""), Resume: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Suspended {
		t.Fatal("the next round's launch did not park the turn")
	}
	if f.resumeRounds != 1 || f.workRounds != 1 {
		t.Errorf("resume %d / execute %d, want the collection and one launch",
			f.resumeRounds, f.workRounds)
	}
	if len(res.Iterations) != 1 || res.Iterations[0].Text != "collected" {
		t.Errorf("iterations = %+v, want the collected round closed", res.Iterations)
	}
}

// A RESUMED TURN DOES NOT GET ITS BUDGET BACK. The round it parked in is a
// round it already spent, so `max_iterations` bounds the whole turn rather
// than each half of it. The loop counted from one instead, and a turn that
// suspended at round three of three came back from the box with three more
// executor→reviewer rounds than the company had configured.
func TestAResumedTurnDoesNotGetAFreshRoundBudget(t *testing.T) {
	t.Parallel()
	prior := []ledger.Iteration{
		{Iteration: 1, Intent: "first"},
		{Iteration: 2, Intent: "second"},
	}
	f := &fake{
		works:    []turn.Work{delivered("back from the box")},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.SelfIterate, Notes: "again"}},
	}
	res, err := turn.Run(context.Background(), f, turn.Settings{MaxIterations: 3},
		turn.Input{
			RunID: "t1", Reply: turn.ToolReply(""),
			Resume: true, Round: 3, History: prior,
		})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if f.resumeRounds != 1 || f.workRounds != 0 {
		t.Errorf("resume %d / execute %d — the re-entry spent round three, so it "+
			"was the turn's last", f.resumeRounds, f.workRounds)
	}
	if res.Breach == nil || res.Breach.Kind != types.GuardMaxIter {
		t.Errorf("breach = %+v, want max_iter", res.Breach)
	}
	if res.Rounds != 3 {
		t.Errorf("rounds = %d, want the round the turn re-entered", res.Rounds)
	}
	// The number the reviewer judged under is the number the runner already
	// stamps the resumed phase's own record with.
	if len(f.reviewedRounds) != 1 || f.reviewedRounds[0] != 3 {
		t.Errorf("reviewed rounds = %v, want [3]", f.reviewedRounds)
	}
	assertOneEntryPerIteration(t, res.Iterations)
}

// EVERY ROUND AFTER THE RE-ENTRY CONTINUES THE COUNT. It is an ordinary round,
// and one that re-used a number the pre-suspend half had already closed wrote
// a second ledger entry under it — which the executor's prior-work block then
// rendered as two "Iteration 2" sections, and which collided with that round's
// phase record on the `turn|phase|iteration` key every screen files it under.
func TestTheRoundsAfterAResumedOneContinueTheNumbering(t *testing.T) {
	t.Parallel()
	prior := []ledger.Iteration{{Iteration: 1, Intent: "before the box"}}
	f := &fake{
		works:    []turn.Work{delivered("back"), delivered("and again")},
		surfaces: []turn.Surface{slackSurface()},
		reviews: []turn.Review{
			// Slot one is never read: the turn re-enters at round two.
			{Decision: phase.Failed},
			{Decision: phase.SelfIterate, Notes: "more"},
			{Decision: phase.Done},
		},
	}
	res, err := turn.Run(context.Background(), f, turn.Settings{MaxIterations: 5},
		turn.Input{
			RunID: "t1", Reply: turn.ToolReply(""),
			Resume: true, Round: 2, History: prior,
		})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Decision != phase.Done {
		t.Fatalf("decision = %s, want done", res.Decision)
	}
	if len(f.roundsSeen) != 1 || f.roundsSeen[0] != 3 {
		t.Errorf("executor rounds = %v, want [3] — the round after the re-entry",
			f.roundsSeen)
	}
	if len(f.reviewedRounds) != 2 || f.reviewedRounds[0] != 2 || f.reviewedRounds[1] != 3 {
		t.Errorf("reviewed rounds = %v, want [2 3]", f.reviewedRounds)
	}
	if res.Rounds != 3 {
		t.Errorf("rounds = %d, want 3", res.Rounds)
	}
	assertOneEntryPerIteration(t, res.Iterations)
}

// A PARKED ROW THAT CANNOT SAY WHERE IT STOPPED (a damaged one) resumes at
// round one. Zero is not a round: taken literally the loop would run an extra
// one and file its ledger entry under iteration zero.
func TestAResumedTurnWithNoParkedRoundStartsAtOne(t *testing.T) {
	t.Parallel()
	f := &fake{
		works:    []turn.Work{delivered("back")},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.SelfIterate}, {Decision: phase.Done}},
	}
	res, err := turn.Run(context.Background(), f, turn.Settings{MaxIterations: 2},
		turn.Input{RunID: "t1", Reply: turn.ToolReply(""), Resume: true, Round: 0})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Decision != phase.Done {
		t.Fatalf("decision = %s, want done", res.Decision)
	}
	if len(f.reviewedRounds) != 2 || f.reviewedRounds[0] != 1 || f.reviewedRounds[1] != 2 {
		t.Errorf("reviewed rounds = %v, want [1 2]", f.reviewedRounds)
	}
}

// THE RE-ENTERED ROUND RUNS EVEN PAST THE CAP. `max_iterations` is
// founder-owned and edited live while a detached run can be parked for hours,
// so a resume can arrive at a round the budget no longer reaches. It is not a
// new round: its executor run already ran and is waiting to be collected, so
// refusing it would throw away a run the company has paid for and judge
// nothing it did.
func TestTheReEnteredRoundRunsEvenPastALoweredCap(t *testing.T) {
	t.Parallel()
	f := &fake{
		works:    []turn.Work{delivered("back from the box")},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.Done}},
	}
	res, err := turn.Run(context.Background(), f, turn.Settings{MaxIterations: 1},
		turn.Input{RunID: "t1", Reply: turn.ToolReply(""), Resume: true, Round: 4})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if f.resumeRounds != 1 {
		t.Errorf("resume ran %d times — the parked round was refused", f.resumeRounds)
	}
	if f.workRounds != 0 {
		t.Errorf("execute ran %d times — a lowered cap bought the turn extra rounds",
			f.workRounds)
	}
	if res.Decision != phase.Done {
		t.Errorf("decision = %s, want done", res.Decision)
	}
}

// THIS RUN'S FIRST ROUND ALWAYS RUNS, and on a resumed turn that is the parked
// round rather than round one. The clock starts when [turn.Run] is entered, so
// the rounds before the box ran against a different one entirely — a cap read
// against `round > 1` breached before the re-entry had done anything.
func TestAResumedTurnsFirstRoundOutrunsTheWallClockCap(t *testing.T) {
	t.Parallel()
	now := time.Unix(0, 0)
	f := &fake{
		works:    []turn.Work{delivered("back from the box")},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.Done}},
	}
	res, err := turn.Run(context.Background(), f, turn.Settings{
		MaxIterations: 5,
		Deadline:      fleettime.StoredDeadline(now.Add(30 * time.Second)),
		// One minute per read, so the cap is already past by the time the
		// loop reaches its first round boundary.
		Fleet: fleettime.New(func() time.Time { now = now.Add(time.Minute); return now }, nil),
	}, turn.Input{RunID: "t1", Reply: turn.ToolReply(""), Resume: true, Round: 3})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if f.resumeRounds != 1 {
		t.Errorf("resume ran %d times — the cap refused the round it re-entered",
			f.resumeRounds)
	}
	if res.Breach != nil {
		t.Errorf("breach = %+v, want none: the first round always runs", res.Breach)
	}
	if res.Rounds != 3 {
		t.Errorf("rounds = %d, want 3", res.Rounds)
	}
}

// AND WHAT THE BREACH SAYS THIS SEGMENT SPENT IS ITS OWN SHARE, not the turn's:
// the rounds and the time since this segment began, beside the deadline the
// turn passed. A resumed turn that reported the rounds since round one named
// time this segment never spent. The exemption above and this number are two
// different reads of `first`, and only one of them fails when it is wrong.
func TestAResumedTurnsWallClockBreachCountsOnlyItsOwnRounds(t *testing.T) {
	t.Parallel()
	now := time.Unix(0, 0)
	f := &fake{
		works:    []turn.Work{delivered("back from the box")},
		surfaces: []turn.Surface{slackSurface()},
		// One entry, read by every round: the re-entry has to close for the
		// loop to reach a second round boundary, which is the only place the
		// cap can fire.
		reviews: []turn.Review{{Decision: phase.SelfIterate, Notes: "again"}},
	}
	res, err := turn.Run(context.Background(), f, turn.Settings{
		MaxIterations: 5,
		Deadline:      fleettime.StoredDeadline(now.Add(30 * time.Second)),
		// One minute per read, and Run reads once to start the clock and once
		// per round boundary — so the cap is already past when the re-entered
		// round is exempted, and fires at the next boundary.
		Fleet: fleettime.New(func() time.Time { now = now.Add(time.Minute); return now }, nil),
	}, turn.Input{
		RunID: "t1", Reply: turn.ToolReply(""),
		Resume: true, Round: 3,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Breach == nil || res.Breach.Kind != types.GuardScheduledTimeout {
		t.Fatalf("breach = %+v, want a scheduled_timeout", res.Breach)
	}
	// ONE round ran here — the re-entry — however far into the turn it was.
	if !strings.Contains(res.Breach.Detail, "across 1 round(s)") {
		t.Errorf("the breach detail is %q, want it to count the one round this "+
			"run took rather than the turn's three", res.Breach.Detail)
	}
	if res.Rounds != 3 {
		t.Errorf("rounds = %d, want the round the turn reached", res.Rounds)
	}
}

// THE CAP BOUNDS THE TURN, NOT THE SEGMENT. Every executor launch parks the
// turn, so the segment that collects the run is a later call, with a clock of
// its own that began a moment ago — and a cap measured from that start never
// fired: the launching segment ends at its first round, before any boundary,
// and every resumed one started afresh. Given the turn's own deadline, long
// passed, a resumed segment still runs the round it re-entered and starts no
// round after it, however little of its own clock it has spent.
func TestAResumedSegmentIsHeldToTheTurnsDeadline(t *testing.T) {
	t.Parallel()
	began := time.Unix(10_000, 0)
	now := began
	f := &fake{
		works:    []turn.Work{delivered("back from the box")},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.SelfIterate, Notes: "again"}},
	}
	res, err := turn.Run(context.Background(), f, turn.Settings{
		MaxIterations: 5,
		// The turn began two hours before this segment, under a one-hour cap.
		Deadline: fleettime.StoredDeadline(began.Add(-time.Hour)),
		// A second per read: the segment has spent next to nothing of its own.
		Fleet: fleettime.New(func() time.Time { now = now.Add(time.Second); return now }, nil),
	}, turn.Input{RunID: "t1", Reply: turn.ToolReply(""), Resume: true, Round: 2})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if f.resumeRounds != 1 {
		t.Errorf("resume ran %d times, want the re-entered round alone", f.resumeRounds)
	}
	if f.workRounds != 0 {
		t.Errorf("launched %d more rounds past the turn's deadline", f.workRounds)
	}
	if res.Breach == nil || res.Breach.Kind != types.GuardScheduledTimeout {
		t.Fatalf("breach = %+v, want a scheduled_timeout", res.Breach)
	}
}

// assertOneEntryPerIteration is the invariant the restarting counter broke:
// the ledger a turn hands on carries one entry per round it closed, and a
// resumed turn that re-numbered from one appended a second entry under a
// number the suspended half had already used.
func assertOneEntryPerIteration(t *testing.T, records []ledger.Iteration) {
	t.Helper()
	seen := map[int]bool{}
	for _, rec := range records {
		if seen[rec.Iteration] {
			t.Errorf("iteration %d appears twice in %+v", rec.Iteration, records)
		}
		seen[rec.Iteration] = true
	}
}

func TestAFailedResumeIsAnError(t *testing.T) {
	t.Parallel()
	f := &fake{resumeErr: errors.New("no suspended state")}
	if _, err := turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Resume: true, Reply: turn.NoReply()}); err == nil {
		t.Error("a broken resume was reported as a turn outcome")
	}
}

func TestTheDelegationCapEndsTheTurnBeforeAnyPhaseRuns(t *testing.T) {
	t.Parallel()
	f := &fake{}
	res, err := turn.Run(context.Background(), f,
		turn.Settings{MaxIterations: 5, DelegationDepthLimit: 2},
		turn.Input{RunID: "t1", Depth: 2, Reply: turn.NoReply()})
	if err != nil {
		t.Fatalf("a breach was reported as an error: %v", err)
	}
	if res.Decision != phase.Failed {
		t.Errorf("decision = %s, want failed", res.Decision)
	}
	if res.Breach == nil || res.Breach.Kind != types.GuardDepthCap {
		t.Errorf("breach = %+v, want depth_cap", res.Breach)
	}
	if f.workRounds != 0 {
		t.Error("a phase ran past the depth cap")
	}
}

func TestADepthLimitOfZeroDisablesTheCap(t *testing.T) {
	t.Parallel()
	f := &fake{
		works:    []turn.Work{delivered("x")},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.Done}},
	}
	res, _ := turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Depth: 99, Reply: turn.ToolReply("")})
	if res.Decision != phase.Done {
		t.Errorf("decision = %s, want the cap disabled", res.Decision)
	}
}

func TestAReviewerThatGivesUpEndsTheTurnWithoutABreach(t *testing.T) {
	t.Parallel()
	f := &fake{
		works:    []turn.Work{delivered("x")},
		surfaces: []turn.Surface{slackSurface()},
		reviews:  []turn.Review{{Decision: phase.Failed, Notes: "cannot be done"}},
	}
	res, _ := turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Reply: turn.ToolReply("")})
	if res.Decision != phase.Failed {
		t.Errorf("decision = %s, want failed", res.Decision)
	}
	if res.Breach != nil {
		t.Errorf("breach = %+v — no guard fired, so none may be reported", res.Breach)
	}
	if res.LastReview == nil || res.LastReview.Notes != "cannot be done" {
		t.Errorf("the reviewer's reason was lost: %+v", res.LastReview)
	}
}

func TestAPhaseThatBrokeIsAnErrorNotAFailedTurn(t *testing.T) {
	t.Parallel()
	// The distinction the loop's doc comment exists to keep: "the model did
	// not finish" and "the process is broken" must not be one condition.
	boom := errors.New("provider unreachable")
	for name, f := range map[string]*fake{
		"executor": {workErr: boom},
		"review": {
			works:    []turn.Work{delivered("x")},
			surfaces: []turn.Surface{slackSurface()},
			revErr:   boom,
		},
	} {
		if _, err := turn.Run(context.Background(), f, settings(),
			turn.Input{RunID: "t1", Reply: turn.ToolReply("")}); !errors.Is(err, boom) {
			t.Errorf("%s: err = %v, want the phase's own", name, err)
		}
	}
}

func TestNoPhasesIsRefused(t *testing.T) {
	t.Parallel()
	if _, err := turn.Run(context.Background(), nil, settings(), turn.Input{}); err == nil {
		t.Error("a nil Phases ran a turn")
	}
}

// An unset Reply is a CALLER BUG and must not run, because the turn it would
// run is one with no delivery gate at all: Check's two corrections and
// OverrideDone all read this field, and an empty value skips every one of them
// silently. The ordinary dispatch path omitted it and this suite did not,
// which is exactly why nothing here went red while production had no gate.
func TestAnUnsetReplyIsRefused(t *testing.T) {
	t.Parallel()
	f := &fake{
		works:   []turn.Work{{Text: "a"}},
		reviews: []turn.Review{{Decision: phase.Done}},
	}
	_, err := turn.Run(context.Background(), f, settings(), turn.Input{RunID: "t1"})
	if err == nil {
		t.Fatal("a turn ran with no Reply, so it ran with no delivery gate")
	}
	// The message has to name the field and where the value comes from: the
	// reader is whoever added the call site that forgot it.
	for _, want := range []string{"Input.Reply", "ReplyFor"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to mention %q", err, want)
		}
	}
	if f.workRounds != 0 {
		t.Errorf("the executor ran %d times before the refusal, want 0", f.workRounds)
	}
}

// A value this build does not know is refused for the same reason, and it is
// reachable rather than theoretical: a parked run carries its Reply
// as a stored string and is resumed by whatever build is running then.
func TestAnUnknownReplyValueIsRefused(t *testing.T) {
	t.Parallel()
	f := &fake{
		works:   []turn.Work{{Text: "a"}},
		reviews: []turn.Review{{Decision: phase.Done}},
	}
	if _, err := turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Reply: turn.Reply{Kind: turn.ReplyKind("carrier-pigeon")}}); err == nil {
		t.Error("an unrecognised Reply ran a turn")
	}
}

// THE SURFACE THE PHASE REPORTS is what the check judges, not one assumed in
// advance: the phase builds its own surface as it runs, and judging a real
// delivery against a catalogue built before reads it as no delivery at all.
func TestTheReportedSurfaceIsWhatTheCheckJudges(t *testing.T) {
	t.Parallel()
	f := &fake{
		works: []turn.Work{{
			Outcome: turn.OutcomeDelivered, Summary: "posted",
			Deliveries: []string{"discovered_post"},
			Calls:      []ledger.Call{{Name: "discovered_post"}},
		}},
		// The tool is on the surface the phase reports and on no list built
		// before it.
		surfaces: []turn.Surface{{
			Catalogue:  []string{"discovered_post"},
			Deliveries: map[string]string{"discovered_post": "test"},
		}},
		reviews: []turn.Review{{Decision: phase.Done}},
	}
	res, _ := turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Reply: turn.ToolReply("")})
	if res.Decision != phase.Done {
		t.Errorf("decision = %s: a mid-run activation was not seen", res.Decision)
	}
}

// The scheduled wall-clock cap. It was documented (docs/concepts/scheduling.md),
// had a GuardKind reserved for it, and was enforced NOWHERE — the value rode a
// Payload key nothing read, so a scheduled turn ran until its round cap.
func TestAScheduledTurnStopsAtItsWallClockCap(t *testing.T) {
	t.Parallel()
	now := time.Unix(0, 0)
	f := &fake{
		works:   []turn.Work{{Text: "a"}, {Text: "b"}, {Text: "c"}},
		reviews: []turn.Review{{Decision: phase.SelfIterate}, {Decision: phase.SelfIterate}, {Decision: phase.Done}},
	}
	res, err := turn.Run(context.Background(), f, turn.Settings{
		MaxIterations: 5,
		Deadline:      fleettime.StoredDeadline(now.Add(90 * time.Second)),
		// One minute passes per read; Run reads once per round boundary.
		Fleet: fleettime.New(func() time.Time { now = now.Add(time.Minute); return now }, nil),
	}, turn.Input{RunID: "t-1", Reply: turn.NoReply()})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Breach == nil || res.Breach.Kind != types.GuardScheduledTimeout {
		t.Fatalf("breach = %+v, want a scheduled_timeout", res.Breach)
	}
	// ROUND ONE ALWAYS RUNS. A cap that refused before any work started
	// would report a turn as timed out having done nothing.
	if res.Rounds < 1 {
		t.Errorf("rounds = %d, want at least the first", res.Rounds)
	}
	// And it stopped BEFORE the round cap, which is the point.
	if res.Rounds >= 5 {
		t.Errorf("rounds = %d — the cap did not stop the loop", res.Rounds)
	}
	if !strings.Contains(res.Breach.Detail, "cap") {
		t.Errorf("the breach does not explain itself: %q", res.Breach.Detail)
	}
}

// Every other trigger carries no cap, and an unbounded turn must not acquire
// one by accident.
func TestAnUncappedTurnRunsItsRounds(t *testing.T) {
	t.Parallel()
	f := &fake{
		works:   []turn.Work{{Text: "a"}},
		reviews: []turn.Review{{Decision: phase.Done}},
	}
	res, err := turn.Run(context.Background(), f, turn.Settings{
		MaxIterations: 3,
		Fleet:         fleettime.New(func() time.Time { return time.Unix(0, 0).Add(24 * time.Hour) }, nil),
	}, turn.Input{RunID: "t-2", Reply: turn.NoReply()})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Breach != nil {
		t.Errorf("an uncapped turn breached: %+v", res.Breach)
	}
}

// --- what a broken turn already did to the world --------------------------

// A BROKEN PHASE STILL SAYS WHAT IT DID. The dispatcher spends a trigger on
// this answer — a turn that acted is given up rather than redelivered — so the
// fact has to survive the error return that used to discard it.
func TestABrokenRoundStillReportsWhatItAlreadyWroteOutside(t *testing.T) {
	t.Parallel()
	f := &fake{
		works:    []turn.Work{{Calls: []ledger.Call{{Name: "tracker_comment"}}}},
		surfaces: []turn.Surface{{Deliveries: map[string]string{"tracker_comment": "test"}}},
		workErr:  errors.New("the provider went away mid-loop"),
	}
	res, err := turn.Run(t.Context(), f, turn.Settings{MaxIterations: 3}, turn.Input{RunID: "t1", Reply: turn.NoReply()})
	if err == nil {
		t.Fatal("Run returned no error for a broken phase")
	}
	if !res.Acted {
		t.Error("the turn commented on an issue and then broke, and reported " +
			"that nothing had happened — a redelivery would comment again")
	}
}

// THE ZERO ANSWER IS THE SAFE ONE. A phase that broke before any call is the
// transient case, and it must keep its retry.
func TestARoundThatBrokeBeforeCallingAnythingReportsNothing(t *testing.T) {
	t.Parallel()
	f := &fake{workErr: errors.New("no model chain for this phase")}
	res, err := turn.Run(t.Context(), f, turn.Settings{MaxIterations: 3}, turn.Input{RunID: "t1", Reply: turn.NoReply()})
	if err == nil {
		t.Fatal("Run returned no error for a broken phase")
	}
	if res.Acted {
		t.Error("a phase that never called anything claimed to have acted, " +
			"which would discard a trigger worth retrying")
	}
}

// A ROUND THAT ONLY READ THE WORLD COMES BACK. A web search and an SSH read
// both reach outside the process, and neither changes anything a redelivery
// would repeat, so a round that made only those and broke keeps its retry —
// while the same round that also asked a colleague is given up, since a
// redelivery would ask again.
//
// Mutation: drop the read-only clause from Acted, and the reading round is
// given up as one that wrote.
func TestABrokenRoundThatOnlyReadTheWorldComesBack(t *testing.T) {
	t.Parallel()
	surface := turn.Surface{
		Catalogue:      []string{"web_search", "ssh_read", "a2a_ask"},
		KnownReads:     []string{"web_search", "ssh_read"},
		KnownOpenWorld: []string{"web_search", "ssh_read", "a2a_ask"},
	}
	read := []ledger.Call{{Name: "web_search"}, {Name: "ssh_read"}}
	for name, tc := range map[string]struct {
		calls   []ledger.Call
		abandon bool
	}{
		"it only read":         {calls: read},
		"it asked a colleague": {calls: append(slices.Clone(read), ledger.Call{Name: "a2a_ask"}), abandon: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := &fake{
				works:    []turn.Work{{Calls: tc.calls}},
				surfaces: []turn.Surface{surface},
				workErr:  errors.New("the provider went away mid-loop"),
			}
			res, err := turn.Run(t.Context(), f, turn.Settings{MaxIterations: 3},
				turn.Input{RunID: "t1", Reply: turn.NoReply()})
			if err == nil {
				t.Fatal("Run returned no error for a broken phase")
			}
			if res.Acted != tc.abandon {
				t.Errorf("Acted = %v, want %v", res.Acted, tc.abandon)
			}
			if _, abandon := turn.Abandon(res, err); abandon != tc.abandon {
				t.Errorf("Abandon = %v, want %v", abandon, tc.abandon)
			}
		})
	}
}

// A REVIEW FAILURE IS THE WORST CASE, and the one an executor-shaped fix
// misses: the executor phase completed IN FULL — every write landed — and the
// break is one frame later. The record is the executor's Work, which this
// frame is still holding.
func TestABrokenReviewCarriesTheExecutorsWrites(t *testing.T) {
	t.Parallel()
	f := &fake{
		works:    []turn.Work{{Summary: "posted", Calls: []ledger.Call{{Name: "chat_post"}}}},
		surfaces: []turn.Surface{{Deliveries: map[string]string{"chat_post": "test"}}},
		revErr:   errors.New("the reviewer's provider went away"),
	}
	res, err := turn.Run(t.Context(), f, turn.Settings{MaxIterations: 3}, turn.Input{RunID: "t1", Reply: turn.NoReply()})
	if err == nil {
		t.Fatal("Run returned no error for a broken review")
	}
	if !res.Acted {
		t.Error("the executor posted and the REVIEWER broke, and the turn " +
			"reported nothing had happened")
	}
}

// ACCUMULATED, NEVER ASSIGNED. Round one posts; round two reads and breaks. A
// per-round answer would let the quiet round un-say what the loud one did.
func TestAQuietRoundDoesNotUnsayAnEarlierWrite(t *testing.T) {
	t.Parallel()
	f := &fake{
		works: []turn.Work{
			{Summary: "posted", Calls: []ledger.Call{{Name: "chat_post"}}},
			{Summary: "read", Calls: []ledger.Call{{Name: "chat_history"}}},
		},
		surfaces: []turn.Surface{{
			Deliveries: map[string]string{"chat_post": "test"},
			KnownReads: []string{"chat_history"},
		}},
		reviews: []turn.Review{{Decision: phase.SelfIterate, Notes: "again"}},
		revErr:  nil,
	}
	// Round two breaks in Review, after a read-only round.
	f.works[1].Calls = []ledger.Call{{Name: "chat_history"}}
	res, err := turn.Run(t.Context(), f, turn.Settings{MaxIterations: 2}, turn.Input{RunID: "t1", Reply: turn.NoReply()})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.Acted {
		t.Error("round two only read, and the turn forgot that round one posted")
	}
}

// AN ANSWER THAT OWES A CHAT POST IS NOT DISCHARGED ON THE TRACKER.
//
// A seat asked a decision on a work item and promised to report the outcome
// in a chat channel; the answer wakes it from the TRACKER, owing the chat
// surface. A round that only comments on the item — a real delivery, on the
// surface the wake came from — is sent back rather than closed, and the round
// that posts on the owed surface ends the turn. Without this the person who
// answered was told the outcome would be posted, and it never was.
func TestAnOwedChatPostIsNotDischargedByATrackerComment(t *testing.T) {
	t.Parallel()
	surface := turn.Surface{
		Catalogue: []string{"comment_on_work_item", "slack_post"},
		Deliveries: map[string]string{
			"comment_on_work_item": "work",
			"slack_post":           "slack",
		},
	}
	commented := turn.Work{
		Outcome: turn.OutcomeDelivered, Summary: "noted the choice on the item",
		Text: "noted", Calls: []ledger.Call{{Name: "comment_on_work_item"}},
	}
	posted := turn.Work{
		Outcome: turn.OutcomeDelivered, Summary: "posted the outcome",
		Text: "posted", Calls: []ledger.Call{{Name: "slack_post"}},
	}
	f := &fake{
		works:    []turn.Work{commented, posted},
		surfaces: []turn.Surface{surface},
		reviews:  []turn.Review{{Decision: phase.Done}},
	}
	res, err := turn.Run(context.Background(), f, settings(),
		turn.Input{RunID: "t1", Reply: turn.ToolReply("slack")})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if f.workRounds != 2 {
		t.Fatalf("the executor ran %d round(s), want two — the tracker-only "+
			"round closed a turn that owed a chat post", f.workRounds)
	}
	if !strings.Contains(at(f.notesSeen, 2), "slack") {
		t.Errorf("the correction does not name the owed surface: %q", at(f.notesSeen, 2))
	}
	if res.Decision != phase.Done || res.Artifact != "posted" {
		t.Errorf("the turn ended %s with %q, want done on the post", res.Decision, res.Artifact)
	}
}

// THE INCIDENT THROUGH THE LOOP. Round one comments on the item and stops
// without submitting; the reviewer sends it back to re-read the item first;
// round two re-reads and cites the comment. That round must reach the
// reviewer — whose `done` must stand — rather than be corrected for not
// delivering a second time, which the prior-work ledger forbids it to do.
func TestARoundSentBackAfterDeliveringIsNotMadeToDeliverAgain(t *testing.T) {
	t.Parallel()
	f := &fake{
		works: []turn.Work{
			{
				Outcome: turn.OutcomeIncomplete, Rescued: true, Text: "acknowledged it",
				Calls: []ledger.Call{{Name: "comment_on_work_item"}},
			},
			{
				Outcome: turn.OutcomeDelivered, Summary: "re-read the item",
				Deliveries: []string{"comment_on_work_item"},
				Calls:      []ledger.Call{{Name: "get_work_item"}},
			},
		},
		surfaces: []turn.Surface{trackerSurface()},
		reviews: []turn.Review{
			{Decision: phase.SelfIterate, Notes: "read the item before answering"},
			{Decision: phase.Done},
		},
	}
	res, err := turn.Run(context.Background(), f, turn.Settings{MaxIterations: 3},
		turn.Input{RunID: "t1", Reply: turn.ToolReply("work")})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Decision != phase.Done || res.Breach != nil {
		t.Fatalf("decision = %s, breach = %+v, want done: the turn answered in round one",
			res.Decision, res.Breach)
	}
	if f.workRounds != 2 || f.revRounds != 2 {
		t.Errorf("executor %d, review %d, want 2 of each — round two was corrected "+
			"before review, or the reviewer's done was overturned", f.workRounds, f.revRounds)
	}
	// THE LAST ROUND'S, deliberately — see Result.Delivered. Round two
	// delivered nothing of its own, and what the gates ask is a different
	// question from what the turn's end on the executor log records.
	if res.Delivered {
		t.Error("Result.Delivered reports the last round as having delivered")
	}
}
