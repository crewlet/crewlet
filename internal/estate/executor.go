package estate

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
)

// The executor log as operations (ADR-0073), reached from whichever node holds
// the seat whose box ran. Only a data node publishes, so without these a
// session captured off one would be an object nothing names, which the
// collector deletes, and the next launch could not continue its conversation.
//
// Every write is the engine's ([originEngine]; package doc, "Who originates a
// write: a surface, or the engine") and an [opIdempotentWrite]: its
// [executordomain.Call] carries the id the domain derives per execution, so an
// unanswered or unvouched write, or an [ErrOutcomeUnknown], is retried under
// that id, never a fresh one. Reads run at the caller's level on this log's
// floor; a launch reads its conversation `linearizable`: a seat that moved
// holds no floor for an end published through another node.

// ExecutorReader is the executor log's read side: exactly the domain reader's
// method set, which [ExecutorReads] answers routed and a data node's own
// reader answers in-process.
type ExecutorReader interface {
	Head(ctx context.Context, handle, conversationKey string,
		fresh statelog.Freshness) (executordomain.Head, error)
	Searched(ctx context.Context, handle, conversationKey, harness string, kept executorkeep.SearchedKept,
		sight executorkeep.EmailSight, fresh statelog.Freshness) (executordomain.SearchedHeads, error)
	SeenHead(ctx context.Context, handle, conversationKey string, seen executordomain.HeadSight,
		fresh statelog.Freshness) (executordomain.Head, error)
	EndedSince(ctx context.Context, ask executordomain.EndedSinceAsk,
		fresh statelog.Freshness) (executordomain.EndedSince, error)
	Session(ctx context.Context, handle, turn string,
		fresh statelog.Freshness) (executordomain.SessionRead, error)
	SeenSession(ctx context.Context, handle, turn string, sight executorkeep.EmailSight,
		fresh statelog.Freshness) (executordomain.SessionRead, error)
	Sessions(ctx context.Context, handle, cursor string, limit int,
		fresh statelog.Freshness) (executordomain.Page, error)
	SeenSessions(ctx context.Context, handle, cursor string, limit int, sight executorkeep.EmailSight,
		fresh statelog.Freshness) (executordomain.Page, error)
	SessionsFor(ctx context.Context, ask executordomain.SessionsForAsk,
		fresh statelog.Freshness) ([]executordomain.Session, error)
	Search(ctx context.Context, handle string, ask executordomain.SessionSearch,
		fresh statelog.Freshness) (executordomain.SearchPage, error)
	Expired(ctx context.Context, cutoff time.Time, limit int) ([]executordomain.Expiry, error)
	Unended(ctx context.Context, before time.Time, limit int) ([]executordomain.Expiry, error)
	Handles(ctx context.Context, fresh statelog.Freshness) ([]string, error)
	SessionHeld(ctx context.Context, sessionID string, fresh statelog.Freshness) (bool, error)
	HandlesPage(ctx context.Context, after string, fresh statelog.Freshness) (executordomain.HandlesPage, error)
	SealedKeys(ctx context.Context) (executordomain.SealedCount, error)
	HarnessSet(ctx context.Context, handle, harness string,
		fresh statelog.Freshness) (executordomain.HarnessRead, error)
	HarnessInstants(ctx context.Context, handle, harness string,
		fresh statelog.Freshness) (executordomain.HarnessInstants, error)
	HarnessSets(ctx context.Context, handle, after string,
		fresh statelog.Freshness) (executordomain.HarnessPage, error)
	HarnessFile(ctx context.Context, handle, harness, path string,
		fresh statelog.Freshness) (executordomain.HarnessFile, error)
	HarnessUnmerged(ctx context.Context, handle, harness, path, digest string,
		fresh statelog.Freshness) (executordomain.HarnessUnmerged, error)
	HarnessSaved(ctx context.Context, handle, harness, launch string,
		fresh statelog.Freshness) (executordomain.HarnessSavedCopies, error)
	HarnessOpen(ctx context.Context, handle, harness string,
		fresh statelog.Freshness) (executordomain.HarnessOpenTexts, error)
	BoxArchive(ctx context.Context, handle, turn string,
		fresh statelog.Freshness) (executorkeep.BoxArchiveRow, error)
	BoxNaming(ctx context.Context, row executorkeep.BoxArchiveRow) (executorkeep.BoxNaming, error)
	AgedBoxArchives(ctx context.Context, cutoff time.Time, limit int) ([]executorkeep.BoxArchiveRow, error)
	FollowUps(ctx context.Context, handle string, fresh statelog.Freshness) ([]executordomain.FollowUp, error)
	DueFollowUps(ctx context.Context, at time.Time,
		after executordomain.FollowUpCursor) ([]executordomain.FollowUp, error)
	FollowUpsWorkingFor(ctx context.Context, seat, cursor string,
		fresh statelog.Freshness) (executordomain.FollowUpsPage, error)
}

// ExecutorWriter is the executor log's write side: exactly the domain writer's
// method set, every one of them the engine's ([originEngine]).
type ExecutorWriter interface {
	Begin(ctx context.Context, c executordomain.Call,
		n executordomain.NewBegin) (executordomain.BeginResult, error)
	Capture(ctx context.Context, c executordomain.Call,
		n executordomain.NewCapture) (executordomain.CaptureResult, error)
	End(ctx context.Context, c executordomain.Call, n executordomain.NewEnd) (statelog.Result, error)
	EndLost(ctx context.Context, c executordomain.Call, handle, conversationKey, turn string,
		before time.Time) (statelog.Result, error)
	DeleteExpired(ctx context.Context, c executordomain.Call, handle, conversationKey, turn string,
		cutoff time.Time) (statelog.Result, error)
	ExpireRemoval(ctx context.Context, c executordomain.Call, handle string,
		cutoff time.Time) (statelog.Result, error)
	DeleteSeat(ctx context.Context, c executordomain.Call, handle string) (statelog.Result, error)
	ApplyHarnessTurn(ctx context.Context, c executordomain.Call,
		t executordomain.HarnessTurn) (executordomain.HarnessResult, error)
	RemoveHarnessFile(ctx context.Context, c executordomain.Call,
		handle, harness, path string, with []string) (executordomain.HarnessResult, error)
	RemoveHarnessEntry(ctx context.Context, c executordomain.Call,
		handle, harness, path, key string) (executordomain.HarnessResult, error)
	RemoveHarnessUnmerged(ctx context.Context, c executordomain.Call,
		handle, harness, path, digest string) (executordomain.HarnessResult, error)
	NameBoxArchive(ctx context.Context, c executordomain.Call,
		n executordomain.NewBoxArchive) (statelog.Result, error)
	TakeBoxArchive(ctx context.Context, c executordomain.Call, t executordomain.BoxTaker) (statelog.Result, error)
	ReturnBoxArchive(ctx context.Context, c executordomain.Call, t executordomain.BoxTaker) (statelog.Result, error)
	ReleaseBoxArchive(ctx context.Context, c executordomain.Call, handle, conversationKey, turn, holder string,
		object objstore.Key, reason executorkeep.BoxRelease) (statelog.Result, error)
	ResetPlans(ctx context.Context, c executordomain.Call, handle, conversationKey,
		turn string) (executordomain.PlanResetResult, error)
	SetFollowUp(ctx context.Context, c executordomain.Call,
		n executordomain.NewFollowUp) (executordomain.FollowUpResult, error)
	CancelFollowUp(ctx context.Context, c executordomain.Call, handle string, id uuid.UUID) (statelog.Result, error)
	FollowUpFired(ctx context.Context, c executordomain.Call, handle string, id uuid.UUID, fire time.Time,
		label string) (statelog.Result, error)
}

// The domain's own sides are what a data node serves the log with.
var (
	_ ExecutorReader = (*executordomain.Reader)(nil)
	_ ExecutorWriter = (*executordomain.Writer)(nil)
)

// ExecutorHalf is the executor log a data node serves. A nil half is one this
// node's core runtime has not built, answered like any half a node does not
// run; a nil writer beside a reader is a node that publishes nothing (a
// maintenance mode), whose reads are served and whose writes move on.
type ExecutorHalf struct {
	Reader ExecutorReader
	Writer ExecutorWriter

	// Evicted is whom the log has evicted by the serving node's rows, the last first and
	// [MostEvicted] at most, or an error where they couldn't be read. The engine's and not
	// the reader's: on a log built again its gates say which evictions still hold, and the
	// engine runs the log.
	Evicted func(ctx context.Context) ([]string, error)
}

// executorReader is the half's reader, or [errNoHalf].
func (b Backend) executorReader() (ExecutorReader, error) {
	if b.Executor.Reader == nil {
		return nil, errNoHalf
	}
	return b.Executor.Reader, nil
}

// executorWriter is the half's writer, or [errNoHalf].
func (b Backend) executorWriter() (ExecutorWriter, error) {
	if b.Executor.Writer == nil {
		return nil, errNoHalf
	}
	return b.Executor.Writer, nil
}

// ---- the reads ------------------------------------------------------------ //

// Seen is a next turn's bound ([executordomain.Reader.SeenHead]), left off as [executorSessionArgs]' is
// where the engine weighs the line itself.
type executorHeadArgs struct {
	Handle          string
	ConversationKey string
	Seen            executordomain.HeadSight `json:",omitzero"`
	Fresh           statelog.Freshness
}

// A conversation's head, its other ended turns and its siblings, read in one
// transaction at the caller's level: a launch asks `linearizable` (file comment).
var opExecutorHead = define("executor.head", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorHeadArgs) (executordomain.Head, error) {
		r, err := b.executorReader()
		if err != nil {
			return executordomain.Head{}, err
		}
		if a.Seen != (executordomain.HeadSight{}) {
			return r.SeenHead(ctx, a.Handle, a.ConversationKey, a.Seen, a.Fresh)
		}
		return r.Head(ctx, a.Handle, a.ConversationKey, a.Fresh)
	}).oneAnswer()

type executorSearchedArgs struct {
	Handle          string
	ConversationKey string
	Harness         string
	Kept            executorkeep.SearchedKept
	Sight           executorkeep.EmailSight
	Fresh           statelog.Freshness
}

// The seat's other sessions a harness searching its own store is handed beside
// the one a launch of a conversation continues, kept after an instant, read in one transaction at the
// caller's level: a launch asks `consistent_prefix`
// (executordomain.SearchedRead). Capped at the read's own bound of heads, each
// a row within executordomain.SessionRowMaxBytes. An older data node answers it
// unknown, unserved, and the router asks the next.
var opExecutorSearched = define("executor.searched", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorSearchedArgs) (executordomain.SearchedHeads, error) {
		r, err := b.executorReader()
		if err != nil {
			return executordomain.SearchedHeads{}, err
		}
		return r.Searched(ctx, a.Handle, a.ConversationKey, a.Harness, a.Kept, a.Sight, a.Fresh)
	}).cappedAt(executorkeep.SearchedMaxSessions, executordomain.SessionRowMaxBytes)

type executorEndedSinceArgs struct {
	Ask   executordomain.EndedSinceAsk
	Fresh statelog.Freshness
}

// The turns of a seat that ended while one of its runs waited, which that
// run's next brief tells: a relaunch asks `linearizable`, as it reads its own
// row. An older data node answers it unknown, unserved, and the router asks the
// next.
var opExecutorEndedSince = define("executor.ended_since", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorEndedSinceArgs) (executordomain.EndedSince, error) {
		r, err := b.executorReader()
		if err != nil {
			return executordomain.EndedSince{}, err
		}
		return r.EndedSince(ctx, a.Ask, a.Fresh)
	}).cappedAt(executordomain.MaxEndedSince, executordomain.SessionRowMaxBytes)

// Sight is a seat's bound ([executordomain.Reader.SeenSession]), and stays off the wire where a person
// or the engine reads: an older data node knows no such key and refuses the read, so it never answers
// a turn's read whole, and still answers theirs.
type executorSessionArgs struct {
	Handle string
	Turn   string
	Sight  executorkeep.EmailSight `json:",omitzero"`
	Fresh  statelog.Freshness
}

// One turn's row, and the position it was read at, which a surface states
// beside the row.
var opExecutorSession = define("executor.session", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorSessionArgs) (executordomain.SessionRead, error) {
		r, err := b.executorReader()
		if err != nil {
			return executordomain.SessionRead{}, err
		}
		if !a.Sight.IsZero() {
			return r.SeenSession(ctx, a.Handle, a.Turn, a.Sight, a.Fresh)
		}
		return r.Session(ctx, a.Handle, a.Turn, a.Fresh)
	}).oneAnswer()

type executorPageArgs struct {
	Handle string
	Cursor string
	Limit  int
	Sight  executorkeep.EmailSight `json:",omitzero"` // as [executorSessionArgs]' is
	Fresh  statelog.Freshness
}

var opExecutorSessions = define("executor.sessions", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorPageArgs) (executordomain.Page, error) {
		r, err := b.executorReader()
		if err != nil {
			return executordomain.Page{}, err
		}
		if !a.Sight.IsZero() {
			return r.SeenSessions(ctx, a.Handle, a.Cursor, a.Limit, a.Sight, a.Fresh)
		}
		return r.Sessions(ctx, a.Handle, a.Cursor, a.Limit, a.Fresh)
	}).rowsTo(statelog.AnswerBytes)

type executorSessionsForArgs struct {
	Ask   executordomain.SessionsForAsk
	Fresh statelog.Freshness
}

// The sessions that a meet may be about, of a seat whose rows the asking node may not hold. An older data node
// answers it unknown, unserved, and the router asks the next.
var opExecutorSessionsFor = define("executor.sessions_for", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorSessionsForArgs) ([]executordomain.Session, error) {
		r, err := b.executorReader()
		if err != nil {
			return nil, err
		}
		return r.SessionsFor(ctx, a.Ask, a.Fresh)
	}).rowsTo(statelog.AnswerBytes)

type executorSearchArgs struct {
	Handle string
	Search executordomain.SessionSearch
	Fresh  statelog.Freshness
}

// A search of a seat's sessions runs where the rows are, one page in one read,
// sending back only its hits: a node without `data` is never shipped a seat's
// history to filter. An older data node answers it unknown, unserved, and the
// router asks the next.
var opExecutorSearch = define("executor.search", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorSearchArgs) (executordomain.SearchPage, error) {
		r, err := b.executorReader()
		if err != nil {
			return executordomain.SearchPage{}, err
		}
		return r.Search(ctx, a.Handle, a.Search, a.Fresh)
	}).rowsTo(statelog.AnswerBytes)

// executorListingArgs is one of the retention duty's listings: the instant it
// is cut at, and the most it nominates.
type executorListingArgs struct {
	At    time.Time
	Limit int
}

var opExecutorExpired = define("executor.expired", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorListingArgs) ([]executordomain.Expiry, error) {
		r, err := b.executorReader()
		if err != nil {
			return nil, err
		}
		return r.Expired(ctx, a.At, a.Limit)
	}).perAsked()

var opExecutorUnended = define("executor.unended", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorListingArgs) ([]executordomain.Expiry, error) {
		r, err := b.executorReader()
		if err != nil {
			return nil, err
		}
		return r.Unended(ctx, a.At, a.Limit)
	}).perAsked()

type executorHandlesArgs struct {
	After string
	Fresh statelog.Freshness
}

// One page of every seat holding a row, or [executordomain.ErrIncomplete] where
// the node may be missing one: never a shorter list, against which a
// retirement would find nothing to remove for a departed seat.
var opExecutorHandles = define("executor.handles", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorHandlesArgs) (executordomain.HandlesPage, error) {
		r, err := b.executorReader()
		if err != nil {
			return executordomain.HandlesPage{}, err
		}
		return r.HandlesPage(ctx, a.After, a.Fresh)
	}).rowsTo(statelog.AnswerBytes)

type executorSessionHeldArgs struct {
	SessionID string
	Fresh     statelog.Freshness
}

// Whether any turn's row names a session id, one seek over the whole log: what
// a minted session's bind asks before it binds an id as fresh. An older data
// node answers it unknown, unserved, and the router asks the next.
var opExecutorSessionHeld = define("executor.session_held", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorSessionHeldArgs) (bool, error) {
		r, err := b.executorReader()
		if err != nil {
			return false, err
		}
		return r.SessionHeld(ctx, a.SessionID, a.Fresh)
	}).oneAnswer()

// executorSealedArgs carries nothing: the count is the whole log's.
type executorSealedArgs struct{}

var opExecutorSealedKeys = define("executor.sealed_keys", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, _ executorSealedArgs) (executordomain.SealedCount, error) {
		r, err := b.executorReader()
		if err != nil {
			return executordomain.SealedCount{}, err
		}
		return r.SealedKeys(ctx)
	}).oneAnswer()

type executorHarnessArgs struct {
	Handle  string
	Harness string
	Fresh   statelog.Freshness
}

// One harness's files of a seat, contents included: what a launch restores.
// Held where it is written: a set's text to executorkeep.HarnessSetMaxBytes,
// its rows at their caps to one read answer; a store is a row naming its
// object, never its bytes.
var opExecutorHarnessSet = define("executor.harness_set", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorHarnessArgs) (executordomain.HarnessRead, error) {
		r, err := b.executorReader()
		if err != nil {
			return executordomain.HarnessRead{}, err
		}
		return r.HarnessSet(ctx, a.Handle, a.Harness, a.Fresh)
	}).ownBound(statelog.AnswerBytes)

// When each part of that set was last changed: read by a launch of a seat whose
// captures wait, and by none other, apart from the set, whose answer at its caps
// has no room for it.
var opExecutorHarnessInstants = define("executor.harness_instants", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorHarnessArgs) (executordomain.HarnessInstants, error) {
		r, err := b.executorReader()
		if err != nil {
			return executordomain.HarnessInstants{}, err
		}
		return r.HarnessInstants(ctx, a.Handle, a.Harness, a.Fresh)
	}).ownBound(statelog.AnswerBytes)

type executorHarnessPageArgs struct {
	Handle string
	After  string
	Fresh  statelog.Freshness
}

var opExecutorHarnessSets = define("executor.harness_sets", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorHarnessPageArgs) (executordomain.HarnessPage, error) {
		r, err := b.executorReader()
		if err != nil {
			return executordomain.HarnessPage{}, err
		}
		return r.HarnessSets(ctx, a.Handle, a.After, a.Fresh)
	}).rowsTo(statelog.AnswerBytes)

type executorHarnessFileArgs struct {
	Handle  string
	Harness string
	Path    string
	Fresh   statelog.Freshness
}

// One file, its content inline within a record or named in an object.
var opExecutorHarnessFile = define("executor.harness_file", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorHarnessFileArgs) (executordomain.HarnessFile, error) {
		r, err := b.executorReader()
		if err != nil {
			return executordomain.HarnessFile{}, err
		}
		return r.HarnessFile(ctx, a.Handle, a.Harness, a.Path, a.Fresh)
	}).oneAnswer()

type executorHarnessSavedArgs struct {
	Handle  string
	Harness string
	Launch  string
	Fresh   statelog.Freshness
}

type executorHarnessOpenArgs struct {
	Handle  string
	Harness string
	Fresh   statelog.Freshness
}

// The texts beside a set its next launch shows: [executorkeep.HarnessUnmergedMaxBytes]
// of them, which JSON may write sixfold.
var opExecutorHarnessOpen = define("executor.harness_open", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorHarnessOpenArgs) (executordomain.HarnessOpenTexts, error) {
		r, err := b.executorReader()
		if err != nil {
			return executordomain.HarnessOpenTexts{}, err
		}
		return r.HarnessOpen(ctx, a.Handle, a.Harness, a.Fresh)
	}).ownBound(statelog.AnswerBytes)

// HarnessOpen answers the texts a seat's runs left that its next launch shows.
func (x ExecutorReads) HarnessOpen(ctx context.Context, handle, harness string,
	fresh statelog.Freshness) (executordomain.HarnessOpenTexts, error) {
	return call(ctx, x.r, opExecutorHarnessOpen, nil, executorHarnessOpenArgs{Handle: handle, Harness: harness,
		Fresh: fresh})
}

// What a job saved last of each file of a set, no contents: a digest a file and
// one an entry, as a set's listing holds at its caps.
var opExecutorHarnessSaved = define("executor.harness_saved", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorHarnessSavedArgs) (executordomain.HarnessSavedCopies, error) {
		r, err := b.executorReader()
		if err != nil {
			return executordomain.HarnessSavedCopies{}, err
		}
		return r.HarnessSaved(ctx, a.Handle, a.Harness, a.Launch, a.Fresh)
	}).ownBound(statelog.AnswerBytes)

type executorHarnessUnmergedArgs struct {
	Handle  string
	Harness string
	Path    string
	Digest  string
	Fresh   statelog.Freshness
}

// One text of a file no run has merged yet, always inline within a record.
var opExecutorHarnessUnmerged = define("executor.harness_unmerged", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorHarnessUnmergedArgs) (executordomain.HarnessUnmerged, error) {
		r, err := b.executorReader()
		if err != nil {
			return executordomain.HarnessUnmerged{}, err
		}
		return r.HarnessUnmerged(ctx, a.Handle, a.Harness, a.Path, a.Digest, a.Fresh)
	}).oneAnswer()

type executorBoxArchiveArgs struct {
	Handle string
	Turn   string
	Fresh  statelog.Freshness
}

// The sealed box a turn left, which its conversation's next turn restores: a
// launch reads it `linearizable`, as it reads its conversation's head.
var opExecutorBoxArchive = define("executor.box_archive", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorBoxArchiveArgs) (executorkeep.BoxArchiveRow, error) {
		r, err := b.executorReader()
		if err != nil {
			return executorkeep.BoxArchiveRow{}, err
		}
		return r.BoxArchive(ctx, a.Handle, a.Turn, a.Fresh)
	}).oneAnswer()

// What came of naming a sealed box, for the node that asked and was not answered.
var opExecutorBoxNaming = define("executor.box_naming", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, row executorkeep.BoxArchiveRow) (executorkeep.BoxNaming, error) {
		r, err := b.executorReader()
		if err != nil {
			return "", err
		}
		return r.BoxNaming(ctx, row)
	}).oneAnswer()

// MostEvicted is how many evicted nodes an answer names: far more than a fleet evicts within
// the age of a box, which is as long as anybody waits for one (64 KiB of ids at their longest).
const MostEvicted = 1024

// EvictedAttempt bounds the wait on one node for whom the log has evicted: a second for the few
// rows it reads, which wait for nothing, and [gitlet.ReplyMargin]. A node silent for longer is
// asked last from then on, and the caller's time is left for the next one.
const EvictedAttempt = time.Second + gitlet.ReplyMargin

// Whom the log has evicted, for a node that holds none of its rows and waits for a box on
// another: as the serving copy stands, since whoever waits asks again.
var opExecutorEvicted = define("executor.evicted", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, _ struct{}) ([]string, error) {
		if b.Executor.Evicted == nil {
			return nil, errNoHalf
		}
		return b.Executor.Evicted(ctx)
	}).cappedAt(MostEvicted, coord.MaxNodeIDBytes+len(`"",`)).waitsAtMost(EvictedAttempt)

var opExecutorAgedBoxArchives = define("executor.aged_box_archives", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorListingArgs) ([]executorkeep.BoxArchiveRow, error) {
		r, err := b.executorReader()
		if err != nil {
			return nil, err
		}
		return r.AgedBoxArchives(ctx, a.At, a.Limit)
	}).perAsked()

// ---- the writes: the engine's, each under the operation it carries ---------- //

type executorBeginArgs struct {
	Call  executordomain.Call
	Begin executordomain.NewBegin
}

// A turn's begin records its first read of its conversation and the base it
// froze, and answers whether the serving node's row holds that base now
// ([executordomain.BeginResult.Held]).
var opExecutorBegin = define("executor.begin", opIdempotentWrite, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorBeginArgs) (executordomain.BeginResult, error) {
		w, err := b.executorWriter()
		if err != nil {
			return executordomain.BeginResult{}, err
		}
		return w.Begin(ctx, a.Call, a.Begin)
	}).byEngine()

type executorCaptureArgs struct {
	Call    executordomain.Call
	Capture executordomain.NewCapture
}

// A capture names a session's object for a live turn, and answers whether the
// serving node's row names it now ([executordomain.CaptureResult.Recorded]).
var opExecutorCapture = define("executor.capture", opIdempotentWrite, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorCaptureArgs) (executordomain.CaptureResult, error) {
		w, err := b.executorWriter()
		if err != nil {
			return executordomain.CaptureResult{}, err
		}
		return w.Capture(ctx, a.Call, a.Capture)
	}).byEngine()

type executorEndArgs struct {
	Call executordomain.Call
	End  executordomain.NewEnd
}

var opExecutorEnd = define("executor.end", opIdempotentWrite, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorEndArgs) (statelog.Result, error) {
		w, err := b.executorWriter()
		if err != nil {
			return statelog.Result{}, err
		}
		return w.End(ctx, a.Call, a.End)
	}).byEngine()

// executorTurnArgs is a retention write about one turn the duty listed: the
// seat, the conversation and the turn, and the instant the listing was cut at.
type executorTurnArgs struct {
	Call            executordomain.Call
	Handle          string
	ConversationKey string
	Turn            string
	At              time.Time
}

var opExecutorEndLost = define("executor.end_lost", opIdempotentWrite, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorTurnArgs) (statelog.Result, error) {
		w, err := b.executorWriter()
		if err != nil {
			return statelog.Result{}, err
		}
		return w.EndLost(ctx, a.Call, a.Handle, a.ConversationKey, a.Turn, a.At)
	}).byEngine()

var opExecutorDeleteExpired = define("executor.delete_expired", opIdempotentWrite, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorTurnArgs) (statelog.Result, error) {
		w, err := b.executorWriter()
		if err != nil {
			return statelog.Result{}, err
		}
		return w.DeleteExpired(ctx, a.Call, a.Handle, a.ConversationKey, a.Turn, a.At)
	}).byEngine()

type executorRemovalArgs struct {
	Call   executordomain.Call
	Handle string
	Cutoff time.Time
}

var opExecutorExpireRemoval = define("executor.expire_removal", opIdempotentWrite, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorRemovalArgs) (statelog.Result, error) {
		w, err := b.executorWriter()
		if err != nil {
			return statelog.Result{}, err
		}
		return w.ExpireRemoval(ctx, a.Call, a.Handle, a.Cutoff)
	}).byEngine()

type executorSeatArgs struct {
	Call   executordomain.Call
	Handle string
}

// A removed seat's delete is always published, whatever the serving copy holds
// ([executordomain.Writer.DeleteSeat]): what it removes is the log's to decide.
var opExecutorDeleteSeat = define("executor.delete_seat", opIdempotentWrite, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorSeatArgs) (statelog.Result, error) {
		w, err := b.executorWriter()
		if err != nil {
			return statelog.Result{}, err
		}
		return w.DeleteSeat(ctx, a.Call, a.Handle)
	}).byEngine()

// THE HARNESS WRITES carry their files as data and are decided on the serving
// data node, whose writer keeps a file past its record's room in the object
// store ([executordomain.WriterDeps.Objects]). A turn's whole capture rides one
// request, so it is held to a message ([queue.ErrTooLarge] past it).

type executorHarnessTurnArgs struct {
	Call executordomain.Call
	Turn executordomain.HarnessTurn
}

var opExecutorApplyHarnessTurn = define("executor.apply_harness_turn", opIdempotentWrite, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorHarnessTurnArgs) (executordomain.HarnessResult, error) {
		w, err := b.executorWriter()
		if err != nil {
			return executordomain.HarnessResult{}, err
		}
		return w.ApplyHarnessTurn(ctx, a.Call, a.Turn)
	}).byEngine()

// executorHarnessRemoveArgs names a file, with the files and directories that go
// with it, or one entry of it where Key is set.
type executorHarnessRemoveArgs struct {
	Call    executordomain.Call
	Handle  string
	Harness string
	Path    string
	With    []string
	Key     string
}

var opExecutorRemoveHarnessFile = define("executor.remove_harness_file", opIdempotentWrite, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorHarnessRemoveArgs) (executordomain.HarnessResult, error) {
		w, err := b.executorWriter()
		if err != nil {
			return executordomain.HarnessResult{}, err
		}
		return w.RemoveHarnessFile(ctx, a.Call, a.Handle, a.Harness, a.Path, a.With)
	}).byEngine()

var opExecutorRemoveHarnessEntry = define("executor.remove_harness_entry", opIdempotentWrite, executorDomain,
	false,
	func(ctx context.Context, b Backend, _ *Actor, a executorHarnessRemoveArgs) (executordomain.HarnessResult, error) {
		w, err := b.executorWriter()
		if err != nil {
			return executordomain.HarnessResult{}, err
		}
		return w.RemoveHarnessEntry(ctx, a.Call, a.Handle, a.Harness, a.Path, a.Key)
	}).byEngine()

type executorHarnessDropArgs struct {
	Call    executordomain.Call
	Handle  string
	Harness string
	Path    string
	Digest  string
}

var opExecutorRemoveHarnessUnmerged = define("executor.remove_harness_unmerged", opIdempotentWrite,
	executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorHarnessDropArgs) (executordomain.HarnessResult, error) {
		w, err := b.executorWriter()
		if err != nil {
			return executordomain.HarnessResult{}, err
		}
		return w.RemoveHarnessUnmerged(ctx, a.Call, a.Handle, a.Harness, a.Path, a.Digest)
	}).byEngine()

type executorNameBoxArgs struct {
	Call executordomain.Call
	Box  executordomain.NewBoxArchive
}

var opExecutorNameBoxArchive = define("executor.name_box_archive", opIdempotentWrite, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorNameBoxArgs) (statelog.Result, error) {
		w, err := b.executorWriter()
		if err != nil {
			return statelog.Result{}, err
		}
		return w.NameBoxArchive(ctx, a.Call, a.Box)
	}).byEngine()

type executorFollowUpsArgs struct {
	Handle string
	Fresh  statelog.Freshness
}

// A seat's pending follow-ups, at most executordomain.MaxPendingFollowUps:
// what a seat's list and a person's view show.
var opExecutorFollowUps = define("executor.followups", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorFollowUpsArgs) ([]executordomain.FollowUp, error) {
		r, err := b.executorReader()
		if err != nil {
			return nil, err
		}
		return r.FollowUps(ctx, a.Handle, a.Fresh)
	}).rowsTo(statelog.AnswerBytes)

type executorDueFollowUpsArgs struct {
	At    time.Time
	After executordomain.FollowUpCursor
}

// One page of every seat's follow-ups due by an instant, the oldest fire
// first: what the scheduler's duty fires, from whichever node holds it.
var opExecutorDueFollowUps = define("executor.due_followups", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorDueFollowUpsArgs) ([]executordomain.FollowUp, error) {
		r, err := b.executorReader()
		if err != nil {
			return nil, err
		}
		return r.DueFollowUps(ctx, a.At, a.After)
	}).rowsTo(statelog.AnswerBytes)

type executorFollowUpsWorkingForArgs struct {
	Seat   string
	Cursor string
	Fresh  statelog.Freshness
}

// One page of every seat's follow-ups working for one seat: what a person's
// view of their own reads, in one read across the seats.
var opExecutorFollowUpsWorkingFor = define("executor.followups_working_for", opRead, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorFollowUpsWorkingForArgs) (
		executordomain.FollowUpsPage, error) {
		r, err := b.executorReader()
		if err != nil {
			return executordomain.FollowUpsPage{}, err
		}
		return r.FollowUpsWorkingFor(ctx, a.Seat, a.Cursor, a.Fresh)
	}).rowsTo(statelog.AnswerBytes)

type executorSetFollowUpArgs struct {
	Call     executordomain.Call
	FollowUp executordomain.NewFollowUp
}

// A seat's follow-up of its own seat is the ENGINE'S write: its port publishes
// it for the seat, which rides as the Call's actor (package doc, "Who
// originates a write"); so is a person's cancel, and the duty's fire.
var opExecutorSetFollowUp = define("executor.set_followup", opIdempotentWrite, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorSetFollowUpArgs) (executordomain.FollowUpResult, error) {
		w, err := b.executorWriter()
		if err != nil {
			return executordomain.FollowUpResult{}, err
		}
		return w.SetFollowUp(ctx, a.Call, a.FollowUp)
	}).byEngine()

type executorFollowUpArgs struct {
	Call   executordomain.Call
	Handle string
	ID     uuid.UUID
	Fire   time.Time
	Label  string
}

var opExecutorCancelFollowUp = define("executor.followup_cancelled", opIdempotentWrite, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorFollowUpArgs) (statelog.Result, error) {
		w, err := b.executorWriter()
		if err != nil {
			return statelog.Result{}, err
		}
		return w.CancelFollowUp(ctx, a.Call, a.Handle, a.ID)
	}).byEngine()

var opExecutorFollowUpFired = define("executor.followup_fired", opIdempotentWrite, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorFollowUpArgs) (statelog.Result, error) {
		w, err := b.executorWriter()
		if err != nil {
			return statelog.Result{}, err
		}
		return w.FollowUpFired(ctx, a.Call, a.Handle, a.ID, a.Fire, a.Label)
	}).byEngine()

type executorResetPlansArgs struct {
	Call            executordomain.Call
	Handle          string
	ConversationKey string
	Turn            string
}

// A person's reset of a conversation's plans is still the ENGINE'S write: its
// port (internal/engine's SessionPlanResetter) publishes it, the person riding
// as the Call's actor (package doc, "Who originates a write").
var opExecutorResetPlans = define("executor.reset_plans", opIdempotentWrite, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorResetPlansArgs) (executordomain.PlanResetResult, error) {
		w, err := b.executorWriter()
		if err != nil {
			return executordomain.PlanResetResult{}, err
		}
		return w.ResetPlans(ctx, a.Call, a.Handle, a.ConversationKey, a.Turn)
	}).byEngine()

type executorBoxActArgs struct {
	Call            executordomain.Call
	Handle          string
	ConversationKey string
	Turn            string
	Holder          string
	Object          string
	Reason          executorkeep.BoxRelease
}

// executorBoxTakerArgs is a take or a return of a sealed box.
type executorBoxTakerArgs struct {
	Call            executordomain.Call
	Handle          string
	Turn            string
	ConversationKey string
	Object          string
	By              string
	Held            string
	Seen            int64
	Tries           int
}

// takerArgs is t's act as it crosses.
func takerArgs(c executordomain.Call, t executordomain.BoxTaker) executorBoxTakerArgs {
	return executorBoxTakerArgs{Call: c, Handle: t.Handle, Turn: t.Turn, ConversationKey: t.ConversationKey,
		Object: t.Object.String(), By: t.By, Held: t.Held, Seen: t.Seen, Tries: t.Tries}
}

// taker is a's taker as the domain names it, refused where its object names none.
func (a executorBoxTakerArgs) taker() (executordomain.BoxTaker, error) {
	key, err := boxObject(a.Object)
	if err != nil {
		return executordomain.BoxTaker{}, err
	}
	return executordomain.BoxTaker{Handle: a.Handle, Turn: a.Turn, ConversationKey: a.ConversationKey,
		Object: key, By: a.By, Held: a.Held, Seen: a.Seen, Tries: a.Tries}, nil
}

// boxObject is a sealed box's object as the domain names it, refused where it names none.
func boxObject(object string) (objstore.Key, error) {
	key, err := objstore.ParseKey(object)
	if err != nil {
		return objstore.Key{}, fmt.Errorf("%w: the sealed box's object: %w", executordomain.ErrInvalid, err)
	}
	return key, nil
}

var opExecutorTakeBoxArchive = define("executor.take_box_archive", opIdempotentWrite, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorBoxTakerArgs) (statelog.Result, error) {
		w, err := b.executorWriter()
		if err != nil {
			return statelog.Result{}, err
		}
		t, err := a.taker()
		if err != nil {
			return statelog.Result{}, err
		}
		return w.TakeBoxArchive(ctx, a.Call, t)
	}).byEngine()

var opExecutorReturnBoxArchive = define("executor.return_box_archive", opIdempotentWrite, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorBoxTakerArgs) (statelog.Result, error) {
		w, err := b.executorWriter()
		if err != nil {
			return statelog.Result{}, err
		}
		t, err := a.taker()
		if err != nil {
			return statelog.Result{}, err
		}
		return w.ReturnBoxArchive(ctx, a.Call, t)
	}).byEngine()

var opExecutorReleaseBoxArchive = define("executor.release_box_archive", opIdempotentWrite, executorDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a executorBoxActArgs) (statelog.Result, error) {
		w, err := b.executorWriter()
		if err != nil {
			return statelog.Result{}, err
		}
		key, err := boxObject(a.Object)
		if err != nil {
			return statelog.Result{}, err
		}
		return w.ReleaseBoxArchive(ctx, a.Call, a.Handle, a.ConversationKey, a.Turn, a.Holder, key, a.Reason)
	}).byEngine()

// ---- the asking half ---------------------------------------------------- //

// ExecutorReads is the executor log's reads, answered by a data node whose copy
// serves (this one where it does): exactly the domain reader's method set, so
// a consumer cannot tell local from routed. They are ordinary reads, which a
// surface may hold as much as the engine may.
type ExecutorReads struct{ r *Router }

// ExecutorReads answers the executor log's reads.
func (r *Router) ExecutorReads() ExecutorReads { return ExecutorReads{r: r} }

// ExecutorEvicted answers whom the executor log has evicted ([ExecutorHalf.Evicted]): beside
// its reads and none of them, as the domain's reader answers no such thing.
func (r *Router) ExecutorEvicted(ctx context.Context) ([]string, error) {
	return call(ctx, r, opExecutorEvicted, nil, struct{}{})
}

var _ ExecutorReader = ExecutorReads{}

// Head answers a conversation's head, its other ended turns and its siblings,
// whole, at the level fresh asks for.
func (x ExecutorReads) Head(ctx context.Context, handle, conversationKey string,
	fresh statelog.Freshness) (executordomain.Head, error) {
	return call(ctx, x.r, opExecutorHead, nil,
		executorHeadArgs{Handle: handle, ConversationKey: conversationKey, Fresh: fresh})
}

// SeenHead answers what of it the conversation's next turn goes on with and is told of, and is refused
// without a bound as [ExecutorReads.SeenSession] is. A launch's is `linearizable`, because the end it
// must include may be another node's write.
func (x ExecutorReads) SeenHead(ctx context.Context, handle, conversationKey string, seen executordomain.HeadSight,
	fresh statelog.Freshness) (executordomain.Head, error) {
	if !seen.Emails.Valid() {
		return executordomain.Head{}, errNoSight
	}
	return call(ctx, x.r, opExecutorHead, nil,
		executorHeadArgs{Handle: handle, ConversationKey: conversationKey, Seen: seen, Fresh: fresh})
}

// Searched answers the seat's other sessions a harness searching its own
// store is handed beside conversationKey's, those kept within kept that sight shows,
// at the level fresh asks for.
func (x ExecutorReads) Searched(ctx context.Context, handle, conversationKey, harness string,
	kept executorkeep.SearchedKept, sight executorkeep.EmailSight,
	fresh statelog.Freshness) (executordomain.SearchedHeads, error) {
	return call(ctx, x.r, opExecutorSearched, nil, executorSearchedArgs{Handle: handle,
		ConversationKey: conversationKey, Harness: harness, Kept: kept, Sight: sight, Fresh: fresh})
}

// Session answers one turn's row, at the level fresh asks for, and where it
// was read.
func (x ExecutorReads) Session(ctx context.Context, handle, turn string,
	fresh statelog.Freshness) (executordomain.SessionRead, error) {
	return call(ctx, x.r, opExecutorSession, nil, executorSessionArgs{Handle: handle, Turn: turn, Fresh: fresh})
}

// SeenSession answers one turn's row as sight shows it ([executordomain.Reader.SeenSession]). A read
// that names no bound is refused here: on the wire it would be a person's, which has none.
func (x ExecutorReads) SeenSession(ctx context.Context, handle, turn string, sight executorkeep.EmailSight,
	fresh statelog.Freshness) (executordomain.SessionRead, error) {
	if !sight.Valid() {
		return executordomain.SessionRead{}, errNoSight
	}
	return call(ctx, x.r, opExecutorSession, nil, executorSessionArgs{Handle: handle, Turn: turn, Sight: sight, Fresh: fresh})
}

// errNoSight is a turn's read of its seat's past that doesn't say which emails the turn may see.
var errNoSight = fmt.Errorf("%w: a turn's read of its seat's sessions names no bound for the emails in them",
	executordomain.ErrInvalid)

// EndedSince answers the turns of a seat that ended while one of its runs
// waited, at the level fresh asks for ([executordomain.Reader.EndedSince]).
func (x ExecutorReads) EndedSince(ctx context.Context, ask executordomain.EndedSinceAsk,
	fresh statelog.Freshness) (executordomain.EndedSince, error) {
	return call(ctx, x.r, opExecutorEndedSince, nil, executorEndedSinceArgs{Ask: ask, Fresh: fresh})
}

// Sessions answers one page of a seat's rows, the latest begun first.
func (x ExecutorReads) Sessions(ctx context.Context, handle, cursor string, limit int,
	fresh statelog.Freshness) (executordomain.Page, error) {
	return call(ctx, x.r, opExecutorSessions, nil,
		executorPageArgs{Handle: handle, Cursor: cursor, Limit: limit, Fresh: fresh})
}

// SeenSessions answers one page of those rows that sight shows ([executordomain.Reader.SeenSessions]),
// and is refused without a bound as [ExecutorReads.SeenSession] is.
func (x ExecutorReads) SeenSessions(ctx context.Context, handle, cursor string, limit int,
	sight executorkeep.EmailSight, fresh statelog.Freshness) (executordomain.Page, error) {
	if !sight.Valid() {
		return executordomain.Page{}, errNoSight
	}
	return call(ctx, x.r, opExecutorSessions, nil,
		executorPageArgs{Handle: handle, Cursor: cursor, Limit: limit, Sight: sight, Fresh: fresh})
}

// SessionsFor answers a seat's sessions that a meet may be about ([executordomain.Reader.SessionsFor]).
func (x ExecutorReads) SessionsFor(ctx context.Context, ask executordomain.SessionsForAsk,
	fresh statelog.Freshness) ([]executordomain.Session, error) {
	return call(ctx, x.r, opExecutorSessionsFor, nil, executorSessionsForArgs{Ask: ask, Fresh: fresh})
}

// Search answers one page of a seat's sessions whose words hold every term of
// ask's query, the latest begun first, at the level fresh asks for.
func (x ExecutorReads) Search(ctx context.Context, handle string, ask executordomain.SessionSearch,
	fresh statelog.Freshness) (executordomain.SearchPage, error) {
	return call(ctx, x.r, opExecutorSearch, nil, executorSearchArgs{Handle: handle, Search: ask, Fresh: fresh})
}

// Expired answers what the retention may remove: at most limit things last
// touched at or before cutoff, the longest untouched first.
func (x ExecutorReads) Expired(ctx context.Context, cutoff time.Time, limit int) (
	[]executordomain.Expiry, error) {
	return call(ctx, x.r, opExecutorExpired, nil, executorListingArgs{At: cutoff, Limit: limit})
}

// Unended answers the turns whose end may have been lost: at most limit that
// never ended and whose last record (a capture, or the begin of a turn that
// captured nothing) was at or before before.
func (x ExecutorReads) Unended(ctx context.Context, before time.Time, limit int) (
	[]executordomain.Expiry, error) {
	return call(ctx, x.r, opExecutorUnended, nil, executorListingArgs{At: before, Limit: limit})
}

// HandlesPage answers one page of the seats holding a row, after after.
func (x ExecutorReads) HandlesPage(ctx context.Context, after string,
	fresh statelog.Freshness) (executordomain.HandlesPage, error) {
	return call(ctx, x.r, opExecutorHandles, nil, executorHandlesArgs{After: after, Fresh: fresh})
}

// Handles answers every seat holding a row, in order, at the level fresh asks
// for, a page at a time: each page is one answer of its own.
func (x ExecutorReads) Handles(ctx context.Context, fresh statelog.Freshness) ([]string, error) {
	var out []string
	for after := ""; ; {
		page, err := x.HandlesPage(ctx, after, fresh)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Handles...)
		if after = page.Next; after == "" {
			return out, nil
		}
	}
}

// SessionHeld answers whether any turn's row names the session id, at the
// level fresh asks for.
func (x ExecutorReads) SessionHeld(ctx context.Context, sessionID string, fresh statelog.Freshness) (bool,
	error) {
	return call(ctx, x.r, opExecutorSessionHeld, nil, executorSessionHeldArgs{SessionID: sessionID, Fresh: fresh})
}

// SealedKeys answers how many sessions sit sealed under each keyring key.
func (x ExecutorReads) SealedKeys(ctx context.Context) (executordomain.SealedCount, error) {
	out, err := call(ctx, x.r, opExecutorSealedKeys, nil, executorSealedArgs{})
	if out.Values == nil && err == nil {
		// The wire leaves an empty map out: answer the empty map the domain
		// answers in-process, so routed and local stay alike.
		out.Values = secrets.KeyCounts{}
	}
	return out, err
}

// HarnessSet answers one harness's files of a seat, contents included, at the
// level fresh asks for.
func (x ExecutorReads) HarnessSet(ctx context.Context, handle, harness string,
	fresh statelog.Freshness) (executordomain.HarnessRead, error) {
	return call(ctx, x.r, opExecutorHarnessSet, nil, executorHarnessArgs{Handle: handle, Harness: harness, Fresh: fresh})
}

// HarnessInstants answers when each part of one harness's set of a seat was last
// changed, at the level fresh asks for.
func (x ExecutorReads) HarnessInstants(ctx context.Context, handle, harness string,
	fresh statelog.Freshness) (executordomain.HarnessInstants, error) {
	return call(ctx, x.r, opExecutorHarnessInstants, nil, executorHarnessArgs{Handle: handle, Harness: harness,
		Fresh: fresh})
}

// HarnessSets answers one page of a seat's harness sets, contents left out,
// after the harness after.
func (x ExecutorReads) HarnessSets(ctx context.Context, handle, after string,
	fresh statelog.Freshness) (executordomain.HarnessPage, error) {
	return call(ctx, x.r, opExecutorHarnessSets, nil, executorHarnessPageArgs{Handle: handle, After: after, Fresh: fresh})
}

// HarnessFile answers one of a seat's harness files whole.
func (x ExecutorReads) HarnessFile(ctx context.Context, handle, harness, path string,
	fresh statelog.Freshness) (executordomain.HarnessFile, error) {
	return call(ctx, x.r, opExecutorHarnessFile, nil,
		executorHarnessFileArgs{Handle: handle, Harness: harness, Path: path, Fresh: fresh})
}

// HarnessSaved answers what the job of launch saved last of a seat's harness files.
func (x ExecutorReads) HarnessSaved(ctx context.Context, handle, harness, launch string,
	fresh statelog.Freshness) (executordomain.HarnessSavedCopies, error) {
	return call(ctx, x.r, opExecutorHarnessSaved, nil, executorHarnessSavedArgs{Handle: handle, Harness: harness,
		Launch: launch, Fresh: fresh})
}

// HarnessUnmerged answers one text of a seat's harness file no run has merged yet.
func (x ExecutorReads) HarnessUnmerged(ctx context.Context, handle, harness, path, digest string,
	fresh statelog.Freshness) (executordomain.HarnessUnmerged, error) {
	return call(ctx, x.r, opExecutorHarnessUnmerged, nil, executorHarnessUnmergedArgs{Handle: handle,
		Harness: harness, Path: path, Digest: digest, Fresh: fresh})
}

// BoxArchive answers the sealed box a turn left, at the level fresh asks for.
func (x ExecutorReads) BoxArchive(ctx context.Context, handle, turn string,
	fresh statelog.Freshness) (executorkeep.BoxArchiveRow, error) {
	return call(ctx, x.r, opExecutorBoxArchive, nil, executorBoxArchiveArgs{Handle: handle, Turn: turn,
		Fresh: fresh})
}

// BoxNaming answers what came of naming row's box, `linearizable`.
func (x ExecutorReads) BoxNaming(ctx context.Context,
	row executorkeep.BoxArchiveRow) (executorkeep.BoxNaming, error) {

	return call(ctx, x.r, opExecutorBoxNaming, nil, row)
}

// AgedBoxArchives answers at most limit sealed boxes the log named strictly
// before cutoff, an instant on its clock, the oldest first.
func (x ExecutorReads) AgedBoxArchives(ctx context.Context, cutoff time.Time,
	limit int) ([]executorkeep.BoxArchiveRow, error) {
	return call(ctx, x.r, opExecutorAgedBoxArchives, nil, executorListingArgs{At: cutoff, Limit: limit})
}

// FollowUps answers a seat's pending follow-ups, at the level fresh asks for.
func (x ExecutorReads) FollowUps(ctx context.Context, handle string,
	fresh statelog.Freshness) ([]executordomain.FollowUp, error) {
	return call(ctx, x.r, opExecutorFollowUps, nil, executorFollowUpsArgs{Handle: handle, Fresh: fresh})
}

// DueFollowUps answers one page of every seat's follow-ups due by at, past
// after.
func (x ExecutorReads) DueFollowUps(ctx context.Context, at time.Time,
	after executordomain.FollowUpCursor) ([]executordomain.FollowUp, error) {
	return call(ctx, x.r, opExecutorDueFollowUps, nil, executorDueFollowUpsArgs{At: at, After: after})
}

// FollowUpsWorkingFor answers one page of every seat's follow-ups working for
// seat, after cursor, at the level fresh asks for.
func (x ExecutorReads) FollowUpsWorkingFor(ctx context.Context, seat, cursor string,
	fresh statelog.Freshness) (executordomain.FollowUpsPage, error) {
	return call(ctx, x.r, opExecutorFollowUpsWorkingFor, nil,
		executorFollowUpsWorkingForArgs{Seat: seat, Cursor: cursor, Fresh: fresh})
}

// ExecutorWrites is the executor log's writes, answered by a data node whose
// copy serves (this one where it does): exactly the domain writer's method
// set, so a consumer cannot tell local from routed.
//
// The engine's alone ([originEngine]): no package that serves a person or a
// model names it (TestNoSurfaceHoldsTheEnginesExecutorWrites). Each write's
// position becomes this node's floor on the log, so the next read, on whichever
// data node answers, includes it.
type ExecutorWrites struct{ r *Router }

// ExecutorWrites answers the executor log's writes.
func (r *Router) ExecutorWrites() ExecutorWrites { return ExecutorWrites{r: r} }

var _ ExecutorWriter = ExecutorWrites{}

// Begin records a turn's first read of its conversation and the base it froze.
func (x ExecutorWrites) Begin(ctx context.Context, c executordomain.Call,
	n executordomain.NewBegin) (executordomain.BeginResult, error) {
	out, err := call(ctx, x.r, opExecutorBegin, nil, executorBeginArgs{Call: c, Begin: n})
	x.r.Observe(out.Position)
	return out, err
}

// Capture records a new object for a live turn's session.
func (x ExecutorWrites) Capture(ctx context.Context, c executordomain.Call,
	n executordomain.NewCapture) (executordomain.CaptureResult, error) {
	out, err := call(ctx, x.r, opExecutorCapture, nil, executorCaptureArgs{Call: c, Capture: n})
	x.r.Observe(out.Position)
	return out, err
}

// End records how a turn ended, and tombstones it.
func (x ExecutorWrites) End(ctx context.Context, c executordomain.Call,
	n executordomain.NewEnd) (statelog.Result, error) {
	return x.written(call(ctx, x.r, opExecutorEnd, nil, executorEndArgs{Call: c, End: n}))
}

// EndLost records a turn whose end was lost as ended `lost`, for the retention.
func (x ExecutorWrites) EndLost(ctx context.Context, c executordomain.Call, handle, conversationKey,
	turn string, before time.Time) (statelog.Result, error) {
	return x.written(call(ctx, x.r, opExecutorEndLost, nil, executorTurnArgs{Call: c, Handle: handle,
		ConversationKey: conversationKey, Turn: turn, At: before}))
}

// DeleteExpired removes one turn's row and tombstone past the retention.
func (x ExecutorWrites) DeleteExpired(ctx context.Context, c executordomain.Call, handle,
	conversationKey, turn string, cutoff time.Time) (statelog.Result, error) {
	return x.written(call(ctx, x.r, opExecutorDeleteExpired, nil, executorTurnArgs{Call: c, Handle: handle,
		ConversationKey: conversationKey, Turn: turn, At: cutoff}))
}

// ExpireRemoval forgets a removed seat's record of its removal past the
// retention.
func (x ExecutorWrites) ExpireRemoval(ctx context.Context, c executordomain.Call, handle string,
	cutoff time.Time) (statelog.Result, error) {
	return x.written(call(ctx, x.r, opExecutorExpireRemoval, nil,
		executorRemovalArgs{Call: c, Handle: handle, Cutoff: cutoff}))
}

// DeleteSeat removes every row of a seat the company removed, for the mailbox
// retirement.
func (x ExecutorWrites) DeleteSeat(ctx context.Context, c executordomain.Call,
	handle string) (statelog.Result, error) {
	return x.written(call(ctx, x.r, opExecutorDeleteSeat, nil, executorSeatArgs{Call: c, Handle: handle}))
}

// ApplyHarnessTurn applies one turn's capture of a seat's harness files onto
// what is kept now.
func (x ExecutorWrites) ApplyHarnessTurn(ctx context.Context, c executordomain.Call,
	t executordomain.HarnessTurn) (executordomain.HarnessResult, error) {
	return x.harness(call(ctx, x.r, opExecutorApplyHarnessTurn, nil, executorHarnessTurnArgs{Call: c, Turn: t}))
}

// RemoveHarnessFile removes one of a seat's harness files, and with it every
// file at or under with.
func (x ExecutorWrites) RemoveHarnessFile(ctx context.Context, c executordomain.Call,
	handle, harness, path string, with []string) (executordomain.HarnessResult, error) {
	return x.harness(call(ctx, x.r, opExecutorRemoveHarnessFile, nil,
		executorHarnessRemoveArgs{Call: c, Handle: handle, Harness: harness, Path: path, With: with}))
}

// RemoveHarnessEntry removes one entry of a seat's harness file.
func (x ExecutorWrites) RemoveHarnessEntry(ctx context.Context, c executordomain.Call,
	handle, harness, path, key string) (executordomain.HarnessResult, error) {
	return x.harness(call(ctx, x.r, opExecutorRemoveHarnessEntry, nil,
		executorHarnessRemoveArgs{Call: c, Handle: handle, Harness: harness, Path: path, Key: key}))
}

// RemoveHarnessUnmerged removes one text of a seat's harness file no run has merged yet.
func (x ExecutorWrites) RemoveHarnessUnmerged(ctx context.Context, c executordomain.Call,
	handle, harness, path, digest string) (executordomain.HarnessResult, error) {
	return x.harness(call(ctx, x.r, opExecutorRemoveHarnessUnmerged, nil,
		executorHarnessDropArgs{Call: c, Handle: handle, Harness: harness, Path: path, Digest: digest}))
}

// harness observes a harness write's position as the next read's floor.
func (x ExecutorWrites) harness(out executordomain.HarnessResult,
	err error) (executordomain.HarnessResult, error) {
	x.r.Observe(out.Position)
	return out, err
}

// NameBoxArchive names the sealed box a turn left.
func (x ExecutorWrites) NameBoxArchive(ctx context.Context, c executordomain.Call,
	n executordomain.NewBoxArchive) (statelog.Result, error) {
	return x.written(call(ctx, x.r, opExecutorNameBoxArchive, nil, executorNameBoxArgs{Call: c, Box: n}))
}

// TakeBoxArchive records the next turn restoring a sealed box.
func (x ExecutorWrites) TakeBoxArchive(ctx context.Context, c executordomain.Call,
	t executordomain.BoxTaker) (statelog.Result, error) {
	return x.written(call(ctx, x.r, opExecutorTakeBoxArchive, nil, takerArgs(c, t)))
}

// ReturnBoxArchive gives a sealed box back from the turn that took it.
func (x ExecutorWrites) ReturnBoxArchive(ctx context.Context, c executordomain.Call,
	t executordomain.BoxTaker) (statelog.Result, error) {
	return x.written(call(ctx, x.r, opExecutorReturnBoxArchive, nil, takerArgs(c, t)))
}

// ReleaseBoxArchive takes a sealed box's row off, for reason.
func (x ExecutorWrites) ReleaseBoxArchive(ctx context.Context, c executordomain.Call, handle,
	conversationKey, turn, holder string, object objstore.Key, reason executorkeep.BoxRelease) (statelog.Result,
	error) {
	return x.written(call(ctx, x.r, opExecutorReleaseBoxArchive, nil, executorBoxActArgs{Call: c,
		Handle: handle, ConversationKey: conversationKey, Turn: turn, Holder: holder, Object: object.String(),
		Reason: reason}))
}

// ResetPlans records a person's reset of a conversation's plans.
func (x ExecutorWrites) ResetPlans(ctx context.Context, c executordomain.Call, handle, conversationKey,
	turn string) (executordomain.PlanResetResult, error) {
	out, err := call(ctx, x.r, opExecutorResetPlans, nil, executorResetPlansArgs{Call: c, Handle: handle,
		ConversationKey: conversationKey, Turn: turn})
	x.r.Observe(out.Position)
	return out, err
}

// SetFollowUp records a follow-up a seat scheduled of its own seat.
func (x ExecutorWrites) SetFollowUp(ctx context.Context, c executordomain.Call,
	n executordomain.NewFollowUp) (executordomain.FollowUpResult, error) {
	out, err := call(ctx, x.r, opExecutorSetFollowUp, nil, executorSetFollowUpArgs{Call: c, FollowUp: n})
	x.r.Observe(out.Position)
	return out, err
}

// CancelFollowUp takes one of a seat's pending follow-ups off.
func (x ExecutorWrites) CancelFollowUp(ctx context.Context, c executordomain.Call, handle string,
	id uuid.UUID) (statelog.Result, error) {
	return x.written(call(ctx, x.r, opExecutorCancelFollowUp, nil,
		executorFollowUpArgs{Call: c, Handle: handle, ID: id}))
}

// FollowUpFired records the engine's fire of a follow-up.
func (x ExecutorWrites) FollowUpFired(ctx context.Context, c executordomain.Call, handle string, id uuid.UUID,
	fire time.Time, label string) (statelog.Result, error) {
	return x.written(call(ctx, x.r, opExecutorFollowUpFired, nil,
		executorFollowUpArgs{Call: c, Handle: handle, ID: id, Fire: fire, Label: label}))
}

// written observes a write's position as the next read's floor.
func (x ExecutorWrites) written(out statelog.Result, err error) (statelog.Result, error) {
	x.r.Observe(out.Position)
	return out, err
}
