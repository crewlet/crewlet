package livestate_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

const janesThread executorkeep.EmailHeld = "email:0193f0c3-0d5e-7a14-8b2f-61c9e2d0a7f7"

// holding marks a frame with what its turn holds of its agent's emails.
func holding(held executorkeep.EmailHeld) func(*livestate.Envelope) {
	return func(e *livestate.Envelope) { e.Emails = held }
}

// zebraState is a seat whose live state is full of an email's words: a call that began before its turn read any and
// then failed, and an executor that parked on a question. later is what each later frame says that its turn holds.
func zebraState(later executorkeep.EmailHeld) *livestate.LiveState {
	s := livestate.New()
	call := map[string]any{"agent_id": "Lead", "turn_id": "tn-1", "phase": "execute", "iteration": 0, "model": "claude-opus-5"}
	s.Apply(env("executor_launched", map[string]any{"agent_id": "Lead", "turn_id": "tn-0", "role": "Lead", "agent_handle": "lead",
		"harness": "claude-code", "launch_id": "l-1", "task": "zebra"}, at("2026-10-27T23:15:00Z"), id("sr")))
	s.Apply(env("executor_asked", map[string]any{"agent_id": "Lead", "turn_id": "tn-0", "launch_id": "l-1", "question": "zebra?",
		"question_context": "zebra"}, at("2026-10-27T23:15:30Z"), id("sq"), holding(later)))
	s.Apply(env("agent_phase_started", with(call, map[string]any{"user_prompt": "zebra", "trigger": map[string]any{"summary": "zebra"}}),
		at("2026-10-27T23:16:00Z"), id("ps")))
	s.Apply(env("agent_turn_progress", with(call, map[string]any{"round_num": 1, "response": "zebra", "tool_executions": []any{
		map[string]any{"name": "read_email", "output": "zebra"}}}), at("2026-10-27T23:16:01Z"), id("pp"), holding(later)))
	s.Apply(env("agent_phase_completed", with(call, map[string]any{"failed": true, "error_kind": "timeout",
		"error": "the harness ended with status 1:\nzebra"}), at("2026-10-27T23:16:02Z"), id("pc"), holding(later)))
	return s
}

// THE LIVE WORDS OF A TURN THAT HOLDS EMAILS ASK THE RIGHT TO THOSE EMAILS beside the seat's body, in every shape a
// seat's live state is sent in, from the first frame that says so: whoever reads the trail alone is shown what the seat
// does and how it failed, in the engine's own line, and that the words are withheld. Whoever has both reads them, and a
// turn that holds none is shown as it always was.
//
// Mutations, each red: ask the body alone in either mask of a call, in the executor's or for a failure, or take a later
// frame's mark for none.
func TestTheLiveWordsOfATurnThatHoldsEmailsAskTheRightToThem(t *testing.T) {
	t.Parallel()
	shapes := func(s *livestate.LiveState, r livestate.Reach) map[string]string {
		overlay := s.AgentOverlay("Lead")
		call, runs := soleCall(t, overlay.LiveCalls), s.ActiveExecutors()
		if call == nil || overlay.LastError == nil || len(runs) != 1 || runs[0].Question == "" {
			t.Fatalf("the state holds %+v and %+v, so this asserts nothing", overlay, runs)
		}
		return map[string]string{
			"the call":     wireOf(t, livestate.MaskCall(call, r)),
			"a lean call":  wireOf(t, livestate.MaskCall(call.Without(livestate.CallVersions{}), r)),
			"the overlay":  wireOf(t, overlay.For(r)),
			"a pushed row": wireOf(t, livestate.MaskRow(s.OverlayRows([]string{"Lead"})[0], r)),
			"the executor": wireOf(t, runs[0].For(r)),
		}
	}
	trail := livestate.Reach{Body: true, Tracker: true, Config: true}
	both := trail
	both.Emails = true
	for shape, sent := range shapes(zebraState(janesThread), trail) {
		if strings.Contains(sent, "zebra") {
			t.Errorf("%s has an email's words for who may not read it: %s", shape, sent)
		}
		if !strings.Contains(sent, `"body_withheld":true`) || !strings.Contains(sent, string(janesThread)) {
			t.Errorf("%s doesn't say that its words are withheld and why: %s", shape, sent)
		}
		if shape == "the overlay" && !strings.Contains(sent, `"detail":"the harness ended with status 1"`) {
			t.Errorf("the overlay doesn't say how the turn failed: %s", sent)
		}
	}
	for shape, sent := range shapes(zebraState(janesThread), both) {
		if !strings.Contains(sent, "zebra") {
			t.Errorf("%s has no words for who may read the emails: %s", shape, sent)
		}
	}
	for shape, sent := range shapes(zebraState(executorkeep.EmailNone), trail) {
		if !strings.Contains(sent, "zebra") || strings.Contains(sent, `"body_withheld":true`) {
			t.Errorf("%s of a turn without emails lost its words: %s", shape, sent)
		}
	}
}

// A CALL HOLDS WHAT ITS FAILURE SAYS TOO: of an email that a tool handed over since the call's last round, the phase that
// died is the only event that tells.
//
// Mutation: leave the failure's mark off the call it freezes.
func TestACallThatFailedHoldsWhatItsFailureSays(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	call := map[string]any{"agent_id": "Lead", "turn_id": "tn-1", "phase": "execute", "iteration": 0}
	s.Apply(env("agent_phase_started", with(call, map[string]any{"user_prompt": "Read your mail."}),
		at("2026-10-27T23:16:00Z"), id("ps")))
	s.Apply(env("agent_phase_completed", with(call, map[string]any{"failed": true, "response": "zebra", "error": "it stopped"}),
		at("2026-10-27T23:16:02Z"), id("pc"), holding(janesThread)))
	failed := soleCall(t, s.AgentOverlay("Lead").LiveCalls)
	if failed == nil || !failed.Failed || failed.Response != "zebra" {
		t.Fatalf("the call stands as %+v, so this asserts nothing", failed)
	}
	if sent := wireOf(t, livestate.MaskCall(failed, livestate.Reach{Body: true, Tracker: true, Config: true})); strings.Contains(sent, "zebra") {
		t.Errorf("who may not read the email is shown its words: %s", sent)
	}
}

// A QUESTION THAT A RUN KEEPS AS A MEET CARRIES IT ON can quote what the run had read as it asked, whatever the start of
// its next job says of emails.
//
// Mutation: leave out in keepQuestion what the run held as it asked.
func TestAQuestionKeptBesideAMeetKeepsWhatItsRunHadRead(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	run := map[string]any{"agent_id": "Lead", "turn_id": "tn-1", "agent_handle": "lead"}
	s.Apply(env("executor_asked", with(run, map[string]any{"launch_id": "l-1", "question": "zebra?"}),
		at("2026-10-27T23:15:01Z"), id("sa"), holding(janesThread)))
	s.Apply(env("executor_launched", with(run, map[string]any{"launch_id": "l-2", "asked_in": "l-1"}),
		at("2026-10-27T23:15:02Z"), id("sr")))
	kept := s.ActiveExecutors()
	if len(kept) != 1 || kept[0].LaunchID != "l-2" || kept[0].Question != "zebra?" {
		t.Fatalf("the run stands as %+v, so this asserts nothing", kept)
	}
	sent := wireOf(t, kept[0].For(livestate.Reach{Body: true, Tracker: true, Config: true}))
	if strings.Contains(sent, "zebra") || !strings.Contains(sent, `"body_withheld":true`) {
		t.Errorf("who may not read the email is shown the question that quotes it: %s", sent)
	}
}

// THE PERSON A QUESTION IS PUT TO is shown it whatever they may read, since it can't be answered unread, and nothing else
// of the run. Whoever reads in their place, for whom no email's words are their own, is shown it only of a run that
// holds none.
//
// Mutation: ask who the question is put to and nothing else.
func TestAQuestionOutOfAnEmailIsShownToThePersonItIsPutTo(t *testing.T) {
	t.Parallel()
	person := livestate.Reach{Record: "bob", OwnEmails: true}
	for name, tc := range map[string]struct {
		held  executorkeep.EmailHeld
		r     livestate.Reach
		shown bool
	}{
		"the person asked":                       {janesThread, person, true},
		"who reads for them":                     {janesThread, livestate.Reach{Record: "bob"}, false},
		"who reads for them, of a run of emails": {executorkeep.EmailWritten, livestate.Reach{Record: "bob", Body: true}, false},
		"who reads for them, of a run of none":   {executorkeep.EmailNone, livestate.Reach{Record: "bob"}, true},
		"somebody else":                          {janesThread, livestate.Reach{Record: "eve", OwnEmails: true}, false},
		"nobody's record":                        {janesThread, livestate.Reach{OwnEmails: true}, false},
	} {
		run := zebraState(tc.held).ActiveExecutors()[0]
		run.AudienceHandles = []string{"bob", ""}
		got := run.For(tc.r)
		if (got.Question == "zebra?") != tc.shown || (got.QuestionContext == "zebra") != tc.shown || got.Task != "" {
			t.Errorf("%s is shown the question %q and the task %q, want the question %v and no task", name, got.Question,
				got.Task, tc.shown)
		}
	}
}

// AN EVENT ON THE FEED says the same to who may not read its turn's emails: that it happened, to which seat and when,
// and neither its sentence nor who acted, which is the sender of the email that woke the turn.
//
// Mutation: keep the summary, the refs, the actor or the payload's words of either shape.
func TestAFeedsEventWithoutItsEmailsNamesNobody(t *testing.T) {
	t.Parallel()
	event := env("agent_phase_completed", map[string]any{"response": "zebra", "turn_id": "tn-1", "phase": "execute"}, holding(janesThread))
	event.Summary, event.Actor, event.Source, event.AgentID = "Jane wrote zebra", "jane@example.com", "agent", "Lead"
	s := livestate.New()
	s.Apply(event)
	rows := s.RecentEvents(10)
	if len(rows) != 1 || rows[0].Emails != janesThread {
		t.Fatalf("the feed holds %+v, want the event with its mark", rows)
	}
	for shape, sent := range map[string]string{"the event": wireOf(t, event.WithoutEmailWords()), "its row": wireOf(t, rows[0].WithoutEmailWords())} {
		if strings.Contains(sent, "zebra") || strings.Contains(sent, "jane@") {
			t.Errorf("%s has an email's words or who wrote it: %s", shape, sent)
		}
		if !strings.Contains(sent, `"summary":"Agent Phase Completed"`) || !strings.Contains(sent, `"agent_id":"Lead"`) {
			t.Errorf("%s doesn't say what happened to whom: %s", shape, sent)
		}
	}
	if event.Payload["response"] != "zebra" || event.Actor != "jane@example.com" {
		t.Error("the event itself was changed, which every other reader is shown")
	}
}
