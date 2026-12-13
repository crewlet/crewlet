package extension_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/extension"
	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/phase"
	llm "github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/textcut"
)

// answering is a model that returns one canned answer and records what it was
// asked.
type answering struct {
	answer string
	err    error
	nilOut bool
	seen   llm.Request
	calls  int
}

func (a *answering) Complete(_ context.Context, req llm.Request) (*llm.Completion, error) {
	a.calls++
	a.seen = req
	if a.err != nil {
		return nil, a.err
	}
	if a.nilOut {
		return nil, nil
	}
	return &llm.Completion{Content: a.answer}, nil
}

func judgeReq() extension.Request {
	return extension.Request{
		Phase:                 phase.Onboarding,
		Task:                  "reply to the review comment",
		RoundsUsed:            20,
		MaxStep:               8,
		RemainingUnderCeiling: 20,
		Calls: []ledger.Call{
			{Name: "github_get_pull_request", Args: map[string]any{"number": 7}},
			{Name: "github_get_pull_request", Args: map[string]any{"number": 7}},
		},
	}
}

// --- the verdict format is the contract between the prompt and the parser ---

func TestTheVerdictFormatIsRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer string
		extend bool
		rounds int
		reason string
	}{
		{"the documented extend shape", "EXTEND 4\nstill fetching new issues", true, 4, "still fetching new issues"},
		{"the documented rescue shape", "RESCUE\nsame call twice with identical args", false, 0, "same call twice with identical args"},
		{"lower case", "extend 2\nprogressing", true, 2, "progressing"},
		{"reason on the verdict line", "EXTEND 3 nearly done", true, 3, "nearly done"},
		{"a code fence", "```\nRESCUE\nlooping\n```", false, 0, "looping"},
		{"a bullet", "- EXTEND 5\n- converging", true, 5, "converging"},
		{"a Verdict: prefix", "Verdict: RESCUE\nno progress", false, 0, "no progress"},
		{"leading blank lines", "\n\nEXTEND 1\nnearly", true, 1, "nearly"},
		{"trailing punctuation on the count", "EXTEND 6.\nfine", true, 6, "fine"},
		// A judge that chose extend without a usable number is not a
		// refusal: Policy.Grant gives it the step, which is the right
		// answer for a model that wrote "a few more".
		{"extend with no count", "EXTEND\nmaking progress", true, 0, "making progress"},
		// The verdict line's remainder is the reason when there is one,
		// so "a few" wins over the line below it. The count is what was
		// unreadable, not the reason, and Policy.Grant gives an extend
		// with no usable count the step.
		{"extend with a word count", "EXTEND a few\nmaking progress", true, 0, "a few"},
		{"no reason at all", "RESCUE", false, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := extension.ParseVerdict(tc.answer)
			if err != nil {
				t.Fatalf("ParseVerdict(%q) = %v", tc.answer, err)
			}
			if got.Extend != tc.extend {
				t.Errorf("Extend = %v, want %v", got.Extend, tc.extend)
			}
			if got.AdditionalRounds != tc.rounds {
				t.Errorf("AdditionalRounds = %d, want %d", got.AdditionalRounds, tc.rounds)
			}
			if got.Reason != tc.reason {
				t.Errorf("Reason = %q, want %q", got.Reason, tc.reason)
			}
		})
	}
}

// AN ANSWER THAT IS NOT A VERDICT IS NOT GUESSED AT.
//
// The safe direction: Consider turns an error into a rescue, and a rescue is
// the outcome the phase was already heading for. Reading "I think it should
// probably continue" as EXTEND grants rounds nobody decided to give.
func TestAnAnswerThatIsNotAVerdictIsRefused(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{
		"",
		"   \n\n  ",
		"I think the phase is making good progress and should extend.",
		"Sure! Here's my assessment:",
		"MAYBE 3\nnot sure",
		// The word appears, but in prose that concludes the opposite —
		// which is exactly why only the FIRST non-empty line is read.
		"The agent asked me to EXTEND but it is clearly looping.\nRESCUE",
	} {
		if _, err := extension.ParseVerdict(answer); !errors.Is(err, extension.ErrNoVerdict) {
			t.Errorf("ParseVerdict(%q) err = %v, want ErrNoVerdict", answer, err)
		}
	}
}

// --- the call itself --------------------------------------------------------

func TestTheJudgeAsksTheModelAndReturnsItsVerdict(t *testing.T) {
	t.Parallel()
	model := &answering{answer: "EXTEND 3\nfetching distinct pages"}
	j := extension.NewLLMJudge(model, "cheap")

	got, err := j.Decide(t.Context(), judgeReq())
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if !got.Extend || got.AdditionalRounds != 3 {
		t.Fatalf("decision = %+v", got)
	}
	if model.calls != 1 {
		t.Errorf("the judge made %d model calls, want one", model.calls)
	}
}

// THE EVIDENCE REACHES THE MODEL, arguments included.
//
// A judge shown only tool NAMES cannot tell a loop from a sequence — two
// calls to the same tool are the whole question — so the arguments are the
// discrimination and their absence would make every verdict a guess.
func TestTheJudgeIsShownTheEvidence(t *testing.T) {
	t.Parallel()
	model := &answering{answer: "RESCUE\nlooping"}
	j := extension.NewLLMJudge(model, "cheap")
	if _, err := j.Decide(t.Context(), judgeReq()); err != nil {
		t.Fatalf("Decide: %v", err)
	}

	if len(model.seen.Messages) != 2 {
		t.Fatalf("the judge sent %d messages", len(model.seen.Messages))
	}
	user := model.seen.Messages[1].Content
	for _, want := range []string{
		"github_get_pull_request", // the tool log
		`"number":7`,              // and its arguments
		"reply to the review comment",
		"Most you may grant now: 8",
	} {
		if !strings.Contains(user, want) {
			t.Errorf("the judge was not shown %q:\n%s", want, user)
		}
	}
	// No tools: a tool on the surface invites a model to call it and
	// answer nothing, and there is none this pass could use.
	if model.seen.Tools != nil {
		t.Error("the judge was offered tools")
	}
}

// ONE RETRY OF A FAILURE IS NOT A LOOP. A transient failure — a timeout, a
// 503 — is ridden out by trying the same call again, so a judge told that a
// single unchanged retry is repetition rescues a phase that was converging.
// Only the instructions can carry the threshold: the judge decides from them
// and the log, and nothing downstream second-guesses a RESCUE.
func TestTheJudgeCountsOnlyARepeatedFailureAsALoop(t *testing.T) {
	t.Parallel()
	model := &answering{answer: "RESCUE\nlooping"}
	if _, err := extension.NewLLMJudge(model, "cheap").Decide(t.Context(), judgeReq()); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if system := model.seen.Messages[0].Content; !strings.Contains(system, "failed the same way more than twice") {
		t.Errorf("the judge's instructions lost the retry threshold:\n%s", system)
	}
}

// ARGUMENTS RENDER IN A STABLE ORDER.
//
// Go map iteration is randomised, and this text is the judge's only way to
// tell two calls apart: the same call rendered with its keys in a different
// order reads as a different call, which turns a loop into apparent progress
// at random.
func TestOneCallAlwaysRendersTheSameWay(t *testing.T) {
	t.Parallel()
	req := extension.Request{
		Phase: phase.Onboarding,
		Calls: []ledger.Call{{Name: "search", Args: map[string]any{
			"zebra": 1, "alpha": 2, "mid": 3, "beta": 4, "yankee": 5,
		}}},
	}
	var first string
	for range 20 {
		model := &answering{answer: "RESCUE\nx"}
		if _, err := extension.NewLLMJudge(model, "k").Decide(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		rendered := model.seen.Messages[1].Content
		if first == "" {
			first = rendered
			continue
		}
		if rendered != first {
			t.Fatal("the same call rendered two different ways, so a loop can read as progress")
		}
	}
}

// A FAILED CALL IS AN ERROR, NOT A SILENT RESCUE.
//
// Consider turns it into a rescue and carries the reason; building the rescue
// here would make "the model said stop" and "the model could not be reached"
// the same line in a log somebody is reading to find out why nothing is ever
// extended.
func TestAFailedModelCallIsAnError(t *testing.T) {
	t.Parallel()
	j := extension.NewLLMJudge(&answering{err: errors.New("429")}, "cheap")
	if _, err := j.Decide(t.Context(), judgeReq()); err == nil {
		t.Fatal("a failed model call was reported as a decision")
	}
}

// A PROVIDER ANSWERING (nil, nil) IS A CONTRACT VIOLATION, and it is checked
// rather than dereferenced: the panic would surface as a failed turn on the
// phase this was trying to be generous to.
func TestAProviderThatReturnsNothingDoesNotPanic(t *testing.T) {
	t.Parallel()
	j := extension.NewLLMJudge(&answering{nilOut: true}, "cheap")
	if _, err := j.Decide(t.Context(), judgeReq()); !errors.Is(err, extension.ErrNoVerdict) {
		t.Errorf("err = %v, want ErrNoVerdict", err)
	}
}

// A NIL MODEL YIELDS A NIL JUDGE, which Consider already reads as "do not
// ask". A judge that errored on every call would report a failure on a
// company that simply has no model to ask.
func TestNoModelMeansNoJudge(t *testing.T) {
	t.Parallel()
	if j := extension.NewLLMJudge(nil, "k"); j != nil {
		t.Fatal("a nil model produced a judge")
	}
}

// AND THE WHOLE PATH: a judge wired into Consider grants rounds the policy
// clamps, rather than the rescue the engine gave for every exhaustion while
// no implementation of this interface existed.
func TestAWiredJudgeGrantsRoundsThroughThePolicy(t *testing.T) {
	t.Parallel()
	p := extension.Policy{Enabled: true, RoundStep: 5, Ceiling: 40}
	j := extension.NewLLMJudge(&answering{answer: "EXTEND 50\nclearly progressing"}, "cheap")

	granted, d := extension.Consider(t.Context(), j, p, judgeReq())
	if !d.Extend {
		t.Fatalf("decision = %+v", d)
	}
	// The judge asked for 50; the policy's step is what it gets. The
	// arithmetic is deliberately not the judge's.
	if granted != 5 {
		t.Errorf("granted = %d, want the policy's step of 5", granted)
	}
}

// EACH PHASE IS TOLD ITS OWN WAY OUT.
//

// cachedModel answers with a verdict — or with prose — and a prompt-cache share.
type cachedModel struct{ answer string }

func (c cachedModel) Complete(context.Context, llm.Request) (*llm.Completion, error) {
	return &llm.Completion{
		Content: c.answer, Model: "cheap-model",
		InputTokens: 900, OutputTokens: 12, CacheRead: 700, CacheWrite: 150,
	}, nil
}

// entryModel is a judge model behind a chain, which names the entry that
// answered on the completion.
type entryModel struct{}

func (entryModel) Complete(context.Context, llm.Request) (*llm.Completion, error) {
	return &llm.Completion{
		Content: "EXTEND 3\nprogressing", Model: "cheap-model", ProviderKey: "judge-backup",
		InputTokens: 10, OutputTokens: 2,
	}, nil
}

// THE JUDGE'S RECORD NAMES THE ENTRY THAT ANSWERED, as every phase record
// does: the completion's own when a chain reported one, and the key the judge
// was built over when a single backend could not — it never knows the key it
// was configured under. Without it the judge's spend is filed under no entry.
func TestTheJudgeNamesTheEntryThatAnswered(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		model extension.Completer
		want  string
	}{
		{"a bare backend", cachedModel{answer: "EXTEND 3\nprogressing"}, "cheap"},
		{"a chain", entryModel{}, "judge-backup"},
	} {
		j := extension.NewLLMJudge(tc.model, "cheap")
		_, d := extension.Consider(t.Context(), j, extension.Policy{
			Enabled: true, RoundStep: 4, Ceiling: 40,
		}, judgeReq())
		if d.ProviderKey != tc.want {
			t.Errorf("%s: ProviderKey = %q, want %q", tc.name, d.ProviderKey, tc.want)
		}
	}
}

// THE JUDGE'S CACHE SHARE TRAVELS WITH ITS SPEND, on every path — including
// the one where its answer was not a verdict and the policy rescues. Its record
// is a phase record like any other, and a figure the completion reported and
// nothing kept is one no reader can see.
func TestTheJudgeReportsItsCacheShare(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{"EXTEND 3\nfetching distinct pages", "I think it is doing fine"} {
		j := extension.NewLLMJudge(cachedModel{answer: answer}, "cheap")
		_, d := extension.Consider(t.Context(), j, extension.Policy{
			Enabled: true, RoundStep: 4, Ceiling: 40,
		}, judgeReq())
		if d.CacheRead != 700 || d.CacheWrite != 150 || d.InputTokens != 900 || d.Model != "cheap-model" {
			t.Errorf("answer %q: the decision carries %+v, want the call's spend with its cache share", answer, d)
		}
	}
}

// WHAT IT LAST SAID IS WHAT IT SAID LAST. The evidence used to be cut to its
// first eight hundred bytes under a heading promising the last — so a phase
// that ended by announcing it was done was judged on its opening thoughts.
// Within its budget it is shown whole; nothing of it is cut away.
func TestTheJudgeSeesTheEndOfWhatThePhaseSaid(t *testing.T) {
	t.Parallel()
	req := judgeReq()
	req.LastText = strings.Repeat("thinking about the approach. ", 200) + "DONE: posted the reply in the thread."
	model := &answering{answer: "RESCUE\nx"}
	if _, err := extension.NewLLMJudge(model, "k").Decide(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(model.seen.Messages[1].Content, "DONE: posted the reply in the thread.") {
		t.Fatal("the judge was not shown how the phase ended")
	}
}

// TWO CALLS THAT DIFFER PAST TWO HUNDRED BYTES STILL READ AS TWO CALLS. The
// arguments were cut there, so two posts of different bodies sharing an
// opening rendered identically and a phase making progress read as a loop.
func TestTwoCallsThatDifferLateStillRenderDifferently(t *testing.T) {
	t.Parallel()
	opening := strings.Repeat("Hello team, here is the update. ", 10)
	req := judgeReq()
	req.Calls = []ledger.Call{
		{Name: "post", Args: map[string]any{"text": opening + "first version"}},
		{Name: "post", Args: map[string]any{"text": opening + "second version"}},
	}
	model := &answering{answer: "RESCUE\nx"}
	if _, err := extension.NewLLMJudge(model, "k").Decide(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	user := model.seen.Messages[1].Content
	lines := []string{}
	for _, line := range strings.Split(user, "\n") {
		if strings.HasPrefix(line, "- post(") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 2 || lines[0] == lines[1] {
		t.Fatalf("two different calls rendered as one:\n%s", strings.Join(lines, "\n"))
	}
	if strings.Contains(user, "…") {
		t.Error("the judge's evidence was cut")
	}
}

// EVIDENCE PAST ITS BUDGET IS ELIDED, NEVER CUT, AND SAID: the task and the last
// words keep both their ends within their budgets with a note where the middle
// was, so a task whose ask follows a quoted thread is judged with its ask, and
// an argument past the ledger's limit is shown by its size and digest.
//
// Mutation: carry the task whole past its budget, or keep only its start, and
// a case goes red.
func TestTheJudgeElidesEvidencePastItsBudget(t *testing.T) {
	t.Parallel()
	req := judgeReq()
	req.Task = "THE START. " + strings.Repeat("the quoted thread goes on.\n", 1000) + "THE ASK"
	req.LastText = strings.Repeat("x y ", extension.JudgeTextBudget) + "DONE"
	body := strings.Repeat("body ", 100)
	req.Calls = []ledger.Call{{Name: "post", Args: map[string]any{"text": body}}}
	model := &answering{answer: "RESCUE\nx"}
	if _, err := extension.NewLLMJudge(model, "k").Decide(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	user := model.seen.Messages[1].Content
	for _, want := range []string{"THE START.", "THE ASK", "DONE", "left out here", textcut.Omitted(body)} {
		if !strings.Contains(user, want) {
			t.Errorf("missing %q:\n%.2000s", want, user)
		}
	}
	if limit := extension.JudgeTaskBudget + extension.JudgeTextBudget + 4<<10; len(user) > limit {
		t.Errorf("the evidence is %d bytes, past its budgets (%d)", len(user), limit)
	}
}

// errFull is the refusal a turn's budget holds once a window is full.
var errFull = errors.New("toolloop: token budget exhausted (agent day budget)")

// fullBudget is a turn's budget whose window is full: it refuses every call
// once full is set.
type fullBudget struct{ full bool }

func (b *fullBudget) Held(context.Context) error {
	if b.full {
		return errFull
	}
	return nil
}

// A JUDGE WHOSE TURN'S WINDOW IS FULL IS NOT CALLED. The judge asks the turn's
// budget immediately before its call, and a call certain to be billed and
// refused is not made: the judge calls nothing and says it was the budget, not
// a failed judge, and that nothing was called.
func TestAJudgeWhoseWindowIsFullIsNotCalled(t *testing.T) {
	t.Parallel()
	req := judgeReq()
	budget := &fullBudget{full: true}
	model := &answering{answer: "EXTEND 4\nprogressing"}
	judge := extension.NewLLMJudge(model, "k").WithHold(budget)

	d, err := judge.Decide(t.Context(), req)
	if !errors.Is(err, extension.ErrHeld) || !errors.Is(err, errFull) {
		t.Fatalf("Decide = %v, want ErrHeld carrying the budget's own refusal", err)
	}
	if model.calls != 0 {
		t.Errorf("the judge's model was called %d times on a full window", model.calls)
	}
	if d.Asked || d.Tokens() != 0 {
		t.Errorf("decision = %+v, want nothing asked and nothing to charge", d)
	}

	granted, rescued := extension.Consider(t.Context(), judge,
		extension.Policy{Enabled: true, RoundStep: 5, Ceiling: 40}, req)
	if granted != 0 || rescued.Extend || rescued.Asked ||
		rescued.Reason != extension.ReasonBudgetExhausted {
		t.Errorf("Consider = (%d, %+v), want a budget rescue that claims no call", granted, rescued)
	}
}

// A JUDGE WHOSE BUDGET HAS ROOM IS CALLED, so the case above is about the
// window and not about a hold that refuses everything.
func TestAJudgeWithRoomLeftIsCalled(t *testing.T) {
	t.Parallel()
	model := &answering{answer: "EXTEND 4\nprogressing"}
	judge := extension.NewLLMJudge(model, "k").WithHold(&fullBudget{})
	if _, err := judge.Decide(t.Context(), judgeReq()); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if model.calls != 1 {
		t.Errorf("the model was called %d times, want once", model.calls)
	}
}

// THE JUDGE'S CALL CARRIES ITS DEADLINE: JudgeTimeout bounds the one call, so a
// model that never answers costs the turn at most that.
func TestTheJudgesCallCarriesItsDeadline(t *testing.T) {
	t.Parallel()
	model := &deadlineModel{}
	if _, err := extension.NewLLMJudge(model, "k").Decide(t.Context(), judgeReq()); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if !model.had {
		t.Fatal("the judge's call carried no deadline")
	}
}

// deadlineModel records the deadline its call was made under.
type deadlineModel struct {
	deadline time.Time
	had      bool
}

func (m *deadlineModel) Complete(ctx context.Context, _ llm.Request) (*llm.Completion, error) {
	m.deadline, m.had = ctx.Deadline()
	return &llm.Completion{Content: "RESCUE\nlooping"}, nil
}
