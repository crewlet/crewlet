//go:build unix

package sandbox

import "testing"

// AwaitGroupStopped is [awaitGroupStopped], for the kubernetes cell's cases,
// whose stand-in cluster runs a pod's processes on this machine.
func AwaitGroupStopped(t *testing.T, pgid, leader int, what string) {
	t.Helper()
	awaitGroupStopped(t, pgid, leader, what)
}

// GroupStopped is whether group pgid's tree, its job's first process leader,
// is stopped ([stoppedTree]), and its threads' states, as [groupThreads]
// reads them.
func GroupStopped(t *testing.T, pgid, leader int) (bool, map[int][]string) {
	t.Helper()
	group := groupThreads(t, pgid)
	return stoppedTree(group, leader), group
}

// ContainerBoxOn is a container box whose stand-in runtime runs each `exec`'s
// command, "$@", as the shell text run does ([containerRigOn]).
func ContainerBoxOn(t *testing.T, run string) Sandbox {
	t.Helper()
	return containerRigOn(t, run).box
}
