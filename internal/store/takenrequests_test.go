package store_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// The node file is a guard's ledger, checked where it is built.
var _ signedask.Ledger = store.TakenRequests{}

var takenAt = time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)

// takenAsk is a write a signed channel takes, as a guard over the node file
// keeps it.
type takenAsk struct {
	ID       string    `json:"id"`
	Deadline time.Time `json:"deadline"`
}

func (a takenAsk) Binding() (string, time.Time) { return a.ID, a.Deadline }
func (a takenAsk) Writes() bool                 { return true }

type takenAnswer struct {
	Request string `json:"request"`
}

func (a takenAnswer) Answers() string { return a.Request }

var ringForTaken = recordseal.OneKey("k1", "the taken-requests cases' fleet key material")

// A TAKEN WRITE'S ID OUTLIVES A CLOSE AND A REOPEN OF THE NODE FILE, by its
// channel, until its window ends: after the restart a Keep of the id is not
// fresh, a Forget before its until keeps it and one at its until deletes it,
// and an id of another channel is that channel's alone.
//
// Mutations: Keep's ON CONFLICT answers fresh, Forget drops its channel
// filter, or Forget deletes by `<` rather than `<=`: red.
func TestATakenWritesIDOutlivesTheNodeFilesRestart(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "node.db")
	db := storetest.OpenNode(t, path, store.Options{})
	file := store.NewTakenRequests(db)
	until := takenAt.Add(time.Minute)
	held := func(channel string) bool {
		t.Helper()
		fresh, err := file.Keep(t.Context(), channel, "w-1", until)
		if err != nil {
			t.Fatal(err)
		}
		return !fresh
	}
	for _, channel := range []string{"estate", "seat.broker"} {
		if held(channel) {
			t.Fatalf("the first keep of w-1 on %s found it held already", channel)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db = storetest.OpenNode(t, path, store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	file = store.NewTakenRequests(db)
	if !held("estate") {
		t.Fatal("after a restart the node file did not hold the estate's w-1")
	}
	if err := file.Forget(t.Context(), "estate", until.Add(-time.Nanosecond)); err != nil || !held("estate") {
		t.Fatalf("a forget before w-1's until (%v) deleted it", err)
	}
	if err := file.Forget(t.Context(), "estate", until); err != nil {
		t.Fatal(err)
	}
	if held("estate") {
		t.Fatal("a forget at w-1's until left it held")
	}
	if !held("seat.broker") {
		t.Fatal("the estate's forget deleted the broker's w-1")
	}
}

// THE TABLE IS BOUNDED BY THE WINDOW, NOT BY HOW MANY WRITES EVER RAN: a
// guard over the node file that takes short writes and then drops the bucket
// their windows ended in leaves only the writes still inside their windows on
// the disk.
//
// Mutation: Guard.take skips the Forget for a dropped bucket: every short
// write's row stays, red.
func TestTheNodeFileHoldsOnlyTheWritesInsideTheirWindows(t *testing.T) {
	t.Parallel()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	c, err := signedask.New[takenAsk, takenAnswer]("test.taken", ringForTaken, 0)
	if err != nil {
		t.Fatal(err)
	}
	g, err := c.KeptGuard(t.Context(), store.NewTakenRequests(db), takenAt, signedasktest.Uncounted)
	if err != nil {
		t.Fatal(err)
	}
	admit := func(id string, deadline, now time.Time) {
		t.Helper()
		sealed, err := c.SealRequest(takenAsk{ID: id, Deadline: deadline})
		if err != nil {
			t.Fatal(err)
		}
		if got := c.Admit(t.Context(), sealed, g, now); got.Disposition != signedask.Admitted {
			t.Fatalf("%s = %+v", id, got)
		}
	}
	// THE GUARD DROPS A BUCKET ONCE IT ENDS (signedask's five-minute
	// buckets): the next admission ten minutes on, past the end of the bucket
	// every short write's window ended in, drops it.
	for i := range 3 {
		admit(fmt.Sprintf("w-%d", i), takenAt.Add(time.Second), takenAt)
	}
	later := takenAt.Add(10 * time.Minute)
	admit("w-after", later.Add(time.Minute), later)
	var rows int
	if err := db.Read(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(),
			`SELECT count(*) FROM signed_request_taken WHERE channel = 'test.taken'`).Scan(&rows)
	}); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Errorf("the node file holds %d rows after the bucket was dropped, want the one write still inside "+
			"its window", rows)
	}
}

// A NODE FILE THAT REFUSES THE WRITE REFUSES THE REQUEST: once the file is
// closed, a write is answered unrecorded and is not held, and a read is
// still admitted.
//
// Mutation: Guard.take admits a write whose Keep failed: red.
func TestAWriteTheNodeFileRefusesIsUnrecorded(t *testing.T) {
	t.Parallel()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	c, err := signedask.New[takenAsk, takenAnswer]("test.taken", ringForTaken, 0)
	if err != nil {
		t.Fatal(err)
	}
	g, err := c.KeptGuard(t.Context(), store.NewTakenRequests(db), takenAt, signedasktest.Uncounted)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	sealed, err := c.SealRequest(takenAsk{ID: "w-1", Deadline: takenAt.Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	got := c.Admit(t.Context(), sealed, g, takenAt)
	if got.Disposition != signedask.Unrecorded || !strings.Contains(got.Why, "could not keep") {
		t.Fatalf("a write the closed file refused = %+v, want it unrecorded", got)
	}
	if _, err := c.KeptGuard(t.Context(), store.NewTakenRequests(db), takenAt, signedasktest.Uncounted); err == nil ||
		!errors.Is(err, store.ErrNoEstate) {
		t.Errorf("a guard over a closed file started: %v", err)
	}
}

// A SCRATCH NODE FILE KEEPS NO ID, so a guard over it does not start: a file
// deleted at every boot would forget every write it took, and an IN channel
// is served only on a node with the data role, whose file is durable.
//
// Mutation: TakenRequests.usable ignores Scratch: the guard starts, red.
func TestAScratchNodeFileStartsNoGuard(t *testing.T) {
	t.Parallel()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{Scratch: true})
	t.Cleanup(func() { _ = db.Close() })
	c, err := signedask.New[takenAsk, takenAnswer]("test.taken", ringForTaken, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.KeptGuard(t.Context(), store.NewTakenRequests(db), takenAt, signedasktest.Uncounted); !errors.Is(err, store.ErrScratchLedger) {
		t.Fatalf("a guard over a scratch node file = %v, want %v", err, store.ErrScratchLedger)
	}
	if _, err := store.NewTakenRequests(db).Keep(t.Context(), "test.taken", "w-1", takenAt.Add(time.Minute)); !errors.Is(err, store.ErrScratchLedger) {
		t.Errorf("a keep in a scratch node file = %v, want %v", err, store.ErrScratchLedger)
	}
}

// kept is how one Keep was answered.
type kept struct {
	id    string
	fresh bool
	err   error
}

// keepAsync keeps id on channel from a goroutine of its own, as a request
// being admitted does; how it was answered arrives on the channel.
func keepAsync(file store.TakenRequests, channel, id string) <-chan kept {
	return keepAsyncIn(context.Background(), file, channel, id)
}

// keepAsyncIn is [keepAsync] for an asker whose wait ctx ends.
func keepAsyncIn(ctx context.Context, file store.TakenRequests, channel, id string) <-chan kept {
	got := make(chan kept, 1)
	go func() {
		fresh, err := file.Keep(ctx, channel, id, takenAt.Add(time.Hour))
		got <- kept{id: id, fresh: fresh, err: err}
	}()
	return got
}

// deadlineOf ends ten seconds before t's own deadline (go test's -timeout),
// or a minute from now without one, so a wait the code under test never ends
// fails its case by name rather than panicking the whole package.
func deadlineOf(t *testing.T) context.Context {
	t.Helper()
	at, ok := t.Deadline()
	if ok {
		at = at.Add(-10 * time.Second)
	} else {
		at = time.Now().Add(time.Minute)
	}
	ctx, cancel := context.WithDeadline(t.Context(), at)
	t.Cleanup(cancel)
	return ctx
}

// within is what ch delivers, failing t by name, as what, once its deadline
// ([deadlineOf]) passes first.
func within[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-deadlineOf(t).Done():
	}
	t.Fatalf("%s: no answer by the case's deadline", what)
	var zero T
	return zero
}

// gathered waits until n Keeps wait at once in a line (reached), or fails t.
func gathered(t *testing.T, reached <-chan struct{}, n int) {
	t.Helper()
	select {
	case <-reached:
	case <-deadlineOf(t).Done():
		t.Fatalf("%d Keeps never waited at once in the node file's line by the case's deadline", n)
	}
}

// heldAtTheFirstCommit opens a node file whose write commits hold while
// armed, wrapping each through more (a commit fault, where set), and has a lone
// Keep of w-0 on channel reach its held commit, so the Keeps a case starts next
// wait for it.
func heldAtTheFirstCommit(t *testing.T, path, channel string,
	more func(driver.Driver) driver.Driver) (*store.DB, *storetest.CommitHold, <-chan kept) {
	t.Helper()
	hold := storetest.HoldCommits(t)
	wrap := hold.Wrap
	if more != nil {
		wrap = func(d driver.Driver) driver.Driver { return hold.Wrap(more(d)) }
	}
	db := storetest.OpenNode(t, path, store.Options{WrapDriver: wrap})
	t.Cleanup(func() { _ = db.Close() })
	hold.Arm()
	first := keepAsync(store.NewTakenRequests(db), channel, "w-0")
	if err := hold.AwaitHeld(deadlineOf(t), 1); err != nil {
		t.Fatalf("a lone Keep did not commit at once: %v", err)
	}
	return db, hold, first
}

// rowsOf is how many rows db holds for channel's id.
func rowsOf(t *testing.T, db *store.DB, channel, id string) int {
	t.Helper()
	var n int
	if err := db.Read(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), `SELECT count(*) FROM signed_request_taken
			WHERE channel = ? AND id = ?`, channel, id).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

// KEEPS THAT ARRIVE WHILE A COMMIT IS IN FLIGHT SHARE THE NEXT ONE: a lone Keep
// commits at once, alone, and the eight that arrive while its commit is held
// are kept, every one, by one more commit, not eight.
//
// Mutation: a batch carries one id (maxTakenBatch 1), so every Keep commits
// its own transaction: nine commits, red.
func TestKeepsWaitingForACommitShareTheNextOne(t *testing.T) {
	t.Parallel()
	db, hold, first := heldAtTheFirstCommit(t, filepath.Join(t.TempDir(), "node.db"), "estate", nil)
	file := store.NewTakenRequests(db)
	const waiting = 8
	reached := store.TakenWaitingReaches(db, waiting)
	var answers []<-chan kept
	for i := range waiting {
		answers = append(answers, keepAsync(file, "estate", fmt.Sprintf("w-%d", i+1)))
	}
	gathered(t, reached, waiting)
	hold.Release()
	for _, answer := range append(answers, first) {
		if got := within(t, "a keep", answer); got.err != nil || !got.fresh {
			t.Errorf("keep %s = (fresh %t, %v), want it kept fresh", got.id, got.fresh, got.err)
		}
	}
	if n := hold.Committed(); n != 2 {
		t.Errorf("%d Keeps made %d commits, want 2: the lone first, and one for the %d that waited for it",
			waiting+1, n, waiting)
	}
	for i := range waiting + 1 {
		if n := rowsOf(t, db, "estate", fmt.Sprintf("w-%d", i)); n != 1 {
			t.Errorf("w-%d has %d rows, want 1", i, n)
		}
	}
}

// A BATCH IS BOUNDED BY COUNT AND BY BYTES: the Keeps waiting for a held
// commit are carried MaxTakenBatch at a time, and ids that together pass
// MaxTakenBatchBytes are carried apart, each batch taking its first id
// whatever its size; every one is kept.
//
// Mutation: a batch takes the whole line (commitHead skips its bound): one
// commit carries them all, red.
func TestABatchIsBoundedByCountAndBytes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		ids     []string
		commits int
	}{
		{name: "count", ids: sizedIDs(store.MaxTakenBatch+1, 4), commits: 2},
		{name: "bytes", ids: sizedIDs(3, store.MaxTakenBatchBytes*2/3), commits: 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			db, hold, first := heldAtTheFirstCommit(t, filepath.Join(t.TempDir(), "node.db"), "estate", nil)
			file := store.NewTakenRequests(db)
			reached := store.TakenWaitingReaches(db, len(c.ids))
			var answers []<-chan kept
			for _, id := range c.ids {
				answers = append(answers, keepAsync(file, "estate", id))
			}
			gathered(t, reached, len(c.ids))
			hold.Release()
			for _, answer := range append(answers, first) {
				if got := within(t, "a keep", answer); got.err != nil || !got.fresh {
					t.Errorf("keep of %d bytes = (fresh %t, %v), want it kept fresh", len(got.id), got.fresh, got.err)
				}
			}
			if n := hold.Committed(); n != 1+c.commits {
				t.Errorf("%d Keeps waiting made %d commits after the first, want %d", len(c.ids), n-1, c.commits)
			}
		})
	}
}

// sizedIDs is n distinct ids of size bytes each.
func sizedIDs(n, size int) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("%0*d", size, i)
	}
	return ids
}

// A KEEP WHOSE ASKER HAS GONE BEFORE IT JOINS WRITES NOTHING, with no commit
// in flight to wait behind, so it would lead: it is refused with its asker's
// end, and the file holds no row of it.
//
// Mutation: Keep without its up-front ctx check commits the id, red.
func TestAKeepWhoseAskerHasGoneBeforeItJoinsWritesNothing(t *testing.T) {
	t.Parallel()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "node.db"), store.Options{})
	ctx, leave := context.WithCancel(t.Context())
	leave()
	fresh, err := store.NewTakenRequests(db).Keep(ctx, "estate", "gone", takenAt.Add(time.Hour))
	if fresh || !errors.Is(err, context.Canceled) {
		t.Errorf("a keep whose asker had gone = (fresh %t, %v), want its asker's end", fresh, err)
	}
	if n := rowsOf(t, db, "estate", "gone"); n != 0 {
		t.Errorf("the keep whose asker had gone has %d rows", n)
	}
}

// A WRITE WHOSE ASKER LEFT WHILE IT WAITED IN LINE WRITES NOTHING: queued
// behind a held commit, its asker gives up, and it is answered unrecorded at
// once, while that commit is still held; no commit carries its id, the guard
// holds it no longer, and the next Keep, the line empty, leads.
//
// Mutation: a queued Keep ignores its ctx (Keep's select without the
// ctx.Done arm): it is answered only once the held commit returns, red.
func TestAWriteWhoseAskerLeftTheLineWritesNothing(t *testing.T) {
	t.Parallel()
	db, hold, first := heldAtTheFirstCommit(t, filepath.Join(t.TempDir(), "node.db"), "test.taken", nil)
	c, err := signedask.New[takenAsk, takenAnswer]("test.taken", ringForTaken, 0)
	if err != nil {
		t.Fatal(err)
	}
	hold.Release()
	if got := within(t, "the lone first keep", first); got.err != nil {
		t.Fatal(got.err)
	}
	file := store.NewTakenRequests(db)
	g, err := c.KeptGuard(t.Context(), file, takenAt, signedasktest.Uncounted)
	if err != nil {
		t.Fatal(err)
	}
	hold.Arm()
	lone := keepAsync(file, "test.taken", "lone")
	if err := hold.AwaitHeld(deadlineOf(t), 1); err != nil {
		t.Fatal(err)
	}
	admit := func(ctx context.Context, id string) <-chan signedask.Disposition {
		sealed, err := c.SealRequest(takenAsk{ID: id, Deadline: takenAt.Add(time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		got := make(chan signedask.Disposition, 1)
		go func() { got <- c.Admit(ctx, sealed, g, takenAt).Disposition }()
		return got
	}
	reached := store.TakenWaitingReaches(db, 1)
	ctx, leave := context.WithCancel(t.Context())
	gone := admit(ctx, "gone")
	gathered(t, reached, 1)
	leave()
	if got := within(t, "the write whose asker left", gone); got != signedask.Unrecorded {
		t.Errorf("a write whose asker left the line = %s, want unrecorded", got)
	}
	if n := hold.Committed(); n != 0 {
		t.Fatalf("%d commits returned before the write whose asker left was answered, want none", n)
	}
	hold.Release()
	if got := within(t, "the held keep", lone); got.err != nil || !got.fresh {
		t.Fatalf("the held keep = (fresh %t, %v)", got.fresh, got.err)
	}
	if n := hold.Committed(); n != 1 {
		t.Errorf("%d commits, want the held one alone: the write whose asker left was committed", n)
	}
	if n := rowsOf(t, db, "test.taken", "gone"); n != 0 {
		t.Errorf("the write whose asker left has %d rows", n)
	}
	if got := within(t, "gone asked again", admit(t.Context(), "gone")); got != signedask.Admitted {
		t.Errorf("gone asked again = %s, want admitted: the guard still held it, or the line no lead", got)
	}
}

// A KEEP HANDED THE LEAD AFTER ITS ASKER LEFT PASSES IT ON: it is held, once
// in line, until its asker has gone and the commit ahead of it has handed it
// the lead, so it wakes to both at once. It leaves, writing nothing; a Keep
// behind it is then committed, and with none, the next Keep leads.
//
// Mutation: a Keep leaving with the lead keeps it (takenCommits.leave neither
// passes it on nor marks no commit in flight): the Keep behind it, or the
// next, waits forever, red.
func TestAKeepHandedTheLeadAfterItsAskerLeftPassesItOn(t *testing.T) {
	t.Parallel()
	for _, behind := range []bool{true, false} {
		t.Run(fmt.Sprintf("a keep behind it %t", behind), func(t *testing.T) {
			t.Parallel()
			db, hold, first := heldAtTheFirstCommit(t, filepath.Join(t.TempDir(), "node.db"), "estate", nil)
			file := store.NewTakenRequests(db)
			joined, letGo := store.HoldTakenKeep(db, "gone")
			defer letGo()
			ctx, leave := context.WithCancel(t.Context())
			gone := keepAsyncIn(ctx, file, "estate", "gone")
			within(t, "gone joining the line", joined)
			var after <-chan kept
			if behind {
				reached := store.TakenWaitingReaches(db, 2)
				after = keepAsync(file, "estate", "behind")
				gathered(t, reached, 2)
			}
			leave()
			hold.Release()
			if got := within(t, "the lone first keep", first); got.err != nil {
				t.Fatal(got.err)
			}
			letGo()
			if got := within(t, "the keep whose asker left", gone); !errors.Is(got.err, context.Canceled) {
				t.Errorf("the keep whose asker left = (fresh %t, %v), want its asker's end", got.fresh, got.err)
			}
			if after != nil {
				if got := within(t, "the keep behind it", after); got.err != nil || !got.fresh {
					t.Errorf("the keep behind it = (fresh %t, %v), want it kept", got.fresh, got.err)
				}
			}
			if got := within(t, "the next keep", keepAsync(file, "estate", "next")); got.err != nil || !got.fresh {
				t.Errorf("the next keep = (fresh %t, %v), want it kept", got.fresh, got.err)
			}
			if n := rowsOf(t, db, "estate", "gone"); n != 0 {
				t.Errorf("the keep whose asker left has %d rows", n)
			}
		})
	}
}

// A SECOND KEEP OF AN ID IN ONE BATCH IS A REPLAY: two Keeps of one id waiting
// for the same commit are answered one fresh and one not, and the file holds
// the id once.
//
// Mutation: a batch answers fresh for every row it inserted without error
// (the commit ignores RowsAffected): both are fresh, red.
func TestASecondKeepOfAnIDInOneBatchIsAReplay(t *testing.T) {
	t.Parallel()
	db, hold, first := heldAtTheFirstCommit(t, filepath.Join(t.TempDir(), "node.db"), "estate", nil)
	file := store.NewTakenRequests(db)
	reached := store.TakenWaitingReaches(db, 2)
	a, b := keepAsync(file, "estate", "dup"), keepAsync(file, "estate", "dup")
	gathered(t, reached, 2)
	hold.Release()
	if got := within(t, "the lone first keep", first); got.err != nil {
		t.Fatal(got.err)
	}
	fresh := 0
	for _, answer := range []<-chan kept{a, b} {
		got := within(t, "a keep of dup", answer)
		if got.err != nil {
			t.Fatalf("keep dup: %v", got.err)
		}
		if got.fresh {
			fresh++
		}
	}
	if fresh != 1 {
		t.Errorf("two Keeps of one id in one batch: %d fresh, want exactly one", fresh)
	}
	if n := hold.Committed(); n != 2 {
		t.Errorf("%d commits, want 2: the two Keeps of dup shared one", n)
	}
	if n := rowsOf(t, db, "estate", "dup"); n != 1 {
		t.Errorf("dup has %d rows, want 1", n)
	}
}

// A COMMIT THAT FAILS ADMITS NONE OF ITS BATCH: eight writes wait for a lone
// first's commit, and the commit carrying them fails. Each is answered
// unrecorded, none is in the file, and none is held in memory either, so each
// is admitted when it is asked again once the file heals.
//
// Mutations: a failed batch answers its Keeps as the commit's rows said
// (commitHead leaves fresh and err as the transaction set them): the eight
// are admitted, red. Guard.take keeps a refused id held: the second ask is
// refused, red.
func TestACommitThatFailsAdmitsNoneOfItsBatch(t *testing.T) {
	t.Parallel()
	disk := errors.New("injected: the disk refused the commit")
	fault := storetest.FailCommitAfter(1, disk)
	db, hold, first := heldAtTheFirstCommit(t, filepath.Join(t.TempDir(), "node.db"), "test.taken", fault.Wrap)
	c, err := signedask.New[takenAsk, takenAnswer]("test.taken", ringForTaken, 0)
	if err != nil {
		t.Fatal(err)
	}
	hold.Release()
	if got := within(t, "the lone first keep", first); got.err != nil {
		t.Fatal(got.err)
	}
	g, err := c.KeptGuard(t.Context(), store.NewTakenRequests(db), takenAt, signedasktest.Uncounted)
	if err != nil {
		t.Fatal(err)
	}
	// THE GUARD'S START COMMITTED ITS SWEEP: the fault lets the lone write's
	// commit through and fails the batch's.
	hold.Arm()
	fault.Arm()
	admit := func(id string) <-chan signedask.Disposition {
		sealed, err := c.SealRequest(takenAsk{ID: id, Deadline: takenAt.Add(time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		got := make(chan signedask.Disposition, 1)
		go func() { got <- c.Admit(context.Background(), sealed, g, takenAt).Disposition }()
		return got
	}
	lone := admit("lone")
	if err := hold.AwaitHeld(deadlineOf(t), 1); err != nil {
		t.Fatal(err)
	}
	const batch = 8
	reached := store.TakenWaitingReaches(db, batch)
	var answers []<-chan signedask.Disposition
	for i := range batch {
		answers = append(answers, admit(fmt.Sprintf("b-%d", i)))
	}
	gathered(t, reached, batch)
	hold.Release()
	if got := within(t, "the lone write", lone); got != signedask.Admitted {
		t.Fatalf("the lone write = %s, want it admitted", got)
	}
	for i, answer := range answers {
		if got := within(t, "a write of the failed batch", answer); got != signedask.Unrecorded {
			t.Errorf("b-%d, in the batch whose commit failed = %s, want unrecorded", i, got)
		}
	}
	if !fault.Fired() {
		t.Fatal("the commit fault never fired")
	}
	fault.Disarm()
	for i := range batch {
		id := fmt.Sprintf("b-%d", i)
		if n := rowsOf(t, db, "test.taken", id); n != 0 {
			t.Errorf("%s, unrecorded, has %d rows", id, n)
		}
		if got := within(t, id+" asked again", admit(id)); got != signedask.Admitted {
			t.Errorf("%s asked again once the file healed = %s, want admitted: its hold was kept", id, got)
		}
	}
}

// NO WRITE IS ADMITTED WHOSE ID IS NOT ON THE DISK, whether the process dies as
// the batch's commit fails or just after it lands: eight writes wait for a
// lone first's commit, the batch's commit fails, or lands and its answer is
// lost; the file is closed and reopened, as a restart would, and every write
// admitted is in it.
//
// Mutation: a failed batch is answered as its transaction's rows said
// (commitHead keeps fresh and drops the error): at the commit, the batch is
// admitted and the reopened file holds none of it, red.
func TestNoWriteIsAdmittedWhoseIDIsNotOnTheDisk(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		fault *storetest.CommitFault
	}{
		{name: "at the commit", fault: storetest.FailCommitAfter(1, errors.New("injected: the commit failed"))},
		{name: "just after the commit", fault: storetest.LoseCommitAck(1)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "node.db")
			db, hold, first := heldAtTheFirstCommit(t, path, "test.taken", c.fault.Wrap)
			ch, err := signedask.New[takenAsk, takenAnswer]("test.taken", ringForTaken, 0)
			if err != nil {
				t.Fatal(err)
			}
			hold.Release()
			if got := within(t, "the lone first keep", first); got.err != nil {
				t.Fatal(got.err)
			}
			g, err := ch.KeptGuard(t.Context(), store.NewTakenRequests(db), takenAt, signedasktest.Uncounted)
			if err != nil {
				t.Fatal(err)
			}
			hold.Arm()
			c.fault.Arm()
			var mu sync.Mutex
			var admitted []string
			var wg sync.WaitGroup
			admit := func(id string) {
				sealed, err := ch.SealRequest(takenAsk{ID: id, Deadline: takenAt.Add(time.Minute)})
				if err != nil {
					t.Error(err)
					return
				}
				wg.Go(func() {
					if ch.Admit(context.Background(), sealed, g, takenAt).Disposition == signedask.Admitted {
						mu.Lock()
						admitted = append(admitted, id)
						mu.Unlock()
					}
				})
			}
			admit("lone")
			if err := hold.AwaitHeld(deadlineOf(t), 1); err != nil {
				t.Fatal(err)
			}
			const batch = 8
			reached := store.TakenWaitingReaches(db, batch)
			for i := range batch {
				admit(fmt.Sprintf("b-%d", i))
			}
			gathered(t, reached, batch)
			hold.Release()
			wg.Wait()
			if !c.fault.Fired() {
				t.Fatal("the commit fault never fired")
			}
			if !slices.Contains(admitted, "lone") {
				t.Fatalf("the lone write was not admitted: %v", admitted)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			reopened := storetest.OpenNode(t, path, store.Options{})
			t.Cleanup(func() { _ = reopened.Close() })
			for _, id := range admitted {
				if n := rowsOf(t, reopened, "test.taken", id); n != 1 {
					t.Errorf("%s was admitted and the reopened file holds %d rows of it", id, n)
				}
			}
		})
	}
}

// BenchmarkKeepingATakenRequest is one Keep, a committed and fsynced INSERT
// into the node file, as a write's admission pays it: writers=1 serially, and
// writers=16 at once (sixteen requests admitted together, which share
// commits). Each arm reports the p50 and p99 of one Keep, for the cost
// beside an estate write's (internal/statelog's BenchmarkArbitratedWrite,
// members=1, sync=always, is that write's floor).
func BenchmarkKeepingATakenRequest(b *testing.B) {
	for _, writers := range []int{1, 16} {
		b.Run(fmt.Sprintf("writers=%d", writers), func(b *testing.B) {
			db := storetest.OpenNode(b, filepath.Join(b.TempDir(), "node.db"), store.Options{})
			b.Cleanup(func() { _ = db.Close() })
			file := store.NewTakenRequests(db)
			until := time.Now().Add(time.Hour)
			var (
				next atomic.Int64
				wg   sync.WaitGroup
				mu   sync.Mutex
				took []time.Duration
			)
			errs := make([]error, writers)
			b.ResetTimer()
			for w := range writers {
				wg.Go(func() {
					var mine []time.Duration
					for n := next.Add(1); n <= int64(b.N); n = next.Add(1) {
						at := time.Now()
						if _, err := file.Keep(context.Background(), "bench", fmt.Sprintf("w-%d", n), until); err != nil {
							errs[w] = err
							return
						}
						mine = append(mine, time.Since(at)) //fixedwait:measure one Keep's latency, reported and deciding nothing
					}
					mu.Lock()
					took = append(took, mine...)
					mu.Unlock()
				})
			}
			wg.Wait()
			b.StopTimer()
			if err := errors.Join(errs...); err != nil {
				b.Fatal(err)
			}
			slices.Sort(took)
			at := func(q float64) float64 {
				if len(took) == 0 {
					return 0
				}
				rank := max(int(q*float64(len(took))+0.999999), 1)
				return float64(took[rank-1]) / float64(time.Millisecond)
			}
			b.ReportMetric(at(0.50), "p50-ms")
			b.ReportMetric(at(0.99), "p99-ms")
		})
	}
}
