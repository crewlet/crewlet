package module

import "slices"

// Tool is one thing an agent can do at the app itself: a request the engine sends
// as the agent, or what the module's program makes of several. The engine holds it
// to the agent's rights and records it, as it does for every tool.
type Tool struct {
	Name  string
	About string
	Args  []Arg

	// By is [ByProgram] where the program answers a call. Request then says no
	// more than whether that may change something.
	By      By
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

// The most characters a tool may have as an agent calls it ([ToolName]), and
// that name and its connection's together: a harness lists the tool as
// `mcp__<connection>__<connection>_<tool>`, or as the engine's own beside
// `mcp__crewlet__`, and no model takes 64. The bounds are the harnesses' own
// (package harnessprofile), and a test in internal/config holds them to those.
const (
	maxToolCalled = 49
	maxToolListed = 56
)

// MaxConnectionName is the most characters the name of a connection may have
// whose module has a tool of that name.
func MaxConnectionName(tool string) int {
	return min(maxToolCalled-len(ToolName("", tool)), (maxToolListed-len(ToolName("", tool)))/2)
}

// ToolName is what an agent calls a connection's tool.
func ToolName(connection, tool string) string { return connection + "_" + tool }

// Tool is the definition's tool of that name.
func (d *Definition) Tool(name string) (*Tool, bool) {
	i := slices.IndexFunc(d.Tools, func(t Tool) bool { return t.Name == name })
	if i < 0 {
		return nil, false
	}
	return &d.Tools[i], true
}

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
	known["by"] = func(v at) { t.By = oneOf(v, Bys) }
	a.object(known, "about")
	if t.By == ByProgram {
		a.programTool(t)
	} else {
		a.request(&t.Request, agentHalf)
	}
	return *t
}

// programTool holds a tool the program answers to what the engine still has to
// know of it.
func (a at) programTool(t *Tool) {
	r := t.Request
	switch {
	case r.written():
		a.fail("has a request of its own, and the program that does it makes its own")
	case t.Answer != nil:
		a.fail("picks parts of an answer, and what the agent reads is the program's to say")
	case r.writes == nil:
		a.fail("needs writes: true or false. The engine can't read off a program whether it changes something")
	default:
		t.Request.Writes = *r.writes
	}
	a.asks()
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
