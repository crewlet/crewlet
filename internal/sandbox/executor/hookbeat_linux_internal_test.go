//go:build linux

package executor

import (
	"bytes"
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
	"sync"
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
// is left running, as is a beat of this box's while its file names another
// nonce, the beat held in a try meanwhile, which it then goes on from.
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
			exited, _, _ := startedBeat(t, p, false)
			// Another box's beat, its id in a file of this box's left by a
			// beat killed hard whose id the other box's took again.
			other := museScriptHome(t, nil)
			otherExited, otherTries, _ := startedBeat(t, other, false)
			stale := museScriptHome(t, nil)
			copyMark(t, other.HoldBeat(), stale.HoldBeat())
			// A beat of this box's held in its try, which checks no mark,
			// while its file names another nonce.
			again := museScriptHome(t, nil)
			againExited, againTries, release := startedBeat(t, again, true)
			own, err := os.ReadFile(again.HoldBeat())
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(again.HoldBeat(), []byte(markedPID(t, again.HoldBeat())+" 0123456789abcdef\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, box := range []Paths{p, stale, again} {
				runEnd(t, sh, env, box)
			}
			if err = os.WriteFile(again.HoldBeat(), own, 0o600); err != nil {
				t.Fatal(err)
			}
			release()
			if _, err := os.Stat(p.HoldBeat()); !os.IsNotExist(err) {
				t.Fatalf("the beat's file stands once the script ended it: %v", err)
			}
			if e := <-exited; e.err != nil {
				t.Errorf("the beat ended %v, want an exit of its own on being told", e.err)
			}
			// A told beat tries no more, so a try after the scripts' ends is
			// a beat left running.
			for name, beat := range map[string]struct {
				exited <-chan leftEnd
				tries  <-chan struct{}
			}{"another box's": {otherExited, otherTries}, "this box's under another nonce": {againExited, againTries}} {
				for len(beat.tries) > 0 {
					<-beat.tries
				}
				select {
				case e := <-beat.exited:
					t.Fatalf("%s beat ended (%v, %q) by this box's script", name, e.err, e.stderr)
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

// leftEnd is how a process a case left running ended, and all it said on
// stderr.
type leftEnd struct {
	err    error
	stderr string
}

// started starts cmd, its stderr kept: its end, once it has one.
func started(t *testing.T, cmd *exec.Cmd) <-chan leftEnd {
	t.Helper()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan leftEnd, 1)
	go func() {
		err := cmd.Wait()
		done <- leftEnd{err: err, stderr: stderr.String()}
	}()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return done
}

// startedBeat is a turn's beat in the box p is of, the box's build of the note
// helper's hook-beat, its file naming it before its stdin ends, as the hook
// starts one (internal/notehelper's startBeat), running beside an engine that
// holds it, once it has tried once: its end, once it has one, and each try it
// makes after that first. A beat started held is left in its first try until
// release.
func startedBeat(t *testing.T, p Paths, held bool) (exited <-chan leftEnd, tries <-chan struct{}, release func()) {
	t.Helper()
	helper := boxHelper(t)
	beats, answer := make(chan struct{}, 64), make(chan struct{})
	release = sync.OnceFunc(func() { close(answer) })
	if !held {
		release()
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		beats <- struct{}{}
		select {
		case <-answer:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, `{"do":"hold","wait_seconds":1}`)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(release)
	if err := os.WriteFile(p.HoldURL(), []byte(srv.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(p.HoldBeat()))
	nonce := hex.EncodeToString(sum[:8])
	beat := exec.Command(helper, "-adapter", "hook-beat", "-hold-file", p.HoldURL(), "-tries", p.HoldTries(), //nolint:gosec // the build above
		"-said", "2", "-beat", p.HoldBeat(), "-beat-nonce", nonce)
	stdin, marked, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	beat.Stdin = stdin
	exited = started(t, beat)
	_ = stdin.Close()
	if err := os.WriteFile(p.HoldBeat(), []byte(strconv.Itoa(beat.Process.Pid)+" "+nonce+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = marked.Close()
	<-beats
	return exited, beats, release
}

// THE NEXT JOB'S CLEAR ENDS A TURN'S BEAT LEFT RUNNING, whatever runner the box
// is cleared for: a beat the run's script did not end (the script killed, or a
// box whose /proc and ps could not name it) would write its tries into the
// next job's work directory, so the clear ends it, waiting for its last try,
// before it removes the run's files. A beat that outlived its file stops by
// itself and says so, which a told one never does.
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
	exited, tries, _ := startedBeat(t, p, false)
	if _, err := NewOpenCode().ClearArtifacts(t.Context(), box); err != nil {
		t.Fatalf("ClearArtifacts: %v", err)
	}
	// Every try the beat made before its end landed before the clear returned.
	for len(tries) > 0 {
		<-tries
	}
	select {
	case e := <-exited:
		if e.err != nil || strings.Contains(e.stderr, "no longer names this beat") {
			t.Errorf("the beat ended %v saying %q, want an exit of its own on being told, never one on its file "+
				"gone", e.err, e.stderr)
		}
	case <-tries:
		t.Fatal("the beat tried again once the next job's clear had returned")
	}
}

// THE SCRIPT'S END AND THE NEXT JOB'S CLEAR END A STOP HOOK LEFT ASKING: a hook
// whose harness is gone (the note helper's grok-hook, the box's build), told
// `end` once the engine forgot the run, would mark the next job's run ended. So
// the script's end, under each of [endShells], and the next job's clear end
// it, as it asks: it asks no more and says its ask was cancelled, never that
// it stopped itself on its mark gone, as one the clear removed the mark of
// does. The next job's mark stands and its watch holds its harness. Another
// box's hook under the id this box's file names (a Direct box shares its
// host's ids) is left asking.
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
			if _, err := NewGrok().ClearArtifacts(t.Context(), box); err != nil {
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
			exited, asks := startedHook(t, p)
			// Another box's hook, its id in a file of this box's left by a
			// hook killed hard whose id the other box's took again.
			other := museScriptHome(t, nil)
			otherExited, otherAsks := startedHook(t, other)
			stale := museScriptHome(t, nil)
			copyMark(t, other.HoldAsking(), stale.HoldAsking())
			end()
			// Every ask the hook made before its end landed before the end
			// returned, so an ask now is the hook left asking.
			for len(asks) > 0 {
				<-asks
			}
			select {
			case e := <-exited:
				if e.err != nil || !strings.Contains(e.stderr, "context canceled") {
					t.Errorf("the left hook ended %v saying %q, want an exit of its own on being told as it asked "+
						"(context canceled)", e.err, e.stderr)
				}
			case <-asks:
				t.Fatal("the left hook asked again once the end returned")
			}
			runEnd(t, []string{prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")},
				nil, stale)
			// The next job's own Stop hook asks.
			next := strconv.Itoa(os.Getpid()) + " " + askingNonce(p) + "\n"
			if err := os.WriteFile(p.HoldAsking(), []byte(next), 0o600); err != nil {
				t.Fatal(err)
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
			case e := <-otherExited:
				t.Fatalf("another box's hook ended (%v, %q) by this box's end", e.err, e.stderr)
			case <-otherAsks:
			}
		})
	}
}

// startedHook is a Stop hook left asking in the box p is of, its harness gone:
// the box's build of the note helper's grok-hook, wired as a Grok run's
// ([hookHoldArgs]), beside an engine that holds it, once it has asked once,
// its mark naming it: its end, once it has one, and each ask it makes after
// that first.
func startedHook(t *testing.T, p Paths) (exited <-chan leftEnd, asks <-chan struct{}) {
	t.Helper()
	helper := boxHelper(t)
	asked := make(chan struct{}, 256)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		asked <- struct{}{}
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
	exited = started(t, hook)
	<-asked
	if pid := markedPID(t, p.HoldAsking()); pid != strconv.Itoa(hook.Process.Pid) {
		t.Fatalf("the hook's mark names %s, want its own id %d", pid, hook.Process.Pid)
	}
	return exited, asked
}

// THE ARTEFACTS' CLEAR STOPS A BEAT IN A WORK DIRECTORY THE RUN LOCKED: it
// opens the work directory before it reads the marks there ([holdStops]), so
// a run that took its own read or search permission off it still has its beat
// told to stop, rather than outlived by the clear's removal of its mark.
//
// Mutation: open the work directory after holdStops, or not at all.
func TestTheClearStopsABeatInAWorkDirectoryTheRunLocked(t *testing.T) {
	t.Parallel()
	r, box, _ := memoryBox(t)
	p := PathsFor(box)
	if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	exited, _, _ := startedBeat(t, p, false)
	if err := os.Chmod(p.WorkDir(), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(p.WorkDir(), 0o700) })
	if _, err := r.ClearArtifacts(t.Context(), box); err != nil {
		t.Fatalf("ClearArtifacts: %v", err)
	}
	if _, err := os.Lstat(p.HoldBeat()); !os.IsNotExist(err) {
		t.Fatalf("the beat's mark stands after the clear of a locked work directory: %v", err)
	}
	// Outlived rather than told, a beat finds its mark gone once the clear
	// removed it, says so and stops: the clear never stopped it.
	if e := <-exited; e.err != nil || strings.Contains(e.stderr, "no longer names this beat") {
		t.Errorf("the beat ended %v (%q), want an exit of its own on being told", e.err, e.stderr)
	}
}
