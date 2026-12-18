package kubetest

import (
	"fmt"
	"os"
	"strings"
)

// A pod's processes run under a REAPER of their own: the suite's test binary
// run again as a child subreaper (PR_SET_CHILD_SUBREAPER), standing in for a
// pod's pause process, which reaps what a box's exec leaves behind. Without it
// `kill -0` would read an orphaned job's zombie as alive wherever the suite's
// PID 1 reaps nothing. As its pod ends it kills every process left.
//
// Its execs come from a RUNTIME, the same binary run once more below it, which
// starts each exec's shell in a session of its own, as runc does. A sweep of the
// pod (internal/sandbox's sweep.go) tells an exec of the engine's from what a
// job orphaned by their parents, pid 1 and 0 in a pod's own namespace: here the
// reaper and the runtime, whose pids [podEnds.inScript] puts in their place.

// reaperEnv marks the test binary run as a reaper; its socket is fd 3.
const reaperEnv = "CREWLET_KUBETEST_REAPER"

// The values of [reaperEnv]: a pod's reaper, its runtime, and a container
// runtime's command line asking for an exec ([Container.Exec]).
const (
	asReaper  = "1"
	asRuntime = "runtime"
	asExec    = "exec"
)

// podEnds are the pids that stand for the parents a line of a pod's processes
// ends at: its pid 1, and the runtime outside it.
type podEnds struct{ init, outside int }

// sweepEnds is how a sweep's script names them in a pod.
const sweepEnds = "init=1; outside=0\n"

// inScript is script with these pids in place of a pod's own. A sweep that
// named its ends any other way would judge this machine's processes, so one
// that does is refused.
func (e podEnds) inScript(script string) (string, error) {
	moved := strings.ReplaceAll(script, sweepEnds, fmt.Sprintf("init=%d; outside=%d\n", e.init, e.outside))
	if moved == script && strings.Contains(script, "/proc/[0-9]*") {
		return "", fmt.Errorf("kubetest: a script lists processes without %q, so it would judge this machine's", sweepEnds)
	}
	return moved, nil
}

// RunReaper runs this process as a pod's reaper, and exits, where the suite
// started it as one; it returns at once otherwise. A suite using a [Cluster]
// or a [Container] calls it first in its TestMain.
func RunReaper() {
	run := map[string]func() error{asReaper: reap, asRuntime: serveExecs, asExec: askExec}[os.Getenv(reaperEnv)]
	if run == nil {
		return
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "kubetest reaper:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

// spawn is one exec's request: its argv, environment and working directory,
// its four files (stdin, stdout, stderr, and where its exit status goes)
// riding beside it as SCM_RIGHTS.
type spawn struct {
	Argv []string `json:"argv"`
	Env  []string `json:"env"`
	Dir  string   `json:"dir"`
}
