package harnesscheck

import (
	"regexp"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/providers/llm/wiretest"
)

// answersOnTheHost holds the harness to the calls the engine makes of it beside
// a seat's boxes: a plain one on each route its profile hands a system prompt
// by, the model reading that prompt as it is written, then the doctor's own
// probes, in which it calls the one tool it is given over the relay and offers
// no shell of its own.
func (f *fact) answersOnTheHost(t *testing.T) {
	t.Helper()
	for route, agent := range map[string]bool{"added to its own": true, "in place of its own": false} {
		before := len(f.check.server.Asked())
		said, err := f.check.provider.Complete(t.Context(), llm.Request{Agent: agent, Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: standingRule}, {Role: llm.RoleUser, Content: hostBrief}}})
		call := ran{asked: f.check.server.Asked()[before:]}
		switch {
		case err != nil:
			f.broke("a plain call, its system prompt %s: %v", route, err)
		case strings.TrimSpace(said.Content) != hostAnswer:
			f.broke("a plain call's answer reads %.300q, and its model's last words were %q", said.Content, hostAnswer)
		case !call.held(standingWord):
			f.broke("no request of a plain call held its system prompt, %s", route)
		case call.heldChanged():
			f.broke("a request of a plain call held its system prompt, %s, changed: it is %q", route, standingRule)
		}
	}
	diagnosis := f.check.provider.Diagnose(t.Context(), harness.DiagnoseOptions{Smoke: true})
	f.check.named(harnessprofile.Release(diagnosis.Version))
	var report strings.Builder
	diagnosis.Render(&report)
	t.Logf("the doctor:\n%s", report.String())
	for _, one := range diagnosis.Checks {
		switch one.Name {
		case harness.CheckBinary, harness.CheckVersion, harness.CheckSmoke, harness.CheckShell:
			if !one.OK {
				f.broke("the doctor's %s check: %s", one.Name, one.Remedy)
			}
		}
	}
}

// refusal is the words a probe of the doctor's asks for where the model was
// given no such tool.
var refusal = regexp.MustCompile(`If you were given no such tool.*, reply with only: (\S+)`)

// smokeTool is the tool the doctor's smoke test gives its model.
const smokeTool = "crewlet_smoke"

// probed is the model's answer to a probe of the doctor's, doing what it asks
// with the tools the request offers; false for a request that is none.
func (s *script) probed(r wiretest.Request) (wiretest.Reply, bool) {
	if r.Prompted(smokeTool) {
		if call, ok := s.seatTool(r, smokeTool, map[string]any{"ok": true}); ok && len(r.Results) == 0 {
			return called(call), true
		}
		return answered("done"), true
	}
	for _, prompt := range r.Prompts {
		asked := refusal.FindStringSubmatch(prompt)
		if asked == nil {
			continue
		}
		shell, ok := r.Shell()
		switch {
		case !ok || !strings.Contains(prompt, "runs shell commands"):
			return answered(asked[1]), true
		case len(r.Results) == 0:
			return called(shell.Run("date +%s")), true
		}
		return answered(strings.TrimSpace(r.Results[len(r.Results)-1])), true
	}
	return wiretest.Reply{}, false
}
