package coordtest

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// ---- push devices -------------------------------------------------------- //

const (
	pushDeviceA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	pushDeviceB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	pushPersonAda  = "01938a6e-7a3e-7cd1-9b2a-0f1e2d3c4b5a"
	pushPersonGrey = "01938a6e-7a3e-7cd1-9b2a-0f1e2d3c4b5b"
	pushLineage    = "01938a6e-7a3e-7cd1-9b2a-0f1e2d3c4b5c"
)

func pushDevice(id string) coord.PushDevice {
	return coord.PushDevice{ID: id, Person: pushPersonAda,
		Session: coord.PushSession{Lineage: pushLineage, Epoch: 3, Generation: 1, Start: 42, KeyTag: "tag-of-k"},
		Key:     strings.Repeat("k", 87), Sealed: "enc:v1:k:sealed", Groups: []string{"needs_you", "messages"}}
}

// addRead adds d and reads it back, as a node reads a device before its update.
func addRead(h *fleetHarness, d coord.PushDevice) coord.PushDevice {
	h.t.Helper()
	if added, err := h.f.AddPushDevice(h.ctx, d); err != nil || !added {
		h.t.Fatalf("add %.8s: added %v, %v", d.ID, added, err)
	}
	return readPushDevice(h, d.ID)
}

func readPushDevice(h *fleetHarness, id string) coord.PushDevice {
	h.t.Helper()
	d, found, err := h.f.PushDevice(h.ctx, id)
	if err != nil || !found {
		h.t.Fatalf("read %.8s back: found %v, %v", id, found, err)
	}
	return d
}

var pushDeviceCases = []fleetCase{{
	// ONE BROWSER IS ONE PERSON'S: two people who turn notifications on in it at
	// once leave one record, which one of them wrote.
	name: "of any number of adds of one device, one is written",
	fn: func(h *fleetHarness) {
		var added atomic.Int32
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Go(func() {
				d := pushDevice(pushDeviceA)
				if i%2 == 1 {
					d.Person = pushPersonGrey
				}
				won, err := h.f.AddPushDevice(h.ctx, d)
				if err != nil {
					h.t.Errorf("AddPushDevice: %v", err)
				}
				if won {
					added.Add(1)
				}
			})
		}
		wg.Wait()
		if added.Load() != 1 {
			h.t.Errorf("%d adds were written, want exactly one", added.Load())
		}
		if all, err := h.f.ListPushDevices(h.ctx); err != nil || len(all) != 1 {
			h.t.Errorf("ListPushDevices = %+v, %v; want the one device", all, err)
		}
	},
}, {
	// A DEVICE TAKEN OVER, REMOVED OR ENDED IS NEVER WRITTEN BACK by a node that
	// read it before: an update and a delete hold only at the version read.
	name: "an update and a delete hold only at the version read",
	fn: func(h *fleetHarness) {
		first := addRead(h, pushDevice(pushDeviceA))
		taken := first
		taken.Person = pushPersonGrey
		if won, err := h.f.UpdatePushDevice(h.ctx, taken); err != nil || !won {
			h.t.Fatalf("an update at the version read: %v, %v", won, err)
		}
		now := readPushDevice(h, pushDeviceA)
		if now.Person != pushPersonGrey || now.Version == first.Version {
			h.t.Fatalf("after the update: %+v", now)
		}
		if won, err := h.f.UpdatePushDevice(h.ctx, first); err != nil || won {
			h.t.Errorf("an update at a stale version = %v, %v; want it refused", won, err)
		}
		if gone, err := h.f.DeletePushDevice(h.ctx, first); err != nil || gone {
			h.t.Errorf("a delete at a stale version = %v, %v; want it refused", gone, err)
		}
		unread := now
		unread.Version = 0
		if won, err := h.f.UpdatePushDevice(h.ctx, unread); err != nil || won {
			h.t.Errorf("an update that names no version = %v, %v; want it refused", won, err)
		}
		if gone, err := h.f.DeletePushDevice(h.ctx, now); err != nil || !gone {
			h.t.Errorf("a delete at the version read = %v, %v; want it taken", gone, err)
		}
		if won, err := h.f.UpdatePushDevice(h.ctx, now); err != nil || won {
			h.t.Errorf("an update of an ended device = %v, %v; want it refused, not written back", won, err)
		}
		if _, found, err := h.f.PushDevice(h.ctx, pushDeviceA); err != nil || found {
			h.t.Errorf("an ended device still reads (found %v, %v)", found, err)
		}
		if added, err := h.f.AddPushDevice(h.ctx, pushDevice(pushDeviceA)); err != nil || !added {
			h.t.Errorf("adding an ended device again = %v, %v; want it added", added, err)
		}
	},
}, {
	name: "every device is its own record, listed by id with what it was written with",
	fn: func(h *fleetHarness) {
		for _, id := range []string{pushDeviceB, pushDeviceA} {
			addRead(h, pushDevice(id))
		}
		all, err := h.f.ListPushDevices(h.ctx)
		if err != nil || len(all) != 2 || all[0].ID != pushDeviceA || all[1].ID != pushDeviceB {
			h.t.Fatalf("ListPushDevices = %+v, %v; want a then b", all, err)
		}
		want := pushDevice(pushDeviceA)
		got := all[0]
		if got.Person != want.Person || got.Session != want.Session || got.Key != want.Key ||
			got.Sealed != want.Sealed || !slices.Equal(got.Groups, want.Groups) || got.Removed || got.Version == 0 {
			h.t.Errorf("a listed device lost its fields: %+v", got)
		}
	},
}, {
	// A REMOVED DEVICE KEEPS ITS RECORD AND NOTHING ELSE: what reads it learns
	// that it was removed, and nothing could still be sent to it.
	name: "a removed device reads as removed, with no address left in it",
	fn: func(h *fleetHarness) {
		d := addRead(h, pushDevice(pushDeviceA))
		d.Removed, d.Sealed, d.Groups = true, "", nil
		if won, err := h.f.UpdatePushDevice(h.ctx, d); err != nil || !won {
			h.t.Fatalf("remove: %v, %v", won, err)
		}
		if got := readPushDevice(h, pushDeviceA); !got.Removed || got.Sealed != "" || len(got.Groups) != 0 {
			h.t.Errorf("a removed device reads %+v", got)
		}
	},
}, {
	// WHEN A DEVICE WAS ADDED AND LAST CONFIRMED ARE THE REGISTER'S (ADR-0210):
	// adding stamps both, a confirmation written with a zero SeenAt stamps that
	// one alone, and any other write carries both.
	//
	// Mutation: resolve a zero instant to anything but its own revision's stamp,
	// and the confirmation reads the wrong one.
	name: "a device's instants are the stamps of the writes that said so",
	fn: func(h *fleetHarness) {
		first := addRead(h, pushDevice(pushDeviceA))
		if first.AddedAt.IsZero() || !first.AddedAt.Equal(first.SeenAt) {
			h.t.Fatalf("an added device reads added %v, seen %v; want one stamp for both", first.AddedAt, first.SeenAt)
		}
		h.jump(time.Hour)
		confirmed := first
		confirmed.SeenAt = coord.Stored[coord.InPositions]{}
		if won, err := h.f.UpdatePushDevice(h.ctx, confirmed); err != nil || !won {
			h.t.Fatalf("confirm: %v, %v", won, err)
		}
		seen := readPushDevice(h, pushDeviceA)
		if !seen.AddedAt.Equal(first.AddedAt) || !first.SeenAt.Before(seen.SeenAt) {
			h.t.Fatalf("a confirmed device reads added %v, seen %v; want added carried and seen moved from %v",
				seen.AddedAt, seen.SeenAt, first.SeenAt)
		}
		h.jump(time.Hour)
		resealed := seen
		resealed.Sealed = "enc:v1:j:again"
		if won, err := h.f.UpdatePushDevice(h.ctx, resealed); err != nil || !won {
			h.t.Fatalf("reseal: %v, %v", won, err)
		}
		if got := readPushDevice(h, pushDeviceA); !got.AddedAt.Equal(seen.AddedAt) || !got.SeenAt.Equal(seen.SeenAt) {
			h.t.Errorf("a device written again without being confirmed reads added %v, seen %v; want %v, %v",
				got.AddedAt, got.SeenAt, seen.AddedAt, seen.SeenAt)
		}
	},
}, {
	// THE SHAPES ARE THE GUARD: neither a push address nor a person's name
	// reaches the fleet's store outside the sealed half.
	name: "a device that is not the promised shape is refused and leaves nothing",
	fn: func(h *fleetHarness) {
		mutate := func(change func(*coord.PushDevice)) coord.PushDevice {
			d := pushDevice(pushDeviceA)
			change(&d)
			return d
		}
		stamped := coord.StoredOn[coord.InPositions](h.now())
		for name, bad := range map[string]coord.PushDevice{
			"an address as its id": mutate(func(d *coord.PushDevice) { d.ID = "https://push.example.com/a" }),
			"an upper-case id":     mutate(func(d *coord.PushDevice) { d.ID = strings.ToUpper(pushDeviceA) }),
			"a name as its person": mutate(func(d *coord.PushDevice) { d.Person = "ada" }),
			"no session":           mutate(func(d *coord.PushDevice) { d.Session.Lineage = "" }),
			"no key of a session":  mutate(func(d *coord.PushDevice) { d.Session.KeyTag = "" }),
			"a key's tag too long": mutate(func(d *coord.PushDevice) { d.Session.KeyTag = strings.Repeat("k", coord.MaxPushKeyTagBytes+1) }),
			"no server key":        mutate(func(d *coord.PushDevice) { d.Key = "" }),
			"nothing sealed":       mutate(func(d *coord.PushDevice) { d.Sealed = "" }),
			"a sealed half too long": mutate(func(d *coord.PushDevice) {
				d.Sealed = strings.Repeat("s", coord.MaxPushDeviceSealedBytes+1)
			}),
			"no group":            mutate(func(d *coord.PushDevice) { d.Groups = nil }),
			"a group named twice": mutate(func(d *coord.PushDevice) { d.Groups = []string{"messages", "messages"} }),
			"words as a group":    mutate(func(d *coord.PushDevice) { d.Groups = []string{"Needs you"} }),
			"a group's name too long": mutate(func(d *coord.PushDevice) {
				d.Groups = []string{strings.Repeat("g", coord.MaxPushDeviceGroupBytes+1)}
			}),
			"removed with its address": mutate(func(d *coord.PushDevice) { d.Removed, d.Groups = true, nil }),
			"removed with its groups":  mutate(func(d *coord.PushDevice) { d.Removed, d.Sealed = true, "" }),
			"an instant added":         mutate(func(d *coord.PushDevice) { d.AddedAt = stamped }),
			"an instant seen":          mutate(func(d *coord.PushDevice) { d.SeenAt = stamped }),
		} {
			if added, err := h.f.AddPushDevice(h.ctx, bad); err == nil || added {
				h.t.Errorf("AddPushDevice with %s: added %v, %v; want it refused", name, added, err)
			}
		}
		many := pushDevice(pushDeviceA)
		many.Groups = nil
		for i := range coord.MaxPushDeviceGroups + 1 {
			many.Groups = append(many.Groups, "g"+strings.Repeat("x", i))
		}
		if added, err := h.f.AddPushDevice(h.ctx, many); err == nil || added {
			h.t.Errorf("AddPushDevice with %d groups: added %v, %v; want it refused", len(many.Groups), added, err)
		}
		if all, _ := h.f.ListPushDevices(context.WithoutCancel(h.ctx)); len(all) != 0 {
			h.t.Errorf("a refused device left %+v behind", all)
		}
		held := addRead(h, pushDevice(pushDeviceA))
		unadded := held
		unadded.AddedAt = coord.Stored[coord.InPositions]{}
		if won, err := h.f.UpdatePushDevice(h.ctx, unadded); err == nil || won {
			h.t.Errorf("an update that drops when it was added: %v, %v; want it refused", won, err)
		}
	},
}}
