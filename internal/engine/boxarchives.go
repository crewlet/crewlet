package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A KEPT BOX SEALED TO MOVE (ADR-0204), the engine's part: the executor log's
// rows of the sealed boxes, through the estate router, and their objects,
// through the domain's session store, in the sandbox's words
// ([sandbox.BoxArchives]); and the fleet's sweep of the ones past their age.

// boxArchives is the engine's [sandbox.BoxArchives].
type boxArchives struct{ engine *Engine }

var _ sandbox.BoxArchives = boxArchives{}

// Sealing is the seat budget of the revision the fleet runs, or why no box is
// sealed now: the node has no object store, the company's objects live on the
// broker (a sealed box's gigabyte belongs in a bucket, never in the stream
// every node replicates), the company keeps no session (a restored box's
// session is the one the log keeps), or a node applying the executor log
// reads no sealed box's record yet ([sandbox.SessionPolicy.BoxArchiveRead]).
func (a boxArchives) Sealing(ctx context.Context) (int64, string) {
	e := a.engine
	switch {
	case e.Objects() == nil:
		return 0, "this node has no object store to seal a box in"
	case e.ObjectsStream() != "":
		return 0, "the company's objects live on the broker (store.objects.backend nats): a box is sealed to " +
			"move only on s3"
	case e.router == nil:
		return 0, "this node has no estate router to name a sealed box through"
	}
	policy, err := executorKeep{engine: e}.Policy(ctx)
	switch {
	case err != nil:
		return 0, "the company's session policy could not be read: " + err.Error()
	case !policy.Keep:
		return 0, sandbox.NoKeptSession
	case !policy.BoxArchiveRead:
		return 0, "a node applying the executor log reads no sealed box yet (a rolling upgrade)"
	}
	company, err := e.servedFleetRevision(ctx)
	if err != nil {
		return 0, "the revision the fleet runs could not be read: " + err.Error()
	}
	if company.Config == nil {
		return config.DefaultBoxArchiveBytesPerSeat, ""
	}
	return company.Config.TurnEngine.ConversationSession.BoxArchiveBudget(), ""
}

// Put seals archive into a new object of the session store
// ([executordomain.SessionStore.PutBox]), one past its bound
// [sandbox.ErrBoxArchiveTooLarge].
func (a boxArchives) Put(ctx context.Context, handle, turn string, archive io.ReadCloser) (objstore.Object, error) {
	store, err := a.engine.executorSessionStore()
	if err != nil {
		_ = archive.Close()
		return objstore.Object{}, err
	}
	obj, err := store.PutBox(ctx, handle, turn, archive)
	if errors.Is(err, objstore.ErrTooLarge) {
		return objstore.Object{}, fmt.Errorf("%w: %w", sandbox.ErrBoxArchiveTooLarge, err)
	}
	return obj, err
}

// Name names row's sealed box on the log ([executordomain.Writer.NameBoxArchive]):
// a turn whose row keeps no session of its conversation, or already names a box,
// is [sandbox.ErrNoBoxArchive].
func (a boxArchives) Name(ctx context.Context, row executorkeep.BoxArchiveRow, budget int64) error {
	_, err := a.engine.router.ExecutorWrites().NameBoxArchive(ctx, boxCall(row, executordomain.BoxArchiveName, ""),
		executordomain.NewBoxArchiveOf(row, budget))
	if errors.Is(err, executordomain.ErrBoxArchiveNamed) {
		return fmt.Errorf("%w: %w", sandbox.ErrNoBoxArchive, err)
	}
	return boxErr(err)
}

// Read is the sealed box turn left, `linearizable`, as a launch reads its
// conversation's head.
func (a boxArchives) Read(ctx context.Context, handle, turn string) (executorkeep.BoxArchiveRow, error) {
	if a.engine.router == nil {
		return executorkeep.BoxArchiveRow{}, sandbox.ErrNoBoxArchive
	}
	row, err := a.engine.router.ExecutorReads().BoxArchive(ctx, handle, turn,
		statelog.Freshness{Level: statelog.ReadLinearizable})
	return row, boxErr(err)
}

// Take records by as the turn restoring row's box.
func (a boxArchives) Take(ctx context.Context, row executorkeep.BoxArchiveRow, by string) error {
	_, err := a.engine.router.ExecutorWrites().TakeBoxArchive(ctx,
		boxCall(row, executordomain.BoxArchiveTake, takerPart(row, by)), executordomain.BoxTakerOf(row, by))
	return boxErr(err)
}

// Return gives row's box back from by, tries counted from then on.
func (a boxArchives) Return(ctx context.Context, row executorkeep.BoxArchiveRow, by string, tries int) error {
	taker := executordomain.BoxTakerOf(row, by)
	taker.Tries = tries
	_, err := a.engine.router.ExecutorWrites().ReturnBoxArchive(ctx,
		boxCall(row, executordomain.BoxArchiveReturn, takerPart(row, by)+"/"+strconv.Itoa(tries)), taker)
	return boxErr(err)
}

// takerPart tells one take of by, or a return after it, from its next on the same box:
// each reads the row at a version of its own. A return says its count besides, since a
// launch may give one box back twice, the second time with one try more left in it.
func takerPart(row executorkeep.BoxArchiveRow, by string) string {
	return by + "@" + strconv.FormatInt(row.Version, 10)
}

// Release takes row off the log for reason; one already gone is no error.
func (a boxArchives) Release(ctx context.Context, row executorkeep.BoxArchiveRow, reason executorkeep.BoxRelease) error {
	_, err := a.engine.router.ExecutorWrites().ReleaseBoxArchive(ctx,
		boxCall(row, executordomain.BoxArchiveRelease, string(reason)), row.Handle, row.ConversationKey, row.Turn,
		row.Object.Key, reason)
	return err
}

// Open streams row's archive out of the session store, authenticated as it is
// read: an object gone is [sandbox.ErrBoxArchiveMissing], one that does not
// open as row's [sandbox.ErrBoxArchiveCorrupt], and one no byte came of
// [sandbox.ErrBoxArchiveUnanswered], at the open or at the read.
func (a boxArchives) Open(ctx context.Context, row executorkeep.BoxArchiveRow) (io.ReadCloser, error) {
	store, err := a.engine.executorSessionStore()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", sandbox.ErrBoxArchiveUnanswered, err)
	}
	body, err := store.OpenBox(ctx, row)
	if err != nil {
		return nil, openedBoxErr(err)
	}
	return openedBox{body}, nil
}

// openedBox is a sealed box's stream, its faults in the sandbox's words.
type openedBox struct{ io.ReadCloser }

func (o openedBox) Read(p []byte) (int, error) {
	n, err := o.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = openedBoxErr(err)
	}
	return n, err
}

// openedBoxErr is a sealed box's open or read fault in the sandbox's words.
func openedBoxErr(err error) error {
	switch {
	case errors.Is(err, objstore.ErrNotFound):
		return fmt.Errorf("%w: %w", sandbox.ErrBoxArchiveMissing, err)
	case errors.Is(err, executordomain.ErrUnreadable):
		return fmt.Errorf("%w: %w", sandbox.ErrBoxArchiveCorrupt, err)
	case errors.Is(err, executordomain.ErrUnanswered):
		return fmt.Errorf("%w: %w", sandbox.ErrBoxArchiveUnanswered, err)
	}
	return err
}

// boxCall is the call a sealed box's act is published under: one operation per
// act on one object, whatever retries ask it, part telling a take or a return
// ([takerPart]) or a release's reason apart.
func boxCall(row executorkeep.BoxArchiveRow, act executordomain.BoxArchiveAct, part string) executordomain.Call {
	return executordomain.Call{By: sandboxAuthor,
		OpID: executordomain.BoxArchiveOpID(row.Handle, row.Turn, act, row.Object.Key, part)}
}

// boxErr is the log's answer to a sealed box's act in the sandbox's words.
func boxErr(err error) error {
	switch {
	case errors.Is(err, executordomain.ErrBoxArchiveTaken):
		return fmt.Errorf("%w: %w", sandbox.ErrBoxArchiveTaken, err)
	case errors.Is(err, executordomain.ErrNotFound):
		return fmt.Errorf("%w: %w", sandbox.ErrNoBoxArchive, err)
	}
	return err
}
