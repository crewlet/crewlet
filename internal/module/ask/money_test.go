package ask

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/host"
)

// spending is whole with some of its own keys changed, and some of its money's. nil takes
// one out.
func spending(t *testing.T, change, money map[string]any) map[string]any {
	t.Helper()
	var said map[string]any
	if err := json.Unmarshal([]byte(whole), &said); err != nil {
		t.Fatal(err)
	}
	of := said["money"].(map[string]any)
	maps.Copy(of, money)
	maps.Copy(said, change)
	for _, m := range []map[string]any{of, said} {
		maps.DeleteFunc(m, func(_ string, v any) bool { return v == nil })
	}
	return said
}

// WHAT A PLAN SPENDS IS TAKEN TO THE LAST DIGIT, up to as much as a limit can say, and what
// adds nothing or takes something off is a plan as well.
func TestWhatAPlanSpendsIsTakenToTheLastDigit(t *testing.T) {
	const most = "1000000000000000000"
	if as, err := growth.ParseAmount("999999999999.999999"); err != nil || as+1 != maxMicros {
		t.Fatalf("the most a limit can say is %d, %v, and the most an amount may be %d", as, err, int64(maxMicros))
	}
	b := newBudget(t, growth.ClassSpend)
	for _, c := range []struct {
		adds, daily string
		want        [2]int64
	}{
		{"1", "9007199254740993", [2]int64{1, 9007199254740993}}, // which no decimal holds
		{most, most, [2]int64{maxMicros, maxMicros}},
		{"0", "0", [2]int64{}},
		{"-40000000", "40000000", [2]int64{-40_000_000, 40_000_000}},
	} {
		p, err := b.plan(t, spending(t, nil, map[string]any{"adds": c.adds, "daily": c.daily}))
		if err != nil {
			t.Errorf("%s on %s: %v", c.adds, c.daily, err)
		} else if got := [2]int64{p.Money.AddsMicros, p.Money.DailyMicros}; got != c.want {
			t.Errorf("%s on %s is taken as %v", c.adds, c.daily, got)
		}
	}
	p, err := b.plan(t, spending(t, nil, map[string]any{"serves": false, "state": "PENDING\nREVIEW" + strings.Repeat("!", maxAbout)}))
	if err != nil {
		t.Fatal(err)
	}
	if p.Money.Serves || !strings.HasPrefix(p.Money.State, "PENDING REVIEW!") || len([]rune(p.Money.State)) != maxAbout {
		t.Errorf("an account that shows nothing is %+v", p.Money)
	}
	// NOBODY SAID THAT IT SERVES, so it is taken for one that does not.
	if p, err = b.plan(t, spending(t, nil, map[string]any{"serves": nil})); err != nil || p.Money.Serves {
		t.Errorf("an account nobody says that of is %+v, %v", p, err)
	}
}

// WHAT NO LIMIT COULD BE HELD TO IS NO PLAN: the program is told what is missing or wrong,
// and an amount that isn't there is never 0.
func TestMoneyThatNoLimitCouldHoldIsNoPlan(t *testing.T) {
	for name, c := range map[string]struct {
		change, money map[string]any
		want          string
	}{
		"no money":                {map[string]any{"money": nil}, nil, "has the class spend, and no money"},
		"money of another class":  {map[string]any{"class": "public"}, nil, "has money, which only the class spend has, and its class is public"},
		"no account":              {map[string]any{"account": map[string]any{"name": "Acme GmbH"}}, nil, "doesn't name its account by its id"},
		"an account of its own":   {map[string]any{"account": map[string]any{"id": "7"}}, nil, `spends in "7", which is no Ad account: act_ and a number`},
		"no currency":             {nil, map[string]any{"currency": nil}, `has the currency "", and one is three capital letters`},
		"a currency in small":     {nil, map[string]any{"currency": "eur"}, `has the currency "eur"`},
		"nothing it adds":         {nil, map[string]any{"adds": nil}, `has "" for adds, and an amount is a whole number of millionths, as text`},
		"nothing it can spend":    {nil, map[string]any{"daily": nil}, `has "" for daily`},
		"a fraction":              {nil, map[string]any{"adds": "50.00"}, `has "50.00" for adds`},
		"a sum in words":          {nil, map[string]any{"adds": "5e6"}, `has "5e6" for adds`},
		"a sum in two spellings":  {nil, map[string]any{"adds": "+5"}, `has "+5" for adds`},
		"zeros before it":         {nil, map[string]any{"daily": "007"}, `has "007" for daily`},
		"more than a limit says":  {nil, map[string]any{"adds": "1000000000000000001"}, `has "1000000000000000001" for adds`},
		"less than that off":      {nil, map[string]any{"adds": "-1000000000000000001"}, `has "-1000000000000000001" for adds`},
		"more than there is":      {nil, map[string]any{"daily": "9223372036854775808"}, `has "9223372036854775808" for daily`},
		"less than nothing a day": {nil, map[string]any{"adds": "5", "daily": "-1"}, "can spend less than nothing in a day"},
		"less than that after it": {nil, map[string]any{"adds": "-40000001"}, "can spend less than nothing in a day"},
		"a number of JSON's":      {nil, map[string]any{"adds": 10000000}, "is not in the shape of one"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBudget(t, growth.ClassAdmin)
			p, err := b.plan(t, spending(t, c.change, c.money))
			if run := failed(t, err); p != nil || run.Reason != host.Broke || !strings.Contains(run.Why, c.want) {
				t.Errorf("it says %q, want %q", run.Why, c.want)
			}
		})
	}
	// A TOOL THAT ASKS FOR MORE may have a call that spends, where the company is asked to
	// limit an account, and nowhere else.
	b := newBench(t, "\nchecks:\n", "  budget:\n    about: Set what may be spent.\n    by: program\n    asks: {for: admin}\n\nchecks:\n")
	if _, err := b.plan(t, json.RawMessage(whole)); !strings.Contains(failed(t, err).Why, "the definition doesn't say what the company limits") {
		t.Errorf("a module that says nothing of spending spends: %v", err)
	}
	if p, err := newBudget(t, growth.ClassAdmin).plan(t, json.RawMessage(whole)); err != nil || p.Class != growth.ClassSpend {
		t.Errorf("a call of a tool that asks for admin comes to %+v, %v", p, err)
	}
}

// THE ACCOUNTS A COMPANY PICKS FROM are such as a plan could name, each once, and only where
// the definition says that the company limits one.
func TestTheAccountsThereAreAreTheDefinitionsOwn(t *testing.T) {
	list := func(n int) string {
		var all []string
		for i := range n {
			all = append(all, fmt.Sprintf(`{"id":"act_%d"}`, i))
		}
		return `{"spend":[` + strings.Join(all, ",") + `]}`
	}
	b := newBudget(t, growth.ClassSpend)
	offers := func(said string) (*OptionsAnswer, error) {
		b.program["options"] = func(context.Context, asktest.Question) (any, error) { return json.RawMessage(said), nil }
		return b.Offer(t.Context())
	}
	offer, err := offers(`{"spend":[{"id":"act_1","name":"Acme\nGmbH","currency":"EUR"},{"id":"act_2"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(offer.Spend) != 2 || offer.Spend[0] != (SpendAccount{ID: "act_1", Name: "Acme GmbH", Currency: "EUR"}) || offer.Spend[1] != (SpendAccount{ID: "act_2"}) {
		t.Errorf("there are %+v", offer.Spend)
	}
	if offer, err = offers(list(maxOf)); err != nil || len(offer.Spend) != maxOf {
		t.Errorf("as many as may be listed: %v", err)
	}
	for name, c := range map[string][2]string{
		"one more than may be":       {list(maxOf + 1), "lists more than 500 accounts to spend in"},
		"an account of another form": {`{"spend":[{"id":"7"}]}`, `lists "7" to spend in, which is no account as the definition has one`},
		"one twice":                  {`{"spend":[{"id":"act_7"},{"id":"act_7"}]}`, `lists "act_7" to spend in`},
		"one without an id":          {`{"spend":[{"name":"Acme"}]}`, `lists "" to spend in`},
		"a currency of its own":      {`{"spend":[{"id":"act_7","currency":"Euro"}]}`, `has the currency "Euro" for act_7`},
	} {
		if _, err := offers(c[0]); !strings.Contains(failed(t, err).Why, c[1]) {
			t.Errorf("%s: it says %v, want %q", name, err, c[1])
		}
	}
	b = newBench(t)
	if _, err := offers(`{"spend":[{"id":"act_1"}]}`); !strings.Contains(failed(t, err).Why, "the definition has no spend") {
		t.Errorf("a module that spends nothing has accounts to limit: %v", err)
	}
	// WHERE ANY TEXT IS AN ACCOUNT, one still has to be an id: a plan can name no other.
	b = newBench(t, "\nagent:\n", "\nspend:\n  account: {label: Ad account}\n\nagent:\n",
		"\nchecks:\n", "  budget:\n    about: Set what may be spent.\n    by: program\n    asks: {for: spend}\n\nchecks:\n")
	if _, err := offers(`{"spend":[{"id":"Acme GmbH"}]}`); !strings.Contains(failed(t, err).Why, `lists "Acme GmbH" to spend in`) {
		t.Errorf("an account by its name: %v", err)
	}
}
