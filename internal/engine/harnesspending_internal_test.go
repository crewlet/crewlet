package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/maintenance"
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
		filing:  &ctxGate{},
		swept:   &harnessSweepTurn{},
		nodes:   func(context.Context) (map[string]*coord.HarnessReads, error) { return nil, nil },
		orphans: &harnessOrphans{}, turned: &harnessSweepTurn{}}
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
	left, as, waits := r.queued().ApplyMemory(r.t.Context(), c)
	r.recordAs(c, sandbox.MemoryOutcome{LeftOut: left, Taken: as != "", Waits: waits})
	return left
}

func (r *pendingRig) record(c sandbox.MemoryCapture, left executorkeep.LeftOuts, as executorkeep.TakeState) {
	r.t.Helper()
	r.recordAs(c, sandbox.MemoryOutcome{LeftOut: left, Taken: as != ""})
}

// recordAs records came, of the operation c's take is applied under.
func (r *pendingRig) recordAs(c sandbox.MemoryCapture, came sandbox.MemoryOutcome) {
	r.t.Helper()
	came.OpID = r.writes.OpID(c)
	if _, wrote, err := r.runs.(*sandbox.CoordStore).RecordMemoryTake(r.t.Context(), c.Provenance.Turn, c.Launch,
		came); err != nil || !wrote {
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
	_, err := r.drain(r.t.Context(), "swe", "claude-code")
	return err
}

// WHAT NO NODE APPLIED WAITS, AND IS APPLIED IN THE ORDER IT WAS TAKEN: a take
// behind one that waits is not tried ahead of it, each run says its files wait,
// and once the log answers each is applied late under its own take's operation
// and its run says nothing was left out.
//
// Mutations, each red: apply a take's own capture first; drain past the first
// that stays; apply under a new operation; leave its take's instant out; leave the row's word.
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
	waiting := r.heads()
	r.log.err, r.log.ops, r.log.turns = nil, nil, nil
	if err := r.drains(); err != nil {
		t.Fatal(err)
	}
	if want := []string{r.writes.OpID(first), r.writes.OpID(second)}; !slices.Equal(r.log.ops, want) {
		t.Fatalf("the drain applied %v, want %v", r.log.ops, want)
	}
	for i, c := range []sandbox.MemoryCapture{first, second} {
		turn := r.log.turns[i]
		if at := waiting[i].FiledAt; at.IsZero() || !turn.FiledAt.Equal(at) || len(turn.Files) != 1 || turn.Files[0].Captured == nil ||
			*turn.Files[0].Captured != *c.Changes[0].Captured || turn.Provenance.Turn != c.Provenance.Turn {
			t.Errorf("the drain applied %+v as filed %s, want the capture as it was filed, %s", turn, turn.FiledAt, at)
		}
		if said := r.says(c.Provenance.Turn); len(said) != 0 {
			t.Errorf("run %s still says %v was left out", c.Provenance.Turn, said)
		}
	}
	if left := r.heads(); len(left) != 0 {
		t.Errorf("%d still wait once applied", len(left))
	}
}

// A WRITE OTHERS KEPT LANDING BEFORE WAITS WHOLE, its database's object named by
// what waits, so the collector keeps it
// (TestTheCollectorKeepsAWaitingDatabaseWhileItsRecordWaits), and is applied later
// with every file under that object; its run is told of the wait, then of nothing.
//
// Mutations, each red: end the take at a conflict; file it without its database.
func TestAWriteOthersKeptLandingBeforeWaitsWhole(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	r.log.err = fmt.Errorf("%w: another run kept writing them", executordomain.ErrConflict)
	c, copied := r.run("t1"), "a database"
	c.Changes = append(c.Changes, executorkeep.FileChange{Path: "db.sqlite", Binary: true,
		Digest: executorkeep.FileDigest(copied), Size: int64(len(copied))})
	c.Stores = map[string]*sandbox.HarnessStore{"db.sqlite": {Size: int64(len(copied)), Digest: executorkeep.FileDigest(copied),
		Open: func(context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(copied)), nil }}}
	r.take(c)
	want := map[string]executorkeep.LeftOutReason{"t1.md": executorkeep.LeftPending, "db.sqlite": executorkeep.LeftPending}
	heads := r.heads()
	if said := r.says("t1"); !maps.Equal(said, want) || len(heads) != 1 || len(heads[0].Databases) != 1 {
		t.Fatalf("the run says %v and %+v wait, want both its files in one that names the database", said, heads)
	}
	r.log.err, r.log.turns = nil, nil
	if err := r.drains(); err != nil {
		t.Fatal(err)
	}
	files := r.log.turns[0].Files
	if len(files) != 2 || files[0].Captured == nil || *files[0].Captured != *c.Changes[0].Captured ||
		files[1].Object == nil || files[1].Object.Object.Key != heads[0].Databases[0].Object {
		t.Errorf("%+v was applied, want the text and the database in the object that was named", files)
	}
	if said := r.says("t1"); len(said) != 0 || len(r.heads()) != 0 {
		t.Errorf("once applied the run says %v and %d wait", said, len(r.heads()))
	}
}

// WHAT ANOTHER NODE MAY STILL APPLY WAITS FOR IT: a capture of a format a newer
// build knows, and one whose database this node's object store does not hold yet,
// wait at the take and past the day a record nobody can read is kept, and land once
// a node can apply them. Mutations, each red: end the take at such a refusal; drop
// the entry at one.
func TestWhatAnotherNodeMayApplyWaitsForIt(t *testing.T) {
	t.Parallel()
	for name, refuse := range map[string]error{
		"a format of a newer build":  fmt.Errorf("%w: file %q", executordomain.ErrUnknownFormat, "t1.md"),
		"an object not in the store": fmt.Errorf("%w: object %s", executordomain.ErrObjectNotHeld, "k"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPendingRig(t)
			c := r.run("t1")
			r.log.refuse = refuse
			r.take(c)
			r.now = r.now.Add(2 * harnessPendingUnread)
			if _, err := r.sweep(t.Context()); !errors.Is(err, refuse) {
				t.Fatalf("the sweep answered %v, want the refusal it met", err)
			}
			if said := r.says("t1"); said["t1.md"] != executorkeep.LeftPending || len(r.heads()) != 1 {
				t.Fatalf("its run says %v with %d waiting, want it to wait and one", said, len(r.heads()))
			}
			r.log.refuse = nil
			if err := r.drains(); err != nil {
				t.Fatal(err)
			}
			if said := r.says("t1"); len(said) != 0 || len(r.heads()) != 0 {
				t.Errorf("once a node applies it its run says %v with %d waiting, want nothing and none", said,
					len(r.heads()))
			}
		})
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
// run says so, and the next is applied. So is one past the operation ledger's
// horizon, and one that does not open, whose files are counted; one under a key
// this node lacks only once it is past the horizon.
//
// Mutations, each red: keep a refused one waiting, or one no message carries;
// drop it under the take's own operation; name no operation to yield to; keep
// one that does not open; count the files of one that opens.
func TestOneNeverAppliedIsDroppedByName(t *testing.T) {
	t.Parallel()
	late := func(r *pendingRig) { r.now = r.now.Add(statelog.MintHorizon + time.Hour) }
	named := executorkeep.LeftOuts{Files: []executorkeep.LeftOut{{Path: "t1.md", Why: executorkeep.LeftUnapplied}}}
	counted := executorkeep.LeftOuts{More: 1}
	for name, c := range map[string]struct {
		spoil func(*pendingRig)
		told  executorkeep.LeftOuts
	}{
		"refused": {func(r *pendingRig) { r.log.refuse = executordomain.ErrInvalid }, named},
		"too large": {func(r *pendingRig) {
			r.log.refuse = &statelog.Unavailable{Reason: statelog.ReasonRecordTooLarge, Cause: queue.ErrTooLarge}
		}, named},
		"past its ledger": {late, named},
		"damaged": {func(r *pendingRig) {
			r.cipher = func() secrets.Cipher { return damagedRing{valueRing(r.t, "k1")} }
		}, counted},
		"key gone, past its ledger": {func(r *pendingRig) {
			late(r)
			r.cipher = func() secrets.Cipher { return valueRing(r.t, "k2") }
		}, counted},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPendingRig(t)
			take := r.run("t1")
			r.log.err = errNoNodeServes
			r.take(take)
			r.log.err, r.log.ops, r.log.turns = nil, nil, nil
			c.spoil(r)
			if err := r.drains(); err != nil {
				t.Fatal(err)
			}
			last := len(r.log.turns) - 1
			if last < 0 {
				t.Fatal("the log was told nothing")
			}
			told := r.log.turns[last]
			if op := r.writes.OpID(take); r.log.ops[last] == op || told.Unless != op || len(told.Files) != 0 ||
				told.Provenance.Turn != "t1" {
				t.Errorf("the log was told %+v under %s, want no file and to yield to the take", told, r.log.ops[last])
			}
			if !slices.Equal(told.LeftOut.Files, c.told.Files) || told.LeftOut.More != c.told.More {
				t.Errorf("the log was told %+v is lost, want %+v", told.LeftOut, c.told)
			}
			if said := r.says("t1"); said["t1.md"] != executorkeep.LeftUnapplied || len(r.heads()) != 0 {
				t.Errorf("its run says %v with %d waiting, want t1.md unapplied and none", said, len(r.heads()))
			}
		})
	}
}

// damagedRing is a ring that holds its key and opens nothing under it.
type damagedRing struct{ secrets.Cipher }

func (damagedRing) Decrypt(string, string) (string, error) { return "", secrets.ErrDecrypt }

// WHAT THE LOG REFUSES OF A CAPTURE'S OWN WORDS NEVER HOLDS THE NEXT: its drop
// is told again with the turn and a count alone, its run names the file, and the
// one behind it is applied. Mutation: leave the drop refused.
func TestADropTheLogRefusesIsToldInItsTurnAlone(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	first, second := r.run("t1"), r.run("t2")
	first.Provenance.Outside = true // what this writer refuses
	r.log.err = errNoNodeServes
	r.take(first)
	r.take(second)
	r.log.err, r.log.ops, r.log.turns = nil, nil, nil
	r.log.judge = func(turn executordomain.HarnessTurn) error {
		if turn.Provenance.Outside {
			return executordomain.ErrInvalid
		}
		return nil
	}
	if err := r.drains(); err != nil {
		t.Fatal(err)
	}
	if len(r.log.turns) != 4 || r.log.turns[2].LeftOut.More != 1 || r.log.ops[3] != r.writes.OpID(second) {
		t.Errorf("the log was told %+v under %v, want the refused, its drop twice and the second", r.log.turns, r.log.ops)
	}
	if one, two := r.says("t1"), r.says("t2"); one["t1.md"] != executorkeep.LeftUnapplied || len(two) != 0 ||
		len(r.heads()) != 0 {
		t.Errorf("the runs say %v and %v with %d waiting, want t1.md unapplied and nothing else", one, two, len(r.heads()))
	}
}

// AN APPLY WHOSE ANSWER WAS LOST WAITS AND IS ASKED AGAIN UNDER THE SAME
// OPERATION, which the log then answers for the one that landed. Mutation: file
// it under an operation of its own.
func TestAnApplyWithNoAnswerIsAskedAgainAsItself(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	c := r.run("t1")
	r.log.outcome = statelog.OutcomeUnknown
	if left := r.take(c); len(left.Files) != 1 || left.Files[0].Why != executorkeep.LeftPending {
		t.Fatalf("a take the log did not answer for left %+v out, want it to wait", left)
	}
	if err := r.drains(); err == nil || len(r.heads()) != 1 {
		t.Fatalf("still unanswered, the drain said %v and %d wait, want why and one", err, len(r.heads()))
	}
	r.log.outcome = ""
	if err := r.drains(); err != nil {
		t.Fatal(err)
	}
	if op := r.writes.OpID(c); !slices.Equal(r.log.ops, []string{op, op, op}) || len(r.says("t1")) != 0 {
		t.Errorf("the log was asked as %v and the run says %v, want one operation and nothing", r.log.ops, r.says("t1"))
	}
}

// A DROP YIELDS TO THE TAKE THAT LANDED UNSEEN: the run is told that take's
// word, not that its files are lost. Mutation: tell the drop's.
func TestADropSaysWhatTheTakeThatLandedSaid(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	r.log.err = errNoNodeServes
	r.take(r.run("t1"))
	r.log.err, r.log.yielded = nil, true
	r.log.landed = &executorkeep.LeftOuts{}
	r.now = r.now.Add(statelog.MintHorizon + time.Hour)
	if err := r.drains(); err != nil {
		t.Fatal(err)
	}
	if said := r.says("t1"); len(said) != 0 || len(r.heads()) != 0 {
		t.Errorf("its run says %v with %d waiting, want nothing and none", said, len(r.heads()))
	}
}

// A SEAT REMOVED SINCE ENDS ITS CAPTURE, its run told and nothing dropped on the
// log. Mutation: leave it waiting.
func TestACaptureOfASeatRemovedSinceEnds(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	r.log.err = errNoNodeServes
	r.take(r.run("t1"))
	r.log.err, r.log.ops, r.log.refuse = nil, nil, executordomain.ErrSeatRemoved
	if err := r.drains(); err != nil {
		t.Fatal(err)
	}
	if said := r.says("t1"); said["t1.md"] != executorkeep.LeftUnapplied || len(r.heads()) != 0 || len(r.log.ops) != 1 {
		t.Errorf("its run says %v, %d wait and the log was asked %v, want unapplied, none and once", said,
			len(r.heads()), r.log.ops)
	}
}

// A FINAL READ THAT FOUND NOTHING CHANGED WAITS TOO: it is what clears an
// earlier read's word on the log. Mutation: file only what changes a file.
func TestATakeOfNoChangeWaitsToClearTheLogsWord(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	c := r.run("t1")
	c.Changes = nil
	r.log.err = errNoNodeServes
	if left := r.take(c); !left.Empty() || len(r.heads()) != 1 {
		t.Fatalf("it left %+v out with %d waiting, want nothing and one", left, len(r.heads()))
	}
	r.log.err, r.log.ops = nil, nil
	if err := r.drains(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.log.ops, []string{r.writes.OpID(c)}) || len(r.heads()) != 0 {
		t.Errorf("the log was told %v with %d waiting, want the take and none", r.log.ops, len(r.heads()))
	}
}

// A BOX READ AGAIN IS NOT BEHIND ITSELF: the capture its first read filed is its
// own, so its database still waits. Mutation: count it among those ahead.
func TestABoxReadAgainIsNotBehindItsOwnCapture(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	r.log.err = errNoNodeServes
	c := r.run("t1")
	c.Changes = append(c.Changes, executorkeep.FileChange{Path: "db.sqlite", Binary: true,
		Digest: executorkeep.FileDigest("copy"), Size: 4})
	c.Stores = map[string]*sandbox.HarnessStore{"db.sqlite": {Size: 4, Digest: executorkeep.FileDigest("copy"),
		Open: func(context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("copy")), nil }}}
	for range 2 {
		left, _, waits := r.queued().ApplyMemory(t.Context(), c)
		database := slices.IndexFunc(left.Files, func(f executorkeep.LeftOut) bool { return f.Path == "db.sqlite" })
		if !waits || database < 0 || left.Files[database].Why != executorkeep.LeftPending || len(r.heads()) != 1 {
			t.Fatalf("a read came to %+v, waiting %v with %d filed, want the database to wait and one", left, waits,
				len(r.heads()))
		}
	}
}

// AN ENTRY THE STORE KEPT AND DID NOT ANSWER FOR STILL ENDS: its run says the
// take was not made, under the entry's own operation, so the apply settles it.
// Mutation: ask only whether the take was made.
func TestAnEntryFiledUnseenSettlesItsRun(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	c := r.run("t1")
	if err := r.file(t.Context(), r.writes.OpID(c), c); err != nil {
		t.Fatal(err)
	}
	r.record(c, leftAs(c, executorkeep.LeftUnapplied), "")
	if err := r.drains(); err != nil {
		t.Fatal(err)
	}
	if said := r.says("t1"); len(said) != 0 || len(r.heads()) != 0 {
		t.Errorf("its run says %v with %d waiting, want nothing and none", said, len(r.heads()))
	}
}

// A TAKE STOPS WAITING FOR ANOTHER'S FILING WITH ITS OWN TIME. Mutation: wait
// for the lock alone.
func TestAFilingWaitsNoLongerThanItsTake(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	leave, err := r.filing.enter(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer leave()
	over, cancel := context.WithCancel(t.Context())
	cancel()
	c := r.run("t1")
	if err := r.file(over, r.writes.OpID(c), c); !errors.Is(err, errPendingRefused) || !errors.Is(err, context.Canceled) {
		t.Errorf("filing behind another past its own time answered %v, want that it may not wait", err)
	}
}

// newerPendings is a store whose every head states the version after this
// build's.
type newerPendings struct{ coord.HarnessPendings }

func (s newerPendings) ListHarnessPending(ctx context.Context, handle string) (coord.HarnessPendingListing, error) {
	listing, err := s.HarnessPendings.ListHarnessPending(ctx, handle)
	for i := range listing.Heads {
		listing.Heads[i].V = coord.HarnessPendingVersion + 1
	}
	return listing, err
}

// unreadPendings is a store one of whose records, ana's of operation op, does
// not read, until it is removed.
type unreadPendings struct {
	coord.HarnessPendings
	op    string
	taken time.Time
	gone  bool
}

func (s *unreadPendings) PurgeUnreadHarnessPending(_ context.Context, u coord.UnreadHarnessPending) (bool, error) {
	s.gone = u.Key == "k"
	return s.gone, nil
}

func (s *unreadPendings) ListHarnessPending(ctx context.Context, handle string) (coord.HarnessPendingListing, error) {
	listing, err := s.HarnessPendings.ListHarnessPending(ctx, handle)
	if !s.gone && (handle == "" || handle == "ana") {
		listing.Unread = append(listing.Unread, coord.UnreadHarnessPending{Key: "k", Version: 1,
			ID:  coord.HarnessPendingID{Handle: "ana", Harness: "claude-code", TakenAt: s.taken, OpID: s.op},
			Err: errors.New("no head")})
	}
	return listing, err
}

// ONE RECORD THAT DOES NOT READ STOPS NOBODY, its own seat's later captures
// included, and the sample names whose it is. Mutations: fail the sweep on it;
// hold ana's others behind it; leave it out of the sample.
func TestARecordThatDoesNotReadStopsNobody(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	r.store = &unreadPendings{HarnessPendings: r.fleet, op: "op-1", taken: r.now} // of today, so it stays
	for _, handle := range []string{"ana", "ben"} {
		c := capturedOf(1, 10)
		c.Handle, c.Provenance.Turn, c.Launch, c.MintedAt = handle, "t-"+handle, "l", r.now
		if err := r.file(t.Context(), r.writes.OpID(c), c); err != nil {
			t.Fatal(err)
		}
	}
	if gone, err := r.sweep(t.Context()); gone != 2 || err != nil || len(r.heads()) != 0 {
		t.Errorf("the sweep ended %d, %v, with %d waiting, want both and none", gone, err, len(r.heads()))
	}
	listing, err := r.store.ListHarnessPending(t.Context(), "")
	if s := sampleOf(listing); err != nil || s.unread != 1 || s.unreadSeat != "ana" {
		t.Errorf("the sample is %+v, %v, want one unread of ana's", s, err)
	}
}

// A RECORD THAT DOES NOT READ GOES A DAY AFTER ITS CAPTURE OR WITH ITS SEAT, and at
// once where its key does not say when it was taken, since the collector deletes
// nothing while it is there. The day is from its take, however long before that
// its job was launched. Mutations, each red: remove it at the first sweep; keep it
// past the day; count the day from the launch; keep one of no age; leave it when
// its seat goes.
func TestARecordThatDoesNotReadGoesInADayOrWithItsSeat(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		end     func(*pendingRig) error
		ageless bool
		gone    bool
	}{
		"a sweep within the day":                {end: sweepAfter(23 * time.Hour)},
		"a sweep past the day":                  {end: sweepAfter(25 * time.Hour), gone: true},
		"a sweep of one whose key gives no age": {end: sweepAfter(0), ageless: true, gone: true},
		"its seat removed":                      {end: func(r *pendingRig) error { return r.discard(r.t.Context(), "ana") }, gone: true},
		"another one removed":                   {end: func(r *pendingRig) error { return r.discard(r.t.Context(), "ben") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPendingRig(t)
			job := capturedOf(1, 10)
			job.MintedAt = r.now.Add(-48 * time.Hour)
			store := &unreadPendings{HarnessPendings: r.fleet, op: r.writes.OpID(job)}
			if !c.ageless {
				store.taken = r.now
			}
			r.store = store
			if err := c.end(r); err != nil || store.gone != c.gone {
				t.Errorf("it answered %v and removed the record: %v, want %v", err, store.gone, c.gone)
			}
		})
	}
}

// sweepAfter is one sweep, d after the rig's start.
func sweepAfter(d time.Duration) func(*pendingRig) error {
	return func(r *pendingRig) error {
		r.now = r.now.Add(d)
		_, err := r.sweep(r.t.Context())
		return err
	}
}

// A NEWER BUILD'S IS LEFT FOR IT, everything behind it waiting too, and so is
// one sealed under a key this node has not been given, which another may hold,
// and one a node's readers cannot read once applied. Mutation: drop any.
func TestWhatThisNodeCannotEndIsLeftWaiting(t *testing.T) {
	t.Parallel()
	for name, hold := range map[string]func(*pendingRig){
		"newer record": func(r *pendingRig) { r.store = newerPendings{r.fleet} },
		"key not here": func(r *pendingRig) { r.cipher = func() secrets.Cipher { return valueRing(r.t, "k2") } },
		"older reader": func(r *pendingRig) {
			r.writes.readers = func(context.Context, bool) harnessReaders { return harnessReaders{below: "node n2"} }
		},
		"readers unknown, past its ledger": func(r *pendingRig) {
			r.now = r.now.Add(statelog.MintHorizon + time.Hour)
			r.writes.readers = func(context.Context, bool) harnessReaders { return harnessReaders{unread: "node n2"} }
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
			// NEVER TAKEN FOR ONE NOBODY CAN READ, which goes after a day.
			r.now = r.now.Add(2 * harnessPendingUnread)
			if _, err := r.sweep(t.Context()); err == nil || len(r.log.ops) != 0 || len(r.heads()) != 1 {
				t.Errorf("a sweep two days on answered %v, told the log %v and left %d waiting, want why, nothing "+
					"and one", err, r.log.ops, len(r.heads()))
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

// WHAT NO LATER TRY WOULD LAND NEVER WAITS: a take the log refuses, or no message
// carries, is named on its run at once.
//
// Mutations, each red: file one of either.
func TestATakeRefusedForGoodNeverWaits(t *testing.T) {
	t.Parallel()
	for name, refuse := range map[string]error{
		"refused":   executordomain.ErrInvalid,
		"too large": &statelog.Unavailable{Reason: statelog.ReasonRecordTooLarge, Cause: queue.ErrTooLarge},
	} {
		r := newPendingRig(t)
		r.log.refuse = refuse
		left, as, waits := r.queued().ApplyMemory(t.Context(), r.run("t1"))
		if want := []executorkeep.LeftOut{{Path: "t1.md", Why: executorkeep.LeftUnapplied}}; as != "" || waits ||
			!slices.Equal(left.Files, want) || len(r.heads()) != 0 {
			t.Errorf("%s: it came to %+v, taken as %q, waiting %v with %d filed, want %v and nothing filed", name, left,
				as, waits, len(r.heads()), want)
		}
	}
}

// A TAKE OF STATE FILES ALONE WAITS AND SAYS SO, though none of them is named
// [executorkeep.LeftPending]. Mutation: say that a filed take does not wait.
func TestAWaitingTakeOfStateFilesSaysThatItWaits(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	r.log.err = errNoNodeServes
	c := r.run("t1")
	c.Changes[0].StateFile = true
	left, as, waits := r.queued().ApplyMemory(t.Context(), c)
	if !waits || as != executorkeep.TakeFinal || len(r.heads()) != 1 || len(left.Files) != 1 ||
		left.Files[0].Why != executorkeep.LeftStateFile {
		t.Errorf("it came to %+v, taken as %q, waiting %v with %d filed, want its state file named and it waiting",
			left, as, waits, len(r.heads()))
	}
}

// PAST ANY BOUND THE NEWEST IS THE ONE REFUSED, named on its run, and what
// waited still does: the seat's captures, the company's bytes, a queue the broker
// has no room for, and a size that could not be read.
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
		"company":  func(r *pendingRig) { r.store = weighedPendings{r.fleet, harnessPendingBound(1), nil} },
		"unread":   func(r *pendingRig) { r.store = weighedPendings{r.fleet, 0, errors.New("the store is silent")} },
		"no queue": func(r *pendingRig) { r.fleet.HoldHarnessPending(1) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPendingRig(t)
			r.log.err = errNoNodeServes
			r.take(r.run("t1"))
			full(r)
			before := r.heads()
			c := r.run("t2")
			left, as, _ := r.queued().ApplyMemory(t.Context(), c)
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

// A SEAT'S BYTES ARE BOUNDED WHATEVER THEIR NUMBER: the second capture whose
// body passes them is refused, a small one after it still fits, and another
// seat's is not counted. Mutation: bound the number alone.
func TestASeatsWaitingBytesAreBounded(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	// 3.2 MiB of text, 4.3 sealed: one record holds it and a seat's 8 MiB not two.
	const wide = 32 << 20 / 10
	file := func(handle, turn string, size int) error {
		c := capturedOf(1, size)
		c.Handle, c.Provenance.Turn, c.Launch, c.MintedAt = handle, turn, "l", r.now
		return r.file(t.Context(), r.writes.OpID(c), c)
	}
	if err := file("swe", "t1", wide); err != nil {
		t.Fatal(err)
	}
	if err := file("swe", "t2", wide); !errors.Is(err, errPendingRefused) {
		t.Errorf("a second wide capture answered %v, want that it may not wait", err)
	}
	if small, other := file("swe", "t3", 10), file("ben", "t4", wide); small != nil || other != nil {
		t.Errorf("a small one after it answered %v and another seat's %v, want both filed", small, other)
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
		if heads[i+1].ID.TakenAt.Equal(heads[i].ID.TakenAt) {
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

// A COPY MADE IS WRITTEN BEFORE THE NEXT IS TRIED, so one that fails costs none
// before it: the next drain copies the second alone. Mutation: write the record
// once every database is copied.
func TestACopyMadeOutlivesTheNextOnesFailure(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	c := r.run("t1")
	old := objstore.KeyAt(r.now)
	c.Changes = nil
	for _, path := range []string{"a.sqlite", "b.sqlite"} {
		c.Changes = append(c.Changes, executorkeep.FileChange{Path: path, Binary: true, Digest: strings.Repeat("a", 64),
			Size: 4, Object: &executorkeep.SealedObject{Object: objstore.Object{Key: old}, ContentKey: "k1"}})
	}
	if err := r.file(t.Context(), r.writes.OpID(c), c); err != nil {
		t.Fatal(err)
	}
	r.record(c, leftAs(c, executorkeep.LeftPending), executorkeep.TakeFinal)
	filed := r.heads()[0].FiledAt
	r.now = r.now.Add(harnessPendingRekey + time.Minute)
	r.seals.now = func() time.Time { return r.now }
	r.seals.silent = "b.sqlite"
	if err := r.drains(); err == nil || len(r.log.turns) != 0 {
		t.Fatalf("with one uncopied the drain answered %v and told the log %d times, want why and nothing", err,
			len(r.log.turns))
	}
	if at := r.heads()[0].FiledAt; !at.Equal(filed) {
		t.Errorf("written again it was filed at %v, want %v as before", at, filed)
	}
	dbs := r.heads()[0].Databases
	if len(dbs) != 2 || dbs[0].Object == old || dbs[1].Object != old {
		t.Fatalf("the record names %+v, want the first's copy and the second as it was", dbs)
	}
	r.seals.silent = ""
	if err := r.drains(); err != nil {
		t.Fatal(err)
	}
	if files := r.log.turns[0].Files; len(files) != 2 || files[0].Object.Object.Key != dbs[0].Object {
		t.Errorf("%+v was applied, want the copy made before under %s", files, dbs[0].Object)
	}
}

// WHAT A TAKE KEEPS TO FILE ITS CAPTURE GROWS WITH THE CAPTURE, up to the widest
// record's crossing of the slowest link, and leaves more than half of the six
// minutes a take has. Mutation: keep one figure for every capture.
func TestAFilingsTimeCoversItsBytes(t *testing.T) {
	t.Parallel()
	small, wide := harnessPendingFiling(capturedOf(1, 10)), harnessPendingFiling(capturedOf(4, 2<<20))
	if most := harnessPendingAsk + 5*objstore.MiBPace; small < harnessPendingAsk || small > 20*time.Second ||
		wide != most || most > 3*time.Minute {
		t.Errorf("filing keeps %s for ten bytes and %s for eight MiB, want little and %s", small, wide, most)
	}
}

// A BOOTED NODE'S LAUNCH IS GIVEN WHAT WAITED, applied over its own log before
// the set is read, and starts from the stored set where one behind it cannot be;
// the maintenance job then ends another seat's. Mutations, each red: read the
// set first; hand the launch nothing where the drain fails; gate the job shut.
func TestALaunchIsGivenWhatWaitedAndTheJobEndsTheRest(t *testing.T) {
	t.Parallel()
	e := bootDirectoryNode(t, nil)
	eventually(t, "every node to say it reads a seat's harness files", func() bool {
		return e.executorMediaRead(t.Context()).harness.reads
	})
	pending := harnessMemoryOf(e).(harnessMemoryWrites).pending
	file := func(p harnessPending, handle, turn string) {
		t.Helper()
		c := capturedOf(1, 10)
		c.Handle, c.Provenance.Turn, c.Launch, c.MintedAt = handle, turn, "l-"+turn, time.Now().UTC()
		c.Changes[0].Path = ".claude/projects/crewlet/memory/" + turn + ".md"
		if err := p.file(t.Context(), p.writes.OpID(c), c); err != nil {
			t.Fatal(err)
		}
	}
	elsewhere := *pending
	elsewhere.cipher = func() secrets.Cipher { return valueRing(t, "a-key-this-node-lacks") }
	file(*pending, "swe", "t1")
	file(elsewhere, "swe", "t2")
	file(*pending, "ben", "t3")
	waits := func() []string {
		t.Helper()
		heads, err := e.backends.Fleet.HarnessPendingHeads(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var turns []string
		for _, h := range heads {
			turns = append(turns, h.Turn)
		}
		slices.Sort(turns)
		return turns
	}
	mem := e.launchMemory(t.Context(), "swe", "claude-code", memoryWork{})
	if mem == nil || len(mem.Files) != 1 || mem.Files[0].Path != ".claude/projects/crewlet/memory/t1.md" {
		t.Fatalf("the launch is given %+v, want what waited", mem)
	}
	if got := waits(); !slices.Equal(got, []string{"t2", "t3"}) {
		t.Fatalf("%v wait after the launch, want the one it cannot read and the other seat's", got)
	}
	job := e.harnessPendingJobs()[0]
	if open, err := job.Gate(t.Context()); job.Scope != maintenance.Fleet || !open || err != nil {
		t.Fatalf("with two waiting the %s job's gate says %v, %v", job.Scope, open, err)
	}
	if gone, err := job.Run(t.Context(), time.Time{}, time.Time{}); gone != 1 || err == nil {
		t.Errorf("the job ended %d, %v, want ben's and why the other stays", gone, err)
	}
	if got := waits(); !slices.Equal(got, []string{"t2"}) {
		t.Errorf("%v wait after the job, want the one no key here opens", got)
	}
}

// A DATABASE WAITS BEHIND A WAITING CHANGE OF IT ONLY WHERE IT WAS MADE FROM THAT
// ONE'S COPY, and is applied after it. Made from any other, the stored one or an
// older waiting one, it would undo the newest, so it is named at once. The take's
// text waits either way.
//
// Mutations, each red: keep any; keep none; judge by the oldest waiting change;
// read no copy given as any.
func TestADatabaseWaitsBehindTheCopyItWasMadeFrom(t *testing.T) {
	t.Parallel()
	const at, gone = "db.sqlite", "" // gone is no copy: none given, or a removal
	for name, c := range map[string]struct {
		copies []string // what each run leaves, oldest first
		given  string   // what the last run was given
		named  bool
	}{
		"the waiting copy":            {copies: []string{"one", "two"}, given: "one"},
		"the stored copy":             {copies: []string{"one", "two"}, given: "stored", named: true},
		"no copy":                     {copies: []string{"one", "two"}, given: gone, named: true},
		"the newest waiting":          {copies: []string{"one", "two", "three"}, given: "two"},
		"an older waiting":            {copies: []string{"one", "two", "three"}, given: "one", named: true},
		"the waiting copy, removed":   {copies: []string{"one", gone}, given: "one"},
		"the stored copy, removed":    {copies: []string{"one", gone}, given: "stored", named: true},
		"none, after a removal":       {copies: []string{gone, "two"}, given: gone},
		"a copy, before its removal":  {copies: []string{gone, "two"}, given: "stored", named: true},
		"a copy older than a removal": {copies: []string{"one", gone, "three"}, given: "one", named: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPendingRig(t)
			r.log.err = errNoNodeServes
			given := "stored"
			for i, content := range c.copies {
				if i == len(c.copies)-1 {
					given = c.given
				}
				take := r.run(fmt.Sprintf("t%d", i))
				f := executorkeep.FileChange{Path: at, Binary: true}
				if given != gone {
					f.Base = &executorkeep.FileBase{Digest: executorkeep.FileDigest(given)}
				}
				if content != gone {
					f.Digest, f.Size = executorkeep.FileDigest(content), int64(len(content))
					take.Stores = map[string]*sandbox.HarnessStore{at: {Size: f.Size, Digest: f.Digest,
						Open: func(context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(content)), nil }}}
				}
				take.Changes = append(take.Changes, f)
				r.take(take)
				given = content
			}
			last := fmt.Sprintf("t%d", len(c.copies)-1)
			want := map[string]executorkeep.LeftOutReason{last + ".md": executorkeep.LeftPending, at: executorkeep.LeftPending}
			kept := c.copies
			if c.named {
				want[at], kept = executorkeep.LeftChangedMeanwhile, c.copies[:len(c.copies)-1]
			}
			if said := r.says(last); !maps.Equal(said, want) || len(r.heads()) != len(c.copies) {
				t.Errorf("the last run says %v and %d wait, want %v and %d", said, len(r.heads()), want, len(c.copies))
			}
			r.log.err, r.log.turns = nil, nil
			if err := r.drains(); err != nil {
				t.Fatal(err)
			}
			var got, digests []string
			for _, turn := range r.log.turns {
				for _, f := range turn.Files {
					if f.Path == at {
						got = append(got, f.Digest)
					}
				}
			}
			for _, content := range kept {
				if content != gone {
					content = executorkeep.FileDigest(content)
				}
				digests = append(digests, content)
			}
			if !slices.Equal(got, digests) {
				t.Errorf("the log was handed the copies %q, want %q in that order", got, digests)
			}
		})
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

// TWO SETS THAT USE UP A SWEEP NEVER KEEP IT FROM THE REST: the next starts with
// those none has come to. Mutation: start each with the oldest.
func TestTheNextSweepStartsWhereTheLastStopped(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	for i, handle := range []string{"ana", "ben", "cy"} {
		c := capturedOf(1, 10)
		c.Handle, c.Provenance.Turn, c.Launch, c.MintedAt = handle, "t-"+handle, "l", r.now.Add(time.Duration(i)*time.Second)
		if err := r.file(t.Context(), r.writes.OpID(c), c); err != nil {
			t.Fatal(err)
		}
	}
	r.log.err = errNoNodeServes
	for _, want := range [][]string{{"ana", "ben"}, {"cy", "ana", "ben"}, {"ana", "ben"}} {
		var tried []string
		ctx, spent := context.WithCancel(t.Context())
		r.log.before = func(turn executordomain.HarnessTurn) {
			if tried = append(tried, turn.Handle); len(tried) == 2 && len(want) == 2 {
				spent()
			}
		}
		_, _ = r.sweep(ctx)
		spent()
		if !slices.Equal(tried, want) {
			t.Fatalf("a sweep came to %v, want %v", tried, want)
		}
	}
}

// EVERY SET'S TURN COMES, HOWEVER MANY USE UP A SWEEP: with three that do and one
// filed after the second, each sweep comes to the two left longest, and a set
// that no longer waits is forgotten. Mutations: once each has had a turn, start
// with the oldest again; keep a set that went.
func TestEverySetsTurnComesHoweverManyUseUpASweep(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	file := func(handle string) {
		t.Helper()
		r.now = r.now.Add(time.Second)
		c := capturedOf(1, 10)
		c.Handle, c.Provenance.Turn, c.Launch, c.MintedAt = handle, "t-"+handle, "l", r.now
		if err := r.file(t.Context(), r.writes.OpID(c), c); err != nil {
			t.Fatal(err)
		}
	}
	for _, handle := range []string{"ana", "ben", "cy"} {
		file(handle)
	}
	r.log.err = errNoNodeServes
	for n, want := range [][]string{{"ana", "ben"}, {"cy", "ana"}, {"dee", "ben"}, {"ana", "cy"}, {"ben", "dee"},
		{"ana", "cy"}} {
		if n == 2 {
			file("dee")
		}
		var tried []string
		ctx, spent := context.WithCancel(t.Context())
		r.log.before = func(turn executordomain.HarnessTurn) {
			if tried = append(tried, turn.Handle); len(tried) == 2 {
				spent()
			}
		}
		_, _ = r.sweep(ctx)
		spent()
		if !slices.Equal(tried, want) {
			t.Fatalf("sweep %d came to %v, want %v", n+1, tried, want)
		}
	}
	if err := r.discard(t.Context(), "ana"); err != nil {
		t.Fatal(err)
	}
	if _, _ = r.sweep(t.Context()); len(r.swept.came) != 3 {
		t.Errorf("the sweeps remember %v, want the three sets that wait", r.swept.came)
	}
}

// A NODE THAT IS STOPPING COUNTS NOTHING: a sweep its stop ended asks the store no
// more, since the stop waits for the sweep and not for a listing beside it.
// Mutation: count on time of its own.
func TestAStoppedSweepAsksTheStoreNoMore(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	r.log.err = errNoNodeServes
	r.take(r.run("t1"))
	store := &countedPendings{HarnessPendings: r.fleet}
	r.store = store
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	r.log.before = func(executordomain.HarnessTurn) { stop(); store.after = true }
	if gone, err := r.sweep(ctx); gone != 0 || !errors.Is(err, errNoNodeServes) || store.listed != 0 {
		t.Errorf("a stopped sweep ended %d, %v and listed %d more times, want none, why it stopped and no more",
			gone, err, store.listed)
	}
}

// countedPendings counts the listings asked for once after is set.
type countedPendings struct {
	coord.HarnessPendings
	after  bool
	listed int
}

func (s *countedPendings) ListHarnessPending(ctx context.Context, handle string) (coord.HarnessPendingListing, error) {
	if s.after {
		s.listed++
	}
	return s.HarnessPendings.ListHarnessPending(ctx, handle)
}

// WHERE THE COMPANY KEEPS NO QUEUE A TAKE HAS ALL ITS TIME TO APPLY, none of it set
// aside for a filing that would be refused, and what no node applies is
// unapplied. A store that does not say may keep one, so there the time is set
// aside. Mutations: set it aside either way; take no answer for no queue.
func TestATakeSetsTimeAsideOnlyWhereAQueueIsKept(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		set   func(*pendingRig)
		aside bool
	}{
		"a queue":      {set: func(*pendingRig) {}, aside: true},
		"no queue":     {set: func(r *pendingRig) { r.fleet.HoldHarnessPending(0) }},
		"nothing said": {set: func(r *pendingRig) { r.store = silentPendings{r.fleet} }, aside: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPendingRig(t)
			c.set(r)
			r.log.err = errNoNodeServes
			ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
			defer cancel()
			whole, _ := ctx.Deadline()
			aside := false
			r.log.within = func(ctx context.Context) {
				by, _ := ctx.Deadline()
				aside = !by.Equal(whole)
			}
			left, _, waits := r.queued().ApplyMemory(ctx, r.run("t1"))
			if aside != c.aside || waits != c.aside {
				t.Errorf("time set aside %t and waiting %t, want both %t; left out %+v", aside, waits, c.aside, left.Files)
			}
			if !c.aside && (len(left.Files) != 1 || left.Files[0].Why != executorkeep.LeftUnapplied) {
				t.Errorf("with no queue it left out %+v, want its file unapplied", left.Files)
			}
		})
	}
}

// silentPendings does not say whether the company keeps a queue.
type silentPendings struct{ coord.HarnessPendings }

func (silentPendings) KeepsHarnessPending(context.Context) (bool, error) {
	return false, coord.ErrUnavailable
}

// AN ENTRY IS JUDGED BY WHAT WAS READ, NOT BY WHAT WAS LISTED: one another node
// wrote again meanwhile, under a key this node lacks, is left for a node that has
// it, and its run still says it waits. Mutation: judge the listing alone.
func TestAnEntryMovedToAnotherKeyMeanwhileIsLeftWaiting(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	r.log.err = errNoNodeServes
	r.take(r.run("t1"))
	r.log.err, r.log.ops = nil, nil
	r.store = &movedPendings{HarnessPendings: r.fleet, move: func() {
		peer := *r.harnessPending
		peer.store, peer.cipher = r.fleet, func() secrets.Cipher { return valueRing(t, "k2") }
		entry, _, err := r.fleet.HarnessPending(t.Context(), r.heads()[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		c, err := openPending(valueRing(t, "k1"), entry)
		if err != nil {
			t.Fatal(err)
		}
		if err = peer.rewrite(t.Context(), &entry, c); err != nil {
			t.Fatal(err)
		}
	}}
	if err := r.drains(); !errors.Is(err, errPendingNotHere) || len(r.log.ops) != 0 || len(r.heads()) != 1 {
		t.Errorf("the drain answered %v, told the log %v and left %d, want it not here, nothing and one", err,
			r.log.ops, len(r.heads()))
	}
	if said := r.says("t1"); said["t1.md"] != executorkeep.LeftPending {
		t.Errorf("its run says %v, want that it waits", said)
	}
}

// movedPendings runs move between a listing and the read of an entry.
type movedPendings struct {
	coord.HarnessPendings
	move func()
}

func (s *movedPendings) HarnessPending(ctx context.Context, id coord.HarnessPendingID) (coord.HarnessPending, bool,
	error) {

	s.move()
	return s.HarnessPendings.HarnessPending(ctx, id)
}

// A LATE CAPTURE IS OF WHEN THE STORE FIRST HELD IT, whatever the clock of the node
// that filed it said, a minute ahead or behind, and however often its record was
// written since: that instant is judged against the broker's. So is a dropped
// one's. Mutations, each red: hand on the queue's own instant, in an apply or in a
// drop; take the last write's.
func TestALateCaptureIsOfTheStoresInstant(t *testing.T) {
	t.Parallel()
	for name, off := range map[string]time.Duration{"ahead": time.Minute, "behind": -time.Minute} {
		for end, late := range map[string]time.Duration{"applied": 0, "dropped": statelog.MintHorizon + time.Hour} {
			t.Run(name+", "+end, func(t *testing.T) {
				t.Parallel()
				r := newPendingRig(t)
				stored := r.now
				r.fleet.Clock = func() time.Time { return stored }
				r.now = stored.Add(off)
				r.log.err = errNoNodeServes
				r.take(r.run("t1"))
				r.log.err, r.log.turns = nil, nil
				filed := r.heads()[0]
				if !filed.FiledAt.Equal(stored) || !filed.ID.TakenAt.Equal(r.now) {
					t.Fatalf("the premise: filed at %s and queued at %s, want the store's %s and the node's %s",
						filed.FiledAt, filed.ID.TakenAt, stored, r.now)
				}
				stored = stored.Add(time.Hour)
				entry, _, err := r.fleet.HarnessPending(t.Context(), filed.ID)
				if err != nil {
					t.Fatal(err)
				}
				if _, held, err := r.fleet.UpdateHarnessPending(t.Context(), entry); err != nil || !held {
					t.Fatalf("write it again = (%t, %v), want written", held, err)
				}
				r.now = r.now.Add(late)
				if err := r.drains(); err != nil || len(r.log.turns) != 1 {
					t.Fatalf("the drain answered %v and told the log %d turns, want one", err, len(r.log.turns))
				}
				if turn := r.log.turns[0]; !turn.FiledAt.Equal(filed.FiledAt) || (len(turn.Files) == 0) != (late > 0) {
					t.Errorf("the log was told %+v filed at %s, want %s", turn, turn.FiledAt, filed.FiledAt)
				}
			})
		}
	}
}

// AN UPGRADE HOLDS BACK WHAT WAITED, NOT WHAT A JOB ENDS WITH: beside a node that
// reads no late record a take still lands as its job ends, and no sweep tells the
// log of one that waits; the first sweep after it applies every one in the order
// taken, with no launch or take of the seat between. Mutations, each red: ask the
// late gate of every take; ask the ordinary one of a drain; apply the newest first.
func TestAnUpgradeHoldsBackOnlyWhatWaited(t *testing.T) {
	t.Parallel()
	r := newPendingRig(t)
	older := true
	r.writes.readers = func(_ context.Context, late bool) harnessReaders {
		if older && late {
			return harnessReaders{below: "node n2"}
		}
		return harnessReaders{reads: true}
	}
	r.take(r.run("t0"))
	if len(r.log.turns) != 1 || !r.log.turns[0].FiledAt.IsZero() || len(r.heads()) != 0 {
		t.Fatalf("beside an older node a take told the log %+v and left %d waiting, want it applied as its job ends",
			r.log.turns, len(r.heads()))
	}
	turns := []string{"t1", "t2", "t3"}
	r.log.err = errNoNodeServes
	for _, turn := range turns {
		r.now = r.now.Add(time.Minute)
		r.take(r.run(turn))
	}
	r.log.err, r.log.turns = nil, nil
	for range 2 {
		r.now = r.now.Add(15 * time.Minute)
		if gone, err := r.sweep(t.Context()); gone != 0 || err == nil || len(r.log.turns) != 0 {
			t.Fatalf("beside an older node a sweep ended %d, %v and told the log %d turns, want none and why", gone, err,
				len(r.log.turns))
		}
	}
	// NOR DOES IT DROP ONE past the operation ledger's horizon: an end is a late
	// record too, which the older node could not read.
	now := r.now
	r.now = r.now.Add(statelog.MintHorizon + time.Hour)
	if err := r.drains(); err == nil || len(r.log.turns) != 0 || len(r.heads()) != 3 {
		t.Fatalf("beside an older node a drain past the horizon said %v, told the log %d turns and left %d, want why, "+
			"none and three", err, len(r.log.turns), len(r.heads()))
	}
	r.now, older = now, false
	gone, err := r.sweep(t.Context())
	var landed []string
	for _, turn := range r.log.turns {
		landed = append(landed, turn.Provenance.Turn)
	}
	if gone != 3 || err != nil || !slices.Equal(landed, turns) || len(r.heads()) != 0 {
		t.Errorf("the sweep after it ended %d, %v, applying %v and leaving %d; want all three in order", gone, err,
			landed, len(r.heads()))
	}
	for _, turn := range turns {
		if said := r.says(turn); len(said) != 0 {
			t.Errorf("run %s says %v, want nothing left out", turn, said)
		}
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
	s := sampleOf(coord.HarnessPendingListing{Heads: []coord.HarnessPendingHead{head("ana", 3, 10),
		head("ben", 1, coord.MaxHarnessPendingSeatBytes/2), head("ana", 2, 10)}})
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

// THE COMPANY'S BOUND FOLLOWS ITS SEATS, never past a record under the queue's
// own ceiling. Mutation: let it reach the ceiling.
func TestTheCompanysBoundFollowsItsSeats(t *testing.T) {
	t.Parallel()
	for seats, want := range map[int]int64{1: 64 << 20, 50: 50 * harnessPendingSeatShare, 1000: 251 << 20} {
		if got := harnessPendingBound(seats); got != want {
			t.Errorf("the bound of %d seats is %d, want %d", seats, got, want)
		}
	}
}
