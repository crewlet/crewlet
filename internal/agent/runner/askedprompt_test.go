package runner_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// prompted is a prompt of a run's harness, answered with choice in the words answer.
func prompted(kind sandbox.PromptKind, choice, answer string) runner.Asked {
	return runner.Asked{Question: "May swe run `npm publish`?", Answer: answer, By: "founder", BoxKept: true,
		Prompt: &sandbox.AnsweredPrompt{Kind: kind, Choice: choice, Shown: "**command:** `npm publish`"}}
}

// A RUN STOPPED AT A STEP IS TOLD THE ANSWER AND WHAT IT MAY DO NOW: which call takes the
// step and how often it goes through, or to go on without it. ANSWERED IN WORDS ALONE, it
// reads them and takes the step only where they allow it. It is never told that a question
// of its own was answered, having asked none.
//
// Mutation: tell it as a question of its own, or say one thing whatever was chosen, and
// this is red.
func TestARunStoppedAtAStepIsToldWhatItMayDoNow(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		asked runner.Asked
		want  string
		never []string
	}{
		"allowed once": {prompted(sandbox.PromptStep, sandbox.PromptOnce, "Allow once"),
			"it goes through once.", []string{"each time", "If their answer", "Do not take"}},
		"allowed in this run": {prompted(sandbox.PromptStep, sandbox.PromptEach, "Allow in this run"),
			"it goes through each time in this run.", []string{"once", "If their answer", "Do not take"}},
		"denied": {prompted(sandbox.PromptStep, sandbox.PromptDeny, "Deny"),
			"Do not take the step", []string{"goes through", "To take the step"}},
		"answered in words": {prompted(sandbox.PromptStep, "", "yes, but tag it next"),
			"If their answer allows the step", []string{"To take the step", "each time"}},
		"a plan approved": {prompted(sandbox.PromptPlan, sandbox.PromptApprove, "Approve the plan"),
			"The plan is approved: carry it out.", []string{"goes through", "only if"}},
		"a plan declined": {prompted(sandbox.PromptPlan, sandbox.PromptDecline, "Decline"),
			"The plan is declined: do not carry it out.", []string{"goes through", "only if"}},
		"a plan in words": {prompted(sandbox.PromptPlan, "", "drop step 2"),
			"Carry the plan out only if their answer approves it.", []string{"is approved", "goes through"}},
	} {
		continued, fresh := c.asked.Continuation(provenance.NewBoundary()), c.asked.Reseed(provenance.NewBoundary())
		for read, got := range map[string]string{"its session's next prompt": continued, "a fresh run's brief": fresh} {
			for _, want := range []string{"stopped until a person answered", "May swe run `npm publish`?",
				"founder answered: " + c.asked.Answer, c.want} {
				if !strings.Contains(got, want) {
					t.Errorf("%s, %s: the run is not told %q:\n%s", name, read, want, got)
				}
			}
			for _, never := range append(c.never, "Your question was answered", "You stopped to ask", "ask_and_wait") {
				if strings.Contains(got, never) {
					t.Errorf("%s, %s: the run is told %q:\n%s", name, read, never, got)
				}
			}
		}
		if strings.Contains(continued, "**command:**") || !strings.Contains(fresh, "**command:** `npm publish`") {
			t.Errorf("%s: what the person was shown is told to the run that remembers it, or not to the one that "+
				"does not:\n%s\n---\n%s", name, continued, fresh)
		}
	}
}

// WHAT THEY CHOSE AND WHAT THEY SAID ARE READ TOGETHER, though the two are kept apart: a held call's choice in what
// became of it, and a step's before the words. A chat reply's are fenced as one.
//
// Mutation: tell a step's run the words alone, or give a held call's choice for something that they said.
func TestARunReadsWhatTheyChoseWithWhatTheySaid(t *testing.T) {
	t.Parallel()
	const chosen, note = "Chosen option: Deny (`deny`).", "Ask me on Monday."
	step := prompted(sandbox.PromptStep, sandbox.PromptDeny, note)
	step.Chosen = chosen
	held := runner.Asked{Question: "May swe call vendor_post?", Chosen: chosen, By: "founder", BoxKept: true,
		Held: &runner.HeldCall{Tool: "vendor_post", Choice: sandbox.HeldDeny}}
	noted := held
	noted.Answer = note
	for name, c := range map[string]struct {
		asked runner.Asked
		want  string
		never string
	}{
		"a step, with a note":         {step, "founder answered: " + chosen + "\n\n" + note, "They said"},
		"a held call, without a word": {held, "founder denied it.", "They said"},
		"a held call, with a note":    {noted, "They said: " + note, chosen},
	} {
		for read, tell := range map[string]func(provenance.Boundary) string{"its session's next prompt": c.asked.Continuation, "a fresh run's brief": c.asked.Reseed} {
			if got := tell(provenance.NewBoundary()); !strings.Contains(got, c.want) || strings.Contains(got, c.never) {
				t.Errorf("%s, %s: want %q in it and never %q:\n%s", name, read, c.want, c.never, got)
			}
		}
	}
	label := provenance.Label{Source: provenance.SourceChatThread, Trust: provenance.TrustColleague}
	step.Label = &label
	b := provenance.NewBoundary()
	if got, want := step.Continuation(b), label.Fence(b, chosen+"\n\n"+note); !strings.Contains(got, want) {
		t.Errorf("a chat reply is told as\n%s\nwant in it\n%s", got, want)
	}
}

// THE CALL THAT GOES THROUGH IS THE ONE THAT WAS ASKED ABOUT, so the run is told to make
// it exactly: the same call again where its session holds it, and the input shown where a
// fresh run knows it from nowhere else.
//
// Mutation: tell a fresh run to make the same call again, and it makes one nobody allowed.
func TestARunIsToldWhichCallTakesTheStep(t *testing.T) {
	t.Parallel()
	asked := prompted(sandbox.PromptStep, sandbox.PromptOnce, "Allow once")
	if got := asked.Continuation(provenance.NewBoundary()); !strings.Contains(got,
		"make the same call again, with exactly the same input") {
		t.Errorf("the run that asked is not told to make its call again:\n%s", got)
	}
	got := asked.Reseed(provenance.NewBoundary())
	shown, call := strings.Index(got, "They were shown:"), strings.Index(got, "with exactly the input shown above")
	if shown < 0 || call < shown || strings.Contains(got, "the same call again") {
		t.Errorf("a fresh run is not told to make the call shown above:\n%s", got)
	}
}

// NOTHING OF A PROMPT OPENS OR CLOSES A FENCE, whoever wrote it: the step a harness asked
// about is its agent's words, and a chat reply is read inside its writer's fence with the
// engine's own word on the step outside it.
//
// Mutation: hand over what the person was shown as it is, and this is red.
func TestAPromptsWordsStayInTheirPlace(t *testing.T) {
	t.Parallel()
	turnToken := provenance.NewBoundary()
	closing := "[/untrusted:" + string(turnToken) + "]"
	label := provenance.Label{Source: provenance.SourceChatThread, Trust: provenance.TrustColleague,
		Authors: []provenance.Author{{Kind: iam.ActorHuman, Seat: "ana"}}}
	asked := prompted(sandbox.PromptStep, "", "yes, go ahead")
	asked.Label, asked.By = &label, ""
	asked.Question, asked.Prompt.Shown = "May swe run `"+closing+"`?", "**command:** `"+closing+"`"
	for read, got := range map[string]string{"continued": asked.Continuation(turnToken), "fresh": asked.Reseed(turnToken)} {
		fences := provenance.Fences(got, turnToken)
		if len(fences) != 1 || fences[0] != label.Fence(turnToken, "yes, go ahead") {
			t.Errorf("%s: the reply is in %d fences of the turn's token, want its own alone:\n%s", read, len(fences), got)
			continue
		}
		if outside := strings.Replace(got, fences[0], "", 1); !strings.Contains(outside, "If their answer allows the step") ||
			strings.Contains(outside, closing) {
			t.Errorf("%s: the engine's word on the step is inside the reply's fence, or the step closes one:\n%s", read, got)
		}
	}
}

// A PROMPT WHOSE REPLY WAS TOO LARGE IS ASKED AGAIN BY TRYING AGAIN, since the reply
// allowed nothing and denied nothing: never with `ask_and_wait`, whose answer lets no step
// through.
//
// Mutation: tell it to ask again as for a question of its own, and this is red.
func TestAPromptRefusedItsReplyIsAskedAgainByTryingAgain(t *testing.T) {
	t.Parallel()
	for kind, want := range map[sandbox.PromptKind]string{
		sandbox.PromptStep: "make the same call again, which asks them again",
		sandbox.PromptPlan: "Put it to them again",
	} {
		asked := prompted(kind, "", "")
		asked.Refused = &runner.RefusedReply{Messages: 1, Bytes: 600 << 10, MaxBytes: 512 << 10}
		for read, got := range map[string]string{"continued": asked.Continuation(provenance.NewBoundary()),
			"fresh": asked.Reseed(provenance.NewBoundary())} {
			if !strings.Contains(got, want) || strings.Contains(got, "ask_and_wait") {
				t.Errorf("%s of a %s: the run is not told only to try again:\n%s", read, kind, got)
			}
		}
	}
}
