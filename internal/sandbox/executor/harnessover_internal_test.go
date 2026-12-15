package executor

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// EVERY RUNNER'S SCRIPT SAYS ITS HARNESS IS OVER, fresh run or continued: one
// that does not is never timed, and a script that hangs on its way out holds
// its run for good.
//
// Mutation: leave it out of the end protocol or of Gemini CLI's own launch, and
// each of their runners goes red.
func TestEveryRunnersScriptSaysItsHarnessIsOver(t *testing.T) {
	t.Parallel()
	p := Paths{Home: "/home/user"}
	const id, fresh = "01a1ff62-fbda-7aa2-af57-6c0abeb8e50b", "01a1ff62-fbda-7aa2-af57-6c0abeb8e50c"
	for _, h := range Registered() {
		req := sandbox.RunRequest{Brief: "x", Model: "m", Limits: sandbox.Limits{MaxTurns: 3}}
		scripts := map[string]string{"fresh": inShell(h.Command(req, h.Session(req), p, ""))}
		req.Resume = id
		scripts["continued"] = inShell(h.Command(req, Session{ID: id, Continues: true, Fresh: fresh}, p, ""))
		for run, script := range scripts {
			if !strings.Contains(script, sayHarnessOver(p)) {
				t.Errorf("%s's %s run never says its harness is over", h.Name(), run)
			}
		}
	}
}
