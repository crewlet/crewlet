package config

import (
	"strings"

	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/spendguard"
)

// What agents may do at an app beside reading it: whom a held call is put to first, and what
// may be spent there (ADR-0171). A connection to a module says both.

// The values of an agent's `identity` at a connection: whose account it works with there
// (internal/seataccess.IdentityMode).
const (
	SeatIdentityOwn     = "own"
	SeatIdentityCompany = "company"
)

// GrowthCaps is the spend guard's caps for account of connection, false where none are named
// for it: every spend call on it is then refused.
func (i *Integrations) GrowthCaps(connection, account string) (spendguard.Caps, bool) {
	if i == nil {
		return spendguard.Caps{}, false
	}
	spend := i.Connections[connection].Spend
	if spend == nil {
		return spendguard.Caps{}, false
	}
	for _, c := range spend.Accounts {
		if strings.TrimSpace(c.Account) == account {
			return c.caps(), true
		}
	}
	return spendguard.Caps{}, false
}

// GrowthSpend is a spending product's caps, per ad account, each in the
// account's own currency.
type GrowthSpend struct {
	Accounts []GrowthCap `yaml:"accounts,omitempty" json:"accounts,omitempty" desc:"The spending caps of each ad account agents may ask to spend on. An account without both caps refuses every spend call; reads, operate calls and pausing still work."`
}

// GrowthCap is one ad account's two caps. Every key is optional; the guard
// refuses spend on an account missing either cap (internal/spendguard).
type GrowthCap struct {
	Account   string `yaml:"account" json:"account" desc:"The ad account's ID, as the vendor writes it."`
	Currency  string `yaml:"currency,omitempty" json:"currency,omitempty" desc:"The account's currency as an ISO 4217 code (EUR). It must equal the account's own currency, read live, or every spend call on the account is refused."`
	PerChange string `yaml:"per_change,omitempty" json:"per_change,omitempty" desc:"The most one approved change may add to the account's daily capacity, a decimal amount in the account's currency (50.00)."`
	Daily     string `yaml:"daily,omitempty" json:"daily,omitempty" desc:"The ceiling on the account's daily capacity after any approved change, a decimal amount in the account's currency (200.00). It limits the budgets agents may set, not what the vendor delivers on one day."`
}

// caps is the cap as the guard reads it; an amount that does not parse is
// unset, which refuses spend, and validation names it.
func (c GrowthCap) caps() spendguard.Caps {
	out := spendguard.Caps{Currency: strings.TrimSpace(c.Currency)}
	if m, err := growth.ParseAmount(c.PerChange); err == nil && strings.TrimSpace(c.PerChange) != "" {
		out.PerChangeMicros = &m
	}
	if m, err := growth.ParseAmount(c.Daily); err == nil && strings.TrimSpace(c.Daily) != "" {
		out.DailyMicros = &m
	}
	return out
}

// growthMaxCapAccounts bounds a block's capped accounts: a company spending on
// more ad accounts than this is an agency, which caps per client company.
const growthMaxCapAccounts = 200

func (s *GrowthSpend) validate(p *problems, here Path) {
	if s == nil {
		return
	}
	if n := len(s.Accounts); n > growthMaxCapAccounts {
		p.add(at(here, "accounts"), ErrOutOfRange, "%d accounts is more than %d", n, growthMaxCapAccounts)
	}
	seen := map[string]bool{}
	for i, c := range s.Accounts {
		at := idx(at(here, "accounts"), i)
		account := strings.TrimSpace(c.Account)
		switch {
		case account == "":
			p.add(atField(at, "account"), ErrMissing, "name the ad account these caps bound")
		case seen[account]:
			p.add(atField(at, "account"), ErrConflict, "%q has caps twice", account)
		}
		seen[account] = true
		if cur := strings.TrimSpace(c.Currency); cur != "" && !growth.ValidCurrency(cur) {
			p.add(atField(at, "currency"), ErrUnknownValue, "%q is not an ISO 4217 code such as EUR", c.Currency)
		}
		var perChange, daily int64
		for _, a := range []struct {
			name, value string
			into        *int64
		}{{"per_change", c.PerChange, &perChange}, {"daily", c.Daily, &daily}} {
			if strings.TrimSpace(a.value) == "" {
				continue
			}
			m, err := growth.ParseAmount(a.value)
			if err != nil {
				p.add(atField(at, a.name), ErrUnknownValue, "%v", err)
				continue
			}
			*a.into = m
		}
		if perChange > 0 && daily > 0 && perChange > daily {
			p.add(atField(at, "per_change"), ErrOutOfRange,
				"%s is more than the daily cap %s: one change could never pass", c.PerChange, c.Daily)
		}
	}
}

// atField is a field below a path.
func atField(parent Path, name string) Path { return at(parent, name) }

// validateGrowth holds every connection to the rules of what agents ask for there: its
// approvers are people, and its caps are amounts.
func (c *Company) validateGrowth() error {
	var p problems
	humans := map[string]bool{}
	for role := range c.EachRole() {
		if role.Kind == org.KindHuman {
			humans[role.IdentityKey()] = true
		}
	}
	approvers := func(path Path, handles []string) {
		seen := map[string]bool{}
		for i, handle := range handles {
			here := idx(at(path, "approvers"), i)
			switch {
			case !humans[handle]:
				p.add(here, ErrUnknownValue, "%q is not a person's seat; only people are asked about "+
					"spend, publishing and account changes", handle)
			case seen[handle]:
				p.add(here, ErrConflict, "%q is listed twice", handle)
			}
			seen[handle] = true
		}
	}
	for _, name := range c.Connections() {
		path, connection := entry(field("integrations"), name), c.Integrations.Connections[name]
		approvers(path, connection.Approvers)
		connection.Spend.validate(&p, at(path, "spend"))
	}
	return p.err()
}
