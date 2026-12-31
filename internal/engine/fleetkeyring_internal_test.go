package engine

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleetkeys"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// A KEY THAT SOMEBODY ASKS FOR IS IN USE BY THE ANSWER where each node only has to read it, though none of them takes part in the renewal by
// itself and one was drained: nobody has to ask again. Two who ask at once, or one after the other, get the same one, and that it came into use
// is on record once.
//
// Mutations: answer after the first try; have the drained one say at its next beat which it has; make another one for whoever asks a moment
// later; put it on record for each that asked.
func TestAKeyThatSomebodyAsksForIsInUseByTheAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f, file := newRenewingFleet(), fileWith("k1")
		var nodes []*Engine
		for _, name := range []string{"node-a", "node-b", "node-c"} {
			e, _ := f.runs(t, name, file, placement.RoleSeats)
			nodes = append(nodes, e)
		}
		nodes = append(nodes, f.rests(t, "node-d", file))
		time.Sleep(2*fleetkeys.Anew + time.Second) // Between two beats of what a drained node says.
		first := nodes[0].FleetKeyring().Stands().InUse.ID
		var asking sync.WaitGroup
		for _, e := range nodes[:2] {
			asking.Go(func() {
				began := time.Now()
				waits, err := e.FleetKeyring().Renew(t.Context())
				if took := time.Since(began); err != nil || waits != nil || took > 2*time.Second {
					t.Errorf("%s answers after %s that the new key waits for %v (%v), want it in use within two seconds", e.id, took, waits, err)
				}
			})
		}
		asking.Wait()
		time.Sleep(time.Second)
		synctest.Wait()
		stands := nodes[0].FleetKeyring().Stands()
		if stands.InUse.ID == first || stands.Next != nil {
			t.Fatalf("the keys stand as %+v, want another one than %s in use and none to come", stands, first)
		}
		if waits, err := nodes[2].FleetKeyring().Renew(t.Context()); err != nil || waits != nil {
			t.Errorf("a moment later node-c answers that the new key waits for %v (%v)", waits, err)
		}
		synctest.Wait()
		for _, e := range nodes {
			if is := e.FleetKeyring().Stands(); !reflect.DeepEqual(is, stands) || e.cipher.ActiveKeyID() != stands.InUse.ID {
				t.Errorf("by %s the keys stand as %+v, and it seals under %s, want %+v", e.id, is, e.cipher.ActiveKeyID(), stands)
			}
		}
		if said := onRecord(t, nodes...); !slices.Equal(said, []types.FleetKeyActed{cameByItself(stands.InUse.ID)}) {
			t.Errorf("on record is %+v, want that %s came into use", said, stands.InUse.ID)
		}
	})
}

// WHO ASKS IS TOLD AT ONCE OF A NODE WHOSE FILE LACKS A KEY, which no waiting mends, and after five seconds of one that says nothing.
//
// Mutations: wait those five seconds for a file too; wait without an end.
func TestWhoAsksForAKeyIsToldWhomItWaitsFor(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		does        func(t *testing.T, f *renewingFleet) *Engine // What the fleet is like, and the node that is asked.
		waits       []fleetkeys.Waiting
		least, most time.Duration
	}{
		"its file lacks a key": {waits: []fleetkeys.Waiting{{Node: "node-c", Needs: []string{"k2"}}}, most: 2 * time.Second,
			does: func(t *testing.T, f *renewingFleet) *Engine {
				t.Helper()
				_, stops := f.runs(t, "node-a", fileWith("k2", "k1"))
				f.runs(t, "node-c", fileWith("k1"))
				stops()
				a, _ := f.runs(t, "node-a", fileWith("k2"))
				return a
			}},
		"it says nothing": {waits: []fleetkeys.Waiting{{Node: "node-c"}}, least: fleetKeysAsked, most: fleetKeysAsked + time.Second,
			does: func(t *testing.T, f *renewingFleet) *Engine {
				t.Helper()
				a, _ := f.runs(t, "node-a", fileWith("k1"))
				c, _ := f.runs(t, "node-c", fileWith("k1"))
				c.stopFollowingKeys()
				return a
			}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				keyring := tc.does(t, newRenewingFleet()).FleetKeyring()
				time.Sleep(2 * fleetkeys.Anew)
				first, began := keyring.Stands().InUse.ID, time.Now()
				ctx, over := context.WithTimeout(t.Context(), time.Minute)
				defer over()
				waits, err := keyring.Renew(ctx)
				if took := time.Since(began); err != nil || !reflect.DeepEqual(waits, tc.waits) || took < tc.least || took > tc.most {
					t.Errorf("after %s the answer is that the new key waits for %+v (%v), want %+v after %s to %s", took, waits, err,
						tc.waits, tc.least, tc.most)
				}
				if is := keyring.Stands(); is.InUse.ID != first || is.Next == nil {
					t.Errorf("the keys stand as %+v, want %s in use and another one to come", is, first)
				}
				if again, err := keyring.WaitsFor(t.Context()); err != nil || !reflect.DeepEqual(again, tc.waits) {
					t.Errorf("asked who that is it says %+v (%v), want %+v", again, err, tc.waits)
				}
			})
		})
	}
}

// A NODE THAT CAN'T OPEN THE KEY IN USE REFUSES TO RENEW IT, and says what its own file needs, however lately that key came.
func TestANodeThatCantOpenTheKeyInUseRefusesARenewal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newRenewingFleet()
		a, _ := f.runs(t, "node-a", fileWith("k1"))
		comesIntoUse(t, f.records, fileWith("k2"), "0b0b0b0b0b0b", 2)
		for _, wait := range []time.Duration{0, 2 * fleetkeys.Anew} {
			time.Sleep(wait)
			synctest.Wait()
			waits, err := a.FleetKeyring().Renew(t.Context())
			if !errors.Is(err, fleetkeys.ErrShut) || waits != nil ||
				!strings.Contains(err.Error(), `node-a needs the key called "k2" in its secrets.keys`) {
				t.Errorf("%s after the key came into use the answer is %v (%v), want it refused with what node-a needs", wait, waits, err)
			}
		}
		if is := a.FleetKeyring().Stands(); is.InUse.ID != "0b0b0b0b0b0b" || is.Next != nil {
			t.Errorf("the keys stand as %+v, want them as they were", is)
		}
	})
}
