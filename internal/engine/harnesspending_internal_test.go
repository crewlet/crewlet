package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
)

var errNoNodeServes = errors.New("no data node serves the executor log")

// pendingRig is one node's queue of harness memory over an in-memory
// coordination store, with the executor log, the object store and the clock in
// the test's hands.
type pendingRig struct {
	*harnessPending
	t     *testing.T
	fleet *coordmem.Fleet
	log   *harnessLog
	seals *harnessSeals
	now   time.Time
}

func newPendingRig(t *testing.T) *pendingRig {
	t.Helper()
	fleet := coordmem.NewFleet()
	r := &pendingRig{t: t, fleet: fleet, log: &harnessLog{}, seals: &harnessSeals{},
		now: time.Now().UTC().Truncate(time.Millisecond)}
	writes := writesOver(r.log, r.seals, true)
	writes.now = func() time.Time { return r.now }
	writes.rebases = func() rebaseStore { return fleet }
	r.harnessPending = &harnessPending{store: fleet, runs: sandbox.NewCoordStore(fleet, unmeasuredFleet),
		cipher: func() secrets.Cipher { return valueRing(t, "k1") }, writes: writes, seats: func() int { return 1 },
		room: func(context.Context, int64) error { return nil }, filing: &sync.Mutex{}}
	return r
}

// run is a run of seat swe's whose take is still to be made, and that take: one
// text file of its own.
func (r *pendingRig) run(turn string) sandbox.MemoryCapture {
	r.t.Helper()
	if _, err := r.runs.(*sandbox.CoordStore).BeginLaunch(r.t.Context(),
		sandbox.PendingRun{TurnID: turn, AgentHandle: "swe"}, sandbox.Fence{}); err != nil {
		r.t.Fatal(err)
	}
	if err := r.runs.(*sandbox.CoordStore).AttachSandbox(r.t.Context(), turn, sandbox.BoxRef{
		SandboxID: "box-" + turn, CommandID: "cmd-" + turn, MemoryLaunch: "digest-" + turn}, sandbox.Fence{}); err != nil {
		r.t.Fatal(err)
	}
	c := capturedOf(1, 10)
	c.Provenance.Turn, c.Launch, c.MintedAt = turn, r.row(turn).LaunchID, r.now
	c.Changes[0].Path = turn + ".md"
	return c
}

func (r *pendingRig) row(turn string) sandbox.PendingRun {
	r.t.Helper()
	run, found, err := r.runs.Get(r.t.Context(), turn)
	if err != nil || !found {
		r.t.Fatalf("the row of %s: found %v, %v", turn, found, err)
	}
	return run
}

// take applies c as a node's take does and records what came of it on the
// run's row.
func (r *pendingRig) take(c sandbox.MemoryCapture) executorkeep.LeftOuts {
	r.t.Helper()
	left, as := r.queued().ApplyMemory(r.t.Context(), c)
	r.record(c, left, as)
	return left
}

func (r *pendingRig) record(c sandbox.MemoryCapture, left executorkeep.LeftOuts, as executorkeep.TakeState) {
	r.t.Helper()
	if _, wrote, err := r.runs.(*sandbox.CoordStore).RecordMemoryTake(r.t.Context(), c.Provenance.Turn, c.Launch,
		sandbox.MemoryOutcome{LeftOut: left, Taken: as != "", OpID: r.writes.OpID(c)}); err != nil || !wrote {
		r.t.Fatalf("recording the take of %s: %v, %v", c.Provenance.Turn, wrote, err)
	}
}

// says is what the run's row names of its take, by path.
func (r *pendingRig) says(turn string) map[string]executorkeep.LeftOutReason {
	out := map[string]executorkeep.LeftOutReason{}
	if word := r.row(turn).MemoryLeftOut; word != nil {
		for _, f := range word.LeftOuts().Files {
			out[f.Path] = f.Why
		}
	}
	return out
}

func (r *pendingRig) heads() []coord.HarnessPendingHead {
	r.t.Helper()
	heads, err := r.fleet.HarnessPendingHeads(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	return heads
}

func (r *pendingRig) drains() error {
	return r.drain(r.t.Context(), "swe", "claude-code")
}

// WHAT NO NODE APPLIED WAITS, AND IS APPLIED IN THE ORDER IT WAS TAKEN: a take
// behind one that waits is not tried ahead of it, each run says its files wait,
// and once the log answers each is applied late under its own take's operation
// and its run says nothing was left out.
//
// Mutations, each red: apply a take's own capture first; drain past the first
// that stays; apply under a new operation; leave Late out; leave the row's word.
func TestWhatNoNodeAppliedIsAppliedInOrderLater(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	first, second := r.run("t1"), r.run("t2")
	r.log.err = errNoNodeServes
	for _, c := range []sandbox.MemoryCapture{first, second} {
		left := r.take(c)
		if want := []executorkeep.LeftOut{{Path: c.Changes[0].Path, Why: executorkeep.LeftPending}}; !slices.Equal(
			left.Files, want) || !r.row(c.Provenance.Turn).Launch.MemoryTaken {
			t.Fatalf("a take no node applied left %+v out, want %v, taken", left, want)
		}
		r.now = r.now.Add(time.Minute)
	}
	if slices.Contains(r.log.ops, r.writes.OpID(second)) || len(r.heads()) != 2 {
		t.Fatalf("with one waiting ahead of it the second was tried in %v; %d wait, want 2", r.log.ops, len(r.heads()))
	}
	r.log.err, r.log.ops, r.log.turns = nil, nil, nil
	if err := r.drains(); err != nil {
		t.Fatal(err)
	}
	if want := []string{r.writes.OpID(first), r.writes.OpID(second)}; !slices.Equal(r.log.ops, want) {
		t.Fatalf("the drain applied %v, want %v", r.log.ops, want)
	}
	for i, c := range []sandbox.MemoryCapture{first, second} {
		turn := r.log.turns[i]
		if !turn.Late || len(turn.Files) != 1 || turn.Files[0].Captured == nil ||
			*turn.Files[0].Captured != *c.Changes[0].Captured || turn.Provenance.Turn != c.Provenance.Turn {
			t.Errorf("the drain applied %+v late %v, want the capture as it was taken", turn, turn.Late)
		}
		if said := r.says(c.Provenance.Turn); len(said) != 0 {
			t.Errorf("run %s still says %v was left out", c.Provenance.Turn, said)
		}
	}
	if left := r.heads(); len(left) != 0 {
		t.Errorf("%d still wait once applied", len(left))
	}
}

// A TAKE APPLIES WHAT WAITS BEFORE ITS OWN CHANGES. Mutation: apply its own
// first.
func TestATakeAppliesWhatWaitsBeforeItsOwn(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	first, second := r.run("t1"), r.run("t2")
	r.log.err = errNoNodeServes
	r.take(first)
	r.log.err, r.log.ops = nil, nil
	if left := r.take(second); !left.Empty() {
		t.Errorf("the second take left %+v out", left)
	}
	if want := []string{r.writes.OpID(first), r.writes.OpID(second)}; !slices.Equal(r.log.ops, want) {
		t.Errorf("the log took %v, want %v", r.log.ops, want)
	}
}

// ONE THE LOG REFUSES FOR GOOD NEVER HOLDS UP THE NEXT: it is dropped by a
// record of its own that names its files and yields to the take's operation, its
// run says so, and the next is applied. So is one the keyring no longer opens,
// and one past the operation ledger's horizon.
//
// Mutations, each red: keep a refused one waiting, or one no message carries;
// drop it under the take's own operation; name no operation to yield to; keep
// one that does not open.
func TestOneNeverAppliedIsDroppedByName(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(*pendingRig){
		"refused": func(r *pendingRig) { r.log.refuse = executordomain.ErrInvalid },
		"too large": func(r *pendingRig) {
			r.log.refuse = &statelog.Unavailable{Reason: statelog.ReasonRecordTooLarge, Cause: queue.ErrTooLarge}
		},
		"key dropped":     func(r *pendingRig) { r.cipher = func() secrets.Cipher { return valueRing(r.t, "k2") } },
		"past its ledger": func(r *pendingRig) { r.now = r.now.Add(statelog.MintHorizon + time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPendingRig(t)
			c := r.run("t1")
			r.log.err = errNoNodeServes
			r.take(c)
			r.log.err, r.log.ops, r.log.turns = nil, nil, nil
			spoil(r)
			if err := r.drains(); err != nil {
				t.Fatal(err)
			}
			last := len(r.log.turns) - 1
			if last < 0 {
				t.Fatal("the log was told nothing")
			}
			told := r.log.turns[last]
			if r.log.ops[last] == r.writes.OpID(c) || told.Unless != r.writes.OpID(c) || len(told.Files) != 0 ||
				told.LeftOut.Empty() || told.Provenance.Turn != "t1" {
				t.Errorf("the log was told %+v under %s, want no file, what is lost, and to yield to the take",
					told, r.log.ops[last])
			}
			if said := r.says("t1"); said["t1.md"] != executorkeep.LeftUnapplied || len(r.heads()) != 0 {
				t.Errorf("its run says %v with %d waiting, want t1.md unapplied and none", said, len(r.heads()))
			}
		})
	}
}

// newerPendings is a store whose every head states the version after this
// build's.
type newerPendings struct{ coord.HarnessPendings }

func (s newerPendings) SeatHarnessPendingHeads(ctx context.Context, handle string) ([]coord.HarnessPendingHead, error) {
	heads, err := s.HarnessPendings.SeatHarnessPendingHeads(ctx, handle)
	for i := range heads {
		heads[i].V = coord.HarnessPendingVersion + 1
	}
	return heads, err
}

// A NEWER BUILD'S IS LEFT FOR IT, everything behind it waiting too, and so is
// one a node's readers cannot read once applied. Mutation: drop either.
func TestWhatThisNodeCannotEndIsLeftWaiting(t *testing.T) {
	t.Parallel()
	for name, hold := range map[string]func(*pendingRig){
		"newer record": func(r *pendingRig) { r.store = newerPendings{r.fleet} },
		"older reader": func(r *pendingRig) {
			r.writes.readers = func(context.Context) harnessReaders { return harnessReaders{below: "node n2"} }
		},
		"readers unknown, past its ledger": func(r *pendingRig) {
			r.now = r.now.Add(statelog.MintHorizon + time.Hour)
			r.writes.readers = func(context.Context) harnessReaders { return harnessReaders{unread: "node n2"} }
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPendingRig(t)
			r.log.err = errNoNodeServes
			r.take(r.run("t1"))
			r.log.err, r.log.ops = nil, nil
			hold(r)
			if err := r.drains(); err == nil || len(r.log.ops) != 0 || len(r.heads()) != 1 {
				t.Errorf("the drain answered %v, told the log %v and left %d waiting, want why, nothing and one",
					err, r.log.ops, len(r.heads()))
			}
			if said := r.says("t1"); said["t1.md"] != executorkeep.LeftPending {
				t.Errorf("its run says %v, want that it waits", said)
			}
		})
	}
}

// ONE WHOSE TAKE HAS NOT WRITTEN ITS ROW YET STAYS UNTIL IT HAS: applied by
// another node meanwhile, it goes only once the row's word of it is settled, so
// no run says for good that something waits.
//
// Mutation: remove it once it is applied.
func TestAnAppliedOneStaysUntilItsRunIsTold(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	c := r.run("t1")
	if err := r.file(t.Context(), r.writes.OpID(c), c); err != nil {
		t.Fatal(err)
	}
	if err := r.drains(); err != nil || len(r.heads()) != 1 {
		t.Fatalf("before its row is marked the drain answered %v and left %d, want it kept", err, len(r.heads()))
	}
	r.record(c, leftAs(c, executorkeep.LeftPending), executorkeep.TakeFinal)
	if err := r.drains(); err != nil {
		t.Fatal(err)
	}
	if said := r.says("t1"); len(said) != 0 || len(r.heads()) != 0 {
		t.Errorf("its run says %v and %d wait, want nothing and none", said, len(r.heads()))
	}
}

// PAST ANY BOUND THE NEWEST IS THE ONE REFUSED, named on its run, and what
// waited still does: the seat's captures, the company's bytes, the broker's
// room, and a size that could not be read.
//
// Mutations, each red: drop any one of the bounds; file where the size is not
// read; drop the oldest instead.
func TestPastABoundTheNewestIsRefusedByName(t *testing.T) {
	t.Parallel()
	for name, full := range map[string]func(*pendingRig){
		"captures": func(r *pendingRig) {
			for i := range coord.MaxHarnessPendingCaptures - 1 {
				c := capturedOf(1, 10)
				c.Provenance.Turn, c.Launch, c.MintedAt = fmt.Sprintf("f%d", i), "l", r.now
				if err := r.file(r.t.Context(), r.writes.OpID(c), c); err != nil {
					r.t.Fatal(err)
				}
			}
		},
		"company": func(r *pendingRig) { r.store = weighedPendings{r.fleet, harnessPendingBound(1), nil} },
		"unread":  func(r *pendingRig) { r.store = weighedPendings{r.fleet, 0, errors.New("the store is silent")} },
		"room": func(r *pendingRig) {
			r.room = func(context.Context, int64) error { return errors.New("the broker is full") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPendingRig(t)
			r.log.err = errNoNodeServes
			r.take(r.run("t1"))
			full(r)
			before := r.heads()
			c := r.run("t2")
			left, as := r.queued().ApplyMemory(t.Context(), c)
			if want := []executorkeep.LeftOut{{Path: "t2.md", Why: executorkeep.LeftUnapplied}}; as != "" ||
				!slices.Equal(left.Files, want) {
				t.Errorf("the newest came to %+v, taken as %q, want %v and not taken", left, as, want)
			}
			after := r.heads()
			if !slices.EqualFunc(before, after, func(a, b coord.HarnessPendingHead) bool { return a.ID == b.ID }) {
				t.Errorf("%d waited before and %d after, want the same", len(before), len(after))
			}
		})
	}
}

// queued is the node's writes with its queue behind them.
func (r *pendingRig) queued() harnessMemoryWrites {
	w := r.writes
	w.pending = r.harnessPending
	return w
}

// weighedPendings is a store that says it holds bytes, or refuses to say.
type weighedPendings struct {
	coord.HarnessPendings
	bytes int64
	err   error
}

func (s weighedPendings) HarnessPendingBytes(context.Context) (int64, error) { return s.bytes, s.err }

// TWO TAKES ON ONE NODE NEVER BOTH TAKE THE LAST PLACE. Mutation: file without
// the lock.
func TestTwoTakesNeverBothFillTheLastPlace(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	const tried = 2 * coord.MaxHarnessPendingCaptures
	var filed sync.WaitGroup
	for i := range tried {
		c := capturedOf(1, 10)
		c.Provenance.Turn, c.Launch, c.MintedAt = fmt.Sprintf("t%d", i), "l", r.now
		filed.Go(func() { _ = r.file(t.Context(), r.writes.OpID(c), c) })
	}
	filed.Wait()
	heads := r.heads()
	if len(heads) != coord.MaxHarnessPendingCaptures {
		t.Errorf("%d of %d takes at once were filed, want %d", len(heads), tried, coord.MaxHarnessPendingCaptures)
	}
	for i := range heads[1:] {
		if !heads[i+1].ID.TakenAt.After(heads[i].ID.TakenAt) {
			t.Errorf("two were filed at %s, so their order is not told", heads[i].ID.TakenAt)
		}
	}
}

// WHAT WAITS IS SEALED, its text nowhere in the record, and its head says under
// which keys. Mutations: file the text as it is; leave a database's key out.
func TestWhatWaitsIsSealedAndSaysItsKeys(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	c := r.run("t1")
	secret := "the text a person wrote"
	c.Changes[0].Captured = &secret
	c.Changes = append(c.Changes, executorkeep.FileChange{Path: "db.sqlite", Binary: true, Digest: strings.Repeat("a", 64),
		Size: 4, Object: &executorkeep.SealedObject{Object: objstore.Object{Key: objstore.KeyAt(r.now)}, ContentKey: "k0"}})
	if err := r.file(t.Context(), r.writes.OpID(c), c); err != nil {
		t.Fatal(err)
	}
	head := r.heads()[0]
	entry, _, err := r.store.HarnessPending(t.Context(), head.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(entry.Body), secret) || !slices.Equal(head.Keys, []string{"k0", "k1"}) {
		t.Errorf("the record is sealed under %v as %s, want k0 and k1 and none of the text", head.Keys, entry.Body)
	}
	if len(head.Databases) != 1 || head.Databases[0].Object != c.Changes[1].Object.Object.Key {
		t.Errorf("its head names the databases %+v, want the one it changes", head.Databases)
	}
}

// A DATABASE THAT WAITED PAST ITS KEY'S AGE IS COPIED TO A FRESH ONE FIRST, its
// record naming the copy before the row does, so no collector pass deletes what
// the row names. One whose object is gone is named, and the rest applied.
//
// Mutations, each red: apply the old key; apply before the record names the
// copy; keep the whole entry waiting for a lost object.
func TestAnOldDatabaseIsCopiedToAFreshKeyFirst(t *testing.T) {
	t.Parallel()
	for name, gone := range map[string]bool{"held": false, "gone": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPendingRig(t)
			c := r.run("t1")
			old := objstore.KeyAt(r.now)
			c.Changes = append(c.Changes, executorkeep.FileChange{Path: "db.sqlite", Binary: true,
				Digest: strings.Repeat("a", 64), Size: 4, Object: &executorkeep.SealedObject{
					Object: objstore.Object{Key: old}, ContentKey: "k1"}})
			if err := r.file(t.Context(), r.writes.OpID(c), c); err != nil {
				t.Fatal(err)
			}
			r.record(c, leftAs(c, executorkeep.LeftPending), executorkeep.TakeFinal)
			r.now = r.now.Add(harnessPendingRekey + time.Minute)
			r.seals.now = func() time.Time { return r.now }
			if gone {
				r.seals.lost = executordomain.ErrUnreadable
			}
			var named objstore.Key
			r.log.before = func(executordomain.HarnessTurn) {
				if dbs := r.heads()[0].Databases; len(dbs) == 1 {
					named = dbs[0].Object
				}
			}
			if err := r.drains(); err != nil {
				t.Fatal(err)
			}
			files, said := r.log.turns[0].Files, r.says("t1")
			switch {
			case gone && (len(files) != 1 || files[0].Path != "t1.md" || said["db.sqlite"] != executorkeep.LeftUnapplied ||
				len(said) != 1):
				t.Errorf("with its object gone %+v was applied and its run says %v, want the text and the database named",
					files, said)
			case !gone && (len(files) != 2 || files[1].Object.Object.Key == old || files[1].Object.Object.Key != named ||
				len(said) != 0):
				t.Errorf("%+v was applied while the record named %s, want a copy of %s it names", files, named, old)
			}
			if len(r.heads()) != 0 {
				t.Error("it still waits")
			}
		})
	}
}

// A DATABASE'S SECOND CHANGE BEHIND A WAITING FIRST IS NAMED, NEVER KEPT: it was
// made on a copy the first replaces. The take's text still waits. Mutation:
// seal and file it.
func TestADatabasesSecondWaitingChangeIsNamed(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	r.log.err = errNoNodeServes
	database := func(content string) (executorkeep.FileChange, map[string]*sandbox.HarnessStore) {
		f := executorkeep.FileChange{Path: "db.sqlite", Binary: true, Digest: executorkeep.FileDigest(content),
			Size: int64(len(content))}
		return f, map[string]*sandbox.HarnessStore{f.Path: {Size: f.Size, Digest: f.Digest,
			Open: func(context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(content)), nil }}}
	}
	for i, turn := range []string{"t1", "t2"} {
		c := r.run(turn)
		change, stores := database(fmt.Sprintf("copy %d", i))
		c.Changes, c.Stores = append(c.Changes, change), stores
		r.take(c)
	}
	first, second := r.says("t1"), r.says("t2")
	if first["db.sqlite"] != executorkeep.LeftPending || second["db.sqlite"] != executorkeep.LeftChangedMeanwhile ||
		second["t2.md"] != executorkeep.LeftPending {
		t.Errorf("the runs say %v and %v, want the first's to wait and the second's named", first, second)
	}
	if heads := r.heads(); len(heads) != 2 || len(heads[1].Databases) != 0 || r.seals.stores["db.sqlite"] != "copy 0" {
		t.Errorf("%d wait and %q was sealed, want two and the first's copy alone", len(heads), r.seals.stores["db.sqlite"])
	}
}

// A REMOVED SEAT'S GOES BEFORE THE SEAT'S ROWS, each run told and the log told
// nothing, and a seat only that names is found by it; another seat's stays.
//
// Mutations, each red: remove the rows first; leave the runs' rows waiting; list
// the seats from the log alone; discard every seat's.
func TestARemovedSeatsWaitingMemoryGoesFirst(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	r.log.err = errNoNodeServes
	r.take(r.run("t1"))
	other := capturedOf(1, 10)
	other.Handle, other.Provenance.Turn, other.Launch, other.MintedAt = "ben", "t9", "l9", r.now
	if err := r.file(t.Context(), r.writes.OpID(other), other); err != nil {
		t.Fatal(err)
	}
	r.log.ops = nil
	fake := &fakeExecutor{}
	held := seatsHeld{log: fake, waiting: r.harnessPending}
	handles, err := held.Handles(t.Context(), statelog.Freshness{Level: statelog.ReadLinearizable})
	if err != nil || !slices.Contains(handles, "swe") || !slices.Contains(handles, "ben") {
		t.Fatalf("the seats holding something are %v, %v, want swe and ben among them", handles, err)
	}
	removes := &removedAfter{seatRemover: fake, check: func() {
		for _, h := range r.heads() {
			if h.ID.Handle == "swe" {
				t.Error("the seat's rows went while its harness memory still waited")
			}
		}
	}}
	if _, err := (seatRemoval{log: removes, waiting: r.harnessPending}).DeleteSeat(t.Context(),
		executordomain.Call{OpID: "op"}, "swe"); err != nil || !removes.called {
		t.Fatalf("removing the seat answered %v, asked %v", err, removes.called)
	}
	if said := r.says("t1"); said["t1.md"] != executorkeep.LeftUnapplied || len(r.log.ops) != 0 || len(r.heads()) != 1 {
		t.Errorf("its run says %v, the log was told %v and %d wait, want unapplied, nothing and ben's", said,
			r.log.ops, len(r.heads()))
	}
}

// removedAfter calls check as a seat's rows are removed.
type removedAfter struct {
	seatRemover
	check  func()
	called bool
}

func (r *removedAfter) DeleteSeat(ctx context.Context, c executordomain.Call, handle string) (statelog.Result, error) {
	r.called = true
	r.check()
	return r.seatRemover.DeleteSeat(ctx, c, handle)
}

// THE SWEEP DRAINS EVERY SEAT'S, one that stays holding up no other's.
// Mutation: stop at the first seat that stays.
func TestTheSweepDrainsEverySeats(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	for i, handle := range []string{"ana", "ben", "cy"} {
		c := capturedOf(1, 10)
		c.Handle, c.Provenance.Turn, c.Launch, c.MintedAt = handle, "t-"+handle, "l", r.now.Add(time.Duration(i)*time.Second)
		if err := r.file(t.Context(), r.writes.OpID(c), c); err != nil {
			t.Fatal(err)
		}
	}
	r.log.seats = map[string]error{"ana": errNoNodeServes}
	gone, err := r.sweep(t.Context())
	if gone != 2 || !errors.Is(err, errNoNodeServes) {
		t.Errorf("the sweep ended %d, %v, want two and why the third stays", gone, err)
	}
	if heads := r.heads(); len(heads) != 1 || heads[0].ID.Handle != "ana" {
		t.Errorf("%+v wait, want ana's alone", heads)
	}
}

// THE ALARM READS THE FULLEST SEAT AND THE OLDEST, and nothing once the sample
// is older than two sweeps: the node that took it holds the duty no longer.
// Mutations: read the first seat's; keep an old sample.
func TestTheSampleSaysTheFullestSeatAndTheOldest(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	head := func(handle string, n, bytes int) coord.HarnessPendingHead {
		return coord.HarnessPendingHead{ID: coord.HarnessPendingID{Handle: handle, Harness: "codex",
			TakenAt: at.Add(time.Duration(n) * time.Minute)}, Bytes: bytes}
	}
	s := sampleOf([]coord.HarnessPendingHead{head("ana", 3, 10), head("ben", 1, coord.MaxHarnessPendingSeatBytes/2),
		head("ana", 2, 10)})
	if s.waits != 3 || s.seat != "ben" || s.used != 0.5 || !s.oldest.Equal(at.Add(time.Minute)) {
		t.Errorf("the sample is %+v, want three, ben at half its bytes and the oldest a minute in", s)
	}
	e := &Engine{}
	s.read, s.bytes, s.bound = at.Add(time.Hour), 7, 70
	e.harnessWaiting.Store(&s)
	var out statelog.Reading
	e.harnessPendingReading(at.Add(2*time.Hour-harnessPendingSampleFor), &out)
	e.harnessPendingReading(s.read.Add(harnessPendingSampleFor), &out)
	if out.HarnessMemoryWaits != 3 || out.HarnessMemorySeat != "ben" || out.HarnessMemoryBytes != 7 ||
		out.HarnessMemoryMaxBytes != 70 || out.HarnessMemoryOldest != 59*time.Minute+harnessPendingSampleFor {
		t.Errorf("the reading is %d of %s, %d of %d, the oldest %s", out.HarnessMemoryWaits, out.HarnessMemorySeat,
			out.HarnessMemoryBytes, out.HarnessMemoryMaxBytes, out.HarnessMemoryOldest)
	}
	out = statelog.Reading{}
	e.harnessPendingReading(s.read.Add(harnessPendingSampleFor+time.Second), &out)
	if out.HarnessMemoryWaits != 0 || e.harnessWaiting.Load() != nil {
		t.Errorf("a sample past its time still reads %d", out.HarnessMemoryWaits)
	}
}

// statedRoomQueue is a queue whose broker states room.
type statedRoomQueue struct {
	queue.EventQueue
	room  int64
	holds bool
	err   error
}

func (q statedRoomQueue) CoordinationRoom() (int64, bool, error) { return q.room, q.holds, q.err }

// A RECORD LEAVES THE COORDINATION RECORDS THEIR OWN ROOM, three quarters of
// the floor to the byte; a broker elsewhere is its operator's to size, and one
// in this process that does not answer files nothing.
//
// Mutations: allow one byte less; file where the room is not read.
func TestAWaitingRecordLeavesTheCoordinationRecordsRoom(t *testing.T) {
	t.Parallel()
	const keeps, size = objectsCoordinationFloor - harnessPendingMost, 5000
	for name, c := range map[string]struct {
		queue queue.EventQueue
		fits  bool
	}{
		"to the byte":      {statedRoomQueue{room: keeps + size, holds: true}, true},
		"a byte short":     {statedRoomQueue{room: keeps + size - 1, holds: true}, false},
		"holds no streams": {statedRoomQueue{}, true},
		"unread":           {statedRoomQueue{err: errors.New("no answer")}, false},
		"states no figure": {struct{ queue.EventQueue }{}, true},
	} {
		e := &Engine{backends: &Backends{Queue: c.queue}}
		if err := e.harnessPendingRoom(t.Context(), size); (err == nil) != c.fits {
			t.Errorf("%s: %v, want fits %v", name, err, c.fits)
		}
	}
	if harnessPendingBound(1) != 64<<20 || harnessPendingBound(50) != 50*harnessPendingSeatShare ||
		harnessPendingBound(1000) != 256<<20 {
		t.Errorf("the bounds of 1, 50 and 1000 seats are %d, %d and %d", harnessPendingBound(1),
			harnessPendingBound(50), harnessPendingBound(1000))
	}
}
