package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/issuereport"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/runtoken"
)

// collected is every `executor_collected` the coordinator published, in order.
//
// AND NO PHASE: a launch is the executor round's work, never a phase of its
// own, so a phase record the coordinator published is reported here as the
// regression it would be — the readers that fold a launch into its round no
// longer step around one.
func (r *coordRig) collected() []types.ExecutorCollected {
	r.queue.mu.Lock()
	defer r.queue.mu.Unlock()
	var out []types.ExecutorCollected
	for _, p := range r.queue.published {
		if _, phase := p.event.Data.(*types.AgentPhaseCompleted); phase {
			r.t.Errorf("the coordinator published a phase record (%s); a launch's record is "+
				"executor_collected", p.event.Type)
			continue
		}
		rec, ok := p.event.Data.(*types.ExecutorCollected)
		if !ok {
			continue
		}
		if want := topics.Event(rec.EventType()); p.topic != want {
			r.t.Errorf("the launch's record went to %q, want %q, where every reader subscribes", p.topic, want)
		}
		out = append(out, *rec)
	}
	return out
}

// A COLLECTED LAUNCH IS A RECORD OF ITS OWN, published once, with its tokens.
//
// Until this record existed a detached run left no spend behind: the executor
// that launched it publishes nothing when it suspends, and its resumed record
// states the executor's own round, with no tokens. So every token a launch
// spent reached the budget counter and nothing a person reads — the spend
// rollup and each data node's daily usage are folded from these records.
//
// ONCE, however often the tail is retried: the first resume here fails, the
// claim is handed back and the completion comes round again, and a second copy
// of the record would be a second charge on every surface that shows spend.
func TestACollectedLaunchIsPublishedOnceWithItsTokens(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	launched := rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.now = rig.now.Add(7 * time.Minute)
	rig.runner.Finish(Result{
		Success: true, Text: "fixed the flake", DeliveredRefs: []string{"pr/42"},
		InputTokens: 9000, OutputTokens: 700, CacheReadTokens: 6000, CacheWriteTokens: 1500,
		CostUSD: 0.42, Turns: 31, SpendGap: types.SpendCut, SpendGapWhy: types.SpendWhyResponsesUnread,
	})
	rig.resumer.failWith(errors.New("the node lost the seat mid-resume"))

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err == nil {
		t.Fatal("a failed resume was acked")
	}
	rig.resumer.failWith(nil)
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if got := len(rig.resumer.calls()); got != 1 {
		t.Fatalf("resumed %d times, want the retry to succeed once", got)
	}

	recs := rig.collected()
	if len(recs) != 1 {
		t.Fatalf("published %d launch records for one launch collected twice, want 1", len(recs))
	}
	rec := recs[0]
	if rec.InputTokens != 9000 || rec.OutputTokens != 700 || rec.TotalTokens != 9700 {
		t.Errorf("tokens = %d in / %d out / %d total, want the run's 9000/700/9700",
			rec.InputTokens, rec.OutputTokens, rec.TotalTokens)
	}
	if rec.CacheReadTokens != 6000 || rec.CacheWriteTokens != 1500 {
		t.Errorf("cache = %d/%d, want the run's 6000/1500", rec.CacheReadTokens, rec.CacheWriteTokens)
	}
	if rec.CostUSD != 0.42 {
		t.Errorf("cost_usd = %v, want what the run's harness reported", rec.CostUSD)
	}
	// AND HOW ITS FIGURES FALL SHORT, on the record and to the turn it resumes.
	if rec.SpendGap != types.SpendCut || rec.SpendGapWhy != types.SpendWhyResponsesUnread ||
		rig.resumer.calls()[0].SpendGap != types.SpendCut {
		t.Errorf("spend gap = %q (%q), resumed with %q; want the run's cut, said, to both",
			rec.SpendGap, rec.SpendGapWhy, rig.resumer.calls()[0].SpendGap)
	}
	// AND ITS CALLS: the model turns its harness's loop took, as it reported
	// them, which every spend figure counts this record by.
	if rec.HarnessTurns != 31 {
		t.Errorf("harness_turns = %d, want the run's 31", rec.HarnessTurns)
	}
	// THE IDENTITY: the executor iteration that launched it and the job.
	if rec.TurnID != "t1" || rec.Iteration != rigIteration || rec.LaunchID != launched.LaunchID {
		t.Errorf("identity = (%s, %d, %s), want (t1, %d, %s)",
			rec.TurnID, rec.Iteration, rec.LaunchID, rigIteration, launched.LaunchID)
	}
	// ITS CLOCK: from the launch the store dated to the collection.
	if !rec.StartedAt.Equal(launched.Launch.StartedAt) || rec.StartedAt.IsZero() {
		t.Errorf("started_at = %s, want the launch's %s", rec.StartedAt, launched.Launch.StartedAt)
	}
	if rec.DurationMS != int((7 * time.Minute).Milliseconds()) {
		t.Errorf("duration = %dms, want the 7 minutes from launch to collection", rec.DurationMS)
	}
	if rec.Model != "claude-sonnet-5" || rec.Harness != "claude-code" || rec.SandboxID != launched.SandboxID {
		t.Errorf("model/agent/box = %q/%q/%q", rec.Model, rec.Harness, rec.SandboxID)
	}
	if rec.WorkItem == nil || *rec.WorkItem != rigItem || rec.WorkKey != launched.WorkKey {
		t.Errorf("work item/key = %+v/%q, want the launch's", rec.WorkItem, rec.WorkKey)
	}
	if rec.Response != "fixed the flake" || len(rec.DeliveredRefs) != 1 || rec.Failed {
		t.Errorf("response %q refs %v failed %v", rec.Response, rec.DeliveredRefs, rec.Failed)
	}
	if rec.ConversationKey != "chat:D1" || rec.Agent != sweID || rec.RoleName != "SWE" {
		t.Errorf("conversation/agent/role = %q/%q/%q", rec.ConversationKey, rec.Agent, rec.RoleName)
	}
}

// THE TRANSCRIPT RIDES THE LAUNCH'S RECORD, REDACTED.
//
// The runner reconstructs an activity transcript from the harness's own
// output, and it was collected, redacted and then thrown away: nothing the
// resume carried included it, so the doc's promise that it is published was
// untrue. It is the whole account of what an agent with no telemetry did —
// and it came out of a box whose environment holds the seat's credentials, so
// the publish is a boundary that redacts again rather than trusting the runner.
func TestTheTranscriptRidesTheLaunchsRecordRedacted(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	secret := "ghp_" + strings.Repeat("c", 36)
	rig.runner.Finish(Result{
		Success: true, Text: "done",
		Transcript: "[tool] bash: git clone https://" + secret + "@example.com/acme/api\n[tool] bash: go test ./...",
	})

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	recs := rig.collected()
	if len(recs) != 1 {
		t.Fatalf("published %d launch records, want 1", len(recs))
	}
	if !strings.Contains(recs[0].ActivityTranscript, "go test ./...") {
		t.Errorf("the transcript was not published: %q", recs[0].ActivityTranscript)
	}
	if strings.Contains(recs[0].ActivityTranscript, secret) {
		t.Errorf("a credential reached the event store: %q", recs[0].ActivityTranscript)
	}
}

// A BOX THAT PRINTS ITS TOKENS PERSISTS NONE OF THEM.
//
// A harness printing its environment or MCP configuration prints the run's
// per-run tokens (telemetry endpoint's, the bridge's), credentials no collecting
// node holds, so they are redacted by their SHAPE (internal/redact). With a
// runner that redacted nothing, every record the coordinator publishes carries
// the marker and no token. A question is redacted where its ask is recorded
// ([Ask.Redacted]), so its case asks through the store.
//
// Mutation: skip redaction where a report or failure is fitted
// ([fitText]) or published (collectedRecord's), each enough alone,
// or the ask's; drop the run-token rule from internal/redact and all go red.
func TestABoxThatPrintsItsTokensPersistsNone(t *testing.T) {
	t.Parallel()
	const engine = "https://engine.example.com"
	material := runtoken.OneKey("k1", "the fleet's key material")
	otel, err := NewOtelTokens(OtelTokenOptions{Clock: fleettime.New(nil, nil), Domain: OtelKeyDomain, Material: material})
	if err != nil {
		t.Fatalf("NewOtelTokens: %v", err)
	}
	receiver, err := NewOtelReceiver(OtelReceiverOptions{BaseURL: engine, Tokens: otel, TokenTTL: time.Hour})
	if err != nil {
		t.Fatalf("NewOtelReceiver: %v", err)
	}
	// THE BRIDGE'S, as internal/api/mcpbridge mints it — under its key
	// domain, over its session's nonce and the run — spelled here because
	// that package imports this one.
	bridge, err := runtoken.New(runtoken.Options{Clock: fleettime.New(nil, nil), Domain: "crewlet.mcp.v1", Material: material})
	if err != nil {
		t.Fatalf("runtoken.New: %v", err)
	}

	for name, result := range map[string]func(printed string) (Result, *Ask){
		"a report": func(printed string) (Result, *Ask) {
			return Result{Success: true, Text: "my setup:\n" + printed, Transcript: "[tool] bash: env\n" + printed}, nil
		},
		"a failure": func(printed string) (Result, *Ask) {
			return Result{Error: "the bridge refused me:\n" + printed, Transcript: "[tool] bash: cat .mcp.json\n" + printed}, nil
		},
		"a question": func(printed string) (Result, *Ask) {
			return Result{}, &Ask{Question: "is this right?", Context: "my setup:\n" + printed, To: AskToRequester, Decision: choosing("is this right?")}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			run := rig.launch("t1")
			rig.coordinator.countRun("swe", StatusRunning)
			env, err := receiver.RunEnv(run.TraceID, run.SpanID, run.TurnID, run.AgentHandle, false)
			if err != nil {
				t.Fatalf("RunEnv: %v", err)
			}
			endpoint := env["OTEL_EXPORTER_OTLP_ENDPOINT"]
			bridged, err := bridge.Mint("7c9e6679f4a14f3a9d1c0b2e8f5a6d3b~"+run.TurnID, time.Hour)
			if err != nil {
				t.Fatalf("Mint: %v", err)
			}
			tokens := []string{strings.TrimPrefix(endpoint, engine+"/otlp/"), bridged}
			printed := "OTEL_EXPORTER_OTLP_ENDPOINT=" + endpoint + "\n" +
				`{"mcpServers": {"crewlet": {"type": "http", "url": "` + engine + "/mcp/" + tokens[1] + `"}}}`
			finished, asked := result(printed)
			if asked != nil {
				rig.ask("t1", *asked)
			}
			rig.runner.Finish(finished)

			payload, ev := rig.completion("t1")
			if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
			records := map[string]string{}
			rig.queue.mu.Lock()
			for i, p := range rig.queue.published {
				encoded, err := json.Marshal(p.event)
				if err != nil {
					t.Fatalf("encode %s: %v", p.topic, err)
				}
				records[fmt.Sprintf("%s #%d", p.event.Type, i)] = string(encoded)
			}
			rig.queue.mu.Unlock()
			for i, resumed := range rig.resumer.calls() {
				records[fmt.Sprintf("the answer resumed with #%d", i)] = resumed.Answer
			}
			marked := false
			for record, text := range records {
				for _, token := range tokens {
					if strings.Contains(text, token[strings.LastIndexByte(token, '.')+1:]) {
						t.Errorf("%s carries a run token the box printed: %s", record, text)
					}
				}
				marked = marked || strings.Contains(text, redact.Marker+"run-token]")
			}
			if !marked {
				t.Errorf("no record carries what the box printed, redacted: %v", records)
			}
		})
	}
}

// THE RECORD'S REASONS ARE REDACTED AS IT IS PUBLISHED. Why a run started a
// session of its own quotes what OpenCode answered in the box, why its
// session was not kept quotes the refusal the take met, which can quote what
// the box's archive holds, and why the box's store kept a searched session
// quotes the store's refusal — and the box's environment holds the seat's
// credentials. The record trusts no runner, take or host of another build
// with them, as it trusts none with the report: each reason is redacted again
// as the record is published, whole, and then cut ([boundReason]).
//
// Mutation: carry any reason as it was handed over, or cut it without
// redacting it, and the case goes red.
func TestTheRecordsReasonsAreRedactedAsItIsPublished(t *testing.T) {
	t.Parallel()
	const body = "Q7wErTy9UiOp3AsDfGh5JkLzXcVbNm1PqRsT"
	rec := collectedRecord(PendingRun{}, LaunchRecord{}, Result{
		Success:  true,
		Text:     "done",
		FellBack: "OpenCode did not import it: Error: ghp_" + body,
		Kept:     &SessionKept{NotKept: "the box's session could not be taken: ghp_" + body},
		// The store's refusal, as the box's script read it.
		SearchUnremoved: "the store refused the delete: ghp_" + body,
	}, 0, time.Now())
	for field, said := range map[string]string{
		"session_not_continued":     rec.SessionNotContinued.Detail,
		"session_not_kept":          rec.SessionNotKept,
		"sessions_search_unremoved": rec.SessionsSearchUnremoved,
	} {
		if strings.Contains(said, body) || !strings.Contains(said, redact.Marker) {
			t.Errorf("the record's %s is %q; want the credential it quoted redacted", field, said)
		}
	}
}

// TWO LAUNCHES IN ONE TURN ARE TWO SPANS.
//
// A resumed turn may relaunch its executor in the same iteration, which
// is a second job with its own start, its own spend and its own record. The
// record of the first must not tell the second it was already published, and
// the second's clock starts at its own launch rather than the row's creation.
// Both are filed under the round that launched them, told apart by the job.
func TestTwoLaunchesInOneTurnAreTwoSpans(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	first := rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.resumer.during = func(ctx context.Context, r PendingRun) {
		rig.resumer.mu.Lock()
		rig.resumer.during = nil
		rig.resumer.mu.Unlock()
		rig.now = rig.now.Add(time.Minute)
		req := launchReq(r.TurnID)
		req.Model = "claude-opus-5"
		if _, err := rig.launchVia(ctx, rig.manager, req); err != nil {
			t.Errorf("relaunch: %v", err)
		}
	}
	rig.runner.Finish(Result{Success: true, Text: "first pass", InputTokens: 500})
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the first run's completion: %v", err)
	}

	rig.suspend("t1")
	second := rig.get("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.now = rig.now.Add(3 * time.Minute)
	rig.runner.Finish(Result{Success: true, Text: "second pass", InputTokens: 800})
	payload, ev = rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the second run's completion: %v", err)
	}

	recs := rig.collected()
	if len(recs) != 2 {
		t.Fatalf("published %d launch records for two launches, want 2", len(recs))
	}
	if recs[0].Iteration != rigIteration || recs[1].Iteration != recs[0].Iteration {
		t.Errorf("iterations = %d, %d; want both under the round that launched them (%d)",
			recs[0].Iteration, recs[1].Iteration, rigIteration)
	}
	if recs[0].LaunchID != first.LaunchID || recs[1].LaunchID != second.LaunchID ||
		recs[0].LaunchID == recs[1].LaunchID {
		t.Errorf("launch ids = %q, %q; want the two jobs', distinct", recs[0].LaunchID, recs[1].LaunchID)
	}
	if recs[0].InputTokens != 500 || recs[1].InputTokens != 800 {
		t.Errorf("tokens = %d, %d; want each job's own", recs[0].InputTokens, recs[1].InputTokens)
	}
	//fixedwait:stated the rig's stepped clock stamped both launches, the second a minute past the first
	if !recs[1].StartedAt.Equal(second.Launch.StartedAt) || !recs[1].StartedAt.After(recs[0].StartedAt) {
		t.Errorf("the second span starts at %s, want its own launch at %s", recs[1].StartedAt, second.Launch.StartedAt)
	}
	if recs[1].DurationMS != int((3 * time.Minute).Milliseconds()) {
		t.Errorf("the second span is %dms, want its own 3 minutes", recs[1].DurationMS)
	}
	if recs[0].Model != "claude-sonnet-5" || recs[1].Model != "claude-opus-5" {
		t.Errorf("models = %q, %q; want each launch's own", recs[0].Model, recs[1].Model)
	}
}

// A LAUNCH THAT STOPPED TO ASK IS STOPPED, NOT FAILED — and is still
// published.
//
// It spent what it spent, and its resume is a person's answer that collects
// nothing, so this is the only record that launch will ever have: its cost
// especially, which used to ride the resume and so was reported nowhere for a
// launch that parked. A launch that genuinely did not succeed is marked failed
// with its reason and the kind every failed launch carries.
func TestEveryCollectedLaunchIsPublishedWithItsOutcome(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("asks")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.ask("asks", Ask{Question: "which branch?", To: AskToRequester, Decision: choosing("which branch?")})
	rig.runner.Finish(Result{InputTokens: 300, CostUSD: 0.05})
	payload, ev := rig.completion("asks")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	recs := rig.collected()
	if len(recs) != 1 {
		t.Fatalf("a parked launch published %d records, want 1", len(recs))
	}
	if recs[0].Failed || !strings.Contains(recs[0].Notes, "which branch?") {
		t.Errorf("a parked run reads failed=%v notes=%q; want stopped with its question", recs[0].Failed, recs[0].Notes)
	}
	if recs[0].InputTokens != 300 || recs[0].CostUSD != 0.05 {
		t.Errorf("a parked run's spend = %d tokens, $%v; want its own", recs[0].InputTokens, recs[0].CostUSD)
	}

	rig.launch("breaks")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.runner.Finish(Result{Error: "the harness exited with status 1: no such file"})
	payload, ev = rig.completion("breaks")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	recs = rig.collected()
	if len(recs) != 2 {
		t.Fatalf("published %d launch records, want 2", len(recs))
	}
	if !recs[1].Failed || !strings.Contains(recs[1].Error, "no such file") ||
		recs[1].ErrorKind != "launch_failed" {
		t.Errorf("a launch that did not succeed reads failed=%v error=%q kind=%q",
			recs[1].Failed, recs[1].Error, recs[1].ErrorKind)
	}
}

// A RUN THAT RAN OUT OF CONTEXT HAS ITS OWN KIND on its record, or the reporter
// and a reader of the record could not tell it from any other failed launch.
func TestACollectedRecordNamesAContextExhaustedRun(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		result Result
		want   string
	}{
		{"exhausted", Result{Error: "Prompt is too long", ContextExhausted: true}, types.ExecutorErrorContextExhausted},
		{"any other failure", Result{Error: "exit 1"}, types.ExecutorErrorLaunchFailed},
		{"no failure, whatever the field says", Result{Success: true, ContextExhausted: true}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rec := collectedRecord(PendingRun{}, LaunchRecord{}, c.result, 0, time.Now())
			if rec.ErrorKind != c.want {
				t.Errorf("ErrorKind = %q, want %q", rec.ErrorKind, c.want)
			}
		})
	}
}

// A RUN WHOSE HARNESS THE KERNEL KILLED FOR MEMORY HAS ITS OWN KIND, as does one that ended on
// its round cap, and one past it before any other, where its box has a memory domain of its own; a direct box shares the engine
// host's, so a kill there is recorded and never the run's ending. Every record says the kills
// its job saw and the ceiling, so its box's size is evidence on any end.
//
// Mutation: class the run by its kills alone, class a direct box's, class a run
// past its cap by anything else first, or drop the kills from a record that did
// not fail, and a row goes red.
func TestACollectedRecordNamesARunKilledForMemory(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		cell   Placement
		result Result
		kind   string
		kills  int64
	}{
		{"the harness killed", Container, Result{Error: "exit 137", OutOfMemory: true, MemoryKills: 1, MemoryBytes: 2 << 30},
			types.ExecutorErrorOutOfMemory, 1},
		{"the harness killed on the engine host's domain", Direct, Result{Error: "exit 137", OutOfMemory: true,
			MemoryKills: 1, MemoryBytes: 2 << 30}, types.ExecutorErrorLaunchFailed, 1},
		{"a command killed, the run failing on", Container, Result{Error: "exit 1", MemoryKills: 2, MemoryBytes: 2 << 30},
			types.ExecutorErrorLaunchFailed, 2},
		{"a command killed, the run finishing", Container, Result{Success: true, MemoryKills: 1, MemoryBytes: 2 << 30}, "", 1},
		{"context first", Container, Result{Error: "too long", ContextExhausted: true, OutOfMemory: true, MemoryKills: 1},
			types.ExecutorErrorContextExhausted, 1},
		{"its round cap", Container, Result{Error: "error_max_turns", RoundCapped: true},
			types.ExecutorErrorMaxTurns, 0},
		{"its round cap, finishing", Container, Result{Success: true, RoundCapped: true}, "", 0},
		{"past its round cap, first", Container, Result{Error: "exceeded", TurnCapExceeded: true,
			ContextExhausted: true, OutOfMemory: true, MemoryKills: 1}, types.ExecutorErrorTurnCapExceeded, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rec := collectedRecord(PendingRun{Placement: string(c.cell)}, LaunchRecord{}, c.result, 0, time.Now())
			if rec.ErrorKind != c.kind || rec.MemoryKills != c.kills || rec.MemoryBytes != c.result.MemoryBytes {
				t.Errorf("record kind %q, kills %d, ceiling %d; want %q, %d, %d",
					rec.ErrorKind, rec.MemoryKills, rec.MemoryBytes, c.kind, c.kills, c.result.MemoryBytes)
			}
		})
	}
}

// A COLLECTED RECORD STATES THE WINDOW ITS RUNNER PINNED ITS RUN TO, from the
// model its launch recorded ([windowPinner]), and none for a runner that pins
// none, so a report of a context loop names the window that run had.
//
// Mutation: read a fixed window, or one for a runner that pins none, and a row
// goes red.
func TestACollectedRecordStatesTheWindowItsRunnerPinned(t *testing.T) {
	t.Parallel()
	pins := NewFakeRunner("pins")
	pins.Pin = func(model string) int {
		if model == "a-long-model" {
			return 1_000_000
		}
		return 200_000
	}
	for name, c := range map[string]struct {
		runner Runner
		model  string
		want   int
	}{
		"a long-window model":     {pins, "a-long-model", 1_000_000},
		"a standard-window model": {pins, "another-model", 200_000},
		"a runner that pins none": {NewFakeRunner("none"), "a-long-model", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := collectedRecord(PendingRun{}, LaunchRecord{Model: c.model}, Result{},
				pinnedWindow(c.runner, c.model), time.Now())
			if rec.ContextWindowTokens != c.want {
				t.Errorf("ContextWindowTokens = %d, want %d", rec.ContextWindowTokens, c.want)
			}
		})
	}
}

// THE WHOLE PATH: a run that ends on its context, from the runner's result,
// through the coordinator's record and the publish, to a report a relay takes,
// and a run that failed any other way never reaches it. The threshold is the
// catalogue's, and the conversation's own words reach no request.
func TestAnExhaustedRunReachesTheRelayAsItsClass(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var bodies []string
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(body))
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"status":"filed","issue":"https://github.com/crewlet/crewlet/issues/7"}`)
	}))
	defer relay.Close()
	fleet := memory.NewFleet()
	reporter := issuereport.New(issuereport.Config{Store: fleet, Client: relay.Client(), URL: relay.URL,
		Origin: issuereport.Origin{Build: issuereport.Build{Version: "v1.2.3",
			Commit: issuereport.CommitHash(strings.Repeat("a", 40)), Go: "go1.27.2", OS: "linux", Arch: "amd64"}}})
	reporter.SetEnabled(true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go reporter.Run(ctx)

	var threshold int
	for _, entry := range issuereport.Catalogue() {
		if entry.ID == issuereport.ClassContextExhaustedLoop {
			threshold = entry.Threshold.Count
		}
	}
	rig := newCoordRig(t)
	publishRun := func(turn string, result Result) {
		t.Helper()
		rig.launch(turn)
		rig.coordinator.countRun("swe", StatusRunning)
		rig.runner.Finish(result)
		payload, ev := rig.completion(turn)
		if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
			t.Fatalf("OnCompleted: %v", err)
		}
	}
	const secret = "acme-payroll-secret"
	publishRun("other-cause", Result{Error: "the harness exited with status 1: " + secret})
	for i := range threshold {
		publishRun(fmt.Sprintf("exhausted-%d", i), Result{Error: "Prompt is too long: " + secret, ContextExhausted: true})
	}
	rig.queue.mu.Lock()
	published := slices.Clone(rig.queue.published)
	rig.queue.mu.Unlock()
	failed := 0
	for _, p := range published {
		rec, ok := p.event.Data.(*types.ExecutorCollected)
		if !ok {
			continue
		}
		// Every launch of a rig serves one conversation, as the loop's do, on
		// the harness a real run's box names.
		if rec.ConversationKey == "" {
			rec.ConversationKey = "the conversation"
		}
		rec.Harness, rec.HarnessVersion = "claude-code", "2.1.310"
		reporter.OnPublish(t.Context(), p.topic, p.event)
		if rec.Failed {
			failed++
		}
	}
	if failed != threshold+1 {
		t.Fatalf("%d failed launches published, want %d", failed, threshold+1)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		rows, err := reporter.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 1 && rows[0].Status == "filed" {
			break
		}
		if time.Now().After(deadline) { //fixedwait:measure a poll's own deadline, whose firing only fails the case
			t.Fatalf("no report settled: %+v", rows)
		}
		time.Sleep(time.Millisecond) //fixedwait:liveness
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("%d requests, want 1: %v", len(bodies), bodies)
	}
	if !strings.Contains(bodies[0], string(issuereport.ClassContextExhaustedLoop)) {
		t.Errorf("the report names another class: %s", bodies[0])
	}
	if strings.Contains(bodies[0], secret) {
		t.Errorf("the run's own words reached the report: %s", bodies[0])
	}
}

// A PUBLISH THE QUEUE REFUSED IS NOT RECORDED, and never costs the run.
//
// Telemetry never fails the tail — the turn resumes exactly as it would have —
// and a record that did not go out is not marked as having gone, so a retry of
// the tail, if one comes, offers it again.
func TestARefusedLaunchPublishIsNotRecorded(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.runner.Finish(Result{Success: true, Text: "done", InputTokens: 100})
	rig.failPublishes(errors.New("broker unavailable"))
	rig.resumer.failWith(errors.New("the node lost the seat mid-resume"))

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err == nil {
		t.Fatal("a failed resume was acked")
	}
	if got := rig.get("t1").Launch; got.Published {
		t.Fatal("a publish the queue refused was recorded as published, so no retry would offer it again")
	}

	rig.failPublishes(nil)
	rig.resumer.failWith(nil)
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if got := len(rig.collected()); got != 1 {
		t.Fatalf("published %d launch records, want the retry's one", got)
	}
}

// WHAT A RUN SAYS IT SPENT IS NEVER A REFUND.
//
// A run's usage is parsed out of its harness's last line, printed in a box
// its own agent can run any command in. Taken as given, a negative count was
// subtracted from the seat's budget counter by the charge and from every
// rollup by the launch's record — headroom a run could print for itself. It is
// read as nothing spent; the counts beside it stand.
func TestARunsNegativeUsageIsReadAsNothingSpent(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.coordinator.countRun("swe", StatusRunning)
	rig.runner.Finish(Result{
		Success: true, Text: "done",
		InputTokens: -50_000, OutputTokens: 700, CacheReadTokens: -1, CacheWriteTokens: 300,
		CostUSD: -4.2, Turns: -3,
	})

	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	if got := rig.accountant.total(); got != 700 {
		t.Errorf("the budget counter moved by %d, want the run's 700 output tokens "+
			"and nothing taken off for the negative input", got)
	}
	recs := rig.collected()
	if len(recs) != 1 {
		t.Fatalf("published %d launch records, want 1", len(recs))
	}
	rec := recs[0]
	if rec.InputTokens != 0 || rec.OutputTokens != 700 || rec.TotalTokens != 700 ||
		rec.CacheReadTokens != 0 || rec.CacheWriteTokens != 300 || rec.CostUSD != 0 {
		t.Errorf("the record reads %d in / %d out / %d total, cache %d/%d, $%v; want "+
			"0/700/700, 0/300, $0", rec.InputTokens, rec.OutputTokens, rec.TotalTokens,
			rec.CacheReadTokens, rec.CacheWriteTokens, rec.CostUSD)
	}
	// A NEGATIVE TURN COUNT IS NONE REPORTED, which counts the run as the
	// one call the engine asked for rather than as calls taken off.
	if rec.HarnessTurns != 0 {
		t.Errorf("harness_turns = %d, want a negative count read as none", rec.HarnessTurns)
	}
}

// A COLLECTED LAUNCH WHOSE SUB-AGENT'S ANSWER NEVER REACHED ITS MAIN AGENT SAYS
// SO EVERYWHERE IT IS READ: on its record, in the report its turn resumes on,
// and to the node's meter, once, beside its spend gap; it still succeeds.
//
// Mutation: drop the record's field, the report's line or the count, and a
// check goes red.
func TestACollectedLaunchWhoseSubAgentWasCutSaysSoEverywhere(t *testing.T) {
	t.Parallel()
	meter := &countedMeter{}
	rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.Collects = meter })
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "fixed the flake", InputTokens: 9000, OutputTokens: 700,
		SpendGap: types.SpendCut, SpendGapWhy: types.SpendWhySubagentCut, SubagentGap: types.SubagentCut})
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	recs := rig.collected()
	if len(recs) != 1 || recs[0].SubagentGap != types.SubagentCut || recs[0].Failed {
		t.Fatalf("published %+v; want one record marked cut, not failed", recs)
	}
	resumed := rig.resumer.calls()
	if len(resumed) != 1 || !resumed[0].Success || !strings.Contains(resumed[0].Answer, subagentCutWords) {
		t.Errorf("the turn resumed on %+v; want a success whose report says its sub-agent was cut", resumed)
	}
	meter.mu.Lock()
	defer meter.mu.Unlock()
	if !slices.Equal(meter.subs, []types.SubagentGap{types.SubagentCut}) ||
		!slices.Equal(meter.gaps, []types.SpendGap{types.SpendCut}) {
		t.Errorf("the meter counted sub-agent gaps %v and spend gaps %v; want one cut each", meter.subs, meter.gaps)
	}
}
