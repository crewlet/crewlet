package connection

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/words"
)

// Sealer keeps the values nobody types.
type Sealer interface {
	// Create seals value where nothing is sealed under name yet, in one step
	// of the store's, and reports whether it did.
	Create(ctx context.Context, name, value string) (bool, error)

	// Record seals value under name, whatever is there.
	Record(ctx context.Context, name, value string) error

	// Value is what is sealed under name.
	Value(ctx context.Context, name string) (string, bool, error)

	// Flush ends a run of writes, and has the engine read what they changed.
	Flush(ctx context.Context) error
}

// Pass is one look at a connection.
type Pass struct {
	Read   Lookup
	Sender *call.Caller

	// Asker asks the module's program, and is nil for a module without one.
	Asker *ask.Asker

	// Seal is nil for a look that only looks, as Check now does: nothing is
	// made then, and nothing the vendor's answer brings is kept.
	Seal Sealer

	// PublicURL is this deployment's own address, empty where it has none,
	// and PublicURLKey the setting it comes from.
	PublicURL, PublicURLKey string

	// Projects are those of the company's chart, where this connection is its tracker,
	// and Spaces the page spaces that the company names, where it is its wiki. Each is nil
	// at every other.
	Projects, Spaces []org.Declared

	Now time.Time
}

// Converge makes the secrets the engine makes for the connection, asks the
// vendor whether the company's credentials work, and says what is left for a
// person to do. An error is a look that saw nothing: it is made again. One that is the
// vendor's silence says so in a person's words ([integration.Plain]).
func (c *Connection) Converge(ctx context.Context, p Pass) ([]integration.Finding, error) {
	findings, err := c.converge(ctx, p)
	return findings, c.plainly(err)
}

func (c *Connection) converge(ctx context.Context, p Pass) ([]integration.Finding, error) {
	if !c.Made {
		return nil, integration.ErrNotConfigured
	}
	if p.Seal != nil {
		if err := c.make(ctx, p.Seal, ""); err != nil {
			return nil, err
		}
	}
	if c.Base != nil {
		if lacks, err := c.Base.lacks(ctx, p.Read, p.Sender, "base."); err != nil {
			return nil, err
		} else if lacks {
			// ITS OWN PAGE SAYS WHAT IS LEFT THERE. Nothing here works before that.
			return []integration.Finding{c.baseFinding("Setup of "+c.Base.Module.Title+" is not finished",
				c.Module.Title+" works with the company's connection to "+c.Base.Module.Title+", which still lacks a part of its setup",
				"Finish the setup of "+c.Base.Module.Title)}, nil
		}
	}
	findings := []integration.Finding{}
	answers := c.answered(p.Read, "")
	left := c.Module.Company.Unanswered(answers)
	if len(left) > 0 {
		findings = append(findings, integration.Finding{
			Kind: integration.FindingCredentialMissing, Subject: "integrations." + c.Name,
			Title:  "Setup is not finished",
			Detail: c.Module.Title + " does not work until it has its " + words.And(labels(left)),
			Remedy: "Fill in what is missing",
		})
	}
	// The document refuses a wrong answer, but not one it only names: a
	// variable's value is first seen here.
	wrong := c.Module.Company.Judge(module.Answered{Values: answers, Agent: c.HasAgent})
	for _, fault := range wrong {
		findings = append(findings, integration.Finding{
			Kind: integration.FindingCredentialMissing, Subject: c.path("settings", fault.Setting),
			Title: "Wrong answer in the setup", Detail: fault.Says, Remedy: "Correct it",
		})
	}
	if c.Module.Webhook != nil && p.PublicURL == "" {
		key := setup.BaseKey(p.PublicURLKey)
		findings = append(findings, integration.Finding{
			Kind: integration.FindingIngressBlocked, Subject: key,
			Title: "No public address",
			Detail: "This deployment has no public address, so " + c.Module.Title + " has none to send its events to " +
				"and nobody hears of them",
			Remedy: "Set " + key,
		})
	}
	if len(wrong) > 0 || len(left) > 0 && c.Module.Company.Check.Asks() {
		// A request made with a wrong answer would be refused for it, and a program
		// can't tell half a form from one that does not work.
		return findings, nil
	}
	var signIn []integration.Finding
	if len(left) == 0 {
		found, stands, err := c.signedIn(ctx, p)
		if err != nil || !stands {
			return append(findings, found...), err
		}
		signIn = found
	}
	checked, err := c.check(ctx, p)
	no := refuses(checked)
	if (err != nil || no) && !refuses(signIn) && len(left) == 0 {
		// WHAT THE VENDOR TOOK BACK BEFORE ITS TIME shows only once it refuses a request.
		if found, _, unread := c.signedIn(ctx, p); unread == nil && refuses(found) {
			return append(findings, found...), nil
		}
	}
	findings = append(findings, signIn...)
	if slices.ContainsFunc(findings, func(f integration.Finding) bool { return f.Kind == integration.FindingGrantShort }) {
		// WHAT NOBODY ALLOWED IS WHY THE VENDOR SAYS NO, and is told once.
		checked = slices.DeleteFunc(checked, func(f integration.Finding) bool { return f.Title == signInMayNot })
	}
	findings = append(findings, checked...)
	if err != nil || len(left) > 0 || no {
		// The vendor would say no to all that follows for the same reason.
		return findings, err
	}
	if c.Module.Webhook.Registers(module.AddressCompany) && p.PublicURL != "" {
		hooked, unhooked := c.registered(ctx, p)
		findings = append(findings, hooked...)
		if unhooked != nil {
			return findings, unhooked
		}
	}
	lacking, err := c.lacking(ctx, p)
	return append(findings, lacking...), err
}

// baseFinding is what is wrong with the connection that c rests on, which is where it is
// put right.
func (c *Connection) baseFinding(title, detail, remedy string) integration.Finding {
	return integration.Finding{Kind: integration.FindingCredentialMissing, Subject: "integrations." + c.Base.Name,
		Title: title, Detail: detail, Remedy: remedy}
}

// refuses reports that the vendor doesn't take what the company signs in with.
func refuses(findings []integration.Finding) bool {
	return slices.ContainsFunc(findings, func(f integration.Finding) bool { return f.Kind == integration.FindingCredentialRejected })
}

// labels is what the form calls each of these settings.
func labels(of []*module.Setting) []string {
	out := make([]string, len(of))
	for i, s := range of {
		out[i] = s.Label
	}
	return out
}

// make makes each secret the engine makes for agent, or for the company where
// none is named, where none is sealed yet.
func (c *Connection) make(ctx context.Context, seal Sealer, agent string) error {
	party, _ := c.party(agent)
	made := false
	for _, keep := range party.Keeps {
		if keep.Make == "" {
			continue
		}
		name := c.SecretName(keep.Name, agent)
		if _, held, err := seal.Value(ctx, name); err != nil {
			return fmt.Errorf("reading %s: %w", name, err)
		} else if held {
			continue
		}
		secret, err := keep.Make.New(time.Now())
		if err != nil {
			return fmt.Errorf("making %s: %w", name, err)
		}
		if _, err := seal.Create(ctx, name, secret); err != nil {
			return fmt.Errorf("keeping %s: %w", name, err)
		}
		made = true
	}
	if !made {
		return nil
	}
	return seal.Flush(ctx)
}

// check has what the company signs in with fetched, where that uses something up, then
// makes the company's check, where the module has one and everything it is made with is
// there, and keeps what its answer brings.
func (c *Connection) check(ctx context.Context, p Pass) ([]integration.Finding, error) {
	for _, keep := range c.Module.Company.Keeps {
		if !keep.Issued.Spends() {
			continue
		}
		// NO TEST TRIED WHAT IT IS FETCHED WITH, so this does, whatever the check is made with.
		err := p.Sender.Ready(ctx, keep.Name)
		if _, missing := errors.AsType[*module.Missing](err); err != nil && !missing {
			return c.refused(err)
		}
	}
	check := c.Module.Company.Check
	switch {
	case check == nil:
		return nil, nil
	case check.Asks():
		return c.asked(ctx, p)
	}
	answer, err := p.Sender.Send(ctx, &check.Request, call.For{})
	if missing, ok := errors.AsType[*module.Missing](err); ok {
		if setting, keep := c.Module.Find(missing.Place); setting != nil || keep != nil && keep.SignIn != nil || p.Seal == nil {
			// Among what is left to do already, or made by the first look that may
			// write.
			return nil, nil
		}
	}
	if err != nil {
		return c.refused(err)
	}
	if p.Seal != nil {
		if err := c.keep(ctx, p.Seal, check, answer, ""); err != nil {
			return nil, err
		}
	}
	ends, _ := expiry(check, answer, p.Now)
	return c.expiring(ends, p.Now), nil
}

// expiring tells that what the company signs in with ends soon, nothing where ends
// is the zero time.
func (c *Connection) expiring(ends, now time.Time) []integration.Finding {
	if !integration.ExpiresSoon(ends, now) {
		return nil
	}
	subject, remedy := c.subject(""), "Create its replacement and paste it here"
	if c.needsSignIn() != nil {
		subject, remedy = c.signInSubject(), "Sign in again"
	}
	return []integration.Finding{{
		Kind: integration.FindingCredentialExpiring, Subject: subject,
		Title: "Credential expires soon",
		Detail: "What Crewlet signs in to " + c.Module.Title + " with ends on " + ends.Format(time.DateOnly) +
			", and nothing works there from then on",
		Remedy: remedy, ExpiresAt: ends,
	}}
}

// refused is a check the vendor said no to, as what a person has to do about
// it. A vendor that did not answer, or asked to wait, said nothing about the
// credentials, and is asked again.
func (c *Connection) refused(err error) ([]integration.Finding, error) {
	no, ok := errors.AsType[*call.Error](err)
	if !ok || no.Outcome == module.Down || no.Outcome == module.Busy {
		return nil, err
	}
	if no.OfBase {
		f := c.baseFinding("Crewlet can't sign in to "+c.Base.Module.Title,
			c.Module.Title+" works with the company's connection to "+c.Base.Module.Title+", which does not take what Crewlet signs in with",
			"Repair the setup of "+c.Base.Module.Title)
		f.Kind, f.Detail = integration.FindingCredentialRejected, quoting(f.Detail, no.Says)
		return []integration.Finding{f}, nil
	}
	if why, over := errors.AsType[*call.Over](err); over {
		return []integration.Finding{c.over(why, time.Time{})}, nil
	}
	f := integration.Finding{Kind: integration.FindingCredentialRejected, Subject: "integrations." + c.Name}
	if no.Spent != "" {
		f.Subject = c.path("settings", no.Spent)
	}
	switch no.Outcome {
	case module.Refused:
		if no.SignIn {
			return []integration.Finding{c.turnedDown(no.Says)}, nil
		}
		f.Title = "Credential refused"
		f.Detail = c.Module.Title + " does not take what Crewlet signs in with"
		f.Remedy = "Create a new one and paste it here"
	case module.Forbidden:
		f.Title = "Credential may not do this"
		f.Detail = c.Module.Title + " knows what Crewlet signs in with, and does not let it do what is needed"
		f.Remedy = "Give it the access the steps name, or paste one that has it"
		if no.SignIn {
			f.Subject, f.Title = c.signInSubject(), signInMayNot
			f.Detail = c.Module.Title + " knows who signed in for the company, and does not let them do what is needed"
			f.Remedy = "Sign in as somebody who may, and allow all that is asked for"
		}
	default:
		f.Title = "Wrong answer in the setup"
		f.Detail = c.Module.Title + " does not know what the setup names"
		f.Remedy = "Check each answer against " + c.Module.Title
	}
	f.Detail = quoting(f.Detail, no.Says)
	return []integration.Finding{f}, nil
}

// quoting is a sentence with the vendor's own words after it, where it had any.
func quoting(sentence, said string) string {
	if said == "" {
		return sentence
	}
	return sentence + ". It said: " + strings.TrimRight(said, ".")
}

// keep seals each value the answer to a check brings that differs from what is
// kept: agent's, or the company's where none is named.
func (c *Connection) keep(ctx context.Context, seal Sealer, check *module.Check, answer *call.Answer, agent string) error {
	changed := false
	for _, kept := range check.Keeps {
		found, _ := kept.From.First(answer.Doc)
		if found == "" {
			return fmt.Errorf("%s: the answer to the check has nothing at %s, where %s should be",
				c.Module.Title, kept.From, kept.Name)
		}
		wrote, err := c.record(ctx, seal, agent, kept.Name, found)
		if err != nil {
			return err
		}
		changed = changed || wrote
	}
	if !changed {
		return nil
	}
	return seal.Flush(ctx)
}

// record seals value under the definition's name for it, and reports whether it was
// another than the one there.
func (c *Connection) record(ctx context.Context, seal Sealer, agent, value, found string) (bool, error) {
	name := c.SecretName(value, agent)
	held, _, err := seal.Value(ctx, name)
	switch {
	case err != nil:
		return false, fmt.Errorf("reading %s: %w", name, err)
	case held == found:
		return false, nil
	}
	if err := seal.Record(ctx, name, found); err != nil {
		return false, fmt.Errorf("keeping %s: %w", name, err)
	}
	return true, nil
}
