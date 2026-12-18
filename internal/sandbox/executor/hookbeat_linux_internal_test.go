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
	"testing"
)

// THE SCRIPT'S END STOPS A TURN'S BEAT LEFT RUNNING: once the harness is over,
// a beat the last note's turn started (the note helper's hook-beat, the
// box's build) is told to stop, makes no try after it, removes its file and
// exits by itself, so no try is kept after the run.
//
// Mutation: a script that leaves the beat running.
func TestTheScriptsEndStopsATurnsBeatLeftRunning(t *testing.T) {
	t.Parallel()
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
	p := museScriptHome(t, nil)
	if err := os.WriteFile(p.HoldURL(), []byte(srv.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	beat := exec.Command(helper, "-adapter", "hook-beat", "-hold-file", p.HoldURL(), "-tries", p.HoldTries(), //nolint:gosec // the build above
		"-said", "2", "-beat", p.HoldBeat())
	if err := beat.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- beat.Wait() }()
	t.Cleanup(func() { _ = beat.Process.Kill() })
	if err := os.WriteFile(p.HoldBeat(), []byte(strconv.Itoa(beat.Process.Pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	<-beats
	runSh(t, holdBeatStop(p))
	if _, err := os.Stat(p.HoldBeat()); !os.IsNotExist(err) {
		t.Fatalf("the beat's file stands once the script ended it: %v", err)
	}
	if err := <-exited; err != nil {
		t.Errorf("the beat ended %v, want an exit of its own on being told", err)
	}
}
