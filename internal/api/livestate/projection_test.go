package livestate_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/livestate"
	"github.com/crewlet/crewlet/internal/decision"
)

// --- what a seat has spent ---------------------------------------------- //

func TestATurnCompletionCarriesNoSecondSpendTotal(t *testing.T) {
	t.Parallel()
	// What a seat SPENT is the spend rollup's per-agent row, folded from
	// the phase records by internal/tokens. The overlay used to keep its
	// own sum of turn totals as well: a second aggregation of the same
	// spend, over whatever turns this process happened to have seen, that
	// no store read could ever reproduce. The turn still moves the seat.
	//
	// ON A PINNED CLOCK, with a phase record stamped beside the turn's end
	// as the CONTROL: the window ages on the projection's clock, and on the
	// wall clock this case's stamps left it long ago — so a turn completion
	// folded as spend would be refused as already aged, and an empty window
	// would say nothing about whether it was folded. The phase record
	// counting is what proves the turn's end was inside the window too.
	const ended = "2026-06-14T12:00:05Z"
	s := stoppedAt(t, ended)
	s.Apply(env("agent_phase_started", map[string]any{"agent_id": "Lead", "turn_id": "tn-1", "phase": "execute"}))
	s.Apply(env("agent_phase_completed", map[string]any{
		"agent_id": "Lead", "turn_id": "tn-1", "phase": "execute",
		"input_tokens": 10, "output_tokens": 2, "total_tokens": 12,
	}, id("phase"), at(ended)))
	change := s.Apply(env("agent_turn_completed", map[string]any{
		"agent_id": "Lead", "turn_id": "tn-1", "input_tokens": 10, "output_tokens": 2, "total_tokens": 12,
	}, id("turn"), at(ended)))

	if _, moved := change.Agents["Lead"]; !moved {
		t.Error("a turn ending did not move its seat")
	}
	rows := s.MergeAgents([]map[string]any{{"agent_id": "Lead"}})
	for _, key := range []string{"input_tokens", "output_tokens", "total_tokens"} {
		if v, present := rows[0][key]; present {
			t.Errorf("the merged seat row carries %s = %v, a total no rollup agrees with", key, v)
		}
	}
	if ids := spendIDs(s); !slices.Equal(ids, []string{"phase"}) {
		t.Errorf("the window holds %v, want the phase record alone: spend is folded from "+
			"phases, and a turn completion is not one", ids)
	}
}

// --- the activity feed -------------------------------------------------- //

func TestPersistedEventsAreReturnedNewestFirst(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	for i, kind := range []string{
		"agent_phase_started", "agent_phase_completed", "agent_turn_completed",
	} {
		s.Apply(env(kind, map[string]any{"agent_id": "Lead"}, id(string(rune('a'+i)))))
	}
	feed := s.RecentEvents(0)
	if len(feed) != 3 {
		t.Fatalf("feed = %d rows, want 3", len(feed))
	}
	if feed[0].Type != "agent_turn_completed" {
		t.Errorf("newest row = %q, want agent_turn_completed", feed[0].Type)
	}
	if got := s.RecentEvents(2); len(got) != 2 || got[0].Type != "agent_turn_completed" {
		t.Errorf("limited feed = %v", got)
	}
}

func TestTheFeedIsBoundedAndDropsTheOldest(t *testing.T) {
	t.Parallel()
	s := livestate.New(livestate.WithFeedLimit(3))
	for i := range 6 {
		s.Apply(env("agent_phase_started", map[string]any{"agent_id": "Lead"},
			id(string(rune('a'+i))), at(time.Date(2026, 6, 14, 12, i, 0, 0, time.UTC).Format(time.RFC3339))))
	}
	feed := s.RecentEvents(0)
	if len(feed) != 3 {
		t.Fatalf("feed = %d rows, want the cap of 3", len(feed))
	}
	if feed[0].ID != "f" || feed[2].ID != "d" {
		t.Errorf("feed ids = %s..%s, want the three newest", feed[0].ID, feed[2].ID)
	}
}

func TestUncategorizedEventsAreNotBuffered(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	s.Apply(env("agent_phase_started", map[string]any{"agent_id": "Lead"}, streamOnly))
	if got := s.RecentEvents(0); len(got) != 0 {
		t.Errorf("feed = %v, want empty", got)
	}
}

func TestAFeedRowCarriesTheFailureFlag(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	s.Apply(env("agent_phase_completed", map[string]any{"agent_id": "Lead", "failed": true}))
	feed := s.RecentEvents(0)
	if len(feed) != 1 || !feed[0].Failed {
		t.Errorf("feed = %+v, want one failed row", feed)
	}
}

func TestFailureByEventTypeNeedsNoPayloadFlag(t *testing.T) {
	t.Parallel()
	// Some events ARE a failure by their very type, independent of any
	// payload flag, and three layers have to agree about which.
	for _, kind := range []string{
		"executor_failed", "llm_unavailable", "budget_exhausted", "turn.guard_breach",
	} {
		s := livestate.New()
		s.Apply(env(kind, map[string]any{"agent_id": "Lead"}))
		feed := s.RecentEvents(0)
		if len(feed) != 1 || !feed[0].Failed {
			t.Errorf("%s: feed = %+v, want a failed row", kind, feed)
		}
	}
}

func TestAnOrdinaryEventIsNotMarkedFailed(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	s.Apply(env("agent_turn_completed", map[string]any{"agent_id": "Lead"}))
	if feed := s.RecentEvents(0); len(feed) != 1 || feed[0].Failed {
		t.Errorf("feed = %+v, want an unfailed row", feed)
	}
}

// --- merging onto static rows ------------------------------------------- //

func TestTheOverlayIsMergedOntoStaticRows(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	s.Apply(env("agent_phase_started", map[string]any{
		"agent_id": "Lead", "phase": "execute", "turn_id": "t-1",
	}))

	rows := s.MergeAgents([]map[string]any{
		{"agent_id": "Lead", "handle": "lead", "unit": "Eng"},
		{"agent_id": "Quiet", "handle": "quiet"},
	})
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	if rows[0]["handle"] != "lead" || rows[0]["unit"] != "Eng" {
		t.Errorf("the static half was lost: %v", rows[0])
	}
	if rows[0]["activity"] != livestate.ActivityWorking {
		t.Errorf("activity = %v, want working", rows[0]["activity"])
	}
	// A ROLE WITH NO LIVE ENTRY STILL HAS A STATE: nothing the events said
	// is needed to know it is waiting for work. A row without one was drawn
	// as offline, which for a seat a peer was serving was simply false.
	if rows[1]["activity"] != livestate.ActivityIdle {
		t.Errorf("a role with no live entry has activity %v, want idle", rows[1]["activity"])
	}
}

func TestMergingDoesNotMutateTheCallersRows(t *testing.T) {
	t.Parallel()
	s := livestate.New()
	s.Apply(env("agent_phase_started", map[string]any{
		"agent_id": "Lead", "phase": "execute", "turn_id": "t-1",
	}))

	static := map[string]any{"agent_id": "Lead", "handle": "lead"}
	s.MergeAgents([]map[string]any{static})
	if _, ok := static["activity"]; ok {
		t.Error("MergeAgents wrote into the caller's own row")
	}
}

// --- sandbox projection -------------------------------------------------- //

// fixtureNow is just after the timestamps these fixtures use.
//
// Every sandbox test pins it. The entries are swept on read against the wall
// clock, and a fixture dated in the past — which every fixture with a literal
// date eventually is — would be swept before the assertion ran, so the test
// would fail for a reason that has nothing to do with what it is checking.
var fixtureNow = time.Date(2026, 6, 14, 12, 30, 0, 0, time.UTC)

func sandboxState(t *testing.T) *livestate.LiveState {
	t.Helper()
	return livestate.New(livestate.WithClock(func() time.Time { return fixtureNow }))
}

func sandboxPayload(turnID string) map[string]any {
	return map[string]any{
		"turn_id": turnID, "role": "Coder", "agent_handle": "coder",
		"agent_id": "a-9", "harness": "claude", "sandbox_id": "sb-1",
		"task": "fix the build", "provider_key": "spare", "model": "claude-haiku",
	}
}

func TestAnExecutorIsTrackedThenDropped(t *testing.T) {
	t.Parallel()
	s := sandboxState(t)
	s.Apply(env("executor_launched", sandboxPayload("tn-1")))

	runs := s.ActiveExecutors()
	if len(runs) != 1 {
		t.Fatalf("runs = %d, want 1", len(runs))
	}
	if runs[0].Status != "running" || runs[0].Task != "fix the build" {
		t.Errorf("entry = %+v", runs[0])
	}
	// THE MEMBER THE RUN WAS LAUNCHED ON, which a running run is drawn with.
	if runs[0].ProviderKey != "spare" || runs[0].Model != "claude-haiku" {
		t.Errorf("entry names %q/%q, want the member the run was launched on",
			runs[0].ProviderKey, runs[0].Model)
	}

	s.Apply(env("executor_finished", map[string]any{"turn_id": "tn-1"}))
	if runs := s.ActiveExecutors(); len(runs) != 0 {
		t.Errorf("runs = %+v, want none after completion", runs)
	}
}

// A RUN WHOSE TURN ENDED WHILE ITS HARNESS RUNS ITS PASSES STAYS, FINISHING,
// UNTIL THEIR END IS ANNOUNCED (ADR-2865): the turn's end says so, and only the
// passes' end, for the launch held, drops it; a repeat of either moves nothing.
//
// Mutation: drop the turn's end's finishing case, and the run leaves the panel
// while its box still works.
func TestAFinishingRunStaysUntilItsPassesEnd(t *testing.T) {
	t.Parallel()
	s := sandboxState(t)
	launched := sandboxPayload("tn-1")
	launched["launch_id"] = "l-1"
	s.Apply(env("executor_launched", launched))

	s.Apply(env("executor_finished", map[string]any{"turn_id": "tn-1", "launch_id": "l-1", "finishing": true}))
	runs := s.ActiveExecutors()
	if len(runs) != 1 || runs[0].Status != livestate.ExecutorFinishing {
		t.Fatalf("runs = %+v after the turn's end, want the run finishing", runs)
	}
	s.Apply(env("executor_passes_over", map[string]any{"turn_id": "tn-1", "launch_id": "l-2"}))
	if runs := s.ActiveExecutors(); len(runs) != 1 {
		t.Fatalf("runs = %+v after another launch's passes ended, want the run still finishing", runs)
	}
	s.Apply(env("executor_passes_over", map[string]any{"turn_id": "tn-1", "launch_id": "l-1"}))
	if runs := s.ActiveExecutors(); len(runs) != 0 {
		t.Fatalf("runs = %+v after its passes ended, want none", runs)
	}
	s.Apply(env("executor_finished", map[string]any{"turn_id": "tn-1", "launch_id": "l-1", "finishing": true}))
	if runs := s.ActiveExecutors(); len(runs) != 0 {
		t.Fatalf("runs = %+v after a repeat of the turn's end, want none", runs)
	}
}

// A FINISHING RUN LEAVES WITH ITS LAUNCH RECORD (ADR-2865), published as its
// passes are collected, where their end's announcement never came; a running
// run, or another launch's record, leaves it be.
//
// Mutation: drop any run on a launch record, or keep a finishing one, and it
// goes red.
func TestAFinishingRunLeavesWithItsLaunchRecord(t *testing.T) {
	t.Parallel()
	s := sandboxState(t)
	launched := sandboxPayload("tn-1")
	launched["launch_id"] = "l-1"
	s.Apply(env("executor_launched", launched))
	s.Apply(env("executor_collected", map[string]any{"turn_id": "tn-1", "launch_id": "l-1"}))
	if runs := s.ActiveExecutors(); len(runs) != 1 {
		t.Fatalf("runs = %+v after a running run's launch record, want it still running", runs)
	}
	s.Apply(env("executor_finished", map[string]any{"turn_id": "tn-1", "launch_id": "l-1", "finishing": true}))
	s.Apply(env("executor_collected", map[string]any{"turn_id": "tn-1", "launch_id": "l-0"}))
	if runs := s.ActiveExecutors(); len(runs) != 1 {
		t.Fatalf("runs = %+v after another launch's record, want the run still finishing", runs)
	}
	s.Apply(env("executor_collected", map[string]any{"turn_id": "tn-1", "launch_id": "l-1"}))
	if runs := s.ActiveExecutors(); len(runs) != 0 {
		t.Fatalf("runs = %+v after its launch record, want none", runs)
	}
}

func TestAClarificationFlipsARunToAwaitingAPerson(t *testing.T) {
	t.Parallel()
	s := sandboxState(t)
	s.Apply(env("executor_launched", sandboxPayload("tn-1")))
	s.Apply(env("executor_asked", map[string]any{
		"turn_id": "tn-1", "question": "which branch?", "audience": "author",
	}))

	runs := s.ActiveExecutors()
	if len(runs) != 1 {
		t.Fatalf("runs = %d, want 1", len(runs))
	}
	// THE RUN RECORD'S OWN WORD, which is the one the dashboard asks
	// "is a person needed?" in. This projection used to write
	// `awaiting_input`, which the record cannot, so the answer was never
	// yes for a live run.
	if runs[0].Status != livestate.ExecutorAwaiting {
		t.Errorf("status = %q, want %q", runs[0].Status, livestate.ExecutorAwaiting)
	}
	if runs[0].Question != "which branch?" || runs[0].Audience != "author" {
		t.Errorf("entry = %+v", runs[0])
	}
	// The started event's own fields survive the flip.
	if runs[0].Task != "fix the build" {
		t.Errorf("task = %q, want the one the run started with", runs[0].Task)
	}
}

// A QUESTION PUT WHILE THE RUN IS HELD LEAVES IT RUNNING, waiting on a person
// all the same: the run is paused once its record says it parked, which no
// second announcement says (ADR-0213).
//
// Mutation: flip a held put to awaiting, or leave its question not waiting;
// leave it waiting once answered, or once withdrawn.
func TestAQuestionPutWhileHeldLeavesTheRunRunning(t *testing.T) {
	t.Parallel()
	s := sandboxState(t)
	s.Apply(env("executor_launched", sandboxPayload("tn-1")))
	s.Apply(env("executor_asked", map[string]any{
		"turn_id": "tn-1", "question": "which branch?", "audience": "author", "held": true,
	}))
	runs := s.ActiveExecutors()
	if len(runs) != 1 || runs[0].Status != livestate.ExecutorRunning || runs[0].PausedAt != "" ||
		!runs[0].QuestionWaits || runs[0].Question != "which branch?" {
		t.Fatalf("runs = %+v, want it running with its question waiting", runs)
	}
	// ANSWERED AND CARRYING ON: its question waits on nobody at once; an answer
	// to another of its questions moves nothing.
	launch := runs[0].LaunchID
	s.Apply(env("executor_answered", map[string]any{
		"turn_id": "tn-1", "launch_id": "another-job", "outcome": "resumed",
	}))
	if runs := s.ActiveExecutors(); !runs[0].QuestionWaits {
		t.Errorf("an answer to another question cleared the wait: %+v", runs[0])
	}
	s.Apply(env("executor_answered", map[string]any{"turn_id": "tn-1", "launch_id": launch, "outcome": "resumed"}))
	if runs := s.ActiveExecutors(); runs[0].QuestionWaits || runs[0].Status != livestate.ExecutorRunning {
		t.Errorf("answered: %+v, want it running with nothing waiting", runs[0])
	}
	// WITHDRAWN as the engine ended it at its turn's cap: waited on by nobody.
	s.Apply(env("executor_asked", map[string]any{
		"turn_id": "tn-1", "question": "which tag?", "audience": "author", "held": true,
	}))
	s.Apply(env("executor_answered", map[string]any{"turn_id": "tn-1", "launch_id": launch, "outcome": "withdrawn"}))
	if runs := s.ActiveExecutors(); runs[0].QuestionWaits {
		t.Errorf("withdrawn: %+v, want nothing waiting", runs[0])
	}
	rec := executorRecord("tn-1", "Coder", livestate.ExecutorAwaiting, fixtureNow)
	rec.Entry.QuestionWaits, rec.Entry.Question = true, "which branch?"
	s.ReconcileExecutors([]livestate.ExecutorRecord{rec}, fixtureNow.Add(time.Second))
	if runs := s.ActiveExecutors(); runs[0].Status != livestate.ExecutorAwaiting || !runs[0].QuestionWaits {
		t.Errorf("parked: %+v, want it awaiting its question", runs[0])
	}
}

// A QUESTION STAYS SHOWN WHILE ITS RUN GOES ON IN A MEET BESIDE IT: nothing asks it again,
// so the job carrying the run on keeps it, still named by the job that asked it, until it is
// answered under that name. A job told the answer, or one beside a question this view never
// saw asked, shows none.
//
// Mutations, each red: drop the question at the relaunch; name it by the job at work; keep
// it for a relaunch beside no question, or beside another.
func TestAQuestionStaysShownWhileItsRunGoesOnInAMeet(t *testing.T) {
	t.Parallel()
	job := func(launch, askedIn string) map[string]any {
		payload := sandboxPayload("tn-1")
		payload["launch_id"] = launch
		if askedIn != "" {
			payload["asked_in"] = askedIn
		}
		return payload
	}
	s := sandboxState(t)
	s.Apply(env("executor_launched", job("job-1", "")))
	s.Apply(env("executor_asked", map[string]any{"turn_id": "tn-1", "question": "which branch?",
		"question_context": "main moved", "audience": "author", "audience_handles": []any{"ana"},
		"audience_administrators": true, "launch_id": "job-1"}))
	s.Apply(env("executor_launched", job("job-2", "job-1")))
	got := s.ActiveExecutors()[0]
	if got.Status != livestate.ExecutorRunning || got.LaunchID != "job-2" || got.AskedIn != "job-1" ||
		!got.QuestionWaits || got.Question != "which branch?" || got.QuestionContext != "main moved" ||
		got.Audience != "author" || !slices.Equal(got.AudienceHandles, []string{"ana"}) || !got.AudienceAdministrators {
		t.Errorf("carried on in a meet it reads %+v, want job-2 running beside job-1's question", got)
	}
	s.Apply(env("executor_answered", map[string]any{"turn_id": "tn-1", "launch_id": "job-1", "outcome": "resumed"}))
	if got = s.ActiveExecutors()[0]; got.QuestionWaits || got.AskedIn != "" {
		t.Errorf("answered under its own name it reads %+v, want nothing waiting", got)
	}
	for name, next := range map[string]map[string]any{"told the answer": job("job-3", ""),
		"beside a question never seen": job("job-3", "job-0")} {
		s.Apply(env("executor_asked", map[string]any{"turn_id": "tn-1", "question": "which tag?", "launch_id": "job-2"}))
		s.Apply(env("executor_launched", next))
		if got = s.ActiveExecutors()[0]; got.QuestionWaits || got.Question != "" || got.AskedIn != "" {
			t.Errorf("%s: the next job reads %+v, want no question", name, got)
		}
	}
}

// A PARKED RUN CARRIES THE QUESTION'S JOB AND THE CALL IT HOLDS, from the
// announcement and from the record alike, so a live surface offers the answer
// the engine takes: `answer_executor` names the launch, and a held call is
// refused there and answered through the approvals route. A run relaunched
// after its answer holds no call any more. The set handed out is a copy.
//
// Mutation: drop either field from the announcement's reading or the record's,
// keep the call across a relaunch, or hand out the projection's own call, and
// this fails.
func TestAParkedRunCarriesItsQuestionsJobAndHeldCall(t *testing.T) {
	t.Parallel()
	s := sandboxState(t)
	s.Apply(env("executor_launched", map[string]any{
		"turn_id": "tn-1", "role": "Coder", "launch_id": "job-1", "task": "merge it",
	}))
	s.Apply(env("executor_asked", map[string]any{
		"turn_id": "tn-1", "question": "May it call merge_pull_request?", "launch_id": "job-1",
		"held_call": map[string]any{
			"id": "call-1", "server": "github", "tool": "merge_pull_request",
			"raw": "merge_pull_request", "digest": "d1", "held_at": "2026-06-14T12:00:00Z",
		},
	}))
	runs := s.ActiveExecutors()
	if len(runs) != 1 || runs[0].LaunchID != "job-1" || runs[0].HeldCall == nil ||
		runs[0].HeldCall.ID != "call-1" || runs[0].HeldCall.Tool != "merge_pull_request" ||
		runs[0].HeldCall.HeldAt != "2026-06-14T12:00:00Z" {
		t.Fatalf("runs = %+v, want the question's job and its held call", runs)
	}
	runs[0].HeldCall.ID = "mallory"
	if again := s.ActiveExecutors(); again[0].HeldCall.ID != "call-1" {
		t.Error("editing the set handed out changed the call the projection holds")
	}

	s.Apply(env("executor_launched", map[string]any{
		"turn_id": "tn-1", "role": "Coder", "launch_id": "job-2", "task": "merge it",
	}))
	if runs := s.ActiveExecutors(); runs[0].LaunchID != "job-2" || runs[0].HeldCall != nil {
		t.Errorf("relaunched run = %+v, want the new job and no held call", runs[0])
	}

	rec := executorRecord("tn-2", "Coder", livestate.ExecutorAwaiting, fixtureNow.Add(-time.Hour))
	rec.Entry.LaunchID = "job-9"
	rec.Entry.HeldCall = &livestate.HeldCall{ID: "call-9", Server: "github", Tool: "close_issue"}
	s.ReconcileExecutors([]livestate.ExecutorRecord{rec}, fixtureNow)
	i := slices.IndexFunc(s.ActiveExecutors(), func(e livestate.ExecutorEntry) bool {
		return e.TurnID == "tn-2"
	})
	if i < 0 || s.ActiveExecutors()[i].HeldCall == nil || s.ActiveExecutors()[i].LaunchID != "job-9" {
		t.Errorf("a run read from the record lost its question's job or held call: %+v",
			s.ActiveExecutors())
	}
}

// SEVERAL QUESTIONS ASKED AT ONCE ARE READ OFF THE ANNOUNCEMENT AS THEY WERE ASKED, and any
// this build cannot read are none: the run still asks, in the question's own line. A run
// relaunched with its answers asks none any more.
//
// Mutation: leave them off the run, or draw questions that break the shape, whose answer
// the engine would refuse, and this fails.
func TestAnAnnouncementsQuestionsAreReadWholeOrNotAtAll(t *testing.T) {
	t.Parallel()
	asked := []decision.Question{{ID: "1", Header: "Checks", Question: "Which checks?", Multiple: true,
		Options:     []decision.Option{{ID: "1", Label: "Lint", Detail: "Style only"}, {ID: "2", Label: "Tests"}},
		Recommended: []string{"2"}}}
	for name, c := range map[string]struct {
		questions any
		want      []decision.Question
	}{
		"as they were asked": {asked, asked},
		"none":               {nil, nil},
		"no list":            {"Which checks?", nil},
		"one of no options":  {[]any{map[string]any{"id": "1", "question": "Which checks?"}}, nil},
	} {
		raw, err := json.Marshal(map[string]any{"turn_id": "tn-1", "role": "Coder", "question": "Which checks?",
			"questions": c.questions})
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatal(err)
		}
		s := sandboxState(t)
		s.Apply(env("executor_asked", payload))
		if runs := s.ActiveExecutors(); len(runs) != 1 || runs[0].Question != "Which checks?" ||
			!reflect.DeepEqual(runs[0].Questions, c.want) {
			t.Errorf("%s: runs = %+v, want one asking %+v", name, runs, c.want)
		}
		s.Apply(env("executor_launched", map[string]any{"turn_id": "tn-1", "role": "Coder", "launch_id": "job-2"}))
		if runs := s.ActiveExecutors(); len(runs) != 1 || runs[0].Questions != nil {
			t.Errorf("%s: the relaunched run is %+v, want no question", name, runs)
		}
	}
}

func TestAClarificationWithNoPriorStartSynthesizesAnEntry(t *testing.T) {
	t.Parallel()
	// The API can come up mid-run, so the start may simply have been
	// missed. Dropping the signal would hide a run that is blocked on a
	// human.
	s := sandboxState(t)
	s.Apply(env("executor_asked", map[string]any{
		"turn_id": "tn-1", "role": "Coder", "question": "which branch?",
	}))
	runs := s.ActiveExecutors()
	if len(runs) != 1 || runs[0].Status != livestate.ExecutorAwaiting {
		t.Fatalf("runs = %+v, want one entry awaiting a person", runs)
	}
	if runs[0].Role != "Coder" {
		t.Errorf("role = %q", runs[0].Role)
	}
}

func TestActiveSandboxesAreOldestFirst(t *testing.T) {
	t.Parallel()
	// Oldest-first so the longest-running job — the one most likely to
	// need attention — sorts to the top of the panel.
	s := sandboxState(t)
	s.Apply(env("executor_launched", sandboxPayload("tn-late"),
		at("2026-06-14T12:05:00+00:00")))
	s.Apply(env("executor_launched", sandboxPayload("tn-early"),
		at("2026-06-14T12:01:00+00:00")))

	runs := s.ActiveExecutors()
	got := []string{runs[0].TurnID, runs[1].TurnID}
	if !slices.Equal(got, []string{"tn-early", "tn-late"}) {
		t.Errorf("order = %v, want oldest first", got)
	}
}

func TestASandboxEventWithNoTurnIDIsIgnored(t *testing.T) {
	t.Parallel()
	s := sandboxState(t)
	s.Apply(env("executor_launched", map[string]any{"agent_id": "Coder"}))
	if runs := s.ActiveExecutors(); len(runs) != 0 {
		t.Errorf("runs = %+v, want none: the entry is keyed by turn id", runs)
	}
}

func TestAParkedRunOlderThanADayIsStillShown(t *testing.T) {
	t.Parallel()
	// A run parked on a question can rightly wait days for a person, and
	// that is the state this panel most needs to show. It used to be aged
	// out at twelve hours, so the runs that most needed somebody were the
	// ones least likely to be on screen.
	now := time.Date(2026, 6, 17, 12, 0, 0, 0, time.UTC)
	s := livestate.New(livestate.WithClock(func() time.Time { return now }))
	s.Apply(env("executor_launched", sandboxPayload("tn-1"),
		at("2026-06-14T12:00:00Z")))
	s.Apply(env("executor_asked", map[string]any{
		"turn_id": "tn-1", "role": "Coder", "question": "which branch?",
	}, at("2026-06-14T12:10:00Z")))

	runs := s.ActiveExecutors()
	if len(runs) != 1 || runs[0].Status != livestate.ExecutorAwaiting {
		t.Fatalf("runs = %+v, want the three-day-old parked run still shown", runs)
	}
	if runs[0].PausedAt != "2026-06-14T12:10:00Z" {
		t.Errorf("paused at %q, want the instant it stopped to ask", runs[0].PausedAt)
	}
}

func TestAFailedRunLeavesTheSandboxesSet(t *testing.T) {
	t.Parallel()
	// A run lost to an unreachable box or a stranded claim announces it with
	// executor_failed, which this projection read nothing of: the run
	// stayed on the panel as running until an age-out took it.
	s := sandboxState(t)
	s.Apply(env("executor_launched", sandboxPayload("tn-1")))
	change := s.Apply(env("executor_failed", map[string]any{
		"turn_id": "tn-1", "role": "Coder", "reason": "collect_unreachable",
	}, id("e-failed")))

	if !change.Executors {
		t.Error("a lost run did not move the sandbox set")
	}
	if runs := s.ActiveExecutors(); len(runs) != 0 {
		t.Errorf("runs = %+v, want the lost run gone", runs)
	}
}

// A STOPPED RUN LEAVES THE SET AT ONCE: a person who paused the seat to stop
// it is looking at the panel, and a run drawn as running until the next
// reconcile reads as a stop that did not work.
func TestAStoppedRunLeavesTheSandboxesSetAtOnce(t *testing.T) {
	t.Parallel()
	s := sandboxState(t)
	s.Apply(env("executor_launched", sandboxPayload("tn-1")))
	change := s.Apply(env("executor_stopped", map[string]any{
		"turn_id": "tn-1", "role": "Coder", "stopped_by": "jane", "stopped_by_kind": "human",
	}, id("e-stopped")))

	if !change.Executors {
		t.Error("a stopped run did not move the sandbox set")
	}
	if runs := s.ActiveExecutors(); len(runs) != 0 {
		t.Errorf("runs = %+v, want the stopped run gone", runs)
	}
}

func TestAStartedRunNamesItsItemAndItsOwner(t *testing.T) {
	t.Parallel()
	s := sandboxState(t)
	s.Apply(env("executor_launched", with(sandboxPayload("tn-1"), map[string]any{
		"node":      "core-1",
		"work_item": map[string]any{"backend": "native", "id": "t-9", "key": "ENG-9", "project": "p-1"},
	})))
	runs := s.ActiveExecutors()
	if len(runs) != 1 {
		t.Fatalf("runs = %+v, want one", runs)
	}
	if runs[0].Owner != "core-1" {
		t.Errorf("owner = %q, want the node that announced the start", runs[0].Owner)
	}
	if runs[0].WorkItem == nil || runs[0].WorkItem.Key != "ENG-9" || runs[0].WorkItem.ID != "t-9" {
		t.Errorf("work item = %+v, want ENG-9", runs[0].WorkItem)
	}
}

// record is one durable run as the reconcile is handed it.
func record(turnID string, status livestate.ExecutorStatus, launch string) livestate.ExecutorRecord {
	return livestate.ExecutorRecord{
		Entry: livestate.ExecutorEntry{
			TurnID: turnID, Role: "Coder", AgentHandle: "coder", Status: status,
			StartedAt: "2026-06-14T11:00:00Z", Owner: "core-2", Task: "from the record",
		},
		LaunchID: launch,
	}
}

func TestReconcileRemovesARunTheStoreNoLongerHolds(t *testing.T) {
	t.Parallel()
	// The event that would have cleared it never arrived: a completion is
	// as lossy as a start. The durable record no longer holds the run, and
	// the record is the truth about which runs exist.
	s := sandboxState(t)
	s.Apply(env("executor_launched", sandboxPayload("tn-ghost")))

	change := s.ReconcileExecutors(nil, fixtureNow.Add(time.Second))
	if !change.Executors {
		t.Error("dropping a ghost did not move the sandbox set")
	}
	if runs := s.ActiveExecutors(); len(runs) != 0 {
		t.Errorf("runs = %+v, want the run the record no longer holds gone", runs)
	}
}

func TestReconcileKeepsARunStartedWhileTheRecordWasRead(t *testing.T) {
	t.Parallel()
	// The listing began before the run's record was written, so it cannot
	// hold it — and the start event this process learned of after the read
	// began is the newer truth.
	s := sandboxState(t)
	s.Apply(env("executor_launched", sandboxPayload("tn-new")))

	s.ReconcileExecutors(nil, fixtureNow.Add(-time.Second))
	if runs := s.ActiveExecutors(); len(runs) != 1 {
		t.Errorf("runs = %+v, want the run started during the read kept", runs)
	}
}

func TestReconcileSeedsWhatTheEventsNeverSaid(t *testing.T) {
	t.Parallel()
	// A process that came up while runs were in flight — parked on a
	// question for days, or still coding — saw none of their starts.
	s := sandboxState(t)
	change := s.ReconcileExecutors([]livestate.ExecutorRecord{
		record("tn-parked", livestate.ExecutorAwaiting, "l-1"),
		record("tn-running", livestate.ExecutorRunning, "l-2"),
		// A run whose turn has taken its result back is over.
		record("tn-resumed", livestate.ExecutorStatus("resumed"), "l-3"),
	}, fixtureNow)

	if !change.Executors {
		t.Error("seeding from the record did not move the sandbox set")
	}
	runs := s.ActiveExecutors()
	var got []string
	for _, r := range runs {
		got = append(got, r.TurnID+"="+string(r.Status))
	}
	slices.Sort(got)
	want := []string{"tn-parked=awaiting_clarification", "tn-running=running"}
	if !slices.Equal(got, want) {
		t.Errorf("runs = %v, want %v", got, want)
	}
	if again := s.ReconcileExecutors([]livestate.ExecutorRecord{
		record("tn-parked", livestate.ExecutorAwaiting, "l-1"),
		record("tn-running", livestate.ExecutorRunning, "l-2"),
	}, fixtureNow.Add(time.Second)); again.Executors {
		t.Error("a reconcile that found nothing new reported a move, which pushes the panel for nothing")
	}
}

func TestReconcileDoesNotResurrectARunWhoseCompletionLanded(t *testing.T) {
	t.Parallel()
	// The record lags its run's end by the collection the end starts: the
	// completion is announced while the record still says running. Put
	// back, the finished job would be drawn as running until the next read.
	s := sandboxState(t)
	s.Apply(env("executor_launched", with(sandboxPayload("tn-1"), map[string]any{"launch_id": "l-1"})))
	s.Apply(env("executor_finished", map[string]any{"turn_id": "tn-1", "launch_id": "l-1"}))

	s.ReconcileExecutors([]livestate.ExecutorRecord{
		record("tn-1", livestate.ExecutorRunning, "l-1"),
	}, fixtureNow.Add(time.Second))
	if runs := s.ActiveExecutors(); len(runs) != 0 {
		t.Errorf("runs = %+v, want the completed job kept off the panel", runs)
	}

	// A RELAUNCH in the same turn is another job, and it is shown.
	s.ReconcileExecutors([]livestate.ExecutorRecord{
		record("tn-1", livestate.ExecutorRunning, "l-2"),
	}, fixtureNow.Add(2*time.Second))
	if runs := s.ActiveExecutors(); len(runs) != 1 {
		t.Errorf("runs = %+v, want the relaunched job shown", runs)
	}
}

// A RUN'S END COVERS ITS OWN LAUNCH AND NO OTHER: a failure names the job it
// ended as a completion does, so the record that still describes that job is
// one that has not caught up, and a relaunch of the same turn is shown.
func TestARunsFailureCoversOnlyItsOwnLaunch(t *testing.T) {
	t.Parallel()
	s := sandboxState(t)
	s.Apply(env("executor_launched", with(sandboxPayload("tn-1"), map[string]any{"launch_id": "l-1"})))
	s.Apply(env("executor_failed", map[string]any{"turn_id": "tn-1", "launch_id": "l-1"}, id("e2")))

	s.ReconcileExecutors([]livestate.ExecutorRecord{
		record("tn-1", livestate.ExecutorRunning, "l-1"),
	}, fixtureNow.Add(time.Second))
	if runs := s.ActiveExecutors(); len(runs) != 0 {
		t.Errorf("runs = %+v, want the failed launch kept off the panel", runs)
	}
	s.ReconcileExecutors([]livestate.ExecutorRecord{
		record("tn-1", livestate.ExecutorRunning, "l-2"),
	}, fixtureNow.Add(2*time.Second))
	if runs := s.ActiveExecutors(); len(runs) != 1 || runs[0].TurnID != "tn-1" {
		t.Errorf("runs = %+v, want the turn's next launch shown", runs)
	}
}

func TestReconcileTakesTheRecordsWordOverAnOlderEvent(t *testing.T) {
	t.Parallel()
	// The event said running; the record, read later, says the run stopped
	// to ask a question whose announcement was lost.
	s := sandboxState(t)
	s.Apply(env("executor_launched", sandboxPayload("tn-1")))
	parked := record("tn-1", livestate.ExecutorAwaiting, "l-1")
	parked.Entry.Question = "which branch?"
	parked.Entry.PausedAt = "2026-06-14T12:20:00Z"

	s.ReconcileExecutors([]livestate.ExecutorRecord{parked}, fixtureNow.Add(time.Second))
	runs := s.ActiveExecutors()
	if len(runs) != 1 || runs[0].Status != livestate.ExecutorAwaiting ||
		runs[0].Question != "which branch?" || runs[0].Owner != "core-2" {
		t.Fatalf("runs = %+v, want the record's parked run", runs)
	}
	// What only the announcement carried survives: its one-line task and
	// the instant the run was announced.
	if runs[0].Task != "fix the build" || runs[0].StartedAt != defaultTS {
		t.Errorf("task %q started %q, want the announcement's", runs[0].Task, runs[0].StartedAt)
	}
}

func TestASandboxEventDoesNotCreateASeatTheCompanyLacks(t *testing.T) {
	t.Parallel()
	// A run moves its seat's state, so a run starting pushes that seat — but
	// only a seat the company HAS. Minting an entry for any seat a run names
	// would put a row on screen for a seat the roster may not contain, the
	// moment an executor of a removed seat started.
	s := sandboxState(t)
	change := s.Apply(env("executor_launched", sandboxPayload("tn-1")))

	if !change.Executors {
		t.Error("the sandbox set did not move")
	}
	if len(change.Agents) != 0 {
		t.Errorf("a sandbox event moved seats the company does not have: %v", change.Agents)
	}
	if got := s.AgentOverlay("a-9"); got != nil {
		t.Errorf("a sandbox event created a seat entry: %+v", got)
	}

	// The company's own seat moves with its run — matched by the agent id
	// the run carries, never the role name beside it.
	s.SetPlacement(map[string]bool{"a-9": true})
	change = s.Apply(env("executor_finished", sandboxPayload("tn-1"), id("e2")))
	if _, moved := change.Agents["a-9"]; !moved {
		t.Errorf("a run ending did not push its seat: %v", change.Agents)
	}
	if s.AgentOverlay("Coder") != nil {
		t.Error("the run filed an entry under its seat's role name")
	}
	if got := s.AgentOverlay("a-9"); got == nil || got.Activity != livestate.ActivityIdle {
		t.Errorf("overlay = %+v, want the seat idle once its run ended", got)
	}
}

func TestADiscardedProgressRoundMakesNoEntry(t *testing.T) {
	t.Parallel()
	// A straggler round the guards discard moves nothing, so it must not
	// leave an entry behind either: an entry is the projection claiming it
	// knows something about the seat.
	s := livestate.New()
	// The phase has completed; its last round arrives after it — the
	// straggler [livestate] drops. Named to a seat nothing else has named.
	s.Apply(env("agent_phase_completed",
		map[string]any{"agent_id": "Other", "turn_id": "tn-1", "phase": "plan", "iteration": 0},
		at("2026-06-14T12:05:00Z")))
	change := s.Apply(env("agent_turn_progress",
		map[string]any{"agent_id": "Late", "turn_id": "tn-1", "phase": "plan", "iteration": 0, "round_num": 0},
		streamOnly, at("2026-06-14T12:01:00Z")))

	if len(change.Agents) != 0 {
		t.Errorf("a discarded round moved %v", change.Agents)
	}
	if s.AgentOverlay("Late") != nil {
		t.Error("a discarded round made an entry for its seat")
	}
}

func TestNumbersSurviveTheWireTheyActuallyArriveOn(t *testing.T) {
	t.Parallel()
	// Every payload that crossed a broker was JSON, and JSON has one
	// number type — so an integer field arrives as a float64 rather than
	// as the int a Go caller would have put there. A reader that handled
	// only int would report every token count as zero on exactly the path
	// production uses, and never in a test that built its payload by hand.
	raw := []byte(`{
		"id": "e1", "type": "agent_phase_completed", "timestamp": "2026-06-14T12:00:00Z",
		"category": "system",
		"payload": {"agent_id": "Lead", "turn_id": "tn-1", "phase": "execute",
			"input_tokens": 12, "output_tokens": 3, "total_tokens": 15}
	}`)
	var e livestate.Envelope
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	s := stoppedAt(t, defaultTS)
	s.Apply(&e)

	records := s.SpendRecords()
	if len(records) != 1 || records[0].InputTokens != 12 || records[0].TotalTokens != 15 {
		t.Errorf("records = %+v, want one at 12/15 off the wire", records)
	}
}

func TestAMistypedNumberReadsAsZeroRatherThanPanicking(t *testing.T) {
	t.Parallel()
	// The payload comes off a wire this process does not control. A string
	// where a count belongs is bad data, not a reason to take the
	// projection down.
	s := stoppedAt(t, defaultTS)
	s.Apply(env("agent_phase_completed", map[string]any{
		"agent_id": "Lead", "turn_id": "tn-1", "phase": "execute", "total_tokens": "lots",
	}))
	if got := s.SpendRecords(); len(got) != 1 || got[0].TotalTokens != 0 {
		t.Errorf("records = %+v, want one at 0 tokens", got)
	}
}

func TestAnAlternateFieldNameIsUsedOnlyWhenTheFirstIsEmpty(t *testing.T) {
	t.Parallel()
	// Several payloads name the same thing two ways: a failure event names
	// its kind as `last_error_kind`, and some only as `kind`. The fallback
	// only helps if an EMPTY first value falls through to it.
	s := livestate.New()
	s.Apply(env("llm_unavailable", map[string]any{
		"agent_id": "a-1", "last_error_kind": "", "kind": "auth", "turn_id": "tn-1",
	}, id("u1")))
	if got := overlayOf(t, s, "a-1").LastError; got == nil || got.Kind != "auth" {
		t.Fatalf("last error = %+v, want an empty last_error_kind to fall through to kind", got)
	}

	s2 := livestate.New()
	s2.Apply(env("llm_unavailable", map[string]any{
		"agent_id": "a-1", "last_error_kind": "rate_limit", "kind": "auth", "turn_id": "tn-1",
	}, id("u1")))
	if got := overlayOf(t, s2, "a-1").LastError; got == nil || got.Kind != "rate_limit" {
		t.Errorf("last error = %+v, want the first name to win over its fallback", got)
	}
}

// A SPEND RECORD'S ROLE IS THE STORE'S: read off the payload's `role` alone,
// the one field the store fills its `agent_role` column from, so a record from
// the live window and the same record read back from the store print one name.
// It is a label and nothing is keyed on it.
func TestASpendRecordsRoleIsReadAsTheStoreReadsIt(t *testing.T) {
	t.Parallel()
	s := stoppedAt(t, defaultTS)
	s.Apply(env("agent_phase_completed", map[string]any{
		"agent_id": "a-1", "role": "", "agent_role": "Lead", "turn_id": "tn-1",
	}, id("p1")))
	if got := s.SpendRecords(); len(got) != 1 || got[0].AgentRole != "" || got[0].AgentID != "a-1" {
		t.Errorf("records = %+v, want the seat by its id and no role the store would not read", got)
	}
}

// THE PUSHED FRAME AND THE FEED ROW AGREE ABOUT THE SAME EVENT.
//
// `failed` is derived once, in Apply, and stamped onto the envelope the client
// is handed as well as onto the feed row the snapshot carries. It used to be
// derived only for the feed row: the live `event` push had no such field, so a
// turn that failed while somebody was watching rendered exactly like one that
// succeeded — and then grew its failure mark on the next reload, when the same
// row came back through the snapshot.
func TestAFailureIsStampedOnTheFrameAndOnTheFeedRow(t *testing.T) {
	t.Parallel()
	s := livestate.New()

	e := &livestate.Envelope{
		ID: "e1", Type: "agent_phase_completed", Timestamp: defaultTS,
		Category: "system", Actor: "Lead",
		Payload: map[string]any{"agent_id": "Lead", "phase": "plan", "failed": true},
	}
	s.Apply(e)

	if !e.Failed {
		t.Error("the frame the client is handed carries no failure mark")
	}
	feed := s.RecentEvents(0)
	if len(feed) != 1 || !feed[0].Failed {
		t.Fatalf("the feed row disagrees with the frame: %+v", feed)
	}

	// And an ordinary event is marked on neither, so the mark still means
	// something.
	ok := &livestate.Envelope{
		ID: "e2", Type: "agent_phase_completed", Timestamp: defaultTS,
		Category: "system", Actor: "Lead",
		Payload: map[string]any{"agent_id": "Lead", "phase": "plan"},
	}
	s.Apply(ok)
	if ok.Failed {
		t.Error("an ordinary event is marked failed")
	}
}

// WHO A PARKED QUESTION IS PUT TO IS WORKED OUT AT EVERY READ OF THE RECORD, AND
// STAYS THE PROJECTION'S.
//
// The chart can name another lead while the question waits, and the audience
// shows it to the people it is put to whatever their reach to the seat: a
// reconcile whose only news is the audience pushes the run set, or the person
// asked would go on seeing the body withheld. An empty audience is the same as
// none, so a record read twice does not push twice. The set handed out is a
// copy: a reader editing it must not change who is shown the question next.
//
// Mutation: compare entries without their audience, count an empty audience as
// a change, or hand out the projection's own slice, and this fails.
func TestAReconcileCarriesWhoAParkedQuestionIsPutTo(t *testing.T) {
	t.Parallel()
	s := sandboxState(t)
	parked := func(turnID string, audience []string) livestate.ExecutorRecord {
		rec := executorRecord(turnID, "Coder", livestate.ExecutorAwaiting, fixtureNow.Add(-time.Hour))
		rec.Entry.Question, rec.Entry.Audience = "which branch?", "dana"
		rec.Entry.AudienceHandles = audience
		return rec
	}
	// Two runs, so each side of the comparison meets an empty audience
	// against none: tn-1 is held with none and read with an empty one,
	// tn-2 the other way round.
	if !s.ReconcileExecutors([]livestate.ExecutorRecord{parked("tn-1", nil),
		parked("tn-2", []string{})}, fixtureNow).Executors {
		t.Fatal("the first reading of the runs did not move the set")
	}
	if s.ReconcileExecutors([]livestate.ExecutorRecord{parked("tn-1", []string{}),
		parked("tn-2", nil)}, fixtureNow.Add(time.Second)).Executors {
		t.Error("an empty audience was read as news where the run had none, or " +
			"none where it had an empty one")
	}
	if !s.ReconcileExecutors([]livestate.ExecutorRecord{parked("tn-1", []string{"dana"}),
		parked("tn-2", nil)}, fixtureNow.Add(2*time.Second)).Executors {
		t.Error("a reconcile whose only news is who the question is put to did " +
			"not push the run set")
	}
	runs := s.ActiveExecutors()
	i := slices.IndexFunc(runs, func(e livestate.ExecutorEntry) bool { return e.TurnID == "tn-1" })
	if i < 0 || !slices.Equal(runs[i].AudienceHandles, []string{"dana"}) {
		t.Fatalf("the set holds %+v, want tn-1 put to dana", runs)
	}
	runs[i].AudienceHandles[0] = "mallory"
	again := s.ActiveExecutors()
	if j := slices.IndexFunc(again, func(e livestate.ExecutorEntry) bool {
		return e.TurnID == "tn-1"
	}); again[j].AudienceHandles[0] != "dana" {
		t.Errorf("editing the set handed out changed who the projection puts the "+
			"question to: %v", again[j].AudienceHandles)
	}
	asksAdmins := parked("tn-2", nil)
	asksAdmins.Entry.AudienceAdministrators = true
	if !s.ReconcileExecutors([]livestate.ExecutorRecord{parked("tn-1", []string{"dana"}), asksAdmins},
		fixtureNow.Add(3*time.Second)).Executors {
		t.Error("a question now put to the administrators did not push the run set")
	}
}
