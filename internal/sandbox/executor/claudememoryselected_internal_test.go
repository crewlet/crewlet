package executor

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A CLAUDE CODE RUN'S SELECTOR WATCHER STARTS ONCE THE RUN'S MARK HAS ITS START
// AND BEFORE THE HARNESS, and the read after the harness stops it: a watcher
// started after the harness misses what a trim drops first, and one never
// stopped outlives the run's script.
//
// Mutation: drop the watcher from the script, start it after the harness, or
// read the run's end without stopping it, and the test goes red.
func TestAClaudeRunsSelectorWatcherStartsBeforeItsHarnessAndStopsAtItsEnd(t *testing.T) {
	t.Parallel()
	p := Paths{Home: "/home/box"}
	script := claudeScript(sandbox.RunRequest{Brief: "x"}, Session{ID: "s"}, p, "", sandbox.JobStopGrace)
	start := strings.Index(script, "ck=$(date -u")
	watch := strings.Index(script, claudeMemoryWatch())
	launch := strings.Index(script, "claude -p")
	if start < 0 || watch < start || launch < watch {
		t.Errorf("the watcher does not start after the mark's start and before the harness "+
			"(start at %d, watcher at %d, harness at %d):\n%s", start, watch, launch, script)
	}
	if !strings.Contains(claudeEndedRead(p), "cmselected") || !strings.Contains(claudeMemorySelected(p),
		`cmselected() { [ -z "${cmw-}" ] || { kill "$cmw"`) {
		t.Errorf("the run's end does not stop the watcher before its read:\n%s", claudeMemorySelected(p))
	}
	if ended := strings.LastIndex(script, "\nlost\n"); ended < launch {
		t.Errorf("the run's end is not read after its harness (read at %d, harness at %d)", ended, launch)
	}
}

// A CLAUDE CODE RUN STARTS ITS SELECTOR WATCHER ONLY FROM [claudeLocalGCFloor]
// ON, ON THE SESSION'S OWN RECORD, AND WRITING NOTHING OUT: only a trim drops a
// trace before the run's end reads it, an older release's transcript is never
// trimmed, nor ever a subagent's, and a watcher's leftover sleep would hold the
// script's output open past its kill.
//
// Mutation: start the watcher whatever the release, or never, scan every
// record, or keep its output, and a row goes red.
func TestAClaudeRunWatchesItsSelectorOnlyWhereItsTranscriptIsTrimmed(t *testing.T) {
	t.Parallel()
	for release, want := range map[string]string{"2.1.303": "", claudeLocalGCFloor: "main", "2.1.330": "main"} {
		looked := filepath.Join(t.TempDir(), "looked")
		script := `claude() { echo '` + release + ` (Claude Code)'; }
` + claudeRelease + `cmmain() { echo main > ` + shellword.Quote(looked) + `; echo out; echo err >&2; exit; }
cmscan() { echo all > ` + shellword.Quote(looked) + `; exit; }
` + claudeMemoryWatch() + `[ -z "$cmw" ] || wait "$cmw"; cat ` + shellword.Quote(looked) + ` 2> /dev/null; :
`
		out, err := exec.CommandContext(t.Context(), "sh", "-c", script).CombinedOutput() //nolint:gosec // the script under test
		if err != nil {
			t.Fatalf("%s: the script failed: %v", release, err)
		}
		if got := strings.TrimSpace(string(out)); got != want {
			t.Errorf("%s: the watcher wrote and looked at %q, want %q", release, got, want)
		}
	}
}
