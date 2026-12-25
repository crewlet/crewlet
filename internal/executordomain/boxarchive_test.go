package executordomain_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/recordseal"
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

// failingObjects is a store of objects whose reads fail with err once gives bytes of an
// object came, at the call itself where atCall says so.
type failingObjects struct {
	objstore.Backend
	gives  int64
	atCall bool
	err    error
}

func (f failingObjects) Get(ctx context.Context, name string, off, n int64) (io.ReadCloser, error) {
	if f.atCall {
		return nil, f.err
	}
	body, err := f.Backend.Get(ctx, name, off, n)
	if err != nil {
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{io.MultiReader(io.LimitReader(body, f.gives), iotest.ErrReader(f.err)), body}, nil
}

// A STORE THAT GAVE NOT ONE BYTE OF A SEALED BOX DID NOT ANSWER, whether its call or its
// first read failed; one whose object began and broke off did, though less came than the seal
// opens, and may never give it whole. Neither says the object is not the row's.
//
// Mutations, each red: judge by what the seal opened; call every failure unanswered, or
// only a failed call.
func TestAStoreThatGaveNothingOfASealedBoxDidNotAnswer(t *testing.T) {
	t.Parallel()
	away := errors.New("connection refused")
	for name, tc := range map[string]struct {
		fails      failingObjects
		unanswered bool
	}{
		"the call fails":            {fails: failingObjects{atCall: true, err: away}, unanswered: true},
		"it fails before a byte":    {fails: failingObjects{err: away}, unanswered: true},
		"it breaks off at a byte":   {fails: failingObjects{gives: 1, err: away}},
		"it breaks off past a part": {fails: failingObjects{gives: secrets.StreamChunkBytes + 99, err: away}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, objects := sessionStore(t, "k1")
			turn := statelog.NewOpID(time.Now(), "")
			object, err := store.PutBox(t.Context(), "ana", turn,
				io.NopCloser(bytes.NewReader(archive(t, 2*secrets.StreamChunkBytes+5))))
			if err != nil {
				t.Fatalf("PutBox: %v", err)
			}
			tc.fails.Backend = objects
			failing, err := objstore.NewStore(tc.fails)
			if err != nil {
				t.Fatal(err)
			}
			r, err := over(t, failing, "k1").OpenBox(t.Context(), executorkeep.BoxArchiveRow{Handle: "ana", Turn: turn, Object: object})
			if err == nil {
				_, err = io.Copy(io.Discard, r)
				_ = r.Close()
			}
			if !errors.Is(err, away) || errors.Is(err, executordomain.ErrUnreadable) ||
				errors.Is(err, executordomain.ErrUnanswered) != tc.unanswered {
				t.Errorf("the read = %v, want the store's failure, unanswered: %v", err, tc.unanswered)
			}
		})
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

// A TAKE CUT SHORT IS FINISHED BY ITS RELAUNCH, or taken over by the
// conversation's next turn: the taker's node dies between its take and its
// restore, and its relaunch (the same turn) takes again. Where the log hears
// nothing more of that turn, its end neither, the next one takes the box from it;
// and what the first one still says once it lands (a take, a return, a release)
// changes nothing of what the next did with it.
//
// Mutations, each red: refuse a take whose row already names its taker; refuse a
// take over an earlier turn the log never heard the end of; let that one take the
// box back from the later turn; count its late return; let its late release take the
// row off, or put a record on the log that changes nothing.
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
		row, err := n.reader().BoxArchive(ctx, "ana", base, statelog.Freshness{Level: statelog.ReadStale})
		if err != nil {
			return err
		}
		_, err = n.writer.TakeBoxArchive(ctx, engineCall(), executordomain.BoxTakerOf(row, by))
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
	read := func() executorkeep.BoxArchiveRow {
		t.Helper()
		row, err := n.reader().BoxArchive(ctx, "ana", base, statelog.Freshness{Level: statelog.ReadStale})
		if err != nil {
			t.Fatalf("read the box: %v", err)
		}
		return row
	}
	held := read()
	if err := take(next); err != nil {
		t.Fatalf("the next continuation's take over a taker the log never heard the end of: %v", err)
	}
	holds := func(after, by string, tries int) {
		t.Helper()
		if row := read(); row.TakenBy != by || row.Tries != tries || row.Object.Key != box.Object.Key {
			t.Errorf("after %s the box is %q's at %d tries, want %q's at %d", after, row.TakenBy, row.Tries, by, tries)
		}
	}
	holds("the next turn's take", next, 3)
	late := executordomain.BoxTakerOf(held, taker)
	late.Tries = 1
	returned := func(what string) {
		t.Helper()
		if _, err := n.writer.ReturnBoxArchive(ctx, engineCall(), late); err != nil {
			t.Errorf("%s: %v, want no error", what, err)
		}
	}
	returned("the first taker's return, late")
	holds("the first taker's late return", next, 3)
	if _, err := n.writer.TakeBoxArchive(ctx, engineCall(), late); !errors.Is(err, executordomain.ErrBoxArchiveTaken) {
		t.Errorf("the first taker's take, late: %v, want ErrBoxArchiveTaken", err)
	}
	holds("the first taker's late take", next, 3)
	release := func(holder string) error {
		_, err := n.writer.ReleaseBoxArchive(ctx, engineCall(), "ana", "chat:a", base, holder, box.Object.Key,
			executorkeep.BoxReleaseRestored)
		return err
	}
	at := n.headOf("ana", "chat:a").Position
	if err := release(taker); err != nil {
		t.Errorf("the first taker's release, late: %v, want no error", err)
	}
	if now := n.headOf("ana", "chat:a").Position; now != at {
		t.Errorf("the first taker's late release put a record on the log: it stands at %v, want %v", now, at)
	}
	holds("the first taker's late release", next, 3)
	back := executordomain.BoxTakerOf(read(), next)
	back.Tries = 2
	if _, err := n.writer.ReturnBoxArchive(ctx, engineCall(), back); err != nil {
		t.Fatalf("the next turn's return: %v", err)
	}
	returned("the first taker's return, after the next one's")
	holds("both returns", "", 2)
	if err := release(""); err != nil {
		t.Fatalf("release the box nobody holds: %v", err)
	}
	if _, err := n.reader().BoxArchive(ctx, "ana", base,
		statelog.Freshness{Level: statelog.ReadStale}); !errors.Is(err, executordomain.ErrNotFound) {
		t.Errorf("the released box reads %v, want ErrNotFound", err)
	}
}

// A BOX PASSES ONLY FROM THE HOLDER ITS TAKER READ. A box's turn served two conversations,
// and the next turn of each continues it. Both read it as nobody's: the first to take it has
// it, and the second is refused, told who was first, until it reads the box again and takes
// it from that one. A turn the log holds no begin of takes nothing, and the refusal says that
// rather than name a holder.
//
// Mutations, each red: take a box from a holder the take does not name, or put that take on
// the log for its rows to refuse; let a turn without a begin take one.
func TestABoxPassesOnlyFromTheHolderItsTakerRead(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	ctx := t.Context()
	base, here, there := n.launched("chat:a", "", "chat:b"), newTurnID(), newTurnID()
	if _, err := n.writer.NameBoxArchive(ctx, engineCall(), newBoxOf("ana", "chat:a", base, 1<<20)); err != nil {
		t.Fatalf("name the base's box: %v", err)
	}
	read := func() executorkeep.BoxArchiveRow {
		t.Helper()
		row, err := n.reader().BoxArchive(ctx, "ana", base, statelog.Freshness{Level: statelog.ReadStale})
		if err != nil {
			t.Fatalf("read the box: %v", err)
		}
		return row
	}
	take := func(row executorkeep.BoxArchiveRow, by string) error {
		_, err := n.writer.TakeBoxArchive(ctx, engineCall(), executordomain.BoxTakerOf(row, by))
		return err
	}
	if err := take(read(), there); !errors.Is(err, executordomain.ErrBoxArchiveTaken) || !strings.Contains(err.Error(),
		"does not hold ana's turn "+there) {
		t.Errorf("a take by a turn with no begin: %v, want it refused for that", err)
	}
	for turn, conversation := range map[string]string{here: "chat:a", there: "chat:b"} {
		if _, err := n.writer.Begin(ctx, engineCall(), beginFrom(n.headOf("ana", conversation), "ana", turn,
			conversation)); err != nil {
			t.Fatalf("begin the next turn of %s: %v", conversation, err)
		}
	}
	nobodys := read()
	if err := take(nobodys, here); err != nil {
		t.Fatalf("the first take: %v", err)
	}
	at := n.headOf("ana", "chat:a").Position
	if err := take(nobodys, there); !errors.Is(err, executordomain.ErrBoxArchiveTaken) ||
		!strings.Contains(err.Error(), here+" took the box") {
		t.Errorf("a take that read the box as nobody's, once it is taken: %v, want it refused, naming who has it", err)
	}
	if now := n.headOf("ana", "chat:a").Position; now != at {
		t.Errorf("the refused take put a record on the log: it stands at %v, want %v", now, at)
	}
	if err := take(read(), there); err != nil {
		t.Errorf("a take from the holder it read: %v", err)
	}
	if row := read(); row.TakenBy != there {
		t.Errorf("the box is %q's, want the one's that took it over", row.TakenBy)
	}
}

// ONE TAKE IS COUNTED ONCE, however often it is asked: a retry that lost its answer finds
// the row its own by an act since the version it read, and writes nothing, while a relaunch,
// which reads the row anew, is counted. A return leaves the count it names for the next
// turn's take, on whichever node that runs, and one repeated writes nothing; a return to
// nobody's row is no error, nor is one of a box that is gone.
//
// Mutations, each red: count a retried take again; decide a take without the version it
// read; return the box to no count; refuse a return whose box is gone.
func TestOneTakeOfASealedBoxIsCountedOnce(t *testing.T) {
	t.Parallel()
	log := openExecutorLog(t)
	n, other := newWriteNode(t, log, "node-a"), newWriteNode(t, log, "node-b")
	ctx := t.Context()
	base, taker, next := newTurnID(), newTurnID(), newTurnID()
	n.recorded(newCaptureOf("ana", "chat:a", base, 1, 1<<20, 64<<20))
	n.completed("ana", base, "chat:a")
	if _, err := n.writer.NameBoxArchive(ctx, engineCall(), newBoxOf("ana", "chat:a", base, 1<<20)); err != nil {
		t.Fatalf("name the base's box: %v", err)
	}
	for _, turn := range []string{taker, next} {
		if _, err := n.writer.Begin(ctx, engineCall(), beginFrom(n.headOf("ana", "chat:a"), "ana", turn,
			"chat:a")); err != nil {
			t.Fatalf("begin %s: %v", turn, err)
		}
	}
	read := func(on *writeNode) executorkeep.BoxArchiveRow {
		t.Helper()
		on.drain()
		row, err := on.reader().BoxArchive(t.Context(), "ana", base, statelog.Freshness{Level: statelog.ReadStale})
		if err != nil {
			t.Fatalf("read the box: %v", err)
		}
		return row
	}
	take := func(on *writeNode, row executorkeep.BoxArchiveRow, by string) {
		t.Helper()
		if _, err := on.writer.TakeBoxArchive(ctx, engineCall(), executordomain.BoxTakerOf(row, by)); err != nil {
			t.Fatalf("take the box: %v", err)
		}
	}
	holds := func(on *writeNode, what, by string, tries int) executorkeep.BoxArchiveRow {
		t.Helper()
		row := read(on)
		if row.TakenBy != by || row.Tries != tries {
			t.Errorf("%s: the box is %q's at %d tries, want %q's at %d", what, row.TakenBy, row.Tries, by, tries)
		}
		return row
	}

	named := read(n)
	take(n, named, taker)
	take(n, named, taker)
	taken := holds(n, "a take asked twice", taker, 1)
	take(n, taken, taker)
	holds(n, "its relaunch's take", taker, 2)

	back := executordomain.BoxTakerOf(taken, taker)
	back.Tries = 1
	for range 2 {
		if _, err := n.writer.ReturnBoxArchive(ctx, engineCall(), back); err != nil {
			t.Fatalf("give the box back: %v", err)
		}
	}
	returned := holds(other, "given back", "", 1)
	take(other, returned, next)
	holds(other, "the next turn's take on a second node", next, 2)

	if _, err := n.writer.ReleaseBoxArchive(ctx, engineCall(), "ana", "chat:a", base, next, named.Object.Key,
		executorkeep.BoxReleaseRestored); err != nil {
		t.Fatalf("release the box: %v", err)
	}
	if _, err := n.writer.ReturnBoxArchive(ctx, engineCall(), back); err != nil {
		t.Errorf("a return of a box that is gone: %v, want no error", err)
	}
}

// A SEALED BOX'S ROW NAMES ITS LAST LAUNCH'S MEMORY RECORD as its name gave
// it, which a restore brings the box's memory back to that launch's setup by;
// a digest that is no SHA-256 in lowercase hex is refused, and a name carrying
// one needs what every reader is waited on to read, so a build that does not
// read it retains the name rather than apply it without.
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
	env, err := executordomain.DecodeEnvelope(raw)
	if err != nil || !slices.Contains(env.Needs, "BoxArchive.MemoryLaunch") {
		t.Errorf("a name carrying its memory record needs %q (%v), want that field among them", env.Needs, err)
	}
	waited := executordomain.BoxArchiveNeeds()
	for _, need := range env.Needs {
		if !slices.Contains(waited, need) {
			t.Errorf("a name carrying its memory record needs %q, which its wait %q does not ask", need, waited)
		}
	}
}

// AN ACT ON A HELD BOX NEVER REACHES A BUILD THAT WOULD MISREAD IT: a take, a return that
// leaves nothing counted and a release of a box some turn holds each state BoxArchive.Held
// on the log, so an older build retains the record. The return is why: no other row of the
// field table is for that act.
//
// Mutation: leave Held off a return that counts nothing, or off a release that names a
// holder.
func TestEveryActOnAHeldBoxSaysSoOnTheLog(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	ctx := t.Context()
	base, taker := newTurnID(), newTurnID()
	n.recorded(newCaptureOf("ana", "chat:a", base, 1, 1<<20, 64<<20))
	n.completed("ana", base, "chat:a")
	box := newBoxOf("ana", "chat:a", base, 1<<20)
	if _, err := n.writer.NameBoxArchive(ctx, engineCall(), box); err != nil {
		t.Fatalf("name the base's box: %v", err)
	}
	if _, err := n.writer.Begin(ctx, engineCall(), beginFrom(n.headOf("ana", "chat:a"), "ana", taker,
		"chat:a")); err != nil {
		t.Fatalf("begin the next turn: %v", err)
	}
	by := func() executordomain.BoxTaker {
		row, err := n.reader().BoxArchive(ctx, "ana", base, statelog.Freshness{Level: statelog.ReadStale})
		if err != nil {
			t.Fatalf("read the box: %v", err)
		}
		return executordomain.BoxTakerOf(row, taker)
	}
	take := func() (statelog.Result, error) { return n.writer.TakeBoxArchive(ctx, engineCall(), by()) }
	for _, act := range []struct {
		name string
		do   func() (statelog.Result, error)
	}{
		{"the take", take},
		{"the return", func() (statelog.Result, error) { return n.writer.ReturnBoxArchive(ctx, engineCall(), by()) }},
		{"the next take", take},
		{"the release", func() (statelog.Result, error) {
			return n.writer.ReleaseBoxArchive(ctx, engineCall(), "ana", "chat:a", base, taker, box.Object.Key,
				executorkeep.BoxReleaseRestored)
		}},
	} {
		before := n.consumed
		if _, err := act.do(); err != nil || n.consumed != before+1 {
			t.Fatalf("%s: %v, and %d records on the log, want one", act.name, err, n.consumed-before)
		}
		_, payload, _, _, err := n.log.At(ctx, n.consumed)
		if err != nil {
			t.Fatalf("read %s off the log: %v", act.name, err)
		}
		body, verdict := n.verifier.Open(payload)
		if verdict != recordseal.Verified {
			t.Fatalf("%s did not verify: %s", act.name, verdict)
		}
		env, err := executordomain.DecodeEnvelope(body)
		if err != nil || !slices.Contains(env.Needs, "BoxArchive.Held") {
			t.Errorf("%s needs %q (%v), want BoxArchive.Held among them", act.name, env.Needs, err)
		}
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
		Cell: "container", Setup: "setup-1", BoxSince: writerClock.Add(-time.Hour + 123456*time.Microsecond),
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
	untaken := want
	untaken.TakenBy = ""
	if _, err := n.writer.TakeBoxArchive(ctx, engineCall(), executordomain.BoxTakerOf(untaken, taker)); err != nil {
		t.Fatalf("the taker's take: %v", err)
	}
	got, err := n.reader().BoxArchive(ctx, "ana", base, statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		t.Fatal(err)
	}
	if got.MadeAt.IsZero() {
		t.Error("the row names no instant the log named it at")
	}
	want.MadeAt, want.Tries, want.Version = got.MadeAt, 1, got.Version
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
