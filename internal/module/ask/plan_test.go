package ask

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/host"
)

// whole is a plan that says all a program may say.
const whole = `{
	"class": "spend", "to": "raise the limit of Search to 50.", "final": true,
	"account": {"id": "act_7", "name": "Acme GmbH"}, "target": "limit:12",
	"money": {"currency": "EUR", "adds": "10000000", "daily": "40000000", "serves": true, "state": ""},
	"changes": [{
		"about": "Search", "to": "raise it?",
		"fields": [{"name": "most", "label": "Limit", "before": "40", "after": "50"}, {"name": "held", "before": "", "after": "no"}],
		"text": "Grüße,\n\nthere", "at_most": 13,
		"answers": {"excerpt": "Great\napp", "rating": 5, "author": "Ana"}
	}],
	"notes": ["It ran out at\tnoon."],
	"judged": {"state": "on", "most": 12345678901234567890},
	"each": true,
	"writes": [
		{"to": "set the limit.", "method": "POST", "url": "https://api.meter.example.com/v1/limits?dry=0", "as": "agent",
			"headers": {"x-note": "a"}, "body": ["{\"most\":", {"bytes": "NTA="}, "}"], "answer": {"now": "data.most", "id": "id"}},
		{"to": "tell the team", "method": "DELETE", "url": "https://api.meter.example.com/v1/notes", "as": "company"}
	]
}`

// plan has the program answer said to ada's call of a tool that asks.
func (b *bench) plan(t *testing.T, said any) (*Plan, error) {
	t.Helper()
	b.program["plan"] = func(context.Context, asktest.Question) (any, error) { return said, nil }
	tool, ok := b.Definition.Tool("budget")
	if !ok {
		t.Fatal("the definition has no budget")
	}
	return b.Plan(t.Context(), "ada", tool, map[string]any{"most": 50.0, module.AskReason: "It ran out."})
}

// newBudget is a bench whose program has a tool that may ask up to forWhat, and whose
// definition says which account the company limits where that may be to spend.
func newBudget(t *testing.T, forWhat growth.Class) *bench {
	t.Helper()
	limited := ""
	if forWhat.Rank() >= growth.ClassSpend.Rank() {
		limited = "\nspend:\n  account: {label: Ad account, shape: {pattern: \"act_[0-9]+\", says: act_ and a number}}\n"
	}
	return newBench(t, "\nagent:\n", limited+"\nagent:\n", "\nchecks:\n", "  budget:\n    about: Set what may be spent.\n"+
		"    args: {most: {about: The most, kind: number}}\n    by: program\n    asks: {for: "+string(forWhat)+"}\n\nchecks:\n")
}

// WHAT A PROGRAM PLANS IS READ WHOLE, and nothing is sent of it. The program hears who
// calls and with what, and not the reason, which is for whoever allows it.
func TestAPlanIsReadWhole(t *testing.T) {
	b := newBudget(t, growth.ClassSpend)
	var asked json.RawMessage
	b.program["plan"] = func(_ context.Context, q asktest.Question) (any, error) {
		asked = q.Raw
		return json.RawMessage(whole), nil
	}
	tool, _ := b.Definition.Tool("budget")
	args := map[string]any{"most": 50.0, module.AskReason: "It ran out."}
	p, err := b.Plan(t.Context(), "ada", tool, args)
	if err != nil {
		t.Fatal(err)
	}
	same(t, "a plan's question", asked, `{"do":"plan","now":"2026-12-27T05:00:00Z","until":"2026-12-27T05:01:00Z",
		"module":{"name":"meter","version":"0.2.0"},"connection":"meter_eu",
		"company":{"region":"eu","region.host":"eu","admin_key":true,"org":"acme"},
		"tool":"budget","args":{"most":50},"agent":{"handle":"ada","name":"Ada","short":"ada-fdee43","settings":{"token":true}}}`)
	if len(args) != 2 || b.requests() != "" {
		t.Errorf("the call's arguments are now %v, and the vendor got %s", args, b.requests())
	}
	if p.Class != growth.ClassSpend || p.To != "raise the limit of Search to 50" || !p.Final || p.Account != (PlanAccount{ID: "act_7", Name: "Acme GmbH"}) ||
		p.Target != "limit:12" || !p.Each || !slices.Equal(p.Notes, []string{"It ran out at noon."}) {
		t.Errorf("it is read as %+v", p)
	}
	if m := p.Money; m == nil || *m != (PlanMoney{Currency: "EUR", Adds: "10000000", Daily: "40000000", Serves: true, AddsMicros: 10_000_000, DailyMicros: 40_000_000}) {
		t.Errorf("its money is read as %+v", m)
	}
	c := p.Changes[0]
	if c.About != "Search" || c.To != "raise it" || c.Text != "Grüße,\n\nthere" || c.AtMost != 13 || len(c.Fields) != 2 ||
		c.Fields[0] != (PlanField{Name: "most", Label: "Limit", Before: "40", After: "50"}) || *c.Answers != (Answered{Excerpt: "Great app", Rating: 5, Author: "Ana"}) {
		t.Errorf("its change is read as %+v, which answers %+v", c, c.Answers)
	}
	first, second := p.Writes[0], p.Writes[1]
	if first.To != "set the limit" || first.Sends.Method != "POST" || first.Sends.URL != "https://api.meter.example.com/v1/limits?dry=0" ||
		first.Sends.As != "agent" || first.Sends.Agent != "ada" || string(first.Sends.Body) != `{"most":50}` || first.Sends.Header.Get("X-Note") != "a" {
		t.Errorf("its first request is %+v", first.Sends)
	}
	if len(first.Reads) != 2 || first.Reads[0].Name != "id" || first.Reads[1].Name != "now" ||
		!slices.Equal(first.Reads[1].From.Values(module.Doc{Body: map[string]any{"data": map[string]any{"most": "50"}}}), []string{"50"}) {
		t.Errorf("the agent reads %+v of its answer", first.Reads)
	}
	if second.Sends.Method != "DELETE" || second.Sends.As != "company" || len(second.Sends.Body) != 0 || len(second.Reads) != 0 {
		t.Errorf("its second request is %+v", second.Sends)
	}
	// THE SAME FACTS ARE THE SAME TEXT, or a plan would differ from itself.
	turned, err := b.plan(t, json.RawMessage(strings.Replace(whole, `"state": "on", "most": 12345678901234567890`,
		`"most":12345678901234567890,"state":"on"`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if string(turned.Judged) != string(p.Judged) || !strings.Contains(string(p.Judged), "12345678901234567890") {
		t.Errorf("what it judged is %s, and in another order %s", p.Judged, turned.Judged)
	}
}

// A CALL THERE IS NOTHING TO ASK ABOUT is the program's to refuse, in words for the agent.
func TestAProgramRefusesACallBeforeAnybodyIsAsked(t *testing.T) {
	b := newBudget(t, growth.ClassSpend)
	p, err := b.plan(t, json.RawMessage(`{"refused":{"said":"It is 50\nalready."},"to":"x"}`))
	if no, ok := errors.AsType[*Refused](err); !ok || p != nil || no.Said != "It is 50 already." {
		t.Errorf("it says %v, %v", p, err)
	}
	if _, err := b.plan(t, json.RawMessage(`{"refused":{"said":""}}`)); failed(t, err).Reason != host.Broke {
		t.Errorf("a refusal without a word says %v", err)
	}
}

// A CALL THAT COMES TO MORE THAN ITS TOOL ASKS FOR IS REFUSED, and the program is not at
// fault: what a call comes to can depend on what is there. Whoever reads a refusal reads it.
func TestACallAboveItsToolIsRefused(t *testing.T) {
	b := newBudget(t, growth.ClassPublic)
	p, err := b.plan(t, json.RawMessage(whole))
	if above, ok := errors.AsType[*Above](err); !ok || p != nil || *above != (Above{Class: growth.ClassSpend, Most: growth.ClassPublic}) {
		t.Fatalf("it says %v, %v", p, err)
	}
	if no, ok := errors.AsType[*Refused](err); !ok || no.Said != "This call is spend, and its tool asks an administrator for public at most." {
		t.Errorf("it is refused with %v", no)
	}
	if run, ok := errors.AsType[*host.RunError](err); ok {
		t.Errorf("it is the program's fault: %v", run)
	}
}

// A PLAN SOMEBODY CAN ALLOW SAYS WHAT IT IS, and what can't be read, or could not be sent,
// is no plan. The author of the program is told what is missing.
func TestAPlanNobodyCouldAllowIsNone(t *testing.T) {
	field := func(name string) string { return `{"name":"` + name + `","after":"1"}` }
	for name, c := range map[string]struct {
		change map[string]any // of the whole plan's keys; nil takes one out
		want   string
	}{
		"no class":              {map[string]any{"class": nil}, `has the class "", and a plan's is "operate", "public", "spend" or "admin"`},
		"a class of its own":    {map[string]any{"class": "fun"}, `has the class "fun"`},
		"one that only reads":   {map[string]any{"class": "read"}, `has the class "read"`},
		"no word of what":       {map[string]any{"to": " . "}, "does not say what the call does"},
		"nothing that changes":  {map[string]any{"changes": nil}, "does not say what changes"},
		"an empty change":       {map[string]any{"changes": []any{map[string]any{}}}, "has a change that says nothing"},
		"nothing sent":          {map[string]any{"writes": nil}, "has no request that changes anything"},
		"an account of words":   {map[string]any{"account": map[string]any{"id": "Acme GmbH"}}, "has an id of more than letters"},
		"a target of words":     {map[string]any{"target": "the first"}, "has an id of more than letters"},
		"eleven changes":        {map[string]any{"changes": slices.Repeat([]any{map[string]any{"about": "a"}}, 11)}, "has more than 10 changes"},
		"eleven notes":          {map[string]any{"notes": slices.Repeat([]string{"a"}, 11)}, "has more than 10 changes, 10 notes"},
		"fifty-one requests":    {map[string]any{"writes": slices.Repeat([]any{map[string]any{"to": "a", "method": "POST", "url": api, "as": "company"}}, 51)}, "50 writes"},
		"too much judged":       {map[string]any{"judged": strings.Repeat("a", maxJudged)}, "rests on more than 64 KiB"},
		"forty-one fields":      {map[string]any{"changes": []any{map[string]any{"fields": slices.Repeat([]json.RawMessage{json.RawMessage(field("a"))}, 41)}}}, "more than 40 fields"},
		"a field of words":      {map[string]any{"changes": []any{map[string]any{"fields": []json.RawMessage{json.RawMessage(field("Daily budget"))}}}}, `has a field "Daily budget"`},
		"a text past its limit": {map[string]any{"changes": []any{map[string]any{"text": "Grüße", "at_most": 4}}}, "publishes 5 characters where 4 is the most"},
		"a text past any":       {map[string]any{"changes": []any{map[string]any{"text": strings.Repeat("a", maxText+1)}}}, "more than 64 KiB"},
		"a limit below nothing": {map[string]any{"changes": []any{map[string]any{"text": "a", "at_most": -1}}}, "where -1 is the most"},
		"a request without a word": {map[string]any{"writes": []any{map[string]any{"method": "POST", "url": api, "as": "company"},
			map[string]any{"to": "a", "method": "POST", "url": api, "as": "company"}}}, "one that does not say what it does"},
		"a method of its own": {map[string]any{"writes": []any{map[string]any{"method": "MOVE", "url": api, "as": "company"}}}, "a request's method is one of"},
		"a path that is none": {map[string]any{"writes": []any{map[string]any{"method": "POST", "url": api, "as": "company", "answer": map[string]any{"id": "a..b"}}}},
			`has the agent read "id" at "a..b"`},
		"an answer under no name": {map[string]any{"writes": []any{map[string]any{"method": "POST", "url": api, "as": "company", "answer": map[string]any{"The id": "id"}}}},
			`has the agent read "The id" at "id"`},
		"a secret in a body": {map[string]any{"writes": []any{map[string]any{"method": "POST", "url": api, "as": "company",
			"body": []any{map[string]any{"secret": "company.admin_key", "in": "json"}}}}}, "has a request that is not sent"},
		"a file nobody has": {map[string]any{"writes": []any{map[string]any{"method": "POST", "url": api, "as": "company",
			"body": []any{map[string]any{"file": "args.id"}}}}}, `"args.id" is no file of this call: a body names one by its argument`},
		"something it would keep": {map[string]any{"writes": []any{map[string]any{"method": "POST", "url": api, "as": "company",
			"keeps": map[string]any{"company.session": "session"}}}}, `the question "plan" keeps nothing`},
		"another agent's": {map[string]any{"writes": []any{map[string]any{"method": "POST", "url": api, "as": "agent", "agent": "ops"}}},
			`the question is not about an agent "ops"`},
		"more than anybody reads": {map[string]any{"writes": []any{map[string]any{"method": "POST", "url": api, "as": "company",
			"body": []any{strings.Repeat("a", maxSent)}}}}, "sends more than 256 KiB"},
		"more than that together": {map[string]any{"writes": slices.Repeat([]any{map[string]any{"to": "a", "method": "POST", "url": api, "as": "company",
			"body": []any{strings.Repeat("a", maxSent/4)}}}, 4)}, "sends more than 256 KiB"},
	} {
		t.Run(name, func(t *testing.T) {
			var said map[string]any
			if err := json.Unmarshal([]byte(whole), &said); err != nil {
				t.Fatal(err)
			}
			maps.Copy(said, c.change)
			maps.DeleteFunc(said, func(_ string, v any) bool { return v == nil })
			b := newBudget(t, growth.ClassSpend)
			p, err := b.plan(t, said)
			if run := failed(t, err); p != nil || !strings.Contains(run.Why, c.want) {
				t.Errorf("it says %q, want %q", run.Why, c.want)
			}
			if b.requests() != "" {
				t.Errorf("the vendor got %s", b.requests())
			}
		})
	}
	b := newBudget(t, growth.ClassAdmin)
	if p, err := b.plan(t, json.RawMessage(`{"class":"operate","to":"pause it","writes":[{"method":"POST","url":"`+api+`","as":"company"}]}`)); err != nil ||
		p.Class != growth.ClassOperate || p.Writes[0].To != "" {
		t.Errorf("a pause that nobody has to allow is read as %+v, %v", p, err)
	}
}

// ONLY A REASON THAT AN ADMINISTRATOR READS IS THE ENGINE'S: a tool that asks nobody may
// have an argument of that name, and its program is given it like any other.
func TestAReasonOfTheToolsOwnIsItsPrograms(t *testing.T) {
	b := newBench(t, `args: {month: {about: "The month, such as 2026-11"}}`, "args: {reason: {about: What it is for}}")
	var given map[string]any
	b.program["tool"] = func(_ context.Context, q asktest.Question) (any, error) {
		var asked ToolQuestion
		err := q.Into(&asked)
		given = asked.Args
		return ToolAnswer{}, err
	}
	tool, _ := b.Definition.Tool("usage")
	if _, err := b.Tool(t.Context(), "ada", tool, map[string]any{module.AskReason: "The report."}); err != nil {
		t.Fatal(err)
	}
	if given[module.AskReason] != "The report." {
		t.Errorf("the program is given %v", given)
	}
}

// A PLAN LOOKS AND CHANGES NOTHING, whatever the program tries.
func TestAPlanChangesNothing(t *testing.T) {
	b := newBudget(t, growth.ClassSpend)
	var wrote error
	b.program["plan"] = func(ctx context.Context, q asktest.Question) (any, error) {
		if _, err := q.Get(ctx, api+"/v1/limits", "agent"); err != nil {
			return nil, err
		}
		_, wrote = q.Post(ctx, api+"/v1/limits", "agent", map[string]any{"most": 50}, nil)
		return json.RawMessage(whole), nil
	}
	tool, _ := b.Definition.Tool("budget")
	if _, err := b.Plan(t.Context(), "ada", tool, nil); err != nil {
		t.Fatal(err)
	}
	if got := b.requests(); wrote == nil || got != http.MethodGet+" "+api+"/v1/limits Bearer the-token-of-ada" {
		t.Errorf("a write says %v, and the vendor got\n%s", wrote, got)
	}
}

// AN ID IN A PLAN IS ONE THE ACCESS LOG TAKES: it is refused here, where the program's
// author reads it, rather than left out of the log.
func TestAPlansIDsAreTheLogs(t *testing.T) {
	for _, id := range []string{"", "a", "7", "act_7", "customers/12:x.y-z", "_a", "-a", "/a", "a b", "é", "a@b", strings.Repeat("a", 128), strings.Repeat("a", 129)} {
		if got, want := IsRef(id), accessdomain.GrowthIDRecordable(id); got != want && id != "" {
			t.Errorf("%q is an id: %v, and the log says %v", id, got, want)
		}
	}
}
