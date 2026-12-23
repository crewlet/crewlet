package natsobj_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/collect"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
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

// leave publishes the first piece of an upload of name that goes no further,
// and is its identifier.
func leave(t *testing.T, client jetstream.JetStream, name string) string {
	t.Helper()
	id := nuid.Next()
	if _, err := client.PublishMsg(t.Context(), natsobj.NamedPiece(name, id, []byte("a piece"))); err != nil {
		t.Fatal(err)
	}
	return id
}

// AN UPLOAD STILL RUNNING IS PENDING UNDER ITS NAME, which only its first piece
// says, and the finished object is read by the client's own library as before:
// a header on a piece is no part of the object.
//
// Mutation: put no name on the first piece, and the upload is answered without
// one; put it on every piece, and the second carries it.
func TestAnUploadsFirstPieceNamesItsObject(t *testing.T) {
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
			named = append(named, msg.Header.Get(natsobj.ObjectHeader) != "")
		}
	}
	if !slices.Equal(named, []bool{true, false, false}) {
		t.Errorf("the pieces that name their object are %v, want the first alone", named)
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
// delete marker, metadata nobody can read and an object stored BEFORE the
// pieces leave it open, since the copy asked may be the one that lost theirs.
//
// Mutation: take any other upload's metadata for the later one, and an earlier
// object's makes a leftover; read the marker's or no metadata as one, and the
// pieces of a file its leader lost go.
func TestOnlyALaterUploadMakesPiecesALeftover(t *testing.T) {
	t.Parallel()
	put := func(t *testing.T, b *natsobj.Backend, name string) {
		t.Helper()
		if err := b.Put(t.Context(), name, strings.NewReader("whole"), objstore.PutMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		what     string
		before   func(t *testing.T, b *natsobj.Backend, client jetstream.JetStream, name string)
		after    func(t *testing.T, b *natsobj.Backend, client jetstream.JetStream, name string)
		leftover bool
	}{
		{what: "nothing"},
		{what: "a later upload", leftover: true,
			after: func(t *testing.T, b *natsobj.Backend, _ jetstream.JetStream, name string) { put(t, b, name) }},
		{what: "an earlier upload",
			before: func(t *testing.T, b *natsobj.Backend, _ jetstream.JetStream, name string) { put(t, b, name) }},
		{what: "a delete marker",
			after: func(t *testing.T, b *natsobj.Backend, client jetstream.JetStream, name string) {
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
			after: func(t *testing.T, b *natsobj.Backend, _ jetstream.JetStream, name string) { spoil(t, b, name) }},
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
				tc.after(t, b, client, "asked")
			}
			got := uploads(t, b)
			if len(got) != 1 || got[0].ID != id || got[0].Name != "asked" || got[0].Leftover != tc.leftover {
				t.Errorf("with %s under its name, the upload %s is answered as %+v; want it alone, a leftover %v",
					tc.what, id, got, tc.leftover)
			}
		})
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
// Mutation: put no name on the first piece, or abandon an upload under a key
// without asking what names it, and the file's bytes are gone.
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
	c, err := collect.New(collect.Options{Store: store,
		Now: func() time.Time { return time.Now().Add(later) },
		References: collect.References{collect.Records("rows",
			func(context.Context) ([]objstore.Key, error) { return []objstore.Key{file.Key}, nil })}})
	if err != nil {
		t.Fatal(err)
	}
	r, err := c.Collect(deadline(t))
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
