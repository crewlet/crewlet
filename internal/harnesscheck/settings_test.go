package harnesscheck

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// droppedSetting finds in OpenCode's log a setting it took out of one of its documents, or could not read: the
// document, the setting and what it says of it.
var droppedSetting = regexp.MustCompile(` source=(\S+) path=(\S+) kind=(?:invalid|removed) action="([^"]*)"`)

// takesItsSettings holds the harness to the document the run in from was configured by, in a box whose person turned
// automations on: under it the harness makes and fires none, by its own API's list of a directory's, refused where
// they are off there, and it drops none of its settings but those of [rig.older], by what it logs of each it drops.
// A RUN SHOWS NEITHER: OpenCode 2.4.0 moved the setting that keeps them off, and every other fact held as before.
//
// Mutations, each red: leave the top-level `automations` out of that document, or, on 2.3.2, its `experimental`; state a
// setting it can't read.
func (f *fact) takesItsSettings(t *testing.T, from sandbox.Sandbox) {
	t.Helper()
	box := f.check.box(t)
	start := sandbox.Workspace(box.Home())
	theirs := filepath.Join(start, "opencode.json")
	writeFile(t, theirs, `{"automations":true,"experimental":{"automations":true},"share":5}`)
	asked := func(under string) string {
		ctx, stop := context.WithTimeout(t.Context(), runWait)
		defer stop()
		said, err := box.Exec(ctx, "cd "+shellword.Quote(start)+" && "+under+
			"opencode api --standalone experimental.automation.list --param "+shellword.Quote("directory="+start)+" < /dev/null",
			sandbox.ExecOptions{Env: f.check.env(box)})
		if err != nil {
			t.Fatalf("asking the harness for its automations: %v", err)
		}
		return said.Stdout + said.Stderr
	}
	if said := asked(""); !strings.Contains(said, `"data"`) {
		f.broke("a person turned the harness's automations on and it lists none: look for the setting, or the question, "+
			"it has now: %.300q", said)
	}
	document := shellword.Quote(f.check.rig.configured(executor.PathsFor(from)))
	if said := asked(`OPENCODE_CONFIG_CONTENT="$(cat ` + document + `)" `); !strings.Contains(said, "ForbiddenError") {
		f.broke("a run's own settings do not turn the harness's automations off, so what a run or a person made fires "+
			"in its box: %.300q", said)
	}
	//nolint:gosec // the box's own file
	logged, err := os.ReadFile(filepath.Join(box.Home(), ".local", "share", "opencode", "log", "opencode.log"))
	var dropped []string
	told := false
	for _, m := range droppedSetting.FindAllStringSubmatch(string(logged), -1) {
		told = told || m[1] == theirs && m[2] == "$.share"
		if m[1] == "OPENCODE_CONFIG_CONTENT" && !slices.Contains(f.check.rig.older, m[2]) && !slices.Contains(dropped, m[2]) {
			dropped = append(dropped, m[2])
			f.broke("the harness drops the setting %s of a run's own: %s", m[2], m[3])
		}
	}
	if !told {
		f.broke("the harness's log does not say that it dropped a person's setting it can't read, so nothing tells "+
			"which of a run's own it drops (%v)", err)
	}
}
