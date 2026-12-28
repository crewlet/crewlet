package plan

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/spendguard"
	"github.com/crewlet/crewlet/internal/words"
)

// Capped is a call that the company's spending caps don't let be made.
type Capped struct {
	// Said is why, in the account's currency, as the end of a sentence: for the agent, and
	// for whoever opens the call.
	Said string

	// State is the vendor's own word for an account that shows no ads.
	State string `untrusted:"name"`

	// By is the rule that refused it, and the figures.
	By *spendguard.Refusal
}

func (c *Capped) Error() string {
	if c.State == "" {
		return c.Said
	}
	return c.Said + ": " + c.State
}

// Unwrap is c as the guard's refusal.
func (c *Capped) Unwrap() error { return c.By }

// stated is an account's day as the program read it for the plan that holds it, which is
// planned anew each time it is judged. So the guard reads nothing itself.
type stated struct{ adds, daily int64 }

func (s stated) Daily(context.Context, string) (int64, error)           { return s.daily, nil }
func (s stated) Delta(context.Context, string, struct{}) (int64, error) { return s.adds, nil }

// Within holds what p spends to caps, the company's for its account as they are now, and has
// p say the figures. Its error is a [*Capped]. A plan that spends nothing is within any.
func (p *Plan) Within(ctx context.Context, caps spendguard.Caps) error {
	if p.Money == nil {
		return nil
	}
	account := spendguard.Account{ID: p.Account.ID, Currency: p.Money.Currency, Serving: p.Money.Serves, State: p.Money.State}
	f, err := spendguard.New(p.Connection, stated{adds: p.Money.AddsMicros, daily: p.Money.DailyMicros}, nil).Check(ctx, account, caps, struct{}{})
	if f.PerChangeCapSet && f.DailyCapSet {
		p.Figures = &growth.CardMoney{Currency: f.Currency, DeltaMicros: f.Delta, DailyMicros: f.Daily, DailyAfterMicros: f.DailyAfter,
			PerChangeCapMicros: f.PerChangeCap, DailyCapMicros: f.DailyCap, Overdelivery: p.note}
	}
	if no, refused := errors.AsType[*spendguard.Refusal](err); refused {
		return p.capped(no)
	}
	return err
}

// capped says a refusal of the guard's. An account is named by its id alone, since its name is
// somebody's words.
func (p *Plan) capped(no *spendguard.Refusal) error {
	set := "under integrations." + p.Connection + ".spend"
	out := &Capped{By: no}
	switch caps, f := no.Caps, no.Figures; {
	case caps.PerChangeMicros == nil || caps.DailyMicros == nil:
		// BEFORE ITS CURRENCY, which the guard looks at first and an account nobody set a cap
		// for has none of.
		out.Said = no.Account.ID + " has to have both spending caps first, per change and daily: a person sets them " + set
	case no.Code == spendguard.CodeCurrencyMismatch:
		out.Said = fmt.Sprintf("the spending caps of %s are in %s and the account is in %s: a person sets them in its currency, %s",
			no.Account.ID, caps.Currency, no.Account.Currency, set)
		if caps.Currency == "" {
			out.Said = fmt.Sprintf("the spending caps of %s name no currency: a person says %s, %s", no.Account.ID, no.Account.Currency, set)
		}
	case no.Code == spendguard.CodeOverPerChange:
		out.Said = fmt.Sprintf("it adds %s a day to %s, over the cap of %s for one change", amount(f.Delta, f.Currency), no.Account.ID,
			amount(f.PerChangeCap, f.Currency))
	case no.Code == spendguard.CodeOverDaily:
		out.Said = fmt.Sprintf("%s could spend %s a day with it, over its daily cap of %s", no.Account.ID, amount(f.DailyAfter, f.Currency),
			amount(f.DailyCap, f.Currency))
	case no.Code == spendguard.CodeNotServing:
		out.Said, out.State = no.Account.ID+" shows no ads at the moment", no.Account.State
	default:
		out.Said = no.Error()
	}
	return out
}

// spends is what stands beside the question about what the call spends, as Markdown.
func (p *Plan) spends() string {
	f := p.Figures
	if f == nil {
		return ""
	}
	sum := func(micros int64) string { return amount(micros, f.Currency) }
	adds := "adds " + sum(f.DeltaMicros)
	switch {
	case f.DeltaMicros == 0:
		adds = "adds nothing"
	case f.DeltaMicros < 0:
		adds = "takes off " + sum(-f.DeltaMicros)
	}
	said := fmt.Sprintf("\n\n**Spend**\n\nThe account can spend %s a day now and %s with this, which %s. Its caps are %s for one change and %s a day.",
		sum(f.DailyMicros), sum(f.DailyAfterMicros), adds, sum(f.PerChangeCapMicros), sum(f.DailyCapMicros))
	if f.Overdelivery != "" {
		said += " " + words.Inert(f.Overdelivery)
	}
	return said
}

// amount is a sum as a person writes it, to its last digit: `60 EUR`, `50.50 EUR`. How many
// digits a currency has is each vendor's to say ([spendguard]), so none is rounded away.
func amount(micros int64, currency string) string {
	text, _ := growth.FormatAmount(micros, 6) // All the digits there are, which it always takes.
	whole, part, _ := strings.Cut(text, ".")
	if part = strings.TrimRight(part, "0"); part != "" {
		whole += "." + part + strings.Repeat("0", max(0, 2-len(part)))
	}
	return whole + " " + currency
}

// Holds reports that p is what was allowed, allowed being the [Plan.Binding] of what somebody
// read. WHAT IT ADDS TO A DAY MAY BE LESS BY NOW, and never more: all else that goes on in an
// account moves its figures, and [Plan.Within] has held them to the caps as they are now.
func (p *Plan) Holds(allowed string) bool {
	if p.Money != nil {
		same, adds, _ := strings.Cut(allowed, " ")
		most, err := strconv.ParseInt(adds, 10, 64)
		if err != nil || p.Money.AddsMicros > most {
			return false
		}
		allowed = same
	}
	same := p.same()
	return same != "" && growth.BindingHolds(allowed, same)
}
