package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/module/plan"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/tools"
)

// refundCompany is a company connected to the desk that gives refunds, at the address of
// a server that fails the test when anything is sent: Ada may operate it, Bob only read it,
// nobody said what Cleo may do, and a limit asks Dana's lead before each refund.
func refundCompany(t *testing.T) (*Engine, string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("the desk was sent %s %s", r.Method, r.URL)
	}))
	t.Cleanup(srv.Close)
	settings := refundSettings(srv.URL)
	e := connectedEngine(t, settings)
	runs(t, e, settings, moduletest.Refunds())
	sink, err := e.SetupSink(testParty)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(sink.Record(t.Context(), "MODULE_DESK__TOKEN__ADA", "pat-ada"), sink.Flush(t.Context())); err != nil {
		t.Fatal(err)
	}
	if err := e.fileModuleTools(t.Context(), e.Company()); err != nil {
		t.Fatal(err)
	}
	return e, srv.URL
}

func refundSettings(url string) string {
	return fmt.Sprintf(`integrations: {desk: {settings: {url: %q, key: "${DESK_KEY}"}}}
roles:
  - {name: Ada, integrations: {desk: {enabled: true, level: operate}}}
  - {name: Bob, integrations: {desk: {enabled: true, level: read}}}
  - {name: Cleo, integrations: {desk: {enabled: true}}}
  - {name: Dana, integrations: {desk: {enabled: true, level: operate}}, mcp_limits: {desk: {tools: {refund: approve}}}}
`, url)
}

// A TOOL FROM A LEVEL ON is filed for the agents of that level and higher alone, and where
// it asks an administrator a limit of the agent's own doesn't put that to their lead.
func TestAToolThatAsksIsHadFromItsLevelOn(t *testing.T) {
	t.Parallel()
	e, _ := refundCompany(t)
	for handle, want := range map[string]bool{"ada": true, "bob": false, "cleo": false, "dana": true} {
		reg := e.ToolsFor(handle)
		entry, has := reg.Lookup("desk_refund")
		if has != want {
			t.Errorf("%s has the refund: %v, want %v", handle, has, want)
		}
		if has && (!entry.NeedsApproval || !entry.ApprovalFixed || !entry.Held) {
			t.Errorf("%s's is filed as %+v, want every call held for whom the tool names", handle, entry)
		}
		if _, reports := reg.Lookup("desk_report"); !reports {
			t.Errorf("%s has no tool that every agent has", handle)
		}
	}
}

// AN ADMINISTRATOR READS WHAT WOULD BE SENT NOW, with nothing sent and no credential shown,
// and learns when it is no longer what the agent asked for.
func TestAModulesHeldCallIsReadAsItWouldBeSent(t *testing.T) {
	t.Parallel()
	e, url := refundCompany(t)
	entry, _ := e.ToolsFor("ada").Lookup("desk_refund")
	refund := entry.Tool.(*builtin.ModuleTool)
	args := map[string]any{"ticket": "12", "note": "Sorry about that", "reason": "Charged twice."}
	turn := &turnctx.Turn{RunID: "run-1", Seat: e.Company().Org.AgentSeatByHandle("ada"), Org: e.Company().Org}
	asked, refusal := refund.PrepareHold(t.Context(), turn, args)
	if refusal != nil {
		t.Fatalf("nobody is asked: %s", refusal.Output)
	}
	run := sandbox.PendingRun{AgentHandle: "ada", TurnID: "t1", HeldCall: &sandbox.HeldCall{ID: "h1", Server: "desk",
		Raw: refund.RawName(), Tool: refund.Name(), Binding: asked.Binding, LapsesAt: sandbox.HeldLapseIn(e.FleetTime())}}
	read := func() *growth.Card {
		t.Helper()
		card, err := e.GrowthCards().Card(t.Context(), run, args)
		if err != nil || card == nil || len(card.Sends) != 1 {
			t.Fatalf("no card of one request: %+v, %v", card, err)
		}
		return card
	}
	card := read()
	if card.Moved || card.App != "Acme Desk" || card.Product != "desk" || card.Reason != "Charged twice." ||
		!card.LapsesAt.Equal(run.HeldCall.LapsesAt.Shown()) {
		t.Errorf("it says of itself %+v", card)
	}
	if got := card.Sends[0]; got.Method != http.MethodPost || got.Address != url+"/api/tickets/12/refunds" || got.As != "agent" ||
		!got.Own || !strings.Contains(got.Body, "Sorry about that") || strings.Contains(fmt.Sprint(card), "pat-ada") {
		t.Errorf("it would send %+v", got)
	}

	// The connection's address changes while somebody reads it, so their yes would be to
	// another request.
	runs(t, e, refundSettings("https://other.example.com"), moduletest.Refunds())
	if card = read(); !card.Moved || card.Sends[0].Address != "https://other.example.com/api/tickets/12/refunds" {
		t.Errorf("it is read as it was before: %+v", card)
	}

	// One that asks nobody has no card, and neither has one that is gone.
	for _, raw := range []string{"report", "gone"} {
		run.HeldCall = &sandbox.HeldCall{ID: "h2", Server: "desk", Raw: raw, Tool: "desk_" + raw}
		if card, err := e.GrowthCards().Card(t.Context(), run, nil); card != nil || err != nil {
			t.Errorf("%s has the card %+v, %v", raw, card, err)
		}
	}
}

// WHAT A PROGRAM PLANS IS READ, ALLOWED AND SENT AS ONE. Until the yes only the program's
// own look goes out, and after it each request in its order, signed by the engine and
// while no other node changes the same account. The company's log has both steps.
func TestAProgramsPlanIsSentAsItWasAllowed(t *testing.T) {
	t.Parallel()
	desk := &deskVendor{}
	var e *Engine
	var alone []bool // for each request, whether nobody else could take the account's lease
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lease, _, err := e.backends.Coord.TryAcquire(r.Context(), growthActResource("module/desk/team_3"),
			coord.AcquireOptions{Owner: "another", TTL: time.Minute, Ungated: true})
		if err != nil {
			t.Error(err)
		}
		if alone = append(alone, lease == nil); lease != nil {
			if _, err := e.backends.Coord.Release(r.Context(), growthActResource("module/desk/team_3"), "another", lease.Epoch); err != nil {
				t.Error(err)
			}
		}
		desk.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	settings := refundSettings(srv.URL)
	e = connectedEngine(t, settings)
	e.backends.Coord = coordmem.New()
	closed := false
	(&standInHost{Program: asktest.Program{"plan": func(ctx context.Context, q asktest.Question) (any, error) {
		var asked struct{ Args struct{ Tickets []string } }
		if err := q.Into(&asked); err != nil {
			return nil, err
		}
		if _, err := q.Get(ctx, srv.URL+"/api/desks", "company"); err != nil || closed {
			return map[string]any{"refused": map[string]any{"said": "The desk in Bonn is closed."}}, err
		}
		ticket := srv.URL + "/api/tickets/" + asked.Args.Tickets[0]
		return map[string]any{
			"class": "public", "to": "move ticket 12 to the desk in Bonn",
			"account": map[string]any{"id": "team_3", "name": "Support"}, "target": "ticket_12",
			"changes": []any{map[string]any{"about": "Ticket 12",
				"fields": []any{map[string]any{"name": "desk", "before": "Berlin", "after": "Bonn"}}, "text": "We moved you to Bonn."}},
			"writes": []any{
				map[string]any{"to": "move it", "method": "PUT", "url": ticket, "as": "agent", "body": []any{`{"desk":"Bonn"}`}},
				map[string]any{"to": "tell the customer", "method": "POST", "url": ticket + "/notes", "as": "company",
					"body": []any{"We moved you to Bonn."}, "answer": map[string]any{"note": "id"}},
			},
		}, nil
	}}}).on(e)
	runs(t, e, settings, moduletest.Moves())
	sink, err := e.SetupSink(testParty)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(sink.Record(t.Context(), "MODULE_DESK__TOKEN__ADA", "pat-ada"), sink.Flush(t.Context())); err != nil {
		t.Fatal(err)
	}
	c, err := e.connection("desk")
	if err != nil {
		t.Fatal(err)
	}
	log := &receivedAccess{}
	filed := builtin.ModuleTools(moduleTools{e}, routedGrowthAudit(t, log), nil, "desk", "", c.Module)
	move := filed[slices.IndexFunc(filed, func(t *builtin.ModuleTool) bool { return t.RawName() == "move" })]
	turn := &turnctx.Turn{RunID: "run-1", Seat: e.Company().Org.AgentSeatByHandle("ada"), Org: e.Company().Org}
	// One text for the list, as an agent may write it: the program reads a list each time.
	args := map[string]any{"tickets": "12", "reason": "Bonn has them."}

	asked, refusal := move.PrepareHold(t.Context(), turn, args)
	if refusal != nil {
		t.Fatalf("nobody is asked: %s", refusal.Output)
	}
	held := uuid.NewString()
	run := sandbox.PendingRun{AgentHandle: "ada", TurnID: "t1", HeldCall: &sandbox.HeldCall{ID: held, Server: "desk",
		Raw: "move", Tool: move.Name(), Binding: asked.Binding, LapsesAt: sandbox.HeldLapseIn(e.FleetTime())}}
	read := func() *growth.Card {
		t.Helper()
		card, err := e.GrowthCards().Card(t.Context(), run, args)
		if err != nil || card == nil {
			t.Fatalf("no card: %+v, %v", card, err)
		}
		return card
	}
	card := read()
	if card.Moved || len(card.Sends) != 2 || card.Sends[0].Address != srv.URL+"/api/tickets/12" || !card.Sends[0].Own ||
		card.Sends[1].Body != "We moved you to Bonn." || card.Account.Name != "Support" || card.Acts[0].Text != "We moved you to Bonn." {
		t.Errorf("an administrator reads %+v", card)
	}
	if desk.count() != 2 || strings.Contains(fmt.Sprint(card, asked), "pat-ada") {
		t.Errorf("before the yes the desk was sent %+v", desk.sent)
	}

	yes := tools.WithApproval(t.Context(), tools.Approval{By: "founder", HeldID: held, Binding: asked.Binding})
	res, err := move.CallForTurn(yes, turn, args)
	if err != nil || res.Failed || !strings.Contains(res.Output, "did 2 of 2") || !strings.Contains(res.Output, "note") {
		t.Fatalf("the agent reads %+v, %v", res, err)
	}
	var sent []string
	for _, r := range desk.sent[2:] {
		sent = append(sent, r.Request+" "+r.Agent+r.Company)
	}
	if want := []string{"GET /api/desks sk-1", "GET /api/desks sk-1", "PUT /api/tickets/12 Bearer pat-ada",
		"POST /api/tickets/12/notes sk-1"}; !slices.Equal(sent, want) || !slices.Equal(alone[2:], []bool{false, true, true, true}) {
		t.Errorf("after the yes it was sent %q, with the account's lease held at %v", sent, alone[2:])
	}
	if len(log.growth) != 2 || log.growth[0].Step != growth.StepAllowed || log.growth[1].Step != growth.StepApplied {
		t.Fatalf("the log has %+v", log.growth)
	}
	for _, r := range log.growth {
		if err := r.Validate(); err != nil || r.Account != "team_3" || r.Target != "ticket_12" || r.Connection != "desk" || r.HeldCall != held {
			t.Errorf("the log would keep %+v: %v", r, err)
		}
	}

	// BY NOW THE PROGRAM REFUSES IT, so whoever opens the call reads that, and that a yes
	// makes nothing.
	closed = true
	if card = read(); !card.Moved || len(card.Sends) != 0 || !slices.Equal(card.Findings, []string{"The desk in Bonn is closed."}) {
		t.Errorf("one that can't be made any more is read as %+v", card)
	}
}

// AN ID THAT ONE REQUEST BRINGS GOES INTO THE NEXT, in its address and its body, and where the
// last is refused what the first began is thrown away. Whoever allows it reads its name where
// it will stand, since nobody knows it before.
func TestARequestUsesWhatAnEarlierOneBrought(t *testing.T) {
	t.Parallel()
	refuses := false
	desk := &deskVendor{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refuses && strings.HasSuffix(r.URL.Path, "/publish") {
			r.URL.Path = "/locked/publish"
		}
		desk.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	settings := refundSettings(srv.URL)
	e := connectedEngine(t, settings)
	e.backends.Coord = coordmem.New()
	drafts := srv.URL + "/api/drafts"
	in := func(behind string) []any { return []any{drafts + "/", map[string]any{"from": "draft.id"}, behind} }
	(&standInHost{Program: asktest.Program{"plan": func(context.Context, asktest.Question) (any, error) {
		return map[string]any{
			"class": "public", "to": "publish a notice", "staged": true,
			"changes": []any{map[string]any{"about": "The notice", "text": "We moved to Bonn."}},
			"writes": []any{
				map[string]any{"name": "draft", "to": "open a draft", "method": "POST", "url": drafts, "as": "company", "answer": map[string]any{"id": "id"}},
				map[string]any{"to": "write it", "method": "PUT", "url": in(""), "as": "company",
					"body": []any{`{"draft":`, map[string]any{"from": "draft.id"}, `,"says":"We moved to Bonn."}`}},
				map[string]any{"to": "publish it", "method": "POST", "url": in("/publish"), "as": "company"},
			},
			"undo": map[string]any{"to": "throw the draft away", "method": "DELETE", "url": in(""), "as": "company"},
		}, nil
	}}}).on(e)
	runs(t, e, settings, moduletest.Moves())
	c, err := e.connection("desk")
	if err != nil {
		t.Fatal(err)
	}
	filed := builtin.ModuleTools(moduleTools{e}, routedGrowthAudit(t, &receivedAccess{}), nil, "desk", "", c.Module)
	move := filed[slices.IndexFunc(filed, func(t *builtin.ModuleTool) bool { return t.RawName() == "move" })]
	turn := &turnctx.Turn{RunID: "run-1", Seat: e.Company().Org.AgentSeatByHandle("ada"), Org: e.Company().Org}
	args := map[string]any{"tickets": "12", "reason": "Bonn has them."}

	for _, c := range []struct {
		refuses bool
		says    string
		sent    []string
	}{
		{false, "did 3 of 3", []string{"POST /api/drafts ", `PUT /api/drafts/7 {"draft":7,"says":"We moved to Bonn."}`, "POST /api/drafts/7/publish "}},
		{true, "Nothing was changed", []string{"POST /api/drafts ", `PUT /api/drafts/7 {"draft":7,"says":"We moved to Bonn."}`, "POST /locked/publish ", "DELETE /api/drafts/7 "}},
	} {
		desk.sent, refuses = nil, c.refuses
		asked, refusal := move.PrepareHold(t.Context(), turn, args)
		if refusal != nil {
			t.Fatalf("nobody is asked: %s", refusal.Output)
		}
		if desk.count() != 0 {
			t.Fatalf("before the yes the desk was sent %+v", desk.sent)
		}
		held := uuid.NewString()
		run := sandbox.PendingRun{AgentHandle: "ada", TurnID: "t1", HeldCall: &sandbox.HeldCall{ID: held, Server: "desk",
			Raw: "move", Tool: move.Name(), Binding: asked.Binding, LapsesAt: sandbox.HeldLapseIn(e.FleetTime())}}
		card, err := e.GrowthCards().Card(t.Context(), run, args)
		if err != nil || card == nil || len(card.Sends) != 4 {
			t.Fatalf("the card is %+v, %v", card, err)
		}
		if w, u := card.Sends[1], card.Sends[3]; w.Address != drafts+"/{draft.id}" || w.Body != `{"draft":{draft.id},"says":"We moved to Bonn."}` ||
			w.Undo || u.Address != drafts+"/{draft.id}" || u.Method != http.MethodDelete || !u.Undo {
			t.Errorf("an administrator reads %+v, and of the undo %+v", w, u)
		}

		yes := tools.WithApproval(t.Context(), tools.Approval{By: "founder", HeldID: held, Binding: asked.Binding})
		res, err := move.CallForTurn(yes, turn, args)
		if err != nil || res.Failed != c.refuses || !strings.Contains(res.Output, c.says) {
			t.Errorf("the agent reads %+v, %v", res, err)
		}
		var sent []string
		for _, r := range desk.sent {
			sent = append(sent, r.Request+" "+r.Body)
		}
		if !slices.Equal(sent, c.sent) {
			t.Errorf("the desk was sent %q, want %q", sent, c.sent)
		}
	}
}

// budgetSettings is a company that caps what its agents may ask to spend at the desk, with
// these for account act_7.
func budgetSettings(url, caps string) string {
	return fmt.Sprintf(`integrations: {desk: {settings: {url: %q, key: "${DESK_KEY}"}, spend: {accounts: [{account: act_7, %s}]}}}
roles: [{name: Ada, integrations: {desk: {enabled: true}}}]
`, url, caps)
}

// WHAT A CALL SPENDS IS HELD TO THE CAPS OF THE COMPANY AS IT IS NOW, whoever has it planned:
// for the question, for whoever opens it, and for their yes. Its figures are on the card.
func TestWhatACallSpendsIsHeldToTheCompanysCaps(t *testing.T) {
	t.Parallel()
	desk := &deskVendor{}
	srv := httptest.NewServer(desk)
	t.Cleanup(srv.Close)
	const wide, narrow = "currency: EUR, per_change: \"50\", daily: \"500\"", "currency: EUR, per_change: \"5\", daily: \"500\""
	e := connectedEngine(t, budgetSettings(srv.URL, wide))
	e.backends.Coord = coordmem.New()
	(&standInHost{Program: asktest.Program{"plan": func(context.Context, asktest.Question) (any, error) {
		return map[string]any{
			"class": "spend", "to": "raise the budget of Summer", "account": map[string]any{"id": "act_7", "name": "Acme GmbH"}, "target": "12",
			"money":   map[string]any{"currency": "EUR", "adds": "10000000", "daily": "40000000", "serves": true},
			"changes": []any{map[string]any{"about": "Summer", "fields": []any{map[string]any{"name": "budget", "before": "50", "after": "60"}}}},
			"writes":  []any{map[string]any{"to": "set it", "method": "POST", "url": srv.URL + "/api/campaigns/12", "as": "company", "body": []any{"60"}}},
		}, nil
	}}}).on(e)
	runs(t, e, budgetSettings(srv.URL, wide), moduletest.Budgets())
	c, err := e.connection("desk")
	if err != nil {
		t.Fatal(err)
	}
	log := &receivedAccess{}
	filed := builtin.ModuleTools(moduleTools{e}, routedGrowthAudit(t, log), nil, "desk", "", c.Module)
	budget := filed[slices.IndexFunc(filed, func(t *builtin.ModuleTool) bool { return t.RawName() == "set_budget" })]
	turn := &turnctx.Turn{RunID: "run-1", Seat: e.Company().Org.AgentSeatByHandle("ada"), Org: e.Company().Org}
	args := map[string]any{"campaign": "12", "amount": "60.00", "reason": "It ran out at noon."}

	asked, refusal := budget.PrepareHold(t.Context(), turn, args)
	if refusal != nil {
		t.Fatalf("nobody is asked: %s", refusal.Output)
	}
	held := uuid.NewString()
	run := sandbox.PendingRun{AgentHandle: "ada", TurnID: "t1", HeldCall: &sandbox.HeldCall{ID: held, Server: "desk",
		Raw: "set_budget", Tool: budget.Name(), Binding: asked.Binding, LapsesAt: sandbox.HeldLapseIn(e.FleetTime())}}
	read := func() *growth.Card {
		t.Helper()
		card, err := e.GrowthCards().Card(t.Context(), run, args)
		if err != nil || card == nil || card.Money == nil {
			t.Fatalf("no card with money: %+v, %v", card, err)
		}
		return card
	}
	want := growth.CardMoney{Currency: "EUR", DeltaMicros: 10_000_000, DailyMicros: 40_000_000, DailyAfterMicros: 50_000_000,
		PerChangeCapMicros: 50_000_000, DailyCapMicros: 500_000_000, Overdelivery: "Acme Desk may spend more than a daily budget on a single day."}
	if card := read(); card.Moved || *card.Money != want || len(card.Findings) != 0 || card.Act != growth.ClassSpend.Act() {
		t.Errorf("an administrator reads %+v with %+v", card, card.Money)
	}

	const over = "it adds 10 EUR a day to act_7, over the cap of 5 EUR for one change"
	runs(t, e, budgetSettings(srv.URL, narrow), moduletest.Budgets())
	if card := read(); !card.Moved || card.Money.PerChangeCapMicros != 5_000_000 || len(card.Sends) != 1 ||
		!slices.Equal(card.Findings, []string{"This would be refused by now: " + over + "."}) {
		t.Errorf("under a cap somebody lowered it is read as %+v", card)
	}
	yes := tools.WithApproval(t.Context(), tools.Approval{By: "founder", HeldID: held, Binding: asked.Binding})
	res, err := budget.CallForTurn(yes, turn, args)
	if err != nil || !res.Failed || !strings.Contains(res.Output, over) || desk.count() != 0 {
		t.Errorf("the agent reads %+v, %v, and the desk was sent %+v", res, err, desk.sent)
	}
	if _, refusal = budget.PrepareHold(t.Context(), turn, args); refusal == nil || !strings.Contains(refusal.Output, over) {
		t.Errorf("somebody is asked about what the caps refuse: %+v", refusal)
	}

	runs(t, e, budgetSettings(srv.URL, wide), moduletest.Budgets())
	if res, err = budget.CallForTurn(yes, turn, args); err != nil || res.Failed || desk.count() != 1 {
		t.Errorf("the agent reads %+v, %v, and the desk was sent %+v", res, err, desk.sent)
	}
	var steps []string
	for _, r := range log.growth {
		if steps = append(steps, string(r.Step)+string(r.Failure)); r.Account != "act_7" || r.Money == nil || r.Money.DeltaMicros != 10_000_000 {
			t.Errorf("the log would keep %+v with %+v", r, r.Money)
		}
	}
	if !slices.Equal(steps, []string{"allowed", "failedcap_exceeded", "allowed", "applied"}) {
		t.Errorf("the log has %q", steps)
	}
}

// WHICH ACCOUNTS THE COMPANY MAY CAP COMES WITH THE PAGE'S OFFER, and an agent's access is
// offered whether the app lists them or not. What it didn't list is asked for again.
func TestTheAccountsToCapComeWithTheOffer(t *testing.T) {
	t.Parallel()
	settings := budgetSettings("https://desk.example.com", "currency: EUR")
	e := connectedEngine(t, settings)
	asked, answer := 0, map[string]any{"spend": []any{map[string]any{"id": "act_7", "name": "Acme GmbH", "currency": "EUR"}}}
	(&standInHost{Program: asktest.Program{"options": func(context.Context, asktest.Question) (any, error) {
		if asked++; answer == nil {
			return nil, errors.New("the desk is closed")
		}
		return answer, nil
	}}}).on(e)
	runs(t, e, settings, moduletest.Budgets())
	offer := func(revision string) seataccess.Options {
		t.Helper()
		offers := e.seatOffers(t.Context(), "desk", e.Company().Config, e.Company().Org, revision, false)
		if len(offers) != 1 || offers[0].ReadAt.IsZero() {
			t.Fatalf("the desk offers %+v", offers)
		}
		return offers[0]
	}
	for range 2 {
		if got := offer("r1"); !slices.Equal(got.SpendAccounts, []seataccess.SpendAccount{{ID: "act_7", Name: "Acme GmbH", Currency: "EUR"}}) ||
			got.SpendUnlisted != "" {
			t.Errorf("the page has %+v, %q", got.SpendAccounts, got.SpendUnlisted)
		}
	}
	if asked != 1 {
		t.Errorf("the program was asked %d times within a minute", asked)
	}
	answer = map[string]any{"refused": map[string]any{"said": "The key reads no accounts.", "remedy": "Paste an owner's."}}
	if got := offer("r2"); got.SpendAccounts != nil || got.SpendUnlisted != "The key reads no accounts. Paste an owner's." {
		t.Errorf("where the desk refuses, the page has %+v, %q", got.SpendAccounts, got.SpendUnlisted)
	}
	answer = nil
	if got := offer("r2"); got.SpendAccounts != nil || got.SpendUnlisted != "Acme Desk did not list its accounts just now." {
		t.Errorf("where the program fails, the page has %+v, %q", got.SpendAccounts, got.SpendUnlisted)
	}
	if asked != 3 {
		t.Errorf("the program was asked %d times, and what it didn't list was kept", asked)
	}
	// AT AN APP THAT ONLY THE AGENTS CAN LOOK AT, the page says so while none is on.
	runs(t, e, strings.Replace(settings, "enabled: true", "enabled: false", 1),
		strings.Replace(moduletest.Budgets(), "program: {protocol: 1}", "program: {protocol: 1, looks_as: agents}", 1))
	e.notify.accounts = notify.Accounts{} // read, and nobody has one
	e.refreshParties(t.Context(), e.Company())
	if got := offer("r3"); got.SpendAccounts != nil || got.SpendUnlisted != "Once an agent is on here, this lists the accounts Acme Desk shows it." || asked != 3 {
		t.Errorf("with nobody on, the page has %+v, %q, and the program was asked %d times", got.SpendAccounts, got.SpendUnlisted, asked)
	}
}

// TWO CONNECTIONS TO ONE ACCOUNT WAIT FOR EACH OTHER, wherever each call runs, and what
// goes to another account doesn't.
func TestTwoConnectionsToOneAccountWaitForEachOther(t *testing.T) {
	t.Parallel()
	at := time.Now()
	e := &Engine{backends: &Backends{Coord: coordmem.New()}, clock: func() time.Time { at = at.Add(time.Hour); return at }} // Nobody has the patience.
	hold := func(connection, account string) (func(), error) {
		return moduleTools{e}.Hold(t.Context(), &plan.Plan{Module: "desk", Connection: connection,
			Plan: ask.Plan{Account: ask.PlanAccount{ID: account}}})
	}
	release, err := hold("desk", "team_3")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hold("desk_eu", "team_3"); !errors.Is(err, growth.ErrActHeld) {
		t.Errorf("another connection changes the same account meanwhile: %v", err)
	}
	for _, other := range [][2]string{{"desk", "team_4"}, {"desk", ""}, {"desk_eu", ""}} {
		if _, err := hold(other[0], other[1]); err != nil {
			t.Errorf("%q waits for an account it doesn't touch: %v", other, err)
		}
	}
	release()
	if _, err := hold("desk_eu", "team_3"); err != nil {
		t.Errorf("it is still held after the change: %v", err)
	}
}
