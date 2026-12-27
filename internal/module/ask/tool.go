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

// ToolQuestion is an agent's call of one of the definition's tools.
type ToolQuestion struct {
	Question
	Tool string `json:"tool"`

	// Args are held to the definition's list already.
	Args  map[string]any `json:"args"`
	Agent Agent          `json:"agent"`
}

// ToolAnswer is what came of the call: one of the two.
type ToolAnswer struct {
	// Output is what the agent reads: a text, or any other JSON as it is.
	Output json.RawMessage `json:"output,omitempty" untrusted:"fence"`

	// Refused is why it was not done.
	Refused *Refused `json:"refused,omitempty"`
}

// Tool has the program answer agent's call of t.
func (a *Asker) Tool(ctx context.Context, agent string, t *module.Tool, args map[string]any) (*ToolAnswer, error) {
	asked, err := a.question(ctx, DoTool, toolWithin)
	if err != nil {
		return nil, err
	}
	who, err := a.agent(ctx, agent)
	if err != nil {
		return nil, err
	}
	if args == nil {
		args = map[string]any{}
	}
	may := allowed{agents: []string{agent}, writes: t.Request.Writes, within: toolWithin}
	answer := &ToolAnswer{}
	if err := a.ask(ctx, DoTool, may, ToolQuestion{Question: asked, Tool: t.Name, Args: args, Agent: who}, answer); err != nil {
		return nil, err
	}
	return answer, nil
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
