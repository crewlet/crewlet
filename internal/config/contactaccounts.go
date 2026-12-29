package config

import (
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/words"
)

// peopleApps are the connected apps that know people by an account, as the
// organization reads a contact's accounts by them.
func (c *Company) peopleApps() map[string]org.PeopleApp {
	apps := map[string]org.PeopleApp{}
	for _, name := range c.Connections() {
		d, read := c.Connected(name)
		if !read || d.KnowsPeople() == nil {
			continue
		}
		people := d.KnowsPeople()
		app := org.PeopleApp{Title: module.ConnectionName(d.Title, c.ConnectionOf(name), name),
			IgnoreCase: people.IgnoreCase, Mention: people.MentionAround()}
		if d.People == nil {
			app.AccountAt = c.Integrations.Connections[name].Base
		}
		apps[name] = app
	}
	return apps
}

// contactAccount is what a person's seat says their account is at one connection.
type contactAccount struct {
	connection, account string // the account as its app spells it
	person              string
	path                Path
}

// contactAccounts is every account the company's people have at a connection, an
// account of nobody's left out as an empty `atlassian_account_id` is.
func (c *Company) contactAccounts(apps map[string]org.PeopleApp) []contactAccount {
	var out []contactAccount
	for role, path := range c.EachRole() {
		if role.Kind != org.KindHuman || role.Contact == nil {
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(role.Contact.Accounts)) {
			account := strings.TrimSpace(role.Contact.Accounts[name])
			if account == "" {
				continue
			}
			if !envref.Has(account) {
				account = apps[name].Fold(account)
			}
			out = append(out, contactAccount{connection: name, account: account, person: role.Name,
				path: entry(at(path, "contact.accounts"), name)})
		}
	}
	return out
}

// contactFaults is what is wrong with the accounts that c gives people at its
// connections and was did not: all of them where was is nil.
//
// ONLY WHAT IS NEW, since an app changes under a stored account: a connection is
// taken out, a module's next version knows people another way. Neither may be
// refused for what a seat keeps, nor may the write after it of something else.
func (c *Company) contactFaults(was *Company) error {
	o, index := c.organization()
	type held struct{ connection, account string }
	stood, now := map[held]int{}, map[held][]words.Said{}
	if was != nil {
		for _, a := range was.contactAccounts(o.PeopleApps) {
			stood[held{a.connection, a.account}]++
		}
	}
	accounts := c.contactAccounts(o.PeopleApps)
	for _, a := range accounts {
		of := held{a.connection, a.account}
		now[of] = append(now[of], words.Said(a.person))
	}
	var p problems
	for _, a := range accounts {
		of := held{a.connection, a.account}
		if stood[of] == 0 {
			c.judgeContactAccount(&p, a)
		}
		if people := now[of]; len(people) > max(1, stood[of]) {
			p.add(a.path, ErrConflict, "%q at %s is given to %s. An account is one person's, and what comes from "+
				"this one would be nobody's: write each their own", a.account, a.connection, words.And(people))
		}
	}
	return index.locate(p.err())
}

// judgeContactAccount holds one account to what the module of its connection says
// of a person's. One whose module this node could not read is not judged.
func (c *Company) judgeContactAccount(p *problems, a contactAccount) {
	d, read := c.Connected(a.connection)
	switch {
	case !c.connects(a.connection):
		p.add(a.path, ErrUnknownValue, "%s is no connection to an installed module, so nobody is known by this "+
			"account. Write it under the connection's name, or take it out", a.connection)
	case !read:
	case d.People == nil && d.KnowsPeople() != nil:
		p.add(a.path, ErrUnknownValue, "%s knows people by their account at %s. Write it there, once for everything "+
			"that rests on it, and take this one out", d.Title, c.Integrations.Connections[a.connection].Base)
	case d.People == nil:
		p.add(a.path, ErrUnknownValue, "%s knows nobody by an account, so take this one out", d.Title)
	case envref.Has(a.account): // judged where it is resolved
	case d.People.Shape != nil && !d.People.Shape.Pattern.MatchString(a.account):
		p.add(a.path, ErrShape, "%q is no %s: %s", a.account, d.People.Label, d.People.Shape.Says)
	}
}

// ValidateChange is every rule a write from prior to c is held to in what it
// changes, and in nothing it leaves as it was: the charter's
// ([Company.ValidateCharterChange]), those on people's accounts at connected
// apps and those on a connection's credentials. A nil prior refuses nothing.
func (c *Company) ValidateChange(prior *Company) error {
	if prior == nil {
		return nil
	}
	return errors.Join(c.ValidateCharterChange(prior), c.contactFaults(prior), c.credentialFaults(prior))
}

// ChangeWarnings is every rule of [Company.ValidateChange] that c breaks, whatever
// wrote it.
func (c *Company) ChangeWarnings() []Warning {
	return append(c.CharterWarnings(), warningsOf(errors.Join(c.contactFaults(nil), c.credentialFaults(nil)))...)
}
