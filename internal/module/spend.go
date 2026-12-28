package module

import (
	"slices"

	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/vendortext"
)

// Spend is what the company limits before the module's tools may spend: the `spend` of
// a definition. The company sets both limits for each account it names, a tool's program
// says what a call would add to that account's day, and the engine holds the one to the
// other (internal/spendguard).
type Spend struct {
	// Account is what the vendor bills.
	Account SpendAccount

	// Note is what whoever allows a call should know of how the vendor spends, in one
	// sentence, and empty where there is nothing.
	Note string
}

// SpendAccount is how the vendor writes such an account, as a form asks for one.
type SpendAccount struct {
	// Label is what the vendor calls it, Hint where a person finds it, and Example one
	// nobody has.
	Label   string
	Hint    vendortext.Text
	Example string

	// Shape is what an account looks like, in the company's settings and in a plan. Nil
	// takes any.
	Shape *Shape
}

// Fits reports an account as the vendor writes one.
func (a SpendAccount) Fits(account string) bool {
	return a.Shape == nil || a.Shape.Pattern.MatchString(account)
}

func (a at) spend() *Spend {
	var s Spend
	a.r.spend = a
	a.object(keys{
		"account": func(v at) { s.Account = v.spendAccount() },
		"note":    func(v at) { s.Note = v.phrase(maxHint) },
	}, "account")
	return &s
}

func (a at) spendAccount() SpendAccount {
	var s SpendAccount
	a.object(keys{
		"label":   func(v at) { s.Label = v.phrase(maxLabel) },
		"hint":    func(v at) { s.Hint = v.words(maxHint, noHalf) },
		"example": func(v at) { s.Example = v.phrase(maxLabel) },
		"shape":   func(v at) { s.Shape = v.shape() },
	}, "label")
	if s.Example != "" && !s.Fits(s.Example) {
		a.fail("has the example %q, which its own shape refuses", s.Example)
	}
	return s
}

// Spends reports a tool a call of which may cost money that the company limits: one whose
// program says so, up to what the tool asks for.
func (t *Tool) Spends() bool {
	return t.By == ByProgram && t.Asks != nil && t.Asks.For.Rank() >= growth.ClassSpend.Rank()
}

// settleSpend holds what asks to spend to an account the company can limit, and asks the
// company for no limit that nothing is held to.
func (r *reader) settleSpend(d *Definition) {
	if d.Spend != nil && !slices.ContainsFunc(d.Tools, func(t Tool) bool { return t.Spends() }) {
		r.spend.fail("says which account the company limits, and no tool spends: one asks for spend, by: program")
	}
	for i, t := range d.Tools {
		if d.Spend == nil && t.Spends() && t.Asks.For == growth.ClassSpend {
			r.tools[i].fail("asks for spend, and the file doesn't say what the company limits: write spend, with the account " +
				"that is billed")
		}
	}
}
