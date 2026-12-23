package natsobj_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/collect"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// uploads is every upload b answers as never finished.
func uploads(t *testing.T, b objstore.Backend) []objstore.Pending {
	t.Helper()
	var out []objstore.Pending
	if err := b.Pending(deadline(t), func(p objstore.Pending) error {
		out = append(out, p)
		return nil
	}); err != nil {
		t.Fatalf("Pending: %v", err)
	}
	return out
}

// leave publishes one piece of an upload of name that goes no further, and is
// its identifier.
func leave(t *testing.T, client jetstream.JetStream, name string) string {
	t.Helper()
	id := nuid.Next()
	if _, err := client.PublishMsg(t.Context(), natsobj.NamedPiece(name, id, []byte("a piece"))); err != nil {
		t.Fatal(err)
	}
	return id
}

// AN UPLOAD STILL RUNNING IS PENDING UNDER ITS NAME, which every piece of it
// says, and the finished object is read by the client's own library as before:
// a header on a piece is no part of the object.
//
// Mutation: put no name on the pieces, and the upload is answered without one;
// put it on the first alone, and the others carry none.
func TestEveryPieceNamesItsObject(t *testing.T) {
	t.Parallel()
	client := memberClient(t)
	b := open(t, client)
	name := objstore.KeyAt(time.Now()).Name()
	data := patterned(2*natsobj.MessageBytes + 100)
	rest, body := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- b.Put(t.Context(), name, rest, objstore.PutMeta{}) }()
	// A BYTE OF THE THIRD PIECE TAKEN is two published, and a piece of
	// another upload acknowledged after them on the same connection is two
	// stored.
	if _, err := body.Write(data[:2*natsobj.MessageBytes+1]); err != nil {
		t.Fatal(err)
	}
	other := leave(t, client, "other")
	running := slices.DeleteFunc(uploads(t, b), func(p objstore.Pending) bool { return p.ID == other })
	if len(running) != 1 || running[0].Name != name || running[0].Leftover {
		t.Fatalf("a running upload of %s is pending as %+v; want it alone, under its name", name, running)
	}
	if _, err := body.Write(data[2*natsobj.MessageBytes+1:]); err != nil {
		t.Fatal(err)
	}
	_ = body.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if left := uploads(t, b); len(left) != 1 || left[0].ID != other {
		t.Fatalf("with the upload finished, %+v are pending; want the other alone", left)
	}

	stream, err := client.Stream(t.Context(), natsobj.Stream)
	if err != nil {
		t.Fatal(err)
	}
	var named []bool
	for seq := uint64(1); len(named) < 3; seq++ {
		msg, err := stream.GetMsg(t.Context(), seq)
		if err != nil {
			t.Fatal(err)
		}
		if msg.Subject == natsobj.PieceSubject(running[0].ID) {
			named = append(named, msg.Header.Get(natsobj.ObjectHeader) == natsobj.NameToken(name))
		}
	}
	if !slices.Equal(named, []bool{true, true, true}) {
		t.Errorf("the pieces that name their object are %v, want every one", named)
	}
	bucket, err := client.ObjectStore(t.Context(), natsobj.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := bucket.GetBytes(t.Context(), name); err != nil || !bytes.Equal(got, data) {
		t.Errorf("the library read %d bytes, %v; want the %d put", len(got), err, len(data))
	}
}

// WHAT THE LEADER HOLDS UNDER AN UPLOAD'S NAME SAYS WHETHER ITS PIECES ARE A
// LEFTOVER: only an object of other pieces stored after them. Nothing there, a
// delete marker, metadata nobody can read and an object whose pieces were
// stored BEFORE them leave it open, since the copy asked may be the one that
// lost theirs. An earlier object's metadata may have landed after them.
//
// Mutation: take any other upload's metadata for the later one, or date an
// upload by its metadata, and an earlier object's makes a leftover; read the
// marker's or no metadata as one, and the pieces of a file its leader lost go.
func TestOnlyALaterUploadMakesPiecesALeftover(t *testing.T) {
	t.Parallel()
	put := func(t *testing.T, b *natsobj.Backend, name string) {
		t.Helper()
		if err := b.Put(t.Context(), name, strings.NewReader("whole"), objstore.PutMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	earlier := func(t *testing.T, b *natsobj.Backend, _ jetstream.JetStream, name string) { put(t, b, name) }
	// again stores the name's metadata once more, as if it landed only now.
	again := func(t *testing.T, client jetstream.JetStream, name string) {
		t.Helper()
		stream, err := client.Stream(t.Context(), natsobj.Stream)
		if err != nil {
			t.Fatal(err)
		}
		was, err := stream.GetLastMsgForSubject(t.Context(), natsobj.MetaSubject(name))
		if err != nil {
			t.Fatal(err)
		}
		late := nats.NewMsg(was.Subject)
		late.Header.Set(jetstream.MsgRollup, jetstream.MsgRollupSubject)
		late.Data = was.Data
		if _, err := client.PublishMsg(t.Context(), late); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		what     string
		before   func(t *testing.T, b *natsobj.Backend, client jetstream.JetStream, name string)
		after    func(t *testing.T, b *natsobj.Backend, client jetstream.JetStream, name, id string)
		leftover bool
	}{
		{what: "nothing"},
		{what: "a later upload", leftover: true,
			after: func(t *testing.T, b *natsobj.Backend, _ jetstream.JetStream, name, _ string) { put(t, b, name) }},
		{what: "an earlier upload", before: earlier},
		{what: "an earlier upload whose metadata landed after the pieces", before: earlier,
			after: func(t *testing.T, _ *natsobj.Backend, client jetstream.JetStream, name, _ string) {
				again(t, client, name)
			}},
		{what: "an earlier upload whose metadata landed between two pieces", before: earlier,
			after: func(t *testing.T, _ *natsobj.Backend, client jetstream.JetStream, name, id string) {
				again(t, client, name)
				if _, err := client.PublishMsg(t.Context(), natsobj.NamedPiece(name, id, []byte("the next"))); err != nil {
					t.Fatal(err)
				}
			}},
		{what: "a delete marker",
			after: func(t *testing.T, b *natsobj.Backend, client jetstream.JetStream, name, _ string) {
				put(t, b, name)
				bucket, err := client.ObjectStore(t.Context(), natsobj.Bucket)
				if err != nil {
					t.Fatal(err)
				}
				if err := bucket.Delete(t.Context(), name); err != nil {
					t.Fatal(err)
				}
			}},
		{what: "unreadable metadata",
			after: func(t *testing.T, b *natsobj.Backend, _ jetstream.JetStream, name, _ string) { spoil(t, b, name) }},
	} {
		t.Run(tc.what, func(t *testing.T) {
			t.Parallel()
			client := memberClient(t)
			b := open(t, client)
			if tc.before != nil {
				tc.before(t, b, client, "asked")
			}
			id := leave(t, client, "asked")
			if tc.after != nil {
				tc.after(t, b, client, "asked", id)
			}
			got := uploads(t, b)
			if len(got) != 1 || got[0].ID != id || got[0].Name != "asked" || got[0].Leftover != tc.leftover {
				t.Errorf("with %s under its name, the upload %s is answered as %+v; want it alone, a leftover %v",
					tc.what, id, got, tc.leftover)
			}
		})
	}
}

// PIECES THAT SAY WHOSE THEY ARE IN A WAY THIS BUILD CANNOT READ ARE NOT
// PIECES THAT SAY NOTHING: a newer build may have spelled the name.
//
// Mutation: read a name that does not decode as none, and a sweep abandons the
// newer build's files by the day's grace alone.
func TestANameThatCannotBeReadIsNotTakenForNone(t *testing.T) {
	t.Parallel()
	client := memberClient(t)
	b := open(t, client)
	want := map[string]bool{}
	for _, tc := range []struct {
		header     nats.Header
		unreadable bool
	}{
		{header: nil},
		{header: nats.Header{"Another-Header": []string{"set"}}},
		{header: nats.Header{natsobj.ObjectHeader: []string{"v2.not-base64!"}}, unreadable: true},
		{header: nats.Header{natsobj.ObjectHeader: []string{""}}, unreadable: true},
	} {
		id := nuid.Next()
		if _, err := client.PublishMsg(t.Context(), &nats.Msg{Subject: natsobj.PieceSubject(id),
			Header: tc.header, Data: []byte("a piece")}); err != nil {
			t.Fatal(err)
		}
		want[id] = tc.unreadable
	}
	got := map[string]bool{}
	for _, p := range uploads(t, b) {
		if p.Name != "" || p.Leftover {
			t.Errorf("a piece with no name this build reads is pending as %+v", p)
		}
		got[p.ID] = p.Unreadable
	}
	if !maps.Equal(got, want) {
		t.Errorf("the uploads whose name cannot be read are %v, want %v", got, want)
	}
}

// A PUT THAT FINISHES AS THE UPLOADS ARE LISTED IS NO UNFINISHED UPLOAD: its
// pieces were listed, and its metadata came after every name was read.
//
// Mutation: answer the pieces whatever their own name's metadata says, and the
// finished object is pending.
func TestPiecesTheirOwnNameHoldsAreNoUnfinishedUpload(t *testing.T) {
	t.Parallel()
	client := memberClient(t)
	b := open(t, client)
	if err := b.Put(t.Context(), "asked", strings.NewReader("whole"), objstore.PutMeta{}); err != nil {
		t.Fatal(err)
	}
	stream, err := client.Stream(t.Context(), natsobj.Stream)
	if err != nil {
		t.Fatal(err)
	}
	first, err := stream.GetMsg(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	p, unfinished, err := natsobj.PendingOf(deadline(t), b, strings.TrimPrefix(first.Subject, natsobj.PieceSubject("")))
	if err != nil || unfinished {
		t.Errorf("the pieces of a finished object = %+v, unfinished %v, %v", p, unfinished, err)
	}
}

// A FILE WHOSE METADATA THE LEADER LOST KEEPS ITS PIECES through a collection
// two days later, and is whole again once a member that holds the metadata
// leads: abandoning the pieces would have taken them from that member too. An
// upload nothing names still goes, in the same sweep.
//
// Mutation: put no name on the pieces, or abandon an upload under a key without
// asking what names it, and the file's bytes are gone.
func TestAFileWhoseMetadataTheLeaderLostKeepsItsPieces(t *testing.T) {
	t.Parallel()
	client := memberClient(t)
	b := open(t, client)
	const later = 48 * time.Hour
	store, err := objstore.NewStore(laterBackend{Backend: b, by: later})
	if err != nil {
		t.Fatal(err)
	}
	data := patterned(natsobj.MessageBytes + 1000)
	file, err := store.Put(t.Context(), bytes.NewReader(data), int64(len(data)), objstore.PutMeta{})
	if err != nil {
		t.Fatal(err)
	}
	died := leave(t, client, objstore.KeyAt(time.Now()).Name())

	stream, err := client.Stream(t.Context(), natsobj.Stream)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := stream.GetLastMsgForSubject(t.Context(), natsobj.MetaSubject(file.Key.Name()))
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Purge(t.Context(), jetstream.WithPurgeSubject(meta.Subject)); err != nil {
		t.Fatal(err)
	}
	r, err := collected(t, store, later, file.Key)
	if err != nil || r.Abandoned != 1 || !strings.Contains(r.SweepError, file.Key.Name()) {
		t.Fatalf("the collection = %+v, %v; want the dead upload %s alone abandoned and %s reported",
			r, err, died, file.Key.Name())
	}
	if _, err := client.Publish(t.Context(), meta.Subject, meta.Data); err != nil {
		t.Fatal(err)
	}
	got, err := b.Get(deadline(t), file.Key.Name(), 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	if read, err := io.ReadAll(got); err != nil || !bytes.Equal(read, data) {
		t.Fatalf("the file read back %d of %d bytes, %v", len(read), len(data), err)
	}
}

// A FILE THAT LOST BOTH ENDS KEEPS WHAT IS LEFT: on a member restarted without
// the block file holding the file's first piece and the one holding its
// metadata, the pieces between them still say whose they are.
//
// Mutation: name the object on the first piece alone, and they are abandoned.
func TestAFileThatLostItsFirstPieceAndItsMetadataKeepsTheRest(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	// The server keeps a bucket of this ceiling in files of four megabytes:
	// the case's file ends in the third, and the one after it in the fourth.
	start := func() (*js.Server, jetstream.JetStream, *natsobj.Backend) {
		srv, err := js.StartServer(t.Context(), js.Config{ServerName: "member", StoreDir: dir,
			StoreMaxBytes: brokertest.StoreMaxBytes})
		if err != nil {
			t.Fatalf("start the member: %v", err)
		}
		t.Cleanup(srv.Shutdown)
		c := client(t, srv)
		return srv, c, openWith(t, c, natsobj.Config{MaxBytes: 20 << 20, Replicas: 1})
	}
	const later = 48 * time.Hour
	stored := func(b *natsobj.Backend) *objstore.Store {
		store, err := objstore.NewStore(laterBackend{Backend: b, by: later})
		if err != nil {
			t.Fatal(err)
		}
		return store
	}
	srv, _, b := start()
	var keys []objstore.Key
	for _, size := range []int{10 << 20, 3 << 20} {
		o, err := stored(b).Put(t.Context(), bytes.NewReader(patterned(size)), int64(size), objstore.PutMeta{})
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, o.Key)
	}
	blocks := blockFiles(t, dir)
	if len(blocks) != 4 {
		t.Fatalf("the bucket is kept in %d files, want four: %q", len(blocks), blocks)
	}
	srv.Shutdown()
	for _, file := range []string{blocks[0], blocks[2]} {
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
	}
	_, c, b := start()
	left := uploads(t, b)
	if len(left) != 1 || left[0].Name != keys[0].Name() || left[0].Leftover {
		t.Fatalf("without its two ends the file is pending as %+v; want it alone, under its name", left)
	}
	subject := natsobj.PieceSubject(left[0].ID)
	held := func() uint64 {
		stream, err := c.Stream(t.Context(), natsobj.Stream)
		if err != nil {
			t.Fatal(err)
		}
		info, err := stream.Info(t.Context(), jetstream.WithSubjectFilter(subject))
		if err != nil {
			t.Fatal(err)
		}
		return info.State.Subjects[subject]
	}
	before := held()
	if before == 0 || before >= 10<<20/natsobj.MessageBytes {
		t.Fatalf("the member holds %d of the file's pieces, want some lost and some left", before)
	}
	r, err := collected(t, stored(b), later, keys...)
	if err != nil || r.Abandoned != 0 || !strings.Contains(r.SweepError, keys[0].Name()) {
		t.Fatalf("the collection = %+v, %v; want nothing abandoned and %s reported", r, err, keys[0].Name())
	}
	if after := held(); after != before {
		t.Errorf("the member holds %d of the file's pieces after the collection, %d before it", after, before)
	}
}

// collected is one collection of store by from now, over rows naming keys.
func collected(t *testing.T, store *objstore.Store, by time.Duration, keys ...objstore.Key) (
	collect.CollectionReport, error) {

	t.Helper()
	c, err := collect.New(collect.Options{Store: store,
		Now: func() time.Time { return time.Now().Add(by) },
		References: collect.References{collect.Records("rows",
			func(context.Context) ([]objstore.Key, error) { return keys, nil })}})
	if err != nil {
		t.Fatal(err)
	}
	return c.Collect(deadline(t))
}

// laterBackend is a backend whose clock reads by ahead of what it stamps, so
// what a case stores now is past the grace.
type laterBackend struct {
	objstore.Backend
	by time.Duration
}

func (b laterBackend) Clock(ctx context.Context) (time.Time, error) {
	at, err := b.Backend.Clock(ctx)
	if err != nil {
		return time.Time{}, fmt.Errorf("the clock %v ahead: %w", b.by, err)
	}
	return at.Add(b.by), nil
}
