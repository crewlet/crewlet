package setupapi_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/setupapi"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/setup"
)

// checkedDesk is a company with the desk connected, on as many nodes as a case
// takes: one status and one lease a surface between them, and one clock that only
// the case moves. The desk's pass is one, whoever runs it.
type checkedDesk struct {
	*surface
	pass   *recordingPass
	status *statusStore

	mu    sync.Mutex
	now   time.Time
	taken map[integration.Kind]bool
	// refused counts the asks for a lease that somebody held.
	refused int
}

func newCheckedDesk(t *testing.T) *checkedDesk {
	t.Helper()
	return &checkedDesk{surface: workingAtDesk(t), pass: &recordingPass{}, status: &statusStore{},
		now: pinned, taken: map[integration.Kind]bool{}}
}

func (d *checkedDesk) clock() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.now
}

func (d *checkedDesk) later(by time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.now = d.now.Add(by)
}

// lease is the fleet's, one holder at a time.
func (d *checkedDesk) lease(kind integration.Kind) setup.Duty {
	return func(ctx context.Context) (func(), bool, error) {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.taken[kind] {
			d.refused++
			return nil, false, nil
		}
		d.taken[kind] = true
		return func() {
			d.mu.Lock()
			defer d.mu.Unlock()
			delete(d.taken, kind)
		}, true, nil
	}
}

// met returns once somebody has asked for a lease that was held.
func (d *checkedDesk) met() {
	for met := false; !met; runtime.Gosched() {
		d.mu.Lock()
		met = d.refused > 0
		d.mu.Unlock()
	}
}

// deskNode is one node of it.
type deskNode struct {
	desk   *checkedDesk
	runner *setup.Runner
	setup  *setupapi.Service
	mux    *http.ServeMux
}

func (d *checkedDesk) node(t *testing.T) *deskNode {
	t.Helper()
	n := &deskNode{desk: d, runner: setup.NewRunner([]setup.Pass{d.pass}, d.lease, d.clock), mux: http.NewServeMux()}
	n.setup = newService(t, setupapi.Options{Config: d.config, Secrets: d.vault, Access: d.access,
		Resolve: d.vault.get, Passes: n.runner, Status: d.status, Now: d.clock,
		WebhookBase: d.webhookBase, WebhookBaseKey: d.webhookBaseKey})
	mount(t, n.mux, n.setup, d.config)
	return n
}

// check presses Check now, and answers since when a look is the one asked for.
func (n *deskNode) check(t *testing.T) time.Time {
	t.Helper()
	res := httptest.NewRecorder()
	n.mux.ServeHTTP(res, n.desk.as(request(http.MethodPost, "/setup/integrations/desk/check", `{}`, nil)))
	if res.Code != http.StatusAccepted {
		t.Fatalf("the check answers %d: %s", res.Code, res.Body)
	}
	said, _ := decode(t, res)["since"].(string)
	since, err := time.Parse(time.RFC3339, said)
	//fixedwait:stated the case's own clock, which only the case moves, and what the route derives from it
	if now := n.desk.clock(); err != nil || since.After(now) || since.Before(now.Add(-5*time.Second)) || since.Nanosecond() != 0 {
		t.Fatalf("a check asked for at %s is a look since %q (%v)", now, said, err)
	}
	return since
}

// begun returns once the desk's pass has begun for the calls-th time.
func (d *checkedDesk) begun(calls int) {
	for at := 0; at < calls; runtime.Gosched() {
		_, at = d.pass.last()
	}
}

// looked refuses a status without a look that began at since or later.
func (d *checkedDesk) looked(t *testing.T, since time.Time) {
	t.Helper()
	//fixedwait:stated two instants of the case's own clock, which only the case moves
	if state, ok := d.status.get("desk"); !ok || state.LastAttemptAt.Before(since) {
		t.Errorf("the desk was last looked at %s, want since %s", state.LastAttemptAt, since)
	}
}

// A CHECK IS ANSWERED BEFORE THE APP IS, and what it found is the status's: an app
// that is silent for a minute is no engine that did not answer. The pass here ends
// only once the press has its answer, so a route that waited for it answers never.
func TestACheckIsAnsweredBeforeTheAppIs(t *testing.T) {
	t.Parallel()
	d := newCheckedDesk(t)
	n := d.node(t)
	d.pass.release = make(chan struct{})
	pressed := d.clock()
	since := n.check(t)
	if state, found := d.status.get("desk"); found {
		t.Errorf("the status says %+v of a check that has not ended", state)
	}
	d.begun(1)
	d.later(time.Minute)
	d.pass.err = &integration.Plain{Says: "Desk did not answer in time.", Err: context.DeadlineExceeded, Unreached: true}
	close(d.pass.release)
	n.setup.ChecksEnded()
	d.looked(t, since)
	state, _ := d.status.get("desk")
	if !state.Unreached || state.LastProblem != "Desk did not answer in time." || !state.LastAttemptAt.Equal(pressed) {
		t.Errorf("the status says %+v, want what the check found, as of when it began", state)
	}
}

// TWO PRESSES AT ONCE ARE ONE CHECK, on one node or two.
func TestTwoPressesAtOnceAreOneCheck(t *testing.T) {
	t.Parallel()
	d := newCheckedDesk(t)
	here, there := d.node(t), d.node(t)
	d.pass.release = make(chan struct{})
	since := here.check(t)
	d.begun(1)
	here.check(t)
	there.check(t)
	d.met()
	close(d.pass.release)
	here.setup.ChecksEnded()
	there.setup.ChecksEnded()
	if _, calls := d.pass.last(); calls != 1 {
		t.Errorf("three presses at once asked the app %d times", calls)
	}
	d.looked(t, since)
}

// A LOOK AT WORK BEFORE THE PRESS IS NOT THE CHECK: it may have read the app before
// the person put it right, so its answer is no answer to them.
func TestALookThatBeganBeforeThePressIsNotTheCheck(t *testing.T) {
	t.Parallel()
	for where, other := range map[string]bool{"on this node": false, "on another": true} {
		t.Run(where, func(t *testing.T) {
			t.Parallel()
			d := newCheckedDesk(t)
			at := d.node(t)
			pressed := at
			if other {
				pressed = d.node(t)
			}
			d.pass.release = make(chan struct{})
			at.check(t)
			d.begun(1)
			d.later(10 * time.Second)
			since := pressed.check(t)
			close(d.pass.release)
			at.setup.ChecksEnded()
			pressed.setup.ChecksEnded()
			if _, calls := d.pass.last(); calls != 2 {
				t.Errorf("the app was asked %d times, want once before the press and once for it", calls)
			}
			d.looked(t, since)
		})
	}
}

// ONE CHECK WAITS HOWEVER OFTEN IT IS ASKED FOR, and it is the last press's: whoever
// holds the integration leaves a look that is as good for the first press alone, or
// none, and the app is asked once.
func TestACheckIsMadeOnceWhoeverHoldsTheIntegrationLetsGo(t *testing.T) {
	t.Parallel()
	d := newCheckedDesk(t)
	n, other := d.node(t), d.node(t)
	_, release, held, err := other.runner.Hold(t.Context(), "desk")
	if err != nil || !held {
		t.Fatalf("the premise is wrong: held %t, %v", held, err)
	}
	n.check(t)
	if err := d.status.RecordPass(t.Context(), integration.State{Kind: "desk", LastAttemptAt: d.clock()}); err != nil {
		t.Fatal(err)
	}
	d.later(10 * time.Second)
	since := n.check(t)
	if on := n.setup.ChecksOnTheirWay(); on != 1 {
		t.Errorf("%d checks wait for the desk", on)
	}
	d.met()
	if _, calls := d.pass.last(); calls != 0 {
		t.Errorf("the app was asked %d times while another writer held the desk", calls)
	}
	release()
	n.setup.ChecksEnded()
	if _, calls := d.pass.last(); calls != 1 {
		t.Errorf("the app was asked %d times, want once", calls)
	}
	d.looked(t, since)
}

// A NODE THAT STOPS HANDS ITS CHECK ON: the pass is cut off and says nothing of the
// app, the integration is free and due at once, and no check begins.
func TestACheckTheNodesStopCutsOffIsLeftToTheLoop(t *testing.T) {
	t.Parallel()
	d := newCheckedDesk(t)
	n := d.node(t)
	n.check(t)
	n.setup.ChecksEnded()
	before, _ := d.status.get("desk")
	if before.NextAttemptAt.IsZero() {
		t.Fatal("the premise is wrong: the desk is due already")
	}

	d.pass.release, d.pass.watchCtx = make(chan struct{}), make(chan error, 1)
	d.later(time.Minute)
	n.check(t)
	d.begun(2)
	n.setup.Stop(t.Context())
	if cut := <-d.pass.watchCtx; !errors.Is(cut, context.Canceled) {
		t.Errorf("the pass ended on %v, want to be cut off", cut)
	}
	after, _ := d.status.get("desk")
	if !after.LastAttemptAt.Equal(before.LastAttemptAt) || after.LastError != "" || !after.NextAttemptAt.IsZero() {
		t.Errorf("the status says %+v, want the look before it, due at once", after)
	}
	if _, release, held, err := n.runner.Hold(t.Context(), "desk"); err != nil || !held {
		t.Errorf("the desk is still held (%v)", err)
	} else {
		release()
	}
	res := httptest.NewRecorder()
	n.mux.ServeHTTP(res, d.as(request(http.MethodPost, "/setup/integrations/desk/check", `{}`, nil)))
	if _, calls := d.pass.last(); res.Code != http.StatusServiceUnavailable || res.Header().Get("Retry-After") == "" || calls != 2 {
		t.Errorf("a node that stopped answers a check with %d after %d looks: %s", res.Code, calls, res.Body)
	}
}

// A STATUS NOBODY CAN READ ENDS NO CHECK, so none begins over one.
func TestNoCheckBeginsOverAStatusThatCannotBeRead(t *testing.T) {
	t.Parallel()
	d := newCheckedDesk(t)
	n := d.node(t)
	d.status.loadErr = errors.New("the store did not answer")
	res := httptest.NewRecorder()
	n.mux.ServeHTTP(res, d.as(request(http.MethodPost, "/setup/integrations/desk/check", `{}`, nil)))
	n.setup.ChecksEnded()
	if _, calls := d.pass.last(); res.Code != http.StatusServiceUnavailable || calls != 0 {
		t.Errorf("it answers %d after %d looks: %s", res.Code, calls, res.Body)
	}
}

// THE PAGE FOLLOWS A CHECK FOR AS LONG AS ONE MAY TAKE, exactly: a page that gave up
// first said that nothing came of a check the engine went on to finish.
func TestTheDashboardFollowsACheckToItsEnd(t *testing.T) {
	t.Parallel()
	raw, err := clientsource.Scalar(clientsource.Tree(t), "CHECK_BOUND_MS")
	if err != nil {
		t.Fatal(err)
	}
	ms, err := strconv.ParseInt(raw, 0, 64)
	if err != nil {
		t.Fatalf("CHECK_BOUND_MS = %q is not a number: %v", raw, err)
	}
	if bound := time.Duration(ms) * time.Millisecond; bound != setupapi.CheckBound {
		t.Errorf("the dashboard follows a check for %s, and one takes %s at most", bound, setupapi.CheckBound)
	}
}
