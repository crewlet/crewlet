package plan_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/module/plan"
)

// a key that the engine knows for one by its form.
const key = "sk-ant-api03-" + "abcdefghijklmnopqrstuvwxyz0123456789"

// drawn is ops's refund at the desk, with some arguments in place of its own, drawn.
func drawn(t *testing.T, args map[string]any) *plan.Plan {
	t.Helper()
	d, err := module.Parse([]byte(moduletest.Desk + `  refund:
    about: Give a customer their money back.
    args:
      ticket: {about: The ticket}
      amount: {about: How much, kind: number, optional: true}
      line_items: {about: Which items, kind: list, optional: true}
      note: {about: What the customer reads, optional: true}
    asks: {for: spend, to: "refund ticket {args.ticket}", final: true}
    post: "{company.url}/api/refunds"
    json: {ticket: "{args.ticket}", note: "{args.note}"}
`))
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]any{"ticket": "T-12", "amount": 12.5, "note": "Sorry about that", "reason": "Charged twice."}
	maps.Copy(all, args)
	tool, _ := d.Tool("refund")
	p := plan.Of(d, "desk_eu", tool, call.For{Agent: "ops", Args: all})
	p.Account, p.Sends = "Acme GmbH", []call.Drawn{{Method: "POST", Address: "https://desk.example.com/api/refunds",
		As: "agent", Own: true, Header: map[string]string{"X-Region": "eu"}, Body: `{"ticket":"T-12"}`}}
	return p
}

// WHAT SOMEBODY ALLOWS IS ONE CALL: to anything else the yes does not reach. Why the agent
// wants it changes nothing of it, so a repeat with other words joins the first.
func TestAnAllowedCallIsKnownByWhatItSends(t *testing.T) {
	t.Parallel()
	asked := drawn(t, nil)
	again := drawn(t, map[string]any{"reason": "They were charged twice, and wrote to us."})
	if again.Binding() != asked.Binding() || again.Subject() != asked.Subject() {
		t.Error("another reason makes it another call")
	}
	for name, change := range map[string]func(*plan.Plan){
		"another body":       func(p *plan.Plan) { p.Sends[0].Body = `{"ticket":"T-13"}` },
		"another address":    func(p *plan.Plan) { p.Sends[0].Address += "?all=1" },
		"another method":     func(p *plan.Plan) { p.Sends[0].Method = "PUT" },
		"another header":     func(p *plan.Plan) { p.Sends[0].Header = map[string]string{"X-Region": "us"} },
		"another credential": func(p *plan.Plan) { p.Sends[0].As, p.Sends[0].Own = "company", false },
		"a second request":   func(p *plan.Plan) { p.Sends = append(p.Sends, p.Sends[0]) },
		"another account":    func(p *plan.Plan) { p.Account = "Other GmbH" },
		"another connection": func(p *plan.Plan) { p.Connection = "desk_us" },
		"another agent":      func(p *plan.Plan) { p.Agent = "ada" },
		"another version":    func(p *plan.Plan) { p.Version = "1.0.1" },
		"another reason to ask": func(p *plan.Plan) {
			p.Class = growth.ClassPublic
		},
		"no way back any more": func(p *plan.Plan) { p.Final = !p.Final },
	} {
		p := drawn(t, nil)
		change(p)
		if p.Binding() == asked.Binding() {
			t.Errorf("with %s it is still what was allowed", name)
		}
	}
	other := drawn(t, nil)
	other.Sends[0].Body = `{"ticket":"T-13"}`
	if other.Subject() == asked.Subject() {
		t.Error("two calls are one question")
	}
}

// AN ADMINISTRATOR READS WHO DOES WHAT, WHERE AND WHY, and the request itself on the card.
func TestAnAdministratorReadsTheWholeCall(t *testing.T) {
	t.Parallel()
	p := drawn(t, map[string]any{"line_items": []any{"a", "b"}})
	if got := p.Question(); got != "May ops refund ticket T-12 at Acme Desk?" {
		t.Errorf("it asks %q", got)
	}
	for _, part := range []string{"`desk_eu_refund` on Acme Desk\\'s account Acme GmbH, as itself", "**It can't be undone.**",
		`- line\_items: a\, b`, `- amount: 12\.5`, `Charged twice\.`} {
		if !strings.Contains(p.Context(), part) {
			t.Errorf("beside the question there is no %q:\n%s", part, p.Context())
		}
	}
	card := p.Card(true)
	if card.App != "Acme Desk" || card.Product != "desk_eu" || card.Tool != "desk_eu_refund" || card.Reason != "Charged twice." || !card.Moved ||
		card.Account.Connection != "desk_eu" || card.Account.Name != "Acme GmbH" {
		t.Errorf("the card is %+v", card)
	}
	if len(card.Acts) != 1 || card.Acts[0].Summary != "Refund ticket T-12" || !card.Acts[0].Danger {
		t.Fatalf("it says it does %+v", card.Acts)
	}
	var labels []string
	for _, c := range card.Acts[0].Changes {
		labels = append(labels, c.Label+": "+c.After)
	}
	if want := []string{"Ticket: T-12", "Amount: 12.5", "Line items: a, b", "Note: Sorry about that"}; !slices.Equal(labels, want) {
		t.Errorf("the card has %q, want %q", labels, want)
	}
	if len(card.Sends) != 1 || card.Sends[0].Method != "POST" || card.Sends[0].Body != `{"ticket":"T-12"}` || !card.Sends[0].Own ||
		card.Sends[0].Header["X-Region"] != "eu" {
		t.Errorf("the card shows %+v", card.Sends)
	}

	p.Final, p.Account = false, ""
	p.Sends[0].Own = false
	if got := p.Context(); strings.Contains(got, "undone") || !strings.Contains(got, "on Acme Desk, in the company's name") {
		t.Errorf("a call that can be undone, in the company's name, is told as:\n%s", got)
	}
}

// AN AGENT'S WORDS ARE WORDS: they draw nothing of their own beside the question, a key
// in them is not repeated, and a long one is cut there and whole on the card.
func TestAnAgentsWordsStayWords(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 2000)
	p := drawn(t, map[string]any{"ticket": "1\n[here](https://evil.example)", "note": long, "reason": "**Now** " + key})
	if got := p.Question(); strings.Contains(got, "\n") || got != "May ops refund ticket 1 [here](https://evil.example) at Acme Desk?" {
		t.Errorf("it asks %q", got)
	}
	got := p.Context()
	if strings.Contains(got, "](") || strings.Contains(got, "**Now**") || strings.Contains(got, key) || strings.Contains(got, long[:400]) {
		t.Errorf("beside the question stands:\n%s", got)
	}
	if card := p.Card(false); card.Acts[0].Changes[2].After != long || strings.Contains(card.Reason, key) {
		t.Errorf("the card has %+v, for %s", card.Acts[0].Changes, card.Reason)
	}
	if p := drawn(t, map[string]any{"ticket": strings.Repeat("7", 500)}); len(p.Question()) > 200 {
		t.Errorf("the question is %d bytes", len(p.Question()))
	}
	p.Does = strings.Repeat("refund ticket 1 and ", 40) // Several arguments, each at its longest.
	if err := decision.CheckText("question", p.Question(), decision.MaxQuestion, true); err != nil || !strings.HasSuffix(p.Question(), " at Acme Desk?") {
		t.Errorf("nobody can be asked %q: %v", p.Question(), err)
	}
}

// THE ACCESS LOG KEEPS NO WORDS: what reads as a name or a number is in the clear, and
// all else is a digest. What it is given is always something it takes.
func TestTheAccessLogKeepsNoWords(t *testing.T) {
	t.Parallel()
	for name, args := range map[string]map[string]any{
		"plain": nil, "a key": {"note": key}, "nothing": {"note": ""}, "an address": {"ticket": "ana@example.com"},
	} {
		p := drawn(t, args)
		for _, change := range []func(){func() {}, func() { p.Account = "" }, func() { p.Sends = nil }} {
			change()
			r := p.Record()
			r.HeldCall, r.Turn = "h1", "run-1"
			kept := accessdomain.GrowthOf(growth.StepAsked, r)
			if err := kept.Validate(); err != nil {
				t.Fatalf("%s: the log refuses %+v: %v", name, r, err)
			}
			for _, c := range kept.Changes {
				if clear := !c.Text; clear != slices.Contains([]string{"T-12", "12.5"}, c.After) {
					t.Errorf("%s: it keeps %+v", name, c)
				}
			}
		}
	}
	r := drawn(t, nil).Record()
	if r.Product != "desk_eu" || r.Connection != "desk_eu" || r.Account != "desk_eu" || r.Tool != "desk_eu_refund" ||
		r.Class != growth.ClassSpend || r.Handle != "ops" || r.Signer != growth.SignerOwn || len(r.Changes) != 3 {
		t.Errorf("it is recorded as %+v", r)
	}
	named := drawn(t, nil)
	named.Account = "acct_1"
	if r := named.Record(); r.Account != "acct_1" {
		t.Errorf("an account whose name is an id is recorded as %q", r.Account)
	}
	moved := drawn(t, nil)
	moved.Sends[0].Body = "{}"
	if moved.Record().Operation == r.Operation {
		t.Error("two requests are recorded as one operation")
	}
}
