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

// reportedControl is a job's control that keeps every report and batch
// outcome its hub hands it, and states no hold.
type reportedControl struct {
	mu       sync.Mutex
	reports  []browser.HoldReport
	outcomes []browser.Outcome
}

func (*reportedControl) Attach(func())                { /* it never wakes the hub */ }
func (*reportedControl) Box(*browser.StateHold)       { /* it counts nothing of the box */ }
func (*reportedControl) Checkin(browser.Checkin) bool { return false }
func (*reportedControl) Frame(*browser.BatchTag)      { /* it measures nothing */ }
func (*reportedControl) Close(bool)                   { /* it holds nothing to end */ }
func (*reportedControl) View(bool) *control.View      { return nil }
func (*reportedControl) Poll(int64, int) (control.Poll, error) {
	return control.Poll{Commands: []browser.Command{}}, nil
}

func (c *reportedControl) Report(r browser.HoldReport) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reports = append(c.reports, r)
}

func (c *reportedControl) Outcome(o browser.Outcome) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.outcomes = append(c.outcomes, o)
}

// batchOutcomeBody is the box's outcome of batch 3 of epoch 1, applied whole.
const batchOutcomeBody = `{"v":1,"t":"outcome","epoch":1,"seq":3,"result":"applied","applied":2}`

// THE OUTCOME VERB IS BOUNDED AND RATED PER JOB: a hold's report and a
// batch's outcome posted to the bridge's outcome route reach the job's
// control whole, each as what its t names, an epoch it holds no record of
// answered 204 alike; one past browser.MaxOutcomeBytes is 413, one of a kind
// neither is, or one the hub refuses whole, 400 invalid_body, another method
// 405; and past a burst of eight, on a clock that refills nothing, the job's
// ninth is 429 too_fast with a whole second's Retry-After, unread.
//
// Mutations, each red: drop the outcome's rate; read past its bound; read a
// batch's outcome as a report.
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
	if got := post(outcomeCall(batchOutcomeBody)); got.status != http.StatusNoContent {
		t.Errorf("a batch's outcome was answered %d (%s), want 204", got.status, got.raw)
	}
	wantRefused(t, "an outcome of a kind neither is", post(outcomeCall(strings.Replace(reportBody, "hold_report",
		"told", 1))), http.StatusBadRequest, "invalid_body")
	wantRefused(t, "a batch's outcome refused with no index", post(outcomeCall(strings.Replace(batchOutcomeBody,
		`"applied"`, `"refused"`, 1))), http.StatusBadRequest, "invalid_body")
	wantRefused(t, "an outcome past its bound", post(outcomeCall(`{"pad":"`+
		strings.Repeat("x", browser.MaxOutcomeBytes)+`"}`)), http.StatusRequestEntityTooLarge, "body_too_large")
	wrong := outcomeCall(reportBody)
	wrong.method = http.MethodGet
	wantRefused(t, "an outcome by GET", post(wrong), http.StatusMethodNotAllowed, "method_not_allowed")
	ctl.mu.Lock()
	reported, outcomes := slices.Clone(ctl.reports), slices.Clone(ctl.outcomes)
	ctl.mu.Unlock()
	if len(reported) != 2 || reported[0].Epoch != 1 || reported[0].ModelRefused != 2 || reported[1].Epoch != 7 {
		t.Errorf("the job's control was handed the reports %+v, want epochs 1 and 7, each whole", reported)
	}
	if len(outcomes) != 1 || outcomes[0].Epoch != 1 || outcomes[0].Seq != 3 ||
		outcomes[0].Result != browser.BatchApplied || outcomes[0].Applied != 2 {
		t.Errorf("the job's control was handed the batch outcomes %+v, want batch 3 of epoch 1, applied whole",
			outcomes)
	}
	for range 2 {
		if got := post(outcomeCall(reportBody)); got.status != http.StatusNoContent {
			t.Fatalf("an outcome within the job's burst was answered %d (%s), want 204", got.status, got.raw)
		}
	}
	got := post(outcomeCall(reportBody))
	wantRefused(t, "the ninth outcome on a clock that refills nothing", got, http.StatusTooManyRequests, "too_fast")
	if got.retryAfter != "1" {
		t.Errorf("an outcome past the job's rate carries Retry-After %q, want 1, a fortieth of a second rounded up",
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
