package coordtest

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// ---- the fleet's keys ------------------------------------------------------- //

// aKey is the entry of a first key of the fleet that id names, as node-a made it.
func aKey(h *fleetHarness, id string) coord.FleetKey {
	return coord.FleetKey{ID: id, Rank: 1, MadeAt: startedNow(h), By: "node-a", Sealed: []string{"enc:v1:k1:" + id}}
}

// startedNow is now as the start of an age.
func startedNow(h *fleetHarness) fleettime.Started { return fleettime.New(h.now, nil).Started() }

// inUse is the entry that says that k came into use under that number.
func inUse(h *fleetHarness, k coord.FleetKey, number int) coord.FleetKey {
	k.Use, k.UsedSince, k.Store = number, startedNow(h), aStore
	return k
}

// made writes that k is there from now on, and answers what is stored then.
func made(h *fleetHarness, k coord.FleetKey) coord.FleetKey {
	h.t.Helper()
	stored, ok, err := h.f.CreateFleetKey(h.ctx, k)
	if err != nil || !ok || stored.Version == 0 {
		h.t.Fatalf("CreateFleetKey(%s) = (%+v, %v, %v)", k.Name(), stored, ok, err)
	}
	return stored
}

// keysOf is every entry that is stored.
func keysOf(h *fleetHarness) []coord.FleetKey {
	h.t.Helper()
	every, err := h.f.FleetKeys(h.ctx)
	if err != nil {
		h.t.Fatalf("FleetKeys: %v", err)
	}
	return every
}

const oneKey, otherKey, aStore = "0a1b2c3d4e5f", "f0e1d2c3b4a5", "5107e5107e51"

var fleetKeyCases = []fleetCase{{
	// OF TWO NODES THAT WRITE ONE AT ONCE, ONE IS TOLD, and so writes what both have to say.
	name: "a key of the fleet is made once, and written only at the version read",
	fn: func(h *fleetHarness) {
		if none := keysOf(h); len(none) != 0 {
			h.t.Fatalf("an empty store has the keys %+v", none)
		}
		signsOut := aKey(h, otherKey)
		signsOut.SignsOut, signsOut.After = "an-operation", oneKey
		second, first := made(h, signsOut), made(h, aKey(h, oneKey))
		if _, over, err := h.f.CreateFleetKey(h.ctx, aKey(h, oneKey)); err != nil || over {
			h.t.Fatalf("a key of a name that is taken was made: (%v, %v)", over, err)
		}
		more := first.Clone()
		more.Sealed = append(more.Sealed, "enc:v1:k2:more")
		for _, stale := range []uint64{0, second.Version, first.Version + 100} {
			more.Version = stale
			if _, over, err := h.f.UpdateFleetKey(h.ctx, more); err != nil || over {
				h.t.Fatalf("a write at version %d wrote over the one at %d: (%v, %v)", stale, first.Version, over, err)
			}
		}
		more.Version = first.Version
		stored, ok, err := h.f.UpdateFleetKey(h.ctx, more)
		if err != nil || !ok || stored.Version <= second.Version {
			h.t.Fatalf("UpdateFleetKey at its version = (%+v, %v, %v), want it written after the others", stored, ok, err)
		}
		more.Version = stored.Version
		if held := keysOf(h); !reflect.DeepEqual(held, []coord.FleetKey{more, second}) {
			h.t.Fatalf("the store holds\n%+v\nwant both, by their names\n%+v", held, []coord.FleetKey{more, second})
		}
		keysOf(h)[0].Sealed[0], more.Sealed[0] = "enc:v1:k1:spoilt", "enc:v1:k1:spoilt"
		if again := keysOf(h); again[0].Sealed[0] != aKey(h, oneKey).Sealed[0] {
			h.t.Errorf("what a reader or a writer changes for itself comes to be stored: %+v", again[0])
		}
	},
}, {
	// WHICH KEY A FLEET GOES BY IS THE STORE'S TO SAY: of all that nodes bring under one number it takes the first, and that one
	// stays as it was written, whatever becomes of the key's own entry.
	name: "one key of the fleet comes into use under each number, and stays that one",
	fn: func(h *fleetHarness) {
		absent := aKey(h, oneKey)
		for _, version := range []uint64{0, 1} {
			absent.Version = version
			if _, ok, err := h.f.UpdateFleetKey(h.ctx, absent); err != nil || ok {
				h.t.Errorf("UpdateFleetKey of one that isn't there, at version %d = (%v, %v), want nothing written", version, ok, err)
			}
		}
		one, other := aKey(h, oneKey), aKey(h, otherKey)
		first := made(h, inUse(h, one, 1))
		if _, over, err := h.f.CreateFleetKey(h.ctx, inUse(h, other, 1)); err != nil || over {
			h.t.Fatalf("a second key came into use under the number of the first: (%v, %v)", over, err)
		}
		itself, tenth, second := made(h, one), made(h, inUse(h, one, 10)), made(h, inUse(h, other, 2))
		if _, _, err := h.f.UpdateFleetKey(h.ctx, first); !errors.Is(err, coord.ErrInvalidFleetKey) {
			h.t.Errorf("UpdateFleetKey of the first use of one = %v, want it refused", err)
		}
		if held, want := keysOf(h), []coord.FleetKey{itself, first, tenth, second}; !reflect.DeepEqual(held, want) {
			h.t.Errorf("the store holds\n%+v\nwant the key and the three uses, by their names\n%+v", held, want)
		}
	},
}, {
	// EVERY NODE HEARS OF EACH: the keys as they stand, the marker, then the writes, each taken here before the next is made,
	// since a reader that is behind may be handed the last alone.
	name: "every watch sees the fleet's keys and each change of them",
	fn: func(h *fleetHarness) {
		first := made(h, aKey(h, oneKey))
		ctx, cancel := context.WithCancel(h.ctx)
		defer cancel()
		updates, err := h.f.WatchFleetKeys(ctx)
		if err != nil {
			h.t.Fatalf("WatchFleetKeys: %v", err)
		}
		sees := func(want coord.FleetKey) {
			h.t.Helper()
			u := next(h, updates, "the fleet's keys")
			if u.Current || u.Key == nil || u.Name != want.Name() || !reflect.DeepEqual(*u.Key, want) {
				h.t.Fatalf("the watch saw %+v of %+v, want %+v", u, u.Key, want)
			}
		}
		sees(first)
		if u := next(h, updates, "the fleet's keys"); !u.Current || u.Key != nil {
			h.t.Fatalf("after every key the watch answers %+v, want the marker", u)
		}
		sees(made(h, aKey(h, otherKey)))
		sees(made(h, inUse(h, aKey(h, otherKey), 1)))
		more := first.Clone()
		more.Sealed = append(more.Sealed, "enc:v1:k2:more")
		stored, ok, err := h.f.UpdateFleetKey(h.ctx, more)
		if err != nil || !ok {
			h.t.Fatalf("UpdateFleetKey = (%v, %v)", ok, err)
		}
		sees(stored)
	},
}, {
	// WHAT A LATER BUILD SAYS STAYS: during an upgrade a node that is still on the older one may be the next to write.
	name: "what a later build says of a fleet's key is written back",
	fn: func(h *fleetHarness) {
		k := aKey(h, oneKey)
		k.Extra = map[string]json.RawMessage{"weather": json.RawMessage(`{"is":"mild"}`)}
		if held := made(h, k); !reflect.DeepEqual(held.Extra, k.Extra) {
			h.t.Errorf("the write answers %+v, want what the later build said", held)
		}
		if held := keysOf(h); len(held) != 1 || !reflect.DeepEqual(held[0].Extra, k.Extra) {
			h.t.Errorf("the store holds %+v, want what the later build said", held)
		}
	},
}, {
	// REFUSED BEFORE ANYTHING IS STORED, made and written over alike: one that nobody could name, open or place among the others.
	name: "a fleet's key refuses what nobody could open or place",
	fn: func(h *fleetHarness) {
		many := slices.Repeat([]string{"enc:v1:k1:a"}, coord.MaxFleetKeySeals+1)
		for what, spoil := range map[string]func(k *coord.FleetKey){
			"no name":            func(k *coord.FleetKey) { k.ID = "" },
			"a short name":       func(k *coord.FleetKey) { k.ID = k.ID[1:] },
			"a name in words":    func(k *coord.FleetKey) { k.ID = "the-first-key" },
			"a name in capitals": func(k *coord.FleetKey) { k.ID = strings.ToUpper(k.ID) },
			"no rank":            func(k *coord.FleetKey) { k.Rank = 0 },
			"no maker":           func(k *coord.FleetKey) { k.By = "" },
			"a wide maker":       func(k *coord.FleetKey) { k.By = strings.Repeat("a", coord.MaxNodeIDBytes+1) },
			"no instant":         func(k *coord.FleetKey) { k.MadeAt = fleettime.Started{} },
			"a wide operation":   func(k *coord.FleetKey) { k.SignsOut = strings.Repeat("a", coord.MaxFleetKeySignsOutBytes+1) },
			"another in words":   func(k *coord.FleetKey) { k.After = "the-one-before" },
			"itself before it":   func(k *coord.FleetKey) { k.After = k.ID },
			"a use before any":   func(k *coord.FleetKey) { k.Use, k.UsedSince = -1, startedNow(h) },
			"a use at no time":   func(k *coord.FleetKey) { k.Use, k.Store = 1, aStore },
			"a time of no use":   func(k *coord.FleetKey) { k.UsedSince = startedNow(h) },
			"a use in no store":  func(k *coord.FleetKey) { k.Use, k.UsedSince = 1, startedNow(h) },
			"a store in words":   func(k *coord.FleetKey) { k.Use, k.UsedSince, k.Store = 1, startedNow(h), "the-store" },
			"a store of no use":  func(k *coord.FleetKey) { k.Store = aStore },
			"no seal":            func(k *coord.FleetKey) { k.Sealed = nil },
			"an empty seal":      func(k *coord.FleetKey) { k.Sealed = []string{""} },
			"a wide seal":        func(k *coord.FleetKey) { k.Sealed = []string{strings.Repeat("a", coord.MaxFleetKeySealBytes+1)} },
			"too many seals":     func(k *coord.FleetKey) { k.Sealed = many },
		} {
			bad := aKey(h, oneKey)
			spoil(&bad)
			if _, _, err := h.f.CreateFleetKey(h.ctx, bad); !errors.Is(err, coord.ErrInvalidFleetKey) {
				h.t.Errorf("CreateFleetKey of one with %s = %v, want it refused", what, err)
			}
			bad.Version = 1
			if _, _, err := h.f.UpdateFleetKey(h.ctx, bad); !errors.Is(err, coord.ErrInvalidFleetKey) {
				h.t.Errorf("UpdateFleetKey of one with %s = %v, want it refused", what, err)
			}
		}
		if held := keysOf(h); len(held) != 0 {
			h.t.Errorf("a refused write left %+v behind", held)
		}
	},
}}
