package module

import (
	"slices"
	"strings"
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
	Args    []ProbeArg
	Request Request

	// Fields are what it reads of the answer. The first is what a condition is
	// about unless it names another.
	Fields []Kept

	// Said is the reading as a sentence, its places the arguments and the
	// fields.
	Said Template

	// Pending is an answer about something that is not settled yet.
	Pending Condition

	// Holds is a request the vendor says yes to where the credential may make
	// this one. Without it the company's own check says so.
	Holds *Request
}

// ProbeArg is one thing a plan or a watch says: one of the values the company
// gave a setting, or a text of a shape.
type ProbeArg struct {
	Name string

	// Setting is the company's setting that holds the values it may be, empty
	// for one that is held to Shape instead.
	Setting string
	Shape   *Shape

	Optional bool
}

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
	var said, holds *at
	known := a.requestKeys(&p.Request, s)
	known["about"] = func(v at) { p.About = v.phrase(maxArgAbout) }
	known["needs"] = func(v at) { p.Needs = v.phrase(maxArgAbout) }
	known["args"] = func(v at) {
		v.named(maxFields, func(name string, v at) { p.Args, held.args = append(p.Args, v.probeArg(name)), append(held.args, v) })
	}
	known["fields"] = func(v at) {
		v.named(maxFields, func(name string, v at) { p.Fields = append(p.Fields, Kept{Name: name, From: v.pathInto()}) })
	}
	known["said"] = func(v at) { said = &v }
	known["pending"] = func(v at) { p.Pending = v.condition() }
	known["holds"] = func(v at) { holds = &v }
	a.object(known, "about", "needs", "args", "fields")
	a.request(&p.Request, companyHalf)
	if p.Request.Writes {
		a.fail("is made again and again, so it must only read: write writes: false if it does")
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
		p.Holds = &Request{}
		holds.object(holds.requestKeys(p.Holds, spot{half: companyHalf}))
		holds.request(p.Holds, companyHalf)
		if p.Holds.Writes {
			holds.fail("only asks whether the check can be made: write writes: false if it does")
		}
	}
	held.probe = p
	a.r.probes = append(a.r.probes, held)
	return p
}

func (a at) probeArg(name string) ProbeArg {
	g := ProbeArg{Name: name}
	a.object(keys{
		"from": func(v at) {
			v.object(keys{"setting": func(v at) { g.Setting = v.phrase(maxName) }}, "setting")
		},
		"shape":    func(v at) { g.Shape = v.shape() },
		"optional": func(v at) { g.Optional = v.flag() },
	})
	if keys := a.pairs(); slices.ContainsFunc(keys, func(p pair) bool { return p.key == "from" }) ==
		slices.ContainsFunc(keys, func(p pair) bool { return p.key == "shape" }) {
		a.fail("needs one of from, where the company named what it may be, and shape")
	}
	return g
}

// settleProbes holds each check to what is the company's own.
func (r *reader) settleProbes(d *Definition, values map[half]map[string]*held) {
	bound := map[string]string{} // an argument, and the setting it is one of
	for _, c := range r.probes {
		places := c.probe.Request.Places()
		own := false
		for i, g := range c.probe.Args {
			if !slices.Contains(places, "args."+g.Name) {
				c.args[i].fail("is asked for, and the request does not use it")
			}
			if g.Setting == "" {
				continue
			}
			own = own || !g.Optional
			// ONE NAME, ONE LIST: the values of an argument are held by its
			// name for all the checks of a connection.
			if was, taken := bound[g.Name]; taken && was != g.Setting {
				c.args[i].fail("is one of %s here, and one of %s in another check: give the two different names", g.Setting, was)
			}
			bound[g.Name] = g.Setting
			v := values[companyHalf][g.Setting]
			if v == nil || v.setting == nil {
				c.args[i].fail("is one of %q, which is none of the company's settings", g.Setting)
				continue
			}
			v.used = true
			if !slices.Contains([]SettingKind{SettingText, SettingList}, v.setting.Kind) {
				c.args[i].fail("is one of %q, a %s, and only a text and a list name what a check may ask about", g.Setting, v.setting.Kind)
			}
		}
		if !own {
			c.at.fail("asks about nothing the company named: one argument that is not optional needs from")
		}
		if c.probe.Holds == nil && d.Company.Check == nil {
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
