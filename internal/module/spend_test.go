package module

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/growth"
)

// What a file says of the account the company limits, and a tool that may spend on it.
const (
	limits = `
spend:
  account:
    label: Ad account
    hint: "The number after **act_** in the address."
    example: act_1234567890
    shape: {pattern: "act_[0-9]{1,20}", says: act_ and a number}
  note: Acme may spend more than a daily budget on a single day.
`
	budget = `  budget:
    about: Set a daily budget.
    args: {amount: {about: The budget, kind: number}}
    by: program
    asks: {for: spend}
`
)

// spending is the meter with a tool that may spend and the account the company limits,
// and some passages of the two replaced.
func spending(t *testing.T, replace ...string) []byte {
	t.Helper()
	both := []string{limits, budget}
	for i := 0; i+1 < len(replace); i += 2 {
		if n := strings.Count(limits+budget, replace[i]); n != 1 {
			t.Fatalf("%q stands there %d times, and a case replaces one place", replace[i], n)
		}
		for j := range both {
			both[j] = strings.Replace(both[j], replace[i], replace[i+1], 1)
		}
	}
	return meter(t, "\nagent:\n", both[0]+"\nagent:\n", "\nchecks:\n", both[1]+"\nchecks:\n")
}

// WHAT THE COMPANY IS ASKED TO LIMIT is an account as the vendor writes it, in the module's
// own words.
func TestADefinitionSaysWhichAccountTheCompanyLimits(t *testing.T) {
	d := mustParse(t, spending(t))
	s := d.Spend
	if s == nil || s.Account.Label != "Ad account" || s.Account.Example != "act_1234567890" || len(s.Account.Hint) != 3 ||
		s.Account.Shape == nil || s.Account.Shape.Says != "act_ and a number" || s.Note != "Acme may spend more than a daily budget on a single day." {
		t.Fatalf("the company limits %+v", s)
	}
	for account, want := range map[string]bool{"act_12": true, "12": false, "act_12 ": false, "": false} {
		if got := s.Account.Fits(account); got != want {
			t.Errorf("%q is an account: %v, want %v", account, got, want)
		}
	}
	bare := mustParse(t, spending(t, "    shape: {pattern: \"act_[0-9]{1,20}\", says: act_ and a number}\n", "",
		"    hint: \"The number after **act_** in the address.\"\n", "", "    example: act_1234567890\n", "",
		"  note: Acme may spend more than a daily budget on a single day.\n", ""))
	if s := bare.Spend; s == nil || !s.Account.Fits("anything") || s.Note != "" {
		t.Errorf("an account of no said shape is %+v", s)
	}
	if d := mustParse(t, meter(t)); d.Spend != nil {
		t.Errorf("a module that spends nothing limits %+v", d.Spend)
	}
}

// ONLY WHAT CAN BE HELD TO A LIMIT MAY SPEND, and the company is asked for no limit that
// nothing is held to.
func TestSpendingThatNothingLimitsIsRefused(t *testing.T) {
	const byProgram, requested = "    by: program\n    asks: {for: spend}\n",
		"    asks: {for: spend, to: set a budget}\n    as: company\n    post: https://api.meter.example.com/v1/budget\n"
	for name, c := range map[string]struct {
		file []byte
		want string
	}{
		"a request of the file's": {spending(t, byProgram, requested), "tools.budget asks for spend, and only a program can say what a call adds to a day"},
		"no account":              {meter(t, "\nchecks:\n", budget+"\nchecks:\n"), "tools.budget asks for spend, and the file doesn't say what the company limits: write spend"},
		"no tool that spends":     {meter(t, "\nagent:\n", limits+"\nagent:\n"), "spend says which account the company limits, and no tool spends"},
		"a tool that asks for less": {spending(t, "for: spend", "for: public"),
			"spend says which account the company limits, and no tool spends"},
		"nothing of the account": {spending(t, "  account:\n    label: Ad account\n    hint: \"The number after **act_** in the address.\"\n"+
			"    example: act_1234567890\n    shape: {pattern: \"act_[0-9]{1,20}\", says: act_ and a number}\n", ""), `spend needs "account"`},
		"an account of no name":         {spending(t, "    label: Ad account\n", ""), `spend.account needs "label"`},
		"an example of another account": {spending(t, "example: act_1234567890", `example: "1234567890"`), `spend.account has the example "1234567890", which its own shape refuses`},
	} {
		if _, err := Parse(c.file); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: it says %v, want %q", name, err, c.want)
		}
	}
	// WHAT ASKS FOR ADMIN MAY COME TO SPEND, which ranks below it, and is held to the
	// company's limits then.
	above := mustParse(t, spending(t, "for: spend", "for: admin"))
	if tool, _ := above.Tool("budget"); !tool.Spends() || tool.Asks.For != growth.ClassAdmin {
		t.Errorf("a tool that asks for admin is %+v", tool)
	}
}
