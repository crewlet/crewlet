package module

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/tools/argval"
)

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

	// From is the least level that has it, and empty where every agent does.
	From string

	// Asks is there where an administrator allows a call before it is made: each one,
	// or with [ByProgram] each that the program says is more than ordinary work.
	Asks *Asking
}

// Asking is what an administrator is asked before a call of a tool is made.
type Asking struct {
	// For is why somebody has to be asked: what the tool does is public, costs money,
	// or changes who may do what. With [ByProgram] it is the most a call may come to, and
	// only there is it [growth.ClassSpend]: no request in a file says what it adds to a
	// day, which is what the company limits ([Spend]).
	For growth.Class

	// To is what a call does, as the question has it after "May ops": "refund charge
	// ch_12". Final is that nobody can undo it. With [ByProgram] neither is here: the
	// program says both of each call.
	To    Template
	Final bool
}

// Asks is every reason a tool may ask for.
var Asks = []growth.Class{growth.ClassPublic, growth.ClassSpend, growth.ClassAdmin}

// AskReason is the argument that the engine adds to a tool which asks: why, in the
// agent's words, for the administrator.
const AskReason = "reason"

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

	// ArgFile names one of the agent's shared files, and ArgFiles a list of them, of at least
	// one and no file twice. Only what a program plans sends one ([Tool.TakesFile]).
	ArgFile  ArgKind = "file"
	ArgFiles ArgKind = "files"
)

// MaxFiles is the most files that a call names, in all its arguments together. Somebody
// looks at each before they allow it, and the access log has the digest of each among the 32
// changes that it keeps of a call.
const MaxFiles = 20

// ArgKinds is every kind.
var ArgKinds = []ArgKind{ArgText, ArgNumber, ArgToggle, ArgList, ArgFile, ArgFiles}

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

// TakesFile reports whether an agent names a file, or several, for t to send. ONLY A PLAN
// SENDS ONE: it says which request has the file, and it is what an administrator allows where
// the call is one to ask about.
func (t *Tool) TakesFile() bool {
	return slices.ContainsFunc(t.Args, func(g Arg) bool { return g.Kind == ArgFile || g.Kind == ArgFiles })
}

// Given is what an agent gave t, each argument as its kind has it: a number that was written
// as a text is a number, and one text in place of a list is a list. THE CHECK OF A CALL TAKES
// THOSE (internal/tools.CheckArgs, ADR-0059), so its own readers read them here, and neither a
// request nor a program gets anything but what the definition says. What no reader takes
// stays as it is, for that check to refuse.
func (t *Tool) Given(args map[string]any) map[string]any {
	out := maps.Clone(args)
	for _, g := range t.Args {
		if v := args[g.Name]; v != nil {
			out[g.Name] = g.Kind.read(v)
		}
	}
	return out
}

// read is v as an argument of k. A toggle is true or false, and nothing else is read as
// either.
func (k ArgKind) read(v any) any {
	switch k {
	case ArgText, ArgFile:
		if text, ok := argval.String(v); ok {
			return text
		}
	case ArgNumber:
		text, written := v.(string) // Any other stays as it is, to its last digit.
		if n, whole := argval.Whole(text); written && whole {
			return json.Number(strconv.Itoa(n))
		}
		if n, ok := argval.Number(text); written && ok {
			return n
		}
	case ArgList, ArgFiles:
		if items, ok := argval.StringItems(v); ok {
			out := make([]any, len(items))
			for i, one := range items {
				out[i] = ArgText.read(one)
			}
			return out
		}
	}
	return v
}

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
	maxAsked     = 200
)

func (a at) tool(name string) Tool {
	t, faults := &Tool{Name: name}, len(a.r.problems)
	var args []at
	s := spot{half: agentHalf, args: func(name string) *Arg {
		if i := slices.IndexFunc(t.Args, func(g Arg) bool { return g.Name == name }); i >= 0 {
			return &t.Args[i]
		}
		return nil
	}}
	known := a.requestKeys(&t.Request, s)
	known["about"] = func(v at) { t.About = v.paragraph(maxToolAbout) }
	known["args"] = func(v at) {
		v.named(maxFields, func(name string, v at) { t.Args, args = append(t.Args, v.arg(name)), append(args, v) })
	}
	known["answer"] = func(v at) {
		v.named(maxFields, func(name string, v at) { t.Answer = append(t.Answer, Kept{Name: name, From: v.pathInto()}) })
	}
	known["by"] = func(v at) { t.By = oneOf(v, Bys) }
	known["from"] = func(v at) { t.From = v.phrase(MaxName) }
	known["asks"] = func(v at) { t.Asks = v.asking(spot{args: s.args}) }
	a.object(known, "about")
	if t.Asks != nil {
		a.askingTool(t)
	}
	if t.By == ByProgram {
		a.programTool(t)
	} else {
		a.request(&t.Request, agentHalf)
	}
	if t.TakesFile() && (t.Asks == nil || t.By != ByProgram) {
		a.fail("takes a file, which only the plan of a program can send: it needs by: program and asks")
	}
	if t.By != ByProgram && len(a.r.problems) == faults { // else the use of one may be what was refused
		places := t.Request.Places()
		if t.Asks != nil {
			places = append(places, t.Asks.To.Places()...)
		}
		for i, g := range t.Args {
			if !slices.Contains(places, "args."+g.Name) {
				args[i].fail("is asked for, and the request does not use it")
			}
		}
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
	case t.Asks != nil:
		t.Request.Writes = true
	case r.writes == nil:
		a.fail("needs writes: true or false. The engine can't read off a program whether it changes something")
	default:
		t.Request.Writes = *r.writes
	}
	a.asks()
}

// asking reads what an administrator is asked.
func (a at) asking(s spot) *Asking {
	q := &Asking{}
	a.object(keys{
		"for": func(v at) { q.For = oneOf(v, Asks) },
		"to": func(v at) {
			q.To = v.template(maxAsked, s)
			if text := v.node.Value; strings.HasSuffix(text, ".") || strings.HasSuffix(text, "?") {
				v.fail("ends in %q, and it is the middle of a question", text[len(text)-1:])
			}
		},
		"final": func(v at) { q.Final = v.flag() },
	}, "for")
	return q
}

// askingTool holds a tool that asks to what the engine does with it.
func (a at) askingTool(t *Tool) {
	r, said := t.Request, !t.Asks.To.IsZero()
	switch {
	case r.writes != nil:
		a.fail("says writes beside asks, and what asks changes something")
	case t.Asks.For == growth.ClassSpend && t.By != ByProgram:
		a.fail("asks for spend, and only a program can say what a call adds to a day, which the company limits: write by: program. " +
			"What costs money and is no daily budget, such as a refund, asks for admin")
	case t.By == ByProgram && (said || t.Asks.Final):
		a.fail("says to or final in asks, and its program says both of each call")
	case t.By != ByProgram && !said:
		a.fail("needs \"to\" in asks: what a call does, as an administrator is asked about it")
	case r.Method == "GET" || r.Method == "HEAD":
		a.fail("asks before a %s, which changes nothing", r.Method)
	}
	if slices.ContainsFunc(t.Args, func(g Arg) bool { return g.Name == AskReason }) {
		a.fail("has an argument called %s, which the engine adds to a tool that asks: the administrator reads it", AskReason)
	}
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
