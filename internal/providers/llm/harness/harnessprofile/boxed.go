package harnessprofile

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/words"
)

// Boxed is how one harness runs with ITS OWN TOOLS in a box that is closed to
// everything but its model's service and the engine's tools ([Profile.BoxedRun]).
//
// ONLY TOOLS THAT RUN IN THE BOX, each named. The box bounds what runs in it, not
// what a vendor does on its own side at the model's word: a vendor's web search
// answers from a box without a network (measured), and Crewlet reads the web through
// the engine alone (ADR-0163). So a tool that a later release adds is not offered
// until somebody has looked at it.
//
// The argv was measured as a unit, so it takes the place of the mcp block's whole,
// and is judged as [ToolsOff] is: each run of Args once, and no flag of Refuses.
type Boxed struct {
	// CompleteArgs replaces mcp.complete_args, or complete_args where a run with tools
	// uses that one, and takes the same placeholders.
	CompleteArgs []string `yaml:"complete_args"`
	// MCPArgs, where set, replaces mcp.args: for a harness that names its own tools
	// beside the server's in one flag.
	MCPArgs []string `yaml:"mcp_args,omitempty"`

	Args    [][]string `yaml:"args"`
	Refuses []string   `yaml:"refuses,omitempty"`

	// Env is set over the profile's env.
	Env map[string]string `yaml:"env,omitempty"`

	// Answers are added to requests.events: where the record shows what the harness's
	// own tools answered ([RequestEvent.Answer]), without which nobody could say what
	// such a run did.
	Answers []RequestEvent `yaml:"answers"`

	// Note says how the run was measured, and on which release.
	Note string `yaml:"note"`
}

// clone deep-copies b; nil stays nil.
func (b *Boxed) clone() *Boxed {
	if b == nil {
		return nil
	}
	out := *b
	out.CompleteArgs, out.MCPArgs = slices.Clone(b.CompleteArgs), slices.Clone(b.MCPArgs)
	out.Refuses, out.Env = slices.Clone(b.Refuses), maps.Clone(b.Env)
	out.Args = slices.Clone(b.Args)
	for i, run := range out.Args {
		out.Args[i] = slices.Clone(run)
	}
	out.Answers = slices.Clone(b.Answers)
	for i, e := range out.Answers {
		out.Answers[i] = e.clone()
	}
	return &out
}

// BoxedProblem says why a run of the harness with its own tools cannot be made in a
// closed box, or "" where it can.
func (p *Profile) BoxedProblem() string {
	b := p.Boxed
	if b == nil {
		return "has no measured run with its own tools in a closed box"
	}
	if p.MCP == nil || p.Requests == nil {
		return "has no mcp block or no requests: a run in a box is given the engine's tools, and its record says " +
			"what its own did"
	}
	if past := p.pastTheBox(); len(past) > 0 {
		return "needs more of the engine's machine than a closed box has of it: " + words.And(past)
	}
	if problem := cmp.Or(b.argvProblem(nil), p.mcpAllowProblem()); problem != "" {
		return "is not shown to keep to the tools of the box: " + problem
	}
	if in := p.ImageInput; in != nil {
		if problem := b.argvProblem(in.Args); problem != "" {
			return "is not shown to keep to the tools of the box, with images: " + problem
		}
	}
	boxed := p.withBoxed()
	if broken := boxed.problems(); len(broken) > 0 {
		return "would not be whole in a closed box: " + strings.Join(broken, "; ")
	}
	return ""
}

// argvProblem says why the argv of a run in a box, with more after it, may bring a tool
// that is not one of the box's, or "" where it cannot.
func (b *Boxed) argvProblem(more []string) string {
	held := &ToolsOff{Args: b.Args, Refuses: b.Refuses}
	return held.problemIn(slices.Concat(b.CompleteArgs, b.MCPArgs, more))
}

// pastTheBox names what p has of a run that only the engine's machine can give it: a
// command beside the run, or a file that a box's run does not bring back.
func (p *Profile) pastTheBox() []string {
	var out []string
	for _, needs := range []struct {
		field string
		set   bool
	}{
		{"mcp.serve", p.MCP.Serves()},
		{"home_daemon", p.HomeDaemon != nil},
		{"credential_store", p.CredentialStore != nil},
		{"usage_args", len(p.UsageArgs) > 0},
		{"usage_file_args", len(p.UsageFileArgs) > 0},
		{"limit_log", p.LimitLog != nil},
	} {
		if needs.set {
			out = append(out, needs.field)
		}
	}
	return out
}

// BoxedRun is the profile as a run in a closed box uses it, or false where
// [Profile.BoxedProblem] says why there is none. Its web tools are off, and its own
// others on, so nothing but such a run may be made of it.
func (p Profile) BoxedRun() (Profile, bool) {
	if p.BoxedProblem() != "" {
		return Profile{}, false
	}
	return p.withBoxed(), true
}

// withBoxed is p with its boxed block applied.
func (p Profile) withBoxed() Profile {
	out := p.withWebDenied()
	b := p.Boxed.clone()
	// NEITHER THE PROOF NOR THE CLAIM of a run without tools of its own is this run's.
	out.ToolsOff, out.LocalTools, out.Boxed = nil, "", nil
	if out.MCP != nil {
		out.MCP.CompleteArgs = b.CompleteArgs
		if b.MCPArgs != nil {
			out.MCP.Args = b.MCPArgs
		}
	}
	if out.Env == nil {
		out.Env = map[string]string{}
	}
	maps.Copy(out.Env, b.Env)
	if out.Requests != nil {
		out.Requests.Events = append(out.Requests.Events, b.Answers...)
	}
	return out
}

// validateBoxed holds a boxed block to what it says of itself. Whether the profile around
// it can run in a box is [Profile.BoxedProblem]'s question, asked only by the caller that
// requires it: an entry whose profile was changed still runs everywhere else.
func (p *Profile) validateBoxed(add func(string, ...any)) {
	b := p.Boxed
	if b == nil {
		return
	}
	empty := func(run []string) bool { return len(run) == 0 }
	if len(b.CompleteArgs) == 0 || len(b.Args) == 0 || slices.ContainsFunc(b.Args, empty) || strings.TrimSpace(b.Note) == "" {
		add("boxed needs complete_args, the args runs that they must carry, and a note of how the run was measured")
		return
	}
	if problem := b.argvProblem(nil); problem != "" {
		add("boxed does not keep to its own args and refuses: %s", problem)
	}
	if !slices.ContainsFunc(b.Answers, RequestEvent.ReadsAnswers) {
		add("boxed.answers reads what no tool answered: say where the record shows it (requests.events' answer)")
	}
}
