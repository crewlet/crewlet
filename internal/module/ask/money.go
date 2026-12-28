package ask

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module"
)

// PlanMoney is what a plan of the class spend adds to a day of its account, beside what
// that account can spend in one as it is now. The engine holds both to the company's limits
// (internal/spendguard) and has no figures of its own: what they say is the program's word.
//
// AMOUNTS ARE MILLIONTHS OF THE CURRENCY, whole numbers as text: no fraction is sent, and
// none is lost by whoever reads JSON's numbers as decimals. One that is missing is no 0,
// which would say that nothing is added.
type PlanMoney struct {
	// Currency is the account's own, as the vendor has it now.
	Currency string `json:"currency"`

	// Adds is what the change adds to what the account can spend in a day, 0 or below for
	// one that adds nothing, and Daily what it can spend in one before it.
	Adds  string `json:"adds"`
	Daily string `json:"daily"`

	// Serves is that the vendor shows ads of the account, and State its own word for why not.
	Serves bool   `json:"serves"`
	State  string `json:"state" untrusted:"name"`

	// AddsMicros and DailyMicros are both amounts as the engine takes them.
	AddsMicros  int64 `json:"-"`
	DailyMicros int64 `json:"-"`
}

// maxMicros is the most an amount may be, which is as much as a limit can say
// ([growth.ParseAmount]). Two of them add up within an int64.
const maxMicros = 1_000_000_000_000 * growth.MicrosPerUnit

// judgeMoney holds what a plan says of money to what the company's limits can be held to.
func (p *Plan) judgeMoney(d *module.Definition) error {
	m := p.Money
	switch {
	case p.Class != growth.ClassSpend && m == nil:
		return nil
	case p.Class != growth.ClassSpend:
		return fmt.Errorf("has money, which only the class spend has, and its class is %s", p.Class)
	case d.Spend == nil:
		return errors.New("has the class spend, and the definition doesn't say what the company limits: it needs spend")
	case m == nil:
		return errors.New("has the class spend, and no money, which says what it adds to a day")
	case p.Account.ID == "":
		return errors.New("has the class spend, and doesn't name its account by its id, which the company limits")
	case !d.Spend.Account.Fits(p.Account.ID):
		return fmt.Errorf("spends in %q, which is no %s: %s", p.Account.ID, d.Spend.Account.Label, d.Spend.Account.Shape.Says)
	case !growth.ValidCurrency(m.Currency):
		return fmt.Errorf("has the currency %q, and one is three capital letters", said(m.Currency, maxTitle))
	}
	for _, amount := range []struct {
		name, text string
		into       *int64
	}{{"adds", m.Adds, &m.AddsMicros}, {"daily", m.Daily, &m.DailyMicros}} {
		n, err := strconv.ParseInt(amount.text, 10, 64)
		if err != nil || n < -maxMicros || n > maxMicros || strconv.FormatInt(n, 10) != amount.text {
			return fmt.Errorf("has %q for %s, and an amount is a whole number of millionths, as text", said(amount.text, maxTitle), amount.name)
		}
		*amount.into = n
	}
	if m.DailyMicros < 0 || m.DailyMicros+m.AddsMicros < 0 {
		return errors.New("has an account that can spend less than nothing in a day, before the change or after it")
	}
	m.State = said(m.State, maxAbout)
	return nil
}

// SpendAccount is an account whose spending the company may limit, by the id that a plan
// names it by. Without a currency a person says which it has.
type SpendAccount struct {
	ID       string `json:"id"`
	Name     string `json:"name,omitempty" untrusted:"name"`
	Currency string `json:"currency,omitempty"`
}

// judgeSpend holds the accounts there are to the definition's form of one.
func (o *OptionsAnswer) judgeSpend(d *module.Definition) error {
	switch {
	case len(o.Spend) > 0 && d.Spend == nil:
		return errors.New("has accounts to spend in, and the definition has no spend")
	case len(o.Spend) > maxOf:
		return fmt.Errorf("lists more than %d accounts to spend in: list the likeliest, and a person types any other", maxOf)
	}
	seen := map[string]bool{}
	for i := range o.Spend {
		a := &o.Spend[i]
		switch {
		case !IsRef(a.ID) || !d.Spend.Account.Fits(a.ID) || seen[a.ID]:
			return fmt.Errorf("lists %q to spend in, which is no account as the definition has one, or there twice", said(a.ID, maxTitle))
		case a.Currency != "" && !growth.ValidCurrency(a.Currency):
			return fmt.Errorf("has the currency %q for %s, and one is three capital letters", said(a.Currency, maxTitle), a.ID)
		}
		seen[a.ID], a.Name = true, said(a.Name, maxFact)
	}
	return nil
}
