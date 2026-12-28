package kv

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// THE NOTICES BUCKET IS KEPT AS LONG AS A MARK STANDS, whichever build makes it: a
// fleet from before it gains it at the next boot, at the marks' own age. One that
// somebody gave a shorter age refuses a mark it would drop early, and the notice is
// delivered or followed up again rather than taken as done. Mutations: open it at
// another age; write the mark whatever the age in force; answer a failed read as no
// mark; leave a mark that holds a later instant unwritten.
func TestTheNoticesBucketIsKeptAsLongAsAMarkStands(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	js := jsOf(embeddedNATS(t))
	at, err := fleettime.New(nil, nil).Happened(ctx)
	if err != nil {
		t.Fatal(err)
	}
	prefix := fmt.Sprintf("n%d", bucketSeq.Add(1))
	if _, err := openFleetClaims(t, js, prefix, coord.MaxClaimTTL); err != nil {
		t.Fatalf("OpenFleet: %v", err)
	}
	if err := js.DeleteKeyValue(ctx, prefix+noticesSuffix); err != nil {
		t.Fatalf("take the notices bucket away, as a fleet from before it has none: %v", err)
	}
	store, err := openFleetClaims(t, js, prefix, coord.MaxClaimTTL)
	if err != nil {
		t.Fatalf("OpenFleet over a fleet without the notices bucket: %v", err)
	}
	stream, err := js.Stream(ctx, "KV_"+prefix+noticesSuffix)
	if err != nil {
		t.Fatalf("the notices bucket's stream: %v", err)
	}
	if got := stream.CachedInfo().Config.MaxAge; got != coord.NoticeMarkRetention {
		t.Errorf("the notices bucket was made at age %v, want coord.NoticeMarkRetention %v", got,
			coord.NoticeMarkRetention)
	}
	if err := store.MarkNotice(ctx, "subject", at); err != nil {
		t.Errorf("a mark on the bucket the boot made: %v", err)
	}
	// AN EARLIER NOTICE WRITES TOO, so the mark's age counts from it.
	written := func() uint64 {
		info, err := stream.Info(ctx)
		if err != nil {
			t.Fatalf("read the notices bucket's stream: %v", err)
		}
		return info.State.LastSeq
	}
	before := written()
	earlier, err := fleettime.New(nil, nil).HappenedBy(ctx, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkNotice(ctx, "subject", earlier); err != nil {
		t.Errorf("an earlier notice's mark: %v", err)
	}
	if held, ok, err := store.NoticeMark(ctx, "subject"); written() == before || err != nil || !ok || !held.Equal(at) {
		t.Errorf("after an earlier notice the mark reads %v, %v (%v), written again: %v; want %v, written", held, ok,
			err, written() != before, at)
	}
	// A READ NOBODY ANSWERED IS AN ERROR, which a sign-in opens nothing on, and
	// never the absence of a mark.
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := store.NoticeMark(ended, "subject"); err == nil {
		t.Error("a read that was never answered said there is no mark")
	}

	short := fmt.Sprintf("n%d", bucketSeq.Add(1))
	if _, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: short + noticesSuffix,
		TTL: coord.NoticeMarkRetention - time.Minute}); err != nil {
		t.Fatalf("make a shorter notices bucket: %v", err)
	}
	store, err = openFleetClaims(t, js, short, coord.MaxClaimTTL)
	if err != nil {
		t.Fatalf("OpenFleet over a shorter notices bucket: %v", err)
	}
	if err := store.MarkNotice(ctx, "subject", at); !errors.Is(err, coord.ErrTTLTooLong) {
		t.Errorf("a mark the bucket would drop early answered %v, want coord.ErrTTLTooLong", err)
	}
}
