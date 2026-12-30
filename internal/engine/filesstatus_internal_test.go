package engine

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/nodebudget/nodeshape"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	objwhereabouts "github.com/crewlet/crewlet/internal/objstore/whereabouts"
)

// filesTold is a node's files as fleet's record has them from now on: they go into in and may be in each of also, and every node is told of each,
// all of which the node opens.
func filesTold(t *testing.T, fleet *coordmemory.Fleet, in config.StoreObjects, also ...config.StoreObjects) *objwhereabouts.Whereabouts {
	t.Helper()
	record, first := coord.ObjectBackends{In: toldEntry(t, in)}, aStore{in, memobj.New()}
	var others []aStore
	for _, o := range also {
		record.Also, others = append(record.Also, toldEntry(t, o)), append(others, aStore{o, memobj.New()})
	}
	recordFiles(t, fleet, record)
	return filesIn(t, fleet, first, others...)
}

// sizedOn makes e a node of roles on the from store, sized as it booted on a
// node of memory bytes (Gitlet's two cores where it serves it).
func sizedOn(t *testing.T, e *Engine, roles []string, from config.StoreObjects, memory int64) {
	t.Helper()
	boot := testBootstrap(t)
	boot.Node.Roles, boot.Store.Objects = roles, from
	e.boot, e.profile, e.gitCores = &boot, boot.Profile("node-a"), 2
	e.boxMemory.Store(&boxMemory{memory: memory, from: "/sys/fs/cgroup/memory.max",
		gitlet: slices.Contains(roles, "gitlet")})
}

// floorsOn is the least memory a seats node of e's keeps its floors on once its
// files are in objects too, from nodebudget's lines at their floors.
func floorsOn(t *testing.T, e *Engine, objects config.StoreObjects) int64 {
	t.Helper()
	return nodeFloor(t, e.budgetWith(objects))
}

// nodeFloor is the least memory a seats node whose work is n keeps its floors
// on, from nodebudget's lines at their floors.
func nodeFloor(t *testing.T, n nodebudget.Node) int64 {
	t.Helper()
	at := n.Of(0, 0)
	floor, _ := n.BoxFloor()
	memory := at.Kept() - at.Boxes + floor
	if l := n.Of(memory, 0); l.Kept() != memory {
		t.Fatalf("the premise: the lines at the floors keep %d at %d bytes", l.Kept(), memory)
	}
	return memory
}

// WHAT A NODE HOLDS, AND WHAT IT SAYS THAT IT RUNS ON, GOES BY WHERE THE FILES ARE, whatever its own file names: its memory has the buffers of
// each store that they may be in, but for one that they only go into next, and it says that they are where new ones go. How much the broker's
// bucket may hold is for its file to say.
//
// Mutations: go by the file; count what is next too, or only where new files go; say where they went before; warn of the store that the file
// names; forget how much the bucket may hold.
func TestANodeGoesByWhereTheFilesAre(t *testing.T) {
	t.Parallel()
	const gib = 1 << 30
	fleet, broker, bucket := coordmemory.NewFleet(), config.StoreObjects{Backend: config.ObjectBackendNATS}, bucketNamed("a")
	boot := testBootstrap(t)
	boot.Node.Roles, boot.Store.Objects = []string{"data", "seats"}, config.StoreObjects{Backend: config.ObjectBackendNATS, NatsMaxBytes: 5 * gib}
	boot.Stream.Type = config.StreamNATS // A fleet, which is told what a bucket on its broker costs.
	e := &Engine{boot: &boot, profile: boot.Profile("node-a"), backends: &Backends{Fleet: fleet}}
	company, err := config.ParseCompany([]byte("name: Acme\ncode:\n  backend: gitlet\nroles:\n  - name: SWE\n    handle: swe\n"))
	if err != nil {
		t.Fatal(err)
	}
	goesBy := func(when, backend, name string, warned bool, buffers int64) {
		t.Helper()
		if is := NodeInfra(e.backends.Over(&boot)); is.ObjectsBackend != backend || is.Bucket != name {
			t.Errorf("%s: it says that it runs on %q and the bucket %q, want %q and %q", when, is.ObjectsBackend, is.Bucket, backend, name)
		}
		if is := e.budgetNode(&boot).Work.ObjectBuffers; is != buffers {
			t.Errorf("%s: its memory has %d bytes of buffers, want %d", when, is, buffers)
		}
		var logs bytes.Buffer
		e.warnTiers(t.Context(), slog.New(slog.NewTextHandler(&logs, nil)), company)
		if said := strings.Contains(logs.String(), "store.objects.backend"); said != warned {
			t.Errorf("%s: that the broker keeps the company's code is said: %v, want %v\n%s", when, said, warned, logs.String())
		}
	}
	onBroker, inBucket := nodeshape.ObjectBuffers(broker), nodeshape.ObjectBuffers(bucket)
	goesBy("with no store open", "nats", "", true, onBroker)
	e.backends.Objects = filesTold(t, fleet, bucket, broker)
	goesBy("while they leave the broker", "s3", "a", false, inBucket+onBroker)
	next := toldEntry(t, bucketNamed("b"))
	record := e.backends.Objects.Record()
	record.In, record.Also, record.Next = toldEntry(t, broker), nil, &next
	recordFiles(t, fleet, record)
	e.backends.Objects = filesIn(t, fleet, aStore{broker, memobj.New()}, aStore{bucketNamed("b"), memobj.New()})
	goesBy("with a bucket to go into next", "nats", "", true, onBroker)
	if is := e.backends.Over(&boot).Store.Objects.NatsMaxBytes; is != 5*gib {
		t.Errorf("the bucket on the broker may hold %d bytes, want the 5 GiB of the node's file", is)
	}
	kept := e.backends.Objects.Kept()
	recordFiles(t, fleet, inStores(t, bucketNamed("c")))
	if moved, err := e.backends.Objects.Moved(t.Context(), kept); err != nil || !moved {
		t.Fatalf("the node hears of it: (%v, %v)", moved, err)
	}
	goesBy("once they went where it doesn't reach them", "s3", "c", false, inBucket)
}

// WHAT A MOVE OF THE FILES WAITS FOR IS ALL SAID: which record the node goes by, each store that it can't use and why, how many files it still puts
// where new ones don't go, and until when a client may. It is the same from one look to the next, or the row would be written at each.
//
// Mutations: say nothing of an address that is still good, or of one that isn't any more; stamp it anew at each look; leave out why a store
// doesn't open.
func TestANodeSaysHowFarItIsWithTheFiles(t *testing.T) {
	t.Parallel()
	reads := 0
	e := &Engine{clock: func() time.Time { // No two of its readings are of one instant.
		reads++
		return time.Now().Add(time.Duration(reads))
	}}
	if is := e.filesStatus(); is != nil {
		t.Errorf("without an object store it says %+v", is)
	}
	boot, bucket, next := testBootstrap(t), bucketNamed("a"), toldEntry(t, bucketNamed("b"))
	synctest.Test(t, func(t *testing.T) {
		fleet := coordmemory.NewFleet()
		stores := filesIn(t, fleet, aStore{Backend: memobj.New()}, aStore{bucket, memobj.New()})
		e.boot, e.backends = &boot, &Backends{Fleet: fleet, Objects: stores}
		follows := startRunning(t.Context(), func(ctx context.Context) { stores.Run(ctx, func() {}) })
		defer follows.stop()
		kept, record := stores.Kept(), stores.Record()
		if is := e.filesStatus(); !reflect.DeepEqual(is, &coord.FilesStatus{Version: record.Version}) {
			t.Errorf("with nothing under way it says %+v", is)
		}

		_, done := stores.Putting()
		stores.Signed(kept.In.Name, time.Now().Add(-time.Second))
		record.In, record.Also, record.Next = toldEntry(t, bucket), []coord.ObjectBackend{record.In}, &next
		recordFiles(t, fleet, record)
		if moved, err := stores.Moved(t.Context(), kept); err != nil || !moved {
			t.Fatalf("the node hears of it: (%v, %v)", moved, err)
		}
		synctest.Wait()
		is := e.filesStatus()
		if is.Version != stores.Record().Version || is.Version == record.Version || is.Puts != 1 || !is.Signed.Shown().IsZero() ||
			len(is.Unopened) != 1 || is.Unopened[0].At != 2 || !strings.Contains(is.Unopened[0].Why, "/b/") {
			t.Errorf("with a put under way it says %+v", is)
		}
		stores.Signed(kept.In.Name, time.Now().Add(time.Hour))
		from := e.FleetTime().DeadlineIn(time.Hour).Shown()
		is = e.filesStatus()
		to := e.FleetTime().DeadlineIn(time.Hour).Shown()
		if until := is.Signed.Shown(); !until.After(from) || !until.Before(to) {
			t.Errorf("a client may put a file there until %s, and it says until %s", to, until)
		}
		time.Sleep(time.Second)
		if again := e.filesStatus(); !reflect.DeepEqual(again, is) {
			t.Errorf("with nothing new it says %+v after %+v", again, is)
		}
		done()
		if is = e.filesStatus(); is.Puts != 0 {
			t.Errorf("with the put ended it says %+v", is)
		}
	})
}

// A NODE THAT OPENED THE NEXT STORE SAYS WHAT ELSE KEEPS IT FROM HAVING THE FILES THERE, before any goes there: a memory whose floors don't fit
// with that store's buffers beside those that it has, and backups of its own that go to the same place.
//
// Mutations: say nothing of the one, or of the other; judge the memory without the buffers that it has, or with the next store counted twice.
func TestANodeSaysWhatKeepsItFromTheNextStore(t *testing.T) {
	t.Parallel()
	next := bucketNamed("next")
	beside := next.S3
	beside.Prefix = "backups/"
	for name, tc := range map[string]struct {
		short int64
		into  config.S3Bucket
		says  string
	}{
		"nothing":                       {},
		"too little memory":             {short: 1 << 20, says: "1 MiB short"},
		"its backups in the same place": {into: next.S3, says: "backup.offsite.s3"},
		"its backups beside the files":  {into: beside},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, fleet := &Engine{}, coordmemory.NewFleet()
			sizedOn(t, e, []string{"data", "seats"}, config.StoreObjects{Backend: config.ObjectBackendNATS}, 0)
			e.boot.Backup.Offsite.S3 = tc.into
			first, err := objectBackendOf(e.boot.Store.Objects)
			if err != nil {
				t.Fatal(err)
			}
			told := toldEntry(t, next)
			recordFiles(t, fleet, coord.ObjectBackends{In: first, Next: &told})
			files := filesIn(t, fleet, aStore{e.boot.Store.Objects, memobj.New()}, aStore{next, memobj.New()})
			follows := startRunning(t.Context(), func(ctx context.Context) { files.Run(ctx, func() {}) })
			t.Cleanup(follows.stop)
			waitFor(t, "the node to open the next store", func() bool { return len(files.State().Unopened) == 0 })
			e.backends = &Backends{Fleet: fleet, Objects: files}
			e.boxMemory.Store(&boxMemory{memory: nodeFloor(t, e.budgetWith(next)) - tc.short, from: "/sys/fs/cgroup/memory.max"})
			is := e.filesStatus().Unopened
			if tc.says == "" {
				if len(is) != 0 {
					t.Errorf("it can't use %+v", is)
				}
				return
			}
			if len(is) != 1 || is[0].At != 1 || !strings.Contains(is[0].Why, tc.says) {
				t.Errorf("it says that it can't use %+v, want the next one over %q", is, tc.says)
			}
		})
	}
}

// A NODE SAYS THAT IT IS FURTHER WITH THE FILES AS IT IS, never a renew period later: whoever moves them waits for every node.
//
// Mutations: leave it out of the node's record; don't wake the writer.
func TestANodeSaysAtOnceThatItIsFurtherWithTheFiles(t *testing.T) {
	t.Parallel()
	dir, boot := t.TempDir(), testBootstrap(t)
	boot.Store.Path = filepath.Join(dir, "crewlet.db")
	next := toldEntry(t, bucketNamed("b"))
	synctest.Test(t, func(t *testing.T) {
		store := &writes{Fleet: coordmemory.NewFleet()}
		stores := filesIn(t, store.Fleet, aStore{Backend: memobj.New()})
		e := &Engine{boot: &boot, backends: &Backends{Objects: stores}}
		e.mcp = mcp.NewBridge(nil, e.sharedSupervision())
		defer func() { _, _ = e.mcp.StopAll(context.Background()) }()
		e.statusRecords.writer = newStatusRecordWriter(store, "node-a", func() (int64, bool) { return 3, true },
			e.statusRecordRows, 14*time.Second, time.Now)
		if err := e.startObjects(t.Context(), boot.Store.Path); err != nil {
			t.Fatal(err)
		}
		defer e.stopFollowingObjects()
		writer := startRunning(t.Context(), e.statusRecords.writer.run)
		defer writer.stop()
		time.Sleep(time.Second)
		synctest.Wait()
		record := stores.Record()
		record.Next = &next
		recordFiles(t, store, record)
		synctest.Wait()
		is, err := store.NodeStatusRecords(t.Context(), everyPart)
		if err != nil || len(is) != 1 || is[0].Files == nil || is[0].Files.Version != stores.Record().Version || len(is[0].Files.Unopened) != 1 {
			t.Errorf("as the record names a store that the node can't open the fleet reads %+v (%v)", is, err)
		}
	})
}
