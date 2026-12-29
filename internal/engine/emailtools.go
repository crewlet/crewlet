package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/mailtext"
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
	deps := builtin.EmailDeps{Book: book, On: e.emailOn, Finish: e.finishEmail, Receiver: e.emailReceiver,
		Chart: ChartAuthorityOf(e), Clock: e.FleetTime()}
	if len(c.Config.Email.Signups) > 0 {
		deps.SignUp = e.signUpAddress
	}
	return deps
}

// emailReceiver is whom an agent writes to at an address: one of the company's own people, whose
// very address it is, and otherwise somebody outside. AT THE AGENTS' OWN DOMAIN IT IS NOBODY: an
// agent is asked where the work is, and the other addresses there are the engine's.
func (e *Engine) emailReceiver(ctx context.Context, to mailtext.Address) (email.Party, error) {
	c := e.Company()
	switch {
	case c == nil || c.Config == nil:
		return email.Party{}, errors.New("engine: this server runs no company yet")
	case strings.EqualFold(to.Domain(), c.Config.Email.Domain):
		return email.Party{}, nil
	}
	_, seat, err := e.emailPeople().At(ctx, to)
	switch {
	case err != nil:
		return email.Party{}, fmt.Errorf("engine: whether one of the company's people has an address can't be read: %w", err)
	case seat != "":
		return email.Party{Who: email.WhoPerson, Address: to, Seat: seat}, nil
	}
	return email.Party{Who: email.WhoOutsider, Address: to}, nil
}

// finishEmail makes the email that leaves of what an agent wrote, or says what keeps the text
// from its check. The company's own contact and footer count as read, since they stand in every
// email. WHERE THE SECRETS CAN'T BE READ NOTHING IS MADE: an email that nobody compared with
// them may hold one.
func (e *Engine) finishEmail(ctx context.Context, m email.Message, text string, given []email.Source) (
	finished []byte, faults []string, err error) {

	c := e.Company()
	house := emailHouse(c)
	secrets, err := e.secretsNotIn(ctx, c, house)
	if err != nil {
		return nil, nil, err
	}
	given = append(slices.Clone(given), email.Source{Tool: "the company's settings", Text: house.Contact + "\n" + house.Footer, Seen: true})
	written := text
	if m.Kind != email.KindAnswer { // whose subject is the other side's
		written = m.Subject + "\n" + text
	}
	if m.Kind == email.KindFirst { // whose address is the agent's words too
		faults = mailout.AddressFaults(m.Party.Address, given, secrets)
	}
	if faults = append(faults, mailout.Faults(written, given, redact.NewKnown(secrets, math.MaxInt))...); len(faults) > 0 {
		return nil, faults, nil
	}
	finished, err = mailout.Compose(house, m, text)
	return finished, nil, err
}

// shortestSecret is the fewest characters of a stored secret, or of a line of one, that an email is
// searched for: a shorter one stands in half of all texts, and what a vendor issues is far longer.
const shortestSecret = 8

// secretsNotIn are the values of the company's secret store, as it holds them now, and each line
// of those: a key that an agent quotes from a file rarely comes whole. What the company writes into
// every email of house itself is none, though somebody keeps it there. The letters of the private
// addresses that c lists are among them.
func (e *Engine) secretsNotIn(ctx context.Context, c *Company, house mailout.House) ([]string, error) {
	stored, err := e.secretSnapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("engine: read the secrets that no email may hold: %w", err)
	}
	private, err := e.privateLetters(ctx, c)
	if err != nil {
		return nil, fmt.Errorf("engine: make the private addresses that no email may hold: %w", err)
	}
	said := strings.ToLower(strings.Join([]string{house.Company, house.Domain, house.Contact, house.Footer}, "\n"))
	values := slices.Collect(maps.Values(stored.Values))
	return append(slices.DeleteFunc(append(values, redact.Lines(values)...), func(v string) bool {
		return len(v) < shortestSecret || strings.Contains(said, strings.ToLower(v))
	}), private...), nil
}
