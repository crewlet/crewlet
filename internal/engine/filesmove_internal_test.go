package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/collect"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/objstore/move"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	objwhereabouts "github.com/crewlet/crewlet/internal/objstore/whereabouts"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/schedule"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
)

// onBroker is the broker's own bucket, as somebody says it.
var onBroker = config.StoreObjects{Backend: config.ObjectBackendNATS}

// filesFleet is a fleet whose files are in the stores of a case, in the first of them to begin with.
type filesFleet struct {
	records *coordmemory.Fleet
	leases  *coordmemory.Backend
	boot    *config.Bootstrap
	stores  []aStore
	company *namedFiles
}

func newFilesFleet(boot *config.Bootstrap, stores ...config.StoreObjects) *filesFleet {
	f := &filesFleet{records: coordmemory.NewFleet(), leases: coordmemory.New(), boot: boot, company: &namedFiles{}}
	for _, is := range stores {
		f.stores = append(f.stores, aStore{is, memobj.New()})
	}
	return f
}

// namedFiles is a source that names each file which a case has stored.
type namedFiles struct {
	namedNothing
	mu    sync.Mutex
	files []objstore.Reference
	boxes map[objstore.Key]struct{} // sealed for a conversation's next turn
}

// Barrier counts none, since the nodes of a case ask at the same time.
func (*namedFiles) Barrier(context.Context) (statelog.Position, error) {
	return statelog.Position{}, nil
}

func (n *namedFiles) Named(_ context.Context, among []objstore.Key, _ statelog.Position) (map[objstore.Key]objstore.Reference, bool, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := map[objstore.Key]objstore.Reference{}
	for _, file := range n.files {
		if slices.Contains(among, file.Object.Key) {
			out[file.Object.Key] = file
		}
	}
	return out, true, nil
}

func (n *namedFiles) Expendable(_ context.Context, among []objstore.Key) (map[objstore.Key]struct{}, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := maps.Clone(n.boxes)
	maps.DeleteFunc(out, func(k objstore.Key, _ struct{}) bool { return !slices.Contains(among, k) })
	return out, nil
}

func (n *namedFiles) Required(statelog.Position) []objstore.Walk {
	n.mu.Lock()
	defer n.mu.Unlock()
	return []objstore.Walk{&onePage{page: slices.Clone(n.files)}}
}

// keeps has e store content as a file of the company's.
func (f *filesFleet) keeps(t *testing.T, e *Engine, content string) objstore.Object {
	t.Helper()
	o, err := e.objects.store.Put(t.Context(), strings.NewReader(content), 1<<10, objstore.PutMeta{})
	if err != nil {
		t.Fatalf("%s stores %q: %v", e.id, content, err)
	}
	f.company.mu.Lock()
	defer f.company.mu.Unlock()
	f.company.files = append(f.company.files, objstore.Reference{Object: o, NamedBy: "ENG/" + content})
	slices.SortFunc(f.company.files, func(a, b objstore.Reference) int { return a.Object.Key.Compare(b.Object.Key) })
	return o
}

// holds reports whether the store called is has o.
func (f *filesFleet) holds(t *testing.T, is config.StoreObjects, o objstore.Object) bool {
	t.Helper()
	at := slices.IndexFunc(f.stores, func(s aStore) bool { return s.is.Identity() == is.Identity() })
	_, err := f.stores[at].Stat(t.Context(), o.Key.Name())
	if err != nil && !errors.Is(err, objstore.ErrNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

// says has node hold its presence for a minute, whose epoch it answers, and say is of where the files are, nil for nothing. It does what roles
// say, or all that a node may.
func (f *filesFleet) says(ctx context.Context, node string, is *coord.FilesStatus, roles ...placement.NodeRole) (epoch int64, err error) {
	return saysOfItself(ctx, f.records, f.leases, placement.NodeProfile{ID: node, Roles: placement.Roles(roles...)},
		coord.NodeStatusRecord{Files: is})
}

// saysOfItself has a node hold its presence for a minute, whose epoch it answers, and say is of itself, or nothing where that is empty.
func saysOfItself(ctx context.Context, records *coordmemory.Fleet, leases *coordmemory.Backend, node placement.NodeProfile,
	is coord.NodeStatusRecord) (epoch int64, err error) {

	lease, refused, err := leases.TryAcquire(ctx, coord.NodeResource(node.ID), coord.AcquireOptions{Owner: testBoot(node.ID), TTL: time.Minute, Meta: node.Meta()})
	if err != nil || lease == nil {
		return 0, errors.Join(err, fmt.Errorf("its presence: %v", refused))
	}
	if is.Files == nil && is.Keys == nil {
		return lease.Epoch, nil
	}
	is.Node, is.Epoch, is.At = node.ID, lease.Epoch, time.Now().UTC()
	rows, err := is.Rows()
	for _, row := range rows {
		err = errors.Join(err, records.PutNodeStatusRow(ctx, row))
	}
	return lease.Epoch, err
}

// engine is a node called name, which opens each of the stores but those that it can't.
func (f *filesFleet) engine(t *testing.T, name string, cant []config.StoreObjects) *Engine {
	t.Helper()
	open := slices.DeleteFunc(slices.Clone(f.stores), func(s aStore) bool {
		return slices.ContainsFunc(cant, func(o config.StoreObjects) bool { return o.Identity() == s.is.Identity() })
	})
	files := filesIn(t, f.records, open[0], open[1:]...)
	store, err := objstore.NewStoreKept(files, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{id: name, boot: f.boot, backends: &Backends{Fleet: f.records, Coord: f.leases, Objects: files},
		objects: &objectStore{store: store}}
	e.profile.ID, e.profile.Roles = name, placement.DefaultRoles()
	return e
}

// follows has e go by the record of where the files are until the case is over, and calls says as it is further with that.
func (f *filesFleet) follows(t *testing.T, e *Engine, says func(context.Context)) {
	t.Helper()
	follows := startRunning(t.Context(), func(ctx context.Context) { e.backends.Objects.Run(ctx, func() { says(ctx) }) })
	t.Cleanup(follows.stop)
}

// runs is a node called name that works with the fleet until the case is over: it goes by the record of where the files are, opens each of the
// stores but those that it can't, and says so.
func (f *filesFleet) runs(t *testing.T, name string, cant ...config.StoreObjects) *Engine {
	t.Helper()
	e := f.engine(t, name, cant)
	var one sync.Mutex // One word after the other, as a node writes its rows.
	says := func(ctx context.Context) {
		one.Lock()
		defer one.Unlock()
		if _, err := f.says(ctx, name, e.filesStatus()); err != nil && ctx.Err() == nil {
			t.Errorf("%s says how far it is: %v", name, err)
		}
	}
	f.follows(t, e, says)
	alive := startLoop(t.Context(), sleep, func(ctx context.Context) time.Duration {
		says(ctx)
		return 10 * time.Second
	})
	t.Cleanup(alive.stop)
	return e
}

// rests is a node as runs has one, but one that was drained: it holds no presence, and is on the record of the nodes away for as long as its engine runs.
func (f *filesFleet) rests(t *testing.T, name string, cant ...config.StoreObjects) *Engine {
	t.Helper()
	e := f.engine(t, name, cant)
	e.away = newAwayKept(name, testBoot(name), f.records, e.FleetTime, awayTTL, func() int { return 0 }, func() bool { return false })
	e.away.files = e.filesStatus
	e.away.put(coord.NodeAway{Node: name, Boot: testBoot(name), Reason: coord.AwayDrain, State: coord.AwayDrained, Since: time.Now().UTC()})
	e.away.start(t.Context())
	t.Cleanup(e.away.halt)
	f.follows(t, e, func(context.Context) { e.filesStatusMoved() })
	return e
}

// moves is the duty that e has a part in, not started.
func (f *filesFleet) moves(t *testing.T, e *Engine) *filesMoveDuty {
	t.Helper()
	d, err := e.filesMoveOver(collect.References{f.company}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.mover.End)
	return d
}

func (f *filesFleet) wants(t *testing.T, o *config.StoreObjects) uint64 {
	t.Helper()
	return filesWanted(t.Context(), t, f.records, o)
}

// filesWanted has the settings of the whole fleet say that the files are to be in o, or nothing of that for nil, and is their version then.
func filesWanted(ctx context.Context, t *testing.T, fleet coord.FleetSettingsRecords, o *config.StoreObjects) uint64 {
	t.Helper()
	settings := map[string]any{}
	if o != nil {
		settings["store"] = map[string]any{"objects": o}
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	was, _, err := fleet.FleetSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	is, ok, err := fleet.SetFleetSettings(ctx, coord.FleetSettings{Settings: raw, By: "alice", ByKind: iam.ActorHuman,
		At: time.Now().UTC(), Version: was.Version})
	if err != nil || !ok {
		t.Fatalf("SetFleetSettings = (%v, %v)", ok, err)
	}
	return is.Version
}

// at is where the fleet's record says that the files are, and how far they have come.
func (f *filesFleet) at(t *testing.T) (coord.ObjectBackends, coord.FilesMove) {
	t.Helper()
	at, _, err := f.records.ObjectBackends(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	is, _, err := f.records.FilesMove(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return at, is
}

// filesCome waits until the files are where the settings at version of want them, for a minute at most, and answers what the fleet knows by then.
//
//fixedwait:bubble
func filesCome(t *testing.T, f *filesFleet, of uint64) (coord.ObjectBackends, coord.FilesMove) {
	t.Helper()
	for range int(time.Minute / time.Second) {
		time.Sleep(time.Second)
		synctest.Wait()
		if at, is := f.at(t); is.Of == of && is.Done {
			return at, is
		}
	}
	at, is := f.at(t)
	t.Fatalf("a minute after they were told the files are in %s, and it is said that %+v", storesNamed(at.Named()...), is)
	return at, is
}

// THE COMPANY'S FILES GO WHERE THE WHOLE FLEET IS TOLD TO KEEP THEM, on one request and while it works: a small company's within a minute, from
// the moment they are told on. Every node finds each of them there, one that was stored on the way too, and what has come of it is said. Once nobody
// says any more where they are to be they stay, and they go back as they came.
//
// Mutations: look as rarely while a step is due as while none is; wait for the next look; take settings that say nothing of the files for the broker's
// bucket; say nothing of how far they have come; go by the settings as they were.
func TestTheFilesGoWhereTheWholeFleetIsTold(t *testing.T) {
	t.Parallel()
	boot, bucket := testBootstrap(t), bucketNamed("acme")
	synctest.Test(t, func(t *testing.T) {
		f := newFilesFleet(&boot, onBroker, bucket)
		a, b := f.runs(t, "node-a"), f.runs(t, "node-b")
		first := f.keeps(t, a, "a file")
		d := f.moves(t, a)
		d.start(t.Context())
		t.Cleanup(d.stop)
		time.Sleep(filesMoveLook + filesMoveLook/2) // Halfway to the next look.
		synctest.Wait()
		if at, is := f.at(t); !is.Done || at.Next != nil || len(at.Also) > 0 {
			t.Fatalf("with nobody saying where they are to be the files are in %s, and it is said that %+v", storesNamed(at.Named()...), is)
		}

		of := f.wants(t, &bucket)
		synctest.Wait()
		if at, _ := f.at(t); at.Next == nil {
			t.Error("as they are told nothing happens until the next look")
		}
		time.Sleep(time.Second)
		onTheWay := f.keeps(t, b, "a file on the way")
		at, is := filesCome(t, f, of)
		if len(at.Named()) != 1 || storesNamed(at.In) != bucket.Identity() || !at.In.Told {
			t.Errorf("they are done and in %s", storesNamed(at.Named()...))
		}
		if is.Pass == nil || is.Pass.Copied.Files == 0 || is.Pass.Ended.IsZero() || is.Node != "node-a" || !is.Since.IsZero() || is.Waits != "" {
			t.Errorf("it is said that %+v, with a pass over %+v; want what it copied", is, is.Pass)
		}
		for _, file := range []objstore.Object{first, onTheWay} {
			for _, e := range []*Engine{a, b} {
				if got, err := e.objects.store.ReadAt(t.Context(), file, 0, file.Size); err != nil || !strings.HasPrefix(string(got), "a file") {
					t.Errorf("%s reads it as %q, %v", e.id, got, err)
				}
			}
			if !f.holds(t, bucket, file) {
				t.Errorf("the bucket hasn't got %s", file.Key)
			}
		}
		later := f.keeps(t, b, "a file once they are there")
		if f.holds(t, onBroker, later) || !f.holds(t, bucket, later) {
			t.Error("a new file goes where they were")
		}

		f.wants(t, nil)
		time.Sleep(2 * filesMoveLook)
		synctest.Wait()
		if now, _ := f.at(t); now.Version != at.Version {
			t.Errorf("once nobody says where they are to be they are in %s", storesNamed(now.Named()...))
		}
		of = f.wants(t, &onBroker)
		if at, _ = filesCome(t, f, of); storesNamed(at.Named()...) != onBroker.Identity() || !f.holds(t, onBroker, later) {
			t.Errorf("back again they are in %s", storesNamed(at.Named()...))
		}
	})
}

// A SEALED BOX MOVES FROM ONE BUCKET TO ANOTHER, and never into the broker's, which no node restores one from: it stays where it is then, and the
// files go on without it.
//
// Mutations: spare each store; spare none.
func TestNoSealedBoxGoesIntoTheBrokersBucket(t *testing.T) {
	t.Parallel()
	boot, first, second := testBootstrap(t), bucketNamed("first"), bucketNamed("second")
	synctest.Test(t, func(t *testing.T) {
		f := newFilesFleet(&boot, first, second, onBroker)
		e := f.runs(t, "node-a")
		file := f.keeps(t, e, "a file")
		box, err := e.objects.store.Put(t.Context(), strings.NewReader("a sealed box"), 1<<10, objstore.PutMeta{})
		if err != nil {
			t.Fatal(err)
		}
		f.company.boxes = map[objstore.Key]struct{}{box.Key: {}}
		d := f.moves(t, e)
		d.start(t.Context())
		t.Cleanup(d.stop)
		for _, to := range []config.StoreObjects{second, onBroker} {
			filesCome(t, f, f.wants(t, &to))
			if !f.holds(t, to, file) || f.holds(t, to, box) != (to.Backend == config.ObjectBackendS3) {
				t.Errorf("%s has the file: %t, the box: %t", to.Identity(), f.holds(t, to, file), f.holds(t, to, box))
			}
		}
	})
}

// A STORE THAT ONE NODE CAN'T USE TAKES NO FILE, and who has to see to that hears of it after half an hour, from the node that moves them alone: which
// node it is, and why. What doesn't change is written once. Whoever named the store in error takes it back at once.
//
// Mutations: go on without that node; raise it on every node; say it again at each look; raise what is over by now; count from the last look on.
func TestAStoreThatANodeCantUseTakesNoFile(t *testing.T) {
	t.Parallel()
	boot, bucket := testBootstrap(t), bucketNamed("acme")
	synctest.Test(t, func(t *testing.T) {
		f := newFilesFleet(&boot, onBroker, bucket)
		a, b := f.runs(t, "node-a"), f.runs(t, "node-b", bucket)
		file := f.keeps(t, a, "a file")
		d := f.moves(t, a)
		d.start(t.Context())
		t.Cleanup(d.stop)
		raises := func(e *Engine) []statelog.FleetSettingWaits {
			var out statelog.Reading
			e.fleetSettingsReading(time.Now(), &out)
			return out.FleetSettingsWaiting
		}
		told := time.Now()
		of := f.wants(t, &bucket)
		time.Sleep(statelog.FleetSettingAlarmAfter + time.Minute)
		synctest.Wait()
		_, is := f.at(t)
		if is.Done || is.Of != of || !strings.Contains(is.Waits, "node-b can't use "+bucket.Identity()) || is.Since.Sub(told) > filesMoveQuiet {
			t.Errorf("it is said that %+v", is)
		}
		if is.At.Sub(told) > filesMoveQuiet {
			t.Errorf("it was said again %s after they were told", is.At.Sub(told))
		}
		if f.holds(t, bucket, file) || !f.holds(t, onBroker, f.keeps(t, b, "another file")) {
			t.Error("a file went where one node can't read it")
		}
		if got := raises(a); len(got) != 1 || !got[0].Files || got[0].For < statelog.FleetSettingAlarmAfter || got[0].Waits != is.Waits {
			t.Errorf("the node that moves them raises %+v", got)
		}
		if got := raises(b); len(got) > 0 {
			t.Errorf("another raises %+v too", got)
		}
		of = f.wants(t, &onBroker)
		if at, _ := filesCome(t, f, of); len(at.Named()) != 1 || storesNamed(at.In) != onBroker.Identity() {
			t.Errorf("taken back they are in %s", storesNamed(at.Named()...))
		}
		if got := raises(a); len(got) > 0 {
			t.Errorf("with the files where they are to be it raises %+v", got)
		}
	})
}

// NODES THAT TAKE NO WORK GO ALONG, since files go through them until their engines end: each hears what comes next and says at once how far it is, the one
// that moves the files too. One that can't use the store they are to go to is waited for, by name, until it has ended.
//
// Mutations: go by the presences alone; have a drained node say how far it is at its next beat, or never.
func TestNodesThatTakeNoWorkGoAlong(t *testing.T) {
	t.Parallel()
	boot, bucket := testBootstrap(t), bucketNamed("acme")
	synctest.Test(t, func(t *testing.T) {
		f := newFilesFleet(&boot, onBroker, bucket)
		a, b := f.rests(t, "node-a"), f.rests(t, "node-b")
		file := f.keeps(t, b, "a file")
		d := f.moves(t, a)
		d.start(t.Context())
		t.Cleanup(d.stop)
		told := time.Now()
		filesCome(t, f, f.wants(t, &bucket))
		if took := time.Since(told); took >= awayTTL/3 || !f.holds(t, bucket, file) {
			t.Errorf("after %s they are said to be there, and the file is: %v; want both before a drained node's next beat", took, f.holds(t, bucket, file))
		}

		c := f.rests(t, "node-c", onBroker)
		of := f.wants(t, &onBroker)
		time.Sleep(2 * filesMoveLook)
		synctest.Wait()
		if _, is := f.at(t); is.Done || is.Of != of || !strings.Contains(is.Waits, "node-c can't use "+onBroker.Identity()) {
			t.Errorf("with a drained node that can't use the store it is said that %+v", is)
		}
		c.away.halt()
		if err := c.away.leave(t.Context()); err != nil {
			t.Fatal(err)
		}
		if at, _ := filesCome(t, f, of); storesNamed(at.Named()...) != onBroker.Identity() {
			t.Errorf("once that one has ended they are in %s", storesNamed(at.Named()...))
		}
	})
}

// slowly is a store that takes longer than from one look to the next for each object that it is asked for, and no longer than is waited for one.
type slowly struct{ objstore.Backend }

func (s slowly) Get(ctx context.Context, name string, off, n int64) (io.ReadCloser, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(filesMoveLook + 15*time.Second): //fixedwait:simulated a store that takes long
	}
	return s.Backend.Get(ctx, name, off, n)
}

// ONLY WHO HOLDS THE DUTY MOVES THE FILES. A copy goes on while nobody can say whose it is, and ends where it is another's by now, or where this node
// leaves it to one: which says so from then on. What it leaves to another it gives back. A look asks again only once the last yes is old.
//
// Mutations: move them whoever holds it; take a no for a yes at the next look; end a copy because nobody answers; go on with one that is another's, or that this node leaves to another; go on
// saying what is another's to say; ask at each look.
func TestOnlyWhoHoldsTheDutyMovesTheFiles(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		held, declines, goesOn bool
		err                    error
	}{
		"it is this node's still":    {held: true, goesOn: true},
		"nobody can say whose":       {err: coord.ErrUnavailable, goesOn: true},
		"another holds it":           {},
		"this node leaves it to one": {held: true, declines: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			boot, bucket := testBootstrap(t), bucketNamed("acme")
			synctest.Test(t, func(t *testing.T) {
				f := newFilesFleet(&boot, onBroker, bucket)
				f.stores[0].Backend = slowly{f.stores[0].Backend}
				a := f.runs(t, "node-a")
				file := f.keeps(t, a, "a file")
				recordFiles(t, f.records, coord.ObjectBackends{In: toldEntry(t, bucket), Also: []coord.ObjectBackend{toldEntry(t, onBroker)}, Closed: true})
				f.wants(t, &bucket)
				synctest.Wait()

				d, held, asked := f.moves(t, a), false, 0
				var unsaid error
				d.claim = func(context.Context) (bool, error) {
					asked++
					return held, unsaid
				}
				looks := func(want error) {
					t.Helper()
					if _, err := d.look(t.Context()); !errors.Is(err, want) {
						t.Errorf("it looks and answers %v, want %v", err, want)
					}
					synctest.Wait()
				}
				raises := func() int {
					var out statelog.Reading
					a.fleetSettingsReading(time.Now(), &out)
					return len(out.FleetSettingsWaiting)
				}
				looks(nil)
				looks(nil) // Woken again at once, it asks again.
				time.Sleep(10 * time.Minute)
				if _, is := f.at(t); is.Version != 0 || f.holds(t, bucket, file) || raises() != 0 {
					t.Fatalf("without the duty it says %+v, or copied the file", is)
				}
				held = true
				looks(nil)
				looks(nil)
				if _, is := f.at(t); is.Version == 0 || is.Done || raises() != 1 || asked != 3 {
					t.Fatalf("with the duty it says %+v, having asked for it %d times", is, asked)
				}
				time.Sleep(filesMoveLook)
				held, unsaid = tc.held, tc.err
				if tc.declines {
					d.declines = func(context.Context) declineReason { return declineReason{key: "its copy is out of service"} }
				}
				gave := false
				d.giveBack = func(context.Context) (bool, error) {
					gave = true
					return true, nil
				}
				looks(tc.err)
				if gave != tc.declines {
					t.Errorf("it gives the duty back: %v, want %v", gave, tc.declines)
				}
				time.Sleep(10 * time.Minute)
				synctest.Wait()
				if got := f.holds(t, bucket, file); got != tc.goesOn {
					t.Errorf("ten minutes later the file is there: %v, want %v", got, tc.goesOn)
				}
				if got := raises() != 0; got != tc.goesOn {
					t.Errorf("it raises what the files wait for: %v, want %v", got, tc.goesOn)
				}
			})
		})
	}
}

// WHERE A NODE CAN'T USE A STORE THAT THE FILES ARE STILL IN, ONE THAT CAN MOVES THEM: the first copies nothing from there, and would hold the duty for as
// long as it runs.
//
// Mutations: keep the duty; leave it to another without giving it back.
func TestTheFilesAreMovedByANodeThatReachesThem(t *testing.T) {
	t.Parallel()
	boot, bucket := testBootstrap(t), bucketNamed("acme")
	synctest.Test(t, func(t *testing.T) {
		f := newFilesFleet(&boot, onBroker, bucket)
		recordFiles(t, f.records, inStores(t, bucket))
		b := f.runs(t, "node-b")
		file := f.keeps(t, b, "a file")
		recordFiles(t, f.records, inStores(t, onBroker, bucket))
		a := f.runs(t, "node-a", bucket)
		moves := func(e *Engine) *filesMoveDuty {
			d, owner := f.moves(t, e), testBoot(e.id)
			d.claim = schedule.ClaimNamedDuty(f.leases, filesMoveDutyName, owner, e.id, filesMoveDutyTTL)
			d.giveBack = func(ctx context.Context) (bool, error) {
				lease, err := f.leases.Get(ctx, coord.WorkerResource(filesMoveDutyName))
				if err != nil || lease == nil || lease.Owner != owner {
					return false, err
				}
				return f.leases.Release(ctx, lease.Resource, owner, lease.Epoch)
			}
			return d
		}
		first, second := moves(a), moves(b)
		if held, err := first.claim(t.Context()); err != nil || !held {
			t.Fatalf("node-a holds the duty = (%v, %v)", held, err)
		}
		for _, d := range []*filesMoveDuty{first, second} {
			d.start(t.Context())
			t.Cleanup(d.stop)
		}
		at, is := filesCome(t, f, f.wants(t, &onBroker))
		if is.Node != "node-b" || !f.holds(t, onBroker, file) || storesNamed(at.Named()...) != onBroker.Identity() {
			t.Errorf("%s says that they are in %s, and the file is there: %v", is.Node, storesNamed(at.Named()...), f.holds(t, onBroker, file))
		}
	})
}

// A NODE LEAVES THE FILES TO ANOTHER ONLY WHERE THAT ONE COULD MOVE THEM: it may hold the duty, goes by the same record, and can use every store that they
// are or may still be in. Otherwise they stay with this one, which says what they wait for, as they do while nobody can tell.
//
// Mutations: leave them to one without the company's data, to one that runs no duties, to a drained one whose roles nobody knows, to one that says nothing,
// goes by an earlier record or can't use the store either; never to a drained one; count a store that is only to come; leave them while nobody can tell.
func TestWhomANodeLeavesTheFilesTo(t *testing.T) {
	t.Parallel()
	boot, bucket := testBootstrap(t), bucketNamed("acme")
	type others = func(*testing.T, *filesFleet, coord.FilesStatus)
	works := func(saying func(*coord.FilesStatus) *coord.FilesStatus, roles ...placement.NodeRole) others {
		return func(t *testing.T, f *filesFleet, is coord.FilesStatus) {
			t.Helper()
			if _, err := f.says(t.Context(), "node-b", saying(&is), roles...); err != nil {
				t.Fatal(err)
			}
		}
	}
	drained := func(roles string) others {
		return func(t *testing.T, f *filesFleet, is coord.FilesStatus) {
			t.Helper()
			n := isAway("node-b", coord.AwayDrained)
			n.Files, n.Roles = &is, roles
			writesAway(t.Context(), t, f.records, n)
		}
	}
	can := func(is *coord.FilesStatus) *coord.FilesStatus { return is }
	for name, tc := range map[string]struct {
		others others // which can use every store, but for what the case says
		toCome bool   // the store that this node can't use holds none of the files yet
		silent string // the question that nobody answers
		leaves bool
	}{
		"no other runs":                          {others: func(*testing.T, *filesFleet, coord.FilesStatus) {}},
		"another that can use it":                {others: works(can), leaves: true},
		"a drained one that can":                 {others: drained("data,workers"), leaves: true},
		"a drained one whose roles nobody knows": {others: drained("")},
		"one without the company's data":         {others: works(can, placement.RoleSeats, placement.RoleWorkers)},
		"one that runs no duties":                {others: works(can, placement.RoleSeats, placement.RoleData)},
		"one that says nothing":                  {others: works(func(*coord.FilesStatus) *coord.FilesStatus { return nil })},
		"one that goes by an earlier record": {others: works(func(is *coord.FilesStatus) *coord.FilesStatus {
			is.Version--
			return is
		})},
		"one that can't use it either": {others: works(func(is *coord.FilesStatus) *coord.FilesStatus {
			is.Unopened = []coord.UnopenedStore{{At: 1, Why: "no such bucket"}}
			return is
		})},
		"a store that is only to come": {others: works(can), toCome: true},
		"nobody can tell":              {others: works(can), silent: "who takes no work"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f, record := newFilesFleet(&boot, onBroker, bucket), inStores(t, onBroker, bucket)
				if tc.toCome {
					record.Next, record.Also = &record.Also[0], nil
				}
				version := recordFiles(t, f.records, record)
				e := f.engine(t, "node-a", []config.StoreObjects{bucket})
				tc.others(t, f, coord.FilesStatus{Version: version})
				e.backends.Fleet = silentTo{f.records, tc.silent}
				got := e.declinesFiles(t.Context(), nil)
				if leaves := got.key != ""; leaves != tc.leaves {
					t.Fatalf("it leaves them to another: %v (%s), want %v", leaves, got.detail, tc.leaves)
				}
				if tc.leaves && (!strings.Contains(got.detail, bucket.Identity()) || !strings.Contains(got.detail, "node-b can")) {
					t.Errorf("it says that %s", got.detail)
				}
			})
		})
	}
}

// silentTo is a store that says nothing to one question until who asks it gives up.
type silentTo struct {
	sharedFleet
	to string
}

func (u silentTo) ask(ctx context.Context, question string) error {
	if question != u.to {
		return nil
	}
	<-ctx.Done()
	return ctx.Err()
}

func (u silentTo) FleetSettings(ctx context.Context) (coord.FleetSettings, bool, error) {
	if err := u.ask(ctx, "what is wanted"); err != nil {
		return coord.FleetSettings{}, false, err
	}
	return u.sharedFleet.FleetSettings(ctx)
}

func (u silentTo) FilesMove(ctx context.Context) (coord.FilesMove, bool, error) {
	if err := u.ask(ctx, "how far they are"); err != nil {
		return coord.FilesMove{}, false, err
	}
	return u.sharedFleet.FilesMove(ctx)
}

func (u silentTo) SetFilesMove(ctx context.Context, m coord.FilesMove) (coord.FilesMove, bool, error) {
	if err := u.ask(ctx, "that they are farther"); err != nil {
		return coord.FilesMove{}, false, err
	}
	return u.sharedFleet.SetFilesMove(ctx, m)
}

func (u silentTo) ObjectBackends(ctx context.Context) (coord.ObjectBackends, bool, error) {
	if err := u.ask(ctx, "where they are"); err != nil {
		return coord.ObjectBackends{}, false, err
	}
	return u.sharedFleet.ObjectBackends(ctx)
}

func (u silentTo) SetObjectBackends(ctx context.Context, b coord.ObjectBackends) (coord.ObjectBackends, bool, error) {
	if err := u.ask(ctx, "the next step"); err != nil {
		return coord.ObjectBackends{}, false, err
	}
	return u.sharedFleet.SetObjectBackends(ctx, b)
}

func (u silentTo) NodesAway(ctx context.Context) (coord.NodesAway, error) {
	if err := u.ask(ctx, "who takes no work"); err != nil {
		return coord.NodesAway{}, err
	}
	return u.sharedFleet.NodesAway(ctx)
}

func (u silentTo) NodeStatusRecords(ctx context.Context, read coord.NodeStatusRead) ([]coord.NodeStatusRecord, error) {
	if err := u.ask(ctx, "what the nodes say"); err != nil {
		return nil, err
	}
	return u.sharedFleet.NodeStatusRecords(ctx, read)
}

// NO QUESTION HOLDS A LOOK UP FOR LONG: a store that doesn't answer ends it, and the next look asks again.
//
// Mutation: ask without a bound.
func TestALookAtTheFilesNeverHangs(t *testing.T) {
	t.Parallel()
	boot, bucket := testBootstrap(t), bucketNamed("acme")
	for _, question := range []string{"what is wanted", "how far they are", "that they are farther", "where they are", "the next step", "who takes no work",
		"what the nodes say"} {
		t.Run(question, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newFilesFleet(&boot, onBroker, bucket)
				a := f.runs(t, "node-a")
				f.wants(t, &bucket)
				asks := &Engine{id: a.id, boot: &boot, objects: a.objects,
					backends: &Backends{Fleet: silentTo{f.records, question}, Coord: f.leases, Objects: a.backends.Objects}}
				d, asked := f.moves(t, asks), time.Now()
				if _, err := d.look(t.Context()); !errors.Is(err, context.DeadlineExceeded) || time.Since(asked) > filesMoveAsk {
					t.Errorf("after %s it answers %v", time.Since(asked), err)
				}
			})
		})
	}
}

// WHAT NOBODY CAN TELL OF THE FILES IS SAID, to whoever asks how far they are and by the alarm: or else the word before it stands, as if somebody still
// brought them. Of files that are where they are to be, or that nobody ever wanted elsewhere, a look that fails says nothing.
//
// Mutations: leave it to the log; say it of files that are where they are to be, or that nobody wants elsewhere, or as the node stops; count the time anew
// at each such look; forget which record they went by, or that what they left behind is to go.
func TestWhatNobodyCanTellOfTheFilesIsSaid(t *testing.T) {
	t.Parallel()
	boot, bucket := testBootstrap(t), bucketNamed("acme")
	synctest.Test(t, func(t *testing.T) {
		f := newFilesFleet(&boot, onBroker, bucket)
		a, silence := f.runs(t, "node-a"), silentTo{f.records, "what the nodes say"}
		e := &Engine{id: a.id, boot: &boot, objects: a.objects, backends: &Backends{Fleet: silence, Coord: f.leases, Objects: a.backends.Objects}}
		d := f.moves(t, e)
		looks := func(fails bool) coord.FilesMove {
			t.Helper()
			synctest.Wait()
			if _, err := d.look(t.Context()); (err != nil) != fails {
				t.Errorf("it looks and answers %v", err)
			}
			_, is := f.at(t)
			return is
		}
		if is := looks(true); is.Version != 0 {
			t.Errorf("of files that nobody ever wanted elsewhere it is said that %+v", is)
		}
		of, record := f.wants(t, &bucket), a.backends.Objects.Record().Version
		stopped, stop := context.WithCancel(t.Context())
		stop()
		synctest.Wait()
		_, err := d.look(stopped)
		if _, is := f.at(t); err == nil || is.Version != 0 {
			t.Errorf("a node that stops says %+v, and answers %v", is, err)
		}
		said := looks(true)
		if said.Of != of || said.Record != record || said.Done || said.Since.IsZero() || !strings.HasPrefix(said.Waits, "what comes next can't be told: ") ||
			!strings.Contains(said.Waits, "read what the nodes say") {
			t.Errorf("it is said that %+v", said)
		}
		time.Sleep(statelog.FleetSettingAlarmAfter)
		if is := looks(true); is.Version != said.Version {
			t.Errorf("half an hour later it is said that %+v, want what was said before", is)
		}
		var out statelog.Reading
		e.fleetSettingsReading(time.Now(), &out)
		if got := out.FleetSettingsWaiting; len(got) != 1 || !got[0].Files || got[0].For < statelog.FleetSettingAlarmAfter || got[0].Waits != said.Waits ||
			got[0].Want != filesSaid(bucket) {
			t.Errorf("it raises %+v", got)
		}

		e.backends.Fleet = f.records
		is := looks(false)
		for range 20 {
			if is.Done {
				break
			}
			time.Sleep(filesMoveStep)
			is = looks(false)
		}
		if !is.Done || is.Of != of || is.Waits != "" {
			t.Fatalf("once the nodes are heard it is said that %+v", is)
		}
		e.backends.Fleet = silence
		if later := looks(true); later.Version != is.Version {
			t.Errorf("of files that are where they are to be it is said that %+v", later)
		}
		f.wants(t, nil)
		if later := looks(true); later.Version != is.Version {
			t.Errorf("of files that nobody wants elsewhere any more it is said that %+v", later)
		}
		is.Emptying = &coord.FilesEmptying{Bytes: 5, From: a.FleetTime().DeadlineIn(filesStayBehind)}
		if _, ok, err := f.records.SetFilesMove(t.Context(), is); err != nil || !ok {
			t.Fatalf("SetFilesMove = (%v, %v)", ok, err)
		}
		of = f.wants(t, &config.StoreObjects{Backend: "tape"})
		later := looks(true)
		if later.Of != of || later.Record != is.Record || later.Done || !strings.Contains(later.Waits, "store.objects") || later.Emptying == nil ||
			later.Emptying.Bytes != 5 {
			t.Errorf("of a store that only a later build knows it is said that %+v", later)
		}
	})
}

// EVERY SETTING OF WHERE THE FILES ARE IS GONE BY, the credentials as the names that somebody gave them: one that was left out would send them elsewhere,
// or nowhere.
//
// Mutations: leave one out; say nothing of who has to be told.
func TestEverySettingOfWhereTheFilesAreIsGoneBy(t *testing.T) {
	t.Parallel()
	all := config.StoreObjects{Backend: config.ObjectBackendS3, S3: config.S3Bucket{Endpoint: "https://s3.example.com", Region: "eu-1",
		Bucket: "acme", Prefix: "files/", PathStyle: true, AccessKeyID: "${FILES_ID}", SecretAccessKey: "${FILES_KEY}"}}
	raw, err := json.Marshal(map[string]any{"store": map[string]any{"objects": all}})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range config.Settings() {
		if !config.OfFiles(s.Path) {
			continue
		}
		var at any
		if err = json.Unmarshal(raw, &at); err != nil {
			t.Fatal(err)
		}
		for name := range strings.SplitSeq(s.Path, ".") {
			in, _ := at.(map[string]any)
			at = in[name]
		}
		if at == nil {
			t.Errorf("the case says nothing of %s", s.Path)
		}
	}
	wish, err := filesWished(coord.FleetSettings{Settings: raw})
	if err != nil || wish == nil || !wish.Told {
		t.Fatalf("the files are to be in %+v (%v)", wish, err)
	}
	if got, err := storeObjectsOf(*wish); err != nil || got != all {
		t.Errorf("the files are to be in %+v (%v), want %+v", got, err, all)
	}
	for name, settings := range map[string]string{"nothing": `{}`, "how much the broker's bucket may hold": `{"store":{"objects":{"nats_max_bytes":2147483648}}}`} {
		if wish, err = filesWished(coord.FleetSettings{Settings: json.RawMessage(settings)}); err != nil || wish != nil {
			t.Errorf("where the settings say %s the files are to be in %+v (%v)", name, wish, err)
		}
	}
	if _, err = filesWished(coord.FleetSettings{Settings: json.RawMessage(`{"store":{"objects":{"backend":"tape"}}}`)}); err == nil {
		t.Error("a store of a later build is passed over")
	}
}

// SOMEBODY IS TOLD THAT THE FILES COME NO NEARER ONCE THEY DON'T: whatever was copied has brought them nearer, and what is found there has while nothing
// is waited for. A pass that is run again for a file that no store gives back finds all the others each time.
//
// Mutations: count what is found whatever is waited for; count what a pass had found before; take another holder's pass for a step back; count only one
// at the same record.
func TestWhenTheFilesHaveComeNearer(t *testing.T) {
	t.Parallel()
	noon := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	pass := func(record uint64, held, copied int, ended time.Time) *coord.FilesPass {
		return &coord.FilesPass{Record: record, Held: coord.FilesAmount{Files: held}, Copied: coord.FilesAmount{Files: copied}, Ended: ended}
	}
	const waits = "no object store gives \"plan.md\" back whole"
	for name, tc := range map[string]struct {
		was, is *coord.FilesPass
		waits   string
		want    bool
	}{
		"no pass yet":                              {},
		"one that found nothing yet":               {is: pass(7, 0, 0, time.Time{})},
		"one that found a file":                    {is: pass(7, 1, 0, time.Time{}), want: true},
		"one that copied a file":                   {is: pass(7, 0, 1, time.Time{}), want: true},
		"as far as it was":                         {was: pass(7, 3, 1, time.Time{}), is: pass(7, 3, 1, time.Time{})},
		"one more copied":                          {was: pass(7, 3, 1, time.Time{}), is: pass(7, 3, 2, time.Time{}), want: true},
		"one more found":                           {was: pass(7, 3, 1, time.Time{}), is: pass(7, 4, 1, time.Time{}), want: true},
		"one more found, with one waited for":      {was: pass(7, 3, 1, time.Time{}), is: pass(7, 4, 1, time.Time{}), waits: waits},
		"one more copied, with one waited for":     {was: pass(7, 3, 1, time.Time{}), is: pass(7, 3, 2, time.Time{}), waits: waits, want: true},
		"over since, as far as it was":             {was: pass(7, 3, 1, time.Time{}), is: pass(7, 3, 1, noon)},
		"over before":                              {was: pass(7, 3, 1, noon), is: pass(7, 3, 1, noon)},
		"run again for the one that is waited for": {was: pass(7, 3, 1, noon), is: pass(7, 4, 0, time.Time{}), waits: waits},
		"run again, and that one copied":           {was: pass(7, 3, 1, noon), is: pass(7, 4, 1, time.Time{}), waits: waits, want: true},
		"another holder's, begun anew":             {was: pass(7, 30, 9, time.Time{}), is: pass(7, 2, 0, time.Time{}), want: true},
		"at another record":                        {was: pass(6, 1, 0, time.Time{}), is: pass(7, 1, 0, time.Time{}), want: true},
	} {
		if got := nearer(tc.was, tc.is, tc.waits); got != tc.want {
			t.Errorf("%s: they have come nearer: %v, want %v", name, got, tc.want)
		}
	}
}

// SINCE WHEN THE FILES COME NO NEARER outlives the node that moves them, and begins anew once they are told anew, or a step is made.
//
// Mutations: count from each look on; go on counting from before a change of the settings, or a step; count what is done.
func TestSinceWhenTheFilesComeNoNearer(t *testing.T) {
	t.Parallel()
	noon := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	d := &filesMoveDuty{node: "node-b", now: func() time.Time { return noon }}
	was := coord.FilesMove{Of: 3, Record: 7, Since: noon.Add(-time.Hour), Waits: "node-c is away", Node: "node-a", At: noon.Add(-time.Hour), Version: 12,
		Pass: &coord.FilesPass{Record: 6, Copied: coord.FilesAmount{Files: 4}}, Extra: map[string]json.RawMessage{"later": json.RawMessage(`1`)}}
	at := func(record uint64, waits string) move.Progress {
		return move.Progress{Record: coord.ObjectBackends{Version: record}, Step: move.Step{Waits: waits}}
	}
	for name, tc := range map[string]struct {
		of   uint64
		was  coord.FilesMove
		at   move.Progress
		want time.Time
	}{
		"as before":           {of: 3, was: was, at: at(7, "node-c is away"), want: was.Since},
		"with another reason": {of: 3, was: was, at: at(7, "node-d is away"), want: was.Since},
		"told anew":           {of: 4, was: was, at: at(7, "node-c is away"), want: noon},
		"a step farther":      {of: 3, was: was, at: at(8, "node-c is away"), want: noon},
		"done":                {of: 3, was: was, at: at(7, "")},
		"after it was done":   {of: 3, was: coord.FilesMove{Of: 3, Record: 7, Done: true}, at: at(7, "node-c is away"), want: noon},
	} {
		is := d.stands(tc.of, tc.was, tc.at)
		if !is.Since.Equal(tc.want) || is.Done != tc.want.IsZero() || is.Of != tc.of || is.Record != tc.at.Record.Version || is.Waits != tc.at.Waits {
			t.Errorf("%s: it is said that %+v, want it since %s", name, is, tc.want)
		}
		if is.Node != "node-b" || !is.At.Equal(noon) || is.Version != tc.was.Version || is.Pass != tc.was.Pass || len(is.Extra) != len(tc.was.Extra) {
			t.Errorf("%s: of what was there before it is said that %+v", name, is)
		}
	}
}

// WHAT A PASS FOUND IS SAID BY THE FILES THAT PEOPLE KNOW, within what the record takes.
//
// Mutations: name the object alone; name every one; cut nothing.
func TestWhatAPassFoundIsSaidByItsFiles(t *testing.T) {
	t.Parallel()
	d := &filesMoveDuty{node: "node-a", now: time.Now}
	found := move.Objects{Count: 40, First: []move.Object{{Name: "files/1", NamedBy: "ENG/plan.md"}, {Name: "files/2"},
		{Name: "files/3", NamedBy: strings.Repeat("a", 2*coord.MaxFilesNamedBytes)}}}
	for range 40 {
		found.First = append(found.First, move.Object{Name: "files/more"})
	}
	ended := time.Now().UTC()
	is := d.stands(1, coord.FilesMove{}, move.Progress{Record: coord.ObjectBackends{Version: 7}, Step: move.Step{Waits: strings.Repeat("b", 2*coord.MaxFilesMoveWaitsBytes)},
		Ended: ended, Report: &move.Report{Held: objstore.Amount{Objects: 1, Bytes: 10}, Copied: objstore.Amount{Objects: 2, Bytes: 20}, Damaged: found,
			Lost: move.Objects{Count: 1, First: []move.Object{{Name: "files/4", NamedBy: "ENG/lost.md"}}}}})
	is.At = is.At.UTC()
	if err := is.Validate(); err != nil {
		t.Errorf("the record refuses it: %v", err)
	}
	p := is.Pass
	if p.Record != 7 || p.Held != (coord.FilesAmount{Files: 1, Bytes: 10}) || p.Copied != (coord.FilesAmount{Files: 2, Bytes: 20}) || !p.Ended.Equal(ended) {
		t.Errorf("the pass is said to have found %+v", p)
	}
	if p.Damaged.Count != 40 || len(p.Damaged.First) != coord.MaxFilesNamed || !slices.Equal(p.Damaged.First[:2], []string{"ENG/plan.md", "files/2"}) {
		t.Errorf("what is damaged is said as %+v", p.Damaged)
	}
	if p.Failed.Count != 0 || p.Lost.Count != 1 || !slices.Equal(p.Lost.First, []string{"ENG/lost.md"}) {
		t.Errorf("what failed is said as %+v, and what was lost as %+v", p.Failed, p.Lost)
	}
}

// A MOVE GOES BY EVERY NODE WHOSE ENGINE RUNS, taking work or not, and by what each last said of the stores as the record names them: one that hasn't said
// anything yet, or not since it started, is waited for. This one says it itself, whether or not its presence is there. What a node says of an earlier record
// is only that it goes by that.
//
// Mutations: leave out who says nothing, or who takes no work; take what a node said before it started again, or what the process before it said; count one
// that is gone, or doesn't run yet; take a node's older word; go by what the fleet has of this one; read what is said of an earlier record as said of this
// one; name the stores by another place than the one that is said.
func TestAMoveGoesByWhatEveryNodeThatRunsSays(t *testing.T) {
	t.Parallel()
	boot, bucket := testBootstrap(t), bucketNamed("acme")
	synctest.Test(t, func(t *testing.T) {
		f, ctx := newFilesFleet(&boot, onBroker), t.Context()
		e := f.engine(t, "node-a", nil)
		next := toldEntry(t, bucket)
		record := coord.ObjectBackends{In: toldEntry(t, onBroker), Next: &next, Version: 7}
		by := func(version uint64) *coord.FilesStatus {
			return &coord.FilesStatus{Version: version, Puts: 2, Signed: e.FleetTime().DeadlineIn(time.Hour),
				Unopened: []coord.UnopenedStore{{At: 1, Why: "no such bucket"}, {At: 5, Why: "of a later build"}}}
		}
		says := func(node string, is *coord.FilesStatus) (epoch int64) {
			t.Helper()
			epoch, err := f.says(ctx, node, is)
			if err != nil {
				t.Fatal(err)
			}
			return epoch
		}
		stops := func(node string, epoch int64) {
			t.Helper()
			if gone, err := f.leases.Release(ctx, coord.NodeResource(node), testBoot(node), epoch); err != nil || !gone {
				t.Fatalf("%s stops = (%v, %v)", node, gone, err)
			}
		}
		rests := func(node, boot string, state coord.AwayState, good time.Duration, is *coord.FilesStatus) {
			t.Helper()
			n := isAway(node, state)
			n.Boot, n.Until, n.Files = boot, clockHere().DeadlineIn(good), is
			writesAway(ctx, t, f.records, n)
		}
		says("node-b", by(7))
		says("node-c", by(6))
		stops("node-d", says("node-d", by(7)))
		stops("node-e", says("node-e", by(7)))
		says("node-e", nil)
		says("node-f", nil)
		rests("node-g", testBoot("node-g"), coord.AwayDrained, time.Hour, by(7))
		rests("node-h", testBoot("node-h"), coord.AwayStarting, time.Hour, nil)
		says("node-i", by(7)) // Which was killed, and its next process joins the others.
		rests("node-i", "node-i:boot-2", coord.AwayJoining, time.Hour, by(6))
		says("node-j", by(7)) // Which was just told to drain, and holds its presence still.
		rests("node-j", testBoot("node-j"), coord.AwayDraining, time.Hour, by(6))
		rests("node-k", testBoot("node-k"), coord.AwayDrained, -time.Second, by(7))
		rests("node-l", testBoot("node-l"), coord.AwayWaiting, time.Hour, nil)
		nodes, err := e.filesNodes(ctx, record)
		if err != nil {
			t.Fatal(err)
		}
		got, names := map[string]*objwhereabouts.State{}, []string(nil)
		for _, n := range nodes {
			got[n.Name], names = n.Says, append(names, n.Name)
		}
		if want := []string{"node-a", "node-b", "node-c", "node-e", "node-f", "node-g", "node-i", "node-j", "node-l"}; !slices.Equal(names, want) {
			t.Fatalf("it goes by %v, want %v", names, want)
		}
		if is, own := got["node-a"], e.backends.Objects.State().Version; is == nil || is.Version != own {
			t.Errorf("this node says %+v, want that it goes by the record at %d", is, own)
		}
		for _, name := range []string{"node-e", "node-f", "node-l"} {
			if got[name] != nil {
				t.Errorf("%s says %+v, want nothing", name, got[name])
			}
		}
		for _, name := range []string{"node-c", "node-i"} {
			if is := got[name]; is == nil || is.Version != 6 || is.Puts != 2 || len(is.Unopened) > 0 || !is.Signed.IsZero() {
				t.Errorf("%s, which goes by an earlier record, says %+v", name, is)
			}
		}
		for _, name := range []string{"node-b", "node-g", "node-j"} {
			is := got[name]
			if is == nil || is.Version != 7 || is.Puts != 2 || time.Until(is.Signed) > time.Hour || time.Until(is.Signed) < time.Hour-time.Minute {
				t.Errorf("%s says %+v", name, is)
				continue
			}
			if len(is.Unopened) != 1 || is.Unopened[0].Name != bucket.Identity() || is.Unopened[0].Why.Error() != "no such bucket" {
				t.Errorf("%s says that it can't use %+v", name, is.Unopened)
			}
		}
	})
}

// aBroker is one whose bucket takes most, or isn't told of.
type aBroker struct {
	queue.EventQueue
	most uint64
	err  error
}

func (b aBroker) FleetStream(_ context.Context, name string) (jetstream.FleetStream, error) {
	if name != natsobj.Stream {
		return jetstream.FleetStream{}, errors.New("no stream of the files")
	}
	return jetstream.FleetStream{Name: name, MaxBytes: b.most}, b.err
}

// THE FILES GO TO THE BROKER ONLY WHERE ITS BUCKET HAS ROOM FOR ALL THAT COMES ALONG, with a fifth of it left as its own alarm wants it, and whoever has
// to give it more reads how. What nobody can say yet is waited for as well, never taken for room, and so is a bucket that is gone. Beforehand there may be none yet: then it is the one that this node would make, and it has whatever is given with the files. A provider's has all
// that it needs.
//
// Mutations: go by their bytes alone; by what the company is owed alone; let them fill it to the brim; take an unread count, or a broker that doesn't
// answer, for room; hold them to a limit that there is none of; hold a provider's bucket to the broker's; let them
// go where there is none; have none beforehand keep them; go by what it takes now where it is given more, or less, or where it rests: it is given
// room before a file goes there, and is judged by that then.
func TestTheFilesGoToTheBrokerOnlyWhereTheyFit(t *testing.T) {
	t.Parallel()
	if statelog.ObjectsHeadroomAlarmFraction != 0.2 {
		t.Errorf("the bucket's alarm wants another share of it free than the fifth that bucketLacks speaks of: %v", statelog.ObjectsHeadroomAlarmFraction)
	}
	const gib = 1 << 30
	needs := natsobj.RoomFor(3000, 10*gib)
	enough := needs // or more: the smallest bucket that a fifth of stays free of them
	for allBut(statelog.ObjectsHeadroomAlarmFraction, uint64(enough)) < uint64(needs) {
		enough += max(1, needs-int64(allBut(statelog.ObjectsHeadroomAlarmFraction, uint64(enough))))
	}
	short := enough - 1
	for name, tc := range map[string]struct {
		to     config.StoreObjects
		broker queue.EventQueue
		file   int64 // what this node's own gives the bucket
		ahead  bool  // that they are only to go there, with given for it
		given  int64
		none   bool
		silent bool
		says   string
	}{
		"they just fit":             {to: onBroker, broker: aBroker{most: uint64(enough)}},
		"they just don't":           {to: onBroker, broker: aBroker{most: uint64(short)}, says: "`crewlet fleet set store.objects.nats_max_bytes=16GiB`"},
		"it takes whatever":         {to: onBroker, broker: aBroker{}},
		"nobody counted them":       {to: onBroker, broker: aBroker{most: 100 * gib}, none: true, says: "isn't known yet"},
		"no word of the count":      {to: onBroker, broker: aBroker{most: 100 * gib}, silent: true, says: "how much room the files need can't be told"},
		"no word of the bucket":     {to: onBroker, broker: aBroker{err: errors.New("no such stream")}, says: "how much the broker's bucket may take can't be told"},
		"it is gone":                {to: onBroker, broker: aBroker{err: natsjs.ErrStreamNotFound}, file: enough, says: "the broker has no bucket"},
		"there is no bucket yet":    {ahead: true, broker: aBroker{err: natsjs.ErrStreamNotFound}, file: enough},
		"and it would be too small": {ahead: true, broker: aBroker{err: natsjs.ErrStreamNotFound}, file: short, says: "`crewlet fleet set"},
		"it is given just enough":   {ahead: true, broker: aBroker{most: 1}, given: enough},
		"it is given too little":    {ahead: true, broker: aBroker{most: 100 * gib}, given: short, says: "`crewlet fleet set"},
		"it rests":                  {to: onBroker, broker: aBroker{most: natsobj.AtRest}, none: true},
		"it rests, and is to fit":   {ahead: true, broker: aBroker{most: natsobj.AtRest}, file: enough},
		"it rests, and isn't":       {ahead: true, broker: aBroker{most: natsobj.AtRest}, file: short, says: "`crewlet fleet set"},
		"it rests, given enough":    {ahead: true, broker: aBroker{most: natsobj.AtRest}, given: enough},
		"to a provider's":           {to: bucketNamed("acme"), broker: aBroker{most: 1}, none: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := coordmemory.NewFleet()
			e := &Engine{backends: &Backends{Fleet: fleet, Queue: tc.broker, Objects: filesTold(t, fleet, onBroker)},
				boot: &config.Bootstrap{Store: config.Store{Objects: config.StoreObjects{NatsMaxBytes: tc.file}}}}
			if !tc.none {
				if err := fleet.RecordStorageCount(t.Context(), coord.StorageCount{Node: "node-a", Files: 2000, Bytes: 6 * gib, OtherFiles: 1000, OtherBytes: 4 * gib,
					CountedAt: time.Now().UTC()}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.silent {
				e.backends.Fleet = silentCount{fleet}
			}
			var says string
			var err error
			if tc.ahead {
				says = e.brokerLacks(t.Context(), tc.given, true)
			} else {
				says, err = e.filesHindered(t.Context(), nil, toldEntry(t, tc.to), false)
			}
			if err != nil || (tc.says == "") != (says == "") || !strings.Contains(says, tc.says) {
				t.Errorf("the files are kept from it by %q (%v), want %q", says, err, tc.says)
			}
		})
	}
}

// THE FIRST FILE GOES TO THE BROKER ONCE EACH OF ITS SERVERS THAT RUNS WRITES ITS COPY OF THE BUCKET, or else one that refused it the room would go on
// without, with a copy fewer than anybody knows of: whoever has to see to that reads which one it is, and how. One that is away or still catching up is in
// nobody's way. Nobody is asked before the files are about to go there, nor once they were there: they go back at once from a store that fails them.
//
// Mutations: go by the leader's word; wait for one that is away, or behind; take one that says nothing, or none that can be asked, for one that writes its
// own; leave out what to do; ask beforehand, or on the way back.
func TestTheFilesGoToTheBrokerOnceEachServerWritesItsCopy(t *testing.T) {
	t.Parallel()
	holds := func(last uint64, stopped bool) map[string]shortcopy.Copy {
		return map[string]shortcopy.Copy{natsobj.Stream: {Last: last, MaxBytes: 8 * gibibyte, Stopped: stopped, Whole: last == 100}}
	}
	const its = " its copy of " + natsobj.Stream + ": restart it with `crewlet fleet restart node-b`"
	for name, tc := range map[string]struct {
		says  *shortcopy.Member // what node-b does, nil for nothing
		away  []string
		rests bool // the bucket keeps no room yet
		fails error
		want  string
	}{
		"each writes its own":      {says: &shortcopy.Member{Limit: -1, Copies: holds(100, false)}},
		"it is given room first":   {says: &shortcopy.Member{Limit: -1}, rests: true},
		"one is still catching up": {says: &shortcopy.Member{Limit: -1, Copies: holds(10, false)}},
		"one is away":              {away: []string{"node-b"}},
		"one hasn't opened it":     {says: &shortcopy.Member{Limit: -1}, want: "node-b hasn't opened" + its},
		"one hasn't the room for it": {says: &shortcopy.Member{Limit: 6 * gibibyte}, want: "node-b hasn't opened its copy of " + natsobj.Stream +
			": it may store 6.0 GiB, less than the 8.0 GiB that its streams may take together: " + moreRoom},
		"one writes it no more": {says: &shortcopy.Member{Limit: -1, Copies: holds(100, true)}, want: "node-b no longer writes" + its},
		"one says nothing":      {want: "node-b doesn't say what it has of " + natsobj.Stream},
		"nobody can be asked":   {fails: errStoreDown, want: "the broker's servers don't say what they hold: "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, e := serversOf(t, fleetServers, tc.away...)
			seen := e.backends.broker.(*fakeMember)
			seen.storesOK = tc.fails
			for _, node := range []string{"node-a", "node-c"} {
				seen.stores = append(seen.stores, shortcopy.Member{Node: node, Limit: -1, Copies: holds(100, false)})
			}
			if tc.says != nil {
				tc.says.Node = "node-b"
				seen.stores = append(seen.stores, *tc.says)
			}
			broker := streamsOf(t, map[string]uint64{natsobj.Stream: 0})
			broker.has(natsobj.Stream, 3)
			broker.streams[natsobj.Stream].MaxBytes = uint64(8 * gibibyte)
			if tc.rests {
				broker.streams[natsobj.Stream].MaxBytes = natsobj.AtRest
			}
			broker.EventQueue = e.backends.Queue // By which the others are asked.
			e.backends.Queue, e.boot = bucketServed{broker}, &config.Bootstrap{}
			if err := e.backends.Fleet.RecordStorageCount(t.Context(), coord.StorageCount{Node: "node-a", Files: 1, Bytes: 1, CountedAt: time.Now().UTC()}); err != nil {
				t.Fatal(err)
			}
			for _, anew := range []bool{true, false} {
				want := tc.want
				if !anew {
					want = "" // The others go on taking files without it.
				}
				says, err := e.filesHindered(t.Context(), nil, toldEntry(t, onBroker), anew)
				if err != nil || (says == "") != (want == "") || !strings.HasPrefix(says, want) {
					t.Errorf("where none went there yet: %t: the files are kept from it by %q (%v), want %q", anew, says, err, want)
				}
			}
			if says := e.brokerLacks(t.Context(), 0, true); says != "" {
				t.Errorf("beforehand they are by %q already", says)
			}
		})
	}
}

// FILES THAT ARE WHERE THEY ARE TO BE STAY SAID TO BE THERE while a node has yet to hear of what else the record says since, as with each step of what they
// left behind. Under other settings, or before they came, somebody waits for that node, and for one that can't use the store they do whenever it is.
//
// Mutations: have them wait for a node that only hasn't heard; take them for there under any settings, before they came, or whatever they wait for.
func TestFilesThatAreThereDontWaitForANodeToHearOfMore(t *testing.T) {
	t.Parallel()
	d := &filesMoveDuty{node: "node-a", now: func() time.Time { return time.Date(2030, 1, 7, 12, 0, 0, 0, time.UTC) }}
	const waits = "node-b hasn't said yet whether it can use it"
	for name, tc := range map[string]struct {
		was     coord.FilesMove
		unheard bool
		there   bool
	}{
		"they were there":           {was: coord.FilesMove{Of: 3, Done: true}, unheard: true, there: true},
		"under other settings":      {was: coord.FilesMove{Of: 2, Done: true}, unheard: true},
		"they were still to come":   {was: coord.FilesMove{Of: 3}, unheard: true},
		"it says that it can't yet": {was: coord.FilesMove{Of: 3, Done: true}},
	} {
		is := d.stands(3, tc.was, move.Progress{Step: move.Step{Waits: waits, Unheard: tc.unheard}})
		if is.Done != tc.there || (is.Waits == "") != tc.there || is.Since.IsZero() != tc.there {
			t.Errorf("%s: done %t, waiting for %q since %v; want them there: %t", name, is.Done, is.Waits, is.Since, tc.there)
		}
	}
}

// silentCount is a store that doesn't answer how many files there are.
type silentCount struct{ sharedFleet }

func (silentCount) StorageCount(context.Context) (coord.StorageCount, bool, error) {
	return coord.StorageCount{}, false, coord.ErrUnavailable
}

// partly is a source that can't read all of its rows.
type partly struct{ namedNothing }

func (*partly) Required(statelog.Position) []objstore.Walk { return []objstore.Walk{&incompletely{}} }

type incompletely struct{}

func (incompletely) Next(context.Context) ([]objstore.Reference, bool, error) { return nil, false, nil }

// A STORE IS LET GO ONLY BY ROWS THAT WERE ALL READ: what this node can't see of the fleet's logs, and what it can't read of its own, is said. By the same
// rows a store's files are nobody's of the company's; what this node holds by now needs no word of the others.
//
// Mutations: ask the rows alone; pass an unread row over; take an error for nothing unseen; ask the others for what needn't be current.
func TestWhatThisNodeCantReadIsSaidOfTheFiles(t *testing.T) {
	t.Parallel()
	silent := errors.New("the position register is away")
	for name, tc := range map[string]struct {
		refs   collect.References
		unseen string
		err    error
		says   string
	}{
		"it reads all":          {refs: collect.References{&namedNothing{}}},
		"a newer build's log":   {refs: collect.References{&namedNothing{}}, unseen: "node-b runs a log", says: "node-b runs a log"},
		"a row of its own":      {refs: collect.References{&partly{}}, says: "this node can't read every row that names a file"},
		"no word of the others": {refs: collect.References{&namedNothing{}}, err: silent},
	} {
		rows := filesRows{tc.refs, func(context.Context) (string, error) { return tc.unseen, tc.err }}
		says, err := rows.Lacking(t.Context(), memobj.New(), func(objstore.Reference, bool) error { return nil })
		if says != tc.says || !errors.Is(err, tc.err) {
			t.Errorf("%s: it says %q, %v; want %q, %v", name, says, err, tc.says, tc.err)
		}
		_, whole, err := rows.Named(t.Context(), []objstore.Key{objstore.KeyAt(time.Now())}, true)
		if unseen := tc.unseen != "" || tc.err != nil; whole == unseen || !errors.Is(err, tc.err) {
			t.Errorf("%s: whether every row that may name a file was read: %v, %v", name, whole, err)
		}
		if _, whole, err = rows.Named(t.Context(), nil, false); err != nil || !whole {
			t.Errorf("%s: as this node holds them: %v, %v", name, whole, err)
		}
	}
}

// WHAT THE FILES LEFT BEHIND IS RAISED PAST ITS TIME, with what keeps it, and only once they are all where they are to be: while they are on their
// way it waits for them. Nobody hears of what goes by itself: an upload that began there right before that time, the hour until the next look, and
// that look, though its time is long past, as where the fleet didn't run or the files went on elsewhere.
//
// Mutations: raise it while files are on their way; go by when it was seen, or by any other time than its own; leave out why; raise it within a day,
// while it is looked at, or while it is taken away.
func TestWhatTheFilesLeftBehindIsRaisedPastItsTime(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	left := func(ago time.Duration, done bool) *filesRaised {
		return &filesRaised{wish: toldEntry(t, bucketNamed("acme")), is: coord.FilesMove{Done: done, Since: now.Add(-100 * time.Hour),
			Emptying: &coord.FilesEmptying{Bytes: 7, From: deadlineAt(now.Add(-ago)), Waits: "something is still being put there"}}}
	}
	looked, goes := left(30*time.Hour, true), left(30*time.Hour, true)
	looked.looks, goes.is.Emptying.Waits = true, ""
	for name, tc := range map[string]struct {
		moving *filesRaised
		past   time.Duration
		bytes  int64
		waits  string
	}{
		"another node moves them":  {},
		"nothing is left":          {moving: &filesRaised{is: coord.FilesMove{Done: true}}},
		"its time is past":         {left(30*time.Hour, true), 30 * time.Hour, 7, "something is still being put there"},
		"its time is still to be":  {left(-time.Hour, true), 0, 7, "something is still being put there"},
		"files are on their way":   {moving: left(30*time.Hour, false)},
		"somebody looks at it":     {moving: looked},
		"it is being taken away":   {moving: goes},
		"the files come no nearer": {moving: &filesRaised{is: coord.FilesMove{Waits: "node-c is away"}}},
	} {
		var r fleetSettingsRaises
		r.files(tc.moving)
		var out statelog.Reading
		r.read(&config.Bootstrap{}, nil, now, fixedAt(now), &out)
		if out.FilesLeftFor != tc.past || out.FilesLeftBytes != tc.bytes || out.FilesLeftWaits != tc.waits {
			t.Errorf("%s: it raises %s, %d bytes, %q, want %s, %d, %q", name, out.FilesLeftFor, out.FilesLeftBytes, out.FilesLeftWaits, tc.past,
				tc.bytes, tc.waits)
		}
	}
	if itself := collect.PendingGrace + move.LookAgain; statelog.FilesLeftAlarmAfter <= itself {
		t.Errorf("it is raised after %s, and an upload that never ended keeps it for %s", statelog.FilesLeftAlarmAfter, itself)
	}
}

// AN ALARM SAYS WHERE THE FILES ARE TO BE AND WHAT KEEPS THEM, but for what is over by itself, and a node whose file names another store than the one
// they are in says how the whole fleet is told of it: once nobody has said that yet, and never with a credential.
//
// Mutations: raise what is over by itself; go by a file that names none; say it still once somebody has told the fleet; write the file's credentials into
// the command, or leave out that it has some.
func TestWhatIsRaisedOfWhereTheFilesAre(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	bucket := config.StoreObjects{Backend: config.ObjectBackendS3, S3: config.S3Bucket{Endpoint: "https://s3.example.com", Region: "eu-1", Bucket: "acme",
		Prefix: "the files/", PathStyle: true, AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: "example-secret"}}
	const said, typed = "the bucket acme, under the files/, at https://s3.example.com", "store.objects.backend=s3 " +
		"store.objects.s3.endpoint=https://s3.example.com store.objects.s3.region=eu-1 store.objects.s3.bucket=acme store.objects.s3.prefix='the files/' " +
		"store.objects.s3.path_style=true store.objects.s3.access_key_id='${S3_ACCESS_KEY_ID}' store.objects.s3.secret_access_key='${S3_SECRET_ACCESS_KEY}'"
	waits := func(is coord.FilesMove) *filesRaised {
		is.Since = now.Add(-time.Hour)
		return &filesRaised{is: is, wish: toldEntry(t, bucket)}
	}
	for name, tc := range map[string]struct {
		moving *filesRaised
		in     *config.StoreObjects
		own    config.StoreObjects
		set    string
		waits  []statelog.FleetSettingWaits
		notSet []statelog.FleetSettingNotSet
	}{
		"another node moves them": {},
		"something keeps them": {moving: waits(coord.FilesMove{Waits: "node-c is away"}), waits: []statelog.FleetSettingWaits{
			{Path: filesSetting, Want: said, Files: true, For: time.Hour, Waits: "node-c is away"}}},
		"what keeps them goes by": {moving: waits(coord.FilesMove{Waits: "an upload is under way", GoesBy: true})},
		"they are there":          {moving: waits(coord.FilesMove{Done: true})},
		"its file names another store": {own: bucket, notSet: []statelog.FleetSettingNotSet{
			{Path: filesSetting, File: said, Has: "the broker's own bucket", Files: true, Set: typed}}},
		"its file names the one they are in": {own: onBroker},
		"its file names none":                {in: &bucket},
		"somebody told the fleet":            {own: bucket, set: `{"store":{"objects":{"backend":"nats"}}}`},
		"somebody told it something else": {own: bucket, set: `{"stream":{"replicas":3}}`, notSet: []statelog.FleetSettingNotSet{
			{Path: filesSetting, File: said, Has: "the broker's own bucket", Files: true, Set: typed}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			set, err := config.ReadFleetSettings(json.RawMessage(tc.set))
			if err != nil {
				t.Fatal(err)
			}
			over, err := set.Over(&config.Bootstrap{})
			if err != nil {
				t.Fatal(err)
			}
			var r fleetSettingsRaises
			r.saw(fleetWanted{given: set, over: over}, coord.FleetSettingsState{}, false)
			r.files(tc.moving)
			var out statelog.Reading
			in := toldEntry(t, *cmp.Or(tc.in, &onBroker))
			r.read(&config.Bootstrap{Store: config.Store{Objects: tc.own}}, &in, now, fixedAt(now), &out)
			if !slices.Equal(out.FleetSettingsWaiting, tc.waits) || !slices.Equal(out.FleetSettingsNotSet, tc.notSet) {
				t.Errorf("it raises %+v and %+v, want %+v and %+v", out.FleetSettingsWaiting, out.FleetSettingsNotSet, tc.waits, tc.notSet)
			}
		})
	}
	if got := filesTyped(onBroker); got != "store.objects.backend=nats" {
		t.Errorf("the broker's bucket is typed as %q", got)
	}
	if got := filesNotSet(bucket, nil, config.FleetSettings{}); got != nil {
		t.Errorf("without an object store it raises %+v", got)
	}
}
