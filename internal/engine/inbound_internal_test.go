package engine

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// A FIRST START THAT FAILS LEAVES NOTHING BEHIND. The refused apply is retried,
// and the retry starts the edge from nothing: a service left registered would
// make the retry reconcile a subscription that does not exist.
func TestAFailedFirstInboundStartIsTakenDownForTheRetry(t *testing.T) {
	t.Parallel()
	e, q := engineOn(t)
	c := companyFor(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
roles:
  - name: CEO
    handle: ceo
`)
	// A broker that refuses the subscription is what fails a start.
	if err := q.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	err := e.startInbound(t.Context(), c)
	if err == nil {
		t.Fatal("an inbound edge started on a broker that refuses subscriptions")
	}
	if !strings.Contains(err.Error(), "inbound edge") {
		t.Errorf("the refusal %q does not say what failed to start", err)
	}
	if e.inboundStarted() {
		t.Error("a failed start left a service registered, so the retry would " +
			"reconcile a subscription that does not exist")
	}

	if err := q.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := e.startInbound(t.Context(), c); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if !e.inboundStarted() {
		t.Error("the retry on a healthy broker started no inbound edge")
	}
}

// A FIRST COMPANY REFUSED OVER ITS INBOUND MAIL LEAVES NO NATIVE HALVES UP, and the next one
// is served as it says. They are built once, for the company that starts them.
//
// Mutation: start the halves before the broker was asked for the inbound edge's mailbox,
// and the next company's Gitlet waits for a restart of the node.
func TestAFirstCompanyRefusedOverItsInboundMailLeavesNoHalves(t *testing.T) {
	t.Parallel()
	b, back, broker := refusingBackends(t)
	brokertest.GitletCacheIn(&b.Gitlet)
	hosting := parseWakesCompany(t, wakesCompany+"code:\n  backend: gitlet\n")
	RequireNodeGit(t, b, hosting)
	e, err := New(brokertest.GitletMemoryIn(t.Context()), Options{Bootstrap: b, Backends: back})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })

	broker.refuses(topics.NotificationsInbound)
	_, applied, err := e.Apply(t.Context(), parseWakesCompany(t, wakesCompany), time.Now())
	if err == nil || e.Company() != nil {
		t.Fatalf("premise: the apply is refused: %v, %v", applied, err)
	}
	if built, runs := e.runtimeBuilt(); runs || slices.Contains(applied, "native") {
		t.Errorf("the refused apply got through %v and left a runtime built with %q, want none", applied, built)
	}

	broker.refuses("")
	if _, applied, err = e.Apply(t.Context(), hosting, time.Now()); err != nil {
		t.Fatalf("Apply, once the broker answers: %v", err)
	}
	if built, _ := e.runtimeBuilt(); built != config.CodeGitlet || !slices.Contains(applied, "native") {
		t.Errorf("the next company turns Gitlet on, and its apply got through %v over a runtime built with %q, "+
			"want one built for it", applied, built)
	}
}

// A FIRST COMPANY REFUSED ONCE STILL GETS THE TRACKER'S SWEEP. The native halves that
// the refused apply brought up stay, so the one that succeeds starts none of them.
//
// Mutations: rebuild the sweep only where the same apply started the halves, and the
// tracker's repairs and the inbox sweep run nowhere on this node until it restarts;
// forget what the sweep was built over, and every later apply rebuilds it.
func TestAFirstCompanyRefusedOnceStillGetsTheTrackersSweep(t *testing.T) {
	t.Parallel()
	cfg := parseWakesCompany(t, wakesCompany)
	b, back, broker := refusingBackends(t)
	e, err := New(t.Context(), Options{Bootstrap: b, Backends: back})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })

	broker.refusesReader(topics.NotificationsInbound)
	_, applied, err := e.Apply(t.Context(), cfg, time.Now())
	if err == nil || e.Company() != nil || !slices.Contains(applied, "native") {
		t.Fatalf("premise: the apply is refused after its halves came up: %v, %v", applied, err)
	}
	if jobs := e.Maintenance().Jobs(); slices.Contains(jobs, "tracker_respread") {
		t.Fatalf("premise: the sweep was built with no company, and runs %v", jobs)
	}

	broker.refuses("")
	_, applied, err = e.Apply(t.Context(), cfg, time.Now())
	if err != nil {
		t.Fatalf("Apply, once the broker answers: %v", err)
	}
	if slices.Contains(applied, "native") || !slices.Contains(applied, "maintenance") {
		t.Errorf("the apply got through %v, want maintenance and not native: the one before "+
			"started the halves, this one rebuilt the sweep", applied)
	}
	sweep := e.Maintenance()
	for _, job := range []string{"tracker_respread", "tracker_linked_changes", "tracker_notifications"} {
		if !slices.Contains(sweep.Jobs(), job) {
			t.Errorf("the sweep runs %v, which does not include %s", sweep.Jobs(), job)
		}
	}

	if _, applied, err = e.Apply(t.Context(), cfg, time.Now()); err != nil || slices.Contains(applied, "maintenance") ||
		e.Maintenance() != sweep {
		t.Errorf("a later apply got through %v, %v, want the sweep kept as it is", applied, err)
	}
}

// THE CAP ANSWERS BEFORE THE EPOCH EXISTS: a node's first company starts the
// inbound edge before its epoch is published, and a delivery in between still
// asks for the per-seat cap, which a read off the epoch alone dereferenced as a
// company not there yet. Once the epoch is current it answers, so an apply
// that moves the cap moves it on the next notification.
func TestTheNotificationCapAnswersBeforeTheFirstEpoch(t *testing.T) {
	t.Parallel()
	e := &Engine{}
	limit := e.notificationRateLimit(companyFor(t, `
name: Acme
notification_rate_limit: 7
roles:
  - name: CEO
    handle: ceo
`))
	if got := limit(); got != 7 {
		t.Errorf("cap before the first epoch = %d, want the starting company's 7", got)
	}
	e.epoch.current.Store(companyFor(t, `
name: Acme
notification_rate_limit: 9
roles:
  - name: CEO
    handle: ceo
`))
	if got := limit(); got != 9 {
		t.Errorf("cap once an epoch is current = %d, want the epoch's 9", got)
	}
}
