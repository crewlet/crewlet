package executor

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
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
// ON: only a trim drops a trace before the run's end reads it, and an older
// release's transcript, never trimmed, would be read by the watcher for nothing.
//
// Mutation: start the watcher whatever the release, or never, and a row goes red.
func TestAClaudeRunWatchesItsSelectorOnlyWhereItsTranscriptIsTrimmed(t *testing.T) {
	t.Parallel()
	for release, want := range map[string]bool{"2.1.303": false, claudeLocalGCFloor: true, "2.1.330": true} {
		script := `claude() { echo '` + release + ` (Claude Code)'; }
` + claudeRelease + `cmscan() { :; }
` + claudeMemoryWatch() + `echo "w=$cmw"; [ -z "$cmw" ] || kill "$cmw"
`
		out, err := exec.CommandContext(t.Context(), "sh", "-c", script).Output() //nolint:gosec // the script under test
		if err != nil {
			t.Fatalf("%s: the script failed: %v", release, err)
		}
		if watched := strings.TrimSpace(string(out)) != "w="; watched != want {
			t.Errorf("%s: watched %v, want %v (%q)", release, watched, want, out)
		}
	}
}
