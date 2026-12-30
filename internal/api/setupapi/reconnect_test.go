package setupapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/configapi"
	"github.com/crewlet/crewlet/internal/api/setupapi"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/provision"
	"github.com/crewlet/crewlet/internal/setup"
)

// loopedDesk is a company at work on a desk that the reconcile loop looks at, both on one fleet's
// statuses, as a node has them.
type loopedDesk struct {
	*surface
	runner  *setup.Runner
	status  *integration.CoordStore
	pass    *recordingPass
	loop    *integration.Worker
	now     time.Time
	entered chan struct{}
	end     chan error
	torn    int
	// setUp is whether what the loop's look sets up at the app is there.
	setUp bool
}

// Reconcile sets up what the app is to hold, with nothing to report.
func (d *loopedDesk) Kind() integration.Kind { return "desk" }
func (d *loopedDesk) Reconcile(context.Context) ([]integration.Finding, error) {
	d.setUp = true
	return nil, nil
}

// Disconnect is the engine's: what the app holds, for as long as the case says, and then the block.
func (d *loopedDesk) Disconnect(ctx context.Context, req integration.TeardownRequest) (provision.Removed, error) {
	d.torn++
	d.setUp = false
	if d.entered != nil {
		d.entered <- struct{}{}
		if err := <-d.end; err != nil {
			return provision.Removed{}, err
		}
	}
	_, err := d.config.Disconnect(ctx, configapi.DisconnectRequest{Kind: "desk", Summary: "disconnect desk", By: req.By,
		Still: req.Still})
	return provision.Removed{}, err
}

func newLoopedDesk(t *testing.T) *loopedDesk {
	t.Helper()
	d := &loopedDesk{surface: workingAtDesk(t), now: pinned}
	fleet := coordmemory.NewFleet()
	d.statuses.Statuses = fleet
	store, err := integration.NewCoordStore(fleet)
	if err != nil {
		t.Fatal(err)
	}
	d.status, d.pass = store, &recordingPass{}
	d.runner = setup.NewRunner([]setup.Pass{d.pass}, nil, func() time.Time { return pinned })
	d.setup = newService(t, setupapi.Options{Config: d.config, Secrets: d.vault, Access: d.access, Resolve: d.vault.get,
		Passes: d.runner, Status: store, Now: func() time.Time { return pinned },
		Sink: func(by iam.Actor) (provision.TokenSink, error) {
			return provision.NewSecretStoreSink(sinkStore{d.vault}, authorOf(by)), nil
		},
		WebhookBase: d.webhookBase, WebhookBaseKey: d.webhookBaseKey})
	d.mux = http.NewServeMux()
	mount(t, d.mux, d.setup, d.config)
	d.loop, err = integration.New(integration.Options{Store: store, Guard: integration.Guard(d.runner.Hold),
		Connections: func([]integration.State) []integration.Registration {
			return []integration.Registration{{Reconciler: d, Disconnector: d}}
		},
		Now: func() time.Time { return d.now }})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// asks sends a disconnect and expects its answer.
func (d *loopedDesk) asks(t *testing.T, body string, want int) {
	t.Helper()
	if res := d.do(t, http.MethodDelete, "/setup/integrations/desk", body, nil); res.Code != want {
		t.Fatalf("disconnect %s = %d: %s", body, res.Code, res.Body)
	}
}

// later is the loop's next look, once whatever the row waits for has passed.
func (d *loopedDesk) later(t *testing.T) {
	t.Helper()
	d.now = d.now.Add(time.Hour)
	d.loop.Tick(t.Context())
}

// stands fails the case unless the desk is connected and nobody is taking it away.
func (d *loopedDesk) stands(t *testing.T, when string, torn int) {
	t.Helper()
	var doc struct {
		Integrations map[string]json.RawMessage `json:"integrations"`
	}
	rev := d.activeCompany(t)
	raw, err := json.Marshal(rev)
	if err == nil {
		err = json.Unmarshal(raw, &doc)
	}
	if err != nil {
		t.Fatal(err)
	}
	if doc.Integrations["desk"] == nil {
		t.Errorf("%s, the new connection is gone", when)
	}
	if d.torn != torn {
		t.Errorf("%s, the app was asked %d times to take what is there away, want %d", when, d.torn, torn)
	}
}

// A TEARDOWN TAKES AWAY ONLY THE CONNECTION IT WAS ASKED FOR: one made after a forced disconnect
// stays, however it was made and whatever pass held the integration meanwhile.
func TestAConnectionMadeAfterAForcedDisconnectStays(t *testing.T) {
	t.Parallel()
	block := `{"integrations": {"desk": {"module": "desk", "settings": {"url": "https://desk.example.com", "key": "${MODULE_DESK__KEY}"}}}}`
	for by, again := range map[string]func(*testing.T, *loopedDesk){
		"the form": func(t *testing.T, d *loopedDesk) { d.connect(t, "desk", deskConnect) },
		"the document": func(t *testing.T, d *loopedDesk) {
			res := d.do(t, http.MethodPatch, "/config", block, map[string]string{
				"Content-Type": "application/merge-patch+json", "X-Summary": "connect the desk"})
			if res.Code >= 300 {
				t.Fatalf("connecting it again = %d: %s", res.Code, res.Body)
			}
		},
	} {
		t.Run("a pass holds it, by "+by, func(t *testing.T) {
			t.Parallel()
			d := newLoopedDesk(t)
			d.asks(t, `{}`, http.StatusAccepted)
			_, release, held, err := d.runner.Hold(t.Context(), "desk")
			if err != nil || !held {
				t.Fatalf("held %t, %v", held, err)
			}
			d.asks(t, `{"force": true}`, http.StatusOK)
			again(t, d)
			release()
			d.later(t)
			d.stands(t, "at the next look", 0)
		})
		for how, ends := range map[string]error{"fails": errors.New("the app is away"), "succeeds": nil} {
			t.Run("a teardown that "+how+" ends after it, by "+by, func(t *testing.T) {
				t.Parallel()
				d := newLoopedDesk(t)
				d.entered, d.end = make(chan struct{}), make(chan error)
				d.asks(t, `{}`, http.StatusAccepted)
				looked := make(chan struct{})
				go func() { defer close(looked); d.loop.Tick(t.Context()) }()
				<-d.entered
				d.asks(t, `{"force": true}`, http.StatusOK)
				again(t, d)
				d.end <- ends
				<-looked
				d.stands(t, "once the teardown ended", 1)
				// AT THE NEXT LOOK, not once a settled one is due: what the old teardown
				// took away at the app after the new connection was made is there again.
				d.entered = nil
				d.loop.Tick(t.Context())
				if !d.setUp {
					t.Error("the next look did not set the new connection up")
				}
				d.later(t)
				d.stands(t, "at the next look", 1)
			})
		}
	}
}

// A CHECK SAYS NOTHING OF A CONNECTION IT NEVER SAW: one that ends after the connection it was of is
// not the next one's status, which would read as set up and be looked at again only once settled.
func TestACheckIsNotTheNextConnectionsStatus(t *testing.T) {
	t.Parallel()
	d := newLoopedDesk(t)
	d.pass.release, d.pass.watchCtx = make(chan struct{}), make(chan error)
	checked := make(chan int)
	go func() { checked <- d.do(t, http.MethodPost, "/setup/integrations/desk/check", `{}`, nil).Code }()
	for {
		if _, calls := d.pass.last(); calls == 1 {
			break
		}
		runtime.Gosched()
	}
	d.asks(t, `{"force": true}`, http.StatusOK)
	d.connect(t, "desk", deskConnect)
	close(d.pass.release)
	if err := <-d.pass.watchCtx; err != nil {
		t.Fatal(err)
	}
	if code := <-checked; code >= 300 {
		t.Errorf("the check answers %d", code)
	}
	if state, found, err := d.status.LoadIntegration(t.Context(), "desk"); err != nil || found {
		t.Errorf("the next connection's status is the check's: %+v (%v)", state, err)
	}
	d.loop.Tick(t.Context())
	if state, found, err := d.status.LoadIntegration(t.Context(), "desk"); err != nil || !found || !d.setUp {
		t.Errorf("the next look recorded %+v (%v), set up: %t", state, err, d.setUp)
	}
}

// keptStatuses is a store that does not answer.
type keptStatuses struct{ configapi.Statuses }

func (keptStatuses) DeleteIntegrationStatus(context.Context, string) error {
	return errors.New("the store did not answer")
}

// THE FORM SAYS SO WHERE A CONNECTION WAS NOT MADE over what is recorded of an earlier one, and names
// the key it sealed first, which sending the form again goes on with.
func TestTheFormSaysAConnectionWasNotMadeOverAnotherOnesStatus(t *testing.T) {
	t.Parallel()
	d := newLoopedDesk(t)
	d.asks(t, `{"force": true}`, http.StatusOK)
	d.statuses.Statuses = keptStatuses{}
	before := d.active(t).ID
	res := d.do(t, http.MethodPost, "/setup/integrations/desk/inputs", deskConnect, nil)
	body := decode(t, res)
	detail, _ := body["detail"].(string)
	sealed, _ := body["wrote_secrets"].([]any)
	if res.Code != http.StatusServiceUnavailable || res.Header().Get("Retry-After") == "" ||
		!strings.Contains(detail, "it was not connected") || !slices.Contains(sealed, any("MODULE_DESK__KEY")) {
		t.Errorf("connecting answers %d %s", res.Code, res.Body)
	}
	if now := d.active(t).ID; now != before {
		t.Errorf("the fleet runs %s, want %s", now, before)
	}
	// THE KEY STAYS SEALED, and the same form sent again connects.
	if got, _ := d.vault.get("MODULE_DESK__KEY"); got != "sk-1" {
		t.Errorf("the key it sealed is %q", got)
	}
	d.statuses.Statuses = coordmemory.NewFleet()
	d.connect(t, "desk", deskConnect)
}
