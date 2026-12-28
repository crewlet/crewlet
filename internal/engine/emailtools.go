package engine

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/redact"
)

// WHAT AN AGENT ANSWERS ITS EMAIL THROUGH (internal/agent/builtin/email.go): the book of all
// emails, whether the company has email at this moment, and the email that is made of its words.

// emailToolDeps is what the email tools of c's agents act through, and nothing where c has no
// email: a run that begins then has none of them. One that was going keeps those it began
// with, and each of its calls asks [Engine.emailOn].
func (e *Engine) emailToolDeps(c *Company) builtin.EmailDeps {
	if !c.Config.EmailOn() {
		return builtin.EmailDeps{}
	}
	book, err := e.EmailBook()
	if err != nil {
		log.Warn("email_tools_off", "error", err.Error(), "detail", "this node can't reach the company's emails, so "+
			"the agents it runs can't answer theirs; the error names what it lacks")
		return builtin.EmailDeps{}
	}
	deps := builtin.EmailDeps{Book: book, On: e.emailOn, Finish: e.finishEmail}
	if len(c.Config.Email.Signups) > 0 {
		deps.SignUp = e.signUpAddress
	}
	return deps
}

// mailHouse is the company as its emails say it.
func (c *Company) mailHouse() mailout.House {
	s := c.Config.Email
	return mailout.House{Company: c.Config.Name, Domain: s.Domain, Contact: s.Contact, Footer: s.Footer,
		Agent: func(handle string) string {
			if seat := c.Org.AgentSeatByHandle(handle); seat != nil {
				return seat.Name
			}
			return ""
		}}
}

// finishEmail makes the email that leaves of what an agent wrote, or says what keeps the text
// from its check. The company's own contact and footer count as read, since they stand in every
// email. WHERE THE SECRETS CAN'T BE READ NOTHING IS MADE: an email that nobody compared with
// them may hold one.
func (e *Engine) finishEmail(ctx context.Context, m email.Message, text string, given []email.Source) (
	finished []byte, faults []string, err error) {

	house := e.Company().mailHouse()
	held, err := e.secretsNotIn(ctx, house)
	if err != nil {
		return nil, nil, err
	}
	given = append(slices.Clone(given), email.Source{Tool: "the company's settings", Text: house.Contact + "\n" + house.Footer, Seen: true})
	if faults = mailout.Faults(text, given, held); len(faults) > 0 {
		return nil, faults, nil
	}
	finished, err = mailout.Compose(house, m, text)
	return finished, nil, err
}

// shortestSecret is the fewest characters of a stored secret that an email is searched for: a
// shorter one stands in half of all texts, and what a vendor issues is far longer.
const shortestSecret = 8

// secretsNotIn finds the values of the company's secret store in a text, as the store holds
// them now. What the company writes into every email of house itself is none, though somebody
// keeps it there.
func (e *Engine) secretsNotIn(ctx context.Context, house mailout.House) (*redact.Known, error) {
	stored, err := e.secretSnapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("engine: read the secrets that no email may hold: %w", err)
	}
	said := strings.Join([]string{house.Company, house.Domain, house.Contact, house.Footer}, "\n")
	var values []string
	for _, v := range stored.Values {
		if len(v) >= shortestSecret && !strings.Contains(said, v) {
			values = append(values, v)
		}
	}
	return redact.NewKnown(values, math.MaxInt), nil
}
