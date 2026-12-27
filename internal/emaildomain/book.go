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

// Options are what a [Book] is built from. All of them are needed.
type Options struct {
	// Publisher is the log's write authority, and Reader its read authority.
	Publisher *statelog.Publisher
	Reader    *statelog.Reader
	// Moves is what the applier of the same rows tells ([NewApplier]).
	Moves *Moves
	Keys  KeySource
	Files Files
	// Limits are what one decision is held to, asked for each anew. Their clock is the
	// log's own ([book.Limits.Now]), so that no server's clock decides what is due.
	Limits func(ctx context.Context) (book.Limits, error)
}

// Book is the book of all emails on the log: internal/email/book's decisions, each made on
// this node's rows and written only if no other came in between. A process has one, since
// it lets its decisions wait for each other and would race itself with two.
type Book struct {
	publisher *statelog.Publisher
	log       *statelog.Reader
	moves     *Moves
	keys      KeySource
	files     Files
	limits    func(ctx context.Context) (book.Limits, error)

	// turn is held by the decision that is being made.
	turn chan struct{}
}

// NewBook builds the book, refusing one that is missing something by its name.
func NewBook(o Options) (*Book, error) {
	for name, missing := range map[string]bool{
		"the log's write authority": o.Publisher == nil, "the log's read authority": o.Reader == nil,
		"the applier's moves": o.Moves == nil, "the company's keys": o.Keys == nil,
		"the files": o.Files == nil, "the limits": o.Limits == nil,
	} {
		if missing {
			return nil, fmt.Errorf("emaildomain: the book needs %s", name)
		}
	}
	return &Book{publisher: o.Publisher, log: o.Reader, moves: o.Moves, keys: o.Keys, files: o.Files,
		limits: o.Limits, turn: make(chan struct{}, 1)}, nil
}

// ---- deciding ----------------------------------------------------------- //

// decision is one of internal/email/book's that changes something.
type decision func(v book.View, l book.Limits) (book.Change, error)

// settle is [Book.decide] for the engine's own calls, made again on rows that hold the
// whole log where it comes to nothing.
//
// NOBODY ARBITRATES A DECISION THAT WRITES NOTHING. This node's rows may lack the very
// record it is about, and a delivery whose end finds no claim is made a second time.
func (b *Book) settle(ctx context.Context, by book.Verb, body *File, make decision) error {
	wrote, err := b.decide(ctx, by, body, make)
	if wrote || err != nil && !errors.Is(err, email.ErrLost) {
		return err
	}
	if err = b.catchUp(ctx); err != nil {
		return err
	}
	_, err = b.decide(ctx, by, body, make)
	return err
}

// decide makes one decision and writes what it changes, body being what its call brought
// to be kept. wrote is whether it changed anything: that is then on the log, and every node
// will hold it, unless the error is an [ErrUnsure].
//
// THE BODY IS STORED BEFORE THE RECORD THAT NAMES IT, and only once a decision asks for
// it: most calls bring one that nothing is kept of. So the decision is made once without,
// which writes nothing, and again when the file is safe.
func (b *Book) decide(ctx context.Context, by book.Verb, body *File, make decision) (wrote bool, err error) {
	keys, err := b.keys(ctx)
	if err != nil {
		return false, fmt.Errorf("emaildomain: get the company's keys for email: %w", err)
	}
	wrote, err = b.write(ctx, by, keys, nil, make)
	if !errors.Is(err, errNeedsFile) {
		return wrote, err
	}
	if body == nil {
		return false, fmt.Errorf("emaildomain: %s keeps a body, and its call brings none", by)
	}
	object, err := b.files.Keep(ctx, *body)
	if err != nil {
		return false, fmt.Errorf("emaildomain: store what an email says: %w", err)
	}
	return b.write(ctx, by, keys, &object, make)
}

// write decides on this node's rows and publishes the change where they were read. Whoever
// comes second at the broker decides again, on rows that hold the first.
func (b *Book) write(ctx context.Context, by book.Verb, keys *Keys, file *objstore.Object, make decision) (wrote bool, err error) {
	select {
	case b.turn <- struct{}{}:
		defer func() { <-b.turn }()
	case <-ctx.Done():
		return false, ctx.Err()
	}
	var limits book.Limits
	if by != book.VerbDelete { // which is held to none ([book.Delete])
		if limits, err = b.limits(ctx); err != nil {
			return false, err
		}
	}
	// A FRESH ID FOR EACH DECISION. A call that is made again finds its own first one in
	// the rows, which is what the book's states are for, and not in the ledger.
	opID := statelog.NewOpID(time.Now(), "email-"+string(by))
	subject := BookSubject()
	// besides is what a decision says beside the change it comes to, if any: that the step is
	// over or somebody else's, or that a body has to be stored first. Neither is an error of
	// the write, since the publisher counts each of those as a write that failed.
	var besides error
	res, err := publish(ctx, b.publisher, statelog.Request{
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
			if len(decided.Files) > 0 && file == nil {
				besides = errNeedsFile
				return statelog.Decision{}, nil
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
		return false, err
	case res.Outcome == statelog.OutcomeUnknown:
		return wrote, fmt.Errorf("%w: %s", ErrUnsure, by)
	}
	return wrote, besides
}

// errNeedsFile is a decision that keeps a body nobody has stored yet.
var errNeedsFile = errors.New("emaildomain: the body has to be stored first")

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
