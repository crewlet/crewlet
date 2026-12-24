package builtin

import (
	"context"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/tools"
)

// WaitForBrowserTool is the tool a browser seat's executor waits through for
// a person to hand its browser back. Like `ask_and_wait` the executor run's
// surface offers it, a browser seat's alone, and no authority-table row names
// it: it reads only what people did with the run's own browser.
const WaitForBrowserTool = toolname.WaitForBrowser

// waitForBrowserBound is the longest one call waits for an end: a waiting
// call's bound ([waitCallBound]). A person may hold the browser longer: the
// model calls again.
const waitForBrowserBound = waitCallBound

// BrowserWaits is where `wait_for_browser` waits: the engine finds the
// control of the job whose bridge made the call (internal/engine's
// runBrowserWaits) and waits on it ([control.Job.Wait]). An error is the
// call's context ending, or a fault: a turn naming no agent seat, which the
// tool refuses before it asks.
type BrowserWaits interface {
	Wait(ctx context.Context, turn *turnctx.Turn, launch string, bound time.Duration) (control.Ends, error)
}

// NewWaitForBrowser is the tool a browser seat's executor waits for a
// person to hand its browser back through, or nil without the engine's
// waits. Only a browser seat's executor run's surface offers it: no other
// phase has a job whose browser a person can take.
func NewWaitForBrowser(desk BrowserWaits) *WaitForBrowser {
	if desk == nil {
		return nil
	}
	return &WaitForBrowser{desk: desk}
}

// WaitForBrowser is the `wait_for_browser` tool ([NewWaitForBrowser]).
type WaitForBrowser struct{ desk BrowserWaits }

var _ tools.SeatCallable = (*WaitForBrowser)(nil)

// Name is the tool's wire name, [WaitForBrowserTool].
func (t *WaitForBrowser) Name() string { return WaitForBrowserTool }

// Description is what the run is told the tool is for and what it answers,
// each sentence true wherever it is offered: of a browser nobody can take at
// all, which a wait says as soon as the node knows; of one whose take is
// refused only for now, as before the box's first check-in, which a wait
// waits out; and of one a person holds. Its figures are read from the knobs
// they name.
func (t *WaitForBrowser) Description() string {
	return fmt.Sprintf("Wait up to %s for a person to hand your browser back, or to take it and hand it back. Your "+
		"browser tools are refused while a person has it. The answer says who had it, how it ended and what they "+
		"said they did, or that it is still held or nobody took it: call it again to go on waiting. One that "+
		"ended while your run was away is answered at once.", statelog.Spoken(waitForBrowserBound))
}

// Parameters is a wait's schema: it takes nothing.
func (t *WaitForBrowser) Parameters() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}
}

// Call is [WaitForBrowser.CallForTurn] with no turn, which no run makes.
func (t *WaitForBrowser) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

// CallForTurn waits on the browser of the job whose bridge made the call, or
// refuses a call no job made.
func (t *WaitForBrowser) CallForTurn(ctx context.Context, turn *turnctx.Turn,
	_ map[string]any) (tools.Result, error) {

	const tool = WaitForBrowserTool
	launch := turnctx.JobOf(ctx)
	if turn == nil || turn.RunID == "" || turn.AgentID() == "" || launch == "" {
		// NOT AN AGENT SEAT'S RUN'S CALL: no job's browser is named. Only a
		// browser seat's executor run's surface offers the tool, so this is a
		// wiring fault.
		return refusedBy(tools.RefusalUnavailable, waitless(), tool+" is unavailable here: it waits on the "+
			"browser of a seat's executor run, and this call was not made by one."), nil
	}
	got, err := t.desk.Wait(ctx, turn, launch, waitForBrowserBound)
	if err != nil {
		return nodeFailure(ctx, tool, err, tool+" stopped waiting",
			"An end it would have told you of waits for your next call."), nil
	}
	return waitAnswer(ctx, turn, got)
}

// waitAnswer is what the run is told of a wait: its outcome, each end with
// the person who held the browser named its writer ([holderOf]), their note
// fenced as their words by the hosted rule, as the box's words fence it, and
// each tab's title and origin as a page's, written by whoever runs its site
// and read at external trust naming nobody (provenance.SourceBrowserPage),
// and what to do next.
func waitAnswer(ctx context.Context, turn *turnctx.Turn, got control.Ends) (tools.Result, error) {
	self := ""
	if turn.Seat != nil {
		self = turn.Seat.Handle()
	}
	read := newForeignRead(turn, self)
	for i, e := range got.Ends {
		at := fieldPath{}.key("ends").index(i)
		person := []provenance.Author{holderOf(e)}
		read.attribute(person, false)
		read.fence(at.key("note"), provenance.SourceBrowserHandBack, person, false, e.Note)
		if e.Tabs == nil {
			continue
		}
		for _, side := range []struct {
			key  string
			tabs []control.Tab
		}{{"opened", e.Tabs.Opened}, {"closed", e.Tabs.Closed}} {
			for k, tab := range side.tabs {
				tabAt := at.key("tabs").key(side.key).index(k)
				read.fenceAt(tabAt.key("title"), provenance.SourceBrowserPage, provenance.TrustExternal, nil,
					tab.Title)
				read.fenceAt(tabAt.key("origin"), provenance.SourceBrowserPage, provenance.TrustExternal, nil,
					tab.Origin)
			}
		}
	}
	return read.answer(ctx, WaitForBrowserTool, got, "")
}

// holderOf is the note's writer, the human seat that held the browser for e.
// coord reads a tenure's holder only as a seat handle, but By is declared a
// name and the envelope carries a writer's seat as it is, so a By that is no
// seat handle names nobody: a writer the record could not name, whom the
// hosted rule reads as a colleague.
func holderOf(e control.End) provenance.Author {
	if !iam.ValidSeatHandle(e.By) {
		return provenance.Author{Kind: iam.ActorHuman}
	}
	return provenance.Author{Kind: iam.ActorHuman, Seat: e.By}
}
