package assistant_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/evals"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/providers/llm"
)

// guessed is an earlier run's closing words that refused on a prediction.
const guessed = "I didn't make a new key because the key made a moment ago already shows as " +
	"revoked, so a new key would likely be revoked too."

// A RETRIED RUN READS THE PAGE AFRESH, NOT AN EARLIER RUN'S WORDS (ADR-0186).
// A key step's first run ended not done on a guess; the person changed things
// at the vendor and pressed Try again. The retry is told that the step ran
// before and how it ended, that the page may have changed and that a revoked
// earlier key is a reason to make a new one, and its conversation carries
// none of the earlier run's messages. It makes the key, and the step is done
// once the file comes. Mutation: hand the retry the earlier run's messages,
// or drop the retry's words, and this fails.
func TestARetriedRunReadsThePageAfreshNotAnEarlierRunsWords(t *testing.T) {
	t.Parallel()
	f, card := goalBrowserRig(t, keyPlan,
		evals.Call("r0", catalog.BrowserReadTool, map[string]any{}),
		end("e0", wire.PlanRunNotDone, guessed), evals.Say(guessed),
		evals.Call("r1", catalog.BrowserReadTool, map[string]any{}),
		evals.Call("a1", catalog.BrowserActTool, map[string]any{"snapshot_id": uuid.NewString(),
			"action": "click", "ref": 7}),
		end("e1", wire.PlanRunDone, "New key made and downloaded."), evals.Say("The new key is made."))
	page := &wire.BrowserReport{URL: ascKeysURL, Title: "Integrations",
		Outline: "- main\n  - row \"Key made today Revoked\"\n  - button \"Generate\" [ref=7]"}
	runStep(t, f, card, "first", "make-key", page, &wire.BrowserReport{})
	if s := stepOf(planNow(t, f, card, "r0"), "make-key"); s.Run == nil || s.Run.Outcome != wire.PlanRunNotDone {
		t.Fatalf("the first run left the step with %+v, want not done", s.Run)
	}

	asked := len(f.Model.Requests())
	runStep(t, f, card, "retry", "make-key", page,
		&wire.BrowserReport{URL: ascKeysURL, Title: "Integrations", Ready: []string{"AuthKey_NEW1234567.p8"}},
		&wire.BrowserReport{})
	requests := f.Model.Requests()
	if len(requests) <= asked {
		t.Fatal("the retry never asked the model")
	}
	told := requestsText(requests[asked])
	for _, want := range []string{"This step ran in the browser once before in this conversation, " +
		"the last run ending not done", "history, not a fact about now",
		"Read the page first and decide from what it shows now",
		"a reason to do the job again, never a reason to stop",
		"never for a guess about what might happen"} {
		if !strings.Contains(told, want) {
			t.Errorf("the retry was not told %q:\n%s", want, told)
		}
	}
	if strings.Contains(told, "would likely be revoked") {
		t.Errorf("the retry carried the earlier run's conclusion:\n%s", told)
	}
	if s := stepOf(planNow(t, f, card, "r1"), "make-key"); s.State != wire.PlanDone || s.Run == nil ||
		s.Run.Outcome != wire.PlanRunDone {
		t.Errorf("the retry that made the key left the step %s with %+v, want done", s.State, s.Run)
	}
}

// A FIRST RUN IS TOLD NOTHING OF A RETRY, and every run is told to decide on
// the page as it is. Mutation: tell a first run it ran before, and this fails.
func TestAFirstRunIsToldNoEarlierRun(t *testing.T) {
	t.Parallel()
	f, card := goalBrowserRig(t, revokePlan,
		evals.Call("r1", catalog.BrowserReadTool, map[string]any{}),
		end("e1", wire.PlanRunAlready, "Nothing to revoke."), evals.Say("Nothing to do."))
	asked := len(f.Model.Requests())
	runStep(t, f, card, "revoke", "revoke-old",
		&wire.BrowserReport{URL: ascKeysURL, Title: "Integrations", Outline: "- main"}, &wire.BrowserReport{})
	question := requestsText(f.Model.Requests()[asked])
	switch {
	case strings.Contains(question, "ran in the browser"):
		t.Errorf("a first run was told of an earlier run:\n%s", question)
	case !strings.Contains(question, "Read the page first and decide from what it shows now"):
		t.Errorf("a first run was not told to decide on the page as it is:\n%s", question)
	}
}

// A RETRIED RUN'S ADDED STEP STILL WAITS FOR CONTINUE (ADR-0186): a retry is
// a fresh look, never a looser one. The second run of a revoke step reads the
// page, finds a second team's key to revoke and adds a step for it; the step
// is held for the person's press, and no run binds to it before. Mutation:
// skip the hold on a run that is not its step's first, and this fails.
func TestARetriedRunsAddedStepStillWaitsForContinue(t *testing.T) {
	t.Parallel()
	second := map[string]any{"id": "revoke-second", "title": "Revoke the old key in the second team",
		"kind": "outside", "open": map[string]any{"integration": "app_store_connect", "place": "api_keys"},
		"verify": "Only the new key is active in the second team."}
	f, card := goalBrowserRig(t, revokePlan,
		evals.Call("r0", catalog.BrowserReadTool, map[string]any{}),
		end("e0", wire.PlanRunNotDone, "The page did not load."), evals.Say("Not yet."),
		evals.Call("r1", catalog.BrowserReadTool, map[string]any{}),
		adjust("j1", map[string]any{"add": []any{second}, "reason": "finding the old key in a second team"}),
		end("e1", wire.PlanRunDone, "Old key revoked in the first team."), evals.Say("Revoked."))
	page := &wire.BrowserReport{URL: ascKeysURL, Title: "Integrations", Outline: "- main"}
	runStep(t, f, card, "first", "revoke-old", page, &wire.BrowserReport{})
	runStep(t, f, card, "retry", "revoke-old", page, &wire.BrowserReport{})
	if answer, _ := lastToolAnswer(f, "j1"); answer.Failed {
		t.Fatalf("the retry's adjustment was refused: %s", answer.Content)
	}
	plan, err := f.MovePlan(t.Context(), "read", assistant.PlanRead, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(held(plan), []string{"revoke-second"}) {
		t.Errorf("the plan holds %v for a press, want the step the retry added", held(plan))
	}
	if _, err := inBrowser(f, "early", card, "revoke-second"); !errors.Is(err, assistant.ErrBrowserStep) {
		t.Errorf("a run of the added step before the person's Continue answered %v, want refused", err)
	}
}

// requestsText is a request's person and model messages, as one text.
func requestsText(r llm.Request) string {
	var b strings.Builder
	for _, m := range r.Messages {
		if m.Role == llm.RoleUser || m.Role == llm.RoleAssistant {
			b.WriteString(m.Content + "\n")
		}
	}
	return b.String()
}
