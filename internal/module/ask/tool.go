package ask

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/module"
)

// toolWithin bounds a tool's call. An agent waits for it, and a program has room in
// it for two tries at a slow vendor ([call.Timeout]).
const toolWithin = time.Minute

// ToolQuestion is an agent's call of one of the definition's tools: made, or planned
// where the tool asks.
type ToolQuestion struct {
	Question
	Tool string `json:"tool"`

	// Args are held to the definition's list already. The reason for a call that asks
	// is not among them: it is for whoever allows it. Of a file there is what it is
	// ([call.File]), and nothing of where it is kept.
	Args  map[string]any `json:"args"`
	Agent Caller         `json:"agent"`

	files []PlanFile
}

// Caller is the agent that calls, and what the company gives it. THE VENDOR MAY HOLD IT TO
// LESS OF THAT: a credential that reaches a whole account is narrowed by the program alone.
type Caller struct {
	Agent

	// As is who it works as there, and empty where the definition leaves no choice of that
	// ([module.Definition.CompanyOr]). THE ENGINE NEVER TAKES ONE FOR THE OTHER: a call of an
	// agent whose own account is not there is refused before the program is asked.
	As As `json:"as,omitempty"`

	Access
}

// As is who an agent works as at the vendor.
type As string

const (
	// AsOwn is an account of its own.
	AsOwn As = "own"

	// AsCompany is the company, which has no account of the agent's to sign with.
	AsCompany As = "company"
)

// Valid reports whether a is one this build knows.
func (a As) Valid() bool { return a == AsOwn || a == AsCompany }

// signs are the agents whose own credentials a request made for c may be signed with.
func (c Caller) signs() []string {
	if c.As == AsCompany {
		return nil
	}
	return []string{c.Handle}
}

// ToolAnswer is what came of the call: one of the two.
type ToolAnswer struct {
	// Output is what the agent reads: a text, or any other JSON as it is.
	Output json.RawMessage `json:"output,omitempty" untrusted:"name"`

	// Refused is why it was not done.
	Refused *Refused `json:"refused,omitempty"`
}

// Tool has the program answer agent's call of t.
func (a *Asker) Tool(ctx context.Context, agent string, t *module.Tool, args map[string]any) (*ToolAnswer, error) {
	asked, err := a.called(ctx, DoTool, toolWithin, agent, t, args)
	if err != nil {
		return nil, err
	}
	may := allowed{agents: asked.Agent.signs(), writes: t.Request.Writes, within: toolWithin}
	answer := &ToolAnswer{}
	if err := a.ask(ctx, DoTool, may, asked, answer); err != nil {
		return nil, err
	}
	return answer, nil
}

// called is the question do about agent's call of t.
func (a *Asker) called(
	ctx context.Context, do Do, within time.Duration, agent string, t *module.Tool, args map[string]any,
) (*ToolQuestion, error) {
	asked, err := a.question(ctx, do, within)
	if err != nil {
		return nil, err
	}
	who, err := a.caller(ctx, agent)
	if err != nil {
		return nil, err
	}
	files, err := a.filesOf(ctx, agent, t, args)
	if err != nil {
		return nil, err
	}
	given := map[string]any{}
	maps.Copy(given, args)
	maps.Copy(given, heard(files))
	if t.Asks != nil {
		delete(given, module.AskReason)
	}
	return &ToolQuestion{Question: asked, Tool: t.Name, Args: given, Agent: who, files: files}, nil
}

func (a *Asker) caller(ctx context.Context, agent string) (Caller, error) {
	var as As
	var may Access
	if a.Access != nil {
		var err error
		if as, may, err = a.Access(agent); err != nil {
			return Caller{}, err
		}
	}
	who, err := a.agent(ctx, agent)
	if as == AsCompany && a.Definition.Agent != nil {
		// WHAT IS KEPT OF AN ACCOUNT THAT IS TURNED OFF is nothing it could sign with.
		for _, k := range a.Definition.Agent.Keeps {
			maps.DeleteFunc(who.Settings, func(name string, _ any) bool {
				return name == k.Name || strings.HasPrefix(name, k.Name+".")
			})
		}
	}
	return Caller{Agent: who, As: as, Access: may}, err
}

func (t *ToolAnswer) judge(*module.Definition) error {
	switch {
	case t.Refused != nil:
		t.Output = nil
		return t.Refused.judge()
	case string(t.Output) == "null":
		t.Output = nil
	}
	return nil
}

// Text is the output as an agent reads it, empty where the program gave none.
func (t *ToolAnswer) Text() string {
	var text string
	if json.Unmarshal(t.Output, &text) == nil {
		return text
	}
	return string(t.Output)
}
