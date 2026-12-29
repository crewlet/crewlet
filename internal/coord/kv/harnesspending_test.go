package kv

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/objstore"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/jetstreamtest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/linktest"
)

// A HEAD NOBODY CAN READ IS AN ERROR, NEVER "NOTHING WAITS". The collector
// deletes what no record names, so a record that does not say what it names
// fails a listing of heads alone, and the error says where it is. The listing
// a drain works from names it instead, at the version a purge takes it at,
// beside every head that read, so one record never holds up another seat's.
// It is removed as it was listed, whatever its key names.
//
// Mutation: skip a record whose head does not read, end the drain's listing at
// it, or remove only a key that names a capture, and this is red.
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
			if _, err := createKey(t.Context(), f.js, f.harnessPending.found, tc.key, []byte("body"), beside); err != nil {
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
			if removed, err := f.PurgeUnreadHarnessPending(t.Context(), unread); err != nil || !removed {
				t.Errorf("removing the unread record as listed = (%t, %v), want it gone", removed, err)
			}
			if heads, err := f.HarnessPendingHeads(t.Context()); err != nil || len(heads) != 1 {
				t.Errorf("after it %d heads list (%v), want the other seat's alone", len(heads), err)
			}
		})
	}
}

// A CAPTURE'S BODY NEVER CROSSES FOR ITS HEAD: a leaf lists what waits, as a
// launch does, in a pass of headers. The link's count is the signal: the head crosses
// twice, in the pass and as the bucket's newest message ([jsapi.Leader.IndexAndNewest]).
//
// Mutation: list the captures with their values, and the link carries them.
func TestWaitingCapturesListAcrossALeafsLinkWithoutTheirBodies(t *testing.T) {
	t.Parallel()
	member, leaf, link := overASlowLeaf(t, runLinkRate)
	p := coordtest.WidestHarnessPending()
	if created, err := member.CreateHarnessPending(brokertest.LargeWrite(t), p); err != nil || !created {
		t.Fatalf("file the widest capture = (%v, %v), want filed", created, err)
	}
	before := link.Count(server.DEFAULT_GLOBAL_ACCOUNT, linktest.ToNode).Carried
	listing, err := leaf.ListHarnessPending(t.Context(), p.ID.Handle)
	carried := link.Count(server.DEFAULT_GLOBAL_ACCOUNT, linktest.ToNode).Carried - before
	if err != nil || len(listing.Heads) != 1 || listing.Heads[0].Bytes != len(p.Body) {
		t.Fatalf("list what waits across the link = (%d heads, %v), want the one filed", len(listing.Heads), err)
	}
	if carried >= 3*coord.MaxHarnessPendingHeadBytes {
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
	ctx := brokertest.LargeWrite(t)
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
	if err = f.harnessPending.found.Delete(ctx, coord.HarnessPendingKey(p.ID)); err == nil {
		t.Fatal("a full broker took a marker, so this case shows nothing")
	}
	if removed, err := f.PurgeHarnessPending(ctx, p.ID, held.Version); err != nil || !removed {
		t.Fatalf("purge from a full broker = (%v, %v), want it removed", removed, err)
	}
	if n := streamMessages(ctx, t, f, f.harnessPending.found); n != 0 {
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
	_, dropped := f.PurgeUnreadHarnessPending(t.Context(),
		coord.UnreadHarnessPending{Key: coord.HarnessPendingKey(p.ID), Version: 1})
	_, sized := f.HarnessPendingBytes(t.Context())
	for what, err := range map[string]error{"a listing": listed, "the drain's listing": drained,
		"the collector's read": objects, "a read": read, "a purge": purged, "an unread record's": dropped, "the size": sized} {
		if !errors.Is(err, coord.ErrUnavailable) {
			t.Errorf("%s with no store = %v, want coord.ErrUnavailable", what, err)
		}
	}
	if created, err := f.CreateHarnessPending(t.Context(), p); err == nil || created ||
		strings.Contains(err.Error(), "too large") {
		t.Errorf("a create with no store = (%v, %v), want it unfiled", created, err)
	}
}

// A COMPANY WITH NO ROOM KEEPS NO QUEUE, and says so as an answer: every read
// is an empty queue's, and a capture is refused for good, never as an outage.
// The bucket is made only where the room is there, by the caller's figure and
// then by the broker's, at its whole ceiling, and a node that opened its store
// before then finds it. Once seen, a bucket that is gone is a failure.
//
// Mutations, each red: make the bucket before asking for the room; answer a
// refusal for room as unavailable; look the bucket up once, at the open; look
// it up again after it was seen.
func TestTheHarnessQueueIsKeptOnlyWhereTheBrokerHasRoom(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	ns, nc := embeddedServer(t)
	prefix := fmt.Sprintf("f%d", bucketSeq.Add(1))
	early, booting := openFleetAlone(t, jsOf(nc), InProcess, prefix), openFleetAlone(t, jsOf(nc), InProcess, prefix)
	p := coordtest.WidestHarnessPending()

	none := func(why string) {
		t.Helper()
		if keeps, err := early.KeepsHarnessPending(ctx); keeps || err != nil {
			t.Fatalf("%s: it keeps a queue = (%t, %v), want none", why, keeps, err)
		}
		listing, listed := early.ListHarnessPending(ctx, "")
		_, found, read := early.HarnessPending(ctx, p.ID)
		size, sized := early.HarnessPendingBytes(ctx)
		purged, purging := early.PurgeHarnessPending(ctx, p.ID, 1)
		dropped, dropping := early.PurgeUnreadHarnessPending(ctx,
			coord.UnreadHarnessPending{Key: coord.HarnessPendingKey(p.ID), Version: 1})
		at := p
		at.Version, at.FiledAt, at.Body = 1, time.Now(), []byte{0}
		_, updated, updating := early.UpdateHarnessPending(ctx, at)
		_, swept := early.SweepMarkers(ctx, time.Now())
		if err := errors.Join(listed, read, sized, purging, dropping, updating, swept); err != nil ||
			len(listing.Heads) != 0 || found || size != 0 || purged || dropped || updated {
			t.Fatalf("%s: (%d heads, found %t, %d bytes, purged %t, dropped %t, updated %t, %v), want an empty queue's",
				why, len(listing.Heads), found, size, purged, dropped, updated, err)
		}
		created, err := early.CreateHarnessPending(ctx, p)
		if created || !errors.Is(err, coord.ErrNoHarnessPendingRoom) || errors.Is(err, coord.ErrUnavailable) {
			t.Fatalf("%s: a create = (%t, %v), want it refused for room and never as an outage", why, created, err)
		}
	}
	none("before any data node kept one")

	unread := errors.New("the room did not read")
	for why, room := range map[string]error{"short of room": coord.ErrNoHarnessPendingRoom, "unread": unread} {
		if err := booting.KeepHarnessPending(ctx, func(context.Context) error { return room }); !errors.Is(err, room) {
			t.Fatalf("keeping it where the room is %s = %v, want that answer", why, err)
		}
	}
	none("where the room is not there")

	limits := func(most int64) {
		t.Helper()
		if err := ns.GlobalAccount().UpdateJetStreamLimits(map[string]server.JetStreamAccountLimits{"": {
			MaxMemory: -1, MaxStore: most, MaxStreams: -1, MaxConsumers: -1}}); err != nil {
			t.Fatalf("set the broker's limit: %v", err)
		}
	}
	fits := func(context.Context) error { return nil }
	limits(coord.HarnessPendingMaxBytes - 1)
	if err := booting.KeepHarnessPending(ctx, fits); !errors.Is(err, coord.ErrNoHarnessPendingRoom) {
		t.Fatalf("keeping it on a broker a byte short of its ceiling = %v, want no room", err)
	}
	none("where the broker refused it")

	limits(-1)
	if err := booting.KeepHarnessPending(ctx, fits); err != nil {
		t.Fatalf("keeping it where there is room: %v", err)
	}
	if err := booting.KeepHarnessPending(ctx, func(context.Context) error { return unread }); err != nil {
		t.Fatalf("keeping one that is there = %v, want no room asked for", err)
	}
	stream, err := early.js.Stream(ctx, "KV_"+prefix+harnessPendingSuffix)
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	if most := stream.CachedInfo().Config.MaxBytes; most != coord.HarnessPendingMaxBytes {
		t.Errorf("the bucket reserves %d bytes, want %d", most, coord.HarnessPendingMaxBytes)
	}
	if created, filed := early.CreateHarnessPending(brokertest.LargeWrite(t), p); filed != nil || !created {
		t.Fatalf("a store opened before the bucket was made files = (%t, %v), want filed", created, filed)
	}

	if err = early.js.DeleteStream(ctx, "KV_"+prefix+harnessPendingSuffix); err != nil {
		t.Fatalf("remove the bucket: %v", err)
	}
	if heads, listed := early.HarnessPendingHeads(ctx); listed == nil {
		t.Errorf("a bucket lost after it was seen lists %d heads, want an error", len(heads))
	}
	if _, filed := early.CreateHarnessPending(ctx, p); filed == nil || errors.Is(filed, coord.ErrNoHarnessPendingRoom) {
		t.Errorf("a create in a bucket lost after it was seen = %v, want an outage", filed)
	}
}

// A FULL QUEUE REFUSES THE NEWEST, for every writer and as an answer: what
// waits stays, neither a create nor a change goes past the ceiling, and a purge
// makes the room again. The same from a leaf, whose writes are the member's to
// refuse, and on three copies, written through a member that is not the leader.
//
// Mutations, each red: make the bucket with no ceiling; answer the broker's
// refusal as unavailable, in the create or in the change.
func TestAFullHarnessQueueRefusesTheNewest(t *testing.T) {
	t.Parallel()
	const ceiling = 64 << 10
	fits := func(context.Context) error { return nil }
	t.Run("one member", func(t *testing.T) {
		t.Parallel()
		f := openFleetAlone(t, jsOf(embeddedNATS(t)), InProcess, fmt.Sprintf("f%d", bucketSeq.Add(1)))
		f.harnessPending.cfg.MaxBytes = ceiling
		if err := f.KeepHarnessPending(t.Context(), fits); err != nil {
			t.Fatalf("keep the bucket: %v", err)
		}
		aFullQueueRefuses(t, f)
	})
	t.Run("a leaf's", func(t *testing.T) {
		t.Parallel()
		member, leaf, _ := overASlowLeaf(t, 64<<20)
		stream, err := member.js.Stream(t.Context(), "KV_"+member.harnessPending.cfg.Bucket)
		if err != nil {
			t.Fatalf("read the bucket's stream: %v", err)
		}
		cfg := stream.CachedInfo().Config
		cfg.MaxBytes = ceiling
		if _, err = member.js.UpdateStream(t.Context(), cfg); err != nil {
			t.Fatalf("lower the ceiling: %v", err)
		}
		aFullQueueRefuses(t, leaf)
	})
	t.Run("three copies", func(t *testing.T) {
		t.Parallel()
		c := jetstreamtest.StartCluster(t, 3, js.Config{StoreMaxBytes: coord.HarnessPendingMaxBytes / 2})
		prefix := fmt.Sprintf("f%d", bucketSeq.Add(1))
		on := func(i int) *FleetStore {
			nc, err := c.Servers[i].Conn()
			if err != nil {
				t.Fatalf("member %d: connect: %v", i, err)
			}
			t.Cleanup(nc.Close)
			client, err := jsapi.Embedded().Client(nc)
			if err != nil {
				t.Fatalf("member %d: client: %v", i, err)
			}
			return openFleetOf(t, client, prefix, func(cfg *FleetConfig) {
				cfg.Clustered, cfg.Replicas = true, 3
			})
		}
		keeper := on(0)
		// NO THREE MEMBERS WITH THE ROOM is "no room", never a broker that
		// does not answer.
		if err := keeper.KeepHarnessPending(t.Context(), fits); !errors.Is(err, coord.ErrNoHarnessPendingRoom) {
			t.Fatalf("keeping it where no member has the room = %v, want no room", err)
		}
		keeper.harnessPending.cfg.MaxBytes = ceiling
		if err := keeper.KeepHarnessPending(t.Context(), fits); err != nil {
			t.Fatalf("keep the bucket: %v", err)
		}
		info := streamOf(t.Context(), t, keeper.js, "KV_"+keeper.harnessPending.cfg.Bucket)
		if len(info.Cluster.Replicas) != 2 {
			t.Fatalf("the bucket has %d copies beside its leader's, want 2", len(info.Cluster.Replicas))
		}
		follower := slices.IndexFunc(c.Configs, func(cfg js.Config) bool { return cfg.ServerName != info.Cluster.Leader })
		aFullQueueRefuses(t, on(follower))
	})
}

// aFullQueueRefuses fills f's queue, which holds 64 KiB, and holds it to what
// [TestAFullHarnessQueueRefusesTheNewest] says.
func aFullQueueRefuses(t *testing.T, f *FleetStore) {
	t.Helper()
	ctx := t.Context()
	capture := func(op string, size int) coord.HarnessPending {
		p := coordtest.WidestHarnessPending()
		p.Databases, p.ID.OpID, p.Body = nil, op, make([]byte, size)
		return p
	}
	first := capture("first", 40<<10)
	if created, err := f.CreateHarnessPending(ctx, first); err != nil || !created {
		t.Fatalf("file the first = (%t, %v), want filed", created, err)
	}
	second := capture("second", 30<<10)
	if created, err := f.CreateHarnessPending(ctx, second); created || !errors.Is(err, coord.ErrNoHarnessPendingRoom) ||
		errors.Is(err, coord.ErrUnavailable) {
		t.Fatalf("a capture past the ceiling = (%t, %v), want it refused for room", created, err)
	}
	heads, err := f.HarnessPendingHeads(ctx)
	if err != nil || len(heads) != 1 || heads[0].ID != first.ID {
		t.Fatalf("after the refusal %+v waits (%v), want the first alone", heads, err)
	}
	wider := capture("first", 100<<10)
	wider.Version, wider.FiledAt = heads[0].Version, heads[0].FiledAt
	if _, updated, err := f.UpdateHarnessPending(ctx, wider); updated || !errors.Is(err, coord.ErrNoHarnessPendingRoom) {
		t.Errorf("a change past the ceiling = (%t, %v), want it refused for room", updated, err)
	}
	if removed, err := f.PurgeHarnessPending(ctx, first.ID, heads[0].Version); err != nil || !removed {
		t.Fatalf("purge from a full queue = (%t, %v), want it removed", removed, err)
	}
	if created, err := f.CreateHarnessPending(ctx, second); err != nil || !created {
		t.Errorf("file it again with the room there = (%t, %v), want filed", created, err)
	}
}
