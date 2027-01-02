package config

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"iter"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/words"
)

// Connection is one installed module connected to an account: what the company
// answered to the module's form. `integrations` holds each under a name of its
// own, beside the integrations the engine has itself.
//
// THE ANSWERS STAND APART FROM THE ENGINE'S KEYS, under settings, so a key the
// engine adds one day never meets a setting some module has already.
type Connection struct {
	Module    string         `yaml:"module,omitempty" json:"module,omitempty" js:"maxlen=40" desc:"The installed module this connects, by its name under modules. Absent: the one of the connection's own name. A second account at the same app is a second connection with a name of its own."`
	Base      string         `yaml:"base,omitempty" json:"base,omitempty" js:"maxlen=40" desc:"For a product of a module that has several: the connection to that module it rests on, by its name here. The module is then that one's."`
	Product   string         `yaml:"product,omitempty" json:"product,omitempty" js:"maxlen=40" desc:"With base: which of the module's products this connects. Absent: the one of the connection's own name."`
	Approvers []string       `yaml:"approvers,omitempty" json:"approvers,omitempty" desc:"Optional. Handles of human seats asked first about a call of a tool that asks an administrator, where the module has any. Only an administrator may allow or deny one."`
	Spend     *GrowthSpend   `yaml:"spend,omitempty" json:"spend,omitempty" desc:"Optional. The spending caps of each account agents may ask to spend on, in its currency, where the module has a tool that spends. An account without both caps refuses every spend call; reading and pausing go on."`
	Settings  map[string]any `yaml:"settings,omitempty" json:"settings,omitempty" secret:"true" desc:"The answers to the module's form, each under its setting's name. A secret is written as a ${NAME} the engine keeps the value under."`
}

// RoleConnection is one agent's part in a connected module.
type RoleConnection struct {
	Enabled     *bool                      `yaml:"enabled,omitempty" json:"enabled,omitempty" desc:"Whether this agent uses the integration."`
	Identity    string                     `yaml:"identity,omitempty" json:"identity,omitempty" js:"enum=own|company" desc:"Who the agent works there as, where the module lets a company choose. own: an account of its own, which Crewlet makes. company: the company's account; one it had of its own is turned off and kept. Absent: what the module says of an agent that nobody chose for, which another version of it may say differently."`
	Level       string                     `yaml:"level,omitempty" json:"level,omitempty" js:"maxlen=200" desc:"What the agent may do there: one of the levels the module has. Absent: the module's first, which is the least."`
	Permissions map[string]PermissionLevel `yaml:"permissions,omitempty" json:"permissions,omitempty" desc:"What the agent holds of each of the app's permissions, where the module gives them one by one in place of levels: read or write, each under the name the vendor's API has for it. One left out is No access."`
	Scope       []string                   `yaml:"scope,omitempty" json:"scope,omitempty" desc:"What the agent is narrowed to, where the module has a scope, such as the zones it may work on. Absent: what the module says an agent without one reaches."`
	Grants      []SeatGrant                `yaml:"grants,omitempty" json:"grants,omitempty" desc:"Permissions the agent holds beside its level, where the module has any to give. The integration's Agents tab writes them."`
	Settings    map[string]any             `yaml:"settings,omitempty" json:"settings,omitempty" desc:"The answers to what the module asks about each agent, each under its setting's name. Never a secret: an agent's own is kept sealed, apart from the settings."`
}

// ConnectionOf is what the company's connection of that name is to, or would be
// ([Company.Connection]).
func (c *Company) ConnectionOf(name string) module.Ref {
	conn, _ := c.Connection(name)
	return c.Connects(name, conn)
}

// Connection is the company's connection of that name and that there is one, or the one that
// would be made under it: to the installed module of that name, or to the product of that name.
//
// A PRODUCT IS FOUND BY ITS NAME WHERE ONE CONNECTION ALONE CAN BE WHAT IT RESTS ON. With two
// to its module a person says which, and with none there is nothing to connect it to yet.
func (c *Company) Connection(name string) (conn Connection, made bool) {
	if conn, made = c.Integrations.Connections[name]; made {
		return conn, true
	}
	if _, installed := c.Modules[name]; !installed && IsConnectionName(name) {
		if of := c.Offering(name); len(of) == 1 {
			return Connection{Base: of[0]}, false
		}
	}
	return Connection{}, false
}

// Offering is the connections that a connection to the product of that name can rest on,
// sorted: each to its module that has none to it yet.
func (c *Company) Offering(product string) []string {
	var out []string
	for _, base := range c.Connections() {
		if slices.ContainsFunc(c.unconnected(base), func(p *module.Definition) bool { return p.Name == product }) {
			out = append(out, base)
		}
	}
	return out
}

// Offered is each product that would be connected under its own name ([Company.Connection]).
func (c *Company) Offered() []string {
	var out []string
	for _, base := range c.Connections() {
		for _, p := range c.unconnected(base) {
			if conn, made := c.Connection(p.Name); !made && conn.Base == base {
				out = append(out, p.Name)
			}
		}
	}
	return out
}

// unconnected is the products of the module that the connection called base is to, which no
// connection resting on it is to. One to a product itself has none.
func (c *Company) unconnected(base string) []*module.Definition {
	d, there := c.Connected(base)
	if !there || len(d.Products) == 0 {
		return nil
	}
	taken := c.RestOn(base)
	return slices.DeleteFunc(slices.Clone(d.Products), func(p *module.Definition) bool {
		return slices.ContainsFunc(taken, func(name string) bool { return c.ConnectionOf(name).Product == p.Name })
	})
}

// Connects is what conn would be to under that name.
func (c *Company) Connects(name string, conn Connection) module.Ref {
	if conn.Base == "" {
		return module.Ref{Installed: cmp.Or(conn.Module, name)}
	}
	return module.Ref{Installed: cmp.Or(c.Integrations.Connections[conn.Base].Module, conn.Base),
		Product: cmp.Or(conn.Product, name)}
}

// Connected is the definition of what a connection is to, and false where the
// company has no such connection, or its module's definition was not read.
func (c *Company) Connected(connection string) (*module.Definition, bool) {
	if c == nil || !c.connects(connection) {
		return nil, false
	}
	return c.Definition(c.ConnectionOf(connection))
}

// Definition is that of an installed module or of its product, and false where this
// process has not read the one or it has no such other.
func (c *Company) Definition(of module.Ref) (*module.Definition, bool) {
	d, read := c.Module(of.Installed)
	if read && of.Product != "" {
		d = d.Product(of.Product)
	}
	return d, d != nil
}

// RestOn is the connections that rest on the one of that name, sorted.
func (c *Company) RestOn(connection string) []string {
	return slices.DeleteFunc(c.Connections(), func(name string) bool {
		return c.Integrations.Connections[name].Base != connection
	})
}

// Siblings is the connections that rest on the same one as the one of that name, and that
// one itself, but for the one named. An agent may have one account at the app for several.
func (c *Company) Siblings(connection string) []string {
	conn, _ := c.Connection(connection)
	base := cmp.Or(conn.Base, connection)
	return slices.DeleteFunc(append([]string{base}, c.RestOn(base)...), func(name string) bool { return name == connection })
}

// connects reports whether the company has a connection of that name to an
// installed module.
func (c *Company) connects(connection string) bool {
	_, made := c.Integrations.Connections[connection]
	return made
}

// Connections is the name of every connected module, sorted.
func (c *Company) Connections() []string {
	if c == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(c.Integrations.Connections))
}

// Continues reports whether the integration of that name is the one prior had.
// WHAT MAKES IT THE SAME ONE IS WHAT IT IS TO: the installed module, its
// product and the connection it rests on. Other answers (a new key, another
// account) are a change of that connection; another app under its name is one
// that ended and one that was made.
func (c *Company) Continues(prior *Company, name string) bool {
	if !slices.Contains(c.ConnectionNames(), name) || !slices.Contains(prior.ConnectionNames(), name) {
		return false
	}
	return c.ConnectionOf(name) == prior.ConnectionOf(name) &&
		c.Integrations.Connections[name].Base == prior.Integrations.Connections[name].Base
}

// ConnectionNames is every integration the company has under its name: its
// connections, and the engine's own SSH. None of a company that isn't there.
func (c *Company) ConnectionNames() []string {
	if c == nil {
		return nil
	}
	names := c.Connections()
	if c.Integrations.SSH != nil {
		names = append(names, "ssh")
	}
	return names
}

// form is one half of a module's form as somebody filled it in: the company's,
// or one agent's.
type form struct {
	*module.Party
	module            *module.Definition
	path              Path
	connection, agent string
	app               string // what a person reads for the connection
	space             module.Space
	values            map[string]any
	part              RoleConnection // an agent's

	// on says that the company or the agent uses it.
	on bool
}

// judge says what is wrong with the answers. An agent's own secrets are kept
// apart from the document, so none may be in one's.
func (f form) judge(agent func(handle string) bool) []module.Fault {
	return f.Judge(module.Answered{Values: f.values, NoSecrets: f.agent != "", Later: envref.Has, Agent: agent})
}

// unanswered is what is left to answer, as far as the document can say: whether
// an agent's secret is there, the connection's status does.
//
// AN AGENT THAT WORKS AS THE COMPANY IS ASKED NOTHING: the answers are for an account of its own.
func (f form) unanswered() []*module.Setting {
	if f.agent != "" && f.part.WorksAsCompany(f.module) {
		return nil
	}
	return slices.DeleteFunc(f.Unanswered(f.values), func(s *module.Setting) bool {
		return f.agent != "" && s.Kind == module.SettingSecret
	})
}

// keptReads is every value the engine keeps for f under a name of its own
// making, at the connection it is kept for. One that is issued is kept nowhere, and a
// person's sign-in under no such name, so nobody has to be told not to clear it out.
func (f form) keptReads() []Reference {
	var out []Reference
	add := func(value string) {
		out = append(out, Reference{Path: f.path.String(), Name: f.space.SecretName(value, f.agent)})
	}
	for _, k := range f.Keeps {
		if k.Stored() {
			add(k.Name)
		}
	}
	for _, s := range f.Settings {
		if s.Kind == module.SettingSecret && f.agent != "" {
			add(s.Name)
		}
	}
	return out
}

// agentReads is what the engine keeps for the agent of this handle at the
// connected modules, or has issued, whether it is on there or not: the name each
// value is under, and the connection it is of.
func (c *Company) agentReads(handle string) map[string]string {
	out := map[string]string{}
	for _, name := range c.Connections() {
		d, ok := c.Connected(name)
		if !ok || d.Agent == nil {
			continue
		}
		for _, read := range (form{Party: &d.Agent.Party, space: c.space(name), agent: handle}).keptReads() {
			out[read.Name] = name
		}
		for _, k := range d.Agent.Keeps {
			if k.Issued != nil {
				out[c.space(name).SecretName(k.Name, handle)] = name
			}
		}
		if d.Revokes() {
			out[c.retired(name, handle)] = name
		}
	}
	return out
}

// retired is the name that what the agent with handle signed in with before at a
// connection is sealed under, until its vendor has ended it.
func (c *Company) retired(connection, handle string) string {
	return c.space(connection).SecretName(module.RetiredField, handle)
}

// space is where the connection's own values are sealed.
func (c *Company) space(connection string) module.Space {
	return c.ConnectionOf(connection).Space(connection)
}

// forms is every form somebody of the company filled in, by the definition of
// says each connection has. A connection it has none for is passed over.
func (c *Company) forms(of func(connection string) (*module.Definition, bool)) iter.Seq[form] {
	return func(yield func(form) bool) {
		for _, name := range c.Connections() {
			if d, ok := of(name); ok && !yield(form{Party: &d.Company, module: d, connection: name, app: module.ConnectionName(d.Title, c.ConnectionOf(name), name), space: c.space(name), on: true,
				path: entry(field("integrations"), name), values: d.Company.WithUnits(c.Integrations.Connections[name].Settings, c.UnitsName)}) {
				return
			}
		}
		for role, base := range c.EachRole() {
			for _, name := range slices.Sorted(maps.Keys(role.Integrations.Connections)) {
				d, ok := of(name)
				if !ok {
					continue
				}
				asks, part := &module.Party{}, role.Integrations.Connections[name]
				if d.Agent != nil {
					asks = &d.Agent.Party
				}
				if !yield(form{Party: asks, module: d, connection: name, app: module.ConnectionName(d.Title, c.ConnectionOf(name), name),
					space: c.space(name), agent: role.IdentityKey(), on: SeatAccessOn(part.Enabled), path: entry(at(base, "integrations"), name), values: part.Settings, part: part}) {
					return
				}
			}
		}
	}
}

// MaxConnections bounds a company's connections to installed modules, at as many
// as it has modules at most ([MaxModules]). Each is a pass of its own every
// reconcile interval, and a line of what every agent is told it may use.
const MaxConnections = MaxModules

// validateConnections holds every connection to the form of the module it is
// of, and every agent's part in one to the form the module has for an agent.
// What is only missing is no fault ([Company.connectionWarnings]).
//
// AN ADMISSION RULE: what a newer build calls an integration of its own is a
// connection of nothing to this one, and it must run the company all the same.
func (c *Company) validateConnections(o *org.Organization) error {
	var p problems
	if made := len(c.Integrations.Connections); made > MaxConnections {
		p.add(field("integrations"), ErrOutOfRange, "%d connections to installed modules; the most is %d", made, MaxConnections)
	}
	for _, name := range c.Connections() {
		c.judgeConnection(&p, name, c.Integrations.Connections[name])
	}
	for f := range c.forms(c.Connected) {
		for _, fault := range f.judge(func(handle string) bool { return o.AgentSeatByHandle(handle) != nil }) {
			p.add(entry(at(f.path, "settings"), fault.Setting), ErrShape, "%s", fault.Says)
		}
		if f.agent != "" && f.on && f.module.Agent == nil && len(f.module.Tools) == 0 {
			none := f.app + " gives an agent nothing to use, so none is turned on there"
			p.addSaying(f.path, ErrConflict, none+".", none)
		}
		f.judgeAccess(&p)
		if f.agent == "" {
			f.judgeSpend(&p, c.Integrations.Connections[f.connection].Spend)
		}
	}
	return p.err()
}

// judgeSpend holds what a connection's spending is limited to, to accounts of its module's.
// The amounts are held to every product's rules ([Company.validateGrowth]).
func (f form) judgeSpend(p *problems, limits *GrowthSpend) {
	here, spend := at(f.path, "spend"), f.module.Spend
	if limits == nil {
		return
	}
	if spend == nil {
		p.add(here, ErrUnknownValue, "%s has no tool that spends, so leave spend out", f.module.Title)
		return
	}
	for i, c := range limits.Accounts {
		if account := strings.TrimSpace(c.Account); account != "" && !spend.Account.Fits(account) {
			p.add(at(idx(at(here, "accounts"), i), "account"), ErrShape, "%q is no %s: %s", account, spend.Account.Label, spend.Account.Shape.Says)
		}
	}
}

// judgeAccess holds what an agent may do to what its module has. Which entries and
// permissions there are is the vendor's to say, where they are chosen.
func (f form) judgeAccess(p *problems) {
	f.judgeIdentity(p)
	if f.part.Level != "" {
		f.judgeLevel(p)
	}
	f.judgePermissions(p)
	switch reach := f.module.Reach(); {
	case len(f.part.Scope) == 0:
	case reach == nil:
		p.add(at(f.path, "scope"), ErrUnknownValue, "%s has no scope: every agent there reaches the same, so leave scope out", f.module.Title)
	default:
		if len(f.part.Scope) > maxScope {
			p.addSaying(at(f.path, "scope"), ErrOutOfRange,
				fmt.Sprintf("%d are chosen for one agent at %s, and the most is %d. Take some out.", len(f.part.Scope), f.app, maxScope),
				"%d entries; the most is %d", len(f.part.Scope), maxScope)
		}
		for i, entry := range f.part.Scope {
			switch here := idx(at(f.path, "scope"), i); {
			case strings.TrimSpace(entry) == "" || len(entry) > maxScopeEntry:
				p.addSaying(here, ErrShape,
					fmt.Sprintf("Each entry chosen at %s names one %s, in at most %d characters.", f.app, reach.One, maxScopeEntry),
					"must name one %s, in at most %d characters", reach.One, maxScopeEntry)
			case slices.Contains(f.part.Scope[:i], entry):
				p.add(here, ErrConflict, "%q is here twice", entry)
			case reach.Shape != nil && !reach.Shape.Pattern.MatchString(entry):
				p.addSaying(here, ErrShape,
					fmt.Sprintf("%q is no %s at %s: it has to be %s.", entry, reach.One, f.app, reach.Shape.Says),
					"%q is no %s: %s", entry, reach.One, reach.Shape.Says)
			}
		}
	}
	switch {
	case len(f.part.Grants) == 0:
	case f.module.Grantable() == nil:
		p.add(at(f.path, "grants"), ErrUnknownValue, "%s gives an agent nothing beside its level, so leave grants out", f.module.Title)
	default:
		checkSeatGrants(p, at(f.path, "grants"), f.part.Grants)
	}
}

// judgeIdentity holds who an agent works as to a module that lets a company choose.
func (f form) judgeIdentity(p *problems) {
	here := at(f.path, "identity")
	switch is := f.part.Identity; {
	case is == "":
	case is != SeatIdentityOwn && is != SeatIdentityCompany:
		p.add(here, ErrUnknownValue, "%q is not an identity; give %s", is, words.Or([]string{SeatIdentityOwn, SeatIdentityCompany}))
	case f.module.CompanyOr() != "":
	case f.module.AsCompany():
		p.add(here, ErrUnknownValue, "every agent works at %s as the company, so leave identity out", f.module.Title)
	default:
		p.add(here, ErrUnknownValue, "every agent has an account of its own at %s, so leave identity out", f.module.Title)
	}
}

// WorksAsCompany reports whether an agent with this part in a connection to d works there as
// the company, in place of the account of its own that the module's program would make.
func (part RoleConnection) WorksAsCompany(d *module.Definition) bool {
	switch use := d.CompanyOr(); {
	case use == "":
		return false
	case part.Identity != "":
		return part.Identity == SeatIdentityCompany
	default:
		return use == module.CompanyDefault
	}
}

// The bounds of an agent's scope: what a program may list ([ask.ScopeOffer]), and an
// id of a vendor's.
const (
	maxScope      = 500
	maxScopeEntry = 256
)

// scopeRequired is [SeatScopeRequired], with what a connected module says of itself, and how a
// person reads it: the app's name, and what one entry is.
func (c *Company) scopeRequired(lane string) (app, one string, required bool) {
	d, ofModule := c.Connected(lane)
	if !ofModule {
		return "SSH", "host", SeatScopeRequired(lane)
	}
	reach := d.Reach()
	if reach == nil || !reach.Required {
		return "", "", false
	}
	return module.ConnectionName(d.Title, c.ConnectionOf(lane), lane), reach.One, true
}

// judgeLevel holds an agent's level to those its module has. One whose program lists
// them has its vendor's own, which only the vendor knows.
func (f form) judgeLevel(p *problems) {
	levels := f.module.Levels()
	if f.module.ListsLevels() {
		return
	}
	if len(levels) == 0 {
		p.add(at(f.path, "level"), ErrUnknownValue, "%s has no levels: an agent is on there or off, so leave level out", f.module.Title)
		return
	}
	var known []string
	for _, l := range levels {
		if l.Value == f.part.Level {
			return
		}
		known = append(known, l.Value)
	}
	p.add(at(f.path, "level"), ErrUnknownValue, "%q is no level of %s: write %s", f.part.Level, f.module.Title, words.Or(known))
}

// judgePermissions holds what an agent is given one by one to what its module has.
func (f form) judgePermissions(p *problems) {
	here := at(f.path, "permissions")
	if len(f.part.Permissions) > 0 && len(f.module.Permissions()) == 0 {
		p.add(here, ErrUnknownValue, "%s has no permissions to give one by one, so leave permissions out", f.module.Title)
		return
	}
	for _, key := range sortedKeys(f.part.Permissions) {
		level := f.part.Permissions[key]
		switch permission, there := f.module.Permission(key); {
		case !there:
			var known []string
			for _, k := range f.module.Permissions() {
				known = append(known, k.Key)
			}
			p.add(at(here, key), ErrUnknownValue, "%q is no permission of %s: write one of %s", key, f.module.Title, words.Or(known))
		case !level.Valid():
			p.add(at(here, key), ErrUnknownValue, "%q is no level of a permission: write read or write, or leave the permission out for No access", level)
		case !permission.Offers(level):
			p.add(at(here, key), ErrUnknownValue, "%s gives %s as write or not at all: write write, or leave it out", f.module.Title, permission.Label)
		}
	}
	for _, fault := range f.module.Lacking(f.part.Permissions) {
		p.addSaying(at(here, fault.Setting), ErrConflict, fault.Says+".", "%s", fault.Says)
	}
}

// takenNames are the well-formed names no connection has, and why: the page at
// integrations/<name>, which would be its own, shows something else, or the
// engine's own events and work items go by the name.
//
// WHOSE A NAME IS DECIDES HOW IT IS READ. Under one of the engine's, a module's
// parser would take the engine's place, a stranger's account would be read as an
// agent's handle, and an app's item as a task of Worklet's.
var takenNames = func() map[string]string {
	names := map[string]string{
		"catalog": "catalog is where the Integrations page lists what there is to install",
	}
	for _, own := range []string{"access_review", "alarms", "artifact", "atlas_drift", "chat", "code", "email",
		"native", "page", "work"} {
		names[own] = own + " is what the engine calls something of its own"
	}
	// A setting names a connection beside these words ([Company.TrackerConnection]).
	for _, word := range []string{string(TrackerWorklet), string(KnowledgeDoclet), string(ChatChatlet), string(TrackerNone)} {
		names[word] = word + " is what a company writes for a tracker, a knowledge base or a chat that is no connection"
	}
	return names
}()

// IsConnectionName reports a name a connection to a module may have, so none of
// the engine's own integrations'. Whether the company has made one under it is
// [Company.Connected]'s to say.
func IsConnectionName(name string) bool {
	return module.IsName(name) && takenNames[name] == "" && !slices.Contains(integrationKeys(), name)
}

// judgeConnection holds a connection to what one may be called, and to a module or a
// product there is.
func (c *Company) judgeConnection(p *problems, name string, conn Connection) {
	path, named := entry(field("integrations"), name), conn.Module
	of := c.Connects(name, conn)
	_, installed := c.Modules[of.Installed]
	_, taken := c.Modules[name]
	switch {
	case !module.IsName(name):
		p.add(path, ErrShape, "%q must be small letters, digits and single underscores, beginning with a letter, "+
			"and at most %d characters", name, module.MaxName)
	case takenNames[name] != "":
		p.add(path, ErrConflict, "%s; call this connection something else", takenNames[name])
	case taken && of != (module.Ref{Installed: name}):
		p.add(path, ErrConflict, "%s is an installed module, whose own connection has that name; "+
			"call this connection something else", name)
	case conn.Base != "" || conn.Product != "":
		c.judgeBase(p, path, name, conn)
	case !installed && named == "":
		p.add(path, ErrUnknownValue, "%s is no integration of the engine's own, and no module is installed under "+
			"that name. Install it under modules.%s, or name the module it connects under module", name, name)
	case !installed:
		p.add(at(path, "module"), ErrUnknownValue, "no module is installed under modules.%s", named)
	}
	if d, read := c.Definition(of); read && len(d.Tools) > 0 {
		c.judgeToolNames(p, path, name, d)
	}
}

// judgeBase holds a connection to a product to the one it rests on.
//
// ONE A PRODUCT AND BASE: each agent has one account there, which two connections would
// give different things to and take away from one another.
func (c *Company) judgeBase(p *problems, path Path, name string, conn Connection) {
	base, there := c.Integrations.Connections[conn.Base]
	of := c.Connects(name, conn)
	d, read := c.Module(of.Installed)
	switch {
	case conn.Base == "":
		p.add(at(path, "base"), ErrMissing, "names the connection that the product %s rests on", conn.Product)
	case conn.Module != "":
		p.add(at(path, "module"), ErrConflict, "says what base does already: a product is of the module that %s connects, "+
			"so leave module out", conn.Base)
	case conn.Base == name || base.Base != "":
		p.add(at(path, "base"), ErrConflict, "%s is a connection to a product itself; name the one to its module", conn.Base)
	case !there:
		p.add(at(path, "base"), ErrUnknownValue, "no connection is called %s, and %s works only with one to its module",
			conn.Base, name)
	case !read: // its module's own fault, said there
	case d.Product(of.Product) == nil && len(d.Products) == 0:
		p.add(at(path, "base"), ErrUnknownValue, "%s has no products: name the module this connects under module instead", d.Title)
	case d.Product(of.Product) == nil:
		p.add(at(path, "product"), ErrUnknownValue, "%s has no product %q: write %s", d.Title, of.Product, words.Or(productNames(d)))
	default:
		for _, other := range c.RestOn(conn.Base) {
			if other != name && c.ConnectionOf(other) == of {
				p.add(path, ErrConflict, "%s and %s are the same product of %s, and an agent has one account there; "+
					"keep one", name, other, conn.Base)
			}
		}
	}
}

func productNames(d *module.Definition) []string {
	var out []string
	for _, p := range d.Products {
		out = append(out, p.Name)
	}
	return out
}

// judgeToolNames holds the names a connection gives its module's tools to what
// a harness takes, and to being nobody else's: each is the connection's name
// and the tool's own ([module.ToolName]), and a harness is handed them as a
// server of the connection's name, as it is an MCP server's.
func (c *Company) judgeToolNames(p *problems, path Path, name string, d *module.Definition) {
	if slices.Contains([]string{ToolServerName, claudeContainerServer, browser.ServerName}, name) {
		p.add(path, ErrConflict, "%s is a name the engine gives tools of its own; call this connection something else", name)
	}
	if slices.ContainsFunc(c.MCPServers, func(s MCPServer) bool { return s.Name == name }) {
		p.add(path, ErrConflict, "%s is an MCP server too, and an agent could not tell their tools apart; "+
			"call this connection something else", name)
	}
	longest := slices.MaxFunc(d.Tools, func(a, b module.Tool) int { return cmp.Compare(len(a.Name), len(b.Name)) }).Name
	if room := module.MaxConnectionName(longest); len(name) > room {
		p.add(path, ErrShape, "%s is too long a name here: an agent would call one of its tools %s, which is longer "+
			"than a model takes. Take a name of at most %d characters", name, module.ToolName(name, longest), room)
	}
	for _, other := range c.Connections() {
		of, read := c.Connected(other)
		if !read || other == name {
			continue
		}
		for _, t := range d.Tools {
			called := module.ToolName(name, t.Name)
			own, _ := strings.CutPrefix(called, module.ToolName(other, ""))
			if _, met := of.Tool(own); met && own != called {
				p.add(path, ErrConflict, "%s and %s would both give an agent a tool called %s; "+
					"call this connection something else", name, other, called)
			}
		}
	}
}

// CanConnect says why the company can't be given conn under that name, and nil where it
// can.
func (c *Company) CanConnect(name string, conn Connection) error {
	var p problems
	if c.connects(name) || slices.Contains(integrationKeys(), name) {
		p.add(entry(field("integrations"), name), ErrConflict, "%s is taken already; call this connection something else", name)
		return p.err()
	}
	c.judgeConnection(&p, name, conn)
	return p.err()
}

// connectionWarnings says what each connection still needs before it works: the
// company's answers, and those of every agent that is on there.
func (c *Company) connectionWarnings() []Warning {
	var out []Warning
	for f := range c.forms(c.Connected) {
		if !f.on {
			continue
		}
		for _, s := range f.unanswered() {
			w := unansweredAdvice.raise(entry(at(f.path, "settings"), s.Name),
				fmt.Sprintf("%s does not work until this has %s", f.module.Title, s.Label))
			w.Item = s.Label
			out = append(out, w)
		}
	}
	return out
}

// Answer is one answer to a module's form, and where the document has it.
type Answer struct {
	Path       Path
	Connection string

	// Agent is the agent whose answer it is, and empty for the company's own.
	Agent string

	// Setting is what it answers, and Label how a person reads that. The connection's own
	// spending caps, which no setting asks for, have none.
	Setting, Label string
}

// answer is where f has the answer to a setting, by the name f has for it.
func (f form) answer(setting string) Answer {
	a := Answer{Path: entry(at(f.path, "settings"), setting), Connection: f.connection, Agent: f.agent, Setting: setting, Label: setting}
	for _, s := range f.Settings {
		if s.Name == setting {
			a.Label = s.Label
		}
	}
	return a
}

// Refit says what becomes of the answers there are once to takes the place of
// the installed module: those it doesn't take, which have to leave the document
// with the same write, and those it is the first to need.
func (c *Company) Refit(installed string, to *module.Definition) (stale, needed []Answer) {
	was := map[string]form{}
	for f := range c.forms(c.Connected) {
		was[f.path.String()] = f
	}
	for f := range c.forms(func(connection string) (*module.Definition, bool) {
		of := c.ConnectionOf(connection)
		if of.Product != "" {
			product := to.Product(of.Product)
			return product, of.Installed == installed && product != nil
		}
		return to, of.Installed == installed
	}) {
		before, read := was[f.path.String()]
		for _, fault := range f.judge(nil) {
			if read {
				stale = append(stale, before.answer(fault.Setting))
			} else {
				stale = append(stale, f.answer(fault.Setting))
			}
		}
		for _, s := range f.unanswered() {
			if f.on && !(read && slices.ContainsFunc(before.unanswered(), func(b *module.Setting) bool { return b.Name == s.Name })) {
				needed = append(needed, f.answer(s.Name))
			}
		}
		if f.agent == "" && to.Spend == nil && c.Integrations.Connections[f.connection].Spend != nil {
			stale = append(stale, Answer{Path: at(f.path, "spend"), Connection: f.connection, Label: "Spending caps"})
		}
	}
	return stale, needed
}

var unansweredAdvice = says("Integrations that aren't finished",
	"This integration doesn't work until the missing setting is filled in.")

// showPlainSettings puts back into a masked copy of c every answer that its
// module's definition says is no secret. One whose definition was not read
// stays masked whole: nobody can say which of its answers is a key.
func (c *Company) showPlainSettings(masked *Company) {
	for name, conn := range c.Integrations.Connections {
		d, read := c.Connected(name)
		if !read {
			continue
		}
		shown := masked.Integrations.Connections[name].Settings
		for _, s := range d.Company.Settings {
			if v, answered := conn.Settings[s.Name]; answered && s.Kind != module.SettingSecret {
				shown[s.Name] = copiedPlain(v)
			}
		}
	}
}

// copiedPlain is an answer copied, so the masked company shares nothing with
// the one that runs.
func copiedPlain(v any) any {
	if items, isList := v.([]any); isList {
		return slices.Clone(items)
	}
	return v
}

// MarshalJSON writes each connection beside the engine's own integrations.
func (i Integrations) MarshalJSON() ([]byte, error) {
	type fields Integrations
	return marshalOpen(fields(i), i.Connections)
}

// UnmarshalJSON reads every key that is none of the engine's own as a
// connection.
func (i *Integrations) UnmarshalJSON(data []byte) error {
	type fields Integrations
	return unmarshalOpen(data, (*fields)(i), &i.Connections)
}

// MarshalJSON writes the agent's part in each connection beside its blocks at
// the engine's own integrations.
func (r RoleIntegrations) MarshalJSON() ([]byte, error) {
	type fields RoleIntegrations
	return marshalOpen(fields(r), r.Connections)
}

// UnmarshalJSON reads every key that is none of the engine's own as a
// connection.
func (r *RoleIntegrations) UnmarshalJSON(data []byte) error {
	type fields RoleIntegrations
	return unmarshalOpen(data, (*fields)(r), &r.Connections)
}

// marshalOpen is fields as JSON with the entries of rest beside them, which
// `,inline` is to the YAML decoder and nothing is to encoding/json.
func marshalOpen[E any](fields any, rest map[string]E) ([]byte, error) {
	out, err := json.Marshal(fields)
	if err != nil || len(rest) == 0 {
		return out, err
	}
	for name := range rest {
		if isField(reflect.TypeOf(fields), name) {
			return nil, fmt.Errorf("%s is an integration of the engine's own, and a connection has its name", name)
		}
	}
	more, err := json.Marshal(rest)
	if err != nil {
		return nil, err
	}
	if len(out) == len("{}") {
		return more, nil
	}
	return append(append(out[:len(out)-1], ','), more[1:]...), nil
}

// unmarshalOpen reads data into fields, and every further key into rest. One
// that is no entry is a newer build's own, which an older one runs without and
// [CarryUnknown] keeps.
func unmarshalOpen[E any](data []byte, fields any, rest *map[string]E) error {
	if err := json.Unmarshal(data, fields); err != nil {
		return err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	for name, raw := range all {
		var e E
		if isField(reflect.TypeOf(fields).Elem(), name) || !readsAs(raw, &e) {
			continue
		}
		if *rest == nil {
			*rest = map[string]E{}
		}
		(*rest)[name] = e
	}
	return nil
}

// readsAs reads raw, an object, into entry, and reports whether it is one.
func readsAs(raw []byte, entry any) bool {
	return bytes.HasPrefix(raw, []byte("{")) && json.Unmarshal(raw, entry) == nil
}

// isField reports a JSON key that a field of t takes, in any case, as
// encoding/json matches one.
func isField(t reflect.Type, key string) bool {
	for name := range jsonFields(t) {
		if strings.EqualFold(name, key) {
			return true
		}
	}
	return false
}

// entriesOf is the type of the entries a struct holds beside its fields, in an
// inlined map, and false for a struct that has none.
func entriesOf(t reflect.Type) (reflect.Type, bool) {
	if t.Kind() != reflect.Struct {
		return nil, false
	}
	for i := range t.NumField() {
		if f := t.Field(i); f.Type.Kind() == reflect.Map && inlined(f) {
			return f.Type.Elem(), true
		}
	}
	return nil, false
}

// under is where a struct's field stands in the document: beneath its own name,
// or, where it is inlined, where the struct stands.
func under(parent Path, f reflect.StructField) Path {
	if inlined(f) {
		return parent
	}
	return at(parent, jsonName(f))
}
