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

// boxArchives is the engine's [sandbox.BoxArchives]. log is where its acts on a sealed box's row
// go, nil for the estate router.
type boxArchives struct {
	engine *Engine
	log    boxArchiveLog
}

// boxArchiveLog is the executor log's acts on a sealed box ([estate.ExecutorWrites]).
type boxArchiveLog interface {
	NameBoxArchive(ctx context.Context, c executordomain.Call, n executordomain.NewBoxArchive) (statelog.Result, error)
	TakeBoxArchive(ctx context.Context, c executordomain.Call, t executordomain.BoxTaker) (statelog.Result, error)
	ReturnBoxArchive(ctx context.Context, c executordomain.Call, t executordomain.BoxTaker) (statelog.Result, error)
	ReleaseBoxArchive(ctx context.Context, c executordomain.Call, handle, conversation, turn, held string,
		object objstore.Key, reason executorkeep.BoxRelease) (statelog.Result, error)
}

func (a boxArchives) acts() boxArchiveLog {
	if a.log != nil {
		return a.log
	}
	return a.engine.router.ExecutorWrites()
}

var _ sandbox.BoxArchives = boxArchives{}

// errSealedUnread is a node applying the executor log that is not known to read a sealed
// box's record: one a rolling upgrade has yet to reach, or one that has not said.
var errSealedUnread = errors.New("not every node applying the executor log is known to read a sealed box yet " +
	"(a rolling upgrade, or a node that has not said what it reads)")

// Sealing is the seat budget of the revision the fleet runs, or why the company seals no
// box: the node has no object store, its objects live on the broker (a sealed box's
// gigabyte belongs in a bucket, never in the stream every node replicates), or it keeps no
// session (a restored box's session is the one the log keeps). WHAT PASSES BY ITSELF IS
// THE ERROR, never off: a store that does not answer, a revision this node has yet to
// apply, a node not known to read the record ([sandbox.SessionPolicy.BoxArchiveRead]).
func (a boxArchives) Sealing(ctx context.Context) (budget int64, off string, err error) {
	e := a.engine
	switch {
	case e.Objects() == nil:
		return 0, "this node has no object store to seal a box in", nil
	case e.backends.objectsIn() == objectsOnBroker:
		return 0, "the company's objects live on the broker (store.objects.backend nats): a box is sealed to " +
			"move only on s3", nil
	case e.router == nil:
		return 0, "this node has no estate router to name a sealed box through", nil
	}
	policy, err := executorKeep{engine: e}.Policy(ctx)
	switch {
	case err != nil:
		return 0, "", fmt.Errorf("the company's session policy could not be read: %w", err)
	case !policy.Keep:
		return 0, sandbox.NoKeptSession, nil
	case !policy.BoxArchiveRead:
		return 0, "", errSealedUnread
	}
	company, err := e.servedFleetRevision(ctx)
	if err != nil {
		return 0, "", fmt.Errorf("the revision the fleet runs could not be read: %w", err)
	}
	if company.Config == nil {
		return config.DefaultBoxArchiveBytesPerSeat, "", nil
	}
	return company.Config.TurnEngine.ConversationSession.BoxArchiveBudget(), "", nil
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

// Name names row's sealed box on the log ([executordomain.Writer.NameBoxArchive]). An
// outcome this node has not seen applied is an error, as a take's is. ONLY A NAME THE
// DOMAIN HOLDS INVALID IS REFUSED FOR GOOD, not one it finds named already, which it says
// beside it: every other refusal may be a node's that is behind.
func (a boxArchives) Name(ctx context.Context, row executorkeep.BoxArchiveRow, budget int64) error {
	res, err := a.acts().NameBoxArchive(ctx, boxCall(row, executordomain.BoxArchiveName, ""),
		executordomain.NewBoxArchiveOf(row, budget))
	switch {
	case err == nil && res.Outcome != statelog.OutcomeApplied:
		return fmt.Errorf("the executor log answered the name %q, so whether it landed is not known", res.Outcome)
	case errors.Is(err, executordomain.ErrInvalid) && !errors.Is(err, executordomain.ErrBoxArchiveNamed):
		return fmt.Errorf("%w: %w", sandbox.ErrBoxNameRefused, err)
	}
	return err
}

// Naming is what came of naming row's box ([executordomain.Reader.BoxNaming]).
func (a boxArchives) Naming(ctx context.Context, row executorkeep.BoxArchiveRow) (executorkeep.BoxNaming, error) {
	if a.engine.router == nil {
		return "", errors.New("this node has no estate router to read a sealed box's name through")
	}
	return a.engine.router.ExecutorReads().BoxNaming(ctx, row)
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

// Take records by as the turn restoring row's box, from the turn row says holds it. An outcome this node has not seen
// applied is an error: whether by holds the box is not known.
func (a boxArchives) Take(ctx context.Context, row executorkeep.BoxArchiveRow, by string) error {
	res, err := a.acts().TakeBoxArchive(ctx,
		boxCall(row, executordomain.BoxArchiveTake, takerPart(row, by)), executordomain.BoxTakerOf(row, by))
	if err == nil && res.Outcome != statelog.OutcomeApplied {
		return fmt.Errorf("the executor log answered the take %q, so whether it landed is not known", res.Outcome)
	}
	return boxErr(err)
}

// Return gives row's box back from by, tries counted from then on.
func (a boxArchives) Return(ctx context.Context, row executorkeep.BoxArchiveRow, by string, tries int) error {
	taker := executordomain.BoxTakerOf(row, by)
	taker.Tries = tries
	res, err := a.acts().ReturnBoxArchive(ctx,
		boxCall(row, executordomain.BoxArchiveReturn, takerPart(row, by)+"/"+strconv.Itoa(tries)), taker)
	if err == nil && res.Outcome != statelog.OutcomeApplied {
		return fmt.Errorf("the executor log answered the return %q, so whether it landed is not known", res.Outcome)
	}
	return boxErr(err)
}

// takerPart tells one take of by, or a return after it, from its next on the same box:
// each reads the row at a version of its own. A return says its count besides, since a
// launch may give one box back twice, the second time with one try more left in it.
func takerPart(row executorkeep.BoxArchiveRow, by string) string {
	return by + "@" + strconv.FormatInt(row.Version, 10)
}

// Release takes row off the log for reason, while the turn row says holds it does; one
// already gone, or another turn's by now, is no error, and an outcome
// this node has not seen applied is.
func (a boxArchives) Release(ctx context.Context, row executorkeep.BoxArchiveRow, reason executorkeep.BoxRelease) error {
	res, err := a.acts().ReleaseBoxArchive(ctx,
		boxCall(row, executordomain.BoxArchiveRelease, string(reason)+"@"+row.TakenBy), row.Handle,
		row.ConversationKey, row.Turn, row.TakenBy, row.Object.Key, reason)
	if err == nil && res.Outcome != statelog.OutcomeApplied {
		return fmt.Errorf("the executor log answered the release %q, so whether it landed is not known", res.Outcome)
	}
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
// ([takerPart]) or a release's reason and holder apart.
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
