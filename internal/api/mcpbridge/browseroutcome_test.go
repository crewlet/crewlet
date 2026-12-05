package mcpbridge_test

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/screen"
)

// reportedControl is a job's control that keeps every report its hub hands
// it, and states no hold.
type reportedControl struct {
	mu      sync.Mutex
	reports []browser.HoldReport
}

func (*reportedControl) Attach(func())           { /* it never wakes the hub */ }
func (*reportedControl) Box(*browser.StateHold)  { /* it counts nothing of the box */ }
func (*reportedControl) Checkin(browser.Checkin) { /* it counts nothing of the box */ }
func (*reportedControl) Close(bool)              { /* it holds nothing to end */ }
func (*reportedControl) View(bool) *control.View { return nil }
func (*reportedControl) Poll(int64, int) (control.Poll, error) {
	return control.Poll{Commands: []browser.Command{}}, nil
}

func (c *reportedControl) Report(r browser.HoldReport) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reports = append(c.reports, r)
}

// THE OUTCOME VERB IS BOUNDED AND RATED PER JOB: a hold's report posted to
// the bridge's outcome route reaches the job's control whole, an epoch it
// holds no record of answered 204 alike; one past browser.MaxOutcomeBytes is
// 413, one the hub refuses whole 400 invalid_body why report, another method
// 405; and past a burst of four, on a clock that refills nothing, the job's
// fifth is 429 too_fast with a whole second's Retry-After, unread.
//
// Mutations, each red: drop the outcome's rate; read past its bound.
func TestTheOutcomeVerbIsBoundedAndRatedPerJob(t *testing.T) {
	t.Parallel()
	ctl := &reportedControl{}
	still := time.Date(2026, 12, 5, 14, 5, 0, 0, time.UTC)
	hub, err := screen.NewHub(screen.HubOptions{Launch: uuid.MustParse(browserJob), Turn: "run-1", Seat: "dev",
		Serving: true, Limits: screen.NewLimits(func() time.Time { return still }), Publisher: quietPublisher(t),
		Control: ctl})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { hub.Close(false) })
	f := newBrowserFixture(t, hub, nil)
	post := func(c browserCall) browserAnswer { return c.to(t.Context(), t, f.server.Client(), f.url) }
	if got := post(outcomeCall(reportBody)); got.status != http.StatusNoContent || got.hub != hub.ID() {
		t.Errorf("a hold's report was answered %d naming hub %q (%s), want 204 naming %s", got.status, got.hub,
			got.raw, hub.ID())
	}
	other := strings.Replace(reportBody, `"epoch":1`, `"epoch":7`, 1)
	if got := post(outcomeCall(other)); got.status != http.StatusNoContent {
		t.Errorf("a report of an epoch the hub holds no record of was answered %d (%s), want 204", got.status, got.raw)
	}
	wantRefused(t, "an outcome of another kind", post(outcomeCall(strings.Replace(reportBody, "hold_report",
		"outcome", 1))), http.StatusBadRequest, "invalid_body")
	wantRefused(t, "an outcome past its bound", post(outcomeCall(`{"pad":"`+
		strings.Repeat("x", browser.MaxOutcomeBytes)+`"}`)), http.StatusRequestEntityTooLarge, "body_too_large")
	wrong := outcomeCall(reportBody)
	wrong.method = http.MethodGet
	wantRefused(t, "an outcome by GET", post(wrong), http.StatusMethodNotAllowed, "method_not_allowed")
	ctl.mu.Lock()
	reported := slices.Clone(ctl.reports)
	ctl.mu.Unlock()
	if len(reported) != 2 || reported[0].Epoch != 1 || reported[0].ModelRefused != 2 || reported[1].Epoch != 7 {
		t.Errorf("the job's control was handed the reports %+v, want epochs 1 and 7, each whole", reported)
	}
	got := post(outcomeCall(reportBody))
	wantRefused(t, "the fifth outcome on a clock that refills nothing", got, http.StatusTooManyRequests, "too_fast")
	if got.retryAfter != "1" {
		t.Errorf("an outcome past the job's rate carries Retry-After %q, want 1, a tenth of a second rounded up",
			got.retryAfter)
	}
}

// THE HOLD REPORT WAIT IS ONE POLL'S HOLD: a hold's trace waits for its box's
// report exactly as long as the bridge holds a relay's poll, within which the
// answer telling the box of the end is under way.
//
// Mutation: HoldReportWait at 5 s.
func TestTheHoldReportWaitIsOnePollsHold(t *testing.T) {
	t.Parallel()
	if control.HoldReportWait != mcpbridge.PollHold {
		t.Errorf("a hold's trace waits %s for its report, and the bridge holds a poll %s", control.HoldReportWait,
			mcpbridge.PollHold)
	}
}
