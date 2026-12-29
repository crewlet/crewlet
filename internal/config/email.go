package config

import (
	"cmp"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/publicsuffix"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/words"
)

// Email is agents' email (internal/email): one address for every agent, at the
// company's mail domain. docs/concepts/email.md has a block written out.
//
// ONE SWITCH covers all of it, and a company that writes nothing has none. What is
// written is held to its rules whether or not email is on, so an administrator can
// prepare the block first. What only running email needs is asked of a block that is on
// ([Company.validateEmail]).
type Email struct {
	Enabled    bool       `yaml:"enabled,omitempty" json:"enabled,omitempty" desc:"The one switch of agents' email. Absent or false: no agent has an address, and nothing takes or sends an email. This version of Crewlet can't run email yet, so true is refused."`
	Domain     DomainName `yaml:"domain,omitempty" json:"domain,omitempty" js:"maxlen=189" desc:"What stands behind the @ of every agent's address, handle@domain: a domain of the company's own, best a subdomain that carries no other mail, such as agents.example.com. At most 189 characters, which leaves room for the longest handle."`
	ServerName DomainName `yaml:"server_name,omitempty" json:"server_name,omitempty" js:"maxlen=253" desc:"The mail server's own name, such as mx.agents.example.com: the one the domain's MX entry names, that it greets other mail servers with, and that its certificate is for. Not the domain itself."`
	// OutgoingName is for a mail server that sends from another address than email comes in at,
	// as a pod in a cluster does. See [Email.SendsAs].
	OutgoingName DomainName `yaml:"outgoing_name,omitempty" json:"outgoing_name,omitempty" js:"maxlen=253" desc:"The name the mail server says when it sends, such as out.agents.example.com, where its connections leave from another address than email comes in at. That is so in most clusters: a pod leaves by the address of its node or of a gateway. The reverse entry of that address names it, and it leads back there. Absent: server_name, for a server that sends from the address it takes email at."`

	Contact    string `yaml:"contact,omitempty" json:"contact,omitempty" js:"maxlen=254" desc:"Where somebody who wrote to an agent can turn when that went wrong: an https address, such as https://example.com/contact, or an email address outside the agents' domain. A refusal names it, but for an email over 25 MB or one that no mail server could read. At most 254 characters."`
	Footer     string `yaml:"footer,omitempty" json:"footer,omitempty" js:"maxlen=1000" desc:"The company's details, which stand below every email an agent sends, over as many lines as you write: what the law asks of a business letter where you are, such as the registered name, the address and the register number, and a link to your privacy notice. At most 1000 characters. A credential is refused, and so is a ${VAR}, since nothing looks one up here."`
	Postmaster string `yaml:"postmaster,omitempty" json:"postmaster,omitempty" desc:"The agent, by handle, who reads what is written to postmaster and to abuse at the domain."`

	// Checks is the models that check emails. See [EmailChecks].
	Checks EmailChecks `yaml:"checks,omitempty" json:"checks,omitzero" desc:"The models that check emails, in and out, before they go any further: which ones, what they may spend, and what must never leave the company."`

	// Systems are the programs whose emails start a job of one agent's, and Signups the sites
	// that agents may sign up at. Each has an address of its own (emailsystems.go).
	Systems []EmailSystem `yaml:"systems,omitempty" json:"systems,omitempty" desc:"The systems whose emails start a job: each writes to an address of its own that nobody can guess, which crewlet email status shows an administrator. At most 100. One that is taken out ends its address at once."`
	Signups []DomainName  `yaml:"signups,omitempty" json:"signups,omitempty" desc:"The sites an agent may sign up at with an email address: each by the domain its emails come from, such as tool.example.com. The agent has a tool that gives it an address for each, and only emails proven to come from that domain, or a name below it, reach the agent there. At most 100. One that is taken out ends its addresses at once."`

	// Budget is how many emails the whole company may receive and send, and SeatBudget
	// how many each agent may, unless its role's `email_budget` says. See [EmailBudget].
	Budget     EmailBudget `yaml:"budget,omitempty" json:"budget,omitzero" desc:"How many emails the whole company may receive and send, per calendar window on the company clock. A direction with no figure keeps its default: 200 received and 1000 sent a day. One with a figure replaces its default whole."`
	SeatBudget EmailBudget `yaml:"seat_budget,omitempty" json:"seat_budget,omitzero" desc:"How many emails each agent may receive and send, per calendar window on the company clock, unless its role's email_budget says otherwise. The company's budget holds as well. A direction with no figure keeps its default: 100 sent a day, and no limit on what an agent receives. One with a figure replaces its default whole."`

	// Relay carries what agents write where a host keeps port 25 shut. See [EmailRelay].
	Relay EmailRelay `yaml:"relay,omitempty" json:"relay,omitzero" desc:"A mail server of somebody else's that takes what agents write and hands it on, for a host that keeps port 25 shut. Absent: a server of yours takes each email to the receiver's mail server itself."`
}

// maxContact is the longest `email.contact`, in bytes: what an email address may have
// (RFC 5321, section 4.5.3.1.3). A refusal is one line of the mail server's answer that
// names it, and such a line has 512 (section 4.5.3.1.5), so an address on the web has no
// more either.
const maxContact = 254

// maxFooter bounds `email.footer`, in characters: some fifteen lines, several times what a
// business letter has to show anywhere, and they go out with every email.
const maxFooter = 1000

// DomainName is a name in the DNS, as the settings of agents' email have one: the company's mail
// domain, a mail server, the domain that a system or a site writes from.
//
// IT HAS ONE SPELLING HOWEVER SOMEBODY WROTE IT, the small letters that the domain of every address
// is read in ([mailtext.ParseDomain]). It takes them as it is read itself, from YAML as from JSON, so
// nobody who compares one, or writes it into an email, has to think of it. A text that is no such name
// stays as it is, for the refusal to quote.
type DomainName string

// UnmarshalText reads the name out of a company's document or of its stored form.
func (n *DomainName) UnmarshalText(text []byte) error {
	*n = DomainName(text)
	if name, err := mailtext.ParseDomain(string(text)); err == nil {
		*n = DomainName(name)
	}
	return nil
}

// SendsAs is the name a mail server says when it connects to another one, and the reverse name that
// the address it sends from has to have.
func (e Email) SendsAs() string { return string(cmp.Or(e.OutgoingName, e.ServerName)) }

// EmailOn reports whether the company's settings have its agents' email on.
func (c *Company) EmailOn() bool { return EmailRuns() && c.Email.Enabled }

// ValidateEmail reports what the rules of agents' email say against this company, nil for
// nothing. They are admission rules, so a revision that breaks one runs all the same
// ([Company.ValidateRunnable]); whoever is about to run email asks them again.
func (c *Company) ValidateEmail() error {
	_, index := c.organization()
	return index.locate(c.validateEmail())
}

// validateEmail holds the `email:` block to its rules, and last of all refuses to have
// it on in a version that can't run it.
//
// AN ADMISSION RULE, every part of it: no seat's run depends on the block, so applying
// a revision that breaks one is safe, and refusing it would stop every seat over email.
// [Company.validateAdmission] joins it last, so whoever turns email on reads everything
// else that stands in the way before the refusal they can't fix.
func (c *Company) validateEmail() error {
	path := field("email")
	var p problems
	p.wrap(c.Email.validateNames(path))
	p.wrap(c.Email.validateContact(path))
	p.wrap(c.Email.validateFooter(path))
	p.wrap(c.validatePostmaster(path))
	p.wrap(c.validateEmailSystems(path))
	p.wrap(c.Email.validateSignups(path))
	p.wrap(c.validateEmailChecks(path))
	p.wrap(c.validateEmailBudgets(path))
	p.wrap(c.Email.validateRelay(at(path, "relay")))
	if !c.Email.Enabled {
		return p.err()
	}
	p.wrap(c.validateEmailComplete(path))
	p.wrap(c.validateEmailPlacement())
	p.wrap(c.validateEmailHandles())
	if !EmailRuns() {
		p.addSaying(at(path, "enabled"), ErrUnknownValue, EmailDoesNotRun,
			"this version of Crewlet can't run email yet, so it can't be turned on: leave "+
				"`enabled` out, or set it to false. The rest of the block may stay")
	}
	return p.err()
}

// validateNames holds the domain and the mail server's name to being names of the
// company's own that other mail servers can look up, and to being two.
func (e Email) validateNames(path Path) error {
	var p problems
	domain := mailName(&p, at(path, "domain"), e.Domain)
	if len(domain) > email.MaxDomain {
		p.add(at(path, "domain"), ErrOutOfRange,
			"has %d characters: over %d, an agent whose handle has 64 letters would have no "+
				"address, since one may have 254", len(domain), email.MaxDomain)
	}
	server := mailName(&p, at(path, "server_name"), e.ServerName)
	if server != "" && server == domain {
		p.add(at(path, "server_name"), ErrConflict,
			"is the domain itself: give the mail server a name of its own, such as mx.%s. Its "+
				"address and its certificate are the mail server's, and the domain's own stay "+
				"free for a website", domain)
	}
	switch out := mailName(&p, at(path, "outgoing_name"), e.OutgoingName); {
	case out == "":
	case out == server:
		p.add(at(path, "outgoing_name"), ErrConflict,
			"is `server_name`, which other mail servers write to: leave it out where the server sends "+
				"from that same address, and give the other address a name of its own where it doesn't")
	case out == domain:
		p.add(at(path, "outgoing_name"), ErrConflict,
			"is the domain itself: give the address the mail server sends from a name of its own, "+
				"such as out.%s", domain)
	}
	return p.err()
}

// mailName is name, or "" where it is unset or no name a company can have at a mail server,
// which it adds to p at path.
func mailName(p *problems, path Path, name DomainName) string {
	if name == "" {
		return ""
	}
	parsed, err := mailtext.ParseDomain(string(name))
	if err != nil {
		p.add(path, ErrShape,
			"%q is not a name on the internet: write letters, digits and hyphens with dots "+
				"between them, such as agents.example.com, and nothing else of an address. A "+
				"name with other letters goes in its xn-- form", name)
		return ""
	}
	if suffix, _ := publicsuffix.PublicSuffix(parsed); suffix == parsed {
		p.add(path, ErrUnknownValue,
			"%q is an ending that many owners' domains share (publicsuffix.org), so it is no "+
				"company's own: write a domain below it", name)
		return ""
	}
	if privateSuffix(parsed) {
		p.add(path, ErrUnknownValue,
			"no other mail server can look %q up, since its ending is set aside for private "+
				"networks and tests: write a name on the public internet", name)
		return ""
	}
	return parsed
}

// validateContact holds the contact to being one a stranger can use while the agents'
// email doesn't work: a page on the web, or an email address that some other mail server
// takes mail for.
func (e Email) validateContact(path Path) error {
	if e.Contact == "" {
		return nil
	}
	path = at(path, "contact")
	var p problems
	// PLAIN CHARACTERS ONLY, since it goes into a line of the mail server's as it stands.
	plain := !strings.ContainsFunc(e.Contact, func(r rune) bool { return r <= ' ' || r > '~' })
	address, notAddress := mailtext.ParseAddress(e.Contact)
	host := address.Domain()
	if notAddress != nil {
		host = webHost(e.Contact)
	}
	switch {
	case plain && len(e.Contact) > maxContact:
		p.add(path, ErrOutOfRange, "has %d characters, and at most %d fit into the one line a "+
			"mail server refuses with", len(e.Contact), maxContact)
	case !plain || host == "":
		p.add(path, ErrShape, "%q is neither an https address anybody can open, such as "+
			"https://example.com/contact, nor an email address, such as help@example.com", e.Contact)
	case privateSuffix(host):
		p.add(path, ErrUnknownValue, "nobody outside your network can reach %q, since the ending of "+
			"%s is set aside for private networks and tests: name a contact on the public "+
			"internet", e.Contact, host)
	case notAddress == nil && e.isOurs(host):
		p.add(path, ErrConflict, "%q is an address at the agents' own mail server, which is what "+
			"doesn't work when somebody needs the contact: name an address somewhere else, or "+
			"an https one", e.Contact)
	}
	return p.err()
}

// isOurs reports whether host, in small letters, is one of the names that the agents' own mail
// server has.
func (e Email) isOurs(host string) bool {
	return slices.Contains([]DomainName{e.Domain, e.ServerName, e.OutgoingName}, DomainName(host))
}

// validateFooter holds the footer to being words that anybody may read as they stand: every
// stranger an agent writes to gets them.
func (e Email) validateFooter(path Path) error {
	path = at(path, "footer")
	var p problems
	if n := utf8.RuneCountInString(e.Footer); n > maxFooter {
		p.add(path, ErrOutOfRange, "the text runs to %d characters; shorten it to at most %d, since "+
			"it stands below every email", n, maxFooter)
	}
	p.addCredentials(path, e.Footer, "everybody an agent writes to gets it")
	if names := envref.Names(e.Footer); len(names) > 0 {
		p.add(path, ErrShape, "${%s} is not looked up here, so everybody an agent writes to would "+
			"read it as it stands: write the text itself", names[0])
	}
	return p.err()
}

// webHost is the name of the server that text, an https address, leads to, or "" where
// text is none, holds a password or names a port that doesn't exist.
func webHost(text string) string {
	u, err := url.Parse(text)
	if err != nil || u.Scheme != "https" || u.User != nil || checkPort(nil, text, u.Port()) != nil {
		return ""
	}
	host, err := mailtext.ParseDomain(u.Hostname())
	if err != nil {
		return ""
	}
	return host
}

// validatePostmaster holds `email.postmaster` to naming an agent.
func (c *Company) validatePostmaster(path Path) error {
	if c.Email.Postmaster == "" {
		return nil
	}
	return c.validateAgentNamed(at(path, "postmaster"), c.Email.Postmaster,
		"who reads what is written to postmaster and abuse")
}

// validateAgentNamed holds a setting to naming an agent by its handle. does ends "name the
// agent", with what the agent is there for.
func (c *Company) validateAgentNamed(path Path, name, does string) error {
	var agents []string
	human := false
	for role := range c.EachRole() {
		seat := role.Seat()
		switch {
		case seat.IsAgent():
			agents = append(agents, seat.Handle())
		case seat.Handle() == name:
			human = true
		}
	}
	if slices.Contains(agents, name) {
		return nil
	}
	have := "This company has no agent yet"
	if len(agents) > 0 {
		have = "The agents are " + words.And(agents)
	}
	what := "is no agent of this company"
	if human {
		what = "is a person, and people have no address here"
	}
	var p problems
	p.add(path, ErrUnknownValue, "%q %s: name the agent %s, by its handle. %s", name, what, does, have)
	return p.err()
}

// validateEmailComplete asks a block that is on for everything email runs with.
func (c *Company) validateEmailComplete(path Path) error {
	e := c.Email
	var p problems
	for _, need := range []struct{ at, value, what string }{
		{"domain", string(e.Domain), "what stands behind the @ of every agent's address, such as agents.example.com"},
		{"server_name", string(e.ServerName), "the mail server's own name, such as mx.agents.example.com"},
		{"contact", e.Contact, "where somebody turns when an email went wrong, such as https://example.com/contact"},
		{"postmaster", e.Postmaster, "the agent who reads what is written to postmaster and abuse, by its handle"},
	} {
		if need.value == "" {
			p.add(at(path, need.at), ErrMissing, "email can't be on without it: %s", need.what)
		}
	}
	p.wrap(c.checkMissing(at(path, "checks.model"), e.Checks.Model, checkReads))
	p.wrap(c.checkMissing(at(path, "checks.second_model"), e.Checks.SecondModel, checkAgrees))
	return p.err()
}

// validateEmailPlacement refuses email where an agent's commands may run on the
// engine's own machine, or on its network.
//
// SINCE A STRANGER'S WORDS REACH THE AGENT. A `direct` box runs as the engine's own user,
// so one of them that the checks let through could have it read the engine's keys and
// every other agent's. Judged on every cell a run can be placed in, one problem each:
// the default, whoever takes it today, and each entry an agent's run can be launched on,
// a fallback's among them. The double (`fake: true`) runs nothing.
//
// A container on the machine's network ([hostNetwork]) sends from the mail server's address,
// and no firewall there can tell the two apart, so what it sends passes for the company's.
func (c *Company) validateEmailPlacement() error {
	catalogue := c.Providers.Sandbox
	if !catalogue.Enabled() || catalogue.Fake {
		return nil
	}
	const why = "an agent with email reads what strangers write, and a `direct` box runs its " +
		"commands as the engine's own user, on the engine's own machine. Have it run in " +
		"`container` or `kubernetes`"
	var p problems
	if catalogue.RunIn() == PlacementDirect {
		p.add(field("providers.sandbox.default_run_in"), ErrConflict,
			"email can't be on while agents run `direct` by default: %s", why)
	}
	for _, key := range c.executorKeys() {
		if c.Providers.LLM[key].RunIn == PlacementDirect {
			p.add(at(entryPath(key), "run_in"), ErrConflict,
				"email can't be on while an agent may run on this entry: %s", why)
		}
	}
	if local := catalogue.localBlock(); local != nil {
		if joins := hostNetwork(local.Network, local.RunArgs); joins != nil {
			p.add(field("providers.sandbox.local"), ErrConflict,
				"email can't be on while `%s` can put an agent's container on this server's own network: "+
					"it could send email from the mail server's address, past every check, and no "+
					"firewall could tell the two apart. Take it out, so that the containers have a "+
					"network of their own", joins)
		}
	}
	return p.err()
}

// validateEmailHandles refuses an agent whose handle is a name no agent may have at a
// mail domain ([email.ReservedNames]).
func (c *Company) validateEmailHandles() error {
	var p problems
	for role, path := range c.EachRole() {
		seat := role.Seat()
		if !seat.IsAgent() || !email.Reserved(seat.Handle()) {
			continue
		}
		p.add(at(path, "handle"), ErrConflict,
			"%q can't be an agent's handle while the company has email, since the name means "+
				"something else at a mail domain. Give the agent another handle",
			seat.Handle())
	}
	return p.err()
}
