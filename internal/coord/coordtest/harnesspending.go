package coordtest

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
)

// ---- the harness memory that waits --------------------------------------- //

// pendingAt is the instant the captures here count from.
var pendingAt = time.Date(2026, 9, 1, 12, 0, 0, 123_000_000, time.UTC)

// pendingCapture is a capture of handle's in harness, taken n seconds after
// [pendingAt], changing one text and one database.
func pendingCapture(handle, harness string, n int) coord.HarnessPending {
	return coord.HarnessPending{
		HarnessPendingHead: coord.HarnessPendingHead{
			ID: coord.HarnessPendingID{Handle: handle, Harness: harness,
				TakenAt: pendingAt.Add(time.Duration(n) * time.Second), OpID: fmt.Sprintf("op-%d", n)},
			V: coord.HarnessPendingVersion, Turn: fmt.Sprintf("turn-%d", n), Launch: fmt.Sprintf("launch-%d", n),
			Changes: 2,
			Databases: []coord.HarnessPendingDatabase{{Path: "memories.sqlite", Digest: strings.Repeat("a", 64),
				Size: 4096, Object: objstore.KeyAt(pendingAt)}},
		},
		Body: fmt.Appendf(nil, "sealed %d", n),
	}
}

// WidestHarnessPending is the record a seat's widest capture files, its head
// at every cap and its body whatever is left of
// [coord.MaxHarnessPendingBytes]. Each path is quotes, which the head's JSON
// writes in two bytes each, the most any byte of a path takes.
func WidestHarnessPending() coord.HarnessPending {
	id := strings.Repeat("i", coord.MaxHarnessPendingIDBytes)
	p := coord.HarnessPending{HarnessPendingHead: coord.HarnessPendingHead{
		ID: coord.HarnessPendingID{Handle: strings.Repeat("h", iam.MaxLogin),
			Harness: strings.Repeat("n", coord.MaxHarnessNameBytes), TakenAt: pendingAt,
			OpID: strings.Repeat("o", coord.MaxHarnessPendingIDBytes)},
		V: coord.HarnessPendingVersion, Turn: id, Launch: id, Changes: 512,
	}}
	// The key it was sealed under and two a rotation brought in while it
	// waited, each at the 255 bytes a keyring key's id may take.
	for _, k := range []string{"a", "b", "c"} {
		p.Keys = append(p.Keys, strings.Repeat(k, 255))
	}
	for i := range coord.MaxHarnessPendingDatabases {
		name := fmt.Sprintf("%03d", i)
		p.Databases = append(p.Databases, coord.HarnessPendingDatabase{
			Path:   name + strings.Repeat(`"`, coord.MaxHarnessPathBytes-len(name)),
			Digest: strings.Repeat("f", 64), Size: 1<<63 - 1, Object: objstore.KeyAt(pendingAt)})
	}
	p.Body = []byte{0}
	head, err := coord.EncodeHarnessPending(p)
	if err != nil {
		panic(err) // the caps above are this record's own
	}
	// ITS SIZE'S DIGITS ARE COUNTED, the body's being as wide as the bound's.
	digits := len(fmt.Sprint(coord.MaxHarnessPendingBytes)) - 1
	p.Body = bytes.Repeat([]byte{0xff}, coord.MaxHarnessPendingBytes-len(head)-digits)
	return p
}

// filed files p, which must land.
func (h *fleetHarness) filed(p coord.HarnessPending) {
	h.t.Helper()
	created, err := h.f.CreateHarnessPending(h.ctx, p)
	if err != nil || !created {
		h.t.Fatalf("CreateHarnessPending(%s) = (%v, %v), want filed", p.ID.OpID, created, err)
	}
}

// waiting is the capture under id, which must wait.
func (h *fleetHarness) waiting(id coord.HarnessPendingID) coord.HarnessPending {
	h.t.Helper()
	p, found, err := h.f.HarnessPending(h.ctx, id)
	if err != nil || !found {
		h.t.Fatalf("HarnessPending(%s) = (found %v, %v), want it waiting", id.OpID, found, err)
	}
	return p
}

// pendingBytes is what the bucket stores.
func (h *fleetHarness) pendingBytes() int64 {
	h.t.Helper()
	n, err := h.f.HarnessPendingBytes(h.ctx)
	if err != nil {
		h.t.Fatalf("HarnessPendingBytes: %v", err)
	}
	return n
}

// samePending reports whether two captures are one, version apart.
func samePending(a, b coord.HarnessPending) bool {
	if len(a.Databases) != len(b.Databases) || !bytes.Equal(a.Body, b.Body) || a.V != b.V ||
		a.Turn != b.Turn || a.Launch != b.Launch || a.Changes != b.Changes ||
		coord.HarnessPendingKey(a.ID) != coord.HarnessPendingKey(b.ID) {
		return false
	}
	for i := range a.Databases {
		if a.Databases[i] != b.Databases[i] {
			return false
		}
	}
	return true
}

func pendingOps(heads []coord.HarnessPendingHead) string {
	var ops []string
	for _, head := range heads {
		ops = append(ops, head.ID.Handle+"/"+head.ID.Harness+"/"+head.ID.OpID)
	}
	return strings.Join(ops, " ")
}

var harnessPendingCases = []fleetCase{{
	// WHEN A CAPTURE WAS FILED IS THE STORE'S WORD, whatever its caller says, and
	// the FIRST write's: a change of the record keeps it, as listed, as read and
	// as answered, and one that lost it is refused.
	//
	// Mutations, each red: keep what a create's caller states; take the last
	// write's instant for the record's; write a change that states none.
	name: "a capture is filed when the store first held it, and stays so",
	fn: func(h *fleetHarness) {
		if keeps, err := h.f.KeepsHarnessPending(h.ctx); !keeps || err != nil {
			h.t.Fatalf("it keeps a queue = (%t, %v), want one", keeps, err)
		}
		p := pendingCapture("ada", "codex", 1)
		p.FiledAt = pendingAt
		h.filed(p)
		first := h.waiting(p.ID)
		if first.FiledAt.IsZero() || first.FiledAt.Equal(pendingAt) || first.FiledAt.Location() != time.UTC {
			h.t.Fatalf("it was filed at %v, want an instant the store stamped, in UTC", first.FiledAt)
		}
		again := first
		for n := range 2 {
			again.Body = fmt.Appendf(nil, "written again %d", n)
			head, held, err := h.f.UpdateHarnessPending(h.ctx, again)
			if err != nil || !held || !head.FiledAt.Equal(first.FiledAt) {
				h.t.Fatalf("written again = (filed at %v, %v, %v), want it held and filed at %v", head.FiledAt, held,
					err, first.FiledAt)
			}
			again = h.waiting(p.ID)
			if !again.FiledAt.Equal(first.FiledAt) {
				h.t.Errorf("after change %d it reads as filed at %v, want %v", n, again.FiledAt, first.FiledAt)
			}
		}
		if heads, err := h.f.HarnessPendingHeads(h.ctx); err != nil || len(heads) != 1 ||
			!heads[0].FiledAt.Equal(first.FiledAt) {
			h.t.Errorf("it lists as %+v (%v), want it filed at %v", heads, err, first.FiledAt)
		}
		again.FiledAt = time.Time{}
		if _, held, err := h.f.UpdateHarnessPending(h.ctx, again); err == nil || held {
			h.t.Errorf("a change stating no instant = (%v, %v), want it refused", held, err)
		}
	},
}, {
	// WHAT IS FILED IS WHAT IS READ, whole by its id and without its body in
	// a listing: a path with every kind of byte a header could lose is kept,
	// a removal is a removal, and a capture of no database says so.
	//
	// Its list of objects is its databases', and never what its caller set.
	//
	// Mutation: state the head in the header unencoded, file one without its
	// databases, or take the caller's list of objects, and this is red.
	name: "a capture reads back whole, and its head without its body",
	fn: func(h *fleetHarness) {
		p := pendingCapture("ada", "codex", 1)
		p.Databases = append(p.Databases,
			coord.HarnessPendingDatabase{Path: "gone é\u2028 <b>&\"q\": x.sqlite ", Removed: true})
		p.Changes = 3
		p.Objects = []objstore.Key{objstore.KeyAt(pendingAt)}
		h.filed(p)
		texts := pendingCapture("ada", "codex", 2)
		texts.Databases = nil
		h.filed(texts)

		got := h.waiting(p.ID)
		if !samePending(got, p) || got.Bytes != len(p.Body) || got.Version == 0 {
			h.t.Errorf("the capture reads back as %+v, want %+v with its size and a version", got, p)
		}
		if !slices.Equal(got.Objects, []objstore.Key{p.Databases[0].Object}) {
			h.t.Errorf("the capture names the objects %v, want its one kept database's, %v", got.Objects,
				p.Databases[0].Object)
		}
		heads, err := h.f.HarnessPendingHeads(h.ctx)
		if err != nil || len(heads) != 2 {
			h.t.Fatalf("HarnessPendingHeads = (%+v, %v), want both", heads, err)
		}
		if listed := (coord.HarnessPending{HarnessPendingHead: heads[0], Body: p.Body}); !samePending(listed, p) ||
			heads[0].Version != got.Version || heads[0].Bytes != len(p.Body) {
			h.t.Errorf("the capture lists as %+v, want the head it reads back with, %+v", heads[0],
				got.HarnessPendingHead)
		}
		if heads[1].Databases == nil || len(heads[1].Databases) != 0 || heads[1].Objects == nil ||
			len(heads[1].Objects) != 0 {
			h.t.Errorf("a capture of no database lists %#v and the objects %#v, want it to say none of either",
				heads[1].Databases, heads[1].Objects)
		}
		if _, found, err := h.f.HarnessPending(h.ctx, pendingCapture("ada", "codex", 9).ID); err != nil || found {
			h.t.Errorf("a capture nobody filed = (found %v, %v), want not found", found, err)
		}
	},
}, {
	// A CAPTURE OF NO CHANGE WAITS LIKE ANY OTHER: a run's last take that found
	// nothing changed still goes behind what waits, to clear what an earlier
	// take left on the run's row. It lists in its turn, reads back, is written
	// again and goes.
	//
	// Mutation: refuse a head of no change where it is written or read, and
	// this is red.
	name: "a capture of no change is filed, listed in its turn and removed",
	fn: func(h *fleetHarness) {
		h.filed(pendingCapture("ada", "codex", 1))
		none := pendingCapture("ada", "codex", 2)
		none.Changes, none.Databases = 0, nil
		h.filed(none)
		h.filed(pendingCapture("ada", "codex", 3))
		listing, err := h.f.ListHarnessPending(h.ctx, "ada")
		want := "ada/codex/op-1 ada/codex/op-2 ada/codex/op-3"
		if got := pendingOps(listing.Heads); err != nil || got != want || len(listing.Unread) != 0 {
			h.t.Fatalf("the seat's list as %q with %d unread (%v), want %q", got, len(listing.Unread), err, want)
		}
		got := h.waiting(none.ID)
		if !samePending(got, none) || got.Objects == nil || len(got.Objects) != 0 {
			h.t.Errorf("the capture reads back as %+v, want %+v naming no object", got, none)
		}
		head, held, err := h.f.UpdateHarnessPending(h.ctx, got)
		if err != nil || !held || head.Changes != 0 {
			h.t.Fatalf("written again = (%+v, %v, %v), want it held and of no change", head, held, err)
		}
		if removed, err := h.f.PurgeHarnessPending(h.ctx, none.ID, head.Version); err != nil || !removed {
			h.t.Errorf("purge = (%v, %v), want it removed", removed, err)
		}
	},
}, {
	// OLDEST FIRST, BY SEAT: a drain applies a seat's captures in the order
	// they were taken, so a later turn's change lands over the earlier one's.
	// One seat's listing holds no other's, a handle that begins with its own
	// included.
	//
	// Mutation: hand the listing back unsorted, or filter on the handle's
	// prefix, and this is red.
	name: "a listing is by seat and harness, oldest first, and a seat's is its own",
	fn: func(h *fleetHarness) {
		for _, p := range []coord.HarnessPending{
			pendingCapture("ada", "codex", 10), pendingCapture("ada2", "codex", 1), pendingCapture("ada", "claude", 5),
			pendingCapture("ada", "codex", 9), pendingCapture("ada", "codex", 2),
		} {
			h.filed(p)
		}
		all, err := h.f.HarnessPendingHeads(h.ctx)
		want := "ada/claude/op-5 ada/codex/op-2 ada/codex/op-9 ada/codex/op-10"
		if got := pendingOps(all); err != nil || got != want+" ada2/codex/op-1" {
			h.t.Errorf("every capture lists as %q (%v), want %q", got, err, want+" ada2/codex/op-1")
		}
		for handle, want := range map[string]string{"": want + " ada2/codex/op-1", "ada": want, "bo": ""} {
			listing, err := h.f.ListHarnessPending(h.ctx, handle)
			if got := pendingOps(listing.Heads); err != nil || got != want || len(listing.Unread) != 0 {
				h.t.Errorf("the listing of %q is %q with %d unread (%v), want %q and none", handle, got,
					len(listing.Unread), err, want)
			}
		}
	},
}, {
	// A CAPTURE IS FILED ONCE: asked again after an answer that was lost, the
	// first record stands and the second call says so, so a retry never waits
	// twice.
	//
	// Mutation: write over a standing record, and this is red.
	name: "a capture filed again is the one filed first",
	fn: func(h *fleetHarness) {
		p := pendingCapture("ada", "codex", 1)
		h.filed(p)
		again := pendingCapture("ada", "codex", 1)
		again.Body = []byte("another body")
		if created, err := h.f.CreateHarnessPending(h.ctx, again); err != nil || created {
			h.t.Errorf("filed again = (%v, %v), want false: it waits already", created, err)
		}
		if got := h.waiting(p.ID); !samePending(got, p) {
			h.t.Errorf("the record is %+v, want the first filed", got)
		}
	},
}, {
	// ONE CHANGE WINS: a database's fresh key is written at the version its
	// writer read, so of two drains one names the object that waits, and the
	// other writes nothing. A record that went is not brought back.
	//
	// Mutation: write the change without its version, and this is red.
	name: "a change lands only at the version it was read at",
	fn: func(h *fleetHarness) {
		p := pendingCapture("ada", "codex", 1)
		h.filed(p)
		read := h.waiting(p.ID)
		first, second := read, read
		first.Databases = []coord.HarnessPendingDatabase{read.Databases[0]}
		first.Databases[0].Object = objstore.KeyAt(pendingAt.Add(time.Hour))
		head, held, err := h.f.UpdateHarnessPending(h.ctx, first)
		if err != nil || !held || head.Version <= read.Version || head.Databases[0] != first.Databases[0] {
			h.t.Fatalf("a change at its version = (%+v, %v, %v), want it written past version %d", head, held, err,
				read.Version)
		}
		if !slices.Equal(head.Objects, []objstore.Key{first.Databases[0].Object}) {
			h.t.Errorf("after the change the record names the objects %v, want the fresh key alone, %v", head.Objects,
				first.Databases[0].Object)
		}
		second.Body = []byte("the other drain's")
		if _, held, err := h.f.UpdateHarnessPending(h.ctx, second); err != nil || held {
			h.t.Errorf("a change at a version already past = (%v, %v), want it refused", held, err)
		}
		if got := h.waiting(p.ID); !samePending(got, first) || got.Version != head.Version {
			h.t.Errorf("the record is %+v, want the first change at version %d", got, head.Version)
		}
		if removed, err := h.f.PurgeHarnessPending(h.ctx, p.ID, head.Version); err != nil || !removed {
			h.t.Fatalf("purge = (%v, %v), want it removed", removed, err)
		}
		first.Version = head.Version
		if _, held, err := h.f.UpdateHarnessPending(h.ctx, first); err != nil || held {
			h.t.Errorf("a change of a removed record = (%v, %v), want it refused", held, err)
		}
		first.Version = 0
		if _, held, err := h.f.UpdateHarnessPending(h.ctx, first); err != nil || held {
			h.t.Errorf("a change at no version = (%v, %v), want it refused: it creates nothing", held, err)
		}
	},
}, {
	// A PURGE TAKES WHAT ITS CALLER READ AND NOTHING NEWER, and leaves
	// nothing behind: a record changed since stays, and once every record is
	// gone the bucket stores no byte, a marker's included.
	//
	// Mutation: purge the key whole, or remove it with the bucket's own
	// delete, and this is red.
	name: "a purge keeps a newer record and leaves no marker",
	fn: func(h *fleetHarness) {
		p := pendingCapture("ada", "codex", 1)
		h.filed(p)
		read := h.waiting(p.ID)
		one := h.pendingBytes()
		h.filed(pendingCapture("ada", "codex", 2))
		if both := h.pendingBytes(); one <= 0 || both <= one {
			h.t.Errorf("the bucket stores %d bytes with one capture and %d with two, want it to grow", one, both)
		}
		changed := read
		changed.Body = []byte("resealed")
		head, held, err := h.f.UpdateHarnessPending(h.ctx, changed)
		if err != nil || !held {
			h.t.Fatalf("change = (%v, %v), want it written", held, err)
		}
		if removed, err := h.f.PurgeHarnessPending(h.ctx, p.ID, read.Version); err != nil || removed {
			h.t.Errorf("a purge at the version read before a change = (%v, %v), want nothing removed", removed, err)
		}
		if got := h.waiting(p.ID); !samePending(got, changed) {
			h.t.Errorf("after that purge the record is %+v, want the change", got)
		}
		if removed, err := h.f.PurgeHarnessPending(h.ctx, p.ID, 0); err != nil || removed {
			h.t.Errorf("a purge at no version = (%v, %v), want nothing removed", removed, err)
		}
		for _, id := range []coord.HarnessPendingID{p.ID, pendingCapture("ada", "codex", 2).ID} {
			at := h.waiting(id).Version
			if id == p.ID && at != head.Version {
				h.t.Errorf("the changed record is at version %d, its write answered %d", at, head.Version)
			}
			if removed, err := h.f.PurgeHarnessPending(h.ctx, id, at); err != nil || !removed {
				h.t.Errorf("a purge at the record's version = (%v, %v), want it removed", removed, err)
			}
			if removed, err := h.f.PurgeHarnessPending(h.ctx, id, at); err != nil || removed {
				h.t.Errorf("a purge asked again = (%v, %v), want nothing left to remove", removed, err)
			}
		}
		if left := h.pendingBytes(); left != 0 {
			h.t.Errorf("with every capture gone the bucket stores %d bytes, want none: a marker is left", left)
		}
		h.filed(p)
	},
}, {
	// AN UNREAD RECORD IS REMOVED BY THE LISTING'S OWN WORD: its key, at the
	// version it was listed at, so one written since stays, and no other key.
	// One no listing could have named is refused: a wildcard would take every
	// record with it. No marker is left.
	//
	// Mutations: purge whatever version the key holds; leave a wildcard, or a
	// key of another class, to the broker.
	name: "a record is removed by the key and version it was listed at",
	fn: func(h *fleetHarness) {
		p, other := pendingCapture("ada", "codex", 1), pendingCapture("ada", "codex", 2)
		h.filed(p)
		h.filed(other)
		p = h.waiting(p.ID)
		listed := coord.UnreadHarnessPending{Key: coord.HarnessPendingKey(p.ID), Version: p.Version}
		if _, updated, err := h.f.UpdateHarnessPending(h.ctx, p); err != nil || !updated {
			h.t.Fatalf("write the record again = (%t, %v), want written", updated, err)
		}
		if removed, err := h.f.PurgeUnreadHarnessPending(h.ctx, listed); err != nil || removed {
			h.t.Errorf("removing it at the version before = (%t, %v), want the newer one kept", removed, err)
		}
		listed.Version = h.waiting(p.ID).Version
		for _, key := range []string{"", coord.HarnessPendingClass, coord.HarnessPendingClass + ".>",
			coord.HarnessPendingClass + ".ada.*", "runs.ada"} {
			removed, err := h.f.PurgeUnreadHarnessPending(h.ctx, coord.UnreadHarnessPending{Key: key,
				Version: listed.Version + 100})
			if err == nil || removed {
				h.t.Errorf("removing %q = (%t, %v), want it refused", key, removed, err)
			}
		}
		for _, want := range []bool{true, false} {
			if removed, err := h.f.PurgeUnreadHarnessPending(h.ctx, listed); err != nil || removed != want {
				h.t.Errorf("removing it as listed = (%t, %v), want %t", removed, err, want)
			}
		}
		if got := h.waiting(other.ID); !samePending(got, other) {
			h.t.Error("the other capture does not read as it was filed")
		}
		if removed, err := h.f.PurgeHarnessPending(h.ctx, other.ID, h.waiting(other.ID).Version); err != nil || !removed {
			h.t.Fatalf("remove the other = (%t, %v), want it gone", removed, err)
		}
		if left := h.pendingBytes(); left != 0 {
			h.t.Errorf("with both gone the bucket stores %d bytes, want none: a marker is left", left)
		}
	},
}, {
	// THE WIDEST RECORD IS STORED, and one byte more is refused as too large
	// before anything is written: its writer names it on its run at once,
	// where an outage would have it tried again.
	//
	// Mutation: leave the head out of what the bound counts, or lower the
	// class's bound, and this is red.
	name: "the widest record is stored whole, and one past it is refused as too large",
	fn: func(h *fleetHarness) {
		p := WidestHarnessPending()
		h.filed(p)
		if got := h.waiting(p.ID); !samePending(got, p) {
			h.t.Error("the widest record does not read back as it was filed")
		}
		if heads, err := h.f.HarnessPendingHeads(h.ctx); err != nil || len(heads) != 1 ||
			len(heads[0].Databases) != coord.MaxHarnessPendingDatabases {
			h.t.Errorf("the widest head lists as %d heads (%v), want one of %d databases", len(heads), err,
				coord.MaxHarnessPendingDatabases)
		}
		past := p
		past.ID.OpID = "past"
		past.Body = append(bytes.Clone(p.Body), 0)
		created, err := h.f.CreateHarnessPending(h.ctx, past)
		h.tooLarge("a waiting capture", err)
		if created {
			h.t.Error("a capture past the bound reads as filed")
		}
		if _, found, err := h.f.HarnessPending(h.ctx, past.ID); err != nil || found {
			h.t.Errorf("the refused capture = (found %v, %v), want nothing stored", found, err)
		}
	},
}}
