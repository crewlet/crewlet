package executor_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// AN AGY RUN STARTS ON ITS FLOOR OR ANY NEWER RELEASE, AND IN A PROCESS OF ITS
// OWN, UNDER EVERY SH A BOX MAY RUN: one on an older release, or on one it
// cannot read, says which and what to install, and ends before agy runs. Every
// start passes --no-server, so a home whose person turned agy's shared server
// on does not run it with that server's key, environment and tools.
//
// Mutations, each red: hold a run to the floor alone; compare a number as
// text; start on an unread release; drop --no-server.
func TestAnAgyRunStartsOnItsFloorOrNewerInAProcessOfItsOwn(t *testing.T) {
	t.Parallel()
	const upgrade = "and this runner runs Antigravity CLI 1.5.30 or newer (a release it cannot read counts as older): " +
		"install Antigravity CLI 1.5.30 or newer"
	forEachShell(t, func(t *testing.T, sh boxShell) {
		for printed, refused := range map[string]string{"1.5.30": "", "1.5.31": "", "1.6.2": "", "1.10.0": "", "2.0.0": "",
			"1.5.29": "1.5.29", "1.5.9": "1.5.9", "1.4.99": "1.4.99", "0.99.99": "0.99.99",
			"1.6.0-rc.1": "that prints no release", "agy nightly": "that prints no release", "": "that prints no release"} {
			t.Run("prints "+printed, func(t *testing.T) {
				t.Parallel()
				runner, box := standInBox(t, executor.NewAntigravityCLI(), map[string]string{"agy": "#!/bin/sh\n" +
					"case \"$1\" in --version) echo '" + printed + "'; exit 0;; esac\n" + observedRun})
				runsUnder(t, box, sh, "")
				runObserved(t, runner, box, sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge})
				argv, err := os.ReadFile(box.Home() + "/observed.argv")
				stderr := boxFile(t, box, executor.PathsFor(box).Err())
				switch {
				case refused == "" && err != nil:
					t.Errorf("agy never ran (%v): %s", err, stderr)
				case refused == "" && !slices.Contains(strings.Split(string(argv), "\n"), "--no-server"):
					t.Errorf("agy ran without --no-server: %q", argv)
				case refused != "" && (err == nil ||
					!strings.Contains(stderr, "this box runs Antigravity CLI "+refused+", "+upgrade)):
					t.Errorf("agy ran (%v), or the run does not say which release it refused and what to install: %s", err, stderr)
				}
			})
		}
	})
}
