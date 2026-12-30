package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/jetstreamtest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// restoring is one command of a restore onto a cluster, as it runs on one of the servers.
type restoring struct {
	stop  context.CancelFunc
	ended chan struct{}
	err   error // once ended

	mu   sync.Mutex
	said []string
}

// restoresOn runs command, which gets what to call with each line it says; line is called with each too.
func restoresOn(t *testing.T, line func(string), command func(context.Context, func(string)) error) *restoring {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	r := &restoring{stop: stop, ended: make(chan struct{})}
	go func() {
		defer close(r.ended)
		r.err = command(ctx, func(said string) {
			r.mu.Lock()
			r.said = append(r.said, said)
			r.mu.Unlock()
			if line != nil {
				line(said)
			}
		})
	}()
	t.Cleanup(func() { stop(); <-r.ended })
	return r
}

func (r *restoring) hasSaid(part string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Contains(strings.Join(r.said, "\n"), part)
}

// state is what it said, and how it ended where it has.
func (r *restoring) state() string {
	r.mu.Lock()
	said := strings.Join(r.said, " | ")
	r.mu.Unlock()
	select {
	case <-r.ended:
		return fmt.Sprintf("said %q, and ended with %v", said, r.err)
	default:
		return fmt.Sprintf("said %q, and runs", said)
	}
}

// end is how the command ended. One that waits for other servers never does by itself, so what has them stay away fails here by what it said.
func (r *restoring) end(t *testing.T) error {
	t.Helper()
	select {
	case <-r.ended:
		return r.err
	case <-time.After(restoreEnds): //fixedwait:liveness ends a hung command, decides no case
		t.Fatalf("a command of the restore hasn't ended after %s: it %s", restoreEnds, r.state())
		return nil
	}
}

// restoreEnds is far past what a restore of this small company takes, on a machine that runs others beside it too.
const restoreEnds = 4 * time.Minute

func serves(t *testing.T, boot config.Bootstrap, line func(string)) *restoring {
	t.Helper()
	return restoresOn(t, line, func(ctx context.Context, say func(string)) error { return engine.ServeRestore(ctx, &boot, say) })
}

func restores(t *testing.T, boot config.Bootstrap, from string, force bool, line func(string)) *restoring {
	t.Helper()
	return restoresOn(t, line, func(ctx context.Context, say func(string)) error {
		_, err := engine.Restore(ctx, &boot, engine.RestoreOptions{From: from, Force: force, Progress: say})
		return err
	})
}

// restoresUntold is restores, forced, by a server that goes down with the restore done on it and before it tells the others.
func restoresUntold(t *testing.T, boot config.Bootstrap, from string) error {
	t.Helper()
	return restoresOn(t, nil, func(ctx context.Context, say func(string)) error {
		ctx, down := context.WithCancel(ctx)
		defer down()
		_, err := engine.Restore(ctx, &boot, engine.RestoreOptions{From: from, Force: true, Progress: func(line string) {
			say(line)
			if strings.HasPrefix(line, "done here") {
				down()
			}
		}})
		return err
	}).end(t)
}

// A COMPANY ON ONE SERVER GOES ONTO THREE EMBEDDED ONES, or onto none of them. Nothing is written before all three are there, two of
// which would be enough for the broker. One that goes away halfway ends it, and then none of the three starts, two together neither,
// until a forced restore has gone through on all of them. ONE THAT IS DONE ON THE FIRST ALONE, which goes down before it tells the
// others, isn't a company yet: no engine joins those that wait, and the same restore again tells them. After that each has
// everything, and a company in use is no restore's to replace.
//
// Mutations: begin with two; go on without one that went away; leave the mark out on a server that serves; let one that waits keep
// what an earlier restore left; restore again where the others are only to be told; let a forced restore go onto streams
// with neither mark nor note; leave the note as the engine starts.
func TestACompanyOnOneServerIsRestoredOntoThree(t *testing.T) {
	noParallel(t)
	ring, dir := fleetRing(t), filepath.Join(t.TempDir(), "backup")
	at := brokertest.TempDir(t)
	lone := startNode(t, nodeSpec{boot: func(b *config.Bootstrap) {
		b.Node.ID = "node-0"
		b.Coordination.Type = config.CoordinationEmbeddedKV
		b.Store.Path = filepath.Join(at, "crewlet.db")
		brokertest.StoreIn(&b.Stream, filepath.Join(at, "stream"))
		ring.hold(b)
		withDevCredential(b)
	}})
	written, err := operator(t, lone).CreateTask(t.Context(), "alone-1", newTask("ENG", "written on one server"), nil)
	if err != nil {
		t.Fatal(err)
	}
	takeBackup(t, lone, dir)
	lone.stop()

	relays := jetstreamtest.StartDirectMesh(t.Context(), t, fleetSize)
	boots := make([]config.Bootstrap, fleetSize)
	for i := range boots {
		if boots[i], err = memberBootstrap(t, relays, i, fleetSize, ring.id, ring.material); err != nil {
			t.Fatal(err)
		}
	}
	there := func(i int, path func(*config.Bootstrap) string) bool {
		_, err := os.Stat(path(&boots[i]))
		return err == nil
	}

	// HALFWAY: the third goes away with the first stream that is in.
	var goes atomic.Pointer[restoring]
	second := serves(t, boots[1], nil)
	first := restores(t, boots[0], dir, false, func(line string) {
		if strings.HasPrefix(line, "restored stream") {
			goes.Load().stop()
		}
	})
	waitFor(t, "the first to see one of the two others", func() bool { return first.hasSaid(`1 of 2 there ("node-1")`) },
		func() string { return "the first " + first.state() + "; the second " + second.state() })
	if there(0, engine.RestoreMarker) || first.hasSaid("restored") {
		t.Error("something is written with two of three servers there")
	}
	third := serves(t, boots[2], nil)
	goes.Store(third)
	if err := first.end(t); !errors.Is(err, engine.ErrPartlyRestored) || !errors.Is(err, engine.ErrRestoreServer) || !strings.Contains(err.Error(), "node-2") {
		t.Errorf("the restore that lost its third server ends with %v, want ErrRestoreServer for node-2", err)
	}
	second.stop()
	for i, r := range []*restoring{second, third} {
		if err := r.end(t); !errors.Is(err, engine.ErrPartlyRestored) {
			t.Errorf("server %d ends with %v, want ErrPartlyRestored", i+1, err)
		}
	}
	hook := gitlettest.HookCommand(t)
	starts := func(which ...int) ([]*node, []teardown, []error) {
		nodes, stops, errs := make([]*node, fleetSize), make([]teardown, fleetSize), make([]error, fleetSize)
		var all sync.WaitGroup
		for _, i := range which {
			all.Go(func() { nodes[i], stops[i], errs[i] = buildMember(t.Context(), t, &boots[i], i, hook) })
		}
		all.Wait()
		return nodes, stops, errs
	}
	_, stops, errs := starts(0, 1, 2)
	stopAll(stops)
	for i, err := range errs {
		if !errors.Is(err, engine.ErrRestoreIncomplete) {
			t.Errorf("server %d starts on half a company: %v", i, err)
		}
	}

	// AGAIN, which has to be forced, and goes through.
	if err := restores(t, boots[0], dir, false, nil).end(t); !errors.Is(err, engine.ErrNotEmpty) {
		t.Errorf("a second restore that isn't forced: %v, want ErrNotEmpty", err)
	}
	second, third = serves(t, boots[1], nil), serves(t, boots[2], nil)
	untold := func() {
		t.Helper()
		if err := restoresUntold(t, boots[0], dir); !errors.Is(err, engine.ErrRestoreServer) {
			t.Errorf("a restore that told nobody of its end: %v, want ErrRestoreServer", err)
		}
		if !there(0, engine.RestoredNote) || there(0, engine.RestoreMarker) || !there(1, engine.RestoreMarker) || !there(2, engine.RestoreMarker) {
			t.Error("the first that is done has no note, or a mark, or another one that didn't hear so has none")
		}
	}
	noEngine := func(waiting string) {
		t.Helper()
		_, stops, errs := starts(0)
		stopAll(stops[:1])
		if !errors.Is(errs[0], engine.ErrRestoreIncomplete) || !there(0, engine.RestoredNote) {
			t.Errorf("an engine on the first while %s for the restore's end: %v, note there: %v, want ErrRestoreIncomplete and the note",
				waiting, errs[0], there(0, engine.RestoredNote))
		}
	}

	// DONE ON THE FIRST ALONE.
	untold()
	noEngine("both others wait")
	third.stop() // With one that waits nobody has a majority before the first is there.
	if err := third.end(t); !errors.Is(err, engine.ErrPartlyRestored) {
		t.Errorf("the third ends with %v, want ErrPartlyRestored", err)
	}
	noEngine("one other waits")

	// FROM THE START AGAIN, the second still as it was, and then ONLY TOLD.
	third = serves(t, boots[2], nil)
	untold()
	first = restores(t, boots[0], dir, false, nil)
	for i, r := range []*restoring{first, second, third} {
		if err := r.end(t); err != nil {
			t.Fatalf("server %d: %v", i, err)
		}
		if there(i, engine.RestoreMarker) || !there(i, engine.RestoredNote) {
			t.Errorf("server %d has its mark still, or no note", i)
		}
	}
	if !second.hasSaid("an earlier restore was broken off, starting empty") || third.hasSaid("an earlier restore was broken off") {
		t.Errorf("the second goes on with what the restore before left: it %s; the third %s", second.state(), third.state())
	}
	if first.hasSaid("restored stream") {
		t.Error("a restore that is done is made again, where the others are only to be told")
	}
	for i := 1; i < fleetSize; i++ {
		seedStore(t, &boots[i])
	}
	nodes, stops, errs := starts(0, 1, 2)
	t.Cleanup(func() { stopAll(stops) })
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	c := &cluster{relays: relays, nodes: nodes, boots: boots, stops: stops}
	c.hydrated(t)
	reads := func(i int, key, title string) func() bool {
		return func() bool {
			detail, err := nodes[i].engine.Tracker().Task(t.Context(), key, worklet.DetailWants{}, statelog.Freshness{Level: statelog.ReadSession})
			return err == nil && detail.Task.Title == title
		}
	}
	for i := range nodes {
		if there(i, engine.RestoredNote) {
			t.Errorf("server %d runs with the note that no engine has", i)
		}
		waitFor(t, fmt.Sprintf("server %d to have the task", i), reads(i, written.Key, "written on one server"))
	}
	js, err := jsapi.Embedded().Client(c.conn(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	list := js.ListStreams(t.Context())
	for info := range list.Info() {
		if info.Config.Replicas != fleetSize {
			t.Errorf("%s has %d copies, want %d", info.Config.Name, info.Config.Replicas, fleetSize)
		}
	}
	if err := list.Err(); err != nil {
		t.Error(err)
	}

	// ONE LESS, and the first at that, which had the backup.
	stopAll(stops[:1])
	stops[0] = teardown{}
	var after worklet.WriteResult
	waitFor(t, "the others to write without the first", func() bool {
		after, err = operator(t, nodes[1]).CreateTask(t.Context(), "without-1", newTask("ENG", "written without the first"), nil)
		return err == nil
	})
	waitFor(t, "the third to have that", reads(2, after.Key, "written without the first"))

	// IN USE NOW.
	if err := restores(t, boots[0], dir, true, nil).end(t); !errors.Is(err, engine.ErrClusterHolds) {
		t.Errorf("a forced restore onto a server of a cluster in use: %v, want ErrClusterHolds", err)
	}
	unused := boots[0]
	unused.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	if err := serves(t, unused, nil).end(t); !errors.Is(err, engine.ErrClusterHolds) {
		t.Errorf("it serves a restore: %v, want ErrClusterHolds", err)
	}
}
