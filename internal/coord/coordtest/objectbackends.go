package coordtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- where the company's files are ----------------------------------------- //

// inBucket is an object store as a record names it.
func inBucket(name string) coord.ObjectBackend {
	return coord.ObjectBackend{Settings: json.RawMessage(`{"backend":"s3","s3":{"bucket":"` + name + `"}}`)}
}

// filesIn writes that the files are where b says, and answers it as stored.
func (h *fleetHarness) filesIn(b coord.ObjectBackends) coord.ObjectBackends {
	h.t.Helper()
	stored, ok, err := h.f.SetObjectBackends(h.ctx, b)
	if err != nil || !ok || stored.Version == 0 || stored.Version == b.Version {
		h.t.Fatalf("SetObjectBackends = (%+v, %v, %v)", stored, ok, err)
	}
	return stored
}

var objectBackendsCases = []fleetCase{{
	// THE FIRST STORE RECORDED IS THE FLEET'S, and of two who write at once one is told: a node that opened another
	// store than the one that is there would split the company's files between the two.
	name: "where the company's files are is written only at the version read",
	fn: func(h *fleetHarness) {
		if none, found, err := h.f.ObjectBackends(h.ctx); err != nil || found || none.Version != 0 {
			h.t.Fatalf("an empty store says the files are somewhere: (%+v, %t, %v)", none, found, err)
		}
		first := h.filesIn(coord.ObjectBackends{In: inBucket("a")})
		for _, stale := range []uint64{0, first.Version + 1} {
			over := coord.ObjectBackends{In: inBucket("b"), Version: stale}
			if _, ok, err := h.f.SetObjectBackends(h.ctx, over); err != nil || ok {
				h.t.Fatalf("a write at version %d wrote over the first: (%v, %v)", stale, ok, err)
			}
		}
		moving, next := first, inBucket("c")
		moving.In, moving.Also, moving.Closed, moving.Next = inBucket("b"), []coord.ObjectBackend{inBucket("a")}, true, &next
		moving.Extra = map[string]json.RawMessage{"later": json.RawMessage(`{"n":1}`)}
		moving.Also[0].Extra = map[string]json.RawMessage{"later": json.RawMessage(`2`)}
		next.Extra = map[string]json.RawMessage{"later": json.RawMessage(`[3]`)}
		moving.In.Told, moving.Also[0].Told, next.Told, moving.Also[0].GivenUp = true, true, true, true
		moving.Emptying = &coord.Emptying{From: fleetAt(h.now()).DeadlineIn(time.Hour), Through: 1<<53 + 1,
			Extra: map[string]json.RawMessage{"later": json.RawMessage(`"4"`)}}
		moved := h.filesIn(moving)
		held, found, err := h.f.ObjectBackends(h.ctx)
		if err != nil || !found || !reflect.DeepEqual(held, moved) {
			h.t.Fatalf("ObjectBackends = (%+v, %v, %v), want the last write %+v", held, found, err, moved)
		}
		if moving.Version = held.Version; !reflect.DeepEqual(held, moving) {
			h.t.Fatalf("read back %+v, want %+v", held, moving)
		}
		if named := held.Named(); !reflect.DeepEqual(named, []coord.ObjectBackend{moving.In, moving.Also[0], next}) {
			h.t.Fatalf("it names %+v, want the one that new files go into first and the next one last", named)
		}
		// As text, since the last answer may share its bytes with the store as well.
		written, err := json.Marshal(held)
		if err != nil {
			h.t.Fatal(err)
		}
		for _, own := range append(moved.Named(), moving.Named()...) {
			clear(own.Settings)
		}
		moved.Emptying.Through, moving.Emptying.Through = 1, 1
		again, _, err := h.f.ObjectBackends(h.ctx)
		if err != nil {
			h.t.Fatal(err)
		}
		if is, err := json.Marshal(again); err != nil || !bytes.Equal(is, written) || again.Version != held.Version {
			h.t.Fatalf("what a caller did to its own copy made it %s at version %d (%v), want %s at %d", is, again.Version, err, written, held.Version)
		}
	},
}, {
	// A RECORD THAT SAYS NOTHING OF A STORE, or closes others that it doesn't name, would leave every node with
	// nothing to go by.
	name: "a record of where the files are that no node could go by is refused",
	fn: func(h *fleetHarness) {
		b, gone := inBucket("a"), inBucket("a")
		gone.GivenUp = true
		for what, bad := range map[string]coord.ObjectBackends{
			"no store":             {},
			"a store by its name":  {In: coord.ObjectBackend{Settings: json.RawMessage(`"nats"`)}},
			"another that is none": {In: b, Also: []coord.ObjectBackend{{}}},
			"a next that is none":  {In: b, Next: &coord.ObjectBackend{}},
			"one too many":         {In: b, Also: []coord.ObjectBackend{b, b, b}},
			"a next too many":      {In: b, Also: []coord.ObjectBackend{b, b}, Next: &b},
			"closed with no other": {In: b, Next: &b, Closed: true},
			"one gone for new":     {In: gone, Also: []coord.ObjectBackend{b}},
			"a next that is gone":  {In: b, Next: &gone},
			"no day to empty one":  {In: b, Emptying: &coord.Emptying{Through: 7}},
		} {
			if _, ok, err := h.f.SetObjectBackends(h.ctx, bad); !errors.Is(err, coord.ErrInvalidObjectBackends) || ok {
				h.t.Errorf("with %s: (%v, %v), want ErrInvalidObjectBackends", what, ok, err)
			}
		}
		if _, found, err := h.f.ObjectBackends(h.ctx); err != nil || found {
			h.t.Fatalf("a refused record was written: (%v, %v)", found, err)
		}
	},
}, {
	// EVERY NODE HEARS OF A STEP: the record as it stands, the marker, then the writes, each taken here before the
	// next is made, since a reader that is behind may be handed the last alone. A put that asks whether the record
	// stands is no change of it.
	name: "every watch sees where the files are and each change of it",
	fn: func(h *fleetHarness) {
		ctx, cancel := context.WithCancel(h.ctx)
		defer cancel()
		updates, err := h.f.WatchObjectBackends(ctx)
		if err != nil {
			h.t.Fatalf("WatchObjectBackends: %v", err)
		}
		if u := next(h, updates, "object backends"); !u.Current || u.Backends != nil {
			h.t.Fatalf("an empty store's first answer = %+v, want the marker alone", u)
		}
		sees := func(want coord.ObjectBackends) {
			h.t.Helper()
			u := next(h, updates, "object backends")
			if u.Current || u.Backends == nil {
				h.t.Fatalf("the watch saw %+v, want %+v", u, want)
			}
			if !reflect.DeepEqual(*u.Backends, want) {
				h.t.Fatalf("the watch saw %+v, want %+v", *u.Backends, want)
			}
		}
		first := h.filesIn(coord.ObjectBackends{In: inBucket("a")})
		sees(first)
		if stands, standErr := h.f.ObjectBackendsStand(h.ctx, first.Version); standErr != nil || !stands {
			h.t.Fatalf("ObjectBackendsStand = (%v, %v)", stands, standErr)
		}
		second := h.filesIn(coord.ObjectBackends{In: inBucket("b"), Also: []coord.ObjectBackend{inBucket("a")},
			Version: first.Version})
		sees(second)
		again, err := h.f.WatchObjectBackends(ctx)
		if err != nil {
			h.t.Fatalf("WatchObjectBackends again: %v", err)
		}
		if u := next(h, again, "object backends"); u.Backends == nil || !reflect.DeepEqual(*u.Backends, second) {
			h.t.Fatalf("a later watch's first answer = %+v, want the record as it stands", u)
		}
		if u := next(h, again, "object backends"); !u.Current {
			h.t.Fatalf("a later watch's second answer = %+v, want the marker", u)
		}
	},
}, {
	// WHAT A PUT GOES BY IS THE RECORD AS IT IS NOW, never as its node last heard: one that is told that an older
	// record stands would have a row name an object in a store that nobody looks into any more. Asking moves nothing,
	// so any number may ask of one record.
	name: "only the record as it is now stands",
	fn: func(h *fleetHarness) {
		stands := func(version uint64) bool {
			h.t.Helper()
			ok, err := h.f.ObjectBackendsStand(h.ctx, version)
			if err != nil {
				h.t.Fatalf("ObjectBackendsStand(%d): %v", version, err)
			}
			return ok
		}
		if stands(0) || stands(1) {
			h.t.Fatal("a record stands where none was ever written")
		}
		first := h.filesIn(coord.ObjectBackends{In: inBucket("a")})
		if stands(0) || stands(first.Version+1) {
			h.t.Fatal("another version than the record's stands")
		}
		for range 3 {
			if !stands(first.Version) {
				h.t.Fatal("the record as it is does not stand")
			}
		}
		if held, _, err := h.f.ObjectBackends(h.ctx); err != nil || !reflect.DeepEqual(held, first) {
			h.t.Fatalf("asking whether it stands left %+v (%v), want %+v", held, err, first)
		}
		second := h.filesIn(first)
		if stands(first.Version) {
			h.t.Fatal("the record before the last one still stands")
		}
		if !stands(second.Version) {
			h.t.Fatal("the last record does not stand")
		}
	},
}}
