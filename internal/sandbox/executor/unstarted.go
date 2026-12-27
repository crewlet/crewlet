package executor

import "github.com/crewlet/crewlet/internal/shellword"

// unstarted is the shell a run's script ends by where it could not do what its
// harness has to start on, failed saying which: a command that failed says at
// most the path it stopped at, and one that is killed or a `read` that came up
// short says nothing.
func unstarted(failed string) string {
	return "{ echo " + shellword.Quote("crewlet: "+failed+", so the run does not start") + " >&2; exit 1; }"
}
