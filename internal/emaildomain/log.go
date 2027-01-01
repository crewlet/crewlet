package emaildomain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
)

// Options are what a [Log] is built from. All of them are needed.
type Options struct {
	// Publisher is the log's write authority, and Reader its read authority.
	Publisher *statelog.Publisher
	Reader    *statelog.Reader
	// Keys are the company's keys as they are, and MakeKeys makes first what it lacks of them. ONLY A
	// DECISION HAS THEM MADE: whoever asks a question waits a few seconds for its answer, and a key is
	// several writes one after another, which a busy node may not be through with by then.
	Keys, MakeKeys KeySource
	// Clock is the log's own clock, by which a list says which email waits too long for its answer.
	Clock func(ctx context.Context) (time.Time, error)
	// Limits are what one decision is held to, asked for each anew, but for [book.Limits.Space]. Their
	// clock is the log's own ([book.Limits.Now]), so that no server's clock decides what is due.
	Limits func(ctx context.Context) (book.Limits, error)
	// Room is that space: how many bytes the files of all emails may take.
	//
	// THE END OF A STEP NEVER WAITS FOR IT, neither for its own answer nor behind a decision that does. A
	// file store that says nothing holds whoever asks for as long as they can wait, and an email that
	// arrived would leave once more.
	Room func(ctx context.Context) (int64, error)
}

// Log is the book of all emails over a data node's own rows: internal/email/book's decisions,
// each made on them and written only if no other came in between, and what they say. It never
// has what an email says ([Book] does). A process has one, which decides for its own calls and
// for those of other nodes, since it lets its decisions wait for each other and would race
// itself with two.
type Log struct {
	publisher      *statelog.Publisher
	log            *statelog.Reader
	keys, makeKeys KeySource
	clock          func(ctx context.Context) (time.Time, error)
	limits         func(ctx context.Context) (book.Limits, error)
	room           func(ctx context.Context) (int64, error)

	// turn is held by the decision that is being made.
	turn chan struct{}
}

// NewLog builds it, refusing one that is missing something by its name.
func NewLog(o Options) (*Log, error) {
	for name, missing := range map[string]bool{
		"the log's write authority": o.Publisher == nil, "the log's read authority": o.Reader == nil,
		"the company's keys": o.Keys == nil, "what makes the company's keys": o.MakeKeys == nil,
		"the log's clock": o.Clock == nil, "the limits": o.Limits == nil, "the room for files": o.Room == nil,
	} {
		if missing {
			return nil, fmt.Errorf("emaildomain: the log of all emails needs %s", name)
		}
	}
	return &Log{publisher: o.Publisher, log: o.Reader, keys: o.Keys, makeKeys: o.MakeKeys, clock: o.Clock,
		limits: o.Limits, room: o.Room, turn: make(chan struct{}, 1)}, nil
}

// Decided is what one decision came to.
type Decided struct {
	// Standing is how the email stands afterwards, for a decision about one that comes or goes.
	Standing email.Standing
	// NeedsFile is one that keeps what the email says and was not told where that is stored.
	// Nothing is written then: store it, and ask again ([Book]).
	NeedsFile bool
	// Message is the email that was claimed.
	Message email.Message
	// Gone is how many emails were deleted, and More whether as many again may be left.
	Gone int
	More bool
	// At is where the record of the decision is on the log, and none where nothing was
	// written. Rows from before that know nothing of it.
	At statelog.Position
}

// ---- deciding ----------------------------------------------------------- //

// decision is one of internal/email/book's that changes something.
type decision func(v book.View, l book.Limits) (book.Change, error)

// settle is [Log.decide] for the engine's own calls, made again on rows that hold the whole
// log where it comes to nothing.
//
// NOBODY ARBITRATES A DECISION THAT WRITES NOTHING. This node's rows may lack the very
// record it is about, and a delivery whose end finds no claim is made a second time.
func (l *Log) settle(ctx context.Context, by book.Verb, file *objstore.Object, make decision) (at statelog.Position, err error) {
	at, err = l.decide(ctx, by, file, make)
	if !at.IsZero() || err != nil && !errors.Is(err, email.ErrLost) {
		return at, err
	}
	if err = l.catchUp(ctx); err != nil {
		return at, err
	}
	return l.decide(ctx, by, file, make)
}

// decide makes one decision on this node's rows and publishes the change where they were
// read. Whoever comes second at the broker decides again, on rows that hold the first. file is
// where what the email says is stored: a decision that keeps it and has none is an
// [errNeedsFile], which writes nothing. at is the place of the record, none where the
// decision changes nothing: every node will hold it, unless the error is an [ErrUnsure].
func (l *Log) decide(ctx context.Context, by book.Verb, file *objstore.Object, make decision) (at statelog.Position, err error) {
	keys, err := l.makeKeys(ctx)
	if err != nil {
		return at, fmt.Errorf("emaildomain: get the company's keys for email: %w", err)
	}
	var room int64
	if by != book.VerbEnd && by != book.VerbDelete { // before the turn, which an end may wait for ([Options.Room])
		if room, err = l.room(ctx); err != nil {
			return at, err
		}
	}
	select {
	case l.turn <- struct{}{}:
		defer func() { <-l.turn }()
	case <-ctx.Done():
		return at, ctx.Err()
	}
	var limits book.Limits
	if by != book.VerbDelete { // which is held to none ([book.Delete])
		if limits, err = l.limits(ctx); err != nil {
			return at, err
		}
		limits.Space = room
	}
	// A FRESH ID FOR EACH DECISION. A call that is made again finds its own first one in
	// the rows, which is what the book's states are for, and not in the ledger.
	opID := statelog.NewOpID(time.Now(), "email-"+string(by))
	subject := BookSubject()
	wrote := false
	// besides is what a decision says beside the change it comes to, if any: that the step is
	// over or somebody else's, or that a file has to be stored first. Neither is an error of
	// the write, since the publisher counts each of those as a write that failed.
	var besides error
	res, err := publish(ctx, l.publisher, statelog.Request{
		Subject: subject.framework(), Scope: subject.scope(), OpID: opID, Pattern: statelog.PatternArbitrated,
		Decide: func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			wrote = false
			if unread := vouched(ctx, tx, opID); unread != nil {
				return statelog.Decision{}, unread
			}
			v := newView(ctx, tx, keys)
			var decided book.Change
			if decided, besides = make(v, limits); besides != nil && !errors.Is(besides, email.ErrLost) {
				return statelog.Decision{}, besides
			}
			if len(decided.Files) > 0 {
				if file == nil {
					besides = errNeedsFile
					return statelog.Decision{}, nil
				}
				// BY THIS NODE'S CLOCK, which is no further from the one that made the key than
				// the collector allows for.
				if age := time.Since(file.Key.Minted()); age > objstore.RecordWithin {
					return statelog.Decision{}, fmt.Errorf("%w: %s ago, of at most %s", ErrUploadStale,
						age.Truncate(time.Second), objstore.RecordWithin)
				}
			}
			change, refused := v.change(decided, file)
			if refused != nil || change.empty() {
				return statelog.Decision{}, refused
			}
			wrote = true
			return stamped(stamp, iam.Actor{}, subject, OpChange, opID, change)
		},
	})
	switch {
	case err != nil:
		return at, err
	case res.Outcome == statelog.OutcomeUnknown:
		return at, fmt.Errorf("%w: %s", ErrUnsure, by)
	case wrote:
		at = res.Position
	}
	return at, besides
}

// errNeedsFile is a decision that keeps what an email says, before that is stored.
var errNeedsFile = errors.New("emaildomain: what the email says has to be stored first")

// vouched refuses a decision on a node that holds a record it can't read. The publisher
// refuses to write one there, but asks after the decision, and one that comes to nothing
// would be believed.
func vouched(ctx context.Context, tx *sql.Tx, opID string) error {
	held, holds, err := statelog.DeferredIn(ctx, tx, Domain{}, DomainScope())
	if err != nil || !holds {
		return err
	}
	return &statelog.Unavailable{Reason: statelog.ReasonDeferred, Position: held.Position, OpID: opID,
		Detail: fmt.Sprintf("this node holds %s, so its rows may lack an email, a count or a deletion", held.Told())}
}

// stamped encodes one record inside the snapshot's own transaction, by whom it names, if
// anybody.
func stamped(stamp statelog.Stamp, by iam.Actor, subject Subject, op OpKind, opID string, payload any) (statelog.Decision, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return statelog.Decision{}, fmt.Errorf("emaildomain: encode the %s payload: %w", op, err)
	}
	encoded, err := Encode(Record{Envelope: Envelope{OpID: opID, Subject: subject, Op: op, Gen: stamp.Gen,
		Writer: stamp.Writer}, Mutation: body, Actor: by.Name, ActorKind: by.Kind, OperatorID: by.OperatorID})
	return statelog.Decision{Payload: encoded}, err
}

// publish appends one write, answering a race that was lost every round as this package's
// own error.
func publish(ctx context.Context, publisher *statelog.Publisher, req statelog.Request) (statelog.Result, error) {
	res, err := publisher.Publish(ctx, req)
	if errors.Is(err, statelog.ErrConflict) {
		return res, fmt.Errorf("%w: %w", ErrConflict, err)
	}
	return res, err
}
