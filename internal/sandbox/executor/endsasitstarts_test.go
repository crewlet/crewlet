package executor_test

import (
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A HARNESS IS ENDED ONCE, AND RECORDED AS IT ENDED, wherever in its launch the request comes:
// before the script has its pid, once it has, and after the launch's own look. The step that
// some scripts end with first, a harness's interrupt or a gateway's stop, is taken once too.
//
// Mutations, each red: end it again where the handler has; look whether it was ended in place
// of whether that was asked.
func TestAHarnessIsEndedOnceWhereverInItsLaunch(t *testing.T) {
	t.Parallel()
	const look = "[ -z \"$endasked\" ] || "
	for when, at := range map[string]string{"before its pid is kept": "harness=$!", "before the look": look, "after the look": "wait \"$harness\"; code=$?"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			forEachShell(t, func(t *testing.T, sh boxShell) {
				p, dir := boxPaths(t), t.TempDir()
				up := shellword.Quote(filepath.Join(dir, "up"))
				// It ends by itself after a while, so that one nobody ends fails the case.
				deaf := "sh -c " + shellword.Quote("trap '' TERM; : > "+up+"; i=0; while [ $i -lt 400 ]; do sleep 0.02; i=$((i+1)); done")
				open, launch := executor.EndsAsItStarts(p, deaf, "steps=$((steps+1))", sandbox.JobStopGrace)
				launch = cutInto(t, launch, cut{at, "until [ -e " + up + " ]; do command sleep 0.02; done; kill -USR1 $$\n" + at})
				said := shellRun(t, sh, open+"steps=0; sleep() { command sleep 0.02; }\n"+launch+
					"echo \"${endedas:-by itself} after $steps\"\n")
				if want := "killed after 1\n"; said != want {
					t.Errorf("a harness deaf to SIGTERM ended %q, want %q", said, want)
				}
			})
		})
	}
}
