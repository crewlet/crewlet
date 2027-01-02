package sandbox

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
)

// ONLY WHO A QUESTION WAS PUT TO ANSWERS IT IN THE CONVERSATION (ADR-0077).
// One turn works for one writer (ADR-0109), so a reply in the run's thread
// answers only where its writer is a seat of the question's audience, as the
// chart has it when the reply comes, or the run's requester. A stranger, a credential and
// a seat outside the audience are not the answer, and a row naming nobody
// admits nobody.
//
// AN APPROVAL IS ITS AUDIENCE'S ALONE, people every one, while the requester may
// be an agent; what the run's agent asks with its harness's own tool is any question.
//
// Mutations, each red: drop putTo from Reply.Best (Sam's reply in Ada's thread answers
// Ada's question); admit the requester whatever is asked (an agent allows the step).
func TestOnlyWhoAQuestionWasPutToAnswersItInTheConversation(t *testing.T) {
	t.Parallel()
	asked := time.Unix(1_700_000_000, 0).UTC()
	parked := func(requester string, audience ...string) PendingRun {
		return PendingRun{TurnID: "t1", AgentHandle: "swe", Status: StatusAwaiting,
			ConversationKey: answerOnTheDM.Identity, PartitionKey: answerOnTheDM.Partition,
			AskedAt: asked, Requester: requester, Audience: strings.Join(audience, ",")}
	}
	prompted := func(kind PromptKind, requester string, audience ...string) PendingRun {
		run := parked(requester, audience...)
		run.HarnessPrompt = &HarnessPrompt{Kind: kind}
		return run
	}
	reply := func(writer string) Reply {
		return Reply{Conv: answerOnTheDM, Events: []*events.Event{replyAt("use main", asked.Add(time.Second))},
			Writer: writer, Says: true}
	}
	for name, tc := range map[string]struct {
		run     PendingRun
		writer  string
		answers bool
	}{
		"the requester":                      {parked("ada", "cto"), "ada", true},
		"a seat of the audience":             {parked("ada", "cto", "qa"), "qa", true},
		"the lead a fallback question names": {parked("", "cto"), "cto", true},
		"a seat outside the audience":        {parked("ada", "cto"), "sam", false},
		"a writer who holds no seat":         {parked("ada", "cto"), "", false},
		"a row naming nobody":                {parked(""), "sam", false},
		"who a step was put to":              {prompted(PromptStep, "qa", "cto"), "cto", true},
		"the requester of a step's run":      {prompted(PromptStep, "qa", "cto"), "qa", false},
		"the requester of a plan's run":      {prompted(PromptPlan, "qa", "cto"), "qa", false},
		"the requester, asked by its agent":  {prompted(PromptQuestions, "qa", "cto"), "qa", true},
	} {
		if _, got, err := reply(tc.writer).Best(t.Context(), []PendingRun{tc.run}, &labelled{}); err != nil ||
			got != tc.answers {
			t.Errorf("%s: a reply by %q answers = %v, want %v", name, tc.writer, got, tc.answers)
		}
	}
}

// parkedOnAQuestionPutTo is a coordinator rig whose run t1 is parked on a
// question its park put to audience.
func parkedOnAQuestionPutTo(t *testing.T, audience ...string) *coordRig {
	t.Helper()
	return parkedOnAQuestionFor(t, nil, audience...)
}

// parkedOnAQuestionFor is [parkedOnAQuestionPutTo] for a run that works for
// whom (nil: the run's own work), as a turn a colleague's write woke records it.
func parkedOnAQuestionFor(t *testing.T, whom *types.WorkingFor, audience ...string) *coordRig {
	t.Helper()
	return parkedOn(t, whom, Ask{Question: "which branch?", To: AskToManager, Decision: choosing("which branch?")},
		audience...)
}

// parkedOn is [parkedOnAQuestionFor] whose run asked ask.
func parkedOn(t *testing.T, whom *types.WorkingFor, ask Ask, audience ...string) *coordRig {
	t.Helper()
	rig := newCoordRig(t)
	rig.audience.resolves(Audience{Handles: audience})
	rig.launchWith("t1", func(run *PendingRun) { run.WorkingFor = whom })
	rig.ask("t1", ask)
	rig.runner.Finish(Result{})
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	return rig
}

// A REPLY BY SOMEBODY THE QUESTION WAS NOT PUT TO RUNS AS ITS OWN TURN, and the
// run stays parked on its question: the reply is the ordinary message it is,
// worked for its own writer.
func TestAReplyBySomebodyTheQuestionWasNotPutToLeavesTheRunParked(t *testing.T) {
	t.Parallel()
	rig := parkedOnAQuestionPutTo(t, "cto")
	reply := chatReply(answerOnTheDM, "use main", nil)
	reply.Writer = "sam"
	disposition, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe", reply)
	if err != nil || disposition != AnswerNotMine {
		t.Fatalf("disposition = %q, %v, want %q: Sam was never asked", disposition, err, AnswerNotMine)
	}
	if got := rig.get("t1"); got.Status != StatusAwaiting || got.Answer != nil {
		t.Fatalf("run = %q with answer %+v, want it still waiting on its question", got.Status, got.Answer)
	}
	reply.Writer = "cto"
	if disposition, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe", reply); err != nil ||
		disposition != AnswerConsumed {
		t.Fatalf("the cto's reply = %q, %v, want %q: the question was put to them", disposition, err,
			AnswerConsumed)
	}
}

// NO AGENT ALLOWS A STEP, NOT EVEN ONE THE QUESTION WAS PUT TO, whose seat a person
// held when the run parked: who may answer is asked about the run the reply is for, as
// the reply arrives. The agent's reply runs as its own turn, and the step waits on.
//
// Mutation: ask whether the writer may answer without saying what, and the agent's
// reply lets the step through.
func TestNoAgentAllowsAStepInTheConversation(t *testing.T) {
	t.Parallel()
	const question = "May swe run `npm publish`?"
	step := StepID("Bash", []byte(`{"command":"npm publish"}`))
	rig := parkedOn(t, nil, Ask{Question: question, To: AskToRequester, Decision: PromptDecision(PromptStep, question, nil),
		Prompt: &HarnessPrompt{Kind: PromptStep, Step: step}}, "qa", "cto")
	rig.audience.agentNow("qa")
	reply := chatReply(answerOnTheDM, "yes, go ahead", nil)
	reply.Writer = "qa"
	disposition, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe", reply)
	if err != nil || disposition != AnswerNotMine {
		t.Fatalf("an agent's reply = %q, %v, want %q", disposition, err, AnswerNotMine)
	}
	if got := rig.get("t1"); got.Status != StatusAwaiting || got.Answer != nil || len(got.AllowedSteps) != 0 {
		t.Fatalf("run = %q with answer %+v and steps %+v, want it still waiting on a person", got.Status, got.Answer,
			got.AllowedSteps)
	}
	reply.Writer = "cto"
	if disposition, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe", reply); err != nil ||
		disposition != AnswerConsumed {
		t.Fatalf("a person's reply = %q, %v, want %q", disposition, err, AnswerConsumed)
	}
}

// THE HOLDER IS READ WHEN THE ANSWER ARRIVES, never at the park: a seat whose
// person was suspended since (a vendor still delivers their chat), or which
// nobody holds, answers nothing, and the reply runs as its own turn. A
// directory that cannot say defers the reply, spent neither on the run nor
// on an ordinary turn.
//
// Mutation: drop the MayAnswer check from the coordinator, and the suspended
// lead's reply answers the question.
func TestAQuestionsSeatAnswersOnlyWhileItsHolderMayAct(t *testing.T) {
	t.Parallel()
	t.Run("a holder who may not act now", func(t *testing.T) {
		t.Parallel()
		rig := parkedOnAQuestionPutTo(t, "cto")
		rig.audience.mayNotAct("cto")
		reply := chatReply(answerOnTheDM, "use main", nil)
		reply.Writer = "cto"
		disposition, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe", reply)
		if err != nil || disposition != AnswerNotMine {
			t.Fatalf("disposition = %q, %v, want %q", disposition, err, AnswerNotMine)
		}
		if got := rig.get("t1"); got.Status != StatusAwaiting || got.Answer != nil {
			t.Fatalf("run = %q with answer %+v, want it still waiting on its question", got.Status, got.Answer)
		}
	})
	t.Run("a directory that cannot say", func(t *testing.T) {
		t.Parallel()
		rig := parkedOnAQuestionPutTo(t, "cto")
		rig.audience.unknown(errors.New("the identity directory is behind"))
		reply := chatReply(answerOnTheDM, "use main", nil)
		reply.Writer = "cto"
		disposition, err := rig.coordinator.TryResumeFromAnswer(t.Context(), "swe", reply)
		if disposition != AnswerDeferred || err == nil {
			t.Fatalf("disposition = %q, %v, want %q with the cause", disposition, err, AnswerDeferred)
		}
		if got := rig.get("t1"); got.Status != StatusAwaiting || got.Answer != nil {
			t.Fatalf("run = %q with answer %+v, want it still waiting on its question", got.Status, got.Answer)
		}
	})
}

// A QUESTION PUT TO THE ADMINISTRATORS IS ANSWERED BY ONE, whoever that is when
// the reply comes, and by nobody else; a directory that can't say keeps the
// reply's place. The directory is asked about the writer of a reply in the
// question's own conversation alone.
//
// Mutations, each red: take anybody's reply once the administrators are asked;
// read a directory that can't say as "no administrator"; ask it of a message in
// another conversation.
func TestAQuestionForTheAdministratorsIsAnsweredByOne(t *testing.T) {
	t.Parallel()
	asked := time.Unix(1_700_000_000, 0).UTC()
	run := PendingRun{TurnID: "t1", AgentHandle: "swe", Status: StatusAwaiting, Question: "May swe publish?",
		ConversationKey: answerOnTheDM.Identity, PartitionKey: answerOnTheDM.Partition, AskedAt: asked}
	from := func(writer string, conv ConversationRef) Reply {
		return Reply{Conv: conv, Events: []*events.Event{replyAt("yes", asked.Add(time.Second))}, Writer: writer, Says: true}
	}
	spy := &audienceSpy{answer: Audience{Administrators: true}, admins: map[string]bool{"root": true}}
	for writer, want := range map[string]bool{"root": true, "sam": false, "": false} {
		if _, got, err := from(writer, answerOnTheDM).Best(t.Context(), []PendingRun{run}, spy); err != nil || got != want {
			t.Errorf("a reply by %q answers = %v, %v, want %v", writer, got, err, want)
		}
	}
	untold := errors.New("it is behind")
	for name, unread := range map[string]*audienceSpy{
		"chart":     {answer: spy.answer, admins: spy.admins, untold: untold},
		"directory": {answer: spy.answer, admins: spy.admins, unlisted: untold},
	} {
		if on, got, err := from("root", answerOnTheDM).Best(t.Context(), []PendingRun{run}, unread); !errors.Is(err, untold) ||
			got || on.TurnID != "t1" {
			t.Errorf("with a %s that can't say: %v, %v on run %q, want the error on t1", name, got, err, on.TurnID)
		}
	}
	spy.unlisted = untold
	elsewhere := ConversationRef{Identity: "chat:elsewhere", Partition: "chat:elsewhere"}
	if _, got, err := from("root", elsewhere).Best(t.Context(), []PendingRun{run}, spy); err != nil || got {
		t.Errorf("a message in another conversation answers = %v, %v, want it read as nothing of the question's", got, err)
	}
}

// AN EVENT NAMES THE FIRST OF THOSE ASKED, in the order the chart names them: a
// team is every person in the asking seat's unit, which nothing else bounds.
//
// Mutation: announce every seat.
func TestAnEventNamesTheFirstOfThoseAsked(t *testing.T) {
	t.Parallel()
	whole := Audience{}
	for i := range MaxAudienceHandles + 44 {
		whole.Handles = append(whole.Handles, fmt.Sprintf("person-%04d", i))
	}
	got := whole.Announced()
	if len(got) != MaxAudienceHandles || !slices.Equal(got, whole.Handles[:MaxAudienceHandles]) {
		t.Errorf("the event names %d seats, want the first %d", len(got), MaxAudienceHandles)
	}
	if !whole.Includes(whole.Handles[len(whole.Handles)-1], false) {
		t.Error("the last of a team isn't asked, want the bound on what an event names alone")
	}
}
