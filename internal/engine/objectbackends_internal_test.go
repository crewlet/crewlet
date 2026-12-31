package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/objstore/s3obj/s3fake"
	objwhereabouts "github.com/crewlet/crewlet/internal/objstore/whereabouts"
	"github.com/crewlet/crewlet/internal/secrets"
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

// bucketOn is srv's bucket, with credentials that it takes.
func bucketOn(srv *s3fake.Server) config.StoreObjects {
	return config.StoreObjects{Backend: config.ObjectBackendS3, S3: config.S3Bucket{Endpoint: srv.URL, Region: "us-east-1",
		Bucket: srv.Bucket(), PathStyle: true, AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: "example-secret"}}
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
		Open: func(_ context.Context, entry coord.ObjectBackend) (objwhereabouts.Opened, error) {
			name, err := objectStoreNamed(entry)
			for _, s := range slices.Concat(others, []aStore{first}) { // Never into others: stores are opened beside each other.
				if err == nil && s.is.Identity() == name {
					return objwhereabouts.Opened{Backend: s.Backend}, nil
				}
			}
			return objwhereabouts.Opened{}, fmt.Errorf("the case has no store %q: %w", name, err)
		}}, held)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// inStores is the record that new files go into to and that others may be in each of also.
func inStores(t *testing.T, to config.StoreObjects, also ...config.StoreObjects) (record coord.ObjectBackends) {
	t.Helper()
	for i, o := range append([]config.StoreObjects{to}, also...) {
		entry, err := objectBackendOf(o)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			record.In = entry
		} else {
			record.Also = append(record.Also, entry)
		}
	}
	return record
}

// recordFiles has the fleet's record say where the files are as record does, and is its version then.
func recordFiles(t *testing.T, fleet coord.ObjectStores, record coord.ObjectBackends) uint64 {
	t.Helper()
	held, _, err := fleet.ObjectBackends(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	record.Version = held.Version
	held, ok, err := fleet.SetObjectBackends(t.Context(), record)
	if err != nil || !ok {
		t.Fatalf("SetObjectBackends = (%v, %v)", ok, err)
	}
	return held.Version
}

// filesMoveTo has the fleet's record say so ([inStores]), and waits until e goes by that and reaches each of them.
func filesMoveTo(t *testing.T, e *Engine, fleet coord.ObjectStores, to config.StoreObjects, also ...config.StoreObjects) {
	t.Helper()
	version := recordFiles(t, fleet, inStores(t, to, also...))
	waitFor(t, "the node to reach where the files are by now", func() bool {
		is := e.backends.Objects.State()
		return is.Version == version && len(is.Unopened) == 0
	})
}

// filesNode is a node whose own file is boot, with the object stores open that the fleet's record names: none of the broker's.
func filesNode(t *testing.T, fleet coord.Fleet, boot *config.Bootstrap) *Engine {
	t.Helper()
	e := &Engine{backends: &Backends{Fleet: fleet}}
	if err := openObjects(t.Context(), boot, e.backends, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.startObjects(t.Context(), filepath.Join(t.TempDir(), "crewlet.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.stopFollowingObjects)
	return e
}

// servesWhatItHas holds e to reading had, "a file" in the store that its own file names, and to saying of what this hasn't that
// only the store called other could tell.
func servesWhatItHas(t *testing.T, e *Engine, had objstore.Object, other string) {
	t.Helper()
	if got, err := e.Objects().ReadAt(t.Context(), had, 0, had.Size); err != nil || string(got) != "a file" {
		t.Errorf("a file that the node's own store has is read as %q, %v", got, err)
	}
	var mismatch *ObjectStoreMismatchError
	_, err := e.Objects().Stat(t.Context(), objstore.KeyAt(time.Now()))
	if !errors.As(err, &mismatch) || mismatch.Fleet != other || errors.Is(err, objstore.ErrNotFound) {
		t.Errorf("a file that the node's own store hasn't = %v, want that %s isn't reached", err, other)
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
// says so already; leave the one on it that was to come next, or that one is to be emptied.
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
	leaving := &coord.Emptying{From: fleettime.New(time.Now, nil).DeadlineIn(time.Hour)}
	held.Next, held.Emptying = &next, leaving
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
	if n := len(moved.Named()); n != 1 || moved.Emptying != nil {
		t.Errorf("the record names %d stores after the move, and one to empty: %t; want that one alone", n, moved.Emptying != nil)
	}
	if err := pointObjects(ctx, fleet, a.Identity(), b); err != nil {
		t.Errorf("the same move again: %v", err)
	}
	if again, _, _ := fleet.ObjectBackends(ctx); again.Version != moved.Version {
		t.Error("the same move again wrote the record again")
	}
	// WHERE NEW FILES GO THERE ALREADY, as part way through a move, no other store stays named.
	recordFiles(t, fleet, inStores(t, b, a))
	if err := pointObjects(ctx, fleet, a.Identity(), b); err != nil {
		t.Errorf("a move to where new files go already: %v", err)
	}
	if alone, _, _ := fleet.ObjectBackends(ctx); len(alone.Named()) != 1 || recordedStore(t, fleet) != b.Identity() {
		t.Errorf("after it the record names %d stores, want %s alone", len(alone.Named()), b.Identity())
	}
	// WHAT THEY LEFT ON ANOTHER BROKER isn't what a restore has put on this one.
	held = inStores(t, b)
	held.Emptying = leaving
	recordFiles(t, fleet, held)
	if err := pointObjects(ctx, fleet, b.Identity(), b); err != nil {
		t.Errorf("a move to where all of them are: %v", err)
	}
	if alone, _, _ := fleet.ObjectBackends(ctx); alone.Emptying != nil {
		t.Error("after it the record still says that a store is to be emptied")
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

// A RUNNING NODE FOLLOWS THE RECORD, whoever writes it: it stores nothing more where the files were, which nobody looks
// through again, and its log says what it would need to store them where they are. Until then it serves what the
// store before has, and it goes on once they are back.
//
// Mutations: read the record as the node starts alone; open what the node's own file names, whatever the record does.
func TestARunningNodeStoresNothingWhereTheFilesNoLongerAre(t *testing.T) {
	t.Parallel()
	srv := s3fake.Start(t, "files")
	boot, fleet := config.DefaultBootstrap(), coordmemory.NewFleet()
	boot.Store.Objects = bucketOn(srv)
	e := filesNode(t, fleet, &boot)
	put := func() (objstore.Object, error) {
		return e.Objects().Put(t.Context(), strings.NewReader("a file"), 1<<10, objstore.PutMeta{})
	}
	had, err := put()
	if err != nil || e.DirectUploadStatus() != "available" {
		t.Fatalf("the premise: a put into the node's own store = %v, and direct uploads are %s", err, e.DirectUploadStatus())
	}
	before, next := srv.Keys(), bucketNamed("next")

	if err = pointObjects(t.Context(), fleet, boot.Store.Objects.Identity(), next); err != nil {
		t.Fatal(err)
	}
	var mismatch *ObjectStoreMismatchError
	waitFor(t, "the node to say why it can't reach "+next.Identity(), func() bool {
		return errors.As(e.backends.Objects.Kept().In.Shut, &mismatch)
	})
	if _, err = put(); !errors.As(err, &mismatch) || mismatch.Fleet != next.Identity() {
		t.Errorf("a put once the files are in %s = %v, want it refused for that", next.Identity(), err)
	}
	if after := srv.Keys(); !slices.Equal(after, before) {
		t.Errorf("the store that the files left holds %v by now, want what it had: %v", after, before)
	}
	servesWhatItHas(t, e, had, next.Identity())
	if is := e.DirectUploadStatus(); !strings.HasPrefix(is, "unavailable (this node does not reach") || strings.Contains(is, next.Identity()) {
		t.Errorf("health says of direct uploads that they are %q, want that the node doesn't reach the store, and not which it is", is)
	}

	filesMoveTo(t, e, fleet, boot.Store.Objects)
	if _, err = put(); err != nil || e.DirectUploadStatus() != "available" {
		t.Errorf("once the files are back a put = %v, and direct uploads are %s", err, e.DirectUploadStatus())
	}
}

// A NODE STARTS WHILE SOME FILES ARE STILL IN A STORE THAT ITS OWN FILE DOESN'T NAME: it stores and serves what it can, and says
// of no file that it is nowhere as long as that one may have it.
//
// Mutations: refuse the start; leave that store out.
func TestANodeStartsWhileFilesAreInAStoreItCantReach(t *testing.T) {
	t.Parallel()
	srv := s3fake.Start(t, "files")
	boot, fleet, other := config.DefaultBootstrap(), coordmemory.NewFleet(), bucketNamed("other")
	boot.Store.Objects = bucketOn(srv)
	recordFiles(t, fleet, inStores(t, boot.Store.Objects, other))
	e := filesNode(t, fleet, &boot)
	had, err := e.Objects().Put(t.Context(), strings.NewReader("a file"), 1<<10, objstore.PutMeta{})
	if err != nil {
		t.Fatalf("a put into the node's own store: %v", err)
	}
	servesWhatItHas(t, e, had, other.Identity())
}

// toldEntry is o as the record has it once every node is told of it.
func toldEntry(t *testing.T, o config.StoreObjects) coord.ObjectBackend {
	t.Helper()
	settings, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	return coord.ObjectBackend{Settings: settings, Told: true}
}

// signedFor is srv at another address, and whose access key signed each request that came there since this was asked last.
func signedFor(t *testing.T, srv *s3fake.Server) (address string, by func() []string) {
	t.Helper()
	var mu sync.Mutex
	ids := map[string]bool{}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, id, _ := strings.Cut(cmp.Or(r.Header.Get("Authorization"), "Credential="+r.URL.Query().Get("X-Amz-Credential")), "Credential=")
		id, _, _ = strings.Cut(id, "/")
		mu.Lock()
		ids[id] = true
		mu.Unlock()
		srv.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	return front.URL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		defer clear(ids)
		return slices.Sorted(maps.Keys(ids))
	}
}

// silentSecrets is a fleet whose secret store answers why instead, while that is set.
type silentSecrets struct {
	sharedFleet
	why error
}

func (s *silentSecrets) Secret(ctx context.Context, name string) (coord.SecretRecord, bool, error) {
	if s.why != nil {
		return coord.SecretRecord{}, false, s.why
	}
	return s.sharedFleet.Secret(ctx, name)
}

// A STORE THAT EVERY NODE IS TOLD OF IS OPENED AS IT IS TOLD, whatever the node's own file names, with the credentials that are kept under the
// names it gives: the company's secret store has them, one that nobody may read again too, or else the node's own environment. It is said of a
// store that is open whether they are others by now. A secret store that doesn't answer is never taken for one that has none, nor what is
// missing for a store that is reached without.
//
// Mutations: open what the file names; ask the environment first, or whenever the secret store has no answer; refuse a secret that is write-only;
// take what is written for a credential; go on without one that is kept nowhere; compare the id alone; say of no answer that they are others.
func TestAStoreThatEveryNodeIsToldOfIsOpenedAsItIsTold(t *testing.T) {
	t.Setenv("FILES_ID", "AKIAENVIRONMENT")
	t.Setenv("FILES_KEY", "example-secret")
	t.Setenv("FILES_EMPTY", "")
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIANODE")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "example-secret")
	srv := s3fake.Start(t, "files")
	address, by := signedFor(t, srv)
	boot, fleet := testBootstrap(t), &silentSecrets{sharedFleet: coordmemory.NewFleet()}
	boot.Store.Objects = bucketNamed("its-own")
	keys := fleetKeysOn(t, fleet, &boot)
	cipher, err := secrets.NewCipher(keys.Sealing())
	if err != nil {
		t.Fatal(err)
	}
	kept, sam := fleetsecrets.New(fleet, cipher), secrets.Author{Name: "sam", Kind: string(iam.ActorHuman)}
	open := func(id, key string) (objwhereabouts.Opened, error) {
		return openObjectStore(t.Context(), &boot, toldEntry(t, config.StoreObjects{Backend: config.ObjectBackendS3, S3: config.S3Bucket{
			Endpoint: address, Region: "us-east-1", Bucket: srv.Bucket(), PathStyle: true, AccessKeyID: id, SecretAccessKey: key}}),
			&Backends{Fleet: fleet, Keys: keys}, nil, nil)
	}
	opens := func(what, id, key, want string) objwhereabouts.Opened {
		t.Helper()
		is, err := open(id, key)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if ids := by(); !slices.Equal(ids, []string{want}) {
			t.Errorf("%s: it is reached as %q, want %s alone", what, ids, want)
		}
		return is
	}
	renewed := func(what string, is objwhereabouts.Opened, want bool) {
		t.Helper()
		if got, err := is.Renewed(t.Context()); err != nil || got != want {
			t.Errorf("%s: whether the credentials are others is answered (%v, %v), want %v", what, got, err, want)
		}
	}

	was := opens("in the environment alone", "${FILES_ID}", "${FILES_KEY}", "AKIAENVIRONMENT")
	renewed("with nothing changed", was, false)
	if err := kept.SetWriteOnly(t.Context(), "FILES_ID", "AKIAKEPT", sam, secrets.SourceAPI, time.Now()); err != nil {
		t.Fatal(err)
	}
	renewed("with another id", was, true)
	was = opens("in the company's secret store too", "${FILES_ID}", "${FILES_KEY}", "AKIAKEPT")
	renewed("opened with that one", was, false)
	if err := kept.Set(t.Context(), "FILES_KEY", "another-secret", sam, secrets.SourceAPI, time.Now()); err != nil {
		t.Fatal(err)
	}
	renewed("with another secret", was, true)
	opens("without a name", "", "", "AKIANODE")

	fleet.why = errors.New("no leader")
	if is, err := was.Renewed(t.Context()); is || !errors.Is(err, fleet.why) {
		t.Errorf("with a secret store that doesn't answer it is said (%v, %v), want that nobody knows", is, err)
	}
	if _, err := open("${FILES_ID}", "${FILES_KEY}"); !errors.Is(err, fleet.why) {
		t.Errorf("with a secret store that doesn't answer it opens with %v, want that said", err)
	}
	fleet.why = nil
	for id, says := range map[string]string{"${FILES_GONE}": "FILES_GONE", "${FILES_EMPTY}": "FILES_EMPTY", "AKIAWRITTEN": "access_key_id"} {
		if _, err := open(id, "${FILES_KEY}"); err == nil || !strings.Contains(err.Error(), says) || strings.Contains(err.Error(), "WRITTEN") {
			t.Errorf("with the id %s it opens with %v, want it refused naming %s", id, err, says)
		}
	}
	if ids := by(); len(ids) != 0 {
		t.Errorf("a store that was refused was asked as %q", ids)
	}
}

// A BUCKET THAT DOESN'T OPEN IS SAID WITH THE SETTINGS THAT GIVE IT: this node's own, or those of the whole fleet, which are changed elsewhere.
//
// Mutations: say the provider's error alone; name the node's own for both.
func TestABucketThatDoesNotOpenIsSaidWithTheSettingsThatGiveIt(t *testing.T) {
	t.Setenv("FILES_ID", "AKIAEXAMPLE")
	t.Setenv("FILES_KEY", "example-secret")
	srv := s3fake.Start(t, "files")
	srv.AllowOnly("another/")
	boot := testBootstrap(t)
	boot.Store.Objects = bucketOn(srv)
	own, err := objectBackendOf(boot.Store.Objects)
	if err != nil {
		t.Fatal(err)
	}
	told, fleet := boot.Store.Objects, coordmemory.NewFleet()
	told.S3.AccessKeyID, told.S3.SecretAccessKey = "${FILES_ID}", "${FILES_KEY}"
	for says, store := range map[string]coord.ObjectBackend{
		"this node's store.objects.s3: ": own, "the fleet's store.objects.s3: ": toldEntry(t, told)} {
		_, err := openObjectStore(t.Context(), &boot, store, &Backends{Fleet: fleet, Keys: fleetKeysOn(t, fleet, &boot)}, nil, nil)
		if err == nil || !strings.HasPrefix(err.Error(), says) || !strings.Contains(err.Error(), "AccessDenied") {
			t.Errorf("a bucket that takes nothing from the node opens with %v, want %q and why", err, says)
		}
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
