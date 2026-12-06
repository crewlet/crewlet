package engine

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/api/webhooks"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/gitlab"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/redeliver"
)

// A GITLAB RESEND IS AN ASK: GitLab logs it as a fresh event under the same
// delivery id, so every event of an id but its oldest counts toward MaxAsks.
func TestAGitLabResendCountsAsAnAskOfItsDelivery(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC)
	event := func(id int64, delivery, status string, after time.Duration) gitlab.HookEvent {
		return gitlab.HookEvent{ID: id, ResponseStatus: status, CreatedAt: at.Add(after),
			RequestHeaders: map[string]string{"Webhook-Id": delivery}}
	}
	events := []gitlab.HookEvent{
		event(4, "a", "internal error", 3*time.Hour),
		event(3, "a", "503", 2*time.Hour),
		event(2, "b", "502", time.Hour),
		event(1, "a", "500", 0),
	}
	got := redeliver.Pending("gitlab", gitlabAttempts(events))
	want := []redeliver.Failure{
		{Key: redeliver.DeliveryKey("gitlab", "a"), Attempt: 4, At: at.Add(3 * time.Hour), Asked: 2},
		{Key: redeliver.DeliveryKey("gitlab", "b"), Attempt: 2, At: at.Add(time.Hour), Asked: 0},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("pending = %+v, want %+v", got, want)
	}
}

// THE EDGE'S WORK STOPS WHEN TOLD, and a draining node starts none: a
// redelivery asked into a draining edge fails, and GitLab counts it toward
// switching the hook off.
func TestTheWebhookEdgeStopsWhenToldAndADrainingNodeStartsNone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmemory.NewFleet()
		e := &Engine{backends: &Backends{Fleet: fleet}}
		e.StartWebhookEdge(t.Context())
		synctest.Wait()
		if rec, err := fleet.EdgeServing(t.Context()); err != nil || rec.ServedAt.IsZero() {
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
		d.StartWebhookEdge(t.Context())
		synctest.Wait()
		if rec, _ := draining.EdgeServing(t.Context()); !rec.ServedAt.IsZero() {
			t.Fatalf("a draining node reported its edge serving at %v", rec.ServedAt)
		}
	})
}

// A SLACK APP QUIET SINCE THE EDGE CAME BACK IS REPORTED, as events Slack may
// have switched off; an app that took an event since is not.
func TestASlackAppQuietSinceTheEdgeWasAwayIsReported(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fleet := coordmemory.NewFleet()
	company := &Company{}
	e := &Engine{backends: &Backends{Fleet: fleet}}
	e.epoch.current.Store(company)
	e.hooks.built = company
	e.hooks.material = webhooks.Secrets{Slack: map[string]string{"ceo": "s1", "sre": "s2"}}

	away := time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC)
	back := away.Add(2 * time.Hour)
	if got := e.slackDeliveriesMissed(ctx, back); got != nil {
		t.Fatalf("with no absence recorded, reported %+v", got)
	}
	for _, at := range []time.Time{away, back} {
		if err := redeliver.Beat(ctx, fleet, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := fleet.RememberDelivery(ctx, redeliver.AppKey("slack", "sre"), back.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got := e.slackDeliveriesMissed(ctx, back.Add(time.Hour))
	if len(got) != 1 || got[0].Kind != integration.FindingDeliveriesMissed ||
		!slices.Equal(got[0].Subjects, []string{"ceo"}) {
		t.Fatalf("reported %+v, want one deliveries_missed naming ceo", got)
	}
}

// A HOOK SWITCHED BACK ON IS REPORTED BY THE PASS, whoever woke it, for as
// long as GitLab keeps the failures that switched it off: a catch-up wakes
// hooks outside any pass.
func TestAHookAWakeSwitchedBackOnIsReportedForGitLabsWindow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := &Engine{backends: &Backends{Fleet: coordmemory.NewFleet()}}
	woken := gitlab.HookRef{Group: 7, ID: 41}
	quiet := gitlab.HookRef{Project: "acme/api", ID: 42}
	at := time.Date(2026, 3, 14, 0, 0, 0, 0, time.UTC)
	e.noteHookWoken(ctx, woken, at)

	got := e.gitlabWokenFindings(ctx, []gitlab.HookRef{woken, quiet}, at.Add(time.Hour))
	if len(got) != 1 || got[0].Kind != integration.FindingDeliveriesMissed || got[0].Subject != woken.String() {
		t.Fatalf("reported %+v, want one deliveries_missed for %s", got, woken)
	}
	if late := e.gitlabWokenFindings(ctx, []gitlab.HookRef{woken}, at.Add(gitlab.EventHorizon)); late != nil {
		t.Fatalf("past GitLab's window, reported %+v", late)
	}
}
