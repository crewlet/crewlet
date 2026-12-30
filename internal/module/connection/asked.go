package connection

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/words"
)

// asked has the module's program look at what the company gave, and keeps what it
// finds.
func (c *Connection) asked(ctx context.Context, p Pass) ([]integration.Finding, error) {
	var answer *ask.CompanyAnswer
	err := c.keeping(ctx, p, func(keep ask.Keeper) (err error) {
		answer, err = p.Asker.Company(ctx, keep)
		return err
	})
	if err != nil {
		return nil, err
	}
	return c.found(answer, p.Now), nil
}

// registered has the module's program see to it that the vendor sends its events here.
func (c *Connection) registered(ctx context.Context, p Pass) ([]integration.Finding, error) {
	var findings []integration.Finding
	err := c.keeping(ctx, p, func(keep ask.Keeper) (err error) {
		findings, err = c.hooked(ctx, p.Asker, "", p.PublicURL, keep)
		return err
	})
	return findings, err
}

// hooked has the module's program see to it that the vendor sends its events to agent's own
// address, or to the company's where none is named, and is what stands in the way of that.
//
// ONE WITHOUT AN ANSWER IS A FINDING, where the same at the company's check ends the
// look: nothing else that a pass does needs a webhook.
func (c *Connection) hooked(
	ctx context.Context, asker *ask.Asker, agent, base string, keep ask.Keeper,
) ([]integration.Finding, error) {
	answer, err := asker.KeepWebhook(ctx, agent, base+c.Inbound(agent), keep)
	if run, ok := errors.AsType[*host.RunError](err); ok {
		return []integration.Finding{c.unsettled(agent, c.why(err, run))}, nil
	}
	if err != nil {
		return nil, err
	}
	var findings []integration.Finding
	if r := answer.Refused; r != nil {
		findings = append(findings, integration.Finding{
			Kind: integration.FindingIngressBlocked, Subject: c.subject(agent), Title: "Webhook refused",
			Detail: unstopped(r.Said), Remedy: c.todo(r.Remedy), ActionURL: r.URL,
		})
	}
	return append(findings, c.seen(agent, answer.Found)...), nil
}

// unsettled is that nobody could say whether such an address's events arrive, and why.
func (c *Connection) unsettled(agent, why string) integration.Finding {
	return integration.Finding{
		Kind: integration.FindingIngressPending, Subject: c.subject(agent), Title: "Webhook not settled",
		Detail: "The " + c.Module.Title + " module could not see to it that events arrive: " + unstopped(why),
		Remedy: "Wait for the next try, or check again",
	}
}

// subject is whose a finding is: agent's, or the connection's where none is named.
func (c *Connection) subject(agent string) string { return cmp.Or(agent, "integrations."+c.Name) }

// Unregister has the module's program take the webhook away that it registered at
// address, where it did. A connection whose setup nobody finished has none. One that stays
// is told in a person's words ([integration.Plain]).
func (c *Connection) Unregister(ctx context.Context, asker *ask.Asker, read Lookup, address string) error {
	if !c.Made || !c.Module.Webhook.Registers(module.AddressCompany) {
		return nil
	}
	if asker == nil {
		return fmt.Errorf("%s: nothing here asks the module's program to take its webhook away", c.Name)
	}
	if none, err := c.unfinished(ctx, read, asker.Sender); err != nil || none {
		return err
	}
	app := c.Module.Title
	answer, err := asker.RemoveWebhook(ctx, ask.Agent{}, address)
	if err != nil {
		return integration.Because(app+"'s webhook may still be there", c.told(err))
	}
	if r := answer.Refused; r != nil {
		says := app + "'s webhook is still there: " + unstopped(r.Said) + ". " + c.todo(r.Remedy)
		return &integration.Plain{Says: says + ", then disconnect again.", Err: errors.New(says)}
	}
	return nil
}

// keeping asks something whose answer may bring values to keep, and seals them where p
// may write. What asks has no keeper where p only looks. It may ask several things at once:
// their values are sealed one after the other.
func (c *Connection) keeping(ctx context.Context, p Pass, asks func(keep ask.Keeper) error) error {
	if p.Asker == nil {
		return fmt.Errorf("%s: this look has nothing to ask the module's program with", c.Name)
	}
	var (
		keep    ask.Keeper
		sealing sync.Mutex
		changed bool
	)
	if p.Seal != nil {
		keep = func(ctx context.Context, agent, name, value string) error {
			sealing.Lock()
			defer sealing.Unlock()
			wrote, err := c.record(ctx, p.Seal, agent, name, value)
			changed = changed || wrote
			return err
		}
	}
	err := asks(keep)
	sealing.Lock()
	defer sealing.Unlock()
	if changed {
		// What is sealed by now is there for good, whatever came of the question.
		err = errors.Join(err, p.Seal.Flush(ctx))
	}
	return err
}

// found is what a program's answer leaves for a person to do.
func (c *Connection) found(answer *ask.CompanyAnswer, now time.Time) []integration.Finding {
	connection := "integrations." + c.Name
	findings := c.expiring(answer.Ends, now)
	if r := answer.Refused; r != nil {
		findings = append(findings, integration.Finding{
			Kind: integration.FindingCredentialRejected, Subject: connection, Title: "Setup refused",
			Detail: unstopped(r.Said),
			Remedy: c.fix(r.Remedy), ActionURL: r.URL,
		})
	}
	return append(findings, c.seen("", answer.Found)...)
}

// seen is what a program found that somebody has to see to, of agent or of the connection
// where none is named.
func (c *Connection) seen(agent string, found []ask.Found) []integration.Finding {
	var findings []integration.Finding
	for _, f := range found {
		subject := c.subject(agent)
		if f.About != "" {
			subject = c.path("settings", f.About)
		}
		findings = append(findings, integration.Finding{
			Kind: f.Kind, Subject: subject, Title: unstopped(f.Title), Detail: unstopped(f.Said),
			Remedy: c.todo(f.Remedy), ActionURL: f.URL,
		})
	}
	return findings
}

// todo is what a program has somebody do about something it found, where it says that.
func (c *Connection) todo(remedy string) string {
	return cmp.Or(unstopped(remedy), "Look at "+c.Module.Title)
}

// fix is what a program has somebody do about a no to what the form holds.
func (c *Connection) fix(remedy string) string {
	return cmp.Or(unstopped(remedy), "Check each answer against "+c.Module.Title)
}

// unstopped is a program's sentence as a finding has it, without its full stop.
func unstopped(s string) string { return strings.TrimRight(s, ". ") }

// tried is what a program's look at the form says to the person who asked for it.
func (c *Connection) tried(answer *ask.CompanyAnswer, err error) (setup.Verdict, error) {
	if err != nil {
		return c.untold(err)
	}
	if answer.Refused != nil {
		return c.untold(answer.Refused)
	}
	var details []setup.Detail
	for _, f := range answer.Facts {
		details = append(details, setup.Fact{Label: f.Label, Value: unstopped(f.Value)})
	}
	if !answer.Ends.IsZero() {
		details = append(details, setup.Expiry(answer.Ends, time.Now())...)
	}
	partly := false
	for _, f := range answer.Found {
		details = append(details, setup.Warning{Title: unstopped(f.Said) + ".", Action: c.todo(f.Remedy) + ".", ActionURL: f.URL})
		// WHAT THE PASS WOULD NOT CALL READY IS NOT "WORKS" HERE: a key that is refused
		// beside one that is taken, or a right that is short.
		phase, _ := f.Kind.Verdict()
		partly = partly || phase != integration.PhaseReady
	}
	if partly {
		return setup.Partly("Not everything works.", details...), nil
	}
	return c.accepted(answer.Heard, c.asksLater(), details), nil
}

// accepted is a look that found nothing wrong. THE VENDOR ACCEPTS WHAT IT WAS ASKED ABOUT: where
// the run heard nothing of it this is neither a yes nor a no, and later says when it is asked.
func (c *Connection) accepted(heard ask.Heard, later string, details []setup.Detail) setup.Verdict {
	switch {
	case heard.Anything:
		return setup.Works("Works. "+c.Module.Title+" accepts it.", details...)
	case heard.Silent != nil:
		return c.outOfReach(heard.Silent, heard.Silent.Error())
	}
	return setup.Unchecked(later, details...)
}

// asksLater is when the vendor is asked about a company's form that gives nothing to ask it yet.
func (c *Connection) asksLater() string {
	app, on := c.Module.Title, false
	for _, agent := range c.agents() {
		on = on || agent.on
	}
	switch {
	case !c.EachAgent():
		return "Nothing to test yet. Crewlet asks " + app + " once something needs it."
	case on:
		return "Nothing to test here. Crewlet asks " + app + " for each agent that is on."
	}
	return "Nothing to test yet. Crewlet asks " + app + " once an agent is on."
}

// untold is a run that came to no answer, or to the program's word that the vendor won't.
func (c *Connection) untold(err error) (setup.Verdict, error) {
	if refused, ok := errors.AsType[*ask.Refused](err); ok {
		return c.no(refused), nil
	}
	if away, ok := errors.AsType[*ask.Unreached](err); ok {
		return c.outOfReach(away.No, away.Said()), nil
	}
	run, ok := errors.AsType[*host.RunError](err)
	if !ok || host.Unready(err) {
		return setup.Verdict{}, err
	}
	return c.undecided(run.Why), nil
}

// undecided is a look that came to nothing, for why.
func (c *Connection) undecided(why string) setup.Verdict {
	return setup.Unreachable("The "+c.Module.Title+" module could not say whether this works.", setup.Said(why))
}

// no is a program's word that the vendor won't.
func (c *Connection) no(r *ask.Refused) setup.Verdict {
	return setup.Refused(c.Module.Title+" does not work with this.",
		setup.Warning{Title: unstopped(r.Said) + ".", Action: c.fix(r.Remedy) + ".", ActionURL: r.URL})
}

// triedAs is [Connection.tried] for the form of agent, with what value has in it, of whose
// account the program said seen.
func (c *Connection) triedAs(agent string, seen *ask.Seen, err error, value func(string) string, read Lookup) (setup.Verdict, error) {
	app := c.Module.Title
	switch {
	case err != nil:
		return c.untold(err)
	case seen.Refused != nil:
		return c.untold(seen.Refused)
	case seen.Failed != "":
		if no := seen.Heard.Behind(seen.Failed); no != nil {
			return c.outOfReach(no, seen.Failed), nil
		}
		return c.undecided(seen.Failed), nil
	case !seen.There:
		return c.nobody(agent, seen.Heard, value, read), nil
	case !seen.On:
		return setup.Refused(app+" has turned this account off.", setup.Warning{Action: "Turn it on there, then test again."}), nil
	}
	has := seataccess.Desired{Level: seen.Level, Scope: seen.Scope, Grants: grantsOf(seen.Access)}
	if no, other := c.other(has, c.agents()[agent].want); other {
		return no, nil
	}
	details := []setup.Detail{setup.Fact{Label: "Signs in as", Value: cmp.Or(seen.Name, seen.ID)}}
	if !seen.Ends.IsZero() {
		details = append(details, setup.Expiry(seen.Ends, time.Now())...)
	}
	return c.accepted(seen.Heard, "Nothing to test yet. Crewlet asks "+app+" once this agent works there.", details), nil
}

// nobody is a program's word that the vendor has no account for what value has in agent's form.
// It counts for nothing where the vendor did not answer.
//
// IT IS SAID OF THE KEY WHERE ONE STANDS THERE. A program answers so for one that is good no
// longer, and a pass then asks for another ([session.seen]); whoever is at the form has just
// pasted it. Without one the form only names an account, and there is none by that name.
func (c *Connection) nobody(agent string, heard ask.Heard, value func(string) string, read Lookup) setup.Verdict {
	if !heard.Anything && heard.Silent != nil {
		return c.outOfReach(heard.Silent, heard.Silent.Error())
	}
	app := c.Module.Title
	var keys []words.Said
	for _, s := range (vendor{c}).provedBy() {
		if value(s.Name) != "" {
			keys = append(keys, words.Said("this "+(setup.Requirement{Field: s.Name, Label: s.Label}).Noun()))
		}
	}
	again := "Make a new one at " + app + " and paste it here."
	switch len(keys) {
	case 0:
		return setup.Refused(app+" has no account for this.", setup.Warning{Action: c.fix("") + "."})
	case 1:
	default:
		again = "Make new ones at " + app + " and paste them here."
	}
	return setup.Refused(app+" did not accept "+words.And(keys)+".", setup.Warning{Action: again, ActionURL: c.keyPage(agent, read)})
}

// keyPage is where a person makes what agent signs in with: the page that its form's steps
// link. It is "" where they link several, since nothing says which of them is the key's, and
// where the address takes an answer that the form has yet to put there ([Connection.wording]).
func (c *Connection) keyPage(agent string, read Lookup) string {
	page := ""
	for _, step := range c.Steps(agent, read) {
		for _, link := range step.Text.URLs() {
			if page != "" && link != page || strings.Contains(link, "{") {
				return ""
			}
			page = link
		}
	}
	return page
}

// other refuses an account that may do something else at the vendor than its agent is to
// have there.
func (c *Connection) other(has, want seataccess.Desired) (setup.Verdict, bool) {
	v := vendor{c}
	var said string
	switch {
	case v.hasLevels() && has.Level == "":
		said = "Its account has no level that Crewlet knows, and you chose " + v.levelNamed(want.Level) + "."
	case v.hasLevels() && !want.SameLevel(has):
		said = "Its account has the level " + v.levelNamed(has.Level) + ", and you chose " + v.levelNamed(want.Level) + "."
	case c.Module.Reach() != nil && !want.SameScope(has), c.Module.Grantable() != nil && !seataccess.SameGrants(want.Grants, has.Grants):
		said = "Its account may do something else than you chose here."
	default:
		return setup.Verdict{}, false
	}
	return setup.Refused(said, setup.Warning{Action: "Change that at " + c.Module.Title + ", or choose here what it has there."}), true
}
