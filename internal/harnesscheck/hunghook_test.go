package harnesscheck

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/programtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// shortened starts the harness $2, of this machine, once the limit that this run's extension $1 was written with for
// another's hook is three seconds: a run gives one ten minutes.
const shortened = `#!/bin/sh
at=%EXTENSION%
if [ -f "$at" ]; then
  sed 's/"hookMs":[0-9]*/"hookMs":3000/' "$at" > "$at.short" && grep -q '"hookMs":3000,' "$at.short" && mv "$at.short" "$at" ||
    { echo "the run's extension states no limit for another's hook" >&2; exit 9; }
fi
exec %HARNESS% "$@"
`

// endsWhatHoldsItsHook holds a harness that waits for an extension's hook without a limit ([rig.hangs]) to what its runs
// go by (copilot_hooks.mjs in internal/sandbox/executor): the run's own extension hears that the seat's tool waits for a
// hook, learns from the harness whose process to end, and the run goes on. The harness refuses that one call, which is
// no failure of the run's; the next goes through; and the transcript and the model are told what was ended.
//
// Mutations, each red: hand the watch no event; end nobody; take the refusal for a hook's own.
func (f *fact) endsWhatHoldsItsHook(t *testing.T) {
	t.Helper()
	c, box := f.check, f.check.box(t)
	for at, body := range c.rig.hangs {
		writeFile(t, filepath.Join(box.Home(), at), body)
	}
	installed, err := exec.LookPath(c.name)
	if err != nil {
		f.broke("this machine has no %s to start: %v", c.name, err)
		return
	}
	bin := filepath.Join(box.Home(), "shortened")
	if err = os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	starts := strings.NewReplacer("%HARNESS%", shellword.Quote(installed),
		"%EXTENSION%", shellword.Quote(executor.PathsFor(box).CopilotExtension()+"/extension.mjs")).Replace(shortened)
	if err = programtest.WriteFile(filepath.Join(bin, filepath.Base(installed)), []byte(starts), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(box.Home(), ".profile"), "export PATH="+shellword.Quote(bin+":"+os.Getenv("PATH"))+"\n")

	run := c.run(t, box, "hung-hook", sandbox.RunRequest{Brief: hungBrief})
	f.ended(run, firstAnswer)
	if run.err != nil {
		return
	}
	said := `the extension "` + hungExtension + `"`
	if !strings.Contains(run.Transcript, "[note] Copilot was still waiting for a hook (preToolUse) after 3 seconds, so "+said) {
		f.broke("an extension never answered a hook, and the run's transcript does not say that it was ended: %.1500s", run.Transcript)
	}
	if run.bridge.tool.called() != 1 || run.printed(toolWord) == "" {
		f.broke("the seat's %s, asked for twice, was called %d times, want once: the harness refused the call whose hook was "+
			"never answered, and nothing holds the next", checkToolName, run.bridge.tool.called())
	}
	if !run.held(hungExtension) {
		f.broke("the run's model was not told that an extension was ended for a hook it never answered")
	}
}
