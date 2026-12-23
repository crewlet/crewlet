package executor

import (
	"os"
	"path/filepath"
	"testing"
)

// A RUN THAT CONTINUES A SESSION HAS ITS FIRST PROMPT REFUSED WHERE COPILOT
// HOLDS NOTHING OF IT, its mark left for the script; one Copilot holds, a new
// session, and a Copilot that does not answer go on. Asked once, of the main
// agent's first prompt alone.
//
// Mutation: ask a new session too, take the session's own opening for a
// conversation, or ask at every prompt: a case goes red.
func TestTheCopilotExtensionRefusesTheFirstPromptOfASessionHeldEmpty(t *testing.T) {
	t.Parallel()
	opening := []string{"session.start", "session.resume", "session.permissions_changed", "hook.start", "hook.end"}
	for name, tc := range map[string]struct {
		continued string
		kinds     []string
		refused   bool
	}{
		"nothing but its opening":  {"yes", opening, true},
		"nothing at all":           {"yes", []string{}, true},
		"a conversation":           {"yes", append(opening[:len(opening):len(opening)], "user.message"), false},
		"a compacted conversation": {"yes", append(opening[:len(opening):len(opening)], "session.compaction_complete"), false},
		"a new session":            {"no", opening, false},
		"no answer":                {"yes", nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			record, mark := filepath.Join(dir, "session"), filepath.Join(dir, "unheld")
			if err := os.WriteFile(record, []byte("id s\ncontinued "+tc.continued+"\nwhy \nrelease 1.0.129\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			p := startCopilotProbe(t, copilotExtensionSettings{Cap: 10, Record: record, Unheld: mark})
			p.expect("joined")
			p.expectArmed()
			if tc.kinds != nil {
				p.send(map[string]any{"op": "held", "kinds": tc.kinds})
			}
			prompt := func(input map[string]any) bool {
				t.Helper()
				p.hook("onUserPromptSubmitted", input)
				return p.expect("hooked").Output["decision"] == "block"
			}
			if prompt(map[string]any{"prompt": "x", "agentId": "sub-1"}) {
				t.Error("a subagent's prompt was refused")
			}
			if got := prompt(map[string]any{"prompt": "x"}); got != tc.refused {
				t.Errorf("the first prompt was refused: %v, want %v", got, tc.refused)
			}
			if _, err := os.Stat(mark); (err == nil) != tc.refused {
				t.Errorf("the mark for the script: %v, want one %v", err, tc.refused)
			}
			p.send(map[string]any{"op": "held", "kinds": []string{}})
			if prompt(map[string]any{"prompt": "a later one"}) {
				t.Error("a later prompt was refused")
			}
		})
	}
}
