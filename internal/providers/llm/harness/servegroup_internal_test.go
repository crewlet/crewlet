package harness

import (
	"errors"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/procgroup"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/childrun"
)

// A SERVER WHOSE GROUP CANNOT BE READ IS STILL STOPPED. A server never exits
// on its own, and this one ignores SIGTERM, as does the helper it started in
// its group. With the kernel's record of the group unreadable, both of stop's
// group signals are withheld; the leader's own handle still reaches the
// server, so stop returns, as the run's teardown that calls it must.
//
// Mutation: send nothing where the group signal was withheld, and stop waits
// on the server for ever.
func TestAServerWhoseGroupCannotBeReadIsStillStopped(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "helper.pid")
	extra := map[string]string{"FAKE_STUBBORN": "1", "FAKE_PIDFILE": pidFile}
	p := fakeProvider(t, extra, nil)
	var leader atomic.Pointer[exec.Cmd]
	p.hooks = &runHooks{Hooks: childrun.Hooks{
		Starting: func(cmd *exec.Cmd) { leader.Store(cmd) },
		Current: func(procgroup.Leader) (bool, error) {
			return false, errors.New("the process table could not be read")
		},
	}}
	srv, err := startServer(t.Context(), p, []string{"-test.run=TestFakeHarness"}, t.TempDir(),
		fakeRunEnv(extra), witnessGrace, nil, nil)
	if err != nil {
		t.Fatalf("startServer: %v", err)
	}
	helper := awaitPidFile(t, pidFile)
	t.Cleanup(func() {
		_ = leader.Load().Process.Kill()
		reapTree(helper)
	})

	stopped := make(chan struct{})
	go func() {
		srv.stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(30 * time.Second): //fixedwait:liveness
		t.Fatal("stop never returned for a server whose group could not be read")
	}
}
