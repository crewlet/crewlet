package executor

import "testing"

// A TURN BEGINS AT THE FIRST EVENT NOT KNOWN TO COME BEFORE ONE, a line past the
// stream's bound among them, or, where the run's own helper names the event it
// begins at, at that one alone: whatever else the harness notifies of says nothing.
//
// Mutation: read either kind of harness by the other's rule, for a line or for one
// past the bound, and a case goes red.
func TestATurnBeginsWhereItsHarnessSaysSo(t *testing.T) {
	t.Parallel()
	const long = "" // stands for a line past the bound
	for name, c := range map[string]struct {
		harness Harness
		lines   []string
		begun   bool
	}{
		"qwen code, its session open":            {QwenCode{}, []string{`{"type":"crewlet_qwen_session"}`}, true},
		"qwen code, an update":                   {QwenCode{}, []string{`{"method":"session/update"}`}, false},
		"qwen code, a line past the bound":       {QwenCode{}, []string{long}, false},
		"qwen code, both, then its session":      {QwenCode{}, []string{long, `{"method":"x"}`, `{"type":"crewlet_qwen_session"}`}, true},
		"qwen code, its session, then its end":   {QwenCode{}, []string{`{"type":"crewlet_qwen_session"}`, `{"type":"crewlet_qwen_end"}`}, true},
		"qwen code, an event cut short":          {QwenCode{}, []string{`{"type":"crewlet_qwen_ses`}, true},
		"codex, what comes before a turn":        {Codex{}, []string{`{"type":"thread.started"}`}, false},
		"codex, an event no release has":         {Codex{}, []string{`{"type":"thread.renamed"}`}, true},
		"codex, a line past the bound":           {Codex{}, []string{long}, true},
		"claude code, which names no such event": {ClaudeCode{}, []string{`{"type":"system"}`}, true},
	} {
		w := newTurnWatch(c.harness)
		for _, line := range c.lines {
			if line == long {
				w.skipped()
			} else {
				w.line([]byte(line))
			}
		}
		if w.begun != c.begun {
			t.Errorf("%s: its turn begun: %v, want %v", name, w.begun, c.begun)
		}
	}
}
