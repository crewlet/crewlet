package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A SEAT'S HARNESS MEMORY TRAVELS WITH IT (ADR-0211): a launch reads the seat's
// stored set for its harness and hands it to the box ([Engine.launchMemory]),
// and a take's final point applies what the run changed ([harnessMemoryWrites]),
// both through the estate router, so a seats-only node carries its seats'
// memory as a data node does. The sandbox's harnessmemory.go has the rest.

// harnessLogReads is the executor log's read a launch restores a seat's
// memory from: the estate router's.
type harnessLogReads interface {
	HarnessSet(ctx context.Context, handle, harness string,
		fresh statelog.Freshness) (executordomain.HarnessRead, error)
	HarnessInstants(ctx context.Context, handle, harness string,
		fresh statelog.Freshness) (executordomain.HarnessInstants, error)
}

// harnessLogWrites is the executor log's write a take applies a seat's
// memory through: the estate router's.
type harnessLogWrites interface {
	ApplyHarnessTurn(ctx context.Context, c executordomain.Call,
		t executordomain.HarnessTurn) (executordomain.HarnessResult, error)
}

// harnessObjects is the session store a file the request has no room for is
// sealed into, and a stored file kept in an object opened from.
type harnessObjects interface {
	PutHarnessFile(ctx context.Context, handle, harness, path, content string) (executorkeep.SealedObject, error)
	OpenHarnessFile(ctx context.Context, f executordomain.HarnessFile) (string, error)
	PutHarnessStore(ctx context.Context, handle, harness, path string, r io.Reader, size int64,
		digest string) (executorkeep.SealedObject, error)
	OpenHarnessStore(ctx context.Context, f executordomain.HarnessFile) (io.ReadCloser, error)
	HoldsHarnessObject(ctx context.Context, key objstore.Key) (bool, error)
	HarnessFileSealed(size int64) (contentKey string, sealed int64)
}

// launchMemory is the seat's stored memory for harness, as its launch hands
// it to the box, or nil where the launch carries none: a harness whose memory
// is not carried, an engine with no router, or a set not read whole. NIL, NOT
// EMPTY, on a failed read: the box then keeps what it holds and its take
// applies nothing, where an empty restore would hand the run no memory and
// its take every file as new.
//
// Laid for work: an index in its order ([orderedFor]), and what the run's brief
// says of that.
func (e *Engine) launchMemory(ctx context.Context, handle, harness string, work memoryWork) *sandbox.HarnessMemory {
	if !executor.CarriesMemory(harness) || e.router == nil {
		return nil
	}
	// WHAT WAITS IS APPLIED FIRST, so the run is given what the seat's last turns
	// saved. What still cannot be is not waited for past [harnessPendingWait]: the
	// run starts from the stored set with what of it opens laid over.
	laying := harnessLaying{}
	if writes, ok := harnessMemoryOf(e).(harnessMemoryWrites); ok && writes.pending != nil {
		laying = writes.pending.beforeLaunch(ctx, handle, harness)
	}
	store, err := e.ExecutorSessions()
	var objects harnessObjects
	if err == nil && store != nil {
		objects = store
	}
	mem, err := laying.memory(ctx, e.router.ExecutorReads(), objects, handle, harness, work)
	if err != nil {
		log.WarnContext(ctx, "harness_memory_not_restored", "seat", handle, "harness", harness,
			"detail", err.Error())
		return nil
	}
	return mem
}

// readSet reads handle's whole set for harness.
func readSet(ctx context.Context, reads harnessLogReads, handle, harness string) (executordomain.HarnessSet, error) {
	// LINEARIZABLE: the seat's previous turn applied its take just before
	// this launch, and a lagging copy would restore the memory without it,
	// whose next take then merges against a base the store has moved past.
	read, err := reads.HarnessSet(ctx, handle, harness, statelog.Freshness{Level: statelog.ReadLinearizable})
	switch {
	case err != nil:
		return executordomain.HarnessSet{}, fmt.Errorf("reading the seat's harness set: %w", err)
	case !read.Complete:
		return executordomain.HarnessSet{}, errors.New("the seat's harness set may hold a record this build cannot read")
	}
	return read.Set, nil
}

// openMemory is set as a launch hands it to its box, each file's content opened, a
// store's only as the box is written.
func openMemory(ctx context.Context, objects harnessObjects, set executordomain.HarnessSet,
	work memoryWork) (*sandbox.HarnessMemory, error) {

	var err error
	mem := &sandbox.HarnessMemory{Files: make([]sandbox.HarnessMemoryFile, 0, len(set.Files))}
	for _, f := range set.Files {
		content := f.Content
		if !f.Inline {
			if objects == nil {
				return nil, fmt.Errorf("%q is kept in an object and this node opens none: %w", f.Path,
					executordomain.ErrNoObjects)
			}
			if f.Binary {
				mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: f.Path,
					Store: &sandbox.HarnessStore{Size: f.Size, Digest: f.Digest,
						Open: func(ctx context.Context) (io.ReadCloser, error) {
							return objects.OpenHarnessStore(ctx, f)
						}}})
				continue
			}
			if content, err = objects.OpenHarnessFile(ctx, f); err != nil {
				return nil, fmt.Errorf("opening %q: %w", f.Path, err)
			}
		}
		mem.Files = append(mem.Files, sandbox.HarnessMemoryFile{Path: f.Path, Content: content,
			Executable: f.Executable})
	}
	orderedFor(ctx, work, set, mem)
	return mem, nil
}

// memoryAuthors is who woke turn, as its memory's provenance names them: a
// sender the chart holds by their seat, anyone else outside the company.
func memoryAuthors(turn *turnctx.Turn) []provenance.Author {
	if turn == nil {
		return nil
	}
	out := make([]provenance.Author, 0, len(turn.Senders))
	for _, s := range turn.Senders {
		if s.Handle != "" && iam.ValidSeatHandle(s.Handle) && turn.Org != nil && turn.Org.SeatByHandle(s.Handle) != nil {
			out = append(out, provenance.Author{Kind: iam.ActorHuman, Seat: s.Handle})
			continue
		}
		out = append(out, provenance.Author{Kind: iam.ActorHuman})
	}
	return out
}

// harnessRequestBytes is what a routed apply may weigh with its inline
// content: the queue's payload bound less [harnessRequestHeadroom].
const harnessRequestBytes = queue.MaxPayloadBytes - harnessRequestHeadroom

// harnessRequestHeadroom is the room a routed apply leaves under the queue's
// payload bound for the router's envelope (its signature, the caller, the
// operation's name and id), which weighs a few KiB: 64 KiB leaves it many
// times over without sealing a file the request had room for.
const harnessRequestHeadroom = 64 << 10

// harnessObjectRefBytes is what one sealed file's reference may add to a
// request, counted for every change before any is sealed: an object's key,
// size and digest and its content key encode in a few hundred bytes, and a
// KiB holds the widest each bound allows.
const harnessObjectRefBytes = 1 << 10

// harnessMemoryWrites applies a take of a seat's memory ([sandbox.MemoryWrites]).
type harnessMemoryWrites struct {
	log     harnessLogWrites
	objects func() (harnessObjects, error)

	// readers is whether every node applying the executor log reads a
	// record of a seat's harness files (executordomain.HarnessRecordNeeds), or
	// a late one's (executordomain.HarnessLateRecordNeeds): yes, below, or not
	// known.
	readers func(ctx context.Context, late bool) harnessReaders

	// rebases records the instant an apply is minted at past the operation
	// ledger's horizon, judged at now, this node's clock.
	rebases func() rebaseStore
	now     func() time.Time

	// pending is where a final take no node applied waits, nil on a node with
	// no coordination store, whose takes are then applied at once or not at all.
	pending *harnessPending
}

var _ sandbox.MemoryWrites = harnessMemoryWrites{}

// harnessMemoryOf is the sandbox's memory writes over the engine's router, or
// nil on an engine built without one, whose takes then apply nothing.
func harnessMemoryOf(e *Engine) sandbox.MemoryWrites {
	if e.router == nil {
		return nil
	}
	writes := harnessMemoryWrites{log: e.router.ExecutorWrites(), rebases: e.rebases, now: time.Now,
		objects: func() (harnessObjects, error) {
			store, err := e.ExecutorSessions()
			if err != nil || store == nil {
				return nil, cmp.Or(err, executordomain.ErrNoObjects)
			}
			return store, nil
		},
		readers: func(ctx context.Context, late bool) harnessReaders {
			answer := e.executorMediaRead(ctx)
			readers := answer.harness
			if late {
				readers = answer.late
			}
			if !readers.reads && readers.below == "" {
				// A GATE THAT COULD NOT READ THE READERS AT ALL says why on the
				// media's answer, never the harness's.
				readers.unread = cmp.Or(readers.unread, answer.unread)
			}
			return readers
		}}
	if e.backends != nil && e.backends.Fleet != nil {
		writes.pending = &harnessPending{store: e.backends.Fleet, cipher: e.Cipher, writes: writes,
			runs:   sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime),
			seats:  func() int { return seatCount(e.Company()) },
			filing: &e.harnessFiling, swept: &e.harnessSwept,
			nodes: e.liveHarnessReads, orphans: &e.harnessOrphans, turned: &e.harnessTurned}
	}
	return writes
}

// MintedAt is started, or the instant recorded for the job past the operation
// ledger's horizon ([rebasedAt]), under a seed of the apply's own: a turn's
// other writes rebase apart from its launches', each of which began later.
func (w harnessMemoryWrites) MintedAt(ctx context.Context, turn, launch string,
	started time.Time) (time.Time, error) {

	return rebasedAt(ctx, w.rebases(), "executor-harness-apply:"+turn+":"+launch, started, w.now())
}

// OpID is c's operation ([executordomain.HarnessApplyOpID]).
func (w harnessMemoryWrites) OpID(c sandbox.MemoryCapture) string {
	return executordomain.HarnessApplyOpID(c.MintedAt, c.Handle, c.Harness, c.Provenance.Turn, c.Launch, c.State)
}

// ApplyMemory applies c onto the executor log under the one operation its launch
// and state derive, so a box read again applies once, and answers what was not
// kept. A final take's changes that no node applied WAIT ([harnessPending.file]),
// each named [executorkeep.LeftPending], and are taken all the same; so do those
// of a take whose seat has an earlier one still waiting, and a take that changed
// nothing, whose word clears an earlier read's on the log. One that may not wait,
// or that no later try would land, is named [executorkeep.LeftUnapplied].
//
// THE STORES ARE SEALED FIRST: the disk copy a take reads them from goes as it
// ends, and an entry names them by their objects. A take that is not the job's
// final one never waits, and yields to it: where the final take's operation is
// on the log, nothing of c is applied and c reads as that take.
func (w harnessMemoryWrites) ApplyMemory(ctx context.Context, c sandbox.MemoryCapture) (executorkeep.LeftOuts,
	executorkeep.TakeState, bool) {

	unapplied := func(err error) (executorkeep.LeftOuts, executorkeep.TakeState, bool) {
		log.WarnContext(ctx, "harness_memory_unapplied", "seat", c.Handle, "harness", c.Harness,
			"files", len(c.Changes), "detail", err.Error())
		return leftAs(c, executorkeep.LeftUnapplied), "", false
	}
	waits := w.pending != nil && c.State == executorkeep.TakeFinal && w.pending.kept(ctx)
	applying, cancel := ctx, context.CancelFunc(func() {})
	if waits {
		applying, cancel = withoutLast(ctx, harnessPendingFiling(c))
	}
	defer cancel()
	var ahead []coord.HarnessPendingHead
	var behind error
	if waits {
		ahead, behind = w.pending.before(applying, c)
	}
	// NEVER ON THE TIME KEPT TO APPLY THE REST, OR TO MAKE ITS ROOM TO WAIT, which a
	// slow store would cost c with its database: a write's, or half of what is left
	// where that is less, so a prompt store is still asked.
	keep := harnessPendingWrite
	if by, ok := applying.Deadline(); ok {
		keep = min(keep, time.Until(by)/2)
	}
	sealing, sealed := withoutLast(applying, keep)
	c = w.sealStores(sealing, c, ahead)
	sealed()
	if behind == nil {
		res, err := w.apply(applying, c, time.Time{})
		switch {
		case err == nil && res.Yielded:
			return res.LeftOut, executorkeep.TakeFinal, false
		case err == nil:
			return res.LeftOut, c.State, false
		case !waits, errors.Is(err, executordomain.ErrInvalid), errors.Is(err, queue.ErrTooLarge):
			return unapplied(err)
		}
		behind = err
	}
	// ROOM IS MADE ONLY WHERE WHAT IS AHEAD DOES NOT OPEN HERE: the drain has then
	// found every node reading what an end writes ([harnessPending.attempt]). Each
	// round ends one at least, or is the last.
	err := w.pending.file(ctx, w.OpID(c), c)
	for errors.Is(behind, errPendingNotHere) {
		full, ok := errors.AsType[*pendingFull](err)
		if !ok {
			break
		}
		if made := w.pending.makeRoom(applying, c, full); made != nil {
			err = fmt.Errorf("%w, and no room was made: %w", err, made)
			break
		}
		err = w.pending.file(ctx, w.OpID(c), c)
	}
	if err != nil {
		return unapplied(fmt.Errorf("%w; it does not wait either: %w", behind, err))
	}
	log.InfoContext(ctx, "harness_memory_waits", "seat", c.Handle, "harness", c.Harness,
		"files", len(c.Changes), "detail", behind.Error())
	return leftAs(c, executorkeep.LeftPending), c.State, true
}

// withoutLast is ctx ended keep before its own deadline, so what follows it has
// that long.
func withoutLast(ctx context.Context, keep time.Duration) (context.Context, context.CancelFunc) {
	if by, ok := ctx.Deadline(); ok {
		return context.WithDeadline(ctx, by.Add(-keep))
	}
	return context.WithCancel(ctx)
}

// apply is one attempt at c, each store of it sealed already: once every node
// applying the log reads its record, each file the request has no room for
// sealed first. FiledAt is when c was filed to wait, zero where it did not.
// AN ERROR IS NOTHING KNOWN TO BE ON THE LOG, an outcome it did not say among
// them.
func (w harnessMemoryWrites) apply(ctx context.Context, c sandbox.MemoryCapture, filedAt time.Time) (
	executordomain.HarnessResult, error) {

	if readers := w.readers(ctx, !filedAt.IsZero()); !readers.reads {
		return executordomain.HarnessResult{}, fmt.Errorf("not every node applying the executor log is known "+
			"to read a seat's harness files: %s", cmp.Or(readers.below, readers.unread))
	}
	changes, err := w.fit(ctx, c)
	if err != nil {
		return executordomain.HarnessResult{}, err
	}
	turn := harnessTurnOf(c, changes, filedAt)
	if c.State != executorkeep.TakeFinal {
		final := c
		final.State = executorkeep.TakeFinal
		turn.Unless = w.OpID(final)
	}
	res, err := w.log.ApplyHarnessTurn(ctx, executordomain.Call{By: sandboxAuthor, OpID: w.OpID(c)}, turn)
	switch {
	case errors.As(err, new(*estate.ErrUnknownKeys)):
		return res, fmt.Errorf("a data node refused the apply's shape: %w", err)
	case err != nil:
		return res, fmt.Errorf("the apply failed: %w", err)
	case res.Outcome == statelog.OutcomeUnknown:
		return res, errors.New("the executor log did not say whether the apply landed")
	}
	return res, nil
}

// harnessTurnOf is c with changes for its own, filed at filedAt, as the log's writer
// is asked to apply it.
func harnessTurnOf(c sandbox.MemoryCapture, changes []executorkeep.FileChange, filedAt time.Time) executordomain.HarnessTurn {
	return executordomain.HarnessTurn{Handle: c.Handle, Harness: c.Harness, Provenance: c.Provenance,
		Files: changes, LeftOut: c.LeftOut, Beside: c.Beside, Together: c.Together, FiledAt: filedAt}
}

// sealStores is c with each store it changed sealed into its object. One that
// cannot be is left out as [executorkeep.LeftNoRoom], since a store without its
// object would read as one the run removed. One whose path a capture among ahead
// still changes is kept where it was made from the newest of those, which its
// launch laid ([madeFrom]), and else left out as [executorkeep.LeftChangedMeanwhile]:
// kept whole, it was made on a copy that one replaces. What means nothing without
// it goes on, and is judged where the set is ([executordomain.HarnessTurn]'s
// Together). Beside then holds the base of each left out, the copy the box was
// given and so no other's change.
func (w harnessMemoryWrites) sealStores(ctx context.Context, c sandbox.MemoryCapture,
	ahead []coord.HarnessPendingHead) sandbox.MemoryCapture {

	if !slices.ContainsFunc(c.Changes, func(f executorkeep.FileChange) bool { return f.Binary }) {
		return c
	}
	newest := map[string]coord.HarnessPendingDatabase{} // by path; ahead is oldest first
	for _, h := range ahead {
		for _, d := range h.Databases {
			newest[d.Path] = d
		}
	}
	replaced := func(f executorkeep.FileChange) bool {
		d, waits := newest[f.Path]
		return waits && !madeFrom(f.Base, d)
	}
	objects, objectsErr := w.objects()
	given := maps.Clone(c.Beside)
	// A COPY of what was left out: the caller's own is still its own.
	left := executorkeep.LeftOuts{}
	left.Join(c.LeftOut)
	kept := make([]executorkeep.FileChange, 0, len(c.Changes))
	leave := func(f executorkeep.FileChange, why executorkeep.LeftOutReason) {
		sandbox.LeaveOut(&left, f, why, c.Together)
		if f.Base != nil && given != nil {
			given[f.Path] = f.Base.Digest
		}
	}
	for _, f := range c.Changes {
		switch {
		case f.Binary && replaced(f):
			leave(f, executorkeep.LeftChangedMeanwhile)
			continue
		case f.Binary && f.Digest != "" && f.Object == nil:
			obj, err := sealStore(ctx, objects, objectsErr, c, f)
			if err != nil {
				log.WarnContext(ctx, "harness_memory_file_unsealed", "seat", c.Handle, "path", f.Path,
					"bytes", f.Size, "detail", err.Error())
				leave(f, executorkeep.LeftNoRoom)
				continue
			}
			f.Object = &obj
		}
		kept = append(kept, f)
	}
	c.Changes, c.LeftOut, c.Beside = kept, left, executorkeep.StillBeside(given, kept, c.Together)
	return c
}

// madeFrom reports whether base, what a run was given of a database, is what the
// waiting change d leaves of it: its copy, or none where d removes it.
func madeFrom(base *executorkeep.FileBase, d coord.HarnessPendingDatabase) bool {
	if base == nil {
		return d.Removed
	}
	return base.Digest == d.Digest // none where d removes it, which no base's is
}

// fit is c's changes as the request carries them: inline, smallest first,
// while the encoded request stays within [harnessRequestBytes] and each within
// [executordomain.HarnessInlineMaxBytes], every other one sealed into its
// object. A file that cannot be sealed fails the attempt, never the file: c
// waits whole, and is sealed afresh by the next.
func (w harnessMemoryWrites) fit(ctx context.Context, c sandbox.MemoryCapture) ([]executorkeep.FileChange, error) {
	changes := slices.Clone(c.Changes)
	bare := make([]executorkeep.FileChange, len(changes))
	for i, f := range changes {
		f.Captured = nil
		bare[i] = f
	}
	raw, err := json.Marshal(executordomain.HarnessTurn{Handle: c.Handle, Harness: c.Harness,
		Provenance: c.Provenance, Files: bare, LeftOut: c.LeftOut, Beside: c.Beside, Together: c.Together})
	if err != nil {
		return nil, fmt.Errorf("measuring the turn's harness memory request: %w", err)
	}
	weight := len(raw) + len(changes)*harnessObjectRefBytes
	order := make([]int, 0, len(changes))
	for i, f := range changes {
		if f.Captured != nil {
			order = append(order, i)
		}
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(changes[a].Size, changes[b].Size) })
	var objects harnessObjects
	for _, i := range order {
		f := changes[i]
		encoded, _ := json.Marshal(*f.Captured)
		if f.Size <= executordomain.HarnessInlineMaxBytes && weight+len(encoded) <= harnessRequestBytes {
			weight += len(encoded)
			continue
		}
		if objects == nil {
			if objects, err = w.objects(); err != nil {
				return nil, fmt.Errorf("sealing %q: %w", f.Path, err)
			}
		}
		obj, err := objects.PutHarnessFile(ctx, c.Handle, c.Harness, f.Path, *f.Captured)
		if err != nil {
			return nil, fmt.Errorf("sealing %q: %w", f.Path, err)
		}
		changes[i].Captured, changes[i].Object = nil, &obj
	}
	return changes, nil
}

// sealStore seals the store change f of c keeps into an object of objects,
// unless objectsErr says there is none.
func sealStore(ctx context.Context, objects harnessObjects, objectsErr error, c sandbox.MemoryCapture,
	f executorkeep.FileChange) (executorkeep.SealedObject, error) {
	store := c.Stores[f.Path]
	switch {
	case objectsErr != nil:
		return executorkeep.SealedObject{}, objectsErr
	case store == nil:
		return executorkeep.SealedObject{}, errors.New("the take names a store it hands no content of")
	}
	body, err := store.Open(ctx)
	if err != nil {
		return executorkeep.SealedObject{}, err
	}
	defer func() { _ = body.Close() }()
	return objects.PutHarnessStore(ctx, c.Handle, c.Harness, f.Path, body, store.Size, store.Digest)
}
