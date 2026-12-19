//go:build linux

package executor

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// THE SCRIPT'S END STOPS A TURN'S BEAT LEFT RUNNING, under the box's sh and
// under busybox's (Alpine's), its applets alone on PATH ([endShells]): once
// the harness is over, a beat the last note's turn started (the note helper's
// hook-beat, the box's build) is told to stop, makes no try after it, removes
// its file and exits by itself, so no try is kept after the run. Another box's
// beat under the id this box's file names (a Direct box shares its host's ids)
// is left running, as is a beat of this box's under a nonce its file does not
// name.
//
// Mutations: a script that leaves the beat running; one that reads /proc's
// command line as it stands, its words run together; one that takes any beat
// for this box's, by its path or its nonce alone.
func TestTheScriptsEndStopsATurnsBeatLeftRunning(t *testing.T) {
	t.Parallel()
	for name, argv := range endShells() {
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
			copyMark(t, other.HoldBeat(), stale.HoldBeat())
			again := museScriptHome(t, nil)
			againExited, againTries := startedBeat(t, again)
			if err := os.WriteFile(again.HoldBeat(), []byte(markedPID(t, again.HoldBeat())+" 0123456789abcdef\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, box := range []Paths{p, stale, again} {
				runEnd(t, sh, env, box)
			}
			if _, err := os.Stat(p.HoldBeat()); !os.IsNotExist(err) {
				t.Fatalf("the beat's file stands once the script ended it: %v", err)
			}
			if err := <-exited; err != nil {
				t.Errorf("the beat ended %v, want an exit of its own on being told", err)
			}
			// A told beat tries no more, so a try after the scripts' ends is
			// a beat left running.
			for name, beat := range map[string]struct {
				exited <-chan error
				tries  <-chan struct{}
			}{"another box's": {otherExited, otherTries}, "this box's under another nonce": {againExited, againTries}} {
				for len(beat.tries) > 0 {
					<-beat.tries
				}
				select {
				case err := <-beat.exited:
					t.Fatalf("%s beat ended (%v) by this box's script", name, err)
				case <-beat.tries:
				}
			}
		})
	}
}

// endShells is every shell a script's end runs under: the box's sh, and
// busybox's (Alpine's), its applets alone on PATH; and busybox's with a grep
// reading a line to its first NUL (its fixed-string match), which guards
// against a grep coming back into the end, where /proc's NULs would hide the
// words after the first.
func endShells() map[string]func(t *testing.T) ([]string, []string) {
	return map[string]func(t *testing.T) ([]string, []string){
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
	}
}

// runEnd runs the script's end of the box p is of ([holdStops]) under sh, env
// added to the case's.
func runEnd(t *testing.T, sh, env []string, p Paths) {
	t.Helper()
	cmd := exec.Command(sh[0], append(sh[1:], "-c", holdStops(p))...) //nolint:gosec // the script under test
	cmd.Env = append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Logf("the script's end: %v\n%s", err, out)
	}
}

// copyMark writes the mark at from to to: a mark of to's box left by a process
// killed hard whose id from's took again, its nonce from's too, so only the
// path tells them apart.
func copyMark(t *testing.T, from, to string) {
	t.Helper()
	raw, err := os.ReadFile(from) //nolint:gosec // the case's own file
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// markedPID is the process id the mark at path names, its first word.
func markedPID(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // the case's own file
	if err != nil {
		t.Fatal(err)
	}
	pid, _, ok := strings.Cut(string(raw), " ")
	if !ok {
		t.Fatalf("the mark %s holds %q, want an id and a nonce", path, raw)
	}
	return pid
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

// boxHelper is the box's build of the note helper, written to run here by
// [writeHostProgram]: written by this process, a fork of a parallel case could
// hold it open for writing as it runs (text file busy).
func boxHelper(t *testing.T) string {
	t.Helper()
	build, err := noteHelperBinary(linuxBuild(runtime.GOARCH))
	if err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(t.TempDir(), "notehelper")
	writeHostProgram(t, helper, build, 0o700)
	return helper
}

// startedBeat is a turn's beat in the box p is of, the box's build of the note
// helper's hook-beat, running beside an engine that holds it, once it has
// tried once, its file naming it: its exit, once it has one, and each try it
// makes after that first.
func startedBeat(t *testing.T, p Paths) (exited <-chan error, tries <-chan struct{}) {
	t.Helper()
	helper := boxHelper(t)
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
	sum := sha256.Sum256([]byte(p.HoldBeat()))
	nonce := hex.EncodeToString(sum[:8])
	beat := exec.Command(helper, "-adapter", "hook-beat", "-hold-file", p.HoldURL(), "-tries", p.HoldTries(), //nolint:gosec // the build above
		"-said", "2", "-beat", p.HoldBeat(), "-beat-nonce", nonce)
	if err := beat.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- beat.Wait() }()
	t.Cleanup(func() { _ = beat.Process.Kill() })
	if err := os.WriteFile(p.HoldBeat(), []byte(strconv.Itoa(beat.Process.Pid)+" "+nonce+"\n"), 0o600); err != nil {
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

// THE SCRIPT'S END AND THE NEXT JOB'S CLEAR END A STOP HOOK LEFT ASKING: a hook
// whose harness is gone (the note helper's grok-hook, the box's build) is
// answered 404 once the engine forgot the run, an `end`, and would mark the
// run ended in the work directory, by then the next job's, whose watch would
// end that job's harness, a run the engine never ended. So the script's end,
// under each of [endShells], and the next job's clear end it first: it marks
// nothing, and leaves the next job's own ask's mark, and that job's watch
// holds its harness. Another box's hook under the id this
// box's file names (a Direct box shares its host's ids) is left asking.
//
// Mutations: the hook left asking, at the end or the clear; any hook taken for
// this box's.
func TestTheScriptsEndAndTheNextJobsClearEndAStopHookLeftAsking(t *testing.T) {
	t.Parallel()
	// Each way a box ends what its harness left: the box's paths, and the end.
	endings := map[string]func(t *testing.T) (Paths, func()){"the next job's clear": func(t *testing.T) (Paths, func()) {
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
		return p, func() {
			if err := NewGrok().ClearArtifacts(t.Context(), box); err != nil {
				t.Fatalf("ClearArtifacts: %v", err)
			}
		}
	}}
	for name, argv := range endShells() {
		endings["the script's end, "+name] = func(t *testing.T) (Paths, func()) {
			sh, env := argv(t)
			p := museScriptHome(t, nil)
			return p, func() { runEnd(t, sh, env, p) }
		}
	}
	for name, ending := range endings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, end := ending(t)
			exited, _, forget := startedHook(t, p)
			// Another box's hook, its id in a file of this box's left by a
			// hook killed hard whose id the other box's took again.
			other := museScriptHome(t, nil)
			otherExited, otherAsks, _ := startedHook(t, other)
			stale := museScriptHome(t, nil)
			copyMark(t, other.HoldAsking(), stale.HoldAsking())
			end()
			runEnd(t, []string{prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")},
				nil, stale)
			// The next job's own Stop hook asks, and the engine has forgotten
			// the left hook's run.
			next := strconv.Itoa(os.Getpid()) + " " + askingNonce(p) + "\n"
			if err := os.WriteFile(p.HoldAsking(), []byte(next), 0o600); err != nil {
				t.Fatal(err)
			}
			forget()
			if err := <-exited; err != nil {
				t.Errorf("the left hook ended %v, want an exit of its own on being told", err)
			}
			if raw, err := os.ReadFile(p.HoldEnded()); !os.IsNotExist(err) {
				t.Errorf("the left hook marked the next job's run ended (%q, %v)", raw, err)
			}
			if raw, err := os.ReadFile(p.HoldAsking()); err != nil || string(raw) != next {
				t.Errorf("the next job's ask's mark reads %q (%v), want %q", raw, err, next)
			}
			if over := strings.TrimSpace(string(runSh(t, "s=s\ngrokagents() { :; }; grokturn() { :; }\nif "+grokOver(p)+
				"; then echo over; else echo held; fi"))); over != "held" {
				t.Errorf("the next job's watch says its harness is %s, want held", over)
			}
			// An ended hook asks no more, so an ask after the ends is the
			// other box's hook left asking.
			for len(otherAsks) > 0 {
				<-otherAsks
			}
			select {
			case err := <-otherExited:
				t.Fatalf("another box's hook ended (%v) by this box's end", err)
			case <-otherAsks:
			}
		})
	}
}

// startedHook is a Stop hook left asking in the box p is of, its harness gone:
// the box's build of the note helper's grok-hook, wired as a Grok run's
// ([hookHoldArgs]), beside an engine that holds it until forget is called and
// then answers 404 for the forgotten run, once it has asked once, its mark
// naming it: its exit, once it has one, and each ask it makes after that
// first.
func startedHook(t *testing.T, p Paths) (exited <-chan error, asks <-chan struct{}, forget func()) {
	t.Helper()
	helper := boxHelper(t)
	var forgot atomic.Bool
	asked := make(chan struct{}, 256)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		asked <- struct{}{}
		if forgot.Load() {
			w.Header().Set("X-Crewlet-Engine", "1") // the engine's own 404, never a gateway's
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"do":"hold","wait_seconds":1}`)
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	config, thread := filepath.Join(dir, "take.json"), filepath.Join(dir, "thread")
	for path, body := range map[string]string{p.HoldURL(): srv.URL, config: "{}", thread: "s"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	hook := exec.Command(helper, append([]string{"-adapter", "grok-hook", "-config", config, "-thread-file", thread}, //nolint:gosec // the build above
		hookHoldArgs(p, true)...)...)
	hook.Stdin = strings.NewReader(`{"hook_event_name":"Stop","session_id":"s","reason":"end_turn","backgroundTasks":[]}`)
	if err := hook.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- hook.Wait() }()
	t.Cleanup(func() { _ = hook.Process.Kill() })
	<-asked
	if pid := markedPID(t, p.HoldAsking()); pid != strconv.Itoa(hook.Process.Pid) {
		t.Fatalf("the hook's mark names %s, want its own id %d", pid, hook.Process.Pid)
	}
	return done, asked, func() { forgot.Store(true) }
}
