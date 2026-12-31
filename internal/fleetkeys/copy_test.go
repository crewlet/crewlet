package fleetkeys_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleetkeys"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// copyIn is what a node keeps in a new database of its own.
func copyIn(t *testing.T) *fleetkeys.Copy {
	t.Helper()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close the node's store: %v", err)
		}
	})
	return fleetkeys.NewCopy(db)
}

// kept is what own has.
func kept(t *testing.T, own fleetkeys.Keeper) []coord.FleetKey {
	t.Helper()
	is, err := own.FleetKeys(t.Context())
	if err != nil {
		t.Fatalf("FleetKeys: %v", err)
	}
	return is
}

// commands is what a command on the node goes by, with those keys in its file.
func commands(t *testing.T, own fleetkeys.Keeper, names ...string) secrets.Keyring {
	t.Helper()
	ring, err := fleetkeys.Kept(t.Context(), node("node-a", nil, own, names...))
	if err != nil {
		t.Fatalf("Kept: %v", err)
	}
	is, _ := ring.Ring()
	return is
}

// A COMMAND HAS WHAT THE NODE KEEPS ALONE WHILE THE ENGINE IS STOPPED. One that is run before the node ever started makes a key
// there, which is in no use yet. The next one reads it, and the node brings it to the fleet as it starts. From then on they go by
// the fleet's, the last in use before a newer one that isn't.
func TestACommandGoesByWhatItsNodeKeeps(t *testing.T) {
	t.Parallel()
	own := copyIn(t)
	made := commands(t, own, "k1")
	first := made.ActiveID
	if has := kept(t, own); len(has) != 1 || has[0].ID != first || len(inUse(has)) != 0 {
		t.Fatalf("the node keeps %+v, want the key %s alone and in no use", has, first)
	}
	if again := commands(t, own, "k1", "k2"); !reflect.DeepEqual(again, made) {
		t.Errorf("the next command goes by %s of %d keys, want what the one before it made", again.ActiveID, len(again.Keys))
	}

	fleet := coordmemory.NewFleet()
	goesBy(t, opens(t, node("node-a", fleet, own, "k1", "k2")), first)
	brings(t, fleet, second, 2, 0, "k2")
	goesBy(t, opens(t, node("node-a", fleet, own, "k2")), first, second)
	is := commands(t, own, "k2")
	if has := slices.Sorted(maps.Keys(is.Keys)); is.ActiveID != first || is.DerivesFrom != first || len(has) != 2 {
		t.Errorf("a command seals under %s, derives from %s and has %v, want %s for both, and two keys", is.ActiveID, is.DerivesFrom, has, first)
	}
}

// A COMMAND IS REFUSED WHERE NOTHING THAT ITS NODE KEEPS OPENS, and says what would open it, or where there is nothing and it may
// make none. A key that opens is enough, whatever another is sealed under, and with none in use the newest of them seals.
func TestACommandIsRefusedWhereItHasNoKey(t *testing.T) {
	t.Parallel()
	own, none := &disk{}, errors.New("a reader makes none")
	reads := node("node-a", nil, own, "k1")
	reads.New = func(context.Context) error { return none }
	if _, err := fleetkeys.Kept(t.Context(), reads); !errors.Is(err, none) || len(own.has) != 0 {
		t.Errorf("Kept with nothing there = %v, and the node keeps %+v, want why it makes none, and none", err, own.has)
	}
	full := errors.New("the disk is full")
	own.refuses(full)
	if _, err := fleetkeys.Kept(t.Context(), node("node-a", nil, own, "k1")); !errors.Is(err, full) {
		t.Errorf("Kept of a key that couldn't be kept = %v, want why", err)
	}
	own.refuses(nil)

	first := commands(t, own, "k1").ActiveID
	_, err := fleetkeys.Kept(t.Context(), node("node-a", nil, own, "k2"))
	if !errors.Is(err, fleetkeys.ErrShut) || !strings.Contains(err.Error(), "k1") {
		t.Errorf("Kept with another key in the file = %v, want it refused, naming k1", err)
	}
	if err := own.KeepFleetKeys(t.Context(), append(kept(t, own), sealedUnder(t, second, 2, "k2"))); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		seals string
		file  []string
	}{{first, []string{"k1"}}, {second, []string{"k2"}}, {second, []string{"k1", "k2"}}} {
		if is := commands(t, own, tc.file...); is.ActiveID != tc.seals || len(is.Keys) != len(tc.file) {
			t.Errorf("with %v a command seals under %s and has %d keys, want %s and one for each", tc.file, is.ActiveID, len(is.Keys), tc.seals)
		}
	}
}

// THE COPY IS WHAT WAS KEPT LAST, with all that a later build says of a key, and nothing from before. A write that fails leaves
// what there is.
func TestTheCopyIsWhatWasKeptLast(t *testing.T) {
	t.Parallel()
	own := copyIn(t)
	a := sealedUnder(t, second, 2, "k1")
	b := sealedAs(t, coord.FleetKey{ID: third, Rank: 3, SignsOut: "an-operation", After: second}, "k1", "k2")
	at := fleettime.New(func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) }, nil).Started()
	a.MadeAt, b.MadeAt = at, at
	a.Extra = map[string]json.RawMessage{"weather": json.RawMessage(`{"is":"mild"}`)}
	use := b.Clone()
	use.Use, use.UsedSince, use.Store = 1, at, aStore
	for _, want := range [][]coord.FleetKey{{a, b, use}, {b}, {}, {a}} {
		if err := own.KeepFleetKeys(t.Context(), want); err != nil {
			t.Fatalf("KeepFleetKeys: %v", err)
		}
		if has := kept(t, own); len(has) != len(want) || len(want) > 0 && !reflect.DeepEqual(has, want) {
			t.Errorf("the copy has\n%+v\nwant what was kept last alone, by the names\n%+v", has, want)
		}
	}
	if err := own.KeepFleetKeys(t.Context(), []coord.FleetKey{b, b}); err == nil {
		t.Error("two entries of one name were kept")
	}
	if has := kept(t, own); !reflect.DeepEqual(has, []coord.FleetKey{a}) {
		t.Errorf("after a write that failed the copy has\n%+v\nwant what it had\n%+v", has, a)
	}
}
