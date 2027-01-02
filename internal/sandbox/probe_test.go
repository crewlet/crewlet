package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// scriptedRuntime writes an executable named name in a fresh directory that runs
// script, and answers its path — written where no fork can hold it open
// ([writeExecutable]), since the probe execs it at once.
func scriptedRuntime(t *testing.T, name, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	writeExecutable(t, path, "#!/bin/sh\n"+script+"\n")
	return path
}

// THE CONTAINER CELL IS READY WHEN ITS DAEMON ANSWERS, and not otherwise: a
// runtime on PATH whose daemon is down launches no box, and one that hangs is
// cut off at the probe's budget rather than holding the probe. Each refusal
// names what to do, in words the node's status record carries whole.
//
// THE HUNG DAEMON SLEEPS TEN MINUTES, far past the minute the case waits, so
// the probe answers only by ending its read at its budget, which its detail
// names; no bound on the machine's clock decides it.
//
// Mutations, each red: report ready on a resolved binary alone, or where the
// runtime failed; say what it printed rather than why; wait on a hung daemon past
// the budget; leave runtime_env out of the fix.
func TestTheContainerCellIsReadyWhenItsDaemonAnswers(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		script string
		ready  bool
		detail string
		budget time.Duration
	}{
		"a daemon that answers": {script: `echo 24.0.7`, ready: true, detail: "Docker 24.0.7", budget: 5 * time.Second},
		"a daemon that is down": {script: `echo "Cannot connect to the Docker daemon" >&2; exit 1`, detail: "Cannot connect to the Docker daemon", budget: 5 * time.Second},
		"a runtime that failed": {script: `echo 24.0.7; echo "permission denied" >&2; exit 1`, detail: "permission denied", budget: 5 * time.Second},
		"a daemon that never answers": {script: `exec sleep 600`, detail: "did not answer a version read within 200ms",
			budget: 200 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := scriptedRuntime(t, "docker", tc.script)
			probed := make(chan CellProbe, 1)
			go func() { probed <- probeRuntime(t.Context(), containerCLI{path: path}, tc.budget) }()
			var got CellProbe
			select {
			case got = <-probed:
			case <-time.After(time.Minute): //fixedwait:liveness
				t.Fatal("the probe is still held by a daemon that has not answered; want its read ended at the budget")
			}
			if got.Ready != tc.ready || !strings.Contains(got.Detail, tc.detail) {
				t.Fatalf("probe = %+v, want ready %v saying %q", got, tc.ready, tc.detail)
			}
			if !tc.ready && (!strings.Contains(got.Fix, "providers.sandbox.local.runtime_env") ||
				len(got.Fix) > coord.MaxModelSaidBytes) {
				t.Errorf("fix = %q, want it to name runtime_env within %d bytes", got.Fix, coord.MaxModelSaidBytes)
			}
		})
	}
}

// A RUNTIME THAT IS NOT INSTALLED IS NOT READY, AND READY ONCE IT IS, and a cell is asked about
// through the runtime that its boxes are made through: never through another one, installed since,
// that a cell built now would take.
//
// Mutations, each red: look for the runtime anew although the cell has one; go by the one that was
// there as the cell was built.
func TestACellIsAskedThroughTheRuntimeItsBoxesAreMadeThrough(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	cell, err := NewLocal(LocalOptions{Placement: Container, Image: "img", StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, of := range []Provider{nil, cell} {
		if got := ProbeContainer(t.Context(), of, "", nil, nil); got.Ready || !strings.HasPrefix(got.Fix, "Install Docker") {
			t.Fatalf("with no runtime the cell %v is said to be %+v, want not ready, saying to install one", of, got)
		}
	}
	for _, name := range []string{"podman", "docker"} {
		writeExecutable(t, filepath.Join(bin, name), "#!/bin/sh\necho "+name+"-answers\n")
		if got := ProbeContainer(t.Context(), cell, "", nil, nil); !got.Ready || !strings.Contains(got.Detail, "podman-answers") {
			t.Errorf("with %s installed the cell is said to be %+v, want ready, as podman answers", name, got)
		}
	}
	if got := ProbeContainer(t.Context(), nil, "", nil, nil); !got.Ready || !strings.Contains(got.Detail, "docker-answers") {
		t.Errorf("a cell built now is said to be %+v, want ready, as docker answers", got)
	}
}

// THE PROBE ASKS THE RUNTIME AS THE CELL'S BACKEND DOES, with the runtime's own
// settings and what the operator declared for it: a daemon that a declared variable
// alone reaches is as ready as a box there starts. Nothing else of the engine's
// environment, which holds its secrets, reaches the runtime.
//
// Mutations, each red: start it as os/exec does with no environment set; leave out
// what is declared.
func TestTheProbeAsksTheRuntimeAsItsBackendDoes(t *testing.T) {
	docker := scriptedRuntime(t, "docker", `echo "at $DOCKER_HOST with $DECLARED_FOR_IT and ${CREWLET_TEST_KEY-no key}"`)
	t.Setenv("PATH", filepath.Dir(docker))
	t.Setenv("CREWLET_TEST_KEY", "a-key-of-the-engine's")
	t.Setenv("DOCKER_HOST", "tcp://docker.example.com:2376")
	got := ProbeContainer(t.Context(), nil, "docker", map[string]string{"DECLARED_FOR_IT": "a role"}, nil)
	if want := "Docker at tcp://docker.example.com:2376 with a role and no key"; !got.Ready || got.Detail != want {
		t.Fatalf("probe = %+v, want ready, saying %q", got, want)
	}
}

// THE DIRECT CELL IS READY WHERE ITS BOX ROOT CAN BE WRITTEN, and not where it
// cannot.
func TestTheDirectCellNeedsAWritableBoxRoot(t *testing.T) {
	t.Parallel()
	if got := ProbeDirect(t.TempDir(), nil); !got.Ready {
		t.Fatalf("probe of a writable state dir = %+v, want ready", got)
	}
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// A state dir that is a FILE: its box root cannot be made under it.
	if got := ProbeDirect(blocked, nil); got.Ready || got.Fix == "" {
		t.Fatalf("probe of an unwritable state dir = %+v, want not ready with a fix", got)
	}
}
