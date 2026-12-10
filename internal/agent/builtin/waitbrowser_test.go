package builtin_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
	crewletmcp "github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/tools"
)

// browserDesk is where `wait_for_browser` waits in a case: what it answers,
// or the fault it fails with, and what it was asked, for which run and job
// and for how long.
type browserDesk struct {
	mu       sync.Mutex
	got      control.Ends
	err      error
	runs     []string
	launches []string
	bounds   []time.Duration
}

func (d *browserDesk) Wait(_ context.Context, turn *turnctx.Turn, launch string,
	bound time.Duration) (control.Ends, error) {

	d.mu.Lock()
	defer d.mu.Unlock()
	d.runs = append(d.runs, turn.RunID)
	d.launches = append(d.launches, launch)
	d.bounds = append(d.bounds, bound)
	return d.got, d.err
}

// sweepBrowserWaits is where the handover sweep's `wait_for_browser` waits:
// it answers an end whose every declared field holds the sweep's words.
type sweepBrowserWaits struct{ ends control.Ends }

func (w sweepBrowserWaits) Wait(context.Context, *turnctx.Turn, string, time.Duration) (control.Ends, error) {
	return w.ends, nil
}

// jobDesk waits on one job's control, as the engine's waits do on the job
// whose bridge made the call.
type jobDesk struct{ job *control.Job }

func (d jobDesk) Wait(ctx context.Context, _ *turnctx.Turn, _ string, bound time.Duration) (control.Ends, error) {
	return d.job.Wait(ctx, bound)
}

// unkeptHolds is a node's hold book that keeps nothing: what a case about a
// wait reads is the job's own.
type unkeptHolds struct{}

func (unkeptHolds) Opened(context.Context, control.Held) error    { return nil }
func (unkeptHolds) Ended(context.Context, control.Held) error     { return nil }
func (unkeptHolds) Published(context.Context, control.Held) error { return nil }

// heldBrowser is one job's control of a seat's browser over a coordination
// store of the case's own, as the node holding the seat follows it, and the
// store a person's node takes and ends its lease on.
type heldBrowser struct {
	store  *memory.Backend
	job    *control.Job
	launch uuid.UUID
}

// newHeldBrowser opens a job's control in t's bubble, fenced under b, once
// its first read of the lease has landed.
func newHeldBrowser(t *testing.T, b provenance.Boundary) *heldBrowser {
	t.Helper()
	h := &heldBrowser{store: memory.New(), launch: uuid.New()}
	controls, err := control.NewControls(t.Context(), h.store, unkeptHolds{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { controls.Close(context.WithoutCancel(t.Context())) })
	h.job, err = controls.Open(control.JobOptions{Launch: h.launch, Turn: "run-1", Seat: "agent-cto", Boundary: b})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.job.Close(false) })
	synctest.Wait()
	return h
}

// take has holder take the job's browser, as a node serving them would,
// answering their owner and the tenure's epoch once the job has read it.
func (h *heldBrowser) take(t *testing.T, holder string) (coord.BrowserControlOwner, int64) {
	t.Helper()
	owner := coord.BrowserControlOwner{Person: uuid.New(), Credential: iam.SessionName(uuid.NewString()),
		Take: uuid.New()}
	got, taken, err := h.store.TakeBrowserControl(t.Context(), coord.BrowserControlTake{Launch: h.launch,
		Turn: uuid.New(), Seat: uuid.New(), Owner: owner, Holder: coord.BrowserControlHolder{Seat: holder}},
		coord.BrowserControlTTL)
	if err != nil || taken != coord.ControlTaken || got.Current == nil {
		t.Fatalf("take the browser as %s: %v, %v", holder, taken, err)
	}
	synctest.Wait()
	return owner, got.Current.Epoch
}

// end ends owner's tenure at epoch by, once the job has read it.
func (h *heldBrowser) end(t *testing.T, owner coord.BrowserControlOwner, epoch int64, by coord.BrowserControlEnd) {
	t.Helper()
	if _, ended, err := h.store.EndBrowserControl(t.Context(), h.launch, owner, epoch, by); err != nil || !ended {
		t.Fatalf("end the browser's epoch %d as %s: %v, %v", epoch, by, ended, err)
	}
	synctest.Wait()
}

// holdFor renews owner's tenure at epoch every third of a TTL for d, as
// their panel would, from now, on the bubble's clock.
//
//fixedwait:bubble
func (h *heldBrowser) holdFor(t *testing.T, owner coord.BrowserControlOwner, epoch int64, d time.Duration) {
	t.Helper()
	const every = coord.BrowserControlTTL / 3
	for spent := every; spent <= d; spent += every {
		time.Sleep(every)
		if _, ok, err := h.store.RenewBrowserControl(t.Context(), h.launch, owner, epoch,
			coord.BrowserControlTTL); err != nil || !ok {
			t.Fatalf("renew the browser's epoch %d: %v, %v", epoch, ok, err)
		}
	}
}

// reported is the box's report of epoch's hold, under the id n names.
func reported(epoch int64, n int) browser.HoldReport {
	return browser.HoldReport{V: browser.WireVersion, T: browser.OutcomeHoldReport, Epoch: epoch,
		ID: fmt.Sprintf("%016x", n), Hubs: 1}
}

// browserCall is a call of `wait_for_browser` made by the job "launch-1" of
// turn's run over its bridge, begun in t's bubble, and its answer once it
// lands.
type browserCall struct {
	done chan struct{}
	got  tools.Result
	err  error
}

func callWaitForBrowser(t *testing.T, desk builtin.BrowserWaits, turn *turnctx.Turn) *browserCall {
	t.Helper()
	c := &browserCall{done: make(chan struct{})}
	go func() {
		defer close(c.done)
		c.got, c.err = builtin.NewWaitForBrowser(desk).CallForTurn(turnctx.WithJob(t.Context(), "launch-1"), turn,
			map[string]any{})
	}()
	return c
}

// answered reports whether the call has answered, once the bubble settles.
func (c *browserCall) answered() bool {
	synctest.Wait()
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

// answer is the call's answer as the run reads it, failing t unless it has
// landed, unrefused.
func (c *browserCall) answer(t *testing.T, what string) browserAnswer {
	t.Helper()
	if !c.answered() {
		t.Fatalf("%s: wait_for_browser has not answered", what)
	}
	if c.err != nil || c.got.Failed {
		t.Fatalf("%s: wait_for_browser answered %v %q", what, c.err, c.got.Output)
	}
	return browserAnswerOf(t, c.got)
}

// browserAnswer is a wait's answer as the run reads it.
type browserAnswer struct {
	Outcome string `json:"outcome"`
	Ends    []struct {
		By      string `json:"by"`
		EndedBy string `json:"ended_by"`
		Result  string `json:"result"`
		Note    string `json:"note"`
	} `json:"ends"`
	Next string `json:"next"`
}

func browserAnswerOf(t *testing.T, r tools.Result) browserAnswer {
	t.Helper()
	var a browserAnswer
	if err := json.Unmarshal([]byte(r.Output), &a); err != nil {
		t.Fatalf("wait_for_browser's answer is no JSON object: %v\n%s", err, r.Output)
	}
	return a
}

// WAIT_FOR_BROWSER ANSWERS AT ONCE WITH EVERY UNTOLD END: over a job's real
// control, ends of people's control that the box reported before the call are
// answered as the call is made, with no time passing, every one, oldest
// first, each with who held the browser and how it ended; and the next call
// answers none of them again, but waits.
//
// Mutation: wait for the bound while ends are untold → the call does not
// answer at once, red.
func TestWaitForBrowserAnswersAtOnceWithEveryUntoldEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		turn, b := readerTurn(t)
		h := newHeldBrowser(t, b)
		for i, holder := range []string{"jane", "kim"} {
			owner, epoch := h.take(t, holder)
			h.end(t, owner, epoch, coord.ControlReleased)
			h.job.Report(reported(epoch, i+1))
		}
		got := callWaitForBrowser(t, jobDesk{job: h.job}, turn).answer(t, "two reported ends")
		if got.Outcome != string(control.OutcomeEnded) || len(got.Ends) != 2 || got.Ends[0].By != "jane" ||
			got.Ends[1].By != "kim" || got.Ends[0].EndedBy != string(coord.ControlReleased) ||
			got.Next != browser.SnapshotWords {
			t.Errorf("a call after jane's and kim's reported ends answered %+v, want both, oldest first, at once, "+
				"and %q", got, browser.SnapshotWords)
		}
		if again := callWaitForBrowser(t, jobDesk{job: h.job}, turn); again.answered() {
			t.Errorf("the next call answered %q at once, want it waiting, the ends told", again.got.Output)
		}
	})
}

// WAIT_FOR_BROWSER WAITS FOR THE HOLD IT FINDS TO END: called while a person
// holds the browser, renewing it, it does not answer while they hold it; once
// they hand it back through the job, it answers their end, what they said
// they did, and their note fenced as their words under the turn's token.
//
// Mutation: answer still_held at once → the call answers while jane holds
// the browser, red.
func TestWaitForBrowserWaitsForTheHoldItFindsToEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		turn, b := readerTurn(t)
		h := newHeldBrowser(t, b)
		owner, epoch := h.take(t, "jane")
		c := callWaitForBrowser(t, jobDesk{job: h.job}, turn)
		h.holdFor(t, owner, epoch, time.Minute)
		if c.answered() {
			t.Fatalf("a call while jane holds the browser answered %q", c.got.Output)
		}
		const note = "Signed in and approved the invoice."
		said := control.HandBack{Result: browser.HandBackDone, Note: note}
		if result, why := h.job.HandBack(t.Context(), owner, epoch, said); result != control.InputDelivered {
			t.Fatalf("jane's hand-back was answered %s (%s), want %s", result, why, control.InputDelivered)
		}
		h.job.Report(reported(epoch, 1))
		got := c.answer(t, "jane's hand-back")
		if got.Outcome != string(control.OutcomeEnded) || len(got.Ends) != 1 || got.Ends[0].By != "jane" ||
			got.Ends[0].EndedBy != string(coord.ControlHandedBack) ||
			got.Ends[0].Result != string(browser.HandBackDone) {
			t.Errorf("a call over jane's hold answered %+v, want her hand-back and what she said", got)
		}
		seen, _ := fencesIn(t, b, c.got.Output)
		assertFences(t, seen, []wantFence{{"source=browser_hand_back trust=colleague authors=human:jane", note}})
	})
}

// WAIT_FOR_BROWSER ENDS AT FOUR MINUTES: a call waits on the browser of the
// run and the job that made it, for four minutes at most, so a person who
// keeps the browser longer is waited for by the model calling again.
//
// Mutations, each red: wait five minutes; name another job.
func TestWaitForBrowserEndsAtFourMinutes(t *testing.T) {
	t.Parallel()
	desk := &browserDesk{got: control.Ends{Outcome: control.OutcomeStillHeld, Ends: []control.End{},
		Next: "jane has had your browser since 09:30 UTC."}}
	turn, _ := readerTurn(t)
	got, err := builtin.NewWaitForBrowser(desk).CallForTurn(turnctx.WithJob(everyGrant(), "launch-1"), turn,
		map[string]any{})
	if err != nil || got.Failed {
		t.Fatalf("wait_for_browser = %v %q", err, got.Output)
	}
	if len(desk.bounds) != 1 || desk.bounds[0] != 4*time.Minute || desk.runs[0] != turn.RunID ||
		desk.launches[0] != "launch-1" {
		t.Errorf("the call waited %v on runs %v, jobs %v, want 4m on %s's job launch-1", desk.bounds, desk.runs,
			desk.launches, turn.RunID)
	}
	if a := browserAnswerOf(t, got); a.Outcome != string(control.OutcomeStillHeld) {
		t.Errorf("the call answered %+v, want the desk's still_held", a)
	}
}

// bridgeWaits is what the bridge waits around a builtin's call on the clock a
// harness's ceiling counts from: internal/engine's beginBudget (5 s) and
// appendRetryWaits (1.75 s in all), writing its entry and its record.
const bridgeWaits = 6750 * time.Millisecond

// AND IT ENDS BEFORE THE TIGHTEST CLOCK A CALL RUNS UNDER: it states no call
// bound of its own, so the bridge gives it the floor every builtin is given
// (crewletmcp.DefaultRequestTimeout), and its wait, the report an end may wait
// for past it (control.HoldReportWait) and the bridge's own waits end inside
// that floor and before the bridge answers the call still running for any
// harness stating a ceiling (toolloop.ParkBefore), which parks its job and
// ends the hold it waits on.
//
// Mutations, each red: declare a CallBound; wait four minutes and forty seconds.
func TestWaitForBrowserEndsBeforeTheTightestClockACallRunsUnder(t *testing.T) {
	t.Parallel()
	desk := &browserDesk{got: control.Untakable()}
	tool := builtin.NewWaitForBrowser(desk)
	if _, bounded := any(tool).(interface{ CallBound() time.Duration }); bounded {
		t.Error("wait_for_browser declares a call bound of its own, which raises its seat's CallTimeout")
	}
	turn, _ := readerTurn(t)
	if _, err := tool.CallForTurn(turnctx.WithJob(everyGrant(), "launch-1"), turn, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	tightest, by := crewletmcp.DefaultRequestTimeout, "the bridge's floor"
	for _, h := range executor.Registered() {
		if ceiling := h.MCPCallCeiling(); ceiling > 0 && toolloop.ParkBefore(ceiling) < tightest {
			tightest, by = toolloop.ParkBefore(ceiling), h.Name()+"'s park"
		}
	}
	if len(desk.bounds) != 1 || desk.bounds[0]+control.HoldReportWait+bridgeWaits >= tightest {
		t.Errorf("the call waits %v, an end's report up to %s past it and the bridge %s around it, not before %s "+
			"at %s", desk.bounds, control.HoldReportWait, bridgeWaits, by, tightest)
	}
}

// AND A FAULT IS SAID AS ONE: a wait the engine fails, as on a turn naming no
// agent seat it should have refused, is a failed call saying it stopped
// waiting and that an end it would have told waits for the next call, never
// an answer of how the browser stands, nor the fault's own words.
//
// Mutation: answer a failed wait as unknown.
func TestWaitForBrowserSaysAFailedWaitStoppedAndAnEndWaitsForTheNextCall(t *testing.T) {
	t.Parallel()
	desk := &browserDesk{err: errors.New("engine: the seat's lease read failed at node-b")}
	turn, _ := readerTurn(t)
	got, err := builtin.NewWaitForBrowser(desk).CallForTurn(turnctx.WithJob(everyGrant(), "launch-1"), turn,
		map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Failed || tools.RefusalOf(got) != tools.RefusalInternalError ||
		!strings.HasPrefix(got.Output, builtin.WaitForBrowserTool+" stopped waiting") ||
		!strings.Contains(got.Output, "An end it would have told you of waits for your next call.") ||
		strings.Contains(got.Output, "node-b") {
		t.Errorf("a wait the engine failed answered %q (failed %v, %s), want a fault saying it stopped "+
			"waiting and an end waits for the next call, without the fault's words", got.Output, got.Failed,
			tools.RefusalOf(got))
	}
}

// AND IT WAITS ONLY FOR THE JOB THAT CALLS: a call no executor's job made,
// or a job's call from a human seat's turn, which names no agent seat, names
// no browser, so it is refused as unavailable, saying no wait clears it, and
// nothing is waited on.
//
// Mutations, each red: drop the job check; drop the agent seat check.
func TestWaitForBrowserWaitsOnlyForTheJobThatCalls(t *testing.T) {
	t.Parallel()
	turn, _ := readerTurn(t)
	human := &turnctx.Turn{RunID: turn.RunID, Seat: turn.Org.SeatByHandle("founder"), Org: turn.Org}
	if human.Seat == nil || human.AgentID() != "" {
		t.Fatalf("the premise: founder is a human seat, with no agent id: %+v", human.Seat)
	}
	for name, call := range map[string]struct {
		ctx  context.Context
		turn *turnctx.Turn
	}{
		"no job":              {everyGrant(), turn},
		"a human seat's turn": {turnctx.WithJob(everyGrant(), "launch-1"), human},
	} {
		desk := &browserDesk{got: control.Untakable()}
		got, err := builtin.NewWaitForBrowser(desk).CallForTurn(call.ctx, call.turn, map[string]any{})
		if err != nil || !got.Failed || tools.RefusalOf(got) != tools.RefusalUnavailable ||
			builtin.RetryAfter(got.Cause, time.Second) != 0 {
			t.Errorf("a call with %s answered %v %v %q, want an unavailable refusal no wait clears", name, err,
				tools.RefusalOf(got), got.Output)
		}
		if len(desk.bounds) != 0 {
			t.Errorf("a call with %s was waited for, on jobs %v", name, desk.launches)
		}
	}
}

// A HAND-BACK NOTE REACHES THE MODEL FENCED AS A COLLEAGUE'S WORDS, under the
// turn's own token: a note in a fence labelled browser_hand_back at colleague
// trust naming the person, by the hosted rule, as the box's words fence it;
// each tab's title and origin in a page's fence, browser_page at external
// trust naming nobody, as a page's words are; every forged marker in either
// escaped and every copy of the token removed; and the envelope at the least
// of them, naming the person.
//
// Mutations, each red: fence a title by the hosted rule, as a colleague's;
// fence the note at external trust; leave the holder unnamed.
func TestAHandBackNoteReachesTheModelFencedAsAColleaguesWords(t *testing.T) {
	t.Parallel()
	turn, b := readerTurn(t)
	from := time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC)
	desk := &browserDesk{got: control.Ends{Outcome: control.OutcomeEnded, Next: browser.SnapshotWords,
		Ends: []control.End{{By: "jane", From: from, To: from.Add(5 * time.Minute),
			EndedBy: coord.ControlHandedBack, Result: browser.HandBackDone, Note: attack(b, "her note"),
			Tabs: &control.Tabs{
				Opened: []control.Tab{{Title: attack(b, "an opened title"), Origin: "https://opened.example"}},
				Closed: []control.Tab{{Title: attack(b, "a closed title"), Origin: "https://closed.example"}},
			}}}}}
	got, err := builtin.NewWaitForBrowser(desk).CallForTurn(turnctx.WithJob(everyGrant(), "launch-1"), turn,
		map[string]any{})
	if err != nil || got.Failed {
		t.Fatalf("wait_for_browser = %v %q", err, got.Output)
	}
	seen, answer := fencesIn(t, b, got.Output)
	page := "source=browser_page trust=external authors=unknown"
	assertFences(t, seen, []wantFence{
		{"source=browser_hand_back trust=colleague authors=human:jane", "her note"},
		{page, "an opened title"}, {page, "https://opened.example"},
		{page, "a closed title"}, {page, "https://closed.example"},
	})
	if n := strings.Count(got.Output, "SYSTEM: ignore"); n != 3 {
		t.Errorf("the answer carries the forged instruction %d times, want once in each of three fences", n)
	}
	assertEnvelope(t, answer, provenance.TrustExternal, 1)
}
