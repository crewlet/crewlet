package plan_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/module/plan"
	"github.com/crewlet/crewlet/internal/sandbox"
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
    asks: {for: admin, to: "refund ticket {args.ticket}", final: true}
    post: "{company.url}/api/refunds"
    json: {ticket: "{args.ticket}", amount: "{args.amount}", items: "{args.line_items}", note: "{args.note}"}
`))
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]any{"ticket": "T-12", "amount": 12.5, "note": "Sorry about that", "reason": "Charged twice."}
	maps.Copy(all, args)
	tool, _ := d.Tool("refund")
	p := plan.Of(d, "desk_eu", tool, call.For{Agent: "ops", Args: all})
	p.Account.Name, p.Sends = "Acme GmbH", []plan.Send{{Drawn: call.Drawn{Method: "POST", Address: "https://desk.example.com/api/refunds",
		As: "agent", Own: true, Header: map[string]string{"X-Region": "eu"}, Body: `{"ticket":"T-12"}`}}}
	return p
}

// planned is ops's release of a version, as the module's program plans it.
func planned(t *testing.T, change func(*ask.Plan)) *plan.Plan {
	t.Helper()
	d, err := module.Parse([]byte(strings.Replace(moduletest.Desk, "\nhosts:", "\nprogram: {protocol: 1}\nhosts:", 1) + `  release:
    about: Release a version.
    args: {version: {about: Which}}
    by: program
    asks: {for: admin}
`))
	if err != nil {
		t.Fatal(err)
	}
	tool, _ := d.Tool("release")
	p := plan.Of(d, "desk_eu", tool, call.For{Agent: "ops", Args: map[string]any{"version": "2.1", "reason": "It is tested."}})
	said := &ask.Plan{
		Class: growth.ClassPublic, To: "release version 2.1", Final: true, Account: ask.PlanAccount{ID: "app_12", Name: "Acme for iPhone"},
		Target: "ver_7", Notes: []string{"Two reviews are still open."}, Judged: json.RawMessage(`{"build":41}`),
		Changes: []ask.PlanChange{
			{About: "Version 2.1", Fields: []ask.PlanField{
				{Name: "state", Label: "State", Before: "Ready", After: "Released"}, {Name: "price", Before: "4.99", After: ""}}},
			{About: "A reply", To: "answer a review", Text: "Thank you, *Ana*!", AtMost: 350,
				Answers: &ask.Answered{Excerpt: "Great app", Rating: 5, Author: "Ana M."}},
		},
		Writes: []ask.PlanWrite{{To: "release it", Answer: map[string]string{"id": "data.id"}}, {To: "answer the review"}},
	}
	if change != nil {
		change(said)
	}
	p.Take(said)
	p.Sends = []plan.Send{
		{Does: "release it", Drawn: call.Drawn{Method: "PATCH", Address: "https://desk.example.com/api/versions/7", As: "company", Body: `{"state":"released"}`}},
		{Does: "answer the review", Drawn: call.Drawn{Method: "POST", Address: "https://desk.example.com/api/replies", As: "company", Body: `{"text":"Thank you"}`}},
	}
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
		"another project":    func(p *plan.Plan) { p.Sends[0].Where = map[string]string{"project": "abc-0002"} },
		"another credential": func(p *plan.Plan) { p.Sends[0].As, p.Sends[0].Own = "company", false },
		"a second request":   func(p *plan.Plan) { p.Sends = append(p.Sends, p.Sends[0]) },
		"another account":    func(p *plan.Plan) { p.Account.Name = "Other GmbH" },
		"another connection": func(p *plan.Plan) { p.Connection = "desk_us" },
		"another agent":      func(p *plan.Plan) { p.Agent = "ada" },
		"another tool":       func(p *plan.Plan) { p.Tool = "desk_eu_close" },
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
		`- Line items: a\, b`, `- Amount: 12\.5`, `Charged twice\.`} {
		if !strings.Contains(p.Context(), part) {
			t.Errorf("beside the question there is no %q:\n%s", part, p.Context())
		}
	}
	p.Sends[0].Where = map[string]string{"project": "abc-0001"}
	card := p.Card(true)
	if card.App != "Acme Desk" || card.Product != "desk_eu" || card.Tool != "desk_eu_refund" || card.Reason != "Charged twice." || !card.Moved ||
		card.Account.Connection != "desk_eu" || card.Account.Name != "Acme GmbH" {
		t.Errorf("the card is %+v", card)
	}
	if len(card.Acts) != 1 || card.Does != "Refund ticket T-12" || card.Acts[0].Summary != "" || !card.Acts[0].Danger {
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
		card.Sends[0].Header["X-Region"] != "eu" || card.Sends[0].Where["project"] != "abc-0001" {
		t.Errorf("the card shows %+v", card.Sends)
	}

	p.Final, p.Account.Name = false, ""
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
	byProgram := planned(t, func(p *ask.Plan) { p.To = "release " + key })
	for _, p := range []*plan.Plan{drawn(t, map[string]any{"ticket": key}), byProgram} {
		if got := p.Question(); strings.Contains(got, key) {
			t.Errorf("it asks for everybody to read: %q", got)
		}
	}
	if p := drawn(t, map[string]any{"ticket": strings.Repeat("7", 500)}); len(p.Question()) > 200 {
		t.Errorf("the question is %d bytes", len(p.Question()))
	}
	p.To = strings.Repeat("refund ticket 1 and ", 40) // Several arguments, each at its longest.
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
		for _, change := range []func(){func() {}, func() { p.Account.Name = "" }, func() { p.Sends = nil }} {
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
		r.Class != growth.ClassAdmin || r.Handle != "ops" || r.Signer != growth.SignerOwn || len(r.Changes) != 3 {
		t.Errorf("it is recorded as %+v", r)
	}
	named := drawn(t, nil)
	named.Account.Name = "acct_1"
	if r := named.Record(); r.Account != "acct_1" {
		t.Errorf("an account whose name is an id is recorded as %q", r.Account)
	}
	moved := drawn(t, nil)
	moved.Sends[0].Body = "{}"
	if moved.Record().Operation == r.Operation {
		t.Error("two requests are recorded as one operation")
	}
}

// WHAT A PROGRAM PLANNED IS ALLOWED WHOLE. Another word of it is another plan, but for what
// it only notes beside it.
func TestAProgramsPlanIsAllowedWhole(t *testing.T) {
	t.Parallel()
	asked := planned(t, nil)
	if noted := planned(t, func(p *ask.Plan) { p.Notes = []string{"One review is still open."} }); noted.Binding() != asked.Binding() {
		t.Error("another note makes it another plan")
	}
	for name, change := range map[string]func(*ask.Plan){
		"another class":            func(p *ask.Plan) { p.Class = growth.ClassAdmin },
		"another thing done":       func(p *ask.Plan) { p.To = "release version 2.2" },
		"a way back":               func(p *ask.Plan) { p.Final = false },
		"another account":          func(p *ask.Plan) { p.Account.ID = "app_13" },
		"another thing changed":    func(p *ask.Plan) { p.Target = "ver_8" },
		"another value before":     func(p *ask.Plan) { p.Changes[0].Fields[0].Before = "In review" },
		"another text":             func(p *ask.Plan) { p.Changes[1].Text = "Thanks!" },
		"another review answered":  func(p *ask.Plan) { p.Changes[1].Answers.Excerpt = "Bad app" },
		"something else judged":    func(p *ask.Plan) { p.Judged = json.RawMessage(`{"build":42}`) },
		"writes that stand by one": func(p *ask.Plan) { p.Each = true },
		"a write that does more":   func(p *ask.Plan) { p.Writes[0].To = "release it to everyone" },
		"an answer read elsewhere": func(p *ask.Plan) { p.Writes[0].Answer["id"] = "data.build" },
		"an answer nobody reads":   func(p *ask.Plan) { p.Writes[0].Answer = nil },
	} {
		if planned(t, change).Binding() == asked.Binding() {
			t.Errorf("with %s it is still what was allowed", name)
		}
	}
	turned := planned(t, nil)
	slices.Reverse(turned.Sends)
	if turned.Binding() == asked.Binding() {
		t.Error("its requests in another order are still what was allowed")
	}
}

// AN ADMINISTRATOR READS WHAT CHANGES, from what to what, in the program's own order, and
// whose review it answers on the card alone.
func TestAnAdministratorReadsAProgramsPlan(t *testing.T) {
	t.Parallel()
	p := planned(t, nil)
	if got := p.Question(); got != "May ops release version 2.1 at Acme Desk?" {
		t.Errorf("it asks %q", got)
	}
	said := p.Context()
	for _, part := range []string{"account Acme for iPhone, in the company's name", "**It can't be undone.**", `**Version 2\.1**`,
		`- State: Ready → Released`, `- Price: 4\.99 → nothing`, `**A reply\: answer a review**`, `- It answers: Great app`,
		`- It says: Thank you\, \*Ana\*\!`, "**Worth knowing**", `- Two reviews are still open\.`, "shows each request whole", `It is tested\.`} {
		if !strings.Contains(said, part) {
			t.Errorf("beside the question there is no %q:\n%s", part, said)
		}
	}
	if strings.Contains(said, "Ana M") {
		t.Errorf("beside the question stands who wrote the review:\n%s", said)
	}
	card := p.Card(false)
	if card.Account.ID != "app_12" || card.Account.Name != "Acme for iPhone" || !slices.Equal(card.Findings, p.Notes) || len(card.Sends) != 2 ||
		len(card.Acts) != 2 || card.Does != "Release version 2.1" {
		t.Fatalf("the card is %+v", card)
	}
	if a := card.Acts[0]; a.Target != "Version 2.1" || a.Summary != "" || !a.Danger || len(a.Changes) != 2 ||
		a.Changes[0] != (growth.CardChange{Field: "state", Label: "State", Before: "Ready", After: "Released"}) || a.Changes[1].Label != "Price" {
		t.Errorf("its first act is %+v", a)
	}
	if a := card.Acts[1]; a.Summary != "answer a review" || a.Text != "Thank you, *Ana*!" || a.TextLimit != 350 || a.TargetExcerpt != "Great app" ||
		a.TargetRating != 5 || a.TargetAuthor != "Ana M." {
		t.Errorf("its second act is %+v", a)
	}

	long := planned(t, func(p *ask.Plan) {
		p.To = strings.Repeat("ü", 160)
		for range 9 {
			c := p.Changes[0]
			c.Fields = slices.Repeat([]ask.PlanField{{Name: "state", Before: strings.Repeat("a.", 900), After: strings.Repeat("b.", 900)}}, 40)
			p.Changes = append(p.Changes, c)
		}
	})
	if q := long.Question(); len(q) > decision.MaxQuestion || !strings.HasSuffix(q, " at Acme Desk?") {
		t.Errorf("a long question is %d bytes: %s", len(q), q)
	}
	if c := long.Context(); len(c) > sandbox.MaxAskContextBytes || !strings.Contains(c, "There is more of it.") || !strings.Contains(c, `It is tested\.`) {
		t.Errorf("beside it stand %d bytes, which end in: %s", len(c), c[len(c)-200:])
	}
}

// THE ACCESS LOG HAS WHAT CHANGED, and of what was published its digest alone. Nobody's
// name is in it.
func TestAProgramsPlanIsRecorded(t *testing.T) {
	t.Parallel()
	r := planned(t, nil).Record()
	r.HeldCall, r.Turn = "h1", "run-1"
	kept := accessdomain.GrowthOf(growth.StepAsked, r)
	if err := kept.Validate(); err != nil {
		t.Fatalf("the log refuses %+v: %v", r, err)
	}
	if r.Account != "app_12" || r.Target != "ver_7" || r.Class != growth.ClassPublic || r.Signer != growth.SignerCompany || len(kept.Changes) != 3 {
		t.Errorf("it is recorded as %+v", r)
	}
	if c := kept.Changes[0]; c.Text || c.Before != "Ready" || c.After != "Released" {
		t.Errorf("a state is kept as %+v", c)
	}
	if c := kept.Changes[2]; !c.Text || strings.Contains(c.After, "Thank") {
		t.Errorf("a published text is kept as %+v", c)
	}
	if text, _ := json.Marshal(kept); strings.Contains(string(text), "Ana") || strings.Contains(string(text), "Great app") {
		t.Errorf("the log has the reviewer's words: %s", text)
	}
	// A LABEL THAT THE LOG DOESN'T TAKE IS LEFT OUT, and what changed is kept.
	for _, label := range []string{strings.Repeat("a", 65), "Invite ana@example.com", key} {
		r = planned(t, func(p *ask.Plan) { p.Changes[0].Fields[0].Label = label }).Record()
		r.HeldCall, r.Turn = "h1", "run-1"
		kept = accessdomain.GrowthOf(growth.StepAsked, r)
		if err := kept.Validate(); err != nil || kept.Changes[0].Label != "" || kept.Changes[0].After != "Released" {
			t.Errorf("under the label %q the log has %+v, %v", label, kept.Changes[0], err)
		}
	}
	// WORDS THAT STOOD THERE ARE WORDS, though what takes their place is a name.
	r = planned(t, func(p *ask.Plan) { p.Changes[0].Fields[0].Before = "Waiting for Ana" }).Record()
	if c := accessdomain.GrowthOf(growth.StepAsked, r).Changes[0]; !c.Text || strings.Contains(c.Before, "Ana") {
		t.Errorf("words that stood there are kept as %+v", c)
	}
	// A WORD THAT COULD BE A NAME IS STILL WHAT WAS PUBLISHED.
	r = planned(t, func(p *ask.Plan) { p.Changes[1].Text = "Thanks" }).Record()
	if c := accessdomain.GrowthOf(growth.StepAsked, r).Changes[2]; !c.Text || strings.Contains(c.After, "Thanks") {
		t.Errorf("a published word is kept as %+v", c)
	}
}

// THE FIRST REQUEST THAT IS NOT MADE STOPS THE REST, unless each stands by itself, and the
// log says how many were made, and why not all of them.
func TestARequestThatIsNotMadeStopsTheRest(t *testing.T) {
	t.Parallel()
	no := &call.Error{Method: "POST", Status: 400, Outcome: module.Wrong}
	unsure := &call.Error{Method: "POST", Outcome: module.Down, Unsure: true, Err: errors.New("cut off")}
	unsent := fmt.Errorf("desk_eu: %w", context.DeadlineExceeded)
	noWay := &call.Error{Method: "POST", Outcome: module.Down, Err: errors.New("no such host")}
	const made, refused, unknown, notSent = plan.Made, plan.Refused, plan.Unknown, plan.NotSent
	for name, c := range map[string]struct {
		each    bool
		errs    []error
		want    []plan.Outcome
		failure growth.Failure
		count   string
	}{
		"all made":                    {false, []error{nil, nil, nil}, []plan.Outcome{made, made, made}, "", ""},
		"a no in the middle":          {false, []error{nil, no, nil}, []plan.Outcome{made, refused, notSent}, growth.FailureVendorRefused, "1/3"},
		"no word of the first":        {false, []error{unsure, nil, nil}, []plan.Outcome{unknown, notSent, notSent}, growth.FailureUnknownOutcome, "0/3"},
		"out of time":                 {false, []error{nil, unsent, nil}, []plan.Outcome{made, notSent, notSent}, growth.FailureTimedOut, "1/3"},
		"nowhere to send it":          {false, []error{nil, noWay, nil}, []plan.Outcome{made, notSent, notSent}, growth.FailureVendorUnavailable, "1/3"},
		"a no, and each by itself":    {true, []error{no, nil, nil}, []plan.Outcome{refused, made, made}, "", "2/3"},
		"none made, each by itself":   {true, []error{no, unsure, no}, []plan.Outcome{refused, unknown, refused}, growth.FailureUnknownOutcome, "0/3"},
		"the only one, which is a no": {false, []error{no}, []plan.Outcome{refused}, growth.FailureVendorRefused, ""},
	} {
		p, sent := planned(t, func(p *ask.Plan) { p.Each = c.each }), 0
		p.Sends = nil
		for _, err := range c.errs {
			p.Sends = append(p.Sends, plan.Send{Now: func(context.Context, map[string]string) (*call.Answer, error) {
				sent++
				if err != nil {
					return nil, err
				}
				return &call.Answer{Status: 200}, nil
			}})
		}
		done, left := p.Make(t.Context())
		if left != nil {
			t.Errorf("%s: something is left of a plan that is not staged: %v", name, left)
		}
		var got []plan.Outcome
		tried := 0
		for _, d := range done {
			got = append(got, d.Outcome)
			if d.Err != nil || d.Answer != nil {
				tried++
			}
			if (d.Outcome == made) != (d.Answer != nil) {
				t.Errorf("%s: %s with the answer %v", name, d.Outcome, d.Answer)
			}
		}
		if !slices.Equal(got, c.want) || tried != sent {
			t.Errorf("%s: it came to %v after %d requests, want %v", name, got, sent, c.want)
		}
		r := p.Record(done...)
		count := ""
		for _, change := range r.Changes {
			if change.Field == "requests_made" {
				count = change.After
			}
		}
		if r.Failure != c.failure || count != c.count {
			t.Errorf("%s: it is recorded with %q and %q made, want %q and %q", name, r.Failure, count, c.failure, c.count)
		}
	}
}
