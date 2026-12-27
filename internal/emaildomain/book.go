package emaildomain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/email/book"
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

// decide makes one decision and writes what it changes, body being what its call brought
// to be kept. Without an error the change is on the log, and every node will hold it.
//
// THE BODY IS STORED BEFORE THE RECORD THAT NAMES IT, and only once a decision asks for
// it: most calls bring one that nothing is kept of. So the decision is made once without,
// which writes nothing, and again when the file is safe.
func (b *Book) decide(ctx context.Context, what string, body *File, make decision) error {
	keys, err := b.keys(ctx)
	if err != nil {
		return fmt.Errorf("emaildomain: get the company's keys for email: %w", err)
	}
	err = b.write(ctx, what, keys, nil, make)
	if !errors.Is(err, errNeedsFile) {
		return err
	}
	if body == nil {
		return fmt.Errorf("emaildomain: %s keeps a body, and its call brings none", what)
	}
	object, err := b.files.Keep(ctx, *body)
	if err != nil {
		return fmt.Errorf("emaildomain: store what an email says: %w", err)
	}
	return b.write(ctx, what, keys, &object, make)
}

// write decides on this node's rows and publishes the change where they were read. Whoever
// comes second at the broker decides again, on rows that hold the first.
func (b *Book) write(ctx context.Context, what string, keys *Keys, file *objstore.Object, make decision) error {
	select {
	case b.turn <- struct{}{}:
		defer func() { <-b.turn }()
	case <-ctx.Done():
		return ctx.Err()
	}
	limits, err := b.limits(ctx)
	if err != nil {
		return err
	}
	// A FRESH ID FOR EACH DECISION. A call that is made again finds its own first one in
	// the rows, which is what the book's states are for, and not in the ledger.
	opID := statelog.NewOpID(time.Now(), "email-"+what)
	subject := BookSubject()
	// besides is the error a decision gives beside a change that has to be written.
	var besides error
	res, err := publish(ctx, b.publisher, statelog.Request{
		Subject: subject.framework(), Scope: subject.scope(), OpID: opID, Pattern: statelog.PatternArbitrated,
		Decide: func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			v := newView(ctx, tx, keys)
			decided, err := make(v, limits)
			if err != nil && decided.Empty() {
				return statelog.Decision{}, err
			}
			besides = err
			change, err := v.change(decided, file)
			if err != nil || change.empty() {
				return statelog.Decision{}, err
			}
			return stamped(stamp, subject, OpChange, opID, change)
		},
	})
	if err != nil {
		return err
	}
	if res.Outcome == statelog.OutcomeUnknown {
		return fmt.Errorf("%w: %s", ErrUnsure, what)
	}
	return besides
}

// stamped encodes one record inside the snapshot's own transaction.
func stamped(stamp statelog.Stamp, subject Subject, op OpKind, opID string, payload any) (statelog.Decision, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return statelog.Decision{}, fmt.Errorf("emaildomain: encode the %s payload: %w", op, err)
	}
	encoded, err := Encode(Record{Envelope: Envelope{OpID: opID, Subject: subject, Op: op, Gen: stamp.Gen,
		Writer: stamp.Writer}, Mutation: body})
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
