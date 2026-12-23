//go:build unix

package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// stateRuntime is a stand-in container runtime holding one container in the
// state its state file names ("" for none). `start` exits with the status its
// start file holds, running the container at 0; `unpause` runs it; `rm`
// removes it; `run` makes it running and writes its argv, one word a line, to
// its run file; `exec` runs its command on the host with the container's home
// read as the box's, so the mount probe passes. Every verb is logged to its
// calls file.
type stateRuntime struct{ keepingRuntime }

func newStateRuntime(t *testing.T, home, state string) stateRuntime {
	t.Helper()
	r := stateRuntime{keepingRuntime{dir: t.TempDir()}}
	r.path = filepath.Join(r.dir, "docker")
	writeExecutable(t, r.path, `#!/bin/sh
d=`+shellword.Quote(r.dir)+`
echo "$1" >> "$d/calls"
case "$1" in
ps)
	s=$(cat "$d/state")
	[ -n "$s" ] && printf '%s\t%s\n' `+shellword.Quote(ContainerPrefix+"box1")+` "$s"
	exit 0;;
start)
	code=$(cat "$d/start")
	[ "$code" = 0 ] || { echo "Error response from daemon: network crewlet-net not found" >&2; exit "$code"; }
	echo running > "$d/state";;
unpause) echo running > "$d/state";;
rm) : > "$d/state";;
run)
	shift
	for a; do echo "$a"; done > "$d/run"
	echo running > "$d/state";;
exec)
	for last; do :; done
	cmd=$(printf '%s' "$last" | sed "s#`+hostbox.ContainerHome+`#"`+shellword.Quote(home)+`"#g")
	exec /bin/sh -c "$cmd";;
info) exit 1;;
esac
exit 0
`)
	r.set(t, "state", state)
	r.set(t, "start", "0")
	return r
}

// runArgs is the argv the runtime's `run` was handed, none where it ran none.
func (r stateRuntime) runArgs(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(r.dir, "run"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

// A KEPT BOX IS TAKEN FROM THE STATE IT IS IN, asked of the runtime and the
// node's disk, never from what its keep left: a running container as found; a
// paused one unpaused; a stopped one (the keep's own stop, a reboot, a daemon
// restart) started where the runtime kept it; one the runtime no longer lists,
// or whose start it refuses, made again from the box's recorded image over the
// home it kept, its work there, which is told apart as recreated; and a box
// whose home is gone is gone, the runtime never asked.
//
// Mutations: start a running container, start rather than make again a missing
// one, make again from the configured image, drop the refused start's remaking,
// or hold a box by its directory alone, and a case goes red.
func TestAKeptBoxIsTakenFromTheStateItIsIn(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, state, start string
		homeGone           bool
		want               executorkeep.BoxOutcome
		asked              []string
		gone               bool
	}{
		{name: "running", state: "running", want: executorkeep.BoxInPlace, asked: []string{"ps"}},
		{name: "paused", state: "paused", want: executorkeep.BoxInPlace, asked: []string{"ps", "unpause"}},
		{name: "stopped", state: "exited", want: executorkeep.BoxInPlace, asked: []string{"ps", "start"}},
		{name: "its container gone", state: "", want: executorkeep.BoxRecreated,
			asked: []string{"ps", "info", "run", "exec", "container"}},
		{name: "its start refused", state: "exited", start: "1", want: executorkeep.BoxRecreated,
			asked: []string{"ps", "start", "rm", "info", "run", "exec", "container"}},
		{name: "its home gone", state: "exited", homeGone: true, gone: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			probe := &Local{opts: LocalOptions{Placement: Container}, root: root}
			layout, err := probe.layout("box1")
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range []string{layout.home(), layout.records(), filepath.Join(layout.home(), "repo")} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			work := filepath.Join(layout.home(), "repo", "main.go")
			if err := os.WriteFile(work, []byte("package main\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			runtime := newStateRuntime(t, layout.home(), c.state)
			if c.start != "" {
				runtime.set(t, "start", c.start)
			}
			local := &Local{opts: LocalOptions{Placement: Container, Image: "configured:latest"}, root: root,
				cli: containerCLI{path: runtime.path}}
			if c.homeGone {
				if err := os.RemoveAll(layout.home()); err != nil {
					t.Fatal(err)
				}
			}

			box, outcome, err := local.TakeBox(t.Context(), KeptBox{Box: "box1", ImageID: "sha256:kept"},
				Spec{Placement: Container, TurnID: "t2"})
			if c.gone {
				if !errors.Is(err, ErrBoxGone) || box != nil {
					t.Fatalf("a box whose home is gone was taken: %v, %v", box, err)
				}
				if n := len(runtime.calls(t)); n != 0 {
					t.Errorf("a box whose home is gone asked the runtime %d times", n)
				}
				return
			}
			if err != nil || outcome != c.want {
				t.Fatalf("TakeBox = %q, %v; want %q", outcome, err, c.want)
			}
			if got := runtime.calls(t); !slices.Equal(got, c.asked) {
				t.Errorf("the take asked the runtime %v, want %v", got, c.asked)
			}
			if _, err := os.Stat(work); err != nil {
				t.Errorf("the box's work in its home is gone: %v", err)
			}
			run := runtime.runArgs(t)
			if c.want != executorkeep.BoxRecreated {
				return
			}
			at := slices.Index(run, "sha256:kept")
			if at < 0 || slices.Contains(run, "configured:latest") ||
				!slices.Contains(run, layout.home()+":"+DefaultHome) {
				t.Errorf("the container was made again with %q, want the recorded image over the box's home", run)
			}
		})
	}
}

// A KEPT BOX'S TAKE SWEEPS THE ENV FILES A KILLED EXEC LEFT: the engine that
// kept the box may have died mid-exec, leaving one in its records holding the
// run's secrets, which no exec of the taking engine holds.
//
// Mutation: take the box without its sweep, and the file is still there.
func TestAKeptBoxsTakeSweepsTheEnvFilesAKilledExecLeft(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	probe := &Local{opts: LocalOptions{Placement: Container}, root: root}
	layout, err := probe.layout("box1")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{layout.home(), layout.records()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	left := filepath.Join(layout.records(), envRecord+"-00000000000000ff")
	if err := os.WriteFile(left, []byte("TOKEN=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runtime := newStateRuntime(t, layout.home(), "running")
	local := &Local{opts: LocalOptions{Placement: Container, Image: "configured:latest"}, root: root,
		cli: containerCLI{path: runtime.path}}
	if _, _, err := local.TakeBox(t.Context(), KeptBox{Box: "box1"}, Spec{Placement: Container, TurnID: "t2"}); err != nil {
		t.Fatalf("TakeBox: %v", err)
	}
	if _, err := os.Stat(left); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the take left the killed exec's env file (%v), want it swept", err)
	}
}

// calls is every verb the runtime was handed, in order.
func (r keepingRuntime) calls(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(r.dir, "calls"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(raw))
}
