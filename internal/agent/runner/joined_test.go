package runner_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/execstate"
	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
	"github.com/crewlet/crewlet/internal/toolname"
)

// joinedFrom is a message of a colleague that joined a run, owed what owes says.
func joinedFrom(name, id, owes string) steer.Wake {
	return steer.Wake{ID: id, Name: name, Relation: steer.RelationColleague, Owes: owes}
}

// called is each of names as one call of the run's log, in order.
func called(names ...string) []runner.BridgedCall {
	out := make([]runner.BridgedCall, len(names))
	for i, name := range names {
		out[i] = runner.BridgedCall{Call: ledger.Call{Name: name, Result: "done"}, Seq: i + 1}
	}
	return out
}

// A RUN'S SUBMISSION IS HELD TO EVERY MESSAGE THAT JOINED IT, while it can still
// answer: one it was handed and left unanswered refuses the submission, naming the
// message, by the rules the turn's own ask is held to. What the turn's own answer
// covers, what asks for nothing, a hand-over and a run whose messages cannot be read
// are held to no more than they were.
//
// Mutations: read no joined message, hold a message to what the turn owes rather than
// to what it adds, stop at the first message missed, check a hand-over's, or refuse on
// a failed read, and a case goes red.
func TestASubmissionIsHeldToEveryMessageThatJoinedTheRun(t *testing.T) {
	t.Parallel()
	slack, handBack := turn.ToolReply("slack"), "`"+toolname.HandBack+"`"
	ada, ben := joinedFrom("Ada", "w-1", "tool:jira"), joinedFrom("Ben", "w-2", "tool")
	meet := joinedFrom("Ada", "w-1", "meet")
	meet.Meet = "0b8f4a52-6f0e-4a0e-9a53-1f1c1f1f0a01"
	item := joinedFrom("Ada", "w-1", "tool@item-9")
	delivered := func(cited ...any) map[string]any {
		return map[string]any{"outcome": "delivered", "summary": "posted it", "deliveries": cited}
	}
	quiet := map[string]any{"outcome": "no_action", "summary": "nothing for me here"}
	stuck := map[string]any{"outcome": "blocked", "summary": "tried", "evidence": "the build is red"}
	for name, tc := range map[string]struct {
		reply  turn.Reply
		joined []steer.Wake
		unread error
		calls  []runner.BridgedCall
		answer types.PickupAnswer
		args   map[string]any
		says   []string // each in the refusal; none is a submission taken
		never  []string
	}{
		"unanswered": {reply: slack, joined: []steer.Wake{ada}, calls: called("slack_post"), args: delivered("slack_post"),
			says: []string{"from Ada (id `w-1`)", "is not answered yet", runner.NotDeliveredOn("jira"), handBack}},
		"answered": {reply: slack, joined: []steer.Wake{ada}, calls: called("slack_post", "jira_create"),
			args: delivered("slack_post", "jira_create")},
		"answered and not cited": {reply: slack, joined: []steer.Wake{ada}, calls: called("slack_post", "jira_create"),
			args: delivered("slack_post"), says: []string{"from Ada (id `w-1`)", `cite one of "jira_create" as well`}},
		"on the surface the turn answers": {reply: slack, joined: []steer.Wake{joinedFrom("Ada", "w-1", "tool:slack")},
			calls: called("slack_post"), args: delivered("slack_post")},
		"asking for nothing": {reply: turn.NoReply(), args: quiet,
			joined: []steer.Wake{joinedFrom("Ada", "w-1", ""), joinedFrom("Ben", "w-2", "none")}},
		"each one missed is named": {reply: turn.NoReply(), joined: []steer.Wake{ben, ada}, args: delivered(),
			says: []string{"from Ben (id `w-2`)", "from Ada (id `w-1`)"}},
		"no_action": {reply: turn.NoReply(), joined: []steer.Wake{ada}, args: quiet,
			says: []string{"no_action is not available", "from Ada (id `w-1`)", "even to decline", handBack}},
		"no_action in a meet": {reply: turn.NoReply(), joined: []steer.Wake{meet}, args: quiet,
			says: []string{"no_action is not available", "from Ada (id `w-1`)", "`" + toolname.SpeakInMeet + "`",
				"`" + toolname.AnswerMeetOutcome + "`"},
			never: []string{handBack}},
		"a meet's needs no delivery": {reply: turn.NoReply(), joined: []steer.Wake{meet}, args: delivered()},
		"an item left untyped": {reply: slack, joined: []steer.Wake{item}, calls: called("slack_post"),
			answer: types.PickupUnanswered, args: delivered("slack_post"),
			says: []string{"from Ada (id `w-1`)", turn.PickupUntyped, handBack}},
		"an item left untyped, reported blocked": {reply: slack, joined: []steer.Wake{item},
			answer: types.PickupUnanswered, args: stuck, says: []string{"from Ada (id `w-1`)", turn.PickupUntyped}},
		"an item answered": {reply: slack, joined: []steer.Wake{item}, calls: called("slack_post"),
			answer: types.PickupTyped, args: delivered("slack_post")},
		"blocked": {reply: slack, joined: []steer.Wake{ada}, args: stuck},
		"handed over": {reply: slack, joined: []steer.Wake{ada, item}, answer: types.PickupUnanswered,
			args: map[string]any{"outcome": "handed_over", "summary": "the other run has it", "handed_to": "run-2"}},
		"messages nobody could read": {reply: slack, joined: []steer.Wake{ada}, unread: errors.New("no store answered"),
			calls: called("slack_post"), args: delivered("slack_post")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, _ := buildWith(t, []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}}, buildOpts{
				reply: tc.reply, handBack: stubTool{name: toolname.HandBack},
				joined: func(context.Context) ([]steer.Wake, error) {
					if tc.unread != nil {
						return nil, tc.unread
					}
					return tc.joined, nil
				},
				answer: func(_ context.Context, reply turn.Reply) (types.PickupAnswer, error) {
					if reply.Item != "item-9" {
						return "", errors.New("the answer of an item nobody handed the run was read")
					}
					return tc.answer, nil
				},
				handOver: func(context.Context, string) error { return nil },
			})
			reopened, err := r.ReopenAgentRun(t.Context(), execstate.State{Version: execstate.Version, Round: 1,
				ActiveTools: []string{"slack_post", "jira_create"}}, tc.calls, nil, nil, false)
			if err != nil {
				t.Fatalf("ReopenAgentRun: %v", err)
			}
			res, err := reopened.Surface.Execute(t.Context(), llm.ToolCall{Name: runner.SubmitWorkTool, Arguments: tc.args})
			if err != nil {
				t.Fatalf("submit_work: %v", err)
			}
			if res.Failed != (len(tc.says) > 0) {
				t.Fatalf("failed = %v, output = %q; want it refused: %v", res.Failed, res.Output, len(tc.says) > 0)
			}
			for _, want := range tc.says {
				if !strings.Contains(res.Output, want) {
					t.Errorf("the refusal does not say %q: %s", want, res.Output)
				}
			}
			for _, not := range tc.never {
				if strings.Contains(res.Output, not) {
					t.Errorf("the refusal says %q: %s", not, res.Output)
				}
			}
		})
	}
}

// A MESSAGE THAT JOINED IS ANSWERED INSIDE THE ROUND: the run at work is refused with
// the message named, answers it, and its next submission ends the round, whoever
// launched it. Read as the run submits, so one handed over a step before counts.
//
// Mutation: the launch's submission held to the turn's own ask alone, and the first
// one is taken, so the turn's check launches the round a second time.
func TestGoldenAMessageThatJoinedIsAnsweredInsideTheRound(t *testing.T) {
	t.Parallel()
	prov := &scriptedProvider{
		review: []llmtest.Response{submitCall(t, runner.SubmitReviewTool, `{"decision":"done"}`)},
	}
	both := turn.ToolReply("slack").With(turn.ToolReply("jira"))
	res, plays := goldenTurn(t, []phase.Entry{{Key: "default", Provider: prov}},
		buildOpts{reply: turn.ToolReply("slack"), joined: func(context.Context) ([]steer.Wake, error) {
			return []steer.Wake{joinedFrom("Ada", "w-1", "tool:jira")}, nil
		}}, both,
		run{calls: []llm.ToolCall{
			{ID: "a", Name: "slack_post"},
			call(t, runner.SubmitWorkTool, `{"outcome":"delivered","summary":"posted it","deliveries":["slack_post"]}`),
			{ID: "b", Name: "jira_create"},
			call(t, runner.SubmitWorkTool,
				`{"outcome":"delivered","summary":"posted it and answered Ada","deliveries":["slack_post","jira_create"]}`),
		}})
	if res.Decision != phase.Done || res.Rounds != 1 || len(plays) != 1 {
		t.Fatalf("decision = %s at round %d after %d runs, want done in the one round", res.Decision, res.Rounds, len(plays))
	}
	if calls := plays[0].bridged; len(calls) != 4 || !calls[1].Failed || calls[3].Failed ||
		!strings.Contains(calls[1].Result, "from Ada (id `w-1`)") {
		t.Errorf("the run's calls are %+v, want its first submission refused naming Ada's message and its second taken", calls)
	}
}

// WHAT THE LIVE TOOL TOOK IS COLLECTED AS THE RUN MADE IT, though its turn owes more by
// then: a message a later step read, or one of the turn's own items still untyped. The
// round's report stands, and the turn's check, which reads the same record, names the
// answer still owed.
//
// Mutation: hold the collection to what the turn owes, by its citations, its decline
// or its item's answer, and that case's report is lost: an incomplete round that says
// nothing.
func TestAnAcceptedSubmissionIsCollectedThoughTheTurnOwesMoreByThen(t *testing.T) {
	t.Parallel()
	surface := turn.Surface{Catalogue: []string{"jira_create", "slack_post"},
		Deliveries: map[string]string{"slack_post": "slack", "jira_create": "jira"}}
	for name, tc := range map[string]struct {
		owes turn.Reply
		args map[string]any
		want turn.Work
		says string
	}{
		"delivered where it was asked first": {
			owes: turn.ToolReply("slack").With(turn.ToolReply("jira")),
			args: map[string]any{"outcome": "delivered", "summary": "posted the plan", "deliveries": []any{"slack_post"}},
			want: turn.Work{Outcome: turn.OutcomeDelivered, Summary: "posted the plan", Deliveries: []string{"slack_post"}},
			says: "`jira`",
		},
		"nothing asked of it when it said so": {
			owes: turn.ToolReply("jira"),
			args: map[string]any{"outcome": "no_action", "summary": "nothing for me here"},
			want: turn.Work{Outcome: turn.OutcomeNoAction, Summary: "nothing for me here"},
			says: "You reported no_action",
		},
		"blocked before it was handed an item": {
			owes: turn.ToolReply("slack").With(turn.ParseReply("tool@item-9")),
			args: map[string]any{"outcome": "blocked", "summary": "tried", "evidence": "the build is red"},
			want: turn.Work{Outcome: turn.OutcomeBlocked, Summary: "tried", Evidence: "the build is red"},
			says: turn.PickupUntyped,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bridged := append(called("slack_post"), runner.BridgedCall{Call: ledger.Call{Name: runner.SubmitWorkTool,
				Args: tc.args, Result: "submitted"}, Seq: 2})
			if tc.want.Outcome == turn.OutcomeNoAction {
				bridged = bridged[1:]
			}
			r, _ := buildWith(t, []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}}, buildOpts{
				reply:  tc.owes,
				answer: func(context.Context, turn.Reply) (types.PickupAnswer, error) { return types.PickupUnanswered, nil },
				resume: &runner.Resume{State: execstate.State{Version: execstate.Version, Round: 1,
					ActiveTools: []string{"slack_post", "jira_create"}}, Answer: "done", Bridged: bridged},
			})
			w, _, err := r.Resume(t.Context(), nil)
			if err != nil {
				t.Fatalf("Resume: %v", err)
			}
			if w.Outcome != tc.want.Outcome || w.Summary != tc.want.Summary || w.Evidence != tc.want.Evidence ||
				!slices.Equal(w.Deliveries, tc.want.Deliveries) || w.Rescued {
				t.Errorf("the round is collected as %q, rescued %v, saying %q (evidence %q, deliveries %q); want what its "+
					"run submitted: %q, %q", w.Outcome, w.Rescued, w.Summary, w.Evidence, w.Deliveries, tc.want.Outcome,
					tc.want.Summary)
			}
			if v := turn.Check(w, nil, tc.owes, surface); !strings.Contains(v.Correction, tc.says) {
				t.Errorf("the turn's check says %q, want it to name the answer still owed (%q)", v.Correction, tc.says)
			}
		})
	}
}

// A SUBMISSION THIS BUILD CANNOT READ LEAVES ITS WORDS, under the engine's outcome: a
// later build's run may say what this one has no field for, and the run took it as
// submitted, so its reviewer is told what it says rather than that it said nothing, and
// the node's log why it was not read. Never its outcome or its taker, which the engine
// would act on. THE NEWEST ONLY: an earlier one it replaced never stands in for it.
//
// NOT PARALLEL: it reads the process's log.
//
// Mutations: collect it as a run that said nothing, keep its outcome or its taker, fall
// back to the submission before it, or say nothing of why, and a case goes red.
func TestASubmissionThisBuildCannotReadLeavesItsWords(t *testing.T) {
	logs := captureRunnerLogs(t)
	draft := map[string]any{"outcome": "blocked", "summary": "the first draft", "evidence": "the build is red"}
	for round, tc := range []struct {
		name, why string
		args      map[string]any
	}{
		{"a field this build has none of", "confidence", map[string]any{"outcome": "delivered", "summary": "posted the plan",
			"evidence": "the thread", "open_questions": "who signs?", "confidence": 0.9}},
		{"an outcome this build does not know", "deferred", map[string]any{"outcome": "deferred", "summary": "posted the plan",
			"evidence": "the thread", "open_questions": "who signs?", "handed_to": "run-2"}},
		{"a value of another shape", "deliveries", map[string]any{"outcome": "delivered", "summary": "posted the plan",
			"evidence": "the thread", "open_questions": "who signs?", "deliveries": map[string]any{"slack_post": 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := buildWith(t, []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}}, buildOpts{
				resume: &runner.Resume{State: execstate.State{Version: execstate.Version, Round: round + 1}, Answer: "done",
					Bridged: []runner.BridgedCall{
						{Call: ledger.Call{Name: runner.SubmitWorkTool, Args: draft, Result: "submitted"}, Seq: 1},
						{Call: ledger.Call{Name: runner.SubmitWorkTool, Args: tc.args, Result: "submitted"}, Seq: 2},
					}},
			})
			w, _, err := r.Resume(t.Context(), nil)
			if err != nil {
				t.Fatalf("Resume: %v", err)
			}
			if w.Outcome != turn.OutcomeIncomplete || !w.Rescued || w.HandedTo != "" {
				t.Errorf("collected as %q to %q, rescued %v; want the engine's own incomplete", w.Outcome, w.HandedTo, w.Rescued)
			}
			if w.Summary != "posted the plan" || w.Evidence != "the thread" || w.OpenQuestions != "who signs?" {
				t.Errorf("the round says %q, %q, %q; want the words of the run's newest submission", w.Summary, w.Evidence,
					w.OpenQuestions)
			}
			told := logs.lines(t, "agent_run_submission_unreadable")
			if len(told) != round+1 {
				t.Fatalf("%d submissions are logged as unreadable after %d rounds", len(told), round+1)
			}
			if why, _ := told[round]["error"].(string); !strings.Contains(why, tc.why) {
				t.Errorf("the log says %q of it, want what this build could not read (%s)", why, tc.why)
			}
		})
	}
}
