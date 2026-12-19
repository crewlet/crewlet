//go:build linux

package executor

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// THE SCRIPT'S END STOPS A TURN'S BEAT LEFT RUNNING, under the box's sh and
// under busybox's (Alpine's), its applets alone on PATH, its grep's too or one
// reading a line to its first NUL (busybox's fixed-string match): once the
// harness is over, a beat the last note's turn started (the note helper's
// hook-beat, the box's build) is told to stop, makes no try after it, removes
// its file and exits by itself, so no try is kept after the run. Another box's
// beat under the id this box's file names (a Direct box shares its host's ids)
// is left running.
//
// Mutations: a script that leaves the beat running; one that reads /proc's
// command line as it stands, its words run together; one that takes any beat
// for this box's.
func TestTheScriptsEndStopsATurnsBeatLeftRunning(t *testing.T) {
	t.Parallel()
	for name, argv := range map[string]func(t *testing.T) ([]string, []string){
		"sh": func(t *testing.T) ([]string, []string) {
			return []string{prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")}, nil
		},
		"busybox": busyboxApplets,
		"busybox, its grep reading to a NUL": func(t *testing.T) ([]string, []string) {
			sh, env := busyboxApplets(t)
			grep := filepath.Join(strings.TrimPrefix(env[0], "PATH="), "grep")
			script := "#!" + sh[0] + " sh\nexec " + shellword.Quote(sh[0]) + " grep -F \"$@\"\n"
			if err := os.Remove(grep); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(grep, []byte(script), 0o700); err != nil { //nolint:gosec // the stand-in run here
				t.Fatal(err)
			}
			return sh, env
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sh, env := argv(t)
			p := museScriptHome(t, nil)
			exited, _ := startedBeat(t, p)
			// Another box's beat, its id in a file of this box's left by a
			// beat killed hard whose id the other box's took again.
			other := museScriptHome(t, nil)
			otherExited, otherTries := startedBeat(t, other)
			stale := museScriptHome(t, nil)
			raw, err := os.ReadFile(other.HoldBeat())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(stale.HoldBeat(), raw, 0o600); err != nil {
				t.Fatal(err)
			}
			for _, box := range []Paths{p, stale} {
				cmd := exec.Command(sh[0], append(sh[1:], "-c", holdBeatStop(box))...) //nolint:gosec // the script under test
				cmd.Env = append(os.Environ(), env...)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Logf("the script's end: %v\n%s", err, out)
				}
			}
			if _, err := os.Stat(p.HoldBeat()); !os.IsNotExist(err) {
				t.Fatalf("the beat's file stands once the script ended it: %v", err)
			}
			if err := <-exited; err != nil {
				t.Errorf("the beat ended %v, want an exit of its own on being told", err)
			}
			// A told beat tries no more, so a try after the scripts' ends is
			// the other box's beat left running.
			for len(otherTries) > 0 {
				<-otherTries
			}
			select {
			case err := <-otherExited:
				t.Fatalf("another box's beat ended (%v) by this box's script", err)
			case <-otherTries:
			}
		})
	}
}

// busyboxApplets is busybox's sh, and the environment that runs its applets
// alone for every program a script's end runs: a busybox that does not prefer
// its applets would run the PATH's.
func busyboxApplets(t *testing.T) (sh, env []string) {
	t.Helper()
	bb := prereqtest.OnPath(t, "busybox", "Alpine's boxes run their scripts under it", "install busybox, as ci.yml does")
	bin := t.TempDir()
	for _, applet := range []string{"cat", "grep", "tr", "ps", "kill", "sleep", "rm"} {
		if err := os.Symlink(bb, filepath.Join(bin, applet)); err != nil {
			t.Fatal(err)
		}
	}
	return []string{bb, "sh"}, []string{"PATH=" + bin}
}

// startedBeat is a turn's beat in the box p is of, the box's build of the note
// helper's hook-beat, running beside an engine that holds it, once it has
// tried once, its file naming it: its exit, once it has one, and each try it
// makes after that first.
func startedBeat(t *testing.T, p Paths) (exited <-chan error, tries <-chan struct{}) {
	t.Helper()
	build, err := noteHelperBinary(linuxBuild(runtime.GOARCH))
	if err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(t.TempDir(), "notehelper")
	if err := os.WriteFile(helper, build, 0o700); err != nil { //nolint:gosec // the box's own build, run here
		t.Fatal(err)
	}
	beats := make(chan struct{}, 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		beats <- struct{}{}
		_, _ = io.WriteString(w, `{"do":"hold","wait_seconds":1}`)
	}))
	t.Cleanup(srv.Close)
	if err := os.WriteFile(p.HoldURL(), []byte(srv.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	beat := exec.Command(helper, "-adapter", "hook-beat", "-hold-file", p.HoldURL(), "-tries", p.HoldTries(), //nolint:gosec // the build above
		"-said", "2", "-beat", p.HoldBeat())
	if err := beat.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- beat.Wait() }()
	t.Cleanup(func() { _ = beat.Process.Kill() })
	if err := os.WriteFile(p.HoldBeat(), []byte(strconv.Itoa(beat.Process.Pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	<-beats
	return done, beats
}

// THE NEXT JOB'S CLEAR ENDS A TURN'S BEAT LEFT RUNNING, whatever runner the box
// is cleared for: a beat the run's script did not end (the script killed, or a
// box whose /proc and ps could not name it) would write its tries into the
// next job's work directory for up to five minutes, so the clear ends it,
// waiting for its last try, before it removes the run's files.
//
// Mutation: a clear that only removes the beat's file.
func TestTheNextJobsClearEndsATurnsBeatLeftRunning(t *testing.T) {
	t.Parallel()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { box.Close(t.Context()) })
	p := PathsFor(box)
	if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	exited, tries := startedBeat(t, p)
	if err := NewOpenCode().ClearArtifacts(t.Context(), box); err != nil {
		t.Fatalf("ClearArtifacts: %v", err)
	}
	// Every try the beat made before its end landed before the clear returned.
	for len(tries) > 0 {
		<-tries
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Errorf("the beat ended %v, want an exit of its own on being told", err)
		}
	case <-tries:
		t.Fatal("the beat tried again once the next job's clear had returned")
	}
}
