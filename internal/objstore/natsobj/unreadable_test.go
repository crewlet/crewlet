package natsobj_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// AN OBJECT THE SERVER CANNOT READ IS NEITHER MISSING NOR DAMAGED, by its
// metadata or by its bytes: both are final to who asks. The last pass of a move to
// another store settles such an object and moves the fleet without it.
//
// Mutation: take the leader's "no message" for an answer (jsapi's confirmed), and
// each read is ErrNotFound.
func TestAnObjectTheServerCannotReadIsNeitherMissingNorDamaged(t *testing.T) {
	t.Parallel()
	const name = "held"
	body := bytes.Repeat([]byte("x"), 3*natsobj.MessageBytes)
	dir := brokertest.TempDir(t)
	start := func() (*js.Server, *natsobj.Backend) {
		srv, err := js.StartServer(t.Context(), js.Config{ServerName: "member", StoreDir: dir,
			StoreMaxBytes: brokertest.StoreMaxBytes})
		if err != nil {
			t.Fatalf("start the member: %v", err)
		}
		t.Cleanup(srv.Shutdown)
		return srv, open(t, client(t, srv))
	}
	srv, b := start()
	if err := b.Put(t.Context(), name, bytes.NewReader(body), objstore.PutMeta{}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	srv.Shutdown()
	_, b = start()
	mend := brokertest.Unopenable(t, dir, natsobj.Stream)

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	final := func(err error) bool {
		return errors.Is(err, objstore.ErrNotFound) || errors.Is(err, objstore.ErrCorrupt)
	}
	if _, err := b.Stat(ctx, name); !errors.Is(err, jsapi.ErrUnread) || final(err) {
		t.Errorf("Stat of an object the server cannot read = %v; want ErrUnread", err)
	}
	if r, err := b.Get(ctx, name, 0, -1); err == nil {
		_, err = io.Copy(io.Discard, r)
		_ = r.Close()
		t.Errorf("Get of an object the server cannot read opened it (its read ended with %v)", err)
	} else if !errors.Is(err, jsapi.ErrUnread) || final(err) {
		t.Errorf("Get of an object the server cannot read = %v; want ErrUnread", err)
	}
	mend()
	r, err := b.Get(ctx, name, 0, -1)
	if err != nil {
		t.Fatalf("Get once its files open: %v", err)
	}
	defer func() { _ = r.Close() }()
	if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, body) {
		t.Errorf("the object once its files open = %d bytes, %v; want its %d", len(got), err, len(body))
	}
}
