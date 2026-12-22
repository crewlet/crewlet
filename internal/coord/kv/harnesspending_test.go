package kv

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue/jetstream/linktest"
)

// A HEAD NOBODY CAN READ IS AN ERROR, NEVER "NOTHING WAITS". The collector
// deletes what no record names, so a record that does not say what it names
// fails a listing of heads alone, and the error says where it is. The listing
// a drain works from names it instead, at the version a purge takes it at,
// beside every head that read, so one record never holds up another seat's.
// Deleting the seat's memory takes it, whatever its key names.
//
// Mutation: skip a record whose head does not read, end the drain's listing at
// it, or delete only what reads, and this is red.
func TestAWaitingCaptureWhoseHeadDoesNotReadFailsTheListing(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	key := coord.HarnessPendingKey(coord.HarnessPendingID{Handle: "ada", Harness: "codex",
		TakenAt: time.UnixMilli(1_790_000_000_000), OpID: "op-1"})
	for _, tc := range []struct{ name, key, head string }{
		{"no head", key, ""},
		{"no JSON", key, "{"},
		{"no version", key, `{"objects":[],"databases":[]}`},
		{"no database list", key, `{"v":1,"turn":"t","launch":"l","changes":1,"bytes":4,"objects":[]}`},
		{"no object list", key, `{"v":2,"databases":[]}`},
		{"an object with no key", key, `{"v":2,"objects":[null],"databases":[]}`},
		{"a database its objects lack", key, `{"v":1,"objects":[],"databases":[{"path":"memories.sqlite","digest":"` +
			strings.Repeat("a", 64) + `","size":1,"object":"` + objstore.KeyAt(time.UnixMilli(1)).String() + `"}]}`},
		{"a database naming nothing", key, `{"v":2,"objects":[],"databases":[{"path":"memories.sqlite"}]}`},
		{"another key", coord.DocumentKey(coord.HarnessPendingClass, "ada", "codex"), `{"v":1,"objects":[],"databases":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
			var beside stated
			if tc.head != "" {
				beside = headStated(tc.head)
			}
			if _, err := createKey(t.Context(), f.js, f.harnessPending, tc.key, []byte("body"), beside); err != nil {
				t.Fatalf("plant the record: %v", err)
			}
			whole := coordtest.WidestHarnessPending()
			whole.Body = []byte("sealed")
			if created, err := f.CreateHarnessPending(t.Context(), whole); err != nil || !created {
				t.Fatalf("file a capture beside it = (%v, %v), want filed", created, err)
			}
			listing, err := f.ListHarnessPending(t.Context(), "")
			if err != nil || len(listing.Heads) != 1 || listing.Heads[0].ID != whole.ID || len(listing.Unread) != 1 {
				t.Fatalf("the drain's listing = (%d heads, %+v, %v), want the one that reads and the one that does not",
					len(listing.Heads), listing.Unread, err)
			}
			id, _ := coord.HarnessPendingIDOf(tc.key)
			unread := listing.Unread[0]
			if unread.Key != tc.key || unread.ID != id || unread.Version == 0 || unread.Err == nil ||
				!strings.Contains(unread.Err.Error(), tc.key) {
				t.Errorf("the unread record lists as %+v, want its key %q, what that names, its version and why",
					unread, tc.key)
			}
			if heads, err := f.HarnessPendingHeads(t.Context()); err == nil {
				t.Errorf("the listing answered %+v, want an error", heads)
			}
			if keys, err := coord.HarnessPendingObjects(t.Context(), f); err == nil {
				t.Errorf("the collector's read answered %v, want an error", keys)
			}
			if heads, err := f.SeatHarnessPendingHeads(t.Context(), "ada"); err == nil {
				t.Errorf("the seat's listing answered %+v, want an error", heads)
			}
			if gone, err := f.PurgeSeatHarnessPending(t.Context(), "ada", ""); err != nil || gone != 1 {
				t.Errorf("deleting the seat's memory = (%d, %v), want the unread record gone", gone, err)
			}
			if heads, err := f.HarnessPendingHeads(t.Context()); err != nil || len(heads) != 1 {
				t.Errorf("after it %d heads list (%v), want the other seat's alone", len(heads), err)
			}
		})
	}
}

// A CAPTURE'S BODY NEVER CROSSES FOR ITS HEAD: a leaf lists what waits, as a
// launch does, in a pass of headers. The link's count is the signal.
//
// Mutation: list the captures with their values, and the link carries them.
func TestWaitingCapturesListAcrossALeafsLinkWithoutTheirBodies(t *testing.T) {
	t.Parallel()
	member, leaf, link := overASlowLeaf(t, runLinkRate)
	p := coordtest.WidestHarnessPending()
	if created, err := member.CreateHarnessPending(t.Context(), p); err != nil || !created {
		t.Fatalf("file the widest capture = (%v, %v), want filed", created, err)
	}
	before := link.Count(server.DEFAULT_GLOBAL_ACCOUNT, linktest.ToNode).Carried
	heads, err := leaf.SeatHarnessPendingHeads(t.Context(), p.ID.Handle)
	carried := link.Count(server.DEFAULT_GLOBAL_ACCOUNT, linktest.ToNode).Carried - before
	if err != nil || len(heads) != 1 || heads[0].Bytes != len(p.Body) {
		t.Fatalf("list what waits across the link = (%d heads, %v), want the one filed", len(heads), err)
	}
	if carried >= 2*coord.MaxHarnessPendingHeadBytes {
		t.Errorf("listing one head carried %d bytes to the leaf: a body crossed", carried)
	}
}

// A PURGE NEEDS NO ROOM. A broker at its storage limit refuses the marker a KV
// delete writes, so a drain that removed that way could empty nothing just when
// the broker is full; the purge takes the record from it all the same.
//
// Mutation: remove the record with the bucket's own delete, and this is red.
func TestAWaitingCaptureIsRemovedFromAFullBroker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	ns, nc := embeddedServer(t)
	f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	p := coordtest.WidestHarnessPending()
	if created, err := f.CreateHarnessPending(ctx, p); err != nil || !created {
		t.Fatalf("file the capture = (%v, %v), want filed", created, err)
	}
	held, found, err := f.HarnessPending(ctx, p.ID)
	if err != nil || !found {
		t.Fatalf("read the capture = (%v, %v), want it", found, err)
	}
	if err = ns.GlobalAccount().UpdateJetStreamLimits(map[string]server.JetStreamAccountLimits{"": {
		MaxMemory: -1, MaxStore: int64(ns.GlobalAccount().JetStreamUsage().Store), MaxStreams: -1,
		MaxConsumers: -1}}); err != nil {
		t.Fatalf("hold the broker at what it stores: %v", err)
	}
	if err = f.harnessPending.Delete(ctx, coord.HarnessPendingKey(p.ID)); err == nil {
		t.Fatal("a full broker took a marker, so this case shows nothing")
	}
	if removed, err := f.PurgeHarnessPending(ctx, p.ID, held.Version); err != nil || !removed {
		t.Fatalf("purge from a full broker = (%v, %v), want it removed", removed, err)
	}
	if n := streamMessages(ctx, t, f, f.harnessPending); n != 0 {
		t.Errorf("the stream holds %d messages after the purge, want none", n)
	}
}

// A STORE THAT DOES NOT ANSWER IS UNAVAILABLE, never "nothing waits" and never
// a size of none, which would let the engine file past its bound.
//
// Mutation: answer an empty listing, or zero bytes, on an error, and this is
// red.
func TestASilentStoreNeverReadsAsNothingWaiting(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	f := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
	nc.Close()
	p := coordtest.WidestHarnessPending()
	_, listed := f.HarnessPendingHeads(t.Context())
	_, drained := f.ListHarnessPending(t.Context(), "")
	_, objects := coord.HarnessPendingObjects(t.Context(), f)
	_, _, read := f.HarnessPending(t.Context(), p.ID)
	_, purged := f.PurgeHarnessPending(t.Context(), p.ID, 1)
	_, deleted := f.PurgeSeatHarnessPending(t.Context(), p.ID.Handle, "")
	_, sized := f.HarnessPendingBytes(t.Context())
	for what, err := range map[string]error{"a listing": listed, "the drain's listing": drained,
		"the collector's read": objects, "a read": read, "a purge": purged, "a seat's deletion": deleted, "the size": sized} {
		if !errors.Is(err, coord.ErrUnavailable) {
			t.Errorf("%s with no store = %v, want coord.ErrUnavailable", what, err)
		}
	}
	if created, err := f.CreateHarnessPending(t.Context(), p); err == nil || created ||
		strings.Contains(err.Error(), "too large") {
		t.Errorf("a create with no store = (%v, %v), want it unfiled", created, err)
	}
}
