package ask

import (
	"context"
	"encoding/json"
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

	files map[string]*File
}

// Caller is the agent that calls, and what the company gives it. THE VENDOR MAY HOLD IT TO
// LESS OF THAT: a credential that reaches a whole account is narrowed by the program alone.
type Caller struct {
	Agent
	Access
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
	may := allowed{agents: []string{agent}, writes: t.Request.Writes, within: toolWithin}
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
	for name, v := range args {
		if f := files[name]; f != nil {
			given[name] = f.File
		} else if t.Asks == nil || name != module.AskReason {
			given[name] = v
		}
	}
	return &ToolQuestion{Question: asked, Tool: t.Name, Args: given, Agent: who, files: files}, nil
}

func (a *Asker) caller(ctx context.Context, agent string) (Caller, error) {
	who, err := a.agent(ctx, agent)
	if err != nil || a.Access == nil {
		return Caller{Agent: who}, err
	}
	may, err := a.Access(agent)
	return Caller{Agent: who, Access: may}, err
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
