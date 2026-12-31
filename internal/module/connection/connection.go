package connection

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// ErrNone reports a name that is neither a connection's nor an installed
// module's.
var ErrNone = errors.New("connection: the company has none of that name")

// Lookup reads a secret or a variable by its name, and answers false for one
// that is not set.
type Lookup func(name string) (string, bool)

// Connection is one connection to a module or to one of its products: what that is,
// and what the company and its agents answered to its form.
type Connection struct {
	Name string

	// Ref is what it is to, by its names, and Module the definition of that: a second
	// connection to a module has a name of its own. Package is how the settings pin the
	// module's version.
	module.Ref

	Module  *module.Definition
	Package config.Module

	// Base is the connection to the module that one to a product rests on, and nil for
	// one to the module.
	Base *Connection

	// Made says the company's document holds the connection. Without it, this
	// is what connects an installed module nobody connected yet.
	Made bool

	// saved is what the document has for the company, and answers that with what its units
	// name in each list that is left to them ([module.Setting.Units]).
	saved, answers map[string]any
	unitsName      func(module.Units) []string

	// agents is worked out where it is first asked for: a connection is read
	// per agent in places that want nothing of the others.
	agents func() map[string]part

	// family is each other connection that rests on the same one as this, and that one.
	family func() ([]*Connection, error)

	// LastNamed has what the vendor called the levels and scope entries of its agents
	// last ([seataccess.NamedFrom]), for words about one that the module's file does not
	// name. It is asked only for such a one. Nil, those words have its id.
	LastNamed func() seataccess.Options
}

// lastNamed is [Connection.LastNamed], or no names.
func (c *Connection) lastNamed() seataccess.Options {
	if c.LastNamed == nil {
		return seataccess.Options{}
	}
	return c.LastNamed()
}

// part is one agent's.
type part struct {
	name    string
	on      bool
	company bool // it works there as the company, with no account of its own
	answers map[string]any
	want    seataccess.Desired // of one the document has nothing of, what a save of its form makes
	level   bool               // the document says its level
	named   []string           // its scope as the company wrote it, in that order, which want's is not
}

// Of is the company's connection of that name, or the one that its installed module of
// that name, or a module's product, would get ([config.Company.Connection]). It fails with
// [ErrNone] where there is neither, and with [config.ErrModuleUnavailable] where this node
// has not read the module.
func Of(c *config.Company, name string) (*Connection, error) {
	if c == nil {
		return nil, ErrNone
	}
	conn, made := c.Connection(name)
	return build(c, name, conn, made)
}

// New is what makes conn under a name of the caller's choice, which a second account at
// one app and a module's product need. It fails with what is wrong with the two
// ([config.Company.CanConnect]), and as [Of] does.
func New(c *config.Company, name string, conn config.Connection) (*Connection, error) {
	if err := c.CanConnect(name, conn); err != nil {
		return nil, err
	}
	return build(c, name, conn, false)
}

func build(c *config.Company, name string, conn config.Connection, made bool) (*Connection, error) {
	of := c.Connects(name, conn)
	pinned, installed := c.Modules[of.Installed]
	if !installed {
		return nil, fmt.Errorf("%w: %q", ErrNone, name)
	}
	if _, read := c.Module(of.Installed); !read {
		return nil, config.ModuleUnavailable(of.Installed, errors.New("this node has not read its package"))
	}
	d, there := c.Definition(of)
	if !there {
		return nil, fmt.Errorf("%w: %q, and %s has no product %s", ErrNone, name, of.Installed, of.Product)
	}
	var base *Connection
	if conn.Base != "" {
		var err error
		if base, err = Of(c, conn.Base); err != nil {
			return nil, fmt.Errorf("what %s rests on: %w", name, err)
		}
	}
	return &Connection{
		Name: name, Module: d, Ref: of, Package: pinned, Base: base, Made: made,
		saved: conn.Settings, answers: d.Company.WithUnits(conn.Settings, c.UnitsName), unitsName: c.UnitsName,
		agents: sync.OnceValue(func() map[string]part {
			out := map[string]part{}
			for role := range c.EachRole() {
				if role.Kind != org.KindHuman {
					own := role.Integrations.Connections[name]
					want, there := seataccess.DesiredOf(c, role, seataccess.Lane(name))
					if !there {
						want = seataccess.Unchosen(c, seataccess.Lane(name))
					}
					out[role.IdentityKey()] = part{
						name: role.Name, on: config.SeatAccessOn(own.Enabled), company: own.WorksAsCompany(d), answers: own.Settings,
						want: want, level: own.Level != "", named: own.Scope,
					}
				}
			}
			return out
		}),
		family: sync.OnceValues(func() ([]*Connection, error) { return familyOf(c, name, cmp.Or(conn.Base, name)) }),
	}, nil
}

// Names is every connection of the company's, and every installed module and product that
// would get one of its own name.
func Names(c *config.Company) []string {
	names := slices.AppendSeq(c.Offered(), maps.Keys(c.Modules))
	for name := range c.Integrations.Connections {
		if _, installed := c.Modules[c.ConnectionOf(name).Installed]; installed {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// RestsOn is the name of the connection that c rests on, empty for one to a module itself.
func (c *Connection) RestsOn() string {
	if c.Base == nil {
		return ""
	}
	return c.Base.Name
}

// SecretName is the name one of the connection's values is sealed under: agent's,
// or the company's where none is named.
func (c *Connection) SecretName(value, agent string) string {
	return c.Space(c.Name).SecretName(value, agent)
}

// Stored gives a place of the definition as it was stored: agent's own, or the
// company's. A value that names a variable nobody set is no value, so that no
// request is sent with a hole in it.
func (c *Connection) Stored(read Lookup) func(ctx context.Context, agent, place string) (any, bool, error) {
	return func(_ context.Context, agent, place string) (any, bool, error) {
		v, ok := c.stored(read, agent, place)
		return v, ok, nil
	}
}

// partsWith reports that the vendor is told of an agent that leaves, with what is sealed for
// that agent: its account is taken away, its credential ended or its webhook removed.
func (c *Connection) partsWith() bool {
	return c.Module.Makes() || c.Module.Revokes() || c.Module.Webhook.Registers(module.AddressAgent)
}

// stored is what [Connection.Stored] gives. An agent that left the company still has
// what is sealed for it until the vendor was told ([Connection.partsWith]). A credential the
// vendor issues is stored nowhere: whoever reads it here has it from its issuer, all of it
// under the one name.
func (c *Connection) stored(read Lookup, agent, place string) (any, bool) {
	half, name, _ := strings.Cut(place, ".")
	answers := c.answers
	switch half {
	case "base":
		return c.Base.stored(read, "", "company."+name)
	case "agent":
		own, ok := c.agents()[agent]
		switch {
		case !ok && !c.partsWith():
			return nil, false
		case name == "handle":
			return agent, true
		case name == "name" && !ok:
			return nil, false
		case name == "name":
			return own.name, true
		}
		answers = own.answers
	default:
		agent = ""
	}
	if c.Module.IsGiven(place) {
		own := c.agents()[agent]
		return c.Module.Given(place, own.want.Permissions, own.want.Scope, own.named)
	}
	setting, _ := c.Module.Find(place)
	if setting == nil || setting.Kind == module.SettingSecret && agent != "" {
		v, ok := read(c.sealedAs(place, agent))
		if i, _, part := c.Module.Issued(place); i != nil && ok {
			v, ok = i.Part(v, part)
		}
		return v, ok && v != ""
	}
	return resolved(answers[name], read)
}

// caller sends c's requests by stored and shares nothing it fetches, for a look at what is
// typed or not saved yet. Whoever has the engine's own asks by that ([Reads.Sender]).
// signedIn is as [Means] has it, and nil for nobody anywhere.
func (c *Connection) caller(read Lookup, stored Stored, signedIn SignedIn) (*call.Caller, error) {
	o := call.Options{Definition: c.Module, Connection: c.Name, Stored: stored}
	if signedIn != nil {
		o.SignIn = func(ctx context.Context) (*call.SignIn, error) { return signedIn(ctx, c.Name) }
	}
	if c.Base != nil {
		base, err := c.Base.caller(read, c.Base.Stored(read), signedIn)
		if err != nil {
			return nil, err
		}
		o.Base = base
	}
	return call.New(o)
}

// values are what stands in each place, worked out as a request would have it.
func (c *Connection) values(read Lookup, agent string) module.Values {
	return func(place string) (any, bool, error) {
		return c.Module.Value(place, func(place string) (any, bool, error) {
			v, ok := c.stored(read, agent, place)
			return v, ok, nil
		})
	}
}

// Text is what stands in a place, worked out as a request would have it: a
// default where nobody answered, and nothing where no answer asks for it. A list
// is no one text.
func (c *Connection) Text(read Lookup, agent, place string) (string, bool, error) {
	v, ok, err := c.values(read, agent)(place)
	switch v := v.(type) {
	case string:
		return v, ok, err
	case bool:
		return strconv.FormatBool(v), ok, err
	}
	return "", false, err
}

// resolved is an answer with the variables it names read.
func resolved(v any, read Lookup) (any, bool) {
	switch v := v.(type) {
	case nil:
		return nil, false
	case string:
		text, unset := envref.Expand(v, read)
		return strings.TrimSpace(text), len(unset) == 0
	case []any:
		out := make([]any, len(v))
		for i := range v {
			item, ok := resolved(v[i], read)
			if !ok {
				return nil, false
			}
			out[i] = item
		}
		return out, true
	default:
		return v, true
	}
}

// answered is what agent answered, or the company where none is named, with
// every variable read. An answer whose variable nobody set is not among it.
func (c *Connection) answered(read Lookup, agent string) map[string]any {
	party, half := c.party(agent)
	out := map[string]any{}
	for _, s := range party.Settings {
		if v, ok := c.stored(read, agent, half+s.Name); ok {
			out[s.Name] = v
		}
	}
	return out
}

// party is the module's part for agent, or for the company where none is named,
// and what a place in it begins with.
func (c *Connection) party(agent string) (of *module.Party, half string) {
	if agent == "" {
		return &c.Module.Company, "company."
	}
	return vendor{c}.forAgents(), "agent."
}

// Same reports whether o is the same connection as c: to one version of a module, with
// one set of answers from the company, and resting on the same one. What its agents are
// given may differ.
func (c *Connection) Same(o *Connection) bool {
	if c == nil || o == nil {
		return c == o
	}
	return c.Name == o.Name && c.Ref == o.Ref && c.Package == o.Package && reflect.DeepEqual(c.answers, o.answers) && c.Base.Same(o.Base)
}

// EachAgent reports whether the module has something of its own for each agent:
// what it asks, or what the engine keeps for it. An address per agent is proven
// with one of those, so it never comes alone.
func (c *Connection) EachAgent() bool { return c.Module.Agent != nil }

// HasAgent reports whether the company has an agent with this handle.
func (c *Connection) HasAgent(handle string) bool {
	_, ok := c.agents()[handle]
	return ok
}

// On reports whether the agent with this handle is turned on at the connection.
func (c *Connection) On(handle string) bool { return c.agents()[handle].on }

// WorksAsCompany reports an agent that works there as the company, where the module lets a
// company choose ([module.Definition.CompanyOr]).
func (c *Connection) WorksAsCompany(handle string) bool { return c.agents()[handle].company }

// HasOwn reports whether the agent with this handle is to have an account of its own there:
// it is on, and does not work as the company.
func (c *Connection) HasOwn(handle string) bool { return c.On(handle) && !c.WorksAsCompany(handle) }

// Unused reports a connection that nobody signs in at yet: no agent is on, and the company has
// no key of its own there. NOTHING WAS ASKED OF THE VENDOR, so nothing says that it works.
func (c *Connection) Unused() bool {
	if !c.EachAgent() || c.signsIn() {
		return false
	}
	for _, a := range c.agents() {
		if a.on {
			return false
		}
	}
	return true
}

// signsIn reports whether the company has a key of its own there, or of what c rests on: one
// that somebody gave, or one that is kept. What only proves an event is none.
func (c *Connection) signsIn() bool {
	if c == nil {
		return false
	}
	signs := func(name string) bool {
		place := "company." + name
		return !c.proves(place) || slices.ContainsFunc(c.Module.Auths, func(a module.Auth) bool {
			return slices.Contains(a.Places(), place)
		})
	}
	return slices.ContainsFunc(c.Module.Company.Settings, func(s module.Setting) bool {
		given := c.answers[s.Name]
		return s.Kind == module.SettingSecret && given != nil && given != "" && signs(s.Name)
	}) || slices.ContainsFunc(c.Module.Company.Keeps, func(k module.Keep) bool {
		return k.Secret && signs(k.Name)
	}) || c.Base.signsIn()
}

// Level is what the agent with this handle may do there, the module's first level where nobody
// chose one. It is empty where the vendor has the levels and nobody chose, and for nobody's handle.
func (c *Connection) Level(handle string) string { return c.agents()[handle].want.Level }

// Offers reports whether the level of the agent with this handle has the module's tool t, and
// the agent what t needs of its own. Whether the agent has any there is for [Connection.On] to say.
func (c *Connection) Offers(handle string, t *module.Tool) bool {
	return c.Module.AtLeast(c.Level(handle), t.From) && (!c.WorksAsCompany(handle) || !c.Module.NeedsOwn(t))
}
