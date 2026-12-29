package engine

import (
	"context"
	"log/slog"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// heldTaker is a take in the middle of a copy the store cannot cut: it returns
// once released, whatever its context says, and then says the context ended.
type heldTaker struct{ began, release chan struct{} }

func (h heldTaker) Take(ctx context.Context) (statelog.Manifest, error) {
	close(h.began)
	<-h.release
	return statelog.Manifest{}, ctx.Err()
}

// A STOP WAITS FOR A DATABASE'S COPY LAST, a snapshot's or a scheduled backup's.
// The wait is as long as the copy, so a node may be killed in it, and what had
// not gone by then is lost: the sign-ins yet to publish, the MCP servers'
// reaping. The backends stay up for the copy, and the wait says so in the log. A
// boot that failed before its core was published waits for it too, with no core
// to reach the loop through. The schedule hears of the stop as it begins, so its
// copy ends beside everything else rather than after it.
//
// NOT PARALLEL: it swaps the process-wide logger. Mutations, each red: join
// neither loop, join them first, and cancel the schedule where it is joined.
func TestATeardownWaitsForACopyLast(t *testing.T) {
	const ran, failed, backedUp = "a snapshot's, on a node that ran",
		"a snapshot's, on a boot that failed before its core was published", "a scheduled backup's"
	for _, name := range []string{ran, failed, backedUp} {
		booted := name != failed
		t.Run(name, func(t *testing.T) {
			logs := &stopLineBuffer{}
			logging.Configure(slog.LevelInfo, logging.FormatJSON, logs)
			t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
			synctest.Test(t, func(t *testing.T) {
				var mu sync.Mutex
				var ended []string
				end := func(what string) func() {
					return func() {
						mu.Lock()
						defer mu.Unlock()
						ended = append(ended, what)
					}
				}
				so := func() []string {
					mu.Lock()
					defer mu.Unlock()
					return slices.Clone(ended)
				}
				run, stop := context.WithCancel(t.Context())
				s := &stateLog{run: run, stop: stop, snapshotNudge: make(chan struct{}, 1)}
				e := &Engine{ownsBackends: true,
					backends:      &Backends{stopServer: end("the broker")},
					stopAuthTrail: end("the sign-ins"),
					stopDataView:  end("the data nodes' watch"),
				}
				if booted {
					e.core.Store(&core{log: s})
				} else {
					stop()
				}
				taker := heldTaker{began: make(chan struct{}), release: make(chan struct{})}
				told := make(chan struct{})
				if name == backedUp {
					e.startBackupLoop(t.Context(), func(ctx context.Context) time.Duration {
						close(taker.began)
						<-ctx.Done()
						close(told)
						<-taker.release
						return 0
					})
				} else {
					close(told)
					e.storeCopies.Go(func() {
						e.snapshotLoop(s, taker, t.TempDir(), snapshotWaitsFor(time.Hour))
					})
				}
				switch name {
				case ran, backedUp:
					<-taker.began
				case failed:
					// The loop of a stopped log takes nothing more, so the copy
					// under way is one of its own.
					e.storeCopies.Go(func() { <-taker.release })
				}
				go func() {
					e.teardown(context.Background())
					end("the teardown")()
				}()

				synctest.Wait()
				before := []string{"the sign-ins", "the data nodes' watch"}
				if got := so(); !slices.Equal(got, before) {
					t.Errorf("with a copy still running, what has ended is %q, want %q", got, before)
				}
				select {
				case <-told:
				default:
					t.Error("the schedule was not told of the stop while its copy ran")
				}
				time.Sleep(2*store.CloseWaitReport + time.Second) // the bubble's clock
				synctest.Wait()
				waited := 0
				for _, record := range logs.records(t) {
					if record["msg"] == "store_copy_stop_waiting" {
						waited++
					}
				}
				if waited != 2 {
					t.Errorf("a wait of two reports wrote %d store_copy_stop_waiting lines, want 2", waited)
				}
				close(taker.release)
				synctest.Wait()
				if got, want := so(), append(before, "the broker", "the teardown"); !slices.Equal(got, want) {
					t.Errorf("once the copy ended, what has ended is %q, want %q", got, want)
				}
				// A take the stop cut is no failed snapshot.
				if held := s.snapshot.Load(); held != nil {
					t.Errorf("the take the stop cut was recorded as %+v, want nothing", held)
				}
				for _, record := range logs.records(t) {
					if record["msg"] == "statelog_snapshot_failed" {
						t.Errorf("the take the stop cut was logged as a fault: %v", record)
					}
				}
			})
		})
	}
}

// heldRegister is a register whose listing, the first thing a take asks, does
// not return until released, whatever its context says.
type heldRegister struct {
	fleetRegister
	asked, release chan struct{}
	answered       atomic.Bool
}

func (h *heldRegister) hold() error {
	close(h.asked)
	<-h.release
	h.answered.Store(true)
	return context.Canceled
}

func (h *heldRegister) Positions(context.Context) ([]coord.NodePositions, error) {
	return nil, h.hold()
}

func (h *heldRegister) ReadablePositions(context.Context) ([]coord.NodePositions, []string, error) {
	return nil, nil, h.hold()
}

// THE STATE LOG'S STOP DOES NOT WAIT FOR ITS SNAPSHOT LOOP, which would put the
// copy's whole length ahead of everything the teardown does after it.
func TestAStateLogsStopLeavesItsSnapshotToTheTeardown(t *testing.T) {
	t.Parallel()
	node := bootDirectoryNode(t, nil)
	booted := node.core.Load().log
	// An engine of its own on the node's backends: the node's holds the loop its
	// boot started too, which runs until the node stops, after this test.
	e := &Engine{backends: node.backends}
	register := &heldRegister{fleetRegister: booted.fleet,
		asked: make(chan struct{}), release: make(chan struct{})}
	run, stop := context.WithCancel(t.Context())
	s := &stateLog{nodeID: booted.nodeID, db: booted.db, logs: booted.logs, fleet: register,
		run: run, stop: stop, snapshotNudge: make(chan struct{}, 1), heartbeatNudge: make(chan struct{}, 1)}
	boot := *node.boot
	boot.Store.SnapshotDir = t.TempDir()
	release := sync.OnceFunc(func() { close(register.release) })
	within := func(done <-chan struct{}, otherwise string) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(time.Minute): //fixedwait:liveness
			t.Fatal(otherwise)
		}
	}
	// Before the booted node's own stop closes the backends this loop reads.
	t.Cleanup(func() { stop(); release() })
	e.startSnapshots(t.Context(), &boot, s)
	within(register.asked, "the snapshot loop began no take")

	// The half of [stateLog.Stop] that waits; the logs are the booted node's.
	stop()
	stopped := make(chan struct{})
	go func() { defer close(stopped); s.done.Wait() }()
	within(stopped, "the state log's stop waits for a take still under way")

	// The teardown's wait does. Late only so that a wait that does not is seen
	// to return first; one that does passes however long this takes.
	time.AfterFunc(100*time.Millisecond, release) //fixedwait:liveness
	joined := make(chan struct{})
	go func() { defer close(joined); e.waitCopies(context.Background()) }()
	within(joined, "the teardown's wait did not end with the take")
	if !register.answered.Load() {
		t.Error("the teardown's wait returned with the take still under way")
	}
}
