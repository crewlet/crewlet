package module

import "slices"

// Tool is one request an agent can make itself. The engine sends it as the
// agent, holds it to the agent's rights and records it, as it does for every
// tool.
type Tool struct {
	Name    string
	About   string
	Args    []Arg
	Request Request

	// Answer is what the agent reads of the answer. Empty is all of it.
	Answer []Kept
}

// Arg is one thing the agent says.
type Arg struct {
	Name     string
	About    string
	Kind     ArgKind
	Options  []string
	Optional bool
}

// ArgKind is what sort of value an argument is.
type ArgKind string

// What an argument can be.
const (
	ArgText   ArgKind = "text"
	ArgNumber ArgKind = "number"
	ArgToggle ArgKind = "toggle"
	ArgList   ArgKind = "list"
)

// ArgKinds is every kind.
var ArgKinds = []ArgKind{ArgText, ArgNumber, ArgToggle, ArgList}

// Valid reports whether k is a kind this build knows.
func (k ArgKind) Valid() bool { return slices.Contains(ArgKinds, k) }

const (
	maxTools     = 64
	maxToolAbout = 800
	maxArgAbout  = 300
)

func (a at) tool(name string) Tool {
	t := &Tool{Name: name}
	s := spot{half: agentHalf, args: func(name string) *Arg {
		if i := slices.IndexFunc(t.Args, func(g Arg) bool { return g.Name == name }); i >= 0 {
			return &t.Args[i]
		}
		return nil
	}}
	known := a.requestKeys(&t.Request, s)
	known["about"] = func(v at) { t.About = v.paragraph(maxToolAbout) }
	known["args"] = func(v at) {
		v.named(maxFields, func(name string, v at) { t.Args = append(t.Args, v.arg(name)) })
	}
	known["answer"] = func(v at) {
		v.named(maxFields, func(name string, v at) { t.Answer = append(t.Answer, Kept{Name: name, From: v.pathInto()}) })
	}
	a.object(known, "about")
	a.request(&t.Request, agentHalf)
	return *t
}

func (a at) arg(name string) Arg {
	g := Arg{Name: name, Kind: ArgText}
	a.object(keys{
		"about":    func(v at) { g.About = v.phrase(maxArgAbout) },
		"kind":     func(v at) { g.Kind = oneOf(v, ArgKinds) },
		"options":  func(v at) { v.list(maxOptions, func(v at) { g.Options = append(g.Options, v.phrase(maxLabel)) }) },
		"optional": func(v at) { g.Optional = v.flag() },
	}, "about")
	if g.Options != nil && g.Kind != ArgText {
		a.fail("has options, which only a text has")
	}
	return g
}
