package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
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
// doesn't know, or be moving the files, which this build takes no part in. Either way its uploads could go where
// nobody looks.
//
// Mutations: read a store's settings past what this build knows; open the one store of several.
func TestANodeThatCantFollowWhereTheFilesAreDoesntStart(t *testing.T) {
	t.Parallel()
	nats, err := objectBackendOf(config.StoreObjects{})
	if err != nil {
		t.Fatal(err)
	}
	other, err := objectBackendOf(bucketNamed("b"))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		held coord.ObjectBackends
		says string
	}{
		"a setting of a later build": {says: "can't read",
			held: coord.ObjectBackends{In: coord.ObjectBackend{Settings: json.RawMessage(`{"backend":"nats","later":1}`)}}},
		"a store of a later build": {says: "can't read",
			held: coord.ObjectBackends{In: coord.ObjectBackend{Settings: json.RawMessage(`{"backend":"tape"}`)}}},
		"files on their way": {says: "being moved",
			held: coord.ObjectBackends{In: nats, Also: []coord.ObjectBackend{other}}},
		"files about to go": {says: "being moved",
			held: coord.ObjectBackends{In: nats, Next: &other}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := coordmemory.NewFleet()
			if _, ok, setErr := fleet.SetObjectBackends(t.Context(), tc.held); setErr != nil || !ok {
				t.Fatalf("SetObjectBackends = (%v, %v)", ok, setErr)
			}
			boot, out := config.DefaultBootstrap(), &Backends{Fleet: fleet}
			openErr := openObjects(t.Context(), &boot, out, nil, nil)
			if openErr == nil || !strings.Contains(openErr.Error(), tc.says) {
				t.Errorf("the node's start answers %v, want it refused: %q", openErr, tc.says)
			}
			if out.Objects != nil || out.objectsIdentity != "" {
				t.Errorf("a refused node opened its object store anyway (%T, %q)", out.Objects, out.objectsIdentity)
			}
		})
	}
}
