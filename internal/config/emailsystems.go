package config

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/envref"
)

// EmailSystem is one entry of `email.systems`: a program whose emails start a job of one
// agent's, such as whoever sends the bills. IT WRITES TO AN ADDRESS OF ITS OWN, which the
// engine makes of its name and a secret of the company's, so no table holds it and nobody
// guesses it (internal/engine/emailprivate.go). An email there counts only where it is proven
// to come from the system's domain.
type EmailSystem struct {
	Name  string `yaml:"name" json:"name" js:"required;maxlen=64" desc:"What the system is called, such as Bills: the agent and an alarm read it. One line of at most 64 characters, and no other system's name. Its address is made of the name, so another name is another address."`
	From  string `yaml:"from" json:"from" js:"required;maxlen=253" desc:"The domain the system writes from, such as billing.example.net: what stands behind the @ of its emails' From line. An email counts only where SPF or DKIM proves that domain, or a name below it. A mail service such as gmail.com is refused, since anybody can write from there, and so is a domain that a service shares out, such as zendesk.com: name the one customer's part of it, such as acme.zendesk.com."`
	Agent string `yaml:"agent" json:"agent" js:"required" desc:"The agent, by handle, that each of its emails wakes."`
	Task  string `yaml:"task" json:"task" js:"required;maxlen=4000" desc:"The job that each of its emails starts, in your own words, such as: File this bill and tell Jane. The agent reads it above the email. At most 4000 characters. A credential is refused, and so is a ${VAR}, since nothing looks one up here."`
}

// The most there may be of what `email.systems` and `email.signups` hold.
const (
	// maxEmailListed bounds each list. An address that no agent has is held against every entry
	// (internal/engine), and a refusal to an agent names every site.
	maxEmailListed = 100
	// maxSystemName is in characters: a name stands in one line of a wake and of an alarm.
	maxSystemName = 64
	// maxSystemTask is in characters, about 1,000 tokens, which the turn of each email of the
	// system pays again.
	maxSystemTask = 4000
)

// validateEmailSystems holds each of `email.systems` to being one that can be told apart, that
// an email can be proven to come from, and that has a job for an agent.
func (c *Company) validateEmailSystems(path Path) error {
	path = at(path, "systems")
	var p problems
	p.wrap(notTooManyListed(path, len(c.Email.Systems)))
	for i, s := range c.Email.Systems {
		entry := idx(path, i)
		for _, need := range []struct{ at, value, what string }{
			{"name", s.Name, "what the system is called, such as Bills"},
			{"from", s.From, "the domain it writes from, such as billing.example.net"},
			{"agent", s.Agent, "the agent, by its handle, that its emails wake"},
			{"task", s.Task, "the job that each of its emails starts, in your own words"},
		} {
			if strings.TrimSpace(need.value) == "" {
				p.add(at(entry, need.at), ErrMissing, "a system needs it: %s", need.what)
			}
		}
		p.wrap(c.Email.validateListed(at(entry, "from"), s.From))
		p.wrap(validateSystemName(at(entry, "name"), s.Name))
		p.wrap(validateSystemTask(at(entry, "task"), s.Task))
		if strings.TrimSpace(s.Agent) != "" {
			p.wrap(c.validateAgentNamed(at(entry, "agent"), s.Agent, "that its emails wake"))
		}
		same := func(o EmailSystem) bool { return s.Name != "" && strings.EqualFold(o.Name, s.Name) }
		if was := slices.IndexFunc(c.Email.Systems[:i], same); was >= 0 {
			p.add(at(entry, "name"), ErrConflict, "is the name of systems[%d] too: the agent and an "+
				"alarm tell systems apart by their names, so give this one another", was)
		}
	}
	return p.err()
}

// notTooManyListed holds one of the two lists to its length.
func notTooManyListed(path Path, n int) error {
	var p problems
	if n > maxEmailListed {
		p.add(path, ErrOutOfRange, "has %d entries, and at most %d are taken: every address that no "+
			"agent has is held against each of them", n, maxEmailListed)
	}
	return p.err()
}

// validateSystemName holds a system's name to being one line that a wake and an alarm can show.
func validateSystemName(path Path, name string) error {
	var p problems
	if n := utf8.RuneCountInString(name); n > maxSystemName {
		p.add(path, ErrOutOfRange, "has %d characters; shorten it to at most %d", n, maxSystemName)
	}
	if strings.TrimSpace(name) != name || strings.ContainsFunc(name, breaksALine) {
		p.add(path, ErrShape, "is not one line of text without a space at either end")
	}
	p.addCredentials(path, name, "the agent and an alarm name the system by it")
	return p.err()
}

// validateSystemTask holds a system's job to being words that an agent may read as they stand.
func validateSystemTask(path Path, task string) error {
	var p problems
	if n := utf8.RuneCountInString(task); n > maxSystemTask {
		p.add(path, ErrOutOfRange, "the text runs to %d characters; shorten it to at most %d, since the "+
			"agent reads it above every email of the system", n, maxSystemTask)
	}
	p.addCredentials(path, task, "it reaches the agent's prompt")
	if names := envref.Names(task); len(names) > 0 {
		p.add(path, ErrShape, "${%s} is not looked up here, so the agent would read it as it stands: "+
			"write the text itself", names[0])
	}
	return p.err()
}

// validateSignups holds each of `email.signups` to being a site that an email can be proven to
// come from, and to standing there once.
func (e Email) validateSignups(path Path) error {
	path = at(path, "signups")
	var p problems
	p.wrap(notTooManyListed(path, len(e.Signups)))
	for i, site := range e.Signups {
		if strings.TrimSpace(site) == "" {
			p.add(idx(path, i), ErrMissing, "names no site: write the domain its emails come from, such "+
				"as tool.example.com, or take the entry out")
			continue
		}
		p.wrap(e.validateListed(idx(path, i), site))
		same := func(o string) bool { return strings.EqualFold(o, site) }
		if was := slices.IndexFunc(e.Signups[:i], same); was >= 0 {
			p.add(idx(path, i), ErrConflict, "%q is listed twice (first at signups[%d])", site, was)
		}
	}
	return p.err()
}

// validateListed holds the domain of a system or of a site to being one whose proof says who
// wrote: somebody's own, and not the agents'.
func (e Email) validateListed(path Path, name string) error {
	var p problems
	domain := mailName(&p, path, name)
	agents := strings.ToLower(e.Domain)
	switch {
	case domain == "":
	case book.MailService(mailtext.Owner(domain)):
		p.add(path, ErrUnknownValue, "anybody can have an address at %q, so an email from there "+
			"doesn't prove who sent it: name a domain that only its owner writes from", name)
	case mailtext.IsShared(domain):
		p.add(path, ErrUnknownValue, "each customer of a service writes from a name of their own below "+
			"%q, so an email from there doesn't say whose it is: name the one customer's, such as acme.%s",
			name, domain)
	case mailtext.IsWithin(domain, agents):
		p.add(path, ErrConflict, "%q is at the agents' own mail domain, and nothing outside writes "+
			"from there: name the domain that the emails come from", name)
	}
	return p.err()
}
