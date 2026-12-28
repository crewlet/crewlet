package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/api/webhooks"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/redeliver"
	"github.com/crewlet/crewlet/internal/setup"
)

// THE EDGE'S WORK STOPS WHEN TOLD, and a draining node starts none: a
// redelivery asked into a draining edge fails, and a vendor may count it toward
// switching the hook off.
func TestTheWebhookEdgeStopsWhenToldAndADrainingNodeStartsNone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmemory.NewFleet()
		e := &Engine{backends: &Backends{Fleet: fleet}}
		e.StartWebhookEdge(t.Context(), neverReady)
		synctest.Wait()
		if rec, err := fleet.EdgeServing(t.Context()); err != nil || rec.StoredAt.IsZero() {
			t.Fatalf("the serving edge did not beat: %+v, %v", rec, err)
		}
		e.stopWebhookEdge()
		select {
		case <-e.edge.done:
		default:
			t.Fatal("stopWebhookEdge returned with the edge's work still running")
		}

		draining := coordmemory.NewFleet()
		d := &Engine{backends: &Backends{Fleet: draining}}
		d.shuttingDown.Store(true)
		d.StartWebhookEdge(t.Context(), neverReady)
		synctest.Wait()
		if rec, _ := draining.EdgeServing(t.Context()); !rec.StoredAt.IsZero() {
			t.Fatalf("a draining node reported its edge serving at %v", rec.StoredAt)
		}
	})
}

// onDeliveryClock is a fleet whose delivery memory stamps on a clock the case
// sets with the func it returns.
func onDeliveryClock(at time.Time) (*coordmemory.Fleet, func(time.Time)) {
	var registry atomic.Int64
	registry.Store(at.UnixNano())
	fleet := coordmemory.NewFleet()
	fleet.Clock = func() time.Time { return time.Unix(0, registry.Load()).UTC() }
	return fleet, func(at time.Time) { registry.Store(at.UnixNano()) }
}

// A SLACK APP QUIET SINCE THE EDGE CAME BACK IS REPORTED, as events Slack may
// have switched off; an app that took an event since is not.
func TestASlackAppQuietSinceTheEdgeWasAwayIsReported(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	away := time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC)
	back := away.Add(2 * time.Hour)
	fleet, set := onDeliveryClock(back)
	company := &Company{}
	e := &Engine{backends: &Backends{Fleet: fleet}}
	e.epoch.current.Store(company)
	e.hooks.built = company
	e.hooks.material = webhooks.Secrets{Slack: map[string]string{"ceo": "s1", "sre": "s2"}}

	if got := e.slackDeliveriesMissed(ctx); got != nil {
		t.Fatalf("with no absence recorded, reported %+v", got)
	}
	for _, at := range []time.Time{away, back} {
		set(at)
		if err := redeliver.Beat(ctx, fleet); err != nil {
			t.Fatal(err)
		}
	}
	set(back.Add(time.Minute))
	if err := fleet.RememberDelivery(ctx, redeliver.AppKey("slack", "sre")); err != nil {
		t.Fatal(err)
	}
	set(back.Add(time.Hour))
	got := e.slackDeliveriesMissed(ctx)
	if len(got) != 1 || got[0].Kind != integration.FindingDeliveriesMissed ||
		!slices.Equal(got[0].Subjects, []string{"ceo"}) {
		t.Fatalf("reported %+v, want one deliveries_missed naming ceo", got)
	}
}

// edgeFleet is embedded under a name of its own, since a fleet has a method Fleet.
type edgeFleet = coord.Fleet

// edgeless is a fleet whose record of its edge can't be read.
type edgeless struct{ edgeFleet }

func (edgeless) EdgeServing(context.Context) (coord.EdgeRecord, error) {
	return coord.EdgeRecord{}, errors.New("broker unreachable")
}

// A CONNECTION'S PASS SAYS WHICH OF ITS ADDRESSES HEARD NOTHING since no node was there for as
// long as the module's app bears it, and a memory that can't be read costs the pass nothing
// else: what it says is advice.
func TestAModulesQuietAddressIsReported(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	fleet, ok := e.backends.Fleet.(*coordmemory.Fleet)
	if !ok {
		t.Fatalf("the fleet is a %T", e.backends.Fleet)
	}
	away := time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC)
	now := away
	fleet.Clock = func() time.Time { return now }
	const steps = "    - Under **Webhooks**, add the address with the signing secret.\n"
	runs(t, e, `integrations: {desk: {settings: {url: "`+deskServer(t)+`", key: "${DESK_KEY}"}}}`+"\n",
		strings.Replace(moduletest.Desk, steps, steps+"  gives_up: {after: 2h, remedy: Switch the webhook on.}\n", 1))
	pass, _ := e.connectionPass("desk")
	sink, err := e.SetupSink(testParty)
	if err != nil {
		t.Fatal(err)
	}
	run := func() []integration.Finding {
		t.Helper()
		findings, err := pass.Run(t.Context(), setup.PassInput{Sink: sink, By: testParty, WebhookBase: "https://crewlet.example.com"})
		if err != nil {
			t.Fatal(err)
		}
		return findings
	}
	for _, at := range []time.Time{away, away.Add(3 * time.Hour)} {
		if now = at; len(run()) > 0 {
			t.Errorf("before the absence is recorded the row says %+v", run())
		}
		if err := redeliver.Beat(t.Context(), fleet); err != nil {
			t.Fatal(err)
		}
	}
	if got := run(); len(got) != 1 || got[0].Kind != integration.FindingDeliveriesMissed || got[0].Subject != "integrations.desk" ||
		got[0].Remedy != "Switch the webhook on" {
		t.Errorf("with nothing since three hours away the row says %+v", got)
	}
	e.backends.Fleet = edgeless{fleet}
	if got := run(); len(got) > 0 {
		t.Errorf("with a memory that can't be read the row says %+v", got)
	}
}

func neverReady(context.Context) bool { return false }

// THE CATCH-UP WAITS FOR THE NODE'S OWN READINESS VERDICT, while the
// heartbeat starts with the listeners: a redelivery asked before the node is
// routable fails, and a vendor may count it toward switching the hook off.
func TestTheCatchUpStartsOnceTheNodeIsReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmemory.NewFleet()
		e := &Engine{backends: &Backends{Fleet: fleet}}
		var rounds atomic.Int32
		e.edge.targets = func(context.Context) []redeliver.Target {
			rounds.Add(1)
			return nil
		}
		var ready atomic.Bool
		e.StartWebhookEdge(t.Context(), func(context.Context) bool { return ready.Load() })
		defer e.stopWebhookEdge()
		time.Sleep(time.Minute)
		synctest.Wait()
		if rec, _ := fleet.EdgeServing(t.Context()); rec.StoredAt.IsZero() || rounds.Load() != 0 {
			t.Fatalf("before the node was ready the edge beat at %v and %d rounds ran, want a beat and none",
				rec.StoredAt, rounds.Load())
		}
		ready.Store(true)
		time.Sleep(readyPoll)
		synctest.Wait()
		if got := rounds.Load(); got != 1 {
			t.Fatalf("once the node was ready %d rounds ran, want the first", got)
		}
	})
}

// THE CATCH-UP ASKS FOR NOTHING where no company is active.
func TestWithNoCompanyThereIsNothingToCatchUpOn(t *testing.T) {
	t.Parallel()
	e := &Engine{backends: &Backends{Fleet: coordmemory.NewFleet()}, webhookBase: "https://hooks.example.com"}
	if got := e.catchUpTargets(t.Context()); got != nil {
		t.Errorf("with no active company, the targets were %v", got)
	}
}
