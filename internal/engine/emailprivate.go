package engine

import (
	"context"
	"crypto/hmac"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE PRIVATE ADDRESSES of the systems and the sites that the company lists (`email.systems`,
// `email.signups`). Each is made of whom it is for and of the company's lookup key
// ([emaildomain.Keys.Private]). So every server gives the same one, no table holds it, and one
// that is taken out of the settings ends with the entry.
//
// AN ADDRESS IS A CREDENTIAL. A system's stands in the status for an administrator, and a
// site's in the answer that its agent asked for, and nowhere else: in no log line, no error,
// no event, in nothing that another agent reads, and in no email that leaves ([Engine.privateLetters]).

// emailSystemName is what every system's address begins with.
const emailSystemName = "system"

// systemAddress is the address that a listed system writes to. ITS NAME ALONE makes it, so it
// stays what somebody entered at the system when the agent, the domain or the job is another.
func systemAddress(keys *emaildomain.Keys, domain config.DomainName, name string) (mailtext.Address, error) {
	return email.Private(emailSystemName, keys.Private("system", name), string(domain))
}

// siteAddress is the address that an agent signs up at a listed site with.
func siteAddress(keys *emaildomain.Keys, domain config.DomainName, agent string, site config.DomainName) (mailtext.Address, error) {
	return email.Private(agent, keys.Private("site", agent, string(site)), string(domain))
}

// privateLetters are the letters that nobody can guess in the private addresses that c lists now: with them
// anybody has the address, and the names of the agents are no secret. They are small ones, which
// [mailout.Faults] finds in any case, as a mail server takes them. Where c lists none the key they are made
// with is not asked for.
func (e *Engine) privateLetters(ctx context.Context, c *Company) (letters []string, err error) {
	listed := c.Config.Email
	if len(listed.Systems)+len(listed.Signups) == 0 {
		return nil, nil
	}
	keys, err := e.emailKeys(ctx)
	if err != nil {
		return nil, err
	}
	add := func(private mailtext.Address, err error) error {
		letters = append(letters, private.Local()[strings.LastIndexByte(private.Local(), '.')+1:])
		return err
	}
	for _, s := range listed.Systems {
		if err := add(systemAddress(keys, listed.Domain, s.Name)); err != nil {
			return nil, err
		}
	}
	for _, agent := range advisor.AgentHandles(c.Config) {
		for _, site := range listed.Signups {
			if err := add(siteAddress(keys, listed.Domain, agent, site)); err != nil {
				return nil, err
			}
		}
	}
	return letters, nil
}

// private is whom a private address stands for by the settings of c, and nobody where it is
// none of them. The key is asked for only where it could be one.
func (w *emailWho) private(ctx context.Context, c *Company, to mailtext.Address) (email.Target, error) {
	before, _, _ := strings.Cut(strings.ToLower(to.Local()), ".")
	var systems []config.EmailSystem
	if before == emailSystemName {
		systems = c.Config.Email.Systems
	}
	var agents []string // whose address it could be at a site
	if len(c.Config.Email.Signups) > 0 {
		agents = slices.DeleteFunc(advisor.AgentHandles(c.Config), func(agent string) bool {
			return agent[:min(len(agent), email.MaxPrivateName)] != before
		})
	}
	if len(systems) == 0 && len(agents) == 0 {
		return email.Target{}, nil
	}
	keys, err := w.engine.emailKeys(ctx)
	if err != nil {
		return email.Target{}, err
	}
	is := func(private mailtext.Address, err error) bool {
		return err == nil && hmac.Equal([]byte(private.Key()), []byte(to.Key()))
	}
	for _, s := range systems {
		if !is(systemAddress(keys, c.Config.Email.Domain, s.Name)) {
			continue
		}
		if c.Org.AgentSeatByHandle(s.Agent) == nil {
			return email.Target{}, errors.New("engine: the agent that a listed system's emails wake is not there: " +
				"`email.systems` names none")
		}
		return email.Target{Agent: s.Agent, System: s.Name}, nil
	}
	for _, agent := range agents {
		for _, site := range c.Config.Email.Signups {
			if is(siteAddress(keys, c.Config.Email.Domain, agent, site)) {
				return email.Target{Agent: agent, Site: string(site)}, nil
			}
		}
	}
	return email.Target{}, nil
}

// listedWriter is the system or the site that may write to a private address, where p proves that
// it wrote, and an outsider otherwise. ONE PROOF IS ENOUGH, at the company's own domain too: only
// whoever was given the address knows where to write. An agent's own email that comes back is
// nobody's, though the listed domain may be one above theirs.
func (w *emailWho) listedWriter(ctx context.Context, to email.Target, p mailproof.Result) (email.Party, error) {
	party := email.Party{Who: email.WhoOutsider, Address: p.Writer, Name: p.Name, Proof: provenBy(p)}
	l, err := w.engine.listedNow(ctx, to)
	if err != nil {
		return email.Party{}, err
	}
	if wrote := p.Writer.Domain(); l == nil || !mailtext.IsWithin(wrote, l.from) || mailtext.IsWithin(wrote, l.agents) {
		return party, nil
	}
	switch p.Proven {
	case mailproof.Yes:
		party.Who, party.Seat = email.WhoSite, to.Site
		if to.System != "" {
			party.Who, party.Seat = email.WhoSystem, to.System
		}
	case mailproof.Unknown:
		return email.Party{}, errors.New("engine: whether the one that a private address was given to wrote " +
			"can't be told now")
	}
	return party, nil
}

// emailListed is what the settings say of one listed system or site.
type emailListed struct {
	// agent is whom its emails wake: whoever a system is set to, or whoever signed up at a site.
	agent string
	// from is the domain that it writes from, and agents the agents' mail domain.
	from, agents string
	// task is a system's job.
	task string
}

// listedIn is what the settings of c say of the one that a private address was given to, nil
// where they list it no more, or have no such agent that could have signed up there.
func listedIn(c *Company, to email.Target) *emailListed {
	e := c.Config.Email
	if to.System == "" {
		if !slices.Contains(e.Signups, config.DomainName(to.Site)) || c.Org.AgentSeatByHandle(to.Agent) == nil {
			return nil
		}
		return &emailListed{agent: to.Agent, from: to.Site, agents: string(e.Domain)}
	}
	i := slices.IndexFunc(e.Systems, func(s config.EmailSystem) bool { return s.Name == to.System })
	if i < 0 {
		return nil
	}
	return &emailListed{agent: e.Systems[i].Agent, from: string(e.Systems[i].From), agents: string(e.Domain), task: e.Systems[i].Task}
}

// listedNow is [listedIn] by the settings of this server. ONE THEY DON'T LIST may have been listed
// a moment ago, so there it is [Engine.listedNewest].
func (e *Engine) listedNow(ctx context.Context, to email.Target) (*emailListed, error) {
	c := e.Company()
	if c == nil || c.Config == nil {
		return nil, errors.New("engine: this server runs no company yet")
	}
	if l := listedIn(c, to); l != nil {
		return l, nil
	}
	return e.listedNewest(ctx, to)
}

// listedNewest is [listedIn] by the settings the fleet is to run. A server that has yet to get them
// can't tell, and is asked again.
func (e *Engine) listedNewest(ctx context.Context, to email.Target) (*emailListed, error) {
	newest, err := e.servedFleetRevision(ctx)
	if err != nil {
		return nil, fmt.Errorf("engine: this server may not have the newest settings, so it can't say whom "+
			"they list: %w", err)
	}
	return listedIn(newest, to), nil
}

// EmailSystem is one listed system, as the status shows it to an administrator.
type EmailSystem struct {
	Name  string `json:"name"`
	From  string `json:"from"`
	Agent string `json:"agent"`
	// Address is where the system is to write to, empty where this node can't read the key it is
	// made with. IT IS A CREDENTIAL, so whoever hands a status on empties it for everybody but an
	// administrator in person.
	Address string `json:"address,omitempty"`
}

// emailSystems is every system that c lists, with its address: with email off too, since an
// administrator enters it at the system before.
func (e *Engine) emailSystems(ctx context.Context, c *Company) []EmailSystem {
	if c == nil || c.Config == nil || len(c.Config.Email.Systems) == 0 {
		return nil
	}
	out := make([]EmailSystem, len(c.Config.Email.Systems))
	for i, s := range c.Config.Email.Systems {
		out[i] = EmailSystem{Name: s.Name, From: string(s.From), Agent: s.Agent}
	}
	if c.Config.Email.Domain == "" {
		return out
	}
	keys, err := e.emailKeys(ctx)
	if err != nil {
		// THE STATUS IS READ WHEN SOMETHING IS WRONG, so it says all the rest.
		log.WarnContext(ctx, "email_addresses_unread", "error", err.Error(),
			"detail", "the status of email shows the listed systems without their addresses")
		return out
	}
	for i, s := range out {
		if address, err := systemAddress(keys, c.Config.Email.Domain, s.Name); err == nil {
			out[i].Address = address.String()
		}
	}
	return out
}

// signUpAddress is the address that agent signs up at site with, and empty where the company
// lists no such site; sites are those it lists. site is in small letters, as they are. BY THE
// SETTINGS AS THEY ARE NOW, since a run keeps the tools it began with.
func (e *Engine) signUpAddress(ctx context.Context, agent, site string) (address string, sites []string, err error) {
	c := e.Company()
	if c == nil || c.Config == nil {
		return "", nil, errors.New("engine: this server runs no company yet")
	}
	for _, listed := range c.Config.Email.Signups {
		sites = append(sites, string(listed))
	}
	if listedIn(c, email.Target{Agent: agent, Site: site}) == nil {
		return "", sites, nil
	}
	keys, err := e.emailKeys(ctx)
	if err != nil {
		return "", sites, err
	}
	made, err := siteAddress(keys, c.Config.Email.Domain, agent, config.DomainName(site))
	if err != nil {
		return "", sites, err
	}
	return made.String(), sites, nil
}

// emailSystemsStopped is how many emails of listed systems and sites a rule or the check stopped
// within [statelog.EmailSystemStoppedWindow], and whose the newest is, as the company calls it.
type emailSystemsStopped struct {
	count  int
	newest string
}

// sampleEmailSystems reads that on every turn of the object collector's holder, beside
// [Engine.sampleEmailSpace]: the alarm `email_system_stopped` is raised by it. What can't be
// read keeps the last reading.
func (e *Engine) sampleEmailSystems(ctx context.Context, duty *collectorDuty) {
	now := emailSystemsStopped{}
	if c := e.Company(); c != nil && len(c.Config.Email.Systems)+len(c.Config.Email.Signups) > 0 {
		rows, err := e.emailRows()
		if err != nil {
			return
		}
		held, _, err := rows.List(ctx, email.Filter{States: []email.State{email.StateHeld}})
		if err != nil {
			if ctx.Err() == nil {
				log.WarnContext(ctx, "email_systems_uncounted", "error", err,
					"detail", "the alarm about a listed system's stopped email keeps the last reading")
			}
			return
		}
		now = stoppedLately(held, e.now())
	}
	duty.mu.Lock()
	defer duty.mu.Unlock()
	duty.emailSystems = now
}

// stoppedLately is what of held, the newest first, a listed system or site sent lately. Nothing
// stopped what the company took off its list itself.
func stoppedLately(held []email.Message, now time.Time) (out emailSystemsStopped) {
	for _, m := range held {
		if m.Out || !m.Party.Who.Program() || m.Reason == book.ReasonUnlisted ||
			now.Sub(m.At) > statelog.EmailSystemStoppedWindow {
			continue
		}
		if out.count++; out.count == 1 {
			out.newest = m.Party.Seat
		}
	}
	return out
}

func (s emailSystemsStopped) into(out *statelog.Reading) {
	out.EmailSystemsStopped, out.EmailSystemStopped = s.count, s.newest
}
