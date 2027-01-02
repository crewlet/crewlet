package harnesscheck

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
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

// judgedSettings is a setting of each kind a launch judges a box's documents by, and a seat's kept ones, each under the
// name OpenCode has for it today.
const judgedSettings = `"agents":{"build":{"disabled":false,"permissions":[{"action":"shell","effect":"deny","resource":"rm *"}],"steps":40}},` +
	`"compaction":{"auto":true,"buffer":20000},"mcp":{"servers":{"theirs":{"command":["true"],"disabled":true,"type":"local"}}},` +
	`"permissions":[{"action":"read","effect":"deny","resource":"*.pem"}],"plugins":["-opencode.plan"],` +
	`"policies":[{"action":"tool.use","effect":"deny","resource":"shell:rm *"}],"providers":{"theirs":{"name":"Theirs"}},"skills":["~/none"]`

// takesItsSettings holds the harness to the document the run in from was configured by, and its flags, in a box whose
// person turned automations on: under them the harness makes and fires none, by its own API's list of a directory's,
// refused where they are off there, and it drops none of those settings, by what it logs of each it drops.
// A RUN SHOWS NEITHER: OpenCode 2.4.0 moved the setting that keeps them off, and every other fact held as before. Nor
// does one show that a launch reads the person's as the harness does, which has each of [judgedSettings] as it was written.
//
// Mutations, each red: leave the top-level `automations` out of that document, or, on 2.3.2, the run's flags; state a
// setting it can't read; write one of the judged under an older release's name.
func (f *fact) takesItsSettings(t *testing.T, from sandbox.Sandbox) {
	t.Helper()
	box := f.check.box(t)
	start := sandbox.Workspace(box.Home())
	theirs := filepath.Join(start, "opencode.json")
	writeFile(t, theirs, `{"automations":true,"experimental":{"automations":true},"share":5,`+judgedSettings+`}`)
	asked := func(under, operation string) string {
		ctx, stop := context.WithTimeout(t.Context(), runWait)
		defer stop()
		said, err := box.Exec(ctx, "cd "+shellword.Quote(start)+" && "+under+
			"opencode api --standalone "+operation+" --param "+shellword.Quote("directory="+start)+" < /dev/null",
			sandbox.ExecOptions{Env: f.check.env(box)})
		if err != nil {
			t.Fatalf("asking the harness for %s: %v", operation, err)
		}
		return said.Stdout + said.Stderr
	}
	const automations = "experimental.automation.list"
	if said := asked("", automations); !strings.Contains(said, `"data"`) {
		f.broke("a person turned the harness's automations on and it lists none: look for the setting, or the question, "+
			"it has now: %.300q", said)
	}
	document := shellword.Quote(f.check.rig.configured(executor.PathsFor(from)))
	under := "OPENCODE_FLAGS=" + executor.OpenCodeRunFlags + ` OPENCODE_CONFIG_CONTENT="$(cat ` + document + `)" `
	if said := asked(under, automations); !strings.Contains(said, "ForbiddenError") {
		f.broke("a run's own settings do not turn the harness's automations off, so what a run or a person made fires "+
			"in its box: %.300q", said)
	}
	var has []struct {
		Path string
		Info map[string]any
	}
	said := asked("", "config.get")
	if err := json.Unmarshal([]byte(said), &has); err != nil {
		f.broke("the harness's answer of the documents it has can't be read: %v (%.300q)", err, said)
	}
	var judged, read map[string]any
	if err := json.Unmarshal([]byte("{"+judgedSettings+"}"), &judged); err != nil {
		t.Fatal(err)
	}
	for _, d := range has {
		if d.Path == theirs {
			read = d.Info
		}
	}
	for name, written := range judged {
		if !reflect.DeepEqual(read[name], written) {
			f.broke("the harness has the %s of a person's settings as %v, written %v: a launch goes by it as it is written "+
				"(openCodePolicyDoc and openCodeToday in internal/sandbox/executor), so it would miss what that takes from its run",
				name, read[name], written)
		}
	}
	//nolint:gosec // the box's own file
	logged, err := os.ReadFile(filepath.Join(box.Home(), ".local", "share", "opencode", "log", "opencode.log"))
	var dropped []string
	told := false
	for _, m := range droppedSetting.FindAllStringSubmatch(string(logged), -1) {
		told = told || m[1] == theirs && m[2] == "$.share"
		if m[1] == "OPENCODE_CONFIG_CONTENT" && !slices.Contains(dropped, m[2]) {
			dropped = append(dropped, m[2])
			f.broke("the harness drops the setting %s of a run's own: %s", m[2], m[3])
		}
	}
	if !told {
		f.broke("the harness's log does not say that it dropped a person's setting it can't read, so nothing tells "+
			"which of a run's own it drops (%v)", err)
	}
}
