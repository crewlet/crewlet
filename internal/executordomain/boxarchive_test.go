package executordomain_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A SEALED BOX OPENS ONLY UNDER ITS OWN ROW: sealed under the seat, the turn
// and its object's key, apart from every session's associated data, so an
// object moved under another turn's row, another seat's, or read as a session
// fails to open, and the restore reads it as corrupt.
//
// Mutation: seal the box under the seat alone, or under [executordomain.AAD],
// and a case opens.
func TestASealedBoxOpensOnlyUnderItsOwnRow(t *testing.T) {
	t.Parallel()
	store, _ := sessionStore(t, "k1")
	turn := statelog.NewOpID(time.Now(), "")
	plain := archive(t, 2*secrets.StreamChunkBytes+5)
	object, err := store.PutBox(t.Context(), "ana", turn, io.NopCloser(bytes.NewReader(plain)))
	if err != nil {
		t.Fatalf("PutBox: %v", err)
	}
	read := func(row executorkeep.BoxArchiveRow) ([]byte, error) {
		r, err := store.OpenBox(t.Context(), row)
		if err != nil {
			return nil, err
		}
		got, err := io.ReadAll(r)
		return got, errors.Join(err, r.Close())
	}
	own := executorkeep.BoxArchiveRow{Handle: "ana", Turn: turn, Object: object}
	if got, err := read(own); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("the box opened under its own row read (%d bytes, %v), want the archive", len(got), err)
	}
	for name, other := range map[string]executorkeep.BoxArchiveRow{
		"another turn": {Handle: "ana", Turn: statelog.NewOpID(time.Now(), ""), Object: object},
		"another seat": {Handle: "ben", Turn: turn, Object: object},
	} {
		if _, err := read(other); !errors.Is(err, executordomain.ErrUnreadable) {
			t.Errorf("the box opened under %s's row: %v, want ErrUnreadable", name, err)
		}
	}
	asSession := executordomain.Session{Handle: "ana", Turn: turn, Object: object}
	if _, err := readAll(t, store, asSession); !errors.Is(err, executordomain.ErrUnreadable) {
		t.Errorf("the box opened as the turn's session: %v, want ErrUnreadable", err)
	}
}

// newBoxOf is the sealed box of handle's turn in conversation, of size bytes,
// minted at the writers' clock.
func newBoxOf(handle, conversation, turn string, size int64) executordomain.NewBoxArchive {
	return executordomain.NewBoxArchive{Handle: handle, Turn: turn, ConversationKey: conversation,
		Object: objstore.Object{Key: objstore.KeyAt(writerClock), Hash: objstore.HashOf([]byte("box/" + turn)),
			Size: size},
		Base: executorkeep.BoxBaseWhole, Harness: "claude-code", Cell: "container", Setup: "setup-1",
		BoxSince: writerClock, Budget: executorkeep.BoxArchiveMaxBytes}
}

// A TAKE CUT SHORT IS FINISHED BY ITS RELAUNCH, and taken over once its turn
// is ended lost: the taker's node dies between its take and its restore, its
// relaunch (the same turn) takes again and restores, while a second
// continuation is refused; once the taker is ended lost, the next continuation
// takes the box. Nothing is lost between the take and the restore.
//
// Mutation: refuse a take whose row already names its taker, or refuse a take
// over a taker that ended, and a step goes red.
func TestATakeCutShortIsFinishedByItsRelaunch(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	ctx := t.Context()
	base, taker, next := newTurnID(), newTurnID(), newTurnID()
	n.recorded(newCaptureOf("ana", "chat:a", base, 1, 1<<20, 64<<20))
	n.completed("ana", base, "chat:a")
	box := newBoxOf("ana", "chat:a", base, 1<<20)
	if _, err := n.writer.NameBoxArchive(ctx, engineCall(), box); err != nil {
		t.Fatalf("name the base's box: %v", err)
	}
	if _, err := n.writer.NameBoxArchive(ctx, engineCall(), box); !errors.Is(err, executordomain.ErrInvalid) {
		t.Errorf("a second name of the base's box: %v, want ErrInvalid", err)
	}
	if _, err := n.writer.Begin(ctx, engineCall(), beginFrom(n.headOf("ana", "chat:a"), "ana", taker,
		"chat:a")); err != nil {
		t.Fatalf("begin the taker: %v", err)
	}
	take := func(by string) error {
		_, err := n.writer.TakeBoxArchive(ctx, engineCall(), "ana", "chat:a", base, box.Object.Key, by)
		return err
	}
	if err := take(taker); err != nil {
		t.Fatalf("the taker's take: %v", err)
	}
	// THE TAKER'S NODE DIES HERE; its relaunch takes again.
	if err := take(taker); err != nil {
		t.Fatalf("the relaunched taker's take: %v, want it taken again", err)
	}
	if _, err := n.writer.Begin(ctx, engineCall(), beginFrom(n.headOf("ana", "chat:a"), "ana", next,
		"chat:a")); err != nil {
		t.Fatalf("begin the next continuation: %v", err)
	}
	if err := take(next); !errors.Is(err, executordomain.ErrBoxArchiveTaken) {
		t.Errorf("a second continuation's take beside a live taker: %v, want ErrBoxArchiveTaken", err)
	}
	if _, err := n.writer.EndLost(ctx, engineCall(), "ana", "chat:a", taker, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("end the taker lost: %v", err)
	}
	if err := take(next); err != nil {
		t.Errorf("the next continuation's take over a taker ended lost: %v", err)
	}
	row, err := n.reader().BoxArchive(ctx, "ana", base, statelog.Freshness{Level: statelog.ReadStale})
	if err != nil || row.TakenBy != next || row.Object.Key != box.Object.Key {
		t.Errorf("the base's box reads (%+v, %v), want it taken by the next continuation", row, err)
	}
	if _, err := n.writer.ReleaseBoxArchive(ctx, engineCall(), "ana", "chat:a", base, box.Object.Key,
		executorkeep.BoxReleaseRestored); err != nil {
		t.Fatalf("release the restored box: %v", err)
	}
	if _, err := n.reader().BoxArchive(ctx, "ana", base,
		statelog.Freshness{Level: statelog.ReadStale}); !errors.Is(err, executordomain.ErrNotFound) {
		t.Errorf("the released box reads %v, want ErrNotFound", err)
	}
}

// A SEALED BOX'S ROW NAMES ITS LAST LAUNCH'S MEMORY RECORD as its name gave
// it, which a restore brings the box's memory back to that launch's setup by;
// a digest that is no SHA-256 in lowercase hex is refused, and a name carrying
// one is stamped at the version every reader is gated to, which an older build
// retains rather than apply without it.
//
// Mutations, each red: drop the column from the apply or the read; accept any
// digest; drop the field's versioned row.
func TestASealedBoxsRowNamesItsLastLaunchsMemoryRecord(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	ctx := t.Context()
	base := newTurnID()
	n.recorded(newCaptureOf("ana", "chat:a", base, 1, 1<<20, 64<<20))
	n.completed("ana", base, "chat:a")
	box := newBoxOf("ana", "chat:a", base, 1<<20)
	digest := strings.Repeat("ab", 32)
	for _, bad := range []string{"not a digest", strings.ToUpper(digest), digest[:62]} {
		box.MemoryLaunch = bad
		if _, err := n.writer.NameBoxArchive(ctx, engineCall(), box); !errors.Is(err, executordomain.ErrInvalid) {
			t.Errorf("a box naming memory record %q: %v, want ErrInvalid", bad, err)
		}
	}
	box.MemoryLaunch = digest
	if _, err := n.writer.NameBoxArchive(ctx, engineCall(), box); err != nil {
		t.Fatalf("name the base's box: %v", err)
	}
	row, err := n.reader().BoxArchive(ctx, "ana", base, statelog.Freshness{Level: statelog.ReadStale})
	if err != nil || row.MemoryLaunch != digest {
		t.Errorf("the base's box names memory record %q (%v), want %q", row.MemoryLaunch, err, digest)
	}
	raw, err := carryingSuiteRecord(statelog.VersionedField{Name: "BoxArchive.MemoryLaunch"})
	if err != nil {
		t.Fatal(err)
	}
	if env, err := executordomain.DecodeEnvelope(raw); err != nil || env.V != executordomain.BoxArchiveVersion ||
		env.V <= 17 {
		t.Errorf("a name carrying its memory record is stamped %d (%v), want the %d its gate asks, above the "+
			"box archive op's 17", env.V, err, executordomain.BoxArchiveVersion)
	}
}

// A SEALED BOX'S ROW CROSSES THE LOG WHOLE: every field of the sandbox's row,
// named as the engine names it ([executordomain.NewBoxArchiveOf]) and taken
// by its next turn, reads back from the store as it was, the log's own
// instant of the name its MadeAt.
//
// Mutation: drop any field from NewBoxArchiveOf, the apply or the read, and
// it goes red.
func TestASealedBoxsRowCrossesTheLogWhole(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	ctx := t.Context()
	base, taker := newTurnID(), newTurnID()
	n.recorded(newCaptureOf("ana", "chat:a", base, 1, 1<<20, 64<<20))
	n.completed("ana", base, "chat:a")
	want := executorkeep.BoxArchiveRow{Handle: "ana", Turn: base, ConversationKey: "chat:a",
		Object: objstore.Object{Key: objstore.KeyAt(writerClock), Hash: objstore.HashOf([]byte("box/" + base)),
			Size: 1 << 20},
		Base: executorkeep.BoxBaseDelta, BaseKey: "home-1", ImageID: "sha256:img", Harness: "claude-code",
		Cell: "container", Setup: "setup-1", BoxSince: writerClock.Add(-time.Hour),
		LeftOut: []string{".config/tool/token"}, LeftOutMore: 2, MemoryLaunch: strings.Repeat("cd", 32),
		TakenBy: taker}
	if _, err := n.writer.NameBoxArchive(ctx, engineCall(),
		executordomain.NewBoxArchiveOf(want, executorkeep.BoxArchiveMaxBytes)); err != nil {
		t.Fatalf("name the base's box: %v", err)
	}
	if _, err := n.writer.Begin(ctx, engineCall(), beginFrom(n.headOf("ana", "chat:a"), "ana", taker,
		"chat:a")); err != nil {
		t.Fatalf("begin the taker: %v", err)
	}
	if _, err := n.writer.TakeBoxArchive(ctx, engineCall(), "ana", "chat:a", base, want.Object.Key,
		taker); err != nil {
		t.Fatalf("the taker's take: %v", err)
	}
	got, err := n.reader().BoxArchive(ctx, "ana", base, statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		t.Fatal(err)
	}
	if got.MadeAt.IsZero() {
		t.Error("the row names no instant the log named it at")
	}
	want.MadeAt = got.MadeAt
	rv := reflect.ValueOf(want)
	for i := range rv.NumField() {
		if rv.Field(i).IsZero() {
			t.Errorf("the case's row sets no %s, so its crossing is not held", rv.Type().Field(i).Name)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the sealed box's row crossed as\n%+v\nwant\n%+v", got, want)
	}
}

// discarding is a backend whose puts read their bytes and keep none, so a put
// past a bound costs no memory.
type discarding struct{ *memobj.Backend }

func (discarding) Put(_ context.Context, _ string, r io.Reader, _ objstore.PutMeta) error {
	_, err := io.Copy(io.Discard, r)
	return err
}

// A BOX PAST ITS BOUND IS NEVER SEALED: an archive that seals past
// executorkeep.BoxArchiveMaxBytes is refused as too large, so its box is
// deleted rather than moved, never stored whole for a next turn to fetch.
//
// Mutation: put the box under a larger limit, or none, and this goes red.
func TestABoxPastItsBoundIsNeverSealed(t *testing.T) {
	t.Parallel()
	at := func() time.Time { return time.Date(2031, 4, 7, 9, 0, 0, 0, time.UTC) }
	objects, err := objstore.NewStoreAt(discarding{memobj.NewAt(at)}, at)
	if err != nil {
		t.Fatal(err)
	}
	store := over(t, objects, "k1")
	past := io.NopCloser(io.LimitReader(zeros{}, executorkeep.BoxArchiveMaxBytes+1))
	if _, err := store.PutBox(t.Context(), "ana", statelog.NewOpID(time.Now(), ""), past); !errors.Is(err,
		objstore.ErrTooLarge) {
		t.Fatalf("a box sealing past its bound was put: %v, want objstore.ErrTooLarge", err)
	}
}
