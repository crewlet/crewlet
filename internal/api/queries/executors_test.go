package queries_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

var runBase = time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)

// seedRuns puts records in the fleet store the engine itself uses, over the
// in-process coordination twin — the same implementation, held to the same
// contract suite, rather than a stand-in for it.
func seedRuns(t *testing.T, runs ...sandbox.PendingRun) *sandbox.CoordStore {
	t.Helper()
	store := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet)
	for _, run := range runs {
		// Through the launch, because that is the only way a row comes to
		// exist: it opens launching and is moved from there.
		if _, err := store.BeginLaunch(context.Background(), run, sandbox.Fence{}); err != nil {
			t.Fatalf("BeginLaunch: %v", err)
		}
		if run.Status == "" || run.Status == sandbox.StatusLaunching {
			continue
		}
		if err := store.SetStatus(context.Background(), run.TurnID, run.Status, sandbox.Fence{}); err != nil {
			t.Fatalf("SetStatus %s: %v", run.TurnID, err)
		}
	}
	return store
}

func askRuns(t *testing.T, store queries.PendingRuns) []map[string]any {
	t.Helper()
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Audience: sandboxtest.Audiences{}, Sandbox: store})
	got, err := r.Answer(everyGrant(t), "executors", nil)
	if err != nil {
		t.Fatalf("executors: %v", err)
	}
	payload, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("answer is %T", got)
	}
	list, _ := payload["runs"].([]any)
	out := make([]map[string]any, 0, len(list))
	for _, row := range list {
		m, _ := row.(map[string]any)
		out = append(out, m)
	}
	return out
}

// A run parked on a question can wait days, and the live projection sweeps
// long before that — which made the states most needing a person the ones
// least likely to be on screen.
func TestTheDurableRecordAnswersForEveryActiveState(t *testing.T) {
	store := seedRuns(t,
		sandbox.PendingRun{TurnID: "t1", AgentHandle: "swe", Role: "SWE",
			Status: sandbox.StatusRunning, CreatedAt: runBase},
		sandbox.PendingRun{TurnID: "t2", AgentHandle: "swe", Role: "SWE",
			Status: sandbox.StatusAwaiting, CreatedAt: runBase.Add(time.Minute)},
		// A reseed run — its pause expired, its box was reclaimed, its
		// work is safe on a pushed branch — had no surface anywhere. It
		// looked exactly like work that had finished.
		sandbox.PendingRun{TurnID: "t3", AgentHandle: "swe", Role: "SWE",
			Status: sandbox.StatusReseed, CreatedAt: runBase.Add(2 * time.Minute)},
	)
	if err := store.SetStatus(t.Context(), "t2", sandbox.StatusAwaiting, sandbox.Fence{}); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}
	if err := store.SetStatus(t.Context(), "t3", sandbox.StatusReseed, sandbox.Fence{}); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}

	rows := askRuns(t, store)
	if len(rows) != 3 {
		t.Fatalf("got %d rows, want every active run", len(rows))
	}
	seen := map[string]bool{}
	for _, row := range rows {
		seen[row["status"].(string)] = true
	}
	for _, want := range []string{sandbox.StatusRunning, sandbox.StatusAwaiting, sandbox.StatusReseed} {
		if !seen[want] {
			t.Fatalf("no %q run on the board; saw %v", want, seen)
		}
	}
}

// A settled run is not something anybody can act on, and a board that showed
// them would grow without bound.
func TestASettledRunLeavesTheBoard(t *testing.T) {
	store := seedRuns(t, sandbox.PendingRun{
		TurnID: "t1", AgentHandle: "swe", Status: sandbox.StatusRunning, CreatedAt: runBase,
	})
	decided, ok, err := store.DecideEnding(t.Context(), "t1", sandbox.Decision{
		License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch},
	})
	if err != nil || !ok {
		t.Fatalf("DecideEnding = %v, %v", ok, err)
	}
	if _, _, err := store.Finish(t.Context(), "t1", decided.Ending.ID); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if rows := askRuns(t, store); len(rows) != 0 {
		t.Fatalf("a finished run is still on the board: %v", rows)
	}
}

// It is by far the largest column in the row, and every prompt in it is
// already reachable through the event store.
func TestTheSuspendedConversationIsNotShipped(t *testing.T) {
	store := seedRuns(t, sandbox.PendingRun{
		TurnID: "t1", AgentHandle: "swe", CreatedAt: runBase,
	})
	// The write that carries the conversation is also the one that moves
	// the run to running, so this leaves the row exactly as a suspended
	// turn leaves it.
	suspended, err := store.MarkSuspended(t.Context(), "t1", sandbox.Suspension{Launch: sandboxtest.JobOf(t, store, "t1"),
		State: json.RawMessage(
			`{"messages":[{"content":"a very long system prompt"}]}`)})
	if err != nil || !suspended {
		t.Fatalf("MarkSuspended: suspended=%v err=%v", suspended, err)
	}
	rows := askRuns(t, store)
	for _, key := range []string{"execute_state", "messages", "plan"} {
		if _, present := rows[0][key]; present {
			t.Fatalf("%q reached a board that renders one line per run", key)
		}
	}
}

// The board draws two FACTS, not two ids: whether a box exists at all, and
// whether it is currently held as a snapshot somebody is paying for.
func TestTheBoardIsToldWhetherABoxExistsAndWhetherItIsHeld(t *testing.T) {
	store := seedRuns(t, sandbox.PendingRun{
		TurnID: "t1", AgentHandle: "swe", Status: sandbox.StatusRunning, CreatedAt: runBase,
	})
	rows := askRuns(t, store)
	if rows[0]["box_exists"] != false {
		t.Fatalf("box_exists = %v before a box was attached", rows[0]["box_exists"])
	}
	if rows[0]["paused_at"] != "" {
		t.Fatalf("paused_at = %v with no snapshot held", rows[0]["paused_at"])
	}
	if _, leaked := rows[0]["sandbox_id"]; leaked {
		t.Fatal("the board was given a provider id instead of the fact it draws")
	}

	if err := store.AttachSandbox(t.Context(), "t1", sandbox.BoxRef{
		SandboxID: "box-1", PauseTTLSec: 1800,
	}, sandbox.Fence{}); err != nil {
		t.Fatalf("AttachSandbox: %v", err)
	}
	if err := store.MarkBoxPaused(t.Context(), "t1", sandboxtest.JobOf(t, store, "t1"), runBase); err != nil {
		t.Fatalf("MarkBoxPaused: %v", err)
	}
	rows = askRuns(t, store)
	if rows[0]["box_exists"] != true {
		t.Fatal("box_exists is false with a box attached")
	}
	if rows[0]["paused_at"] == "" {
		t.Fatal("a held snapshot is invisible, so nobody can see what is being paid for")
	}
	if rows[0]["pause_ttl_seconds"] != 1800.0 {
		t.Fatalf("pause_ttl_seconds = %v", rows[0]["pause_ttl_seconds"])
	}
}

// The pause instant is a second, warn-only write after the box is already
// paused, so a run parked on a question can hold a snapshot nothing dated.
// Drawing the raw stamp put that box on the board as a LIVE one — the single
// reading that says nobody is being billed for it — while the reaper was
// counting the same box as held.
func TestAParkedBoxWithNoPauseStampStillReadsAsHeld(t *testing.T) {
	store := seedRuns(t, sandbox.PendingRun{
		TurnID: "t1", AgentHandle: "swe", Status: sandbox.StatusRunning, CreatedAt: runBase,
	})
	if err := store.AttachSandbox(t.Context(), "t1", sandbox.BoxRef{
		SandboxID: "box-1", PauseTTLSec: 1800,
	}, sandbox.Fence{}); err != nil {
		t.Fatalf("AttachSandbox: %v", err)
	}
	// The park lands; the stamp that would have dated it does not.
	sandboxtest.Ask(t, store, "t1", sandboxtest.Question("which branch?", sandbox.AskToRequester))
	if err := store.MarkAwaiting(t.Context(), "t1", sandbox.Clarification{
		AskedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("MarkAwaiting: %v", err)
	}

	rows := askRuns(t, store)
	if rows[0]["box_exists"] != true {
		t.Fatal("box_exists is false with a box attached")
	}
	if rows[0]["paused_at"] == "" {
		t.Fatal("a box held for an open-ended human wait reads as a live one, so the board " +
			"shows nothing being paid for")
	}
}

// A RUN WHOSE ENDING IS DECIDED SAYS SO, AND ITS BOX IS NOT ITS ANY MORE. Its
// record stays until the ending is finished — on a node that records every
// turn's end, until the turn's captures settle and the executor log takes the
// end, which can be minutes — and the row read as the run it was: a finished
// turn as one still resuming, beside a paused, billed box the ending had
// already reclaimed.
//
// Mutation: drop `ending` from runRow, or draw the box off the sandbox id alone,
// and a check below goes red.
func TestARunWhoseEndingIsDecidedSaysSoAndItsBoxIsNotItsAnyMore(t *testing.T) {
	store := seedRuns(t, sandbox.PendingRun{
		TurnID: "t1", AgentHandle: "swe", Status: sandbox.StatusRunning, CreatedAt: runBase,
	})
	if err := store.AttachSandbox(t.Context(), "t1", sandbox.BoxRef{
		SandboxID: "box-1", PauseTTLSec: 1800,
	}, sandbox.Fence{}); err != nil {
		t.Fatalf("AttachSandbox: %v", err)
	}
	if err := store.MarkBoxPaused(t.Context(), "t1", sandboxtest.JobOf(t, store, "t1"), runBase); err != nil {
		t.Fatalf("MarkBoxPaused: %v", err)
	}
	rows := askRuns(t, store)
	if rows[0]["ending"] != nil || rows[0]["box_exists"] != true || rows[0]["paused_at"] == "" {
		t.Fatalf("a live run's row = ending %v, box %v, paused %v; want no ending, its held box up",
			rows[0]["ending"], rows[0]["box_exists"], rows[0]["paused_at"])
	}
	if _, ok, err := store.DecideEnding(t.Context(), "t1", sandbox.Decision{
		License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch},
		Reclaim: true, Stop: &sandbox.RunStop{By: "jane"},
	}); err != nil || !ok {
		t.Fatalf("DecideEnding = %v, %v", ok, err)
	}
	rows = askRuns(t, store)
	ending, _ := rows[0]["ending"].(map[string]any)
	if ending == nil || ending["at"] == "" || ending["reason"] != "" || ending["stopped_by"] != "jane" {
		t.Fatalf("the ended run's row says ending %v, want when it was decided and who stopped it",
			rows[0]["ending"])
	}
	if rows[0]["box_exists"] != false || rows[0]["paused_at"] != "" {
		t.Fatalf("the ended run's box reads exists %v, held since %v; want it the ending's to reclaim",
			rows[0]["box_exists"], rows[0]["paused_at"])
	}
}

// A PARKED RUN WHOSE ENDING IS DECIDED IS PUT TO NOBODY: it is over, whatever
// status it was ended in, and takes no answer, so a person's "what is waiting
// on me" — the board's audience filter, and the home screen's decisions through
// it — no longer lists it, while the unfiltered board still shows it ending.
//
// Mutation: drop the ending from putTo, and the ended question is still put to
// ana.
func TestAParkedRunWhoseEndingIsDecidedIsPutToNobody(t *testing.T) {
	t.Parallel()
	store := seedRuns(t, sandbox.PendingRun{TurnID: "t1", AgentHandle: "swe", CreatedAt: runBase})
	sandboxtest.Ask(t, store, "t1", sandboxtest.Question("which branch?", "ana"))
	if err := store.MarkAwaiting(t.Context(), "t1", sandbox.Clarification{
		AskedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("MarkAwaiting: %v", err)
	}
	cfg, err := config.ParseCompany([]byte(viewerCompany))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Audience: sandboxtest.Audiences{}, Sandbox: store, Company: companySource(t, cfg),
		Holders: loginDirectory{}, Chart: flatChart{}})
	ask := func(params map[string]any) []any {
		t.Helper()
		got, err := r.Answer(everyGrant(t), "executors", params)
		if err != nil {
			t.Fatalf("executors %v: %v", params, err)
		}
		return got.(map[string]any)["runs"].([]any)
	}
	if mine := ask(map[string]any{"audience": "ana"}); len(mine) != 1 {
		t.Fatalf("the premise: audience=ana answered %d runs, want the one put to her", len(mine))
	}
	if _, ok, err := store.DecideEnding(t.Context(), "t1", sandbox.Decision{
		License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch},
		Reason:  types.ExecutorFailureSeatRemoved, Reclaim: true,
	}); err != nil || !ok {
		t.Fatalf("DecideEnding = %v, %v", ok, err)
	}
	if mine := ask(map[string]any{"audience": "ana"}); len(mine) != 0 {
		t.Fatalf("audience=ana answered %v, want nothing: the run's ending is decided", mine)
	}
	all := ask(nil)
	if len(all) != 1 || all[0].(map[string]any)["ending"] == nil {
		t.Fatalf("the unfiltered board answered %v, want the run, saying it is ending", all)
	}
}

// Telling somebody to "reply in the thread" when the run was started by a
// schedule's fire or a task assignment sends them to a thread that does not
// exist: an assignment stores no conversation at all, and a fire stores
// its schedule's, which nobody writes into — every later fire of the schedule
// carries it, and none is ever offered to the run as a reply.
//
// Mutation: read the column off a non-empty conversation key, or answer
// [notify.Derived] true for a schedule's, and a row goes red.
func TestARunNoChatCanAnswerSaysSo(t *testing.T) {
	store := seedRuns(t,
		sandbox.PendingRun{TurnID: "chat", AgentHandle: "swe", Status: sandbox.StatusAwaiting,
			PartitionKey: "chat:D1:1699.1", ConversationKey: "chat:D1",
			CreatedAt: runBase},
		// THE PER-EVENT FALLBACK NAMESPACE, which this engine mints at
		// READ time for the broker's partition function and writes onto
		// no row — so this row shape is a peer's or a later writer's, and
		// the column has to refuse it either way: no inbound message can
		// reproduce a key derived from an event id.
		sandbox.PendingRun{TurnID: "eventkey", AgentHandle: "swe", Status: sandbox.StatusAwaiting,
			PartitionKey: "event:018f-…", ConversationKey: "event:018f-…",
			CreatedAt: runBase.Add(time.Minute)},
		// WHAT A TASK ASSIGNMENT LEAVES: nothing at all.
		// Its trigger names neither key, so neither is stamped and neither
		// is stored.
		sandbox.PendingRun{TurnID: "none", AgentHandle: "swe", Status: sandbox.StatusAwaiting,
			CreatedAt: runBase.Add(2 * time.Minute)},
		// WHAT A SCHEDULE'S FIRE LEAVES: the schedule's conversation, as
		// both keys — a row keyed by a conversation nobody writes into,
		// which no chat reply can answer.
		sandbox.PendingRun{TurnID: "fire", AgentHandle: "swe", Status: sandbox.StatusAwaiting,
			PartitionKey:    notify.ScheduleConversation(types.ScheduleScopeRole, "a-1", "health-check"),
			ConversationKey: notify.ScheduleConversation(types.ScheduleScopeRole, "a-1", "health-check"),
			CreatedAt:       runBase.Add(4 * time.Minute)},
		// A ROW NAMING ONLY A PARTITION is answered off its conversation,
		// which it does not have — and the coordinator matches a reply on
		// the conversation alone, so no reply could resume it.
		sandbox.PendingRun{TurnID: "partitiononly", AgentHandle: "swe", Status: sandbox.StatusAwaiting,
			PartitionKey: "chat:D1:1699.9", CreatedAt: runBase.Add(3 * time.Minute)},
	)
	for _, id := range []string{"chat", "eventkey", "none", "partitiononly", "fire"} {
		if err := store.SetStatus(t.Context(), id, sandbox.StatusAwaiting, sandbox.Fence{}); err != nil {
			t.Fatalf("SetStatus: %v", err)
		}
	}
	want := map[string]bool{"chat": true, "eventkey": false, "none": false, "partitiononly": false, "fire": false}
	rows := askRuns(t, store)
	if len(rows) != len(want) {
		t.Fatalf("the board answered %d runs, want %d", len(rows), len(want))
	}
	for _, row := range rows {
		id := row["turn_id"].(string)
		if row["answerable_in_chat"] != want[id] {
			t.Fatalf("%s: answerable_in_chat = %v, want %v", id, row["answerable_in_chat"], want[id])
		}
	}
}

// With no run record to read there is nothing this question could describe,
// so it is unregistered: unknown is the honest answer, not an empty board.
func TestARegistryWithNoRunRecordDoesNotAnswerTheQuestion(t *testing.T) {
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil)})
	if _, err := r.Answer(everyGrant(t), "executors", nil); err == nil {
		t.Fatal("a registry with no run record answered the question")
	}
}

// unreachableRuns is a run record whose store could not be reached.
type unreachableRuns struct{}

func (unreachableRuns) ListActive(context.Context) ([]sandbox.PendingRun, error) {
	return nil, fmt.Errorf("sandbox: list runs: %w", coord.ErrUnavailable)
}

func (unreachableRuns) BridgeLog(context.Context, sandbox.PendingRun) (sandbox.BridgeLog, error) {
	return sandbox.BridgeLog{}, fmt.Errorf("sandbox: read the log: %w", coord.ErrUnavailable)
}

func (unreachableRuns) Get(context.Context, string) (sandbox.PendingRun, bool, error) {
	return sandbox.PendingRun{}, false, fmt.Errorf("sandbox: read run: %w", coord.ErrUnavailable)
}

// The run board reads the fleet's coordination store, so a blip there is "ask
// again in a moment" like any other, not a failure. It reached the client as
// `query_failed` and a 500, where the reference promised a 503.
func TestAnUnreachableRunRecordIsUnavailableRatherThanFailed(t *testing.T) {
	t.Parallel()
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Audience: sandboxtest.Audiences{}, Sandbox: unreachableRuns{}})
	if _, err := r.Answer(everyGrant(t), "executors", nil); !errors.Is(err, queries.ErrUnavailable) {
		t.Fatalf("an unreachable run record answered %v, want ErrUnavailable", err)
	}
}

// WHERE A RUN IS RUNNING IS AN OPERATOR QUESTION once providers.sandbox serves
// two cells: one company runs some seats as a process tree on their node's
// host and others in a container there, and this board is the only surface
// that says which isolation a job has.
func TestTheBoardSaysWhereEachRunIs(t *testing.T) {
	store := seedRuns(t,
		sandbox.PendingRun{TurnID: "t1", AgentHandle: "swe", Role: "SWE",
			Placement: "container", Status: sandbox.StatusRunning, CreatedAt: runBase},
		sandbox.PendingRun{TurnID: "t2", AgentHandle: "swe", Role: "SWE",
			Placement: "direct", Status: sandbox.StatusRunning, CreatedAt: runBase},
	)
	where := make(map[string]any)
	for _, row := range askRuns(t, store) {
		where[row["turn_id"].(string)] = row["placement"]
	}
	for turn, want := range map[string]string{"t1": "container", "t2": "direct"} {
		if got := where[turn]; got != want {
			t.Errorf("run %s reports placement %v, want %q", turn, got, want)
		}
	}
}

// THE BOARD NAMES THE MEMBER EACH RUN WAS LAUNCHED ON, and its model, to an
// admin: a launch-time fallback runs a job on an entry other than the chain's
// head, and which entry's plan a long run is spending is what the person who
// configures the entries asks. Who else may read the entry is
// [TestAnExecutorRowsBodyIsItsSeatsTrail]'s.
//
// Mutation: drop either key from the row and this goes red.
func TestTheBoardNamesTheMemberEachRunWasLaunchedOn(t *testing.T) {
	store := seedRuns(t, sandbox.PendingRun{TurnID: "t1", AgentHandle: "swe", Role: "SWE",
		Status: sandbox.StatusRunning, CreatedAt: runBase,
		Launch: sandbox.LaunchRecord{ProviderKey: "spare", Model: "claude-haiku"}})
	rows := askRuns(t, store)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want one", len(rows))
	}
	if rows[0]["provider_key"] != "spare" || rows[0]["model"] != "claude-haiku" {
		t.Errorf("row names %v/%v, want the member the run was launched on",
			rows[0]["provider_key"], rows[0]["model"])
	}
}

// THE BOARD NAMES THE JOB EACH RUN HOLDS, which is what its live output is
// asked by (`executor_tail{turn_id, launch_id}`). A turn can launch more than
// one job, so the run's page could not poll a running run's output without it.
//
// Mutation: drop `launch_id` from the row, and the run page has nothing to ask.
func TestTheBoardNamesTheJobEachRunHolds(t *testing.T) {
	store := seedRuns(t, sandbox.PendingRun{TurnID: "t1", AgentHandle: "swe", Role: "SWE",
		Status: sandbox.StatusRunning, CreatedAt: runBase})
	held, ok, err := store.Get(t.Context(), "t1")
	if err != nil || !ok {
		t.Fatalf("the seeded run: ok=%v err=%v", ok, err)
	}
	rows := askRuns(t, store)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want one", len(rows))
	}
	if got := rows[0]["launch_id"]; held.LaunchID == "" || got != held.LaunchID {
		t.Errorf("launch_id = %v, want the job the row holds (%q)", got, held.LaunchID)
	}
}

// THE THREE FACTS A PARKED RUN HAS AND THE BOARD COULD NOT SHOW: who is
// waiting on it, what it called through the bridge — what its record kept of
// each call, and by tool what it dropped from a long log's middle — and the
// identifiers that find it in somebody else's system.
//
// `reply` is persisted precisely because the resumed turn does not see its
// trigger; `bridge_calls` is the ONLY copy of a bridged run's tool log, since
// those calls are made by a process outside the engine minutes apart and
// possibly across a restart. Without them the run page's Calls tab had nothing
// to render and "is anybody waiting on this" had no answer.
func TestAParkedRunSaysWhoIsWaitingAndWhatItCalled(t *testing.T) {
	t.Parallel()
	called := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	store := seedRuns(t, sandbox.PendingRun{
		TurnID: "t-1", Role: "Dev", Status: sandbox.StatusAwaiting,
		Reply:     "chat:C1",
		SessionID: "sess-9", CommandID: "cmd-3",
		DelegationChain: []string{"agent-pm", "agent-swe"},
	})
	// THE LOG BESIDE THE ROW, through the appends a box's calls make: the
	// first call, a commit of a megabyte the log keeps part of, then reads
	// past the bound, so four are cut from the middle.
	seeded, _, err := store.Get(context.Background(), "t-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	launch := seeded.LaunchID
	commit := `{"content":"` + strings.Repeat("a", 1<<20) + `"}`
	for i := range sandbox.MaxBridgeCalls + 4 {
		call := sandbox.BridgeCall{Name: "read_file", Args: `{"id":"ENG-1"}`, Digest: "d2", At: called}
		switch i {
		case 0:
			call = sandbox.BridgeCall{Name: "get_work_item", Args: `{"id":"ENG-1"}`, At: called}
		case 1:
			call = sandbox.BridgeCall{Name: "code_commit_files", Args: commit,
				Output: strings.Repeat("o", 70<<10), Digest: "d1", At: called}
		}
		if _, err := store.AppendBridgeCall(context.Background(), "t-1", sandbox.BridgeAppend{Launch: launch,
			Call: call}); err != nil {
			t.Fatalf("AppendBridgeCall: %v", err)
		}
	}
	row := askRuns(t, store)[0]
	switch {
	case row["reply"] != "chat:C1":
		t.Errorf("reply = %v, want who is waiting", row["reply"])
	case row["session_id"] != "sess-9":
		t.Errorf("session_id = %v", row["session_id"])
	case row["command_id"] != "cmd-3":
		t.Errorf("command_id = %v", row["command_id"])
	case row["bridge_calls_elided"] != 4:
		t.Errorf("bridge_calls_elided = %v — a log that silently skips is a "+
			"log that lies about what the run did", row["bridge_calls_elided"])
	}
	calls, ok := row["bridge_calls"].([]sandbox.BridgeCall)
	if !ok || len(calls) != sandbox.MaxBridgeCalls || calls[0].Name != "get_work_item" {
		t.Fatalf("bridge_calls = %#v, want the run's own tool log", row["bridge_calls"])
	}
	// WHAT THE RECORD KEPT OF A CALL, on the wire: the sizes a reader decides
	// "partly kept" by, and the call's identity.
	wire, err := json.Marshal(calls[1])
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{fmt.Sprintf(`"args_bytes":%d`, len(commit)), `"output_bytes":71680`,
		`"digest":"d1"`} {
		if !strings.Contains(string(wire), key) {
			t.Errorf("the partly kept call is served as %s, want %s in it", wire, key)
		}
	}
	dropped, ok := row["bridge_elided_calls"].([]sandbox.ElidedCall)
	if !ok || len(dropped) != 1 || dropped[0].Name != "read_file" || dropped[0].Calls != 4 {
		t.Errorf("bridge_elided_calls = %#v, want the dropped calls by tool", row["bridge_elided_calls"])
	}
	chain, ok := row["delegation_chain"].([]string)
	if !ok || !slices.Equal(chain, []string{"agent-pm", "agent-swe"}) {
		t.Fatalf("delegation_chain = %#v", row["delegation_chain"])
	}
}

// ONE PERSON'S PARKED QUESTIONS, out of the whole board: `audience=` narrows
// to the runs whose question is put to that person, and every row says whom it
// is put to and whether that is a fallback. A run whose question is for nobody
// is nobody's.
func TestExecutorsNarrowsToOnePersonsAudience(t *testing.T) {
	t.Parallel()
	store := seedRuns(t,
		sandbox.PendingRun{TurnID: "to-ana", AgentHandle: "swe", CreatedAt: runBase},
		sandbox.PendingRun{TurnID: "to-cy", AgentHandle: "swe", CreatedAt: runBase.Add(time.Minute)},
		sandbox.PendingRun{TurnID: "to-nobody", AgentHandle: "swe", CreatedAt: runBase.Add(2 * time.Minute)},
	)
	for turnID, named := range map[string]string{
		"to-ana": "bo,ana", "to-cy": "cy,fallback", "to-nobody": "fallback",
	} {
		sandboxtest.Ask(t, store, turnID, sandboxtest.Question("which branch?", named))
		if err := store.MarkAwaiting(t.Context(), turnID, sandbox.Clarification{AskedAt: time.Now().UTC()}); err != nil {
			t.Fatalf("MarkAwaiting %s: %v", turnID, err)
		}
	}
	cfg, err := config.ParseCompany([]byte(viewerCompany))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Audience: sandboxtest.Audiences{}, Sandbox: store, Company: companySource(t, cfg),
		Holders: loginDirectory{}, Chart: flatChart{}})
	ask := func(params map[string]any) map[string]map[string]any {
		t.Helper()
		got, err := r.Answer(everyGrant(t), "executors", params)
		if err != nil {
			t.Fatalf("executors %v: %v", params, err)
		}
		out := map[string]map[string]any{}
		for _, row := range got.(map[string]any)["runs"].([]any) {
			m := row.(map[string]any)
			out[m["turn_id"].(string)] = m
		}
		return out
	}

	mine := ask(map[string]any{"audience": "ana"})
	if len(mine) != 1 || mine["to-ana"] == nil {
		t.Fatalf("audience=ana answered %v, want only the run put to ana", keysOf(mine))
	}
	if got := mine["to-ana"]["audience_handles"]; !slices.Equal(got.([]string), []string{"bo", "ana"}) {
		t.Errorf("audience_handles = %v, want [bo ana]", got)
	}

	// A PERSON'S LOGIN NAMES THE SEAT THE DIRECTORY BINDS THEM TO, never a
	// seat called that: `ana.diaz` holds `ana`, so her runs are the ones put
	// to ana — and a login that holds no seat is put nothing.
	if byLogin := ask(map[string]any{"audience": "ana.diaz"}); len(byLogin) != 1 ||
		byLogin["to-ana"] == nil {
		t.Errorf("audience=ana.diaz answered %v, want the run put to her seat", keysOf(byLogin))
	}
	if unseated := ask(map[string]any{"audience": "bo.smith"}); len(unseated) != 0 {
		t.Errorf("audience=bo.smith, who holds no seat, answered %v", keysOf(unseated))
	}

	all := ask(nil)
	if len(all) != 3 {
		t.Fatalf("the unfiltered board answered %v, want all three", keysOf(all))
	}
	if all["to-cy"]["audience_fallback"] != true || all["to-ana"]["audience_fallback"] != false {
		t.Errorf("audience_fallback is not carried: cy=%v ana=%v",
			all["to-cy"]["audience_fallback"], all["to-ana"]["audience_fallback"])
	}
	if got, ok := all["to-nobody"]["audience_handles"].([]string); !ok || len(got) != 0 {
		t.Errorf("an unresolved run's audience_handles = %#v, want an empty list", all["to-nobody"]["audience_handles"])
	}

	// AND A QUESTION THAT HAS ITS ANSWER IS NOT WAITING ON ANYBODY: the run
	// keeps the audience it asked, but listing it under "waiting on me" would
	// put a question ana already answered back in front of her.
	run, _, err := store.Get(t.Context(), "to-ana")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	// THE SEAL IS OPAQUE HERE: the board reads a run's status and never its
	// answer, so any sealed bytes stand for the one a coordinator records.
	if _, won, err := store.RecordAnswer(t.Context(), "to-ana", run.LaunchID, sandbox.RecordedAnswer{
		Sealed: []byte("an answer ana gave, sealed"), Via: types.AnswerViaChat, EventIDs: []string{"reply-1"},
	}, sandbox.Fence{Owner: run.Owner, Epoch: run.OwnerEpoch}); err != nil || !won {
		t.Fatalf("RecordAnswer = %v, %v", won, err)
	}
	if mine := ask(map[string]any{"audience": "ana"}); len(mine) != 0 {
		t.Fatalf("audience=ana answered %v after she answered, want nothing waiting on her", keysOf(mine))
	}
	if all := ask(nil); all["to-ana"]["status"] != sandbox.StatusAnswered {
		t.Fatalf("the board shows to-ana as %v, want %q", all["to-ana"]["status"], sandbox.StatusAnswered)
	}
}

// A QUESTION FOR THE ADMINISTRATORS SAYS SO AND NAMES NONE OF THEM. An
// administrator finds it as their own, and somebody who may read a colleague
// finds it as that colleague's; a reader who leads nobody is answered the same
// about every colleague, so asking about one after another tells them nothing. A
// node that can't say yet whom a question is for fails the list, never empties it.
//
// Mutations, each red: answer a colleague's question without asking whether the
// reader may read them; read an unknown audience as nobody's.
func TestAQuestionForTheAdministratorsNamesNobody(t *testing.T) {
	t.Parallel()
	run := parkedRun()
	run.Audience = sandboxtest.ToAdministrators
	ask := func(ctx context.Context, audiences sandboxtest.Audiences, audience string) ([]any, error) {
		r := queries.NewRegistry()
		queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Audience: audiences,
			Sandbox: fixedRuns{run}, Chart: leadsChart{lead: "ana", report: "root"}})
		var params map[string]any
		if audience != "" {
			params = map[string]any{"audience": audience}
		}
		got, err := r.Answer(ctx, "executors", params)
		if err != nil {
			return nil, err
		}
		return got.(map[string]any)["runs"].([]any), nil
	}
	known := sandboxtest.Audiences{Administrators: []string{"root"}}
	for _, c := range []struct {
		name     string
		ctx      context.Context
		audience string
		want     int
	}{
		{"an administrator, of themselves", asSeat(t, "root", iam.GrantAdmin), "root", 1},
		{"who leads an administrator, of them", asSeat(t, "ana", iam.GrantWorklet), "root", 1},
		{"who leads nobody, of an administrator", asSeat(t, "pat", iam.GrantWorklet), "root", 0},
		{"who leads nobody, of somebody else", asSeat(t, "pat", iam.GrantWorklet), "sam", 0},
		{"who leads nobody, of themselves", asSeat(t, "pat", iam.GrantWorklet), "pat", 0},
	} {
		rows, err := ask(c.ctx, known, c.audience)
		if err != nil || len(rows) != c.want {
			t.Errorf("%s: %d runs, %v, want %d", c.name, len(rows), err, c.want)
		}
	}
	rows, err := ask(asSeat(t, "root", iam.GrantAdmin), known, "")
	if err != nil || len(rows) != 1 {
		t.Fatalf("the board = %d runs, %v, want one", len(rows), err)
	}
	row := rows[0].(map[string]any)
	if handles, _ := row["audience_handles"].([]string); row["audience_administrators"] != true || len(handles) != 0 {
		t.Errorf("the row says administrators %v and handles %v, want the flag and no name",
			row["audience_administrators"], row["audience_handles"])
	}
	unread := sandboxtest.Audiences{Unreadable: errors.New("no chart yet")}
	if rows, err := ask(asSeat(t, "root", iam.GrantAdmin), unread, "root"); !errors.Is(err, queries.ErrUnavailable) {
		t.Errorf("with the audience unknown: %d runs, %v, want the list refused as unavailable", len(rows), err)
	}
}

func keysOf(m map[string]map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// A RUN SAYS WHICH ITEM IT IS ON. The row has carried the item the launching
// turn was charged to since runs named one; the answer dropped it, so a parked
// run's question reached a person with no task beside it.
func TestARunNamesTheItemItIsOn(t *testing.T) {
	store := seedRuns(t, sandbox.PendingRun{
		TurnID: "t1", AgentHandle: "swe", Status: sandbox.StatusRunning, CreatedAt: runBase,
		WorkItem: &types.WorkItem{Backend: "native", ID: "task-1", Key: "ENG-415", Project: "ENG"},
	})
	rows := askRuns(t, store)
	if len(rows) != 1 {
		t.Fatalf("the board holds %d runs, want 1", len(rows))
	}
	item, _ := rows[0]["work_item"].(*types.WorkItem)
	if item == nil || item.Key != "ENG-415" {
		t.Errorf("the run's work_item is %#v, want ENG-415", rows[0]["work_item"])
	}
}

// parkedRun is an executor of the agent seat `swe` parked on a question put
// to ana, carrying every body field, a work item, and the entry its job was
// launched on.
func parkedRun() sandbox.PendingRun {
	return sandbox.PendingRun{
		TurnID: "t-1", AgentHandle: "swe", Role: "SWE", Status: sandbox.StatusAwaiting,
		TaskDescription: "port the importer", Question: "which branch?",
		QuestionContext: "Both `main` and `next` build.",
		Decision: &decision.Decision{Question: "which branch?", Role: decision.RoleApprover,
			Options: []decision.Option{{ID: "main", Label: "main"}, {ID: "next", Label: "next"}}},
		Reply:     "chat:C1",
		Audience:  "ana",
		WorkItem:  &types.WorkItem{Backend: "native", ID: "task-1", Key: "ENG-1"},
		Launch:    sandbox.LaunchRecord{ProviderKey: "plan-zulu", Model: "opus"},
		CreatedAt: runBase,
	}
}

// boardAs is the one row of the board over [parkedRun], as the caller in ctx
// reads it against chart.
func boardAs(ctx context.Context, t *testing.T, chart authz.Chart) map[string]any {
	t.Helper()
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Audience: sandboxtest.Audiences{}, Sandbox: fixedRuns{parkedRun()}, Chart: chart})
	got, err := r.Answer(ctx, "executors", nil)
	if err != nil {
		t.Fatalf("executors: %v", err)
	}
	rows := got.(map[string]any)["runs"].([]any)
	if len(rows) != 1 {
		t.Fatalf("the board holds %d runs, want one", len(rows))
	}
	return rows[0].(map[string]any)
}

// unreadableLog is a store whose runs read and whose logs do not.
type unreadableLog struct{ fixedRuns }

func (unreadableLog) BridgeLog(context.Context, sandbox.PendingRun) (sandbox.BridgeLog, error) {
	return sandbox.BridgeLog{}, fmt.Errorf("sandbox: read the log: %w", coord.ErrUnavailable)
}

// A RUN'S LOG IS READ ONLY FOR A READER SHOWN ITS CALLS, AND NEVER GUESSED.
// The log is kept beside the row and holds up to two hundred calls with their
// arguments and output, so a board answered to a reader the run's body is
// withheld from reads none of them — it costs that reader nothing and cannot
// fail on it. A reader shown the calls whose log cannot be read is answered
// the store's failure, never a run that called nothing, which is what the
// delivery check reads as a turn that did not act.
//
// Mutation: read the log for every reader, and the stranger's board fails;
// answer an unreadable log as empty, and the admin's board answers.
func TestARunsLogIsReadOnlyForAReaderShownItsCalls(t *testing.T) {
	t.Parallel()
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Audience: sandboxtest.Audiences{}, Sandbox: unreadableLog{fixedRuns{parkedRun()}}, Chart: flatChart{}})
	got, err := r.Answer(asSeat(t, "pat"), "executors", nil)
	if err != nil {
		t.Fatalf("a reader shown no calls was failed on the log it is never shown: %v", err)
	}
	if rows := got.(map[string]any)["runs"].([]any); len(rows) != 1 {
		t.Fatalf("the board holds %d runs, want one", len(rows))
	}
	if _, err := r.Answer(asGrants(t, "", iam.GrantAdmin), "executors", nil); !errors.Is(err, coord.ErrUnavailable) {
		t.Errorf("a reader shown the calls of a run whose log cannot be read was answered %v, "+
			"want the store's failure rather than a run that called nothing", err)
	}
}

// A RUN'S STATUS IS EVERYBODY'S AND ITS BODY IS ITS SEAT'S TRAIL (ADR-0033).
//
// Every reader sees the run (seat, state, where, model); only an admin and the
// seat's lead see what it was asked, who waits on it and what its agent
// called. The work item goes to whoever holds the tracker, and the
// `providers.llm` entry is an admin's alone. A withheld body is said
// (`body_withheld`) rather than left to read as a run asked nothing.
//
// Mutation: show the body to every reader ([Sources.runReach] answering Body
// true) and the stranger's row goes red; drop the tracker rule and the lead's
// does; classify the entry as status and every row but the admin's does.
func TestAnExecutorRowsBodyIsItsSeatsTrail(t *testing.T) {
	t.Parallel()
	body := []string{"task_description", "question", "question_context", "decision",
		"reply", "bridge_calls", "bridge_elided_calls"}
	for _, c := range []struct {
		name     string
		ctx      context.Context
		chart    authz.Chart
		body     bool
		workItem bool
		entry    bool
	}{
		{"an admin", asGrants(t, "", iam.GrantAdmin), flatChart{}, true, true, true},
		{"the seat's lead, holding no permission", asSeat(t, "lead"),
			leadsChart{lead: "lead", report: "swe"}, true, false, false},
		{"a stranger holding every app", asSeat(t, "pat", iam.Apps...), flatChart{},
			false, true, false},
		{"a stranger holding nothing", asSeat(t, "pat"), flatChart{}, false, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			row := boardAs(c.ctx, t, c.chart)
			if row["turn_id"] != "t-1" || row["agent_handle"] != "swe" ||
				row["status"] != sandbox.StatusAwaiting || row["model"] != "opus" {
				t.Errorf("the run's status is not everybody's: %v", row)
			}
			if entry, shown := row["provider_key"]; shown != c.entry ||
				(shown && entry != "plan-zulu") {
				t.Errorf("provider_key is %v (shown %v), want shown %v", entry, shown, c.entry)
			}
			for _, key := range body {
				if _, shown := row[key]; shown != c.body {
					t.Errorf("%s is shown: %v, want %v", key, shown, c.body)
				}
			}
			if row["body_withheld"] != !c.body {
				t.Errorf("body_withheld = %v, want %v", row["body_withheld"], !c.body)
			}
			if _, shown := row["work_item"]; shown != c.workItem {
				t.Errorf("work_item is shown: %v, want %v", shown, c.workItem)
			}
		})
	}
}

// A PARKED QUESTION REACHES THE PEOPLE IT IS PUT TO, whatever their reach to
// the seat that asked it: they cannot answer what they were not shown. The rest
// of the run's body stays its seat's trail, so ana — who does not lead `swe` —
// reads the question and not the task behind it, and somebody the question is
// not put to reads neither.
//
// Mutation: drop the audience arm of the question's class, and ana is shown no
// question at all.
func TestAParkedQuestionReachesItsAudience(t *testing.T) {
	t.Parallel()
	asked := boardAs(asSeat(t, "ana"), t, flatChart{})
	if asked["question"] != "which branch?" || asked["question_context"] == nil ||
		asked["decision"] == nil {
		t.Errorf("the person the question is put to was shown %v, %v, %v; want the "+
			"question with its context and its options", asked["question"],
			asked["question_context"], asked["decision"])
	}
	for _, key := range []string{"task_description", "reply", "bridge_calls", "bridge_elided_calls"} {
		if _, shown := asked[key]; shown {
			t.Errorf("the person asked was shown the run's %s, which is its seat's trail", key)
		}
	}
	if asked["body_withheld"] != true {
		t.Errorf("body_withheld = %v, want true: the task is still withheld", asked["body_withheld"])
	}
	stranger := boardAs(asSeat(t, "bo"), t, flatChart{})
	for _, key := range []string{"question", "question_context", "decision"} {
		if _, shown := stranger[key]; shown {
			t.Errorf("somebody the question is not put to was shown its %s", key)
		}
	}
}

// A RUN'S ASK HAS ONE SHAPE ON EVERY READER. The question and its context are
// always on the row, the context empty where the run gave none, and the choice
// it offers is there only where it offers one, never as a null: a client read
// the context's absence as a question of another kind and split a new open
// question on its first sentence (ADR-0068).
//
// Mutation: send `decision: null` on an open question, or leave the context
// out where it is empty, and this fails.
func TestARunsAskHasOneShapeOnTheBoard(t *testing.T) {
	t.Parallel()
	open := parkedRun()
	open.QuestionContext, open.Decision = "", nil
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Audience: sandboxtest.Audiences{}, Sandbox: fixedRuns{open}, Chart: flatChart{}})
	got, err := r.Answer(asGrants(t, "", iam.GrantAdmin), "executors", nil)
	if err != nil {
		t.Fatalf("executors: %v", err)
	}
	raw, err := json.Marshal(got.(map[string]any)["runs"].([]any)[0])
	if err != nil {
		t.Fatal(err)
	}
	var row map[string]json.RawMessage
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatal(err)
	}
	if string(row["question_context"]) != `""` {
		t.Errorf("question_context is %s on an open question, want an empty string", row["question_context"])
	}
	for _, key := range []string{"decision", "questions"} {
		if d, present := row[key]; present {
			t.Errorf("%s is %s on an open question, want it absent", key, d)
		}
	}
}

// SEVERAL QUESTIONS ASKED AT ONCE ARE THE QUESTION'S, read by whom it is put to with their
// options, and by nobody else.
//
// Mutation: leave them off the row, or out of the question's class, and this fails.
func TestARunsSeveralQuestionsReachTheirAudience(t *testing.T) {
	t.Parallel()
	run := parkedRun()
	run.Question, run.Decision = "2 questions: Database, Checks", nil
	run.Questions = []decision.Question{
		{ID: "1", Header: "Database", Question: "Which database?",
			Options: []decision.Option{{ID: "1", Label: "Postgres"}, {ID: "2", Label: "SQLite"}}},
		{ID: "2", Header: "Checks", Question: "Which checks?", Multiple: true,
			Options: []decision.Option{{ID: "1", Label: "Lint"}, {ID: "2", Label: "Tests"}}}}
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), Audience: sandboxtest.Audiences{}, Sandbox: fixedRuns{run}, Chart: flatChart{}})
	rowFor := func(person string) map[string]any {
		t.Helper()
		got, err := r.Answer(asSeat(t, person), "executors", nil)
		if err != nil {
			t.Fatalf("executors: %v", err)
		}
		return got.(map[string]any)["runs"].([]any)[0].(map[string]any)
	}
	if got := rowFor("ana")["questions"]; !reflect.DeepEqual(got, run.Questions) {
		t.Errorf("the person asked reads %+v, want both questions", got)
	}
	if got, shown := rowFor("bo")["questions"]; shown {
		t.Errorf("somebody they are not put to reads %+v", got)
	}
}

// A HELD RUN'S PUT QUESTION WAITS ON A PERSON, the run still running: the board
// is told it waits, since when (the instant it was put, which no pause marks),
// and to whom; a running run asking nothing waits on nobody (ADR-0213).
//
// Mutation: read only a parked run's question as waiting, or date it by the row.
func TestAHeldRunsPutQuestionWaitsOnAPerson(t *testing.T) {
	ctx := context.Background()
	put := runBase.Add(time.Minute)
	store := seedRuns(t, sandbox.PendingRun{
		TurnID: "t1", AgentHandle: "swe", Status: sandbox.StatusRunning, CreatedAt: runBase,
	}, sandbox.PendingRun{
		TurnID: "t2", AgentHandle: "swe", Status: sandbox.StatusRunning, CreatedAt: runBase,
	})
	held, _, err := store.Get(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	ask := sandboxtest.Question("which branch?", sandbox.AskToManager)
	if got, err := store.RecordAsk(ctx, "t1", held.LaunchID, ask); err != nil || got != sandbox.AskRecorded {
		t.Fatalf("RecordAsk = %q, %v", got, err)
	}
	if got, err := store.ClaimPut(ctx, "t1", held.LaunchID); err != nil || got != sandbox.HeldPutClaimed {
		t.Fatalf("ClaimPut = %q, %v", got, err)
	}
	if ok, err := store.MarkPut(ctx, "t1", held.LaunchID, put); err != nil || !ok {
		t.Fatalf("MarkPut = %v, %v", ok, err)
	}
	byTurn := map[string]map[string]any{}
	for _, row := range askRuns(t, store) {
		byTurn[row["turn_id"].(string)] = row
	}
	if got := byTurn["t1"]; got["question_waits"] != true || got["waiting_since"] != put.UTC().Format(time.RFC3339Nano) ||
		got["status"] != sandbox.StatusRunning {
		t.Errorf("the held run reads %v, waiting since %v, status %v; want it running with its question waiting "+
			"since %v", got["question_waits"], got["waiting_since"], got["status"], put)
	}
	if got := byTurn["t2"]; got["question_waits"] == true || got["waiting_since"] != "" {
		t.Errorf("a run asking nothing reads %v, waiting since %v; want it waiting on nobody",
			got["question_waits"], got["waiting_since"])
	}
}

// A BOARD SAYS WHY THE NEXT MESSAGE WAITS while an ended turn's box is still being kept, and
// no longer once its ending decided on the box.
//
// Mutation: read it off the ending alone, and every ended run says it.
func TestAnEndedRunSaysItsBoxIsStillBeingKept(t *testing.T) {
	t.Parallel()
	store := seedRuns(t, sandbox.PendingRun{TurnID: "t1", AgentHandle: "swe", Status: sandbox.StatusRunning,
		ConversationKey: "chat:C1", CreatedAt: runBase})
	if err := store.AttachSandbox(t.Context(), "t1", sandbox.BoxRef{SandboxID: "box-1"}, sandbox.Fence{}); err != nil {
		t.Fatalf("AttachSandbox: %v", err)
	}
	keeping := func() any {
		ending, _ := askRuns(t, store)[0]["ending"].(map[string]any)
		return ending["keeping_box"]
	}
	decided, ok, err := store.DecideEnding(t.Context(), "t1", sandbox.Decision{
		License: sandbox.License{WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}, Reclaim: true})
	if err != nil || !ok {
		t.Fatalf("DecideEnding = %v, %v", ok, err)
	}
	if got := keeping(); got != true {
		t.Errorf("an ended run whose box is not decided on says keeping_box %v, want true", got)
	}
	if marked, err := store.MarkBoxDone(t.Context(), "t1", decided.Ending.ID, ""); err != nil || !marked {
		t.Fatalf("MarkBoxDone = %v, %v", marked, err)
	}
	if got := keeping(); got != false {
		t.Errorf("a run whose box is kept says keeping_box %v, want false", got)
	}
}
