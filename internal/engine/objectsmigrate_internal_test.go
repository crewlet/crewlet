package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/nodebudget"
	"github.com/crewlet/crewlet/internal/nodebudget/nodeshape"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/collect"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/objstore/s3obj/s3fake"
	"github.com/crewlet/crewlet/internal/statelog"
)

// migrationSource names a fixed set of objects.
type migrationSource struct {
	refs    []objstore.Reference
	copying func() // run as the pass begins its walk, or nil
}

func (*migrationSource) Name() string { return "tracker" }

func (*migrationSource) Barrier(context.Context) (statelog.Position, error) {
	return statelog.Position{}, nil
}

func (*migrationSource) Referenced(context.Context, []objstore.Key, statelog.Position) (map[objstore.Key]struct{}, bool, error) {
	return nil, false, errors.New("unused")
}

func (*migrationSource) Named(context.Context, []objstore.Key, statelog.Position) (map[objstore.Key]objstore.Reference, bool, error) {
	return nil, false, errors.New("unused")
}

func (*migrationSource) Expendable(context.Context, []objstore.Key) (map[objstore.Key]struct{}, error) {
	return nil, errors.New("unused")
}

// Required is the audit's walk, which a migration never takes: a pass that
// took it would copy nothing.
func (*migrationSource) Required(statelog.Position) []objstore.Walk { return nil }

// Moved is one walk handing every reference on its first page.
func (s *migrationSource) Moved(statelog.Position) []objstore.Walk {
	if s.copying != nil {
		s.copying()
	}
	return []objstore.Walk{&migrationWalk{refs: s.refs}}
}

// Stored counts nothing: a migration never asks it.
func (*migrationSource) Stored(context.Context, ...objstore.Standing) (objstore.Amount, bool, error) {
	return objstore.Amount{}, true, nil
}

// migrationWalk is a [migrationSource]'s one walk.
type migrationWalk struct {
	refs []objstore.Reference
	done bool
}

func (w *migrationWalk) Next(context.Context) ([]objstore.Reference, bool, error) {
	if w.done {
		return nil, true, nil
	}
	w.done = true
	return w.refs, true, nil
}

// migrationNode is an engine on the nats backend holding three named files
// and one object a derived row names, with an S3 bucket to move them to.
func migrationNode(t *testing.T, mode statelog.MaintenanceMode) (*Engine, *coordmemory.Fleet,
	*migrationSource, config.StoreObjects, *s3fake.Server) {
	t.Helper()
	fleet := coordmemory.NewFleet()
	if _, err := agreeObjects(t.Context(), fleet, config.StoreObjects{}); err != nil {
		t.Fatal(err)
	}
	store, err := objstore.NewStore(memobj.New())
	if err != nil {
		t.Fatal(err)
	}
	src := &migrationSource{}
	for _, named := range []struct {
		body     string
		standing objstore.Standing
	}{{"one", objstore.Required}, {"two", objstore.Required}, {"three", objstore.Required},
		{"an index", objstore.Derived}} {
		o, err := store.Put(t.Context(), strings.NewReader(named.body), 1<<10, objstore.PutMeta{})
		if err != nil {
			t.Fatal(err)
		}
		src.refs = append(src.refs, objstore.Reference{Object: o, NamedBy: "ENG/" + named.body,
			Standing: named.standing})
	}
	srv := s3fake.Start(t, "files")
	var objects config.StoreObjects
	objects.Backend = config.ObjectBackendS3
	objects.S3 = config.S3Bucket{Endpoint: srv.URL, Region: "us-east-1", Bucket: "files",
		Prefix: "acme/", PathStyle: true, AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: "example-secret"}
	// THE LEASES TOO, which a final pass reads to know who the fleet counts
	// before it asks what this build cannot see ([Engine.unseen]).
	e := &Engine{id: "data-a", mode: mode,
		backends: &Backends{Fleet: fleet, Coord: coordmemory.New(),
			Objects: filesIn(t, fleet, aStore{Backend: memobj.New()})},
		objects: &objectStore{store: store}}
	return e, fleet, src, objects, srv
}

// THE FILES GO ONE WAY AT A TIME: while the fleet's record names another store beside the one that new ones go into, some may be there, which a pass
// doesn't read, or are about to go there. Nothing is copied, nor is the record another.
//
// Mutations: copy all the same; look at the stores that files were in alone.
func TestNoFileIsMigratedWhileTheyMoveAlready(t *testing.T) {
	t.Parallel()
	broker, other := config.StoreObjects{}, bucketNamed("other")
	next, ahead := inStores(t, other).In, inStores(t, broker)
	ahead.Next = &next
	for name, record := range map[string]coord.ObjectBackends{
		"some may be in another": inStores(t, broker, other), "they go into another": ahead} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, fleet, src, objects, srv := migrationNode(t, statelog.ModeNormal)
			version := recordFiles(t, fleet, record)
			e.backends.Objects = filesIn(t, fleet, aStore{broker, memobj.New()}, aStore{other, memobj.New()})
			for _, final := range []bool{false, true} {
				_, err := e.migrateTo(t.Context(), final, objects, collect.References{src}, ObjectMigrationReport{From: "nats", To: objects.Identity()})
				if !errors.Is(err, ErrMigrationRefused) || !strings.Contains(err.Error(), "already") {
					t.Errorf("a pass that is the last: %v, answered %v, want a refusal", final, err)
				}
			}
			is, _, err := fleet.ObjectBackends(t.Context())
			if err != nil || is.Version != version || len(srv.Keys()) != 0 {
				t.Errorf("the record is %+v (%v) and the bucket holds %q, want nothing done", is, err, srv.Keys())
			}
		})
	}
}

// A FINAL PASS IS REFUSED WHILE A NEWER BUILD'S ROWS MAY NAME A FILE: a data
// node the fleet counts running a log this build does not know is a refusal
// naming that log, before anything is copied or sealed. It says to run one build
// everywhere, never one that knows the log: that may be an older one, the log
// retired since.
//
// Mutation: drop the question from the final pass's fence, and the fleet moves
// with the newer log's objects left in the old store.
func TestTheFinalPassWaitsForEveryDataNodeToRunAKnownBuild(t *testing.T) {
	t.Parallel()
	e, fleet, src, objects, _ := migrationNode(t, statelog.ModeMaintenance)
	if err := fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "data-b",
		Domains: map[string]coord.DomainPosition{"tracker": {}, "a_newer_log": {}}}); err != nil {
		t.Fatal(err)
	}
	report := ObjectMigrationReport{From: "nats", To: objects.Identity()}
	final, err := e.migrateTo(t.Context(), true, objects, collect.References{src}, report)
	if !errors.Is(err, ErrMigrationRefused) || !strings.Contains(err.Error(), "a_newer_log") {
		t.Fatalf("a final pass beside a newer build's log answered %v, want a refusal naming the log", err)
	}
	if said := "until every data node runs the same build. Run it again once that is settled"; !strings.HasSuffix(err.Error(), said) {
		t.Errorf("the refusal ends %q, want %q", err, said)
	}
	if final.Moved || final.Sealed {
		t.Fatalf("a refused final pass moved or sealed the store: %+v", final)
	}
	if got := recordedStore(t, fleet); got != "nats" {
		t.Fatalf("a refused final pass moved the fleet to %q", got)
	}
}

// A COPY PASS MOVES NOTHING, and the final pass moves the fleet's record
// once every object is in the bucket — the files and what a derived row
// names alike: a node still naming the broker is then told the bucket.
func TestTheFinalPassMovesTheFleetOnlyOnceEveryObjectIsCopied(t *testing.T) {
	t.Parallel()
	e, fleet, src, objects, srv := migrationNode(t, statelog.ModeNormal)
	report := ObjectMigrationReport{From: "nats", To: objects.Identity()}
	copied, err := e.migrateTo(t.Context(), false, objects, collect.References{src}, report)
	if err != nil || copied.Pass.Copied != 3 || copied.Pass.Derived.Copied != 1 || copied.Moved {
		t.Fatalf("the copy pass = %+v, %v; want three files and one derived object copied and "+
			"nothing moved", copied, err)
	}
	if got := recordedStore(t, fleet); got != "nats" {
		t.Fatalf("a copy pass moved the fleet to %q", got)
	}
	// THE FINAL PASS IS REFUSED ON A PUBLISHING NODE.
	if _, err := e.migrateTo(t.Context(), true, objects, collect.References{src}, report); !errors.Is(err, ErrMigrationRefused) {
		t.Fatalf("a final pass in normal mode answered %v, want a refusal", err)
	}
	e.mode = statelog.ModeMaintenance
	// AND WHILE A NODE MAY STILL PUBLISH.
	if err := fleet.PutAdmission(t.Context(), coord.Admission{NodeID: "data-b", Incarnation: "x", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.migrateTo(t.Context(), true, objects, collect.References{src}, report); !errors.Is(err, ErrMigrationRefused) ||
		!strings.Contains(err.Error(), `"data-b"`) {
		t.Fatalf("a final pass beside an admitted node answered %v, want a refusal naming it", err)
	} else if strings.Contains(err.Error(), "exclude") {
		// NO EXCLUSION IS OFFERED: it is a gesture on an open capacity
		// window, which a final pass is not, so the command would find
		// none. Mutation: name it again.
		t.Fatalf("a final pass beside an admitted node offered an exclusion: %v", err)
	}
	if err := fleet.ForgetAdmission(t.Context(), "data-b", "x"); err != nil {
		t.Fatal(err)
	}
	final, err := e.migrateTo(t.Context(), true, objects, collect.References{src}, report)
	if err != nil || !final.Moved || final.Pass.Present != 3 || final.Pass.Copied != 0 ||
		final.Pass.Derived.Present != 1 {
		t.Fatalf("the final pass = %+v, %v; want everything present and the fleet moved", final, err)
	}
	if got := recordedStore(t, fleet); got != objects.Identity() {
		t.Fatalf("after the move a node naming nats is told %q", got)
	}
	if len(srv.Keys()) != 4 {
		t.Fatalf("the bucket holds %v, want the three files and the derived object", srv.Keys())
	}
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

// floorsOn is the least memory a seats node of e's keeps its floors on while
// it copies its files to objects, from nodebudget's lines at their floors.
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

// targetAlone is the least memory a seats node of e's keeps its floors on
// holding objects' buffers in place of its own store's: the node once moved.
func targetAlone(t *testing.T, e *Engine, objects config.StoreObjects) int64 {
	t.Helper()
	boot := *e.boot
	boot.Store.Objects = objects
	return nodeFloor(t, e.budgetNode(&boot))
}

// A MIGRATION IS REFUSED WHERE THE NODE COULD NOT KEEP ITS FLOORS THROUGH THE
// PASS, before a byte is copied: its lines sized on the memory it booted with,
// its own store's buffers and the target's both counted, since the pass reads
// through the one and writes through the other. A MiB short of those floors is
// refused naming the shortfall and the memory to raise; at them the pass runs.
// From either backend to the bucket, and toward the smaller buffers alike.
//
// Mutations, each red: drop the check from migrateTo, and the pass a MiB short
// copies; count the target's buffers alone, and a MiB short of both fits.
func TestAMigrationIsRefusedWhereTheNodeCouldNotKeepItsFloorsOnTheTarget(t *testing.T) {
	t.Parallel()
	nats := config.StoreObjects{Backend: config.ObjectBackendNATS}
	var other config.StoreObjects
	other.Backend = config.ObjectBackendS3
	other.S3 = config.S3Bucket{Endpoint: "https://s3.example.com", Region: "us-east-1", Bucket: "old",
		AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: "example-secret"}
	for _, from := range []config.StoreObjects{nats, other} {
		e, _, src, objects, srv := migrationNode(t, statelog.ModeNormal)
		sizedOn(t, e, []string{"data", "seats"}, from, 0)
		at := floorsOn(t, e, objects)
		if alone := targetAlone(t, e, objects); at-alone <= 1<<20 {
			t.Fatalf("the premise: the pass's floors, %d bytes, are within a MiB of the moved node's, %d", at, alone)
		}
		report := ObjectMigrationReport{From: from.Identity(), To: objects.Identity()}
		e.boxMemory.Store(&boxMemory{memory: at - 1<<20, from: "/sys/fs/cgroup/memory.max"})
		_, err := e.migrateTo(t.Context(), false, objects, collect.References{src}, report)
		if !errors.Is(err, ErrMigrationRefused) || !errors.Is(err, ErrRunsFloorShort) {
			t.Fatalf("from %s a MiB short of the pass's floors: %v, want a refusal for the floors", from.Identity(), err)
		}
		for _, says := range []string{"1 MiB short", "give the node more memory", "/sys/fs/cgroup/memory.max"} {
			if !strings.Contains(err.Error(), says) {
				t.Errorf("from %s the refusal %q does not say %q", from.Identity(), err, says)
			}
		}
		if keys := srv.Keys(); len(keys) != 0 {
			t.Fatalf("from %s a refused pass copied %v", from.Identity(), keys)
		}
		e.boxMemory.Store(&boxMemory{memory: at, from: "/sys/fs/cgroup/memory.max"})
		if copied, err := e.migrateTo(t.Context(), false, objects, collect.References{src}, report); err != nil ||
			copied.Pass.Copied != 3 {
			t.Fatalf("from %s at the pass's floors it = %+v, %v; want three files copied", from.Identity(),
				copied, err)
		}
	}
	// TOWARD THE SMALLER BUFFERS, the same function: a node on the bucket
	// copying to nats at the floors of both keeps them, a MiB short does not.
	e := &Engine{}
	sizedOn(t, e, []string{"data", "seats"}, other, 0)
	at := floorsOn(t, e, nats)
	for memory, fits := range map[int64]bool{at: true, at - 1<<20: false} {
		e.boxMemory.Store(&boxMemory{memory: memory, from: "/sys/fs/cgroup/memory.max"})
		if err := e.memoryHolds(nats); (err == nil) != fits {
			t.Errorf("a node of %d bytes on the bucket judged for nats: %v, want fitting %v", memory, err, fits)
		}
	}
}

// A MIGRATION IS JUDGED ON THE PASS AND THE MOVED NODE TOGETHER, each term at
// the larger of the two: both stores' buffers, which the pass holds at once,
// and a seal and its restores where either store is a bucket, which a seats
// node keeps on the bucket before the move or after it. So a node the check
// passes is never refused as it restarts on the target, after the final pass
// has sealed the old store; whatever the figures, not because one store's
// buffers happen to outweigh a seal.
//
// Mutations, each red: leave the moved node's seal and restores out (nats to
// the bucket); leave the source's buffers or the target's out.
func TestAMigrationIsJudgedOnThePassAndTheMovedNodeTogether(t *testing.T) {
	t.Parallel()
	nats := config.StoreObjects{Backend: config.ObjectBackendNATS}
	var bucket config.StoreObjects
	bucket.Backend = config.ObjectBackendS3
	bucket.S3 = config.S3Bucket{Endpoint: "https://s3.example.com", Region: "us-east-1", Bucket: "files",
		AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: "example-secret"}
	onBucket := func(o config.StoreObjects) bool { return o.BackendOrDefault() == config.ObjectBackendS3 }
	for _, c := range []struct{ from, to config.StoreObjects }{
		{nats, bucket}, {bucket, nats}, {bucket, bucket}, {nats, nats},
	} {
		e := &Engine{}
		sizedOn(t, e, []string{"data", "seats"}, c.from, 0)
		judged := e.budgetWith(c.to)
		want := e.budgetNode(e.boot).Work
		want.ObjectBuffers = nodeshape.ObjectBuffers(c.from) + nodeshape.ObjectBuffers(c.to)
		want.Archives = onBucket(c.from) || onBucket(c.to)
		if judged.Work != want {
			t.Errorf("from %s to %s the pass is judged on %+v, want %+v: both stores' buffers, and a seal "+
				"and its restores where either is a bucket", c.from.Identity(), c.to.Identity(), judged.Work, want)
		}
		moved := targetAlone(t, e, c.to)
		if at := nodeFloor(t, judged); at < moved {
			t.Errorf("from %s to %s the pass's floors, %d bytes, are short of the moved node's, %d",
				c.from.Identity(), c.to.Identity(), at, moved)
		}
	}
}

// A GITLET NODE IS JUDGED ON THE LANES IT WOULD SIZE THROUGH THE PASS: at the
// least memory it keeps its floors on copying to nats, copying to the bucket,
// whose buffers are larger, is refused naming its background work's floor,
// and well past it fits.
func TestAGitletNodesMigrationIsJudgedOnItsLanes(t *testing.T) {
	t.Parallel()
	nats := config.StoreObjects{Backend: config.ObjectBackendNATS}
	var bucket config.StoreObjects
	bucket.Backend = config.ObjectBackendS3
	bucket.S3 = config.S3Bucket{Endpoint: "https://s3.example.com", Region: "us-east-1", Bucket: "files",
		AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: "example-secret"}
	e := &Engine{}
	sizedOn(t, e, []string{"data", "gitlet"}, nats, 0)
	fits := func(memory int64, objects config.StoreObjects) error {
		e.boxMemory.Store(&boxMemory{memory: memory, from: "/sys/fs/cgroup/memory.max", gitlet: true})
		return e.memoryHolds(objects)
	}
	lo, hi := int64(0), int64(16)<<30
	if err := fits(hi, bucket); err != nil {
		t.Fatalf("a Gitlet node of 16 GiB judged for the bucket: %v", err)
	}
	for hi-lo > 1<<20 {
		if mid := (lo + hi) / 2; fits(mid, nats) == nil {
			hi = mid
		} else {
			lo = mid
		}
	}
	if err := fits(hi, bucket); !errors.Is(err, ErrMaintenanceFloorShort) {
		t.Fatalf("a Gitlet node at nats' floors, %d bytes, judged for the bucket: %v, want its background's "+
			"floor refused", hi, err)
	}
}

// sealingBackend is the broker's bucket as a final pass seals it.
type sealingBackend struct {
	*memobj.Backend
	seal func()
}

func (s sealingBackend) Seal(context.Context) error { s.seal(); return nil }

// waitingDatabase stores a database in e's store and files the harness memory
// of seat that names it, answering its key.
func waitingDatabase(t *testing.T, e *Engine, fleet *coordmemory.Fleet, seat string) objstore.Key {
	t.Helper()
	o, err := e.objects.store.Put(t.Context(), strings.NewReader("what "+seat+" learned"), 1<<10, objstore.PutMeta{})
	if err != nil {
		t.Fatal(err)
	}
	created, err := fleet.CreateHarnessPending(t.Context(), coord.HarnessPending{
		HarnessPendingHead: coord.HarnessPendingHead{
			ID: coord.HarnessPendingID{Handle: seat, Harness: "codex", TakenAt: time.Now(), OpID: "op-1"},
			V:  coord.HarnessPendingVersion, Turn: "turn-1", Launch: "launch-1", Changes: 1,
			Databases: []coord.HarnessPendingDatabase{{Path: "memories.sqlite", Digest: strings.Repeat("a", 64),
				Size: 17, Object: o.Key}}}, Body: []byte("sealed")})
	if err != nil || !created {
		t.Fatalf("file what %s learned = (%v, %v), want filed", seat, created, err)
	}
	return o.Key
}

// A DATABASE THAT WAITS MOVES WITH THE FLEET, one filed while the final pass
// copied among them: no row names it yet, and the row that will is written
// against the store the fleet moved to.
//
// Mutations, each red: leave what waits out of the pass; read it before the
// bucket is sealed alone.
func TestAFinalPassMovesTheDatabasesThatWait(t *testing.T) {
	t.Parallel()
	e, fleet, src, objects, srv := migrationNode(t, statelog.ModeMaintenance)
	keys := []objstore.Key{waitingDatabase(t, e, fleet, "ada")}
	e.backends.Objects = filesIn(t, fleet, aStore{Backend: sealingBackend{Backend: memobj.New(), seal: func() {
		keys = append(keys, waitingDatabase(t, e, fleet, "bo"))
	}}})
	report := ObjectMigrationReport{From: "nats", To: objects.Identity(), Final: true}
	final, err := e.migrateTo(t.Context(), true, objects, collect.References{src}, report)
	if err != nil || !final.Moved || !final.Sealed || final.Pass.Waiting.Copied != 2 {
		t.Fatalf("the final pass = %+v, %v; want the fleet moved and both waiting databases copied", final, err)
	}
	held := srv.Keys()
	for _, key := range keys {
		if !slices.ContainsFunc(held, func(name string) bool { return strings.HasSuffix(name, key.Name()) }) {
			t.Errorf("the bucket holds %v, want the waiting database %s among them", held, key)
		}
	}
}

// AN UNREAD LIST OF WHAT WAITS MOVES NOTHING. Before the bucket is sealed the
// fleet goes on as it was; behind the seal the refusal says that it is sealed
// and what to do, since a node started on it stores nothing.
//
// Mutations, each red: take the failed listing as nothing waiting; leave the
// sealed bucket out of the second refusal.
func TestAFinalPassThatCannotReadWhatWaitsMovesNothing(t *testing.T) {
	t.Parallel()
	for _, sealed := range []bool{false, true} {
		e, fleet, src, objects, _ := migrationNode(t, statelog.ModeMaintenance)
		silence := func() { e.backends.Fleet = silentPending{coordinationStore: fleet} }
		if !sealed {
			silence()
		}
		e.backends.Objects = filesIn(t, fleet, aStore{Backend: sealingBackend{Backend: memobj.New(), seal: silence}})
		report := ObjectMigrationReport{From: "nats", To: objects.Identity(), Final: true}
		final, err := e.migrateTo(t.Context(), true, objects, collect.References{src}, report)
		if !errors.Is(err, coord.ErrUnavailable) || final.Moved || final.Sealed != sealed {
			t.Fatalf("with the list unread (behind the seal: %v) the final pass = %+v, %v; want it failed and "+
				"nothing moved", sealed, final, err)
		}
		if strings.Contains(err.Error(), "run the final pass again") != sealed {
			t.Errorf("with the bucket sealed %v the pass answered %q", sealed, err)
		}
		if got := recordedStore(t, fleet); got != "nats" {
			t.Fatalf("a failed final pass moved the fleet to %q", got)
		}
	}
}

// A FINAL PASS WAITS FOR EVERY PROCESS THAT MAY STILL STORE A FILE: one running
// seats, which on a node without data holds no admission, one that stopped and
// still keeps what its runs left, whose taker lease outlives its presence, and one
// admitted to publish. A process that is up and holds no seat is a maintenance
// node's, its taker lease included. A SEAL IS NEVER UNDONE, so one that began
// while the pass copied is refused with nothing sealed; one that began in the
// moment of the seal, behind it and before the fleet moves.
//
// Mutations, each red: drop either lease from the question; count a present
// process's taker lease; ask only ahead of the seal, or only behind it; ask
// there of the leases alone.
func TestAFinalPassWaitsForEveryProcessThatMayStillFile(t *testing.T) {
	t.Parallel()
	seat := uuid.New()
	for _, tc := range []struct {
		name      string
		resources []string
		admitted  bool
		copying   bool // it begins as the pass copies
		sealing   bool // it begins as the store is sealed
		refused   bool
	}{
		{name: "a node running seats", refused: true,
			resources: []string{coord.NodeResource("leaf-a"), coord.SeatResource(seat)}},
		{name: "a process that is stopping", refused: true, resources: []string{coord.TakerResource("leaf-a:1")}},
		{name: "a node running seats that began while the pass copied", copying: true, refused: true,
			resources: []string{coord.NodeResource("leaf-a"), coord.SeatResource(seat)}},
		{name: "a node running seats that began at the seal", sealing: true, refused: true,
			resources: []string{coord.NodeResource("leaf-a"), coord.SeatResource(seat)}},
		{name: "a data node admitted while the pass copied", copying: true, admitted: true, refused: true},
		{name: "a data node admitted at the seal", sealing: true, admitted: true, refused: true},
		{name: "a maintenance node", resources: []string{coord.NodeResource("leaf-a"), coord.TakerResource("leaf-a:1")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e, fleet, src, objects, _ := migrationNode(t, statelog.ModeMaintenance)
			begin := func() {
				for _, resource := range tc.resources {
					lease, _, err := e.backends.Coord.TryAcquire(t.Context(), resource,
						coord.AcquireOptions{Owner: "leaf-a:1", TTL: time.Minute, Ungated: true})
					if err != nil || lease == nil {
						t.Errorf("hold %s = (%v, %v), want it held", resource, lease, err)
					}
				}
				if tc.admitted {
					if err := fleet.PutAdmission(t.Context(), coord.Admission{NodeID: "leaf-a",
						Incarnation: "leaf-a:1"}); err != nil {
						t.Errorf("admit leaf-a: %v", err)
					}
				}
			}
			switch {
			case tc.copying:
				src.copying = begin
			case !tc.sealing:
				begin()
			}
			sealed := false
			e.backends.Objects = filesIn(t, fleet, aStore{Backend: sealingBackend{Backend: memobj.New(), seal: func() {
				if sealed = true; tc.sealing {
					begin()
				}
			}}})
			report := ObjectMigrationReport{From: "nats", To: objects.Identity(), Final: true}
			final, err := e.migrateTo(t.Context(), true, objects, collect.References{src}, report)
			if !tc.refused {
				if err != nil || !final.Moved {
					t.Fatalf("the final pass = %+v, %v; want the fleet moved", final, err)
				}
				return
			}
			if !errors.Is(err, ErrMigrationRefused) || !strings.Contains(err.Error(), "leaf-a") ||
				final.Moved || final.Sealed != tc.sealing || sealed != tc.sealing {
				t.Fatalf("the final pass = %+v, %v, sealed %t; want it refused naming leaf-a, sealed only where "+
					"it began at the seal", final, err, sealed)
			}
			if got := recordedStore(t, fleet); got != "nats" {
				t.Fatalf("a refused final pass moved the fleet to %q", got)
			}
		})
	}
}

// A PASS REFUSED FOR A RECORD THAT DOES NOT READ SAYS WHAT ENDS IT: no node in
// maintenance mode removes one, so waiting there never does. Mutation: hand back
// the listing's own error.
func TestAPassRefusedForAnUnreadRecordSaysWhatEndsIt(t *testing.T) {
	t.Parallel()
	e, fleet, src, objects, _ := migrationNode(t, statelog.ModeMaintenance)
	e.backends.Fleet = damagedQueue{fleet}
	e.backends.Objects = filesIn(t, fleet, aStore{Backend: sealingBackend{Backend: memobj.New(), seal: func() { t.Error("it sealed the store") }}})
	report := ObjectMigrationReport{From: "nats", To: objects.Identity(), Final: true}
	final, err := e.migrateTo(t.Context(), true, objects, collect.References{src}, report)
	if !errors.Is(err, ErrMigrationRefused) || !strings.Contains(err.Error(), "harness_pending.ada.damaged") ||
		!strings.Contains(err.Error(), "start one with `crewlet run`") || final.Moved {
		t.Errorf("the final pass = %+v, %v; want it refused naming the record and the way out", final, err)
	}
}

// damagedQueue holds one waiting record that does not read.
type damagedQueue struct{ *memoryFleet }

func (damagedQueue) HarnessPendingHeads(context.Context) ([]coord.HarnessPendingHead, error) {
	return coord.HarnessPendingListing{Unread: []coord.UnreadHarnessPending{{Key: "harness_pending.ada.damaged",
		Err: errors.New("the head under harness_pending.ada.damaged does not read")}}}.Whole()
}
