package executor

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// AN EXTENSION THAT HOLDS THE MAPPING'S VARIABLE ENDS THE LAUNCH before its
// first model request: it leaves the mark the script reads, deletes a new
// session and never a resumed one, ends Copilot, and never answers the hook
// Copilot holds the request for. Where the variable is not there, or the run
// was handed none, the session goes on.
//
// Mutation: skip the mark, the delete or the signal, delete a resumed
// session, answer the hook, or look for no variable.
func TestTheCopilotExtensionEndsALaunchThatLeaksItsGitConfiguration(t *testing.T) {
	const leaked = copilotMapVar + "=/work/map"
	for name, tc := range map[string]struct {
		source, mapping, env string
		ends, deletes        bool
	}{
		"a new session":                 {source: "new", mapping: copilotMapVar, env: leaked, ends: true, deletes: true},
		"a resumed session":             {source: "resume", mapping: copilotMapVar, env: leaked, ends: true},
		"the variable kept from it":     {source: "new", mapping: copilotMapVar, env: "OTHER=1"},
		"a run handed no configuration": {source: "new", env: leaked},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			seen := filepath.Join(dir, "seen")
			settings := copilotExtensionSettings{Helper: "/no/helper", Nested: "/no/nested.json",
				Kept: filepath.Join(dir, "kept"), Sessions: filepath.Join(dir, "sessions")}
			if tc.mapping != "" {
				settings.Mapping, settings.MapSeen = tc.mapping, seen
			}
			p := startCopilotProbe(t, settings, tc.env)
			p.expect("joined")
			p.expectArmed()
			p.hook("onSessionStart", map[string]any{"source": tc.source})
			if !tc.ends {
				p.expect("hooked")
				p.quiet(300*time.Millisecond, "the extension ended a session with nothing leaked")
				if _, err := os.Stat(seen); !os.IsNotExist(err) {
					t.Fatalf("the mark is there (%v), and nothing leaked", err)
				}
				return
			}
			if tc.deletes {
				p.expect("client")
				p.expect("bulkDelete")
			}
			p.expect("terminated")
			if _, err := os.Stat(seen); err != nil {
				t.Fatalf("the script is left no mark: %v", err)
			}
		})
	}
}
