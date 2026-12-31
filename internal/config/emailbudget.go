package config

import (
	"encoding/json"
	"fmt"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/period"
)

// EmailBudget is how many emails may pass in each direction: the company's
// (`email.budget`), every agent's (`email.seat_budget`) or one agent's (its role's
// `email_budget`). One that is received counts from when it has passed the spam rules, so
// what they refuse is taken from nobody's share, and one that is sent counts once, however
// often its delivery is tried. The windows are a token budget's ([TokenBudget]).
//
// A DIRECTION WITH NO FIGURE KEEPS ITS DEFAULT, however it comes to have none: left out,
// `{}`, a line somebody has not finished, or the last figure taken away by a merge patch.
// A token budget with none has no ceiling, but a company that writes no figure here must
// not be one whose agents can send without end. A direction with a figure replaces its
// default whole. [Company.EmailCeilings] and [Company.SeatEmailCeilings] are what the
// engine reads.
type EmailBudget struct {
	Received EmailsReceived `yaml:"received,omitempty" json:"received,omitzero" desc:"The emails that may come in, counted once they have passed the spam rules. With no figure, the default, which for one agent is email.seat_budget's."`
	Sent     EmailsSent     `yaml:"sent,omitempty" json:"sent,omitzero" desc:"The emails that may go out, each counted once however often its delivery is tried. With no figure, the default, which for one agent is email.seat_budget's."`
}

// EmailsReceived is one budget's ceilings on what comes in.
type EmailsReceived struct {
	Day   *int `yaml:"day,omitempty" json:"day,omitempty" js:"min=1" desc:"Most emails one day may bring, local midnight to midnight on the company clock. Absent beside another window = no daily ceiling; 0 is refused."`
	Week  *int `yaml:"week,omitempty" json:"week,omitempty" js:"min=1" desc:"Most emails one ISO week (from Monday, on the company clock) may bring. Absent beside another window = no weekly ceiling; 0 is refused."`
	Month *int `yaml:"month,omitempty" json:"month,omitempty" js:"min=1" desc:"Most emails one calendar month (on the company clock) may bring. Absent beside another window = no monthly ceiling; 0 is refused."`
}

// EmailsSent is one budget's ceilings on what goes out.
type EmailsSent struct {
	Day   *int `yaml:"day,omitempty" json:"day,omitempty" js:"min=1" desc:"Most emails sent in one day, local midnight to midnight on the company clock. Absent beside another window = no daily ceiling; 0 is refused."`
	Week  *int `yaml:"week,omitempty" json:"week,omitempty" js:"min=1" desc:"Most emails sent in one ISO week (from Monday, on the company clock). Absent beside another window = no weekly ceiling; 0 is refused."`
	Month *int `yaml:"month,omitempty" json:"month,omitempty" js:"min=1" desc:"Most emails sent in one calendar month (on the company clock). Absent beside another window = no monthly ceiling; 0 is refused."`
}

// The words of the two directions in a refusal and in advice.
var (
	countsReceived = counts{Counted: org.Counted{Unit: "email", Key: "received", Default: true},
		day: defaultCompanyReceived, month: 4000, refused: "an email", limit: "limit on received emails"}
	countsSent = counts{Counted: org.Counted{Unit: "email", Key: "sent", Default: true},
		day: defaultCompanySent, month: 20_000, refused: "an email", limit: "limit on sent emails"}
)

// The defaults, each a day's emails. An agent has none for what it receives: each email in
// counts in the company's own, and how many people write to one agent is not its doing.
const (
	// defaultCompanyReceived bounds what others can make the company pay for in a day:
	// each email in is read by the checking model, at times by a second one, and wakes an
	// agent for a turn.
	defaultCompanyReceived = 200
	// defaultCompanySent is a fifth of the 5,000 a day to Gmail that make a domain a bulk
	// sender there, with everything below the company's main domain counted together, and
	// for good after one such day (support.google.com/mail/answer/14229414).
	defaultCompanySent = 1000
	// defaultSeatSent leaves the others nine tenths of the company's day when one agent
	// sends without end.
	defaultSeatSent = defaultCompanySent / 10
)

// emailBudgetFields decodes the mapping without re-entering [EmailBudget.UnmarshalYAML];
// see [phaseLLMFields] for why a distinct type is the way.
type emailBudgetFields EmailBudget

// UnmarshalYAML reads the two directions, and EXISTS FOR A REFUSAL, as
// [windowCeilings.readYAML] does: a budget written as one of tokens is, one number or its
// windows, doesn't say whether it is of the emails that come in or of those that go out.
func (b *EmailBudget) UnmarshalYAML(node *yaml.Node) error {
	for node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	if node.Tag == "!!null" {
		*b = EmailBudget{}
		return nil
	}
	if node.Kind != yaml.MappingNode || namesWindow(node) {
		return nodeFault(node, fmt.Sprintf("a budget of emails says which ones it counts: write its "+
			"ceilings under `received`, `sent` or both, e.g. `{received: {day: %d}, sent: {day: %d}}`",
			defaultCompanyReceived, defaultCompanySent))
	}
	var fields emailBudgetFields
	if err := decodeKnown(node, &fields); err != nil {
		return err
	}
	*b = EmailBudget(fields)
	return nil
}

// namesWindow is whether one of mapping's own keys is a calendar window.
func namesWindow(mapping *yaml.Node) bool {
	for i := 0; i < len(mapping.Content); i += 2 {
		if period.Period(mapping.Content[i].Value).Valid() {
			return true
		}
	}
	return false
}

// UnmarshalYAML reads one direction ([windowCeilings.readYAML]).
func (b *EmailsReceived) UnmarshalYAML(node *yaml.Node) error {
	return (*windowCeilings)(b).readYAML(node, countsReceived)
}

// UnmarshalJSON reads one direction ([windowCeilings.readJSON]).
func (b *EmailsReceived) UnmarshalJSON(data []byte) error {
	return (*windowCeilings)(b).readJSON(data, countsReceived)
}

// UnmarshalYAML reads one direction ([windowCeilings.readYAML]).
func (b *EmailsSent) UnmarshalYAML(node *yaml.Node) error {
	return (*windowCeilings)(b).readYAML(node, countsSent)
}

// UnmarshalJSON reads one direction ([windowCeilings.readJSON]).
func (b *EmailsSent) UnmarshalJSON(data []byte) error {
	return (*windowCeilings)(b).readJSON(data, countsSent)
}

var (
	_ yaml.Unmarshaler = (*EmailBudget)(nil)
	_ yaml.Unmarshaler = (*EmailsReceived)(nil)
	_ json.Unmarshaler = (*EmailsReceived)(nil)
	_ yaml.Unmarshaler = (*EmailsSent)(nil)
	_ json.Unmarshaler = (*EmailsSent)(nil)
)

// EmailCeilings is how many emails may pass in each direction, as the engine reads a
// budget: the ceiling of every calendar window that has one, and nil for a direction
// with no limit.
type EmailCeilings struct {
	Received, Sent map[period.Period]int
}

// EmailCeilings is what all the company's agents together are held to.
func (c *Company) EmailCeilings() EmailCeilings {
	return EmailCeilings{
		Received: ceilingsOr(aDay(defaultCompanyReceived), c.Email.Budget.received()),
		Sent:     ceilingsOr(aDay(defaultCompanySent), c.Email.Budget.sent()),
	}
}

// SeatEmailCeilings is what the agent called handle is held to, on top of the company's:
// each direction from its role's `email_budget`, or else from `email.seat_budget`, or else
// the default. A handle that nobody has is answered as an agent's whose role writes
// nothing, so whoever asks about one that has just gone is not told of no limit.
func (c *Company) SeatEmailCeilings(handle string) EmailCeilings {
	var own EmailBudget
	for role := range c.EachRole() {
		if role.Seat().Handle() == handle {
			own = role.EmailBudget
			break
		}
	}
	every := c.Email.SeatBudget
	return EmailCeilings{
		Received: ceilingsOr(nil, own.received(), every.received()),
		Sent:     ceilingsOr(aDay(defaultSeatSent), own.sent(), every.sent()),
	}
}

// EmailBudgetKey is the setting that somebody's emails of one direction, `received` or `sent`, are
// held to: the company's where handle is empty, and of an agent that of its role where it has a
// figure, which own says, or else that of every agent, where the default is changed too.
func (c *Company) EmailBudgetKey(handle, direction string) (key string, own bool) {
	if handle == "" {
		return "email.budget." + direction, true
	}
	for role := range c.EachRole() {
		if role.Seat().Handle() != handle {
			continue
		}
		for _, way := range role.EmailBudget.directions(EmailCeilings{}) {
			if way.Key == direction && way.written.ceilings() != nil {
				return "email_budget." + direction, true
			}
		}
		break
	}
	return "email.seat_budget." + direction, false
}

func (b EmailBudget) received() windowCeilings { return windowCeilings(b.Received) }
func (b EmailBudget) sent() windowCeilings     { return windowCeilings(b.Sent) }

// aDay is a budget of n in a day.
func aDay(n int) map[period.Period]int { return map[period.Period]int{period.Day: n} }

// ceilingsOr is the ceilings of the first budget that has a figure, and otherwise where none
// has.
func ceilingsOr(otherwise map[period.Period]int, budgets ...windowCeilings) map[period.Period]int {
	for _, b := range budgets {
		if ceilings := b.ceilings(); ceilings != nil {
			return ceilings
		}
	}
	return otherwise
}

// emailDirection is one direction of a budget as it is judged: what it counts, what was
// written, and the company's ceilings on the same emails.
type emailDirection struct {
	counts
	written windowCeilings
	company map[period.Period]int
	// passes is what an email does in this direction ("sends").
	passes string
}

// directions is both directions of b beside company's.
func (b EmailBudget) directions(company EmailCeilings) []emailDirection {
	return []emailDirection{
		{countsReceived, b.received(), company.Received, "receives"},
		{countsSent, b.sent(), company.Sent, "sends"},
	}
}

// validate holds what is written of b to a budget's rules ([org.CeilingFaults]).
func (b EmailBudget) validate(path Path) error {
	var p problems
	for _, way := range b.directions(EmailCeilings{}) {
		p.wrap(way.written.validate(at(path, way.Key), way.counts))
	}
	return p.err()
}

// validateEmailBudgets holds every email budget of the company to a budget's rules, and
// refuses one on a person's seat: a person has no address here, so it would read as a
// limit and hold nobody.
func (c *Company) validateEmailBudgets(path Path) error {
	var p problems
	p.wrap(c.Email.Budget.validate(at(path, "budget")))
	p.wrap(c.Email.SeatBudget.validate(at(path, "seat_budget")))
	for role, path := range c.EachRole() {
		path = at(path, "email_budget")
		switch {
		case role.Kind != org.KindHuman:
			p.wrap(role.EmailBudget.validate(path))
		case role.EmailBudget != EmailBudget{}:
			p.add(path, ErrConflict, "a human seat has no email budget: only agents have an "+
				"address. Remove the field, or make the seat an agent seat")
		}
	}
	return p.err()
}

// emailBudgetWarnings is every ceiling on emails that can never refuse one, as
// [Company.budgetWarnings] is of tokens: one that another in the same budget always
// reaches first, and an agent's at or above the company's, since every email of an
// agent's is the company's too. What is judged is what is written, against what the
// company is held to, its defaults included.
func (c *Company) emailBudgetWarnings() []Warning {
	var out []Warning
	company := c.EmailCeilings()
	judge := func(b EmailBudget, path Path, whose, key, who string) {
		for _, way := range b.directions(company) {
			here := at(path, way.Key)
			out = append(out, way.written.warnings(here, whose, way.counts)...)
			if who == "" {
				continue
			}
			for _, idle := range idleUnder(way.company, way.written.ceilings()) {
				w := emailUnderCompanyAdvice.raise(at(here, string(idle.Window)), idle.sentence(idleWords{
					key: key + "." + way.Key, company: "email.budget." + way.Key, refused: who + " an email",
					counted: fmt.Sprintf("every email %s %s is the company's too", who, way.passes), held: who,
					lower: "Lower it"}))
				w.Item = limitItem(whose, idle.Window, way.limit)
				out = append(out, w)
			}
		}
	}
	path := field("email")
	judge(c.Email.Budget, at(path, "budget"), "company", "email.budget", "")
	judge(c.Email.SeatBudget, at(path, "seat_budget"), "every agent's", "email.seat_budget", "an agent")
	for role, path := range c.EachRole() {
		seat := role.Seat()
		if !seat.IsAgent() {
			continue
		}
		before := len(out)
		judge(role.EmailBudget, at(path, "email_budget"), "", fmt.Sprintf("seat %q's email_budget", seat.Handle()), "this seat")
		for i := before; i < len(out); i++ {
			out[i].Seat = seat.Handle()
		}
	}
	return out
}

// emailUnderCompanyAdvice is the words of an agent's ceiling the company's leaves idle. They
// don't say to remove it, as a token budget's do: with no figure of its own, an agent is
// held to the default, which is less.
var emailUnderCompanyAdvice = says("Email limits at or above the company's",
	"The company's limit on emails is always reached first, so this one never holds an agent "+
		"back. To hold one back, lower it below the company's.")
