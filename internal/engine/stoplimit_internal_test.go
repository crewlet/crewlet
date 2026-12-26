package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// stopChildEnv makes this test binary the CHILD of [TestAStopThatHangsEndsTheProcess]: one
// stop, in a process of its own because the exit under test ends the one it runs in. Its
// value is the case.
const stopChildEnv = "CREWLET_ENGINE_TEST_STOP"

// The stops a child makes.
const (
	stopEnds         = "nothing"
	stopHangs        = "a step of the teardown"
	stopHangsBefore  = "a step before the teardown"
	stopHangsAfter   = "a step after a copy"
	stopAwaitsLoop   = "nothing, and it waits for a copy"
	stopAwaitsReader = "nothing, and the store's close waits for a copy"
)

// copyOver is what a child says on stderr as its copy ends.
const copyOver = "the copy is over"

// A STOP THAT HANGS ENDS THE PROCESS, [stopLimit] after it had nothing left to wait for, and
// says on stderr where it hangs. Ordered from another node, a stop has nobody beside it to kill
// it, and the node would be neither up nor down. A copy of a database is not such a hang: nothing
// can cut one, so the limit runs from its end, whichever step waits for it. And a stop that is
// over is ended by nothing.
//
// Mutations, each red: arm no limit in the teardown, or none in [Engine.Closing]; count the copy
// the teardown joins, or the one the store's close waits for; leave the limit armed at the end;
// arm it a second time, or once the stop is over.
func TestAStopThatHangsEndsTheProcess(t *testing.T) {
	if hangs := os.Getenv(stopChildEnv); hangs != "" {
		runStopChild(t, hangs)
		return
	}
	t.Parallel()
	for hangs, ends := range map[string]bool{
		stopEnds: false, stopAwaitsLoop: false, stopAwaitsReader: false,
		stopHangs: true, stopHangsBefore: true, stopHangsAfter: true,
	} {
		t.Run(hangs, func(t *testing.T) {
			t.Parallel()
			code, stderr := rerun(t, "TestAStopThatHangsEndsTheProcess", stopChildEnv+"="+hangs)
			if !ends {
				if code != 0 {
					t.Fatalf("a stop in which %s hangs exited %d; stderr:\n%s", hangs, code, stderr)
				}
				return
			}
			if code != seat.WatchdogExitCode {
				t.Fatalf("a stop in which %s hangs exited %d, want %d; stderr:\n%s", hangs, code,
					seat.WatchdogExitCode, stderr)
			}
			notice := strings.Index(stderr, "crewlet: the node's stop hangs: it isn't over 151s after "+
				"it had nothing left to wait for, past the 150s it may take; ending the process (code 75)")
			if notice < 0 {
				t.Fatalf("a stop that hangs doesn't say so as it is ended; stderr:\n%s", stderr)
			}
			if !strings.Contains(stderr[notice:], "engine.stepThatHangs(") {
				t.Errorf("the notice isn't followed by the step that hangs; stderr:\n%s", stderr)
			}
			if copied := strings.Index(stderr, copyOver); hangs == stopHangsAfter && (copied < 0 || copied > notice) {
				t.Errorf("the stop was ended while its copy went on; stderr:\n%s", stderr)
			}
		})
	}
}

// stepThatHangs is a step of a stop that never ends.
func stepThatHangs() { <-make(chan struct{}) }

// runStopChild is one stop, on a clock that passes at once whatever time nothing happens in.
func runStopChild(t *testing.T, hangs string) {
	synctest.Test(t, func(t *testing.T) {
		const copying = 10 * stopSteps // far past the limit
		ctx := context.WithoutCancel(t.Context())
		e := &Engine{ownsBackends: true, backends: &Backends{}}
		over := func() { fmt.Fprintln(os.Stderr, copyOver) }
		switch hangs {
		case stopEnds:
			e.Closing(ctx) // as the binary's own stop does, before the teardown says it too
		case stopHangs:
			e.stopAuthTrail = stepThatHangs
		case stopHangsBefore:
			e.Closing(ctx)
			stepThatHangs()
		case stopHangsAfter:
			e.backends.stopServer = stepThatHangs
			e.storeCopies.Go(func() { time.Sleep(copying); over() })
		case stopAwaitsLoop:
			e.storeCopies.Go(func() { time.Sleep(copying) })
		case stopAwaitsReader:
			hold, dir := storetest.NewCopyHold(), t.TempDir()
			node, _ := storetest.OpenEstate(t, filepath.Join(dir, "node.db"),
				store.Options{WrapDriver: hold.Wrap}, 1)
			e.backends.Store = node
			replicated, err := node.ReplicatedDB()
			if err != nil {
				t.Fatal(err)
			}
			hold.Arm()
			go func() { _, _ = replicated.Backup(ctx, filepath.Join(dir, "copy.db")) }()
			if held := hold.Wait(1, storetest.CopyHoldWait); held != 1 {
				t.Fatalf("%d copies are held at their VACUUM INTO, want one", held)
			}
			time.AfterFunc(copying, func() { hold.Release(nil) })
		default:
			t.Fatalf("no such stop: %q", hangs)
		}
		e.teardown(ctx)
		e.Closing(ctx) // one that comes late, which nothing follows
		time.Sleep(copying)
	})
}
