package engine

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// deskFile is the desk whose tickets say who wrote them, whose project they are in and
// which they are, and which knows a person by an account.
var deskFile = strings.NewReplacer(
	`      for: {agent: "{company.triage}"}
      by: nobody
      about: ticket.id
`, `      for:
        - {project: ticket.project, because: It is in your unit's project}
        - {agent: "{company.triage}", because: Nobody owns it, otherwise: true}
      by: ticket.author
      about: ticket.id
      work: {id: ticket.id, key: ticket.key, project: ticket.project}
`, "\nwebhook:\n", `
people: {label: Desk user ID, ignore_case: true, mention: "@{id}"}

webhook:
`).Replace(moduletest.Desk)

const deskTicket = `{"type": "ticket", "ticket": {"id": 7, "key": "HELP-7", "project": "help", "author": "u-1"}}`

// supported is a company whose support unit has the desk's project under lead, and a
// person with account at the desk.
func supported(lead, account string) string {
	return "units: [{name: Support, id: support, lead: " + lead + ", project: HELP, " +
		"roles: [{name: Ada, handle: ada}, {name: Sam, handle: sam}]}]\n" +
		"roles: [{name: Kim, handle: kim, kind: human, contact: {accounts: {desk: " + account + "}}}]\n" +
		"integrations: {desk: {}}\n"
}

// A CONNECTION KNOWS THE COMPANY OF TODAY: a revision that moves a unit's lead, or gives
// a person another account, reaches the events of a connection that it leaves alone.
func TestAConnectionKnowsTheCompanyOfToday(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	e.notify.accounts = notify.Accounts{} // read, and no agent has one
	q := memory.New()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	svc, err := notify.New(notify.Options{Queue: q, Registry: e.Registry})
	if err != nil {
		t.Fatal(err)
	}
	e.notify.service = svc
	runs(t, e, supported("ada", "U-1"), deskFile)
	woken := map[string]string{} // who, and by whom
	for _, handle := range []string{"ada", "sam"} {
		o := e.Company().Org
		id, ok := o.AgentIDFor(o.AgentSeatByHandle(handle))
		if !ok {
			t.Fatalf("no agent %s", handle)
		}
		if err := q.Subscribe(t.Context(), topics.AgentInbox(id), "collect-"+handle,
			func(_ context.Context, ev *events.Event) queue.Result {
				if n, ok := events.DataAs[*types.ExternalNotification](ev); ok {
					woken[handle] = n.SenderName
				}
				return queue.Ack()
			}); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []struct{ when, lead, account, by string }{
		{"at first", "ada", "U-1", "Kim"},
		{"with another lead", "sam", "U-1", "Kim"},
		{"with another account", "sam", "U-2", ""},
	} {
		runs(t, e, supported(step.lead, step.account), deskFile)
		e.refreshParties(t.Context(), e.Company())
		e.reconcileModules(t.Context(), e.Company())
		clear(woken)
		ev := events.New(types.RawWebhook{BodyRaw: []byte(deskTicket)}, events.TraceContext{})
		ev.Source, ev.Timestamp = "desk", time.Now().UTC()
		if got := svc.Handle(t.Context(), ev); got.Outcome != queue.OutcomeAck {
			t.Fatalf("%s the ticket is answered %+v", step.when, got)
		}
		if by, ok := woken[step.lead]; len(woken) != 1 || !ok || by != step.by {
			t.Errorf("%s a ticket wakes, by its writer's name, %q; want %s by %q", step.when, woken, step.lead, step.by)
		}
	}
}

// A CONNECTED APP'S WAKE IS ON THE ITEM ITS FILE NAMES, on every record of the turn, by
// the connection it came by; and by a node whose company has that connection no more.
func TestAConnectedAppsWakeIsOnItsItem(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	runs(t, e, strings.Replace(supported("ada", "U-1"), "{desk: {}}", "{desk_eu: {module: desk}}", 1), deskFile)
	reg := partyRegistry(e.Company().Org, e.LookupSecret)
	reg.SetAccounts(nil) // read, and nobody has one
	routed, err := parserOf(t, e).Parse(t.Context(), types.RawWebhook{BodyRaw: []byte(deskTicket)}, reg)
	if err != nil || len(routed) != 1 {
		t.Fatalf("the ticket is routed to %+v, %v", routed, err)
	}
	start, summary, done := turnRecords(t, events.New(types.ExternalNotification{
		NotificationSource: routed[0].Source, SourceEventType: routed[0].EventType,
		Metadata: routed[0].Metadata,
	}, events.TraceContext{}))
	charged(t, types.WorkItem{Backend: "desk_eu", ID: "7", Key: "desk_eu/HELP-7", Project: "help"},
		types.BasisTrigger, start, summary, done)
}

// NO CONNECTION HAS A NAME OF THE ENGINE'S OWN: its events and its items would be taken
// for the engine's, whose senders are the company's own handles, and those of one called
// email for emails, which start work that asks nobody ([types.InEmail]).
func TestNoConnectionHasANameOfTheEnginesOwn(t *testing.T) {
	t.Parallel()
	own := append(declaredInboundSources(), firstPartySources...)
	for source := range workItemNamers {
		own = append(own, source)
	}
	own = append(own, string(types.WorkWorklet), types.EmailSource)
	for _, name := range own {
		if config.IsConnectionName(name) {
			t.Errorf("a connection may be called %q", name)
		}
	}
	if !config.IsConnectionName("desk") || !slices.Contains(own, "work") {
		t.Errorf("the names asked about are %q", own)
	}
}

// WHETHER THE COMPANY HAS A CONNECTION IS ASKED OF THE COMPANY OF TODAY, for the item a
// change names: a seat's tools outlive the revision they were made in.
func TestAConnectionIsAskedOfTheCompanyOfToday(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "integrations: {desk: {}}\n")
	connected := e.hasConnection
	if !connected("desk") || connected("desk_eu") || connected("jira") {
		t.Error("the company is not connected to its desk alone")
	}
	runs(t, e, "", moduletest.Desk)
	if connected("desk") {
		t.Error("a connection that is gone is still there")
	}
}
