package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/runstep"
)

// untilGone is a box's host that answers its reads until it goes.
type untilGone struct {
	hostAnswers
	gone atomic.Bool
}

func (h *untilGone) ReadBox(ctx context.Context, run PendingRun, read BoxRead) (Result, bool, error) {
	if h.gone.Load() {
		return Result{}, false, fmt.Errorf("%w: %s", ErrBoxHostSilent, run.LaunchNode)
	}
	return h.hostAnswers.ReadBox(ctx, run, read)
}

// readOnNodeA is a rig on node-b with run t1's job in a box on node-a's host, which answers node-b
// until it goes.
func readOnNodeA(t *testing.T, finished Result) (*coordRig, *untilGone) {
	t.Helper()
	rig := newCoordRig(t)
	host := &untilGone{hostAnswers: hostAnswers{host: rig.hostOn(t, "node-a", rig.pending)}}
	rig.onNode(t, "node-b", host, nil)
	rig.launchedBy("t1", "node-a")
	rig.runner.Finish(finished)
	return rig, host
}

// heldBack collects t1 once while its model's limit holds its turn's resume, for as long as it
// answers: the job is read, and its turn waits.
func heldBack(t *testing.T, rig *coordRig) (until time.Time) {
	t.Helper()
	until = rig.now.Add(3 * time.Hour)
	rig.resumer.failWith(&TurnRefused{Cause: errors.New("llm chain exhausted: usage limit"),
		Refusal: Refusal{Condition: conditionLimit, Reason: "provider limit: default", Until: deadlineAt(until)}})
	rig.resumer.failsInTurn = true
	var refused *TurnRefused
	if err := rig.complete("t1"); !errors.As(err, &refused) {
		t.Fatalf("OnCompleted = %v, want the resume's refusal", err)
	}
	rig.resumer.failWith(nil)
	return until
}

// resumedAfter completes t1 once its hold is over and is the one resume that came of it.
func resumedAfter(t *testing.T, rig *coordRig, until time.Time) ResumeRequest {
	t.Helper()
	rig.now = until.Add(time.Second)
	if err := rig.complete("t1"); err != nil {
		t.Fatalf("OnCompleted, the limit over: %v", err)
	}
	calls := rig.resumer.calls()
	if len(calls) != 1 {
		t.Fatalf("the turn was resumed %d times, want once", len(calls))
	}
	return calls[0]
}

// goneFromTheFleet has node-b watch node-a for the host grace after it left the fleet, and is node-b's
// waiter.
func goneFromTheFleet(t *testing.T, rig *coordRig) *Waiter {
	t.Helper()
	fleet := &roster{}
	fleet.set("node-a", false)
	w := (&hostRig{waiterRig: rig.waiterRig}).waiter("node-b", fleet)
	tickOnce(t, w)
	rig.now = rig.now.Add(DefaultHostGrace)
	tickOnce(t, w)
	return w
}

// A FINISHED JOB THAT WAS READ OUTLIVES THE NODE ITS BOX WAS ON: its turn may wait for hours, for a
// budget or a model's limit, and that node may be stopped meanwhile. The turn goes on with what the
// job came to, which is charged and published once.
//
// Mutations, each red: record the job lost whatever is kept of it; don't keep what was read, or keep
// it only once its box is gone; go by nothing but the box; say nothing of the job once its turn may go
// on, though no node polls its box any more.
func TestAFinishedJobOutlivesTheNodeItRanOn(t *testing.T) {
	t.Parallel()
	rig, host := readOnNodeA(t, Result{Success: true, Text: "fixed the flake", InputTokens: 900, OutputTokens: 100})
	until := heldBack(t, rig)

	host.gone.Store(true)
	watch := goneFromTheFleet(t, rig)
	if row := rig.get("t1"); row.Lost != nil || row.Status != StatusRunning {
		t.Fatalf("once its node is gone the run is %q, its job lost as %+v; want it running, and nothing lost",
			row.Status, row.Lost)
	}
	rig.now = until.Add(time.Second)
	tickOnce(t, watch)
	if said := (&hostRig{waiterRig: rig.waiterRig}).announced(); !slices.Equal(said, []string{"t1"}) {
		t.Errorf("the limit over, announced %q; want the finished job, whose turn may go on", said)
	}
	got := resumedAfter(t, rig, until)
	if got.Lost != nil || got.Ended.Text != "fixed the flake" || !got.Ended.Success || got.SpendGap != "" {
		t.Errorf("resumed with %+v, its job lost as %+v, spend short by %q; want what the job came to", got.Ended,
			got.Lost, got.SpendGap)
	}
	if total, records := rig.accountant.total(), rig.collected(); total != 1000 || len(records) != 1 {
		t.Errorf("charged %d and published %d records; want its 1000 and one", total, len(records))
	}
}

// answerLost is a box's host that reads the box as it is asked, and whose answers don't arrive
// while it is cut.
type answerLost struct {
	hostAnswers
	cut atomic.Bool
}

func (h *answerLost) ReadBox(ctx context.Context, run PendingRun, read BoxRead) (Result, bool, error) {
	result, ended, err := h.hostAnswers.ReadBox(ctx, run, read)
	if h.cut.Load() {
		return Result{}, false, fmt.Errorf("%w: %s", ErrBoxHostSilent, run.LaunchNode)
	}
	return result, ended, err
}

// A NODE WAITS UNTIL THE RESULT ITS BOX HOLDS HAS ARRIVED, and no longer: the host writes on the run's
// row that it read the box before the node that asked has the answer, which may get lost with the
// node; and once it arrived the turn may wait for hours without holding anybody.
//
// Mutation: take the host's marks of its own read for the arrival of what it read.
func TestANodeWaitsUntilWhatItsBoxHeldHasArrived(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	host := &answerLost{hostAnswers: hostAnswers{host: rig.hostOn(t, "node-a", rig.pending)}}
	host.cut.Store(true)
	rig.onNode(t, "node-b", host, nil)
	rig.launchedBy("t1", "node-a")
	rig.runner.Finish(Result{Success: true, Text: "fixed the flake"})
	w := (&hostRig{waiterRig: rig.waiterRig}).waiter("node-a", nil)

	if err := rig.complete("t1"); err != nil || len(rig.resumer.calls()) != 0 {
		t.Fatalf("OnCompleted = %v, its turn resumed %d times; want the job left to its host, which announces it again",
			err, len(rig.resumer.calls()))
	}
	if row := rig.get("t1"); !row.boxRead() {
		t.Fatalf("the premise: the row doesn't say that the box was read: %+v", row.Launch)
	}
	if got := hosted(t, w); !slices.Equal(got, []string{"t1 is over"}) {
		t.Fatalf("read, its answer lost, the node's boxes hold %q; want the job that is over", got)
	}

	host.cut.Store(false)
	until := heldBack(t, rig)
	if got := hosted(t, w); len(got) != 0 {
		t.Fatalf("its result arrived and its turn waiting, the node's boxes hold %q; want nothing", got)
	}
	if got := resumedAfter(t, rig, until); got.Ended.Text != "fixed the flake" {
		t.Errorf("resumed with %+v, want what the job came to", got.Ended)
	}
}

// A JOB THAT WAS READ IS NOT LOST WITH ITS BOX, on a node that is still there: its poll finds the box
// gone, or the job, as it would one that was running, and its turn goes on with the result.
//
// Mutations: record what the poll found; or say nothing of the job then, and nobody goes on with it.
func TestAJobThatWasReadIsNotLostWithItsBox(t *testing.T) {
	t.Parallel()
	for name, goes := range map[string]func(t *testing.T, rig *coordRig, run PendingRun){
		"its box is gone": func(_ *testing.T, rig *coordRig, run PendingRun) {
			rig.provider.Vanish(run.SandboxID, true)
		},
		"its engine started anew, and its box, awake, holds what it held": func(t *testing.T, rig *coordRig,
			run PendingRun) {
			t.Helper()
			if _, err := rig.provider.Connect(t.Context(), run.SandboxID); err != nil {
				t.Fatalf("wake the box: %v", err)
			}
			rig.runner.Lose(Result{Success: true, Text: "fixed the flake"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			run := rig.launch("t1")
			rig.runner.Finish(Result{Success: true, Text: "fixed the flake"})
			until := heldBack(t, rig)
			goes(t, rig, run)

			rig.now = until.Add(time.Second)
			for range MinConnectFailures {
				rig.tick()
			}
			rig.now = rig.now.Add(ConnectGiveUp)
			rig.tick()
			if row := rig.get("t1"); row.Lost != nil {
				t.Fatalf("the job is lost as %+v; want what was read of it to stand", row.Lost)
			}
			if said := (&hostRig{waiterRig: rig.waiterRig}).announced(); !slices.Equal(said, []string{"t1"}) {
				t.Fatalf("announced %q, want the finished job, whose turn may go on", said)
			}
			if got := resumedAfter(t, rig, rig.now); got.Lost != nil || got.Ended.Text != "fixed the flake" {
				t.Errorf("resumed with %+v, its job lost as %+v; want what the job came to", got.Ended, got.Lost)
			}
		})
	}
}

// A BOX THAT CAN'T BE READ A SECOND TIME COSTS ITS TURN NOTHING: it goes on with what the first read
// kept, at once and with no failure counted.
//
// Mutation: go by what is kept only where the box is gone.
func TestABoxThatCannotBeReadAgainCostsItsTurnNothing(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "fixed the flake"})
	until := heldBack(t, rig)
	rig.runner.CollectErr = errors.New("input/output error")
	if got := resumedAfter(t, rig, until); got.Lost != nil || got.Ended.Text != "fixed the flake" {
		t.Errorf("resumed with %+v, its job lost as %+v; want what the job came to", got.Ended, got.Lost)
	}
}

// A CUT JOB'S ROUND GOES ON WITH WHAT ITS BOX HELD, whose node is gone by the time its turn may go
// on: the job stays lost, now with its box, and what it spent is known.
//
// Mutation: read a lost job off its box alone, and its spend is unknown.
func TestACutJobsRoundGoesOnWithWhatItsBoxHeld(t *testing.T) {
	t.Parallel()
	rig, host := readOnNodeA(t, Result{Text: "half of it", InputTokens: 900, OutputTokens: 100})
	run := rig.get("t1")
	if ok, err := rig.pending.MarkLost(t.Context(), "t1", run.LaunchID,
		JobLoss{Cause: LossNodeStopped, Node: "node-a", At: rig.now}); err != nil || !ok {
		t.Fatalf("MarkLost = %v, %v", ok, err)
	}
	until := heldBack(t, rig)
	host.gone.Store(true)
	goneFromTheFleet(t, rig)

	got := resumedAfter(t, rig, until)
	if got.Lost == nil || got.Lost.Cause != LossLaunchNodeGone || got.Lost.BoxKept {
		t.Fatalf("resumed with its job lost as %+v; want it lost with its node, and its box", got.Lost)
	}
	if got.InputTokens != 900 || got.OutputTokens != 100 || got.SpendGap != "" {
		t.Errorf("told of %d tokens in, %d out, short by %q; want the 900 and 100 that were read", got.InputTokens,
			got.OutputTokens, got.SpendGap)
	}
	if total, records := rig.accountant.total(), rig.collected(); total != 1000 || len(records) != 1 ||
		records[0].SpendGap != "" {
		t.Errorf("charged %d and published %+v; want its 1000 and its record, once", total, records)
	}
}

// WHAT WAS READ OF A JOB WHOSE HARNESS WORKED ON IS LESS THAN IT SPENT, which is said where its box
// can't be read again: the turn's answer stands, and what its harness did after it is unknown.
//
// Mutation: take the answer's read for the whole job's, and the spend reads as complete.
func TestAnAnswersReadStatesASpendThatIsShort(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := inItsPasses(t, rig)
	rig.runner.Answers(Result{Success: true, Text: "fixed the flake", InputTokens: 900, OutputTokens: 100})
	until := heldBack(t, rig)
	if ok, err := rig.pending.EndPasses(t.Context(), "t1", run.LaunchID, PassDone, ""); err != nil || !ok {
		t.Fatalf("EndPasses = %v, %v", ok, err)
	}
	rig.provider.Vanish(run.SandboxID, true)

	got := resumedAfter(t, rig, until)
	if got.Ended.Text != "fixed the flake" || got.InputTokens != 900 || got.OutputTokens != 100 ||
		got.SpendGap != types.SpendCut {
		t.Errorf("resumed with %+v, %d tokens in, %d out, short by %q; want the answer, and that more was spent",
			got.Ended, got.InputTokens, got.OutputTokens, got.SpendGap)
	}
}

// NOTHING IS MADE OF A RESULT THE STORE DIDN'T TAKE: the job would be done again if its box went
// while its turn waited. It is handed back as a store that didn't answer, with nothing counted
// against the box, and read again.
//
// Mutation: go on with it.
func TestNothingIsMadeOfAResultTheStoreDidNotTake(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "fixed the flake", InputTokens: 900, OutputTokens: 100})
	rig.coordinator.pending = &refusingStore{inner: rig.pending, refuse: refusals("KeepOutcome")}
	if err := rig.complete("t1"); !errors.Is(err, ErrStoreSilent) {
		t.Fatalf("OnCompleted = %v, want the store's silence", err)
	}
	row := rig.get("t1")
	if row.Status != StatusRunning || row.Launch.Collected || row.Launch.CollectFailures != 0 ||
		len(rig.resumer.calls()) != 0 || rig.accountant.total() != 0 {
		t.Fatalf("the run is %q, collected %v, %d failures; its turn resumed %d times, charged %d; want it given back "+
			"as it was", row.Status, row.Launch.Collected, row.Launch.CollectFailures, len(rig.resumer.calls()),
			rig.accountant.total())
	}
	rig.coordinator.pending = rig.pending
	if got := resumedAfter(t, rig, rig.now); got.Ended.Text != "fixed the flake" || rig.accountant.total() != 1000 {
		t.Errorf("resumed with %+v, charged %d; want what the job came to, and its 1000", got.Ended,
			rig.accountant.total())
	}
}

// silentPart is a run store that doesn't answer what it holds of one part of a run.
type silentPart struct {
	fleetRuns
	part coord.RunPart
}

func (s *silentPart) SandboxRunPart(ctx context.Context, turnID string, part coord.RunPart) (coord.Record, bool,
	error) {
	if part == s.part {
		return coord.Record{}, false, errors.New("the store did not answer")
	}
	return s.fleetRuns.SandboxRunPart(ctx, turnID, part)
}

// A STORE THAT DOESN'T SAY WHETHER A RESULT IS KEPT DECIDES NOTHING about a job whose box can't be
// read: neither its loss nor a failure of its box.
//
// Mutations: take its silence for no result, and the job is lost; or, collected, its box is counted
// as failing.
func TestAStoreThatDoesNotSayWhetherAResultIsKeptDecidesNothing(t *testing.T) {
	t.Parallel()
	rig := newCoordRig(t)
	run := rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "fixed the flake"})
	until := heldBack(t, rig)
	rig.provider.Vanish(run.SandboxID, true)
	rig.now = until.Add(time.Second)

	silent := &silentPart{fleetRuns: rig.pending.runs, part: coord.RunResult}
	rig.pending.runs = silent
	if marked, err := rig.pending.MarkLost(t.Context(), "t1", run.LaunchID,
		JobLoss{Cause: LossBoxGone, At: rig.now}); marked || err == nil || errors.Is(err, ErrOutcomeKept) {
		t.Errorf("MarkLost = %v, %v; want the store's silence, and nothing recorded", marked, err)
	}
	if err := rig.complete("t1"); !errors.Is(err, ErrStoreSilent) {
		t.Errorf("OnCompleted = %v, want the store's silence", err)
	}
	if row := rig.get("t1"); row.Status != StatusRunning || row.Lost != nil || row.Launch.CollectFailures != 0 {
		t.Fatalf("the run is %q, lost %+v, %d failures; want it as it was", row.Status, row.Lost,
			row.Launch.CollectFailures)
	}
	rig.pending.runs = silent.fleetRuns
	if got := resumedAfter(t, rig, rig.now); got.Ended.Text != "fixed the flake" {
		t.Errorf("resumed with %+v, want what the job came to", got.Ended)
	}
}

// WHAT IS KEPT OF A JOB IS STORED AS ITS RECORD IS: redacted and within the run's bounds, with neither
// the transcript nor the session. A collection that goes by it leaves nothing more out, and its count
// of what the first one did stands.
//
// Mutations: keep the result as the box wrote it, and the secret is stored; or let the note of what a
// text leaves out stand outside its bound, and the text is cut again; or count the refs anew, and
// those left out before are forgotten.
func TestWhatIsKeptOfAJobIsRedactedAndBounded(t *testing.T) {
	t.Parallel()
	const secret = "ghp_" + "0123456789abcdefghijABCDEFGHIJ012345"
	long := strings.Repeat("a line of the report\n", 2*MaxRunTextBytes/20)
	var refs []string
	for i := range 2000 {
		refs = append(refs, fmt.Sprintf("https://example.com/acme/api/pull/%d", i))
	}
	kept := outcomeOf("job", Result{Text: secret + "\n" + long, Error: "refused " + secret + "\n" + long,
		Success: true, Event: `{"error":"` + secret + `"}`, Limits: `{"key":"` + secret + `"}`, Transcript: secret,
		Captured: &SessionArchive{}, DeliveredRefs: append(refs, secret), FellBack: secret, SearchUnremoved: secret,
		Passes: &PassReport{Unread: secret}, Kept: &SessionKept{NotKept: secret}}, true)
	raw, err := json.Marshal(kept)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Error("what is kept holds a secret the job reported")
	}
	got := kept.Result
	if len(got.Text) > MaxRunTextBytes || len(got.Error) > MaxFailureBytes || got.Transcript != "" ||
		got.Captured != nil || !got.Success || !kept.Ended || !json.Valid([]byte(got.Event)) ||
		!json.Valid([]byte(got.Limits)) || got.DeliveredRefsElided == 0 {
		t.Errorf("kept %d bytes of report and %d of failure, transcript %q, session %v, event %q, %d refs left out",
			len(got.Text), len(got.Error), got.Transcript, got.Captured, got.Event, got.DeliveredRefsElided)
	}
	if again := fitResult(got); !reflect.DeepEqual(again, got) {
		t.Errorf("a collection that goes by it carries %d bytes of report, %d of failure and %d refs left out; want "+
			"what is kept, as it is", len(again.Text), len(again.Error), again.DeliveredRefsElided)
	}
}

// widestResult is a job's result at its widest as its box's host may hand it on: every text past its
// bound, in the bytes that JSON escapes six-fold or that a redaction lengthens, every list as long as
// its writer makes it, and every number at its longest.
func widestResult(t *testing.T) Result {
	t.Helper()
	markup := func(n int) string { return strings.Repeat("<", n) }
	text := strings.Repeat(strings.Repeat("\x01", 99)+"\n", 4*MaxRunTextBytes/100+1)
	// A VALUE IN PIECES, each opening a string, which a redaction writes a marker for
	// (TestAPieceIsMeasuredAsTheRecordCarriesIt).
	piece := `"pwd=` + strings.Repeat(`x\n`, 20) + "\n"
	grows := strings.Repeat(piece, MaxRunEventBytes/len(piece))
	names := slices.Repeat([]string{markup(MaxShellNameRunes)}, MaxShellsNamed)
	refs := make([]string, 0, MaxDeliveredRefBytes/8+1)
	for i := range cap(refs) {
		refs = append(refs, fmt.Sprintf("%05d<<<", i))
	}
	restart := markup(RestartIDMaxBytes)
	longest := slices.MaxFunc(HarnessPasses, func(a, b HarnessPass) int { return len(a) - len(b) })
	return Result{Text: text, Success: true, InputTokens: math.MaxInt, OutputTokens: math.MaxInt,
		CacheReadTokens: math.MaxInt, CacheWriteTokens: math.MaxInt, CostUSD: math.MaxFloat64, OutputBeside: math.MaxInt,
		SpendGap: types.SpendUnknown, SpendGapWhy: types.SpendWhyRecordUnreached, SpendGapExpected: true,
		SubagentGap: types.SubagentUnknown, ShellsStopped: names, ShellsStoppedMore: math.MaxInt,
		Scheduled: names, ScheduledMore: math.MaxInt, TimedOut: names, TimedOutMore: math.MaxInt,
		Folded: names, FoldedMore: math.MaxInt, Dropped: names, DroppedMore: math.MaxInt, DroppedUnnamed: true,
		Review: Review{Refused: names, RefusedMore: math.MaxInt, Unjudged: names, UnjudgedMore: math.MaxInt,
			Unreviewed: markup(MaxShellNameRunes)},
		NotesKept: names, NotesKeptMore: math.MaxInt, SessionID: strings.Repeat("s", executorkeep.SessionIDMaxBytes),
		Continued: true, FellBack: text, FellBackRefusal: executorkeep.LossRestoreFailed,
		SearchSkipped: slices.Repeat([]executorkeep.SearchedLeftOut{{Turn: strings.Repeat("t", 64),
			Session: strings.Repeat("s", executorkeep.SessionIDMaxBytes), Why: executorkeep.SearchedNotRestored}},
			executorkeep.SearchedMaxSessions),
		SearchUnremoved: text, HarnessVersion: strings.Repeat("1", executorkeep.HarnessVersionMaxBytes-4) + ".0.0",
		Captured: &SessionArchive{}, HarnessCutOff: true, ScriptFinished: true, MemoryKills: math.MaxInt64,
		MemoryBytes: math.MaxInt64, OutOfMemory: true, JobEnd: JobEndKilled, AskedPastHarness: true,
		EndedAtDeadline: true, HarnessEnd: HarnessEndCutOff, HoldSaid: math.MaxInt,
		Passes: &PassReport{Passes: slices.Repeat([]PassEnd{{Pass: longest, Outcome: PassCrashed}}, PassesMax),
			Unread: text},
		Kept: &SessionKept{CaptureSeq: math.MaxInt64, Bytes: math.MaxInt64, NotKept: text,
			Loss: executorkeep.LossRestoreFailed},
		LastRequest: RequestMeasure{Tokens: math.MaxInt64, Own: true}, ReportedWindow: math.MaxInt64,
		FirstRequest: math.MaxInt64, ShortResume: math.MaxInt64,
		ResumedCount: &ResumedCount{Tokens: math.MaxInt64, Mark: CountUnanchored, Restart: &restart},
		CountAnchor:  strings.Repeat("a", MaxCountAnchorBytes), NextRequest: NextRequest{Tokens: math.MaxInt64},
		Turns: math.MaxInt, DeliveredRefs: refs, Error: text, ContextExhausted: true, RequestRefused: true,
		ResumeRefused: true, ResumeWithheld: true, NotStarted: true, SessionUnasked: true, ModelUnreached: true, RoundCapped: true,
		StoppedAtCap: true, TurnCapExceeded: true, Unbridged: true, Event: grows, Limits: grows, NoLimitExit: true,
		Transcript: text, TranscriptElidedLines: math.MaxInt32, TranscriptElidedBytes: math.MaxInt32,
		Steps: slices.Repeat([]runstep.Step{{Tool: markup(runstep.ToolLimit), Call: markup(runstep.LineLimit),
			Made: math.MaxInt, Failed: math.MaxInt, Worked: true, At: math.MaxInt, Of: math.MaxInt,
			First: markup(runstep.LineLimit), Last: markup(runstep.LineLimit)}}, 2*runstep.MaxSteps),
		StepsDropped: math.MaxInt32, ModelAnswered: true}
}

// unkeptOfAResult is what [widestResult] leaves out, or [outcomeOf] does, each with why.
var unkeptOfAResult = map[string]string{
	"Result.Transcript":   "the launch's record carries it",
	"Result.Captured":     "the session is kept on its own",
	"Result.Withdrawn":    "said by the collection that uses the result",
	"Result.Pushed":       "read by the collection that uses the result, and so are the three below",
	"Result.PushedElided": "with Pushed",
	"Result.PushedUnread": "with Pushed",
	"Result.Opened":       "with Pushed",

	"Result.Steps[0].Harness": "set as the run's record takes the step in, and so are the two below",
	"Result.Steps[0].Release": "with Harness",
	"Result.Steps[0].RunIn":   "with Harness",
}

// THE WIDEST RESULT A BOX CAN COME TO IS KEPT. A store refuses a value past its bound each time it is
// given one, so a job whose result were wider would be read again and again, and its turn never go on.
//
// Mutations: keep a reason or a text as the box's host handed it on, and the store refuses the result;
// leave a field out of the widest result, and it is named.
func TestTheWidestResultAJobCanComeToIsKept(t *testing.T) {
	t.Parallel()
	rig := newWaiterRig(t)
	run := rig.launch("t1")
	kept := outcomeOf(run.LaunchID, widestResult(t), true)
	kept.Answer = true
	everyFieldSet(t, "result", kept, unkeptOfAResult)
	raw, err := json.Marshal(kept)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the widest result is kept in %d bytes of the %d a value may weigh", len(raw), RowBytes)
	if ok, err := rig.pending.KeepOutcome(t.Context(), run, kept); err != nil || !ok {
		t.Fatalf("KeepOutcome = %v, %v", ok, err)
	}
	back, found, err := rig.pending.Outcome(t.Context(), run)
	if err != nil || !found || !reflect.DeepEqual(back, kept) {
		t.Errorf("read back as found %v, %v; the same: %v", found, err, reflect.DeepEqual(back, kept))
	}
}
