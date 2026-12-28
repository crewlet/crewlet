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
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// ErrNone reports a name that is neither a connection's nor an installed
// module's.
var ErrNone = errors.New("connection: the company has none of that name")

// Lookup reads a secret or a variable by its name, and answers false for one
// that is not set.
type Lookup func(name string) (string, bool)

// Connection is one connection to a module: what the module is, and what the
// company and its agents answered to its form.
type Connection struct {
	Name string

	// Module is what it is to, and Installed that module's name under
	// `modules`: a second connection to a module has a name of its own.
	// Package is how the settings pin the version of it.
	Module    *module.Definition
	Installed string
	Package   config.Module

	// Made says the company's document holds the connection. Without it, this
	// is what connects an installed module nobody connected yet.
	Made bool

	answers map[string]any

	// agents is worked out where it is first asked for: a connection is read
	// per agent in places that want nothing of the others.
	agents func() map[string]part
}

// part is one agent's.
type part struct {
	name    string
	on      bool
	answers map[string]any
	want    seataccess.Desired
}

// Of is the company's connection of that name, or the one its installed module
// of that name would get. It fails with [ErrNone] where there is neither, and
// with [config.ErrModuleUnavailable] where this node has not read the module.
func Of(c *config.Company, name string) (*Connection, error) {
	if c == nil {
		return nil, ErrNone
	}
	held, made := c.Integrations.Connections[name]
	installed := cmp.Or(held.Module, name)
	if _, ok := c.Modules[installed]; !ok {
		return nil, fmt.Errorf("%w: %q", ErrNone, name)
	}
	return build(c, name, installed, held.Settings, made)
}

// New is what connects the module installed as installed under a name of the
// caller's choice, which a second account at the same app needs. It fails with
// what is wrong with the name ([config.Company.CanConnect]), and as [Of] does.
func New(c *config.Company, name, installed string) (*Connection, error) {
	if err := c.CanConnect(name, installed); err != nil {
		return nil, err
	}
	return build(c, name, installed, nil, false)
}

func build(c *config.Company, name, installed string, answers map[string]any, made bool) (*Connection, error) {
	d, read := c.Module(installed)
	if !read {
		return nil, config.ModuleUnavailable(installed, errors.New("this node has not read its package"))
	}
	return &Connection{
		Name: name, Module: d, Installed: installed, Package: c.Modules[installed], Made: made, answers: answers,
		agents: sync.OnceValue(func() map[string]part {
			out := map[string]part{}
			for role := range c.EachRole() {
				if role.Kind != org.KindHuman {
					own := role.Integrations.Connections[name]
					want, _ := seataccess.DesiredOf(c, role, seataccess.Lane(name))
					out[role.IdentityKey()] = part{
						name: role.Name, on: config.SeatAccessOn(own.Enabled), answers: own.Settings, want: want,
					}
				}
			}
			return out
		}),
	}, nil
}

// Names is every connection of the company's, and every installed module that
// would get one of its own name.
func Names(c *config.Company) []string {
	names := slices.Collect(maps.Keys(c.Modules))
	for name, made := range c.Integrations.Connections {
		if _, installed := c.Modules[cmp.Or(made.Module, name)]; installed {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// SecretName is the name one of the connection's values is sealed under: agent's,
// or the company's where none is named.
func (c *Connection) SecretName(value, agent string) string {
	return c.space().SecretName(value, agent)
}

func (c *Connection) space() module.Space { return module.SpaceOf(c.Name, c.Installed) }

// Stored gives a place of the definition as it was stored: agent's own, or the
// company's. A value that names a variable nobody set is no value, so that no
// request is sent with a hole in it.
func (c *Connection) Stored(read Lookup) func(ctx context.Context, agent, place string) (any, bool, error) {
	return func(_ context.Context, agent, place string) (any, bool, error) {
		v, ok := c.stored(read, agent, place)
		return v, ok, nil
	}
}

// stored is what [Connection.Stored] gives. An agent that left the company still has
// what a program made for it, until that program has taken it away, and what the module
// has to end. A credential the vendor issues is stored nowhere: whoever reads it here has
// it from its issuer, all of it under the one name.
func (c *Connection) stored(read Lookup, agent, place string) (any, bool) {
	half, name, _ := strings.Cut(place, ".")
	answers := c.answers
	if half == "agent" {
		own, ok := c.agents()[agent]
		switch {
		case !ok && !c.Module.Makes() && !c.Module.Revokes():
			return nil, false
		case name == "handle":
			return agent, true
		case name == "name" && !ok:
			return nil, false
		case name == "name":
			return own.name, true
		}
		answers = own.answers
	} else {
		agent = ""
	}
	if c.Module.IsGiven(place) {
		want := c.agents()[agent].want
		return c.Module.Given(place, want.Permissions, want.Scope)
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
// one set of answers from the company. What its agents are given may differ.
func (c *Connection) Same(o *Connection) bool {
	return c.Name == o.Name && c.Installed == o.Installed && c.Package == o.Package && reflect.DeepEqual(c.answers, o.answers)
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

// Level is what the agent with this handle may do there, empty for the module's first
// level.
func (c *Connection) Level(handle string) string { return c.agents()[handle].want.Level }

// Offers reports whether the level of the agent with this handle has the module's tool t.
// Whether the agent has any there is for [Connection.On] to say.
func (c *Connection) Offers(handle string, t *module.Tool) bool {
	return c.Module.AtLeast(c.Level(handle), t.From)
}
