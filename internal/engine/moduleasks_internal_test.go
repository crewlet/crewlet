package engine

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/sandbox"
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
