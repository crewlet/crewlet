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
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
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
}

// launchMemory is the seat's stored memory for harness, as its launch hands
// it to the box, or nil where the launch carries none: a harness whose memory
// is not carried, an engine with no router, or a set not read whole. NIL, NOT
// EMPTY, on a failed read: the box then keeps what it holds and its take
// applies nothing, where an empty restore would hand the run no memory and
// its take every file as new.
func (e *Engine) launchMemory(ctx context.Context, handle, harness string) *sandbox.HarnessMemory {
	if !executor.CarriesMemory(harness) || e.router == nil {
		return nil
	}
	store, err := e.ExecutorSessions()
	var objects harnessObjects
	if err == nil && store != nil {
		objects = store
	}
	mem, err := readMemory(ctx, e.router.ExecutorReads(), objects, handle, harness)
	if err != nil {
		log.WarnContext(ctx, "harness_memory_not_restored", "seat", handle, "harness", harness,
			"detail", err.Error())
		return nil
	}
	return mem
}

// readMemory reads handle's whole set for harness, each file's content opened,
// a store's only as the box is written.
func readMemory(ctx context.Context, reads harnessLogReads, objects harnessObjects, handle,
	harness string) (*sandbox.HarnessMemory, error) {
	// LINEARIZABLE: the seat's previous turn applied its take just before
	// this launch, and a lagging copy would restore the memory without it,
	// whose next take then merges against a base the store has moved past.
	read, err := reads.HarnessSet(ctx, handle, harness, statelog.Freshness{Level: statelog.ReadLinearizable})
	switch {
	case err != nil:
		return nil, fmt.Errorf("reading the seat's harness set: %w", err)
	case !read.Complete:
		return nil, errors.New("the seat's harness set may hold a record this build cannot read")
	}
	mem := &sandbox.HarnessMemory{Files: make([]sandbox.HarnessMemoryFile, 0, len(read.Set.Files))}
	for _, f := range read.Set.Files {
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
	// record of a seat's harness files (executordomain.HarnessRecordVersion):
	// yes, below, or not known.
	readers func(ctx context.Context) harnessReaders

	// rebases records the instant an apply is minted at past the operation
	// ledger's horizon, judged at now, this node's clock.
	rebases func() rebaseStore
	now     func() time.Time
}

var _ sandbox.MemoryWrites = harnessMemoryWrites{}

// harnessMemoryOf is the sandbox's memory writes over the engine's router, or
// nil on an engine built without one, whose takes then apply nothing.
func harnessMemoryOf(e *Engine) sandbox.MemoryWrites {
	if e.router == nil {
		return nil
	}
	return harnessMemoryWrites{log: e.router.ExecutorWrites(), rebases: e.rebases, now: time.Now,
		objects: func() (harnessObjects, error) {
			store, err := e.ExecutorSessions()
			if err != nil || store == nil {
				return nil, cmp.Or(err, executordomain.ErrNoObjects)
			}
			return store, nil
		},
		readers: func(ctx context.Context) harnessReaders {
			answer := e.executorMediaRead(ctx)
			if !answer.harness.reads && answer.harness.below == "" {
				// A GATE THAT COULD NOT READ THE READERS AT ALL says why on the
				// media's answer, never the harness's.
				answer.harness.unread = cmp.Or(answer.harness.unread, answer.unread)
			}
			return answer.harness
		}}
}

// MintedAt is started, or the instant recorded for the job past the operation
// ledger's horizon ([rebasedAt]), under a seed of the apply's own: a turn's
// other writes rebase apart from its launches', each of which began later.
func (w harnessMemoryWrites) MintedAt(ctx context.Context, turn, launch string,
	started time.Time) (time.Time, error) {

	return rebasedAt(ctx, w.rebases(), "executor-harness-apply:"+turn+":"+launch, started, w.now())
}

// ApplyMemory applies c onto the executor log: once every node applying it
// reads a record of harness files, with each file the request has no room
// for sealed first, under the one operation c's launch and state derive, so a
// box read again applies once. Applied nowhere, never waited for: every file is
// named [executorkeep.LeftUnapplied] where a reader is below, a data node
// refuses the request's shape (an older build mid-roll,
// [estate.ErrUnknownKeys]), or the apply failed or its outcome is not known,
// and [executorkeep.LeftReadersUnknown] where the readers could not be read.
//
// A take that is not the job's final one yields to it: where the final take's
// operation is on the log, nothing of c is applied and c reads as that take.
func (w harnessMemoryWrites) ApplyMemory(ctx context.Context, c sandbox.MemoryCapture) (executorkeep.LeftOuts,
	executorkeep.TakeState) {

	nowhere := func(why executorkeep.LeftOutReason) (executorkeep.LeftOuts, executorkeep.TakeState) {
		var left executorkeep.LeftOuts
		for _, f := range c.Changes {
			sandbox.LeaveOut(&left, f, why)
		}
		left.Join(c.LeftOut)
		return left, ""
	}
	unapplied := func(detail string) (executorkeep.LeftOuts, executorkeep.TakeState) {
		log.WarnContext(ctx, "harness_memory_unapplied", "seat", c.Handle, "harness", c.Harness,
			"files", len(c.Changes), "detail", detail)
		return nowhere(executorkeep.LeftUnapplied)
	}
	switch readers := w.readers(ctx); {
	case readers.below != "":
		return unapplied("a node applying the executor log reads short of a seat's harness files: " + readers.below)
	case !readers.reads:
		log.WarnContext(ctx, "harness_memory_readers_unknown", "seat", c.Handle, "harness", c.Harness,
			"files", len(c.Changes), "detail", "which record version every node applying the executor log "+
				"reads could not be read: "+readers.unread)
		return nowhere(executorkeep.LeftReadersUnknown)
	}
	changes, beside, left, err := w.fit(ctx, c)
	if err != nil {
		return unapplied(err.Error())
	}
	turn := executordomain.HarnessTurn{Handle: c.Handle, Harness: c.Harness, Provenance: c.Provenance,
		Files: changes, LeftOut: left, Beside: beside}
	idOf := func(state executorkeep.TakeState) string {
		return executordomain.HarnessApplyOpID(c.MintedAt, c.Handle, c.Harness, c.Provenance.Turn, c.Launch, state)
	}
	opID := idOf(c.State)
	if c.State != executorkeep.TakeFinal {
		turn.Unless = idOf(executorkeep.TakeFinal)
	}
	res, err := w.log.ApplyHarnessTurn(ctx, executordomain.Call{By: sandboxAuthor, OpID: opID}, turn)
	switch unknown := new(*estate.ErrUnknownKeys); {
	case errors.As(err, unknown):
		return unapplied("a data node refused the apply's shape: " + err.Error())
	case err != nil:
		return unapplied("the apply failed: " + err.Error())
	case res.Outcome == statelog.OutcomeUnknown:
		return unapplied("the executor log did not say whether the apply landed")
	case res.Yielded:
		return res.LeftOut, executorkeep.TakeFinal
	}
	return res.LeftOut, c.State
}

// fit is c's changes as the request carries them: inline, smallest first,
// while the encoded request stays within [harnessRequestBytes] and each
// within [executordomain.HarnessInlineMaxBytes]; every other one, and every
// store, sealed into its object first. A file that cannot be sealed is named
// [executorkeep.LeftNoRoom]: a store left without its object would read as
// one the run removed. Beside is c's for the changes still carried, a dropped
// one's base among it: the box was given that copy, so it is no other's change.
// Where c's Together cannot be sealed nothing is kept.
func (w harnessMemoryWrites) fit(ctx context.Context, c sandbox.MemoryCapture) (
	kept []executorkeep.FileChange, beside map[string]string, left executorkeep.LeftOuts, err error) {
	changes := slices.Clone(c.Changes)
	left = c.LeftOut
	bare := make([]executorkeep.FileChange, len(changes))
	for i, f := range changes {
		f.Captured = nil
		bare[i] = f
	}
	raw, err := json.Marshal(executordomain.HarnessTurn{Handle: c.Handle, Harness: c.Harness,
		Provenance: c.Provenance, Files: bare, LeftOut: left, Beside: c.Beside})
	if err != nil {
		return nil, nil, left, fmt.Errorf("measuring the turn's harness memory request: %w", err)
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
	var objectsErr error
	dropped := map[int]bool{}
	for i, f := range changes {
		if !f.Binary || f.Digest == "" {
			continue
		}
		if objects == nil && objectsErr == nil {
			objects, objectsErr = w.objects()
		}
		obj, err := sealStore(ctx, objects, objectsErr, c, f)
		if err != nil {
			log.WarnContext(ctx, "harness_memory_file_unsealed", "seat", c.Handle, "path", f.Path,
				"bytes", f.Size, "detail", err.Error())
			sandbox.LeaveOut(&left, f, executorkeep.LeftNoRoom)
			dropped[i] = true
			continue
		}
		changes[i].Object = &obj
	}
	for _, i := range order {
		f := changes[i]
		encoded, _ := json.Marshal(*f.Captured)
		if f.Size <= executordomain.HarnessInlineMaxBytes && weight+len(encoded) <= harnessRequestBytes {
			weight += len(encoded)
			continue
		}
		if objects == nil && objectsErr == nil {
			objects, objectsErr = w.objects()
		}
		if objectsErr != nil {
			sandbox.LeaveOut(&left, f, executorkeep.LeftNoRoom)
			dropped[i] = true
			continue
		}
		obj, err := objects.PutHarnessFile(ctx, c.Handle, c.Harness, f.Path, *f.Captured)
		if err != nil {
			log.WarnContext(ctx, "harness_memory_file_unsealed", "seat", c.Handle, "path", f.Path,
				"detail", err.Error())
			sandbox.LeaveOut(&left, f, executorkeep.LeftNoRoom)
			dropped[i] = true
			continue
		}
		changes[i].Captured, changes[i].Object = nil, &obj
	}
	// WHAT MEANS NOTHING WITHOUT ITS STORE goes with it ([sandbox.MemoryTake]'s Together).
	if i := slices.IndexFunc(changes, func(f executorkeep.FileChange) bool { return f.Path == c.Together }); c.Together != "" &&
		i >= 0 && dropped[i] {
		for i, f := range changes {
			if !dropped[i] {
				sandbox.LeaveOut(&left, f, executorkeep.LeftNoRoom)
				dropped[i] = true
			}
		}
	}
	given := maps.Clone(c.Beside)
	for i, f := range changes {
		switch {
		case !dropped[i]:
			kept = append(kept, f)
		case f.Base != nil && given != nil:
			given[f.Path] = f.Base.Digest
		}
	}
	if given == nil {
		return kept, nil, left, nil
	}
	return kept, executorkeep.SkillFilesBeside(given, kept), left, nil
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
