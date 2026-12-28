package standintest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
)

// THE STAND-IN ASKED WHERE IT COMPACTS, as a launch that continues a session
// asks the box's Claude Code before it starts the run
// (internal/sandbox/executor's claudepoint.go): a start whose stdin is control
// requests and no prompt, so it runs no mode and records no invocation.

// compactsAt is the point the stand-in states: Claude Code's own under a
// 1,000,000-token window, far past any session a case writes, so a session
// whose count reads is sent whole.
const compactsAt = 967_000

// controlAnswers is what the stand-in answers each control request the launch
// makes, by its subtype.
var controlAnswers = map[string]map[string]any{
	"get_context_usage":   {"autoCompactThreshold": compactsAt, "isAutoCompactEnabled": true},
	"get_settings":        {"effective": map[string]any{"env": map[string]any{}}},
	"set_permission_mode": {"mode": "auto"},
}

// controlAsked reports whether args start the harness for control requests: a
// run reads its brief as text and never names its input's format.
func controlAsked(args []string) bool { return slices.Contains(args, "--input-format") }

// answerControl answers each control request on asked, a JSON object a line, on
// out by its id, as Claude Code does.
func answerControl(asked io.Reader, out io.Writer) error {
	for requests := json.NewDecoder(asked); ; {
		var request struct {
			ID      string `json:"request_id"`
			Request struct {
				Subtype string `json:"subtype"`
			} `json:"request"`
		}
		if err := requests.Decode(&request); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return fmt.Errorf("reading a control request on stdin: %w", err)
		}
		answer, known := controlAnswers[request.Request.Subtype]
		if !known {
			return fmt.Errorf("no answer to the control request %q", request.Request.Subtype)
		}
		if err := json.NewEncoder(out).Encode(map[string]any{"type": "control_response",
			"response": map[string]any{"subtype": "success", "request_id": request.ID, "response": answer}}); err != nil {
			return err
		}
	}
}
