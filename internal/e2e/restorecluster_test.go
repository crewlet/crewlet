package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/jetstreamtest"
	"github.com/crewlet/crewlet/internal/queue/topics"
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

// isOver is the line with which the server with the backup says that the restore is over: the cluster has it down, and nobody was told.
const isOver = "the restore is over"

// restoreRig is a company that ran on one server, stopped, with its backup, and three servers for it that hold nothing.
type restoreRig struct {
	written worklet.WriteResult // a task of it
	dir     string
	relays  *jetstreamtest.Relays
	boots   []config.Bootstrap
	hook    []string
}

// newRestoreRig is one whose company is as also leaves it before its backup, where that is given.
func newRestoreRig(t *testing.T, mesh func(context.Context, *testing.T, int) *jetstreamtest.Relays, also ...func(*node)) *restoreRig {
	t.Helper()
	ring, at := fleetRing(t), brokertest.TempDir(t)
	r := &restoreRig{dir: filepath.Join(t.TempDir(), "backup"), boots: make([]config.Bootstrap, fleetSize), hook: gitlettest.HookCommand(t)}
	lone := startNode(t, nodeSpec{boot: func(b *config.Bootstrap) {
		b.Node.ID = "node-0"
		b.Store.Path = filepath.Join(at, "crewlet.db")
		brokertest.StoreIn(&b.Stream, filepath.Join(at, "stream"))
		ring.hold(b)
		withDevCredential(b)
	}})
	var err error
	if r.written, err = operator(t, lone).CreateTask(t.Context(), "alone-1", newTask("ENG", "written on one server"), nil); err != nil {
		t.Fatal(err)
	}
	// THE FLEET WAS TOLD ITS NUMBER OF COPIES, which another broker had the servers for: told again by the backup, an engine would keep one here.
	if _, err := lone.engine.FleetSettings().Change(t.Context(), engine.FleetSettingsChange{Patch: json.RawMessage(`{"stream":{"replicas":1}}`),
		By: iam.Actor{Kind: iam.ActorHuman, Name: "ada"}, Trusted: true}); err != nil {
		t.Fatal(err)
	}
	for _, does := range also {
		does(lone)
	}
	takeBackup(t, lone, r.dir)
	lone.stop()
	r.relays = mesh(t.Context(), t, fleetSize)
	for i := range r.boots {
		if r.boots[i], err = memberBootstrap(t, r.relays, i, fleetSize, ring.id, ring.material); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

// there is whether server i has the file that path names.
func (r *restoreRig) there(i int, path func(*config.Bootstrap) string) bool {
	_, err := os.Stat(path(&r.boots[i]))
	return err == nil
}

// starts starts the engines of which servers together: nodes, what stops them and why one didn't start, each by server.
func (r *restoreRig) starts(t *testing.T, which ...int) ([]*node, []teardown, []error) {
	t.Helper()
	nodes, stops, errs := make([]*node, fleetSize), make([]teardown, fleetSize), make([]error, fleetSize)
	var all sync.WaitGroup
	for _, i := range which {
		all.Go(func() { nodes[i], stops[i], errs[i] = buildMember(t.Context(), t, &r.boots[i], i, r.hook) })
	}
	all.Wait()
	return nodes, stops, errs
}

// runs is starts of engines that have to, added to c, whose test stops them. ONE THAT RAN OUT OF TIME is stopped and all of them start again, as
// a cluster that was never restored does on a busy machine ([startMesh]): on two cores under -race none of six came up. Any other failure ends
// the test at once: it can be what the restore left behind.
func (r *restoreRig) runs(t *testing.T, c *cluster, which ...int) {
	t.Helper()
	for attempt := 1; ; attempt++ {
		nodes, stops, errs := r.starts(t, which...)
		if err := errors.Join(errs...); err != nil {
			stopAll(stops)
			late := !slices.ContainsFunc(errs, func(err error) bool { return err != nil && !errors.Is(err, context.DeadlineExceeded) })
			if !late || attempt == clusterStartAttempts {
				t.Fatalf("the engines of %v, start %d of %d: %v", which, attempt, clusterStartAttempts, err)
			}
			t.Logf("the engines of %v ran out of time, start %d of %d: %v", which, attempt, clusterStartAttempts, err)
			continue
		}
		for _, i := range which {
			c.nodes[i], c.stops[i] = nodes[i], stops[i]
		}
		return
	}
}

// stops stops the engine of server i in c.
func (r *restoreRig) stops(c *cluster, i int) {
	stopAll(c.stops[i : i+1])
	c.stops[i], c.nodes[i] = teardown{}, nil
}

// copyBehind names a stream, or a reader of one, that has no leader or not every copy caught up with it. Empty for none.
func copyBehind(t *testing.T, js jetstream.JetStream) string {
	t.Helper()
	caughtUp := func(group *jetstream.ClusterInfo) bool {
		return group != nil && group.Leader != "" && !slices.ContainsFunc(group.Replicas, func(p *jetstream.PeerInfo) bool { return p.Offline || !p.Current || p.Lag > 0 })
	}
	streams := js.ListStreams(t.Context())
	for info := range streams.Info() {
		name := info.Config.Name
		if !caughtUp(info.Cluster) {
			return name
		}
		stream, err := js.Stream(t.Context(), name)
		if err != nil {
			return fmt.Sprintf("%s: %v", name, err)
		}
		readers := stream.ListConsumers(t.Context())
		for reader := range readers.Info() {
			if !caughtUp(reader.Cluster) {
				return name + "'s " + reader.Name
			}
		}
		if err := readers.Err(); err != nil {
			return fmt.Sprintf("the readers of %s: %v", name, err)
		}
	}
	if err := streams.Err(); err != nil {
		return err.Error()
	}
	return ""
}

// writes has server i of c take a task with that title, and says which.
func (r *restoreRig) writes(t *testing.T, c *cluster, i int, title string) (key string) {
	t.Helper()
	waitFor(t, fmt.Sprintf("server %d to take %q", i, title), func() bool {
		is, err := operator(t, c.nodes[i]).CreateTask(t.Context(), title, newTask("ENG", title), nil)
		key = is.Key
		return err == nil
	})
	return key
}

// has waits until server i of c reads the task called key with that title.
func (r *restoreRig) has(t *testing.T, c *cluster, i int, key, title string) {
	t.Helper()
	waitFor(t, fmt.Sprintf("server %d to have %q", i, title), func() bool {
		is, err := c.nodes[i].engine.Tracker().Task(t.Context(), key, worklet.DetailWants{}, statelog.Freshness{Level: statelog.ReadSession})
		return err == nil && is.Task.Title == title
	})
}

// A COMPANY ON ONE SERVER GOES ONTO THREE EMBEDDED ONES, or onto none of them. Nothing is written before all three are there, two of
// which would be enough for the broker. One that goes away halfway ends it, and then none of the three starts, two together neither,
// until a forced restore has gone through on all of them. After that each has everything, and a company in use is no restore's to replace.
//
// ONCE IT IS OVER IT STAYS SO, whichever server goes down before it has written out its own store: it ends that restore as soon as somebody
// runs the same command there again, with the company running on the others, and takes from them what it had of the streams. The server
// with the backup too, forced or not, which keeps the databases. Two in turn as well, the second not before the first has everything again.
// WHOEVER SERVES WHERE NONE IS TO COME loses nothing: one that is done is as it was, and one that is new is told how its engine starts.
//
// Mutations: begin with two; ask nobody else for the room; keep the copies that the fleet was told; start the first without its mark; go on without
// one that went away; leave the mark out on one that serves; keep what an earlier restore left; begin one again that is over; force one onto streams
// with neither mark nor note; leave the note as the engine starts; write a mark on one that is done; empty one that is; name no way without one.
func TestACompanyOnOneServerIsRestoredOntoThree(t *testing.T) {
	noParallel(t)
	r := newRestoreRig(t, jetstreamtest.StartDirectMesh)
	boots, dir := r.boots, r.dir

	// BEFORE ANYTHING IS IN: the first ends as the others have started. It has a mark by then, or the next restore would start its broker
	// with the log of a group that the others left.
	second := serves(t, boots[1], nil)
	small := boots[2]
	small.Stream.StoreMaxBytes = 1 << 20
	third := serves(t, small, nil)
	first := restores(t, boots[0], dir, false, nil)
	if err := first.end(t); !errors.Is(err, engine.ErrRestoreTarget) || !strings.Contains(err.Error(), "on node-2:") || r.there(0, engine.RestoreMarker) {
		t.Errorf("a server without the room: %v, the first's mark there: %v, want it refused for node-2 with nothing written", err, r.there(0, engine.RestoreMarker))
	}
	third.stop()
	_ = third.end(t)
	first = restores(t, boots[0], dir, false, nil)
	waitFor(t, "the first to see one of the two others", func() bool { return first.hasSaid(`1 of 2 there ("node-1")`) },
		func() string { return "the first " + first.state() + "; the second " + second.state() })
	if r.there(0, engine.RestoreMarker) || first.hasSaid("restored") {
		t.Error("something is written with two of three servers there")
	}
	third = serves(t, boots[2], func(line string) {
		if line == "the restore begins" {
			first.stop()
		}
	})
	if err := first.end(t); !errors.Is(err, engine.ErrPartlyRestored) || !r.there(0, engine.RestoreMarker) {
		t.Errorf("a restore that was ended before its first stream: %v, with its mark there: %v, want ErrPartlyRestored and the mark",
			err, r.there(0, engine.RestoreMarker))
	}
	third.stop()
	_ = third.end(t)
	third = serves(t, boots[2], nil)

	// HALFWAY: the third goes away with the first stream that is in.
	first = restores(t, boots[0], dir, true, func(line string) {
		if strings.HasPrefix(line, "restored stream") {
			third.stop()
		}
	})
	if err := first.end(t); !errors.Is(err, engine.ErrPartlyRestored) || !errors.Is(err, engine.ErrRestoreServer) || !strings.Contains(err.Error(), "node-2") {
		t.Errorf("the restore that lost its third server ends with %v, want ErrRestoreServer for node-2", err)
	} else if !strings.Contains(err.Error(), "Run the same command with -force here: every server starts empty for that, and the backup is untouched") {
		t.Errorf("it doesn't say what to do: %v", err)
	}
	if err := third.end(t); !errors.Is(err, engine.ErrPartlyRestored) || !r.there(1, engine.RestoreMarker) {
		t.Errorf("the third ends with %v, and the second that waits has a mark: %v, want ErrPartlyRestored and one", err, r.there(1, engine.RestoreMarker))
	}
	_, stops, errs := r.starts(t, 0, 2)
	stopAll(stops)
	for _, i := range []int{0, 2} {
		if !errors.Is(errs[i], engine.ErrRestoreIncomplete) {
			t.Errorf("server %d starts on half a company: %v", i, errs[i])
		}
	}

	// AGAIN, which has to be forced, with the second as it was, and goes through. THE THIRD GOES DOWN AS IT IS OVER, before it hears so.
	if err := restores(t, boots[0], dir, false, nil).end(t); !errors.Is(err, engine.ErrNotEmpty) {
		t.Errorf("a second restore that isn't forced: %v, want ErrNotEmpty", err)
	}
	third = serves(t, boots[2], nil)
	var mark []byte // the first's, as it stood when the restore was over
	first = restores(t, boots[0], dir, true, func(line string) {
		if strings.HasPrefix(line, isOver) {
			mark, _ = os.ReadFile(engine.RestoreMarker(&boots[0]))
			third.stop()
			<-third.ended
		}
	})
	for i, one := range []*restoring{first, second} {
		if err := one.end(t); err != nil {
			t.Fatalf("server %d: %v", i, err)
		}
		if r.there(i, engine.RestoreMarker) || !r.there(i, engine.RestoredNote) {
			t.Errorf("server %d has its mark still, or no note", i)
		}
	}
	if !first.hasSaid("took stream.replicas=1 out of the settings of the whole fleet") {
		t.Errorf("the fleet is still told to keep one copy: the first %s", first.state())
	}
	if !second.hasSaid("an earlier restore was broken off, starting empty") || third.hasSaid("an earlier restore was broken off") {
		t.Errorf("the second goes on with what the restore before left: it %s; the third %s", second.state(), third.state())
	}
	if err := third.end(t); !errors.Is(err, engine.ErrPartlyRestored) || !r.there(2, engine.RestoreMarker) {
		t.Errorf("the third ends with %v, its mark there: %v, want ErrPartlyRestored and the mark", err, r.there(2, engine.RestoreMarker))
	}

	// DONE, AND IT SERVES ONCE MORE by mistake: ended, it is as it was, and its engine starts.
	noted, err := os.ReadFile(engine.RestoredNote(&boots[1]))
	if err != nil {
		t.Fatal(err)
	}
	second = serves(t, boots[1], nil)
	waitFor(t, "the second to wait once more", func() bool { return second.hasSaid("nothing here changes") }, second.state)
	second.stop()
	if err := second.end(t); err == nil || !strings.Contains(err.Error(), "this server's engine can start") || r.there(1, engine.RestoreMarker) {
		t.Errorf("one that is done serves again and ends with %v, a mark there: %v; it %s", err, r.there(1, engine.RestoreMarker), second.state())
	}
	if is, err := os.ReadFile(engine.RestoredNote(&boots[1])); err != nil || string(is) != string(noted) {
		t.Errorf("its note is %s (%v), want it as it was: %s", is, err, noted)
	}
	seedStore(t, &boots[1])
	c := &cluster{relays: r.relays, nodes: make([]*node, fleetSize), boots: boots, stops: make([]teardown, fleetSize)}
	t.Cleanup(func() { stopAll(c.stops) })
	r.runs(t, c, 0, 1)
	between := r.writes(t, c, 1, "written without the third")
	third = serves(t, boots[2], nil)
	if err := third.end(t); err != nil || r.there(2, engine.RestoreMarker) {
		t.Fatalf("the third, started again once it was over, ends with %v, its mark there: %v; it %s", err, r.there(2, engine.RestoreMarker), third.state())
	}
	// ONCE MORE, by mistake: the others' engines run, so it ends by itself, and lets go of nothing now.
	third = serves(t, boots[2], nil)
	if err := third.end(t); err != nil || r.there(2, engine.RestoreMarker) || !r.there(2, engine.RestoredNote) || third.hasSaid("that restore is over") {
		t.Fatalf("the third, done and serving again, ends with %v, its mark there: %v; it %s", err, r.there(2, engine.RestoreMarker), third.state())
	}
	seedStore(t, &boots[2]) // Only now: one that serves has no databases yet.
	r.runs(t, c, 2)
	c.hydrated(t)
	for i := range c.nodes {
		if note, err := os.ReadFile(engine.RestoredNote(&boots[i])); err != nil || !strings.Contains(string(note), `"ran":true`) {
			t.Errorf("server %d runs, and its note doesn't say so: %s (%v)", i, note, err)
		}
		r.has(t, c, i, r.written.Key, "written on one server")
		r.has(t, c, i, between, "written without the third")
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
	r.stops(c, 0)
	after := r.writes(t, c, 1, "written without the first")
	r.has(t, c, 2, after, "written without the first")

	// IN USE NOW.
	if err := restores(t, boots[0], dir, true, nil).end(t); !errors.Is(err, engine.ErrClusterHolds) {
		t.Errorf("a forced restore onto a server of a cluster in use: %v, want ErrClusterHolds", err)
	}
	unused := boots[0]
	unused.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	if err := serves(t, unused, nil).end(t); !errors.Is(err, engine.ErrClusterHolds) {
		t.Errorf("it serves a restore: %v, want ErrClusterHolds", err)
	}

	// THE FIRST AS IT WOULD BE HAD IT GONE DOWN before it had written out its store.
	if err := errors.Join(os.WriteFile(engine.RestoreMarker(&boots[0]), mark, 0o600), os.Remove(engine.RestoredNote(&boots[0]))); err != nil || len(mark) == 0 {
		t.Fatalf("its mark, %d bytes: %v", len(mark), err)
	}
	first = restores(t, boots[0], dir, true, nil)
	if err := first.end(t); err != nil || r.there(0, engine.RestoreMarker) || first.hasSaid("restored stream") {
		t.Fatalf("the restore that is over, once more on the first: %v, its mark there: %v; it %s", err, r.there(0, engine.RestoreMarker), first.state())
	}

	// AND THE SECOND, once the first has everything again: until then the guide has the others keep running.
	r.runs(t, c, 0)
	c.hydrated(t)
	behind := ""
	waitFor(t, "every copy to have caught up", func() bool { behind = copyBehind(t, js); return behind == "" }, func() string { return behind })
	r.stops(c, 1)
	boots[1].Store.Path = filepath.Join(t.TempDir(), "crewlet.db") // One that serves has no databases yet.
	boots[1].Store.ReplicatedPath = ""
	if err := os.WriteFile(engine.RestoreMarker(&boots[1]), mark, 0o600); err != nil {
		t.Fatal(err)
	}
	second = serves(t, boots[1], nil)
	if err := second.end(t); err != nil || r.there(1, engine.RestoreMarker) || !second.hasSaid("that restore is over") {
		t.Fatalf("the second ends with %v, its mark there: %v; it %s", err, r.there(1, engine.RestoreMarker), second.state())
	}

	// A NEW SERVER THAT SERVES FOR NONE, beside a cluster in use: its engine says how to do without a restore, and that is enough.
	if err := os.Remove(engine.RestoredNote(&boots[1])); err != nil {
		t.Fatal(err)
	}
	second = serves(t, boots[1], nil)
	waitFor(t, "the second to wait for none", func() bool { return second.hasSaid("waits for the restore") }, second.state)
	second.stop()
	if err := second.end(t); !errors.Is(err, engine.ErrRestoreIncomplete) || !strings.Contains(err.Error(), "none has begun here") {
		t.Errorf("one that waited for none ends with %v", err)
	}
	seedStore(t, &boots[1])
	_, stops, errs = r.starts(t, 1)
	stopAll(stops)
	if way := "remove " + engine.RestoreMarker(&boots[1]) + " and start the engine"; !errors.Is(errs[1], engine.ErrRestoreIncomplete) || !strings.Contains(errs[1].Error(), way) {
		t.Errorf("its engine's start: %v, want the way %q", errs[1], way)
	}
	if err := os.Remove(engine.RestoreMarker(&boots[1])); err != nil {
		t.Fatal(err)
	}
	r.runs(t, c, 1)
	c.hydrated(t)
	for key, title := range map[string]string{r.written.Key: "written on one server", between: "written without the third", after: "written without the first"} {
		for i := range c.nodes {
			r.has(t, c, i, key, title)
		}
	}
}

// A SERVER THAT IS CUT OFF AS THE RESTORE ENDS, with its command running, keeps nobody from anything: the others start, and once it reaches
// them again it finds by itself that the restore is over, while an engine that starts meanwhile does. Its own engine starts then, and what
// the company wrote without it is there on all three.
//
// A ROUND IN WHICH IT KNEW BEFORE IT WAS BACK IS NO RESULT, and done again: cut off a moment after the end was written down, a server can have
// found it by itself, and says so.
//
// Mutations: don't write down that it is over; don't have the server that waits look for that; don't ask for it before an engine is refused;
// have an engine forget which restore is over once it has run.
func TestAServerCutOffAsARestoreEndsFindsTheEnd(t *testing.T) {
	noParallel(t)
	const rounds = 8 // Were even one in three without a result, all would be one time in 6,500.
	for round := 1; !cutOffAsItEnds(t); round++ {
		if round == rounds {
			t.Fatalf("in %d rounds the third knew each time before it was back", rounds)
		}
		t.Logf("round %d is no result: the third knew before it was back", round)
	}
}

// cutOffAsItEnds is one round of it, false for one without a result.
func cutOffAsItEnds(t *testing.T) bool {
	t.Helper()
	r := newRestoreRig(t, jetstreamtest.StartRelays)
	second, third := serves(t, r.boots[1], nil), serves(t, r.boots[2], nil)
	var silent []string
	first := restoresOn(t, func(line string) {
		if strings.HasPrefix(line, isOver) {
			r.relays.Partition(t, 2)
		}
	}, func(ctx context.Context, say func(string)) error {
		report, err := engine.Restore(ctx, &r.boots[0], engine.RestoreOptions{From: r.dir, Progress: say})
		silent = report.Silent
		return err
	})
	for i, one := range []*restoring{first, second} {
		if err := one.end(t); err != nil {
			t.Fatalf("server %d: %v; the third %s", i, err, third.state())
		}
	}
	if !slices.Equal(silent, []string{"node-2"}) {
		t.Errorf("the restore ends and names %q as silent, want node-2", silent)
	}
	const knows = "every copy is whole"
	if third.hasSaid(knows) {
		if err := third.end(t); err != nil {
			t.Fatalf("the third knew that the restore is over, and ends with %v; it %s", err, third.state())
		}
		return false
	}
	for i := 1; i < fleetSize; i++ {
		seedStore(t, &r.boots[i])
	}
	c := &cluster{relays: r.relays, nodes: make([]*node, fleetSize), boots: r.boots, stops: make([]teardown, fleetSize)}
	t.Cleanup(func() { stopAll(c.stops) })
	r.runs(t, c, 0, 1)
	without := r.writes(t, c, 0, "written without the third")
	r.has(t, c, 1, without, "written without the third")

	r.stops(c, 1)
	if third.hasSaid(knows) || !r.there(2, engine.RestoreMarker) {
		t.Fatalf("the premise: the third waits still as it comes back, and it %s", third.state())
	}
	r.relays.Heal(t, 2)
	r.runs(t, c, 1) // Beside the one that has only just come back.
	if err := third.end(t); err != nil || r.there(2, engine.RestoreMarker) || !third.hasSaid(knows) {
		t.Fatalf("the third ends with %v, its mark there: %v; it %s", err, r.there(2, engine.RestoreMarker), third.state())
	}
	r.runs(t, c, 2)
	c.hydrated(t)
	for i := range c.nodes {
		r.has(t, c, i, r.written.Key, "written on one server")
		r.has(t, c, i, without, "written without the third")
	}
	return true
}

// readersOfMail is how many more readers [moreReaders] gives the seats' mail: enough that no one server is drawn to lead all of them. nats-server
// draws for each reader by itself (v2.15.4, jetstream_cluster.go setPreferredMember), and the one drawn answers for it before there was a vote: one
// of three servers is drawn for all of 32 once in 3^32 restores.
const readersOfMail = 32

// moreReaders gives the seats' mail readers of seats that there aren't, each with a part of it of its own, as its one reader has.
func moreReaders(t *testing.T, n *node) {
	t.Helper()
	js, err := jsapi.Embedded().Client(connOf(t, n))
	if err != nil {
		t.Fatal(err)
	}
	for range readersOfMail {
		seat := uuid.New()
		if _, err := js.CreateConsumer(t.Context(), "CREWLET_AGENT", jetstream.ConsumerConfig{Durable: topics.AgentInboxGroup(seat),
			FilterSubject: topics.AgentInbox(seat), AckPolicy: jetstream.AckExplicitPolicy}); err != nil {
			t.Fatal(err)
		}
	}
}

// A RESTORE THAT HEARS NOTHING OF ITS READERS ENDS, AND WHAT IT SAYS THEN IS ENOUGH TO DO IT AGAIN. Here the questions for them get lost and
// all else gets through, as nobody answers them on servers that are too busy. THE OTHERS ARE DRAWN FOR SOME OF THEM: the server with the
// backup answers itself for those that it is to lead, and is right to end well where that is all of them.
//
// Mutations: end without saying what to do; take silence for a reader that is there; start an engine beside the mark; go on with what the first try left.
func TestARestoreThatHearsNothingOfItsReadersIsDoneAgain(t *testing.T) {
	noParallel(t)
	r := newRestoreRig(t, jetstreamtest.StartRelays, func(n *node) { moreReaders(t, n) })
	const question = "$JS.API.CONSUMER.INFO.CREWLET_AGENT."
	ring, err := r.boots[0].Secrets.BrokerMaterial()
	if err != nil {
		t.Fatal(err)
	}
	r.relays.ReadWith(t, ring)
	toSecond, toThird := r.relays.Misdirect(t, 0, 1, question), r.relays.Misdirect(t, 0, 2, question)
	second, third := serves(t, r.boots[1], nil), serves(t, r.boots[2], nil)
	err = restores(t, r.boots[0], r.dir, false, nil).end(t)
	if toSecond()+toThird() == 0 {
		t.Fatalf("the premise: no question for a reader got lost, and the restore ended with %v", err)
	}
	if !errors.Is(err, engine.ErrPartlyRestored) || !strings.Contains(err.Error(), "nothing is known of") {
		t.Fatalf("a restore whose readers nobody speaks of ends with %v, want ErrPartlyRestored and that nothing is known of them", err)
	}
	if !strings.Contains(err.Error(), "Run `crewlet restore -serve` again on the others where it ended, and the same command with -force here: "+
		"every server starts empty for that, and the backup is untouched") {
		t.Errorf("it doesn't say what to do: %v", err)
	}
	_, stops, errs := r.starts(t, 0)
	stopAll(stops)
	// By this server's own mark, not only for the others that wait.
	if mark := engine.RestoreMarker(&r.boots[0]); !errors.Is(errs[0], engine.ErrRestoreIncomplete) || !strings.Contains(errs[0].Error(), mark) {
		t.Errorf("an engine started on what the restore left: %v, want ErrRestoreIncomplete, which names %s", errs[0], mark)
	}

	// WHICH IS DONE. Both others wait still, so there is nothing to run again there.
	r.relays.Partition(t, 0)
	r.relays.Heal(t, 0)
	first := restores(t, r.boots[0], r.dir, true, nil)
	for i, one := range []*restoring{first, second, third} {
		if err := one.end(t); err != nil || r.there(i, engine.RestoreMarker) || !r.there(i, engine.RestoredNote) {
			t.Fatalf("server %d, once more: %v, its mark there: %v; it %s", i, err, r.there(i, engine.RestoreMarker), one.state())
		}
	}
	for i, one := range []*restoring{second, third} {
		if !one.hasSaid("an earlier restore was broken off, starting empty") {
			t.Errorf("server %d goes on with what the first try left: it %s", i+1, one.state())
		}
	}
}

// TWO THAT GO DOWN AS A RESTORE ENDS leave nobody who can say that it is over: the third is no majority. Both say what to do then, and wait: the
// same restore again on all three, which goes through though the third is done with the one before.
//
// Mutations: say nothing of a second one; have the server that is done refuse to serve again; end the restore on the word of nobody.
func TestARestoreIsDoneAgainWhereTwoMissedItsEnd(t *testing.T) {
	noParallel(t)
	r := newRestoreRig(t, jetstreamtest.StartDirectMesh)
	marks := make([][]byte, 2) // the first two's, as they stood when the restore was over
	second, third := serves(t, r.boots[1], nil), serves(t, r.boots[2], nil)
	first := restores(t, r.boots[0], r.dir, false, func(line string) {
		if strings.HasPrefix(line, isOver) {
			for i := range marks {
				marks[i], _ = os.ReadFile(engine.RestoreMarker(&r.boots[i]))
			}
		}
	})
	for i, one := range []*restoring{first, second, third} {
		if err := one.end(t); err != nil {
			t.Fatalf("server %d: %v", i, err)
		}
	}
	for i, mark := range marks {
		if len(mark) == 0 {
			t.Fatalf("server %d has no mark as the restore ends", i)
		}
		if err := errors.Join(os.WriteFile(engine.RestoreMarker(&r.boots[i]), mark, 0o600), os.Remove(engine.RestoredNote(&r.boots[i]))); err != nil {
			t.Fatal(err)
		}
	}

	first, second = restores(t, r.boots[0], r.dir, true, nil), serves(t, r.boots[1], nil)
	for i, one := range []*restoring{first, second} {
		waitFor(t, fmt.Sprintf("server %d to say what to do", i), func() bool {
			return one.hasSaid("If a second one was stopped like this, stop every engine and restore the backup again")
		}, one.state)
		if one.hasSaid("that restore is over") || !r.there(i, engine.RestoreMarker) {
			t.Errorf("server %d ends a restore that nobody can say is over: it %s", i, one.state())
		}
	}
	third = serves(t, r.boots[2], nil)
	for i, one := range []*restoring{first, second, third} {
		if err := one.end(t); err != nil || r.there(i, engine.RestoreMarker) {
			t.Fatalf("server %d, once more: %v, its mark there: %v; it %s", i, err, r.there(i, engine.RestoreMarker), one.state())
		}
	}
	if !first.hasSaid("restored stream") {
		t.Errorf("nothing was restored once more: the first %s", first.state())
	}
	for i := 1; i < fleetSize; i++ {
		seedStore(t, &r.boots[i])
	}
	c := &cluster{relays: r.relays, nodes: make([]*node, fleetSize), boots: r.boots, stops: make([]teardown, fleetSize)}
	t.Cleanup(func() { stopAll(c.stops) })
	r.runs(t, c, 0, 1, 2)
	c.hydrated(t)
	for i := range c.nodes {
		r.has(t, c, i, r.written.Key, "written on one server")
	}
}
