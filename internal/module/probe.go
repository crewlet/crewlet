package module

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/atlas"
)

// Probe is one thing a plan's step or an agent's watch may look at through a
// connection, as the company: an entry of `checks`. It only reads, and it asks
// about nothing but what the company named itself.
type Probe struct {
	Name string

	// About is what it reads, and Needs what the company's credential must be
	// allowed for it, in the vendor's words.
	About string
	Needs string

	// Args are what the plan or the watch says.
	Args []ProbeArg

	// Request asks the vendor, and By is the program where that does instead.
	Request Request
	By      By

	// Fields are what it reads of the answer. The first is what a condition is
	// about unless it names another. A program answers each by its name, so
	// there they have no From.
	Fields []Kept

	// Said is the reading as a sentence, its places the arguments and the
	// fields.
	Said Template

	// Pending is an answer about something that is not settled yet. A program
	// says so itself.
	Pending Condition

	// Holds is a request the vendor says yes to where the credential may make
	// this one, and HoldsBy the program where that says so instead. Without
	// either the company's own check does.
	Holds   *Request
	HoldsBy By
}

// ProbeArg is one thing a plan or a watch says: one of what the company has at
// the vendor, or a text of a shape.
type ProbeArg struct {
	Name string

	// Setting is the company's setting that holds the values it may be, and
	// Atlas the kind of entry the connection's own on the atlas are named by.
	// With both it is one of either. Without both it is held to Shape.
	Setting string
	Atlas   atlas.Kind
	Shape   *Shape

	Optional bool
}

// Bound reports whether g is one of what the company has.
func (g ProbeArg) Bound() bool { return g.Setting != "" || g.Atlas != "" }

const (
	maxProbes = 32
	maxSaid   = 200
)

// probing is one check, held until the settings are known.
type probing struct {
	at    at
	probe Probe
	args  []at
}

func (a at) probe(name string) Probe {
	p := Probe{Name: name}
	held := probing{at: a}
	s := spot{half: companyHalf, args: func(name string) *Arg {
		if i := slices.IndexFunc(p.Args, func(g ProbeArg) bool { return g.Name == name }); i >= 0 {
			return &Arg{Name: name, Kind: ArgText, Optional: p.Args[i].Optional}
		}
		return nil
	}}
	var said, holds, fields, pending *at
	known := a.requestKeys(&p.Request, s)
	known["about"] = func(v at) { p.About = v.phrase(maxArgAbout) }
	known["needs"] = func(v at) { p.Needs = v.phrase(maxArgAbout) }
	known["args"] = func(v at) {
		v.named(maxFields, func(name string, v at) { p.Args, held.args = append(p.Args, v.probeArg(name)), append(held.args, v) })
	}
	known["by"] = func(v at) { p.By = oneOf(v, Bys) }
	known["fields"] = func(v at) { fields = &v }
	known["said"] = func(v at) { said = &v }
	known["pending"] = func(v at) { pending, p.Pending = &v, v.condition() }
	known["holds"] = func(v at) { holds = &v }
	a.object(known, "about", "needs", "args", "fields")
	if p.By == ByProgram {
		if p.Request.written() || pending != nil {
			a.fail("is the program's, which makes its own requests and says what is pending: leave out the request and pending")
		}
		a.asks()
	} else {
		a.request(&p.Request, companyHalf)
		if p.Request.Writes {
			a.fail("is made again and again, so it must only read: write writes: false if it does")
		}
	}
	if fields != nil {
		p.Fields = fields.probeFields(p.By)
	}
	if said != nil {
		// AN ARGUMENT THAT MAY BE LEFT OUT HAS NO PLACE in it: the sentence
		// would be there for one watch and gone for the next.
		var own []string
		for _, g := range p.Args {
			if !g.Optional {
				own = append(own, "args."+g.Name)
			}
		}
		for _, f := range p.Fields {
			own = append(own, f.Name)
		}
		p.Said = said.template(maxSaid, spot{own: own})
	}
	if holds != nil {
		p.Holds, p.HoldsBy = holds.probeHolds()
	}
	held.probe = p
	a.r.probes = append(a.r.probes, held)
	return p
}

// probeFields are what is read of an answer: each a path into the vendor's, and a
// name alone where the program answers.
func (a at) probeFields(by By) []Kept {
	var out []Kept
	if by != ByProgram {
		a.named(maxFields, func(name string, v at) { out = append(out, Kept{Name: name, From: v.pathInto()}) })
		return out
	}
	a.list(maxFields, func(v at) {
		switch name := v.phrase(MaxName); {
		case name == "":
		case !IsName(name):
			v.fail("must be a name in small letters, digits and single underscores")
		case slices.ContainsFunc(out, func(k Kept) bool { return k.Name == name }):
			v.fail("is here twice")
		default:
			out = append(out, Kept{Name: name})
		}
	})
	return out
}

// probeHolds is what says whether the credential may make a check.
func (a at) probeHolds() (*Request, By) {
	r, by := &Request{}, By("")
	known := a.requestKeys(r, spot{half: companyHalf})
	known["by"] = func(v at) { by = oneOf(v, Bys) }
	a.object(known)
	if by == ByProgram {
		if r.written() {
			a.fail("is the program's, which makes its own requests: leave out all but by")
		}
		a.asks()
		return nil, by
	}
	a.request(r, companyHalf)
	if r.Writes {
		a.fail("only asks whether the check can be made: write writes: false if it does")
	}
	return r, ""
}

func (a at) probeArg(name string) ProbeArg {
	g := ProbeArg{Name: name}
	a.object(keys{
		"from":     func(v at) { v.from(&g) },
		"shape":    func(v at) { g.Shape = v.shape() },
		"optional": func(v at) { g.Optional = v.flag() },
	})
	if keys := a.pairs(); slices.ContainsFunc(keys, func(p pair) bool { return p.key == "from" }) ==
		slices.ContainsFunc(keys, func(p pair) bool { return p.key == "shape" }) {
		a.fail("needs one of from, where the company named what it may be, and shape")
	}
	return g
}

// from reads where what g may be is written: the company's setting, the atlas, or
// either.
func (a at) from(g *ProbeArg) {
	a.object(keys{
		"setting": func(v at) { g.Setting = v.phrase(MaxName) },
		"atlas":   func(v at) { g.Atlas = oneOf(v, atlas.Kinds) },
	})
	if len(a.pairs()) == 0 {
		a.fail("needs setting, atlas or both: where what it may be is written")
	}
}

// list is what an argument is one of.
type list struct {
	setting string
	atlas   atlas.Kind
}

// settleFrom holds g, an argument of what, to a list the company has. lists are
// what the arguments before it are one of.
func (r *reader) settleFrom(d *Definition, g ProbeArg, at at, what string, lists map[string]list, values map[half]map[string]*held) {
	// ONE NAME, ONE LIST: the values of an argument are held by its name for all
	// the checks of a connection, and for all its pages.
	of := list{g.Setting, g.Atlas}
	if was, taken := lists[g.Name]; taken && was != of {
		at.fail("is one of %s here, and one of %s in another %s: give the two different names",
			strings.TrimSpace(of.setting+" "+string(of.atlas)), strings.TrimSpace(was.setting+" "+string(was.atlas)), what)
	}
	lists[g.Name] = of
	if g.Atlas != "" && !d.Atlas.claims(g.Atlas) {
		at.fail("is one of the %s entries on the atlas, and no part of atlas.parts holds any", g.Atlas)
	}
	if g.Setting == "" {
		return
	}
	v := values[companyHalf][g.Setting]
	if v == nil || v.setting == nil {
		at.fail("is one of %q, which is none of the company's settings", g.Setting)
		return
	}
	v.used = true
	if !slices.Contains([]SettingKind{SettingText, SettingList}, v.setting.Kind) {
		at.fail("is one of %q, a %s, and only a text and a list name what a %s may be about", g.Setting, v.setting.Kind, what)
	}
}

// settleProbes holds each check to what is the company's own.
func (r *reader) settleProbes(d *Definition, values map[half]map[string]*held) {
	lists := map[string]list{}
	for _, c := range r.probes {
		places := c.probe.Request.Places()
		own := false
		for i, g := range c.probe.Args {
			if c.probe.By != ByProgram && !slices.Contains(places, "args."+g.Name) {
				c.args[i].fail("is asked for, and the request does not use it")
			}
			if !g.Bound() {
				continue
			}
			own = own || !g.Optional
			r.settleFrom(d, g, c.args[i], "check", lists, values)
		}
		if !own {
			c.at.fail("asks about nothing the company named: one argument that is not optional needs from")
		}
		switch {
		// WHETHER THE AGENTS' ACCOUNTS MAY MAKE IT is nothing a request of the company's says.
		case d.Program != nil && d.Program.AsAgents && (c.probe.By == ByProgram) != (c.probe.HoldsBy == ByProgram):
			c.at.fail("is made by the program or has its holds by it, and the other is a request of the company's: " +
				"the program looks as the agents (program.looks_as)")
		case c.probe.Holds == nil && c.probe.HoldsBy == "" && d.Company.Check == nil:
			c.at.fail("needs holds, a request that says whether the credential may make it: there is no company.check that would")
		}
	}
}

// Say is the reading as the definition's sentence, and empty where a value it
// names is not there.
func (p *Probe) Say(args, fields map[string]string) string {
	s, err := p.Said.Fill(func(place string) (string, error) {
		name, of := place, fields
		if arg, ok := strings.CutPrefix(place, "args."); ok {
			name, of = arg, args
		}
		v, ok := of[name]
		if !ok {
			return "", &Missing{Place: place}
		}
		return v, nil
	})
	if err != nil {
		return ""
	}
	return s
}
