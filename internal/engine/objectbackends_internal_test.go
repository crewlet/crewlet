package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/objstore/s3obj/s3fake"
	objwhereabouts "github.com/crewlet/crewlet/internal/objstore/whereabouts"
)

// recordedStore is the identity of the store that new files go into, as the fleet's record has it.
func recordedStore(t *testing.T, fleet coord.ObjectStores) string {
	t.Helper()
	held, found, err := fleet.ObjectBackends(t.Context())
	if err != nil || !found {
		t.Fatalf("the fleet's record of where the files are reads (%v, %v)", found, err)
	}
	in, err := storeObjectsOf(held.In)
	if err != nil {
		t.Fatal(err)
	}
	return in.Identity()
}

// bucketNamed is an S3 store that nothing opens.
func bucketNamed(name string) config.StoreObjects {
	return config.StoreObjects{Backend: config.ObjectBackendS3, S3: config.S3Bucket{
		Endpoint: "http://127.0.0.1:1", Region: "us-east-1", Bucket: name, PathStyle: true}}
}

// aStore is an object store that a case's node opens, and what the fleet's record says of it.
type aStore struct {
	is config.StoreObjects
	objstore.Backend
}

// filesIn has a node's files where fleet's record says, or in first where it says nothing yet. The node opens first and others,
// whatever its own settings are.
func filesIn(t *testing.T, fleet coord.ObjectStores, first aStore, others ...aStore) *objwhereabouts.Whereabouts {
	t.Helper()
	held, err := agreeObjects(t.Context(), fleet, first.is)
	if err != nil {
		t.Fatal(err)
	}
	w, err := objwhereabouts.Open(t.Context(), objwhereabouts.Config{Records: fleet, Name: objectStoreNamed,
		Open: func(_ context.Context, entry coord.ObjectBackend) (objstore.Backend, error) {
			name, err := objectStoreNamed(entry)
			for _, s := range append(others, first) {
				if err == nil && s.is.Identity() == name {
					return s.Backend, nil
				}
			}
			return nil, fmt.Errorf("the case has no store %q: %w", name, err)
		}}, held)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// filesMoveTo has fleet's record name to as where new files go, and waits until e goes by that.
func filesMoveTo(t *testing.T, e *Engine, fleet coord.ObjectStores, to config.StoreObjects) {
	t.Helper()
	kept := e.backends.Objects.Kept()
	if err := pointObjects(t.Context(), fleet, kept.In.Name, to); err != nil {
		t.Errorf("point the record at %s: %v", to.Identity(), err)
		return
	}
	if moved, err := e.backends.Objects.Moved(t.Context(), kept); err != nil || !moved || e.backends.objectsIn() != to.Identity() {
		t.Errorf("the node goes by %s after the record names %s: (%v, %v)", e.backends.objectsIn(), to.Identity(), moved, err)
	}
}

// outrun has somebody else write the record right before each of the next writes of it: the times that are left.
type outrun struct {
	*coordmemory.Fleet
	left int
	by   func(held coord.ObjectBackends) coord.ObjectBackends
}

func (o *outrun) SetObjectBackends(ctx context.Context, b coord.ObjectBackends) (coord.ObjectBackends, bool, error) {
	if o.left > 0 {
		o.left--
		held, _, err := o.Fleet.ObjectBackends(ctx)
		if err != nil {
			return coord.ObjectBackends{}, false, err
		}
		if _, ok, err := o.Fleet.SetObjectBackends(ctx, o.by(held)); err != nil || !ok {
			return coord.ObjectBackends{}, false, errors.Join(err, errors.New("the other write did not land"))
		}
	}
	return o.Fleet.SetObjectBackends(ctx, b)
}

// EVERY NODE IS TOLD THE STORE THAT THE FIRST ONE RECORDED, whichever its own file names, and also where both came to
// record one at the same moment.
//
// Mutations: answer what this node would have recorded; give up at the first write that came before.
func TestEveryNodeIsToldTheStoreThatTheFirstOneRecorded(t *testing.T) {
	t.Parallel()
	first := func(t *testing.T, fleet coord.ObjectStores, o config.StoreObjects) string {
		t.Helper()
		held, err := agreeObjects(t.Context(), fleet, o)
		if err != nil {
			t.Fatal(err)
		}
		in, err := storeObjectsOf(held.In)
		if err != nil {
			t.Fatal(err)
		}
		return in.Identity()
	}
	fleet := coordmemory.NewFleet()
	for _, o := range []config.StoreObjects{bucketNamed("a"), bucketNamed("b"), {}} {
		if got, want := first(t, fleet, o), bucketNamed("a").Identity(); got != want {
			t.Errorf("a node whose file names %s is told %s, want the first one's, %s", o.Identity(), got, want)
		}
	}
	theirs, err := objectBackendOf(bucketNamed("theirs"))
	if err != nil {
		t.Fatal(err)
	}
	raced := &outrun{Fleet: coordmemory.NewFleet(), left: 1, by: func(coord.ObjectBackends) coord.ObjectBackends {
		return coord.ObjectBackends{In: theirs}
	}}
	if got, want := first(t, raced, bucketNamed("ours")), bucketNamed("theirs").Identity(); got != want {
		t.Errorf("a node that another came before is told %s, want %s", got, want)
	}
}

// THE RECORD IS POINTED AT ANOTHER STORE ONLY FROM THE ONE IT WAS READ TO NAME: somebody who moved the files elsewhere
// meanwhile isn't written over, and doing it again changes nothing. It names that store alone afterwards.
//
// Mutations: write whatever the record names; give up at the first write that came before; write it again where it
// says so already; leave the one on it that was to come next.
func TestTheRecordIsPointedAtAnotherStoreOnlyFromTheOneItNames(t *testing.T) {
	t.Parallel()
	ctx, a, b := t.Context(), bucketNamed("a"), bucketNamed("b")
	fleet := coordmemory.NewFleet()
	if err := pointObjects(ctx, fleet, a.Identity(), b); err == nil {
		t.Error("a record that nobody wrote was pointed elsewhere")
	}
	held, err := agreeObjects(ctx, fleet, a)
	if err != nil {
		t.Fatal(err)
	}
	next, err := objectBackendOf(bucketNamed("next"))
	if err != nil {
		t.Fatal(err)
	}
	held.Next = &next
	if _, ok, setErr := fleet.SetObjectBackends(ctx, held); setErr != nil || !ok {
		t.Fatalf("SetObjectBackends = (%v, %v)", ok, setErr)
	}
	if err := pointObjects(ctx, fleet, "nats", b); err == nil || !strings.Contains(err.Error(), a.Identity()) {
		t.Errorf("a move from another store than the record's = %v, want it refused naming the record's", err)
	}
	if got := recordedStore(t, fleet); got != a.Identity() {
		t.Fatalf("a refused move left the record at %s", got)
	}
	same := func(held coord.ObjectBackends) coord.ObjectBackends { return held }
	if err := pointObjects(ctx, &outrun{Fleet: fleet, left: 1, by: same}, a.Identity(), b); err != nil {
		t.Errorf("a move beside a write that changed nothing: %v", err)
	}
	if got := recordedStore(t, fleet); got != b.Identity() {
		t.Fatalf("the record is at %s after the move, want %s", got, b.Identity())
	}
	moved, _, _ := fleet.ObjectBackends(ctx)
	if n := len(moved.Named()); n != 1 {
		t.Errorf("the record names %d stores after the move, want that one alone", n)
	}
	if err := pointObjects(ctx, fleet, a.Identity(), b); err != nil {
		t.Errorf("the same move again: %v", err)
	}
	if again, _, _ := fleet.ObjectBackends(ctx); again.Version != moved.Version {
		t.Error("the same move again wrote the record again")
	}
	if err := pointObjects(ctx, &outrun{Fleet: fleet, left: recordTries, by: same}, b.Identity(), a); !errors.Is(err, errRecordContended) {
		t.Errorf("a move that others came before each time = %v, want it given up", err)
	}
}

// A NODE THAT CAN'T TELL WHERE THE FILES ARE DOESN'T START: a later build may have named a store in words this one
// doesn't know, and an upload of this node would go where nobody looks.
//
// Mutation: read a store's settings past what this build knows.
func TestANodeThatCantReadWhereTheFilesAreDoesntStart(t *testing.T) {
	t.Parallel()
	for name, settings := range map[string]string{
		"a setting of a later build": `{"backend":"nats","later":1}`,
		"a store of a later build":   `{"backend":"tape"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := coordmemory.NewFleet()
			if _, ok, err := fleet.SetObjectBackends(t.Context(), coord.ObjectBackends{
				In: coord.ObjectBackend{Settings: json.RawMessage(settings)}}); err != nil || !ok {
				t.Fatalf("SetObjectBackends = (%v, %v)", ok, err)
			}
			boot, out := config.DefaultBootstrap(), &Backends{Fleet: fleet}
			err := openObjects(t.Context(), &boot, out, nil, nil)
			if err == nil || !strings.Contains(err.Error(), "can't read") {
				t.Errorf("the node's start answers %v, want it refused", err)
			}
			if out.Objects != nil {
				t.Errorf("a refused node goes by %+v anyway", out.Objects.Kept())
			}
		})
	}
}

// A RUNNING NODE FOLLOWS THE RECORD, as the final pass of a move writes it: it stores nothing more where the files were, which
// nobody looks through again, and says what it would need to store them where they are. It goes on once they are back.
//
// Mutations: read the record as the node starts alone; open what the node's own file names, whatever the record does.
func TestARunningNodeStoresNothingWhereTheFilesNoLongerAre(t *testing.T) {
	t.Parallel()
	srv := s3fake.Start(t, "files")
	boot, fleet := config.DefaultBootstrap(), coordmemory.NewFleet()
	boot.Store.Objects = config.StoreObjects{Backend: config.ObjectBackendS3, S3: config.S3Bucket{Endpoint: srv.URL,
		Region: "us-east-1", Bucket: srv.Bucket(), PathStyle: true, AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: "example-secret"}}
	e := &Engine{backends: &Backends{Fleet: fleet}}
	if err := openObjects(t.Context(), &boot, e.backends, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.startObjects(t.Context(), filepath.Join(t.TempDir(), "crewlet.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.stopFollowingObjects)
	put := func() error {
		_, err := e.Objects().Put(t.Context(), strings.NewReader("a file"), 1<<10, objstore.PutMeta{})
		return err
	}
	if err := put(); err != nil || e.DirectUploadStatus() != "available" {
		t.Fatalf("the premise: a put into the node's own store = %v, and direct uploads are %s", err, e.DirectUploadStatus())
	}
	before, next := srv.Keys(), bucketNamed("next")

	filesMoveTo(t, e, fleet, next)
	var mismatch *ObjectStoreMismatchError
	if err := put(); !errors.As(err, &mismatch) || mismatch.Fleet != next.Identity() {
		t.Errorf("a put once the files are in %s = %v, want it refused for that", next.Identity(), err)
	}
	if after := srv.Keys(); !slices.Equal(after, before) {
		t.Errorf("the store that the files left holds %v by now, want what it had: %v", after, before)
	}
	if is := e.DirectUploadStatus(); !strings.HasPrefix(is, "unavailable") || !strings.Contains(is, next.Identity()) {
		t.Errorf("the node says of direct uploads that they are %q, want why it can't reach %s", is, next.Identity())
	}

	filesMoveTo(t, e, fleet, boot.Store.Objects)
	if err := put(); err != nil {
		t.Errorf("a put once the files are back: %v", err)
	}
}

// THE BACKUP TAKES THE BROKER'S SNAPSHOT FOR THE FILES' COPY only where each of them is in the broker's own bucket, and
// learns of one that went elsewhere while it was taken.
//
// Mutations: go by where new files go alone; say that nothing moved.
func TestABackupKnowsWhetherTheBrokerHasEveryFile(t *testing.T) {
	t.Parallel()
	fleet, bucket := coordmemory.NewFleet(), bucketNamed("next")
	e := &Engine{backends: &Backends{Fleet: fleet,
		Objects: filesIn(t, fleet, aStore{Backend: memobj.New()}, aStore{bucket, memobj.New()})}}
	if err := e.startObjects(t.Context(), filepath.Join(t.TempDir(), "crewlet.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.stopFollowingObjects)
	stream, still := e.objectsRide()
	if stream != natsobj.Stream {
		t.Fatalf("with every file on the broker they are said to ride %q, want %s", stream, natsobj.Stream)
	}
	if err := still(t.Context()); err != nil {
		t.Errorf("nothing moved, and the backup is told %v", err)
	}

	// THE FILES ARE ON THEIR WAY BACK: new ones go to the broker, and some of the others are still in the bucket.
	held, _, err := fleet.ObjectBackends(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	other, err := objectBackendOf(bucket)
	if err != nil {
		t.Fatal(err)
	}
	held.Also = []coord.ObjectBackend{other}
	if _, ok, err := fleet.SetObjectBackends(t.Context(), held); err != nil || !ok {
		t.Fatalf("SetObjectBackends = (%v, %v)", ok, err)
	}
	if err := still(t.Context()); !errors.Is(err, backup.ErrObjectsMoved) {
		t.Errorf("the record changed, and the backup is told %v, want that the files began to move", err)
	}
	if stream, _ = e.objectsRide(); stream != "" {
		t.Errorf("with files in a bucket too they are said to ride %q, want none", stream)
	}
	filesMoveTo(t, e, fleet, bucket)
	if stream, _ = e.objectsRide(); stream != "" {
		t.Errorf("with the files in a bucket they are said to ride %q, want none", stream)
	}
}
