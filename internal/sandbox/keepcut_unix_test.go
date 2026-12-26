//go:build unix

package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A KEEP CUT BETWEEN ITS CONTAINER'S STOP AND THE SCAN IS MADE AGAIN: the cut left the container
// stopped with the home unread, no command runs in it, and run again it takes the next keep's
// steps and is kept, scrubbed.
//
// Mutation: have [Local.ReopenBox] start nothing, and the next keep's first command fails.
func TestAKeepCutAfterItsContainerStoppedIsMadeAgain(t *testing.T) {
	t.Parallel()
	const handed = "handed-token-0123456789"
	root, d := t.TempDir(), t.TempDir()
	probe := &Local{opts: LocalOptions{Placement: Container}, root: root}
	layout, err := probe.layout("box1")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(layout.records(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = writeRecord(layout, setupRecord, []byte("a-setup-key")); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(layout.home(), "repo", ".env")
	writeFile(t, token, "API_TOKEN="+handed)
	// The runtime runs a command only in a running container. Asked for the stopped one's
	// layer, the step before the scan, it says so on the pipe and answers nothing.
	pipe, path, state := filepath.Join(d, "cut"), filepath.Join(d, "docker"), filepath.Join(d, "state")
	if err = syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	writeFile(t, state, "running")
	writeExecutable(t, path, `#!/bin/sh
d=`+shellword.Quote(d)+`
s=$(cat "$d/state")
case "$1" in
ps) printf '%s\t%s\n' `+shellword.Quote(ContainerPrefix+"box1")+` "$s";;
start) echo running > "$d/state";;
stop) echo exited > "$d/state";;
exec) [ "$s" = running ] || { echo "container is not running" >&2; exit 1; };;
container)
	if [ -p "$d/cut" ]; then echo stopped > "$d/cut"; exec sleep 600; fi
	echo 'sha256:kept 1024';;
esac
exit 0
`)
	local := &Local{opts: LocalOptions{Placement: Container}, root: root, cli: containerCLI{path: path}}
	madeBy(t, local, layout)
	box := &containerBox{layout: layout, cli: local.cli, container: local.containerName("box1")}
	runs := func() bool {
		res, err := box.Exec(t.Context(), "true", ExecOptions{TimeoutSec: ControlTimeout.Seconds()})
		return err == nil && res.ExitCode == 0
	}

	ctx, cut := context.WithCancel(t.Context())
	defer cut()
	go func() {
		_, _ = os.ReadFile(pipe) // until the runtime is asked past the stop
		cut()
	}()
	if _, err = local.KeepBox(ctx, "box1", []string{handed}, nil); err == nil {
		t.Fatal("the premise: a keep cut before its scan was kept")
	}
	if err = os.Remove(pipe); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Lstat(token); err != nil || runs() {
		t.Fatalf("the premise: the cut keep left its home read (%v), or its container running", err)
	}

	if err = local.ReopenBox(t.Context(), "box1"); err != nil {
		t.Fatalf("ReopenBox: %v", err)
	}
	if !runs() {
		t.Fatal("no command runs in the box of a keep made again")
	}
	facts, err := local.KeepBox(t.Context(), "box1", []string{handed}, nil)
	if err != nil || !slices.Equal(facts.Removed, []string{"repo/.env"}) {
		t.Errorf("the keep made again = %+v, %v; want it kept, the handed value's file removed", facts, err)
	}
}

// ONLY A STOPPED CONTAINER IS STARTED FOR A KEEP: one in any other state is left as it is, a
// missing one never made.
//
// Mutation: make or start a missing container, and a box that is gone comes back empty of all
// it held outside its home.
func TestOnlyAStoppedContainerIsStartedForAKeep(t *testing.T) {
	t.Parallel()
	for state, asked := range map[string][]string{
		"exited": {"ps", "start"}, "running": {"ps"}, "paused": {"ps"}, "": {"ps"},
	} {
		t.Run("state "+state, func(t *testing.T) {
			t.Parallel()
			runtime := newStateRuntime(t, t.TempDir(), state)
			local := &Local{opts: LocalOptions{Placement: Container}, root: t.TempDir(),
				cli: containerCLI{path: runtime.path}}
			if err := local.ReopenBox(t.Context(), "box1"); err != nil {
				t.Fatalf("ReopenBox: %v", err)
			}
			if got := runtime.calls(t); !slices.Equal(got, asked) {
				t.Errorf("a container %q was asked %v, want %v", state, got, asked)
			}
		})
	}
}
