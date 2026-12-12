package kubetest

import (
	"fmt"
	"os"
)

// A pod's processes run under a REAPER of their own: the suite's test binary
// run again as a child subreaper (PR_SET_CHILD_SUBREAPER), standing in for a
// pod's pause process, which shares the pod's process namespace and reaps
// what a box's exec leaves behind. Without it a job orphaned by its exec
// shell would be reaped by whatever runs as the suite's PID 1, which in a
// container is often nothing, and `kill -0` reads a zombie as alive. Each
// exec's shell is started in a session of its own, as runc starts one. When
// the pod ends its reaper kills every process left, as the runtime does when
// a container exits.

// reaperEnv marks the test binary run as a reaper; its socket is fd 3.
const reaperEnv = "CREWLET_KUBETEST_REAPER"

// RunReaper runs this process as a pod's reaper, and exits, where the suite
// started it as one; it returns at once otherwise. A suite using a [Cluster]
// calls it first in its TestMain.
func RunReaper() {
	if os.Getenv(reaperEnv) == "" {
		return
	}
	if err := reap(); err != nil {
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
