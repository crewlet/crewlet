//go:build unix

package sandbox

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/shellword"
)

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

// LocalOnHost is the local backend of placement, a container's on a stand-in runtime
// that runs each `exec` on this host ([containerOnHost]) in the one box it holds.
func LocalOnHost(t *testing.T, placement Placement) *Local {
	t.Helper()
	state, dir := t.TempDir(), t.TempDir()
	runtime, home := filepath.Join(dir, "docker"), filepath.Join(dir, "home")
	writeExecutable(t, runtime, "#!/bin/sh\nfor box in "+shellword.Quote(filepath.Join(state, "boxes"))+"/*; do "+
		"ln -sfn \"$box/home\" "+shellword.Quote(home)+"; done\n"+
		strings.TrimPrefix(containerOnHost(home), "#!/bin/sh\n"))
	return &Local{opts: LocalOptions{Placement: placement, Image: "img"}, root: state, cli: containerCLI{path: runtime}}
}
