package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue/memory"
)

// deskAgents are two agents for a connection's events to wake.
const deskAgents = "roles: [{name: Ada, handle: ada}, {name: Sam, handle: sam}]\n"

// routing gives e an inbound edge with nothing on it yet, and reconciles it to
// the company e runs.
func routing(t *testing.T, e *Engine) *notify.Service {
	t.Helper()
	svc, err := notify.New(notify.Options{Queue: memory.New(), Registry: e.Registry})
	if err != nil {
		t.Fatal(err)
	}
	e.notify.service = svc
	e.reconcileModules(t.Context(), e.Company())
	return svc
}

// parserOf is the one parser of a connection e's company has.
func parserOf(t *testing.T, e *Engine) notify.Parser {
	t.Helper()
	parsers, prompts := e.moduleParsers(t.Context(), e.Company())
	if len(parsers) != 1 || len(prompts) != 1 {
		t.Fatalf("the company's connection has %d parsers and %d prompts, want one of each", len(parsers), len(prompts))
	}
	return parsers[0]
}

// A NODE ROUTES THE CONNECTIONS ITS COMPANY HAS AND NO OTHER: one connected
// after the start is routed, one removed is not, an installed module nobody
// connected never was, and one a refused revision brought goes with the next.
func TestANodeRoutesTheConnectionsItsCompanyHas(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "integrations: {desk_eu: {module: desk}}\n")
	routing(t, e)
	routes := func(when string, want ...string) {
		t.Helper()
		if got := e.RoutedSources(); !slices.Equal(got, want) {
			t.Errorf("%s the node routes %q, want %q", when, got, want)
		}
	}
	routes("at first", "desk_eu")

	runs(t, e, "integrations: {desk: {}, desk_eu: {module: desk}}\n", moduletest.Desk)
	e.reconcileModules(t.Context(), e.Company())
	routes("with another connection", "desk", "desk_eu")

	served := e.Company()
	runs(t, e, "integrations: {desk: {}, desk_us: {module: desk}}\n", moduletest.Desk)
	refused := e.Company()
	e.epoch.current.Store(served)
	e.reconcileModules(t.Context(), refused)
	routes("for a revision refused after this", "desk", "desk_us")

	runs(t, e, "", moduletest.Desk)
	e.reconcileModules(t.Context(), e.Company())
	routes("with the connections gone")
}

// A module that takes no deliveries is no source, and the company runs.
func TestAModuleWithNoWebhookRoutesNothing(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	runs(t, e, "integrations: {desk: {}}\n", moduletest.Silent())
	routing(t, e)
	if got := e.RoutedSources(); len(got) != 0 {
		t.Errorf("the node routes %q", got)
	}
	if got := e.VerifiableSources(); got == nil || len(got) != 0 {
		t.Errorf("the node can check deliveries of %#v, want none and not unknown", got)
	}
}

// A SETTING IS THE RUNNING COMPANY'S: who gets a ticket nobody owns is asked
// when the ticket comes, so a parser kept from an earlier revision follows.
func TestAnEventIsRoutedByTheSettingsOfToday(t *testing.T) {
	t.Parallel()
	triage := func(handle string) string {
		return deskAgents + "integrations: {desk: {settings: {triage: " + handle + "}}}\n"
	}
	e := connectedEngine(t, triage("ada"))
	parser := parserOf(t, e)
	for _, handle := range []string{"ada", "sam"} {
		runs(t, e, triage(handle), moduletest.Desk)
		reg := partyRegistry(e.Company().Org, e.LookupSecret)
		reg.SetAccounts(nil) // read, and nobody has one
		routed, err := parser.Parse(t.Context(), types.RawWebhook{
			BodyRaw: []byte(`{"type": "ticket", "ticket": {"id": 7}}`)}, reg)
		if err != nil || len(routed) != 1 || routed[0].To.Handle != handle {
			t.Errorf("a ticket nobody owns goes to %+v, %v; want %s", routed, err, handle)
		}
	}
}

// THE FLEET KNOWS ONE COPY OF AN EVENT FROM ANOTHER, as any node may read either: whom the
// first woke, the second does not.
func TestTheCopiesOfAnEventWakeAnAgentOnce(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "")
	runs(t, e, deskAgents+"integrations: {desk: {}}\n", moduletest.Apps())
	parser := parserOf(t, e)
	reg := partyRegistry(e.Company().Org, e.LookupSecret)
	reg.SetAccounts(notify.Accounts{"desk": {"ada": {IDs: []string{"u-ada"}, Name: "ada"}, "sam": {IDs: []string{"u-sam"}, Name: "sam"}}})
	woken := func(at, event string) (handles []string) {
		t.Helper()
		routed, err := parser.Parse(t.Context(), types.RawWebhook{Handle: at, Headers: map[string]string{"X-Robots-Delivery": event},
			BodyRaw: []byte(`{"type": "comment", "text": "@ada and @sam, look", "by": "u-x", "on": "7"}`)}, reg)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range routed {
			handles = append(handles, r.To.Handle)
		}
		return handles
	}
	if company, own := woken("", "e-1"), woken("ada", "e-1"); !slices.Equal(company, []string{"ada", "sam"}) || own != nil {
		t.Errorf("the company's copy wakes %q, and Ada's after it %q", company, own)
	}
	if own, company := woken("ada", "e-2"), woken("", "e-2"); !slices.Equal(own, []string{"ada"}) || !slices.Equal(company, []string{"sam"}) {
		t.Errorf("Ada's copy wakes %q, and the company's after it %q", own, company)
	}
}

// A CONNECTION IS VERIFIABLE ONCE ITS SECRET COULD CHECK A DELIVERY, and one
// too weak to check with is none.
func TestAConnectionIsVerifiableOnceItsSecretChecks(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "integrations: {desk: {}, desk_eu: {module: desk}}\n")
	can := func(when string, want ...string) {
		t.Helper()
		if got := e.VerifiableSources(); !slices.Equal(got, want) {
			t.Errorf("%s the node can check deliveries of %q, want %q", when, got, want)
		}
	}
	seal := func(name, value string) {
		t.Helper()
		sink, err := e.SetupSink(testParty)
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(sink.Record(t.Context(), name, value), sink.Flush(t.Context())); err != nil {
			t.Fatal(err)
		}
		e.refreshSecrets(t.Context())
	}
	can("with no secret")
	seal("CONNECTION_DESK_EU__DESK__SIGNING_SECRET", "s-1")
	can("with one connection's", "desk_eu")

	const proof = "    kind: hmac\n    header: X-Desk-Signature\n    hash: sha256\n    value: \"{hex}\"\n" +
		"    signs: \"{body}\"\n    secret: \"{company.signing_secret}\"\n"
	perAgent := strings.NewReplacer(
		"    signing_secret: {secret: true, make: token}\n", "",
		proof, "    kind: token\n    header: X-Desk-Token\n    secret: \"{agent.token}\"\n",
		"webhook:\n", "webhook:\n  address: agent\n").Replace(moduletest.Desk)
	runs(t, e, deskAgents+"integrations: {desk: {}}\n", perAgent)
	can("with no agent's")
	seal("MODULE_DESK__TOKEN__SAM", "guess")
	can("with an agent's token anybody could guess")
	seal("MODULE_DESK__TOKEN__SAM", strings.Repeat("0123456789", 4))
	can("with one agent's of two", "desk")

	// BOTH ADDRESSES: either's secret will do.
	runs(t, e, deskAgents+"integrations: {desk: {}}\n", moduletest.Apps())
	can("with neither address's")
	seal("MODULE_DESK__HOOK__SAM", "s-2")
	can("with an agent's beside a company's that is missing", "desk")
}

// THE ROUTE AND THE ENGINE SAY THE SAME OF A CONNECTION: each question the
// route asks is answered, and by the company running now.
func TestTheWebhookRouteIsAnsweredByTheRunningCompany(t *testing.T) {
	t.Parallel()
	e := connectedEngine(t, "integrations: {desk: {}}\n")
	e.webhookBase = "https://crewlet.example.com"
	m := e.WebhookModules()
	if kept, err := m.Keep(t.Context(), "desk", "", "signing_secret", "s-1"); !kept || err != nil {
		t.Fatalf("a secret a vendor brought is not kept: %v", err)
	}
	if v, ok, err := m.Place(t.Context(), "desk", "", "company.signing_secret"); v != "s-1" || !ok || err != nil {
		t.Errorf("the secret is %q, %t, %v", v, ok, err)
	}
	if got := m.Address("desk", ""); got != "https://crewlet.example.com/webhooks/desk" {
		t.Errorf("the address is %q", got)
	}
	if d, ok := m.Definition("desk"); !ok || d.Name != "desk" {
		t.Errorf("the definition is %+v, %t", d, ok)
	}
	runs(t, e, "", moduletest.Desk)
	if _, ok := m.Definition("desk"); ok {
		t.Error("a connection that is gone still takes deliveries")
	}
}

// WHAT AN EVENT LEAVES OUT IS LOOKED UP BY THE PROGRAM OF THE RUNNING COMPANY, and never for
// a parser that reads another file than it, whose events stand in another order.
func TestAnEventsWordsAreFetchedByTheRunningModule(t *testing.T) {
	const event, says = "    - when: {type: message}\n", "      text: text\n      chat: {channel: channel, message: message, thread: thread}\n\njobs"
	fetches := strings.NewReplacer(event, event+"      fetch: {by: program}\n", says, strings.Replace(says, "text: text", "text: fetched.text", 1)).Replace(moduletest.Lounge)
	answer := map[string]any{"fetched": map[string]any{"text": "Look at this."}}
	e, _ := loungeEngine(t, asktest.Program{"fetch": func(context.Context, asktest.Question) (any, error) { return answer, nil }})
	runs := func(definition string) {
		e.epoch.current.Store(loungeCompany(t, e, onLounge, definition))
		e.refreshParties(t.Context(), e.Company())
	}
	runs(fetches)
	parser := parserOf(t, e)
	parse := func() ([]notify.Routed, error) {
		return parser.Parse(t.Context(), types.RawWebhook{
			BodyRaw: []byte(`{"id":"1","type":"message","from":"u-x","channel":"C-1","message":"2.5","named":["u-ada"]}`)}, e.Registry())
	}
	if routed, err := parse(); err != nil || len(routed) != 1 || routed[0].To.Handle != "ada" || routed[0].Body != "Look at this." {
		t.Errorf("the event is routed to %+v, %v", routed, err)
	}
	answer = map[string]any{"refused": map[string]any{"said": "The channel is closed."}}
	if routed, err := parse(); err != nil || len(routed) != 1 || routed[0].Body != "" {
		t.Errorf("one the app won't tell of is routed to %+v, %v", routed, err)
	}
	runs(strings.Replace(fetches, "Somebody wrote in a channel", "Somebody spoke", 1))
	if routed, err := parse(); err == nil || !strings.Contains(err.Error(), "its module was changed just now") {
		t.Errorf("with another file running it is routed to %+v, %v", routed, err)
	}
}
