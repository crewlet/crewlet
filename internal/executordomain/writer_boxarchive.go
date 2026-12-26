package executordomain

import (
	"context"
	"database/sql"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
)

// BoxArchiveOpID is the operation one act on a sealed box is published under:
// the seat, the turn, the act, its object and what the act adds (a take's or a
// return's turn and the row's version it read, a release's reason and holder), minted at the object's own minting, which every
// retry of the act shares and no other act does.
func BoxArchiveOpID(handle, turn string, act BoxArchiveAct, object objstore.Key, part string) string {
	return statelog.DeriveOpID(object.Minted(), "executor-box-archive", "crewlet.executor",
		handle, turn, string(act), object.String(), part)
}

// NewBoxArchive is one sealed box to name for its turn: its object already
// uploaded, sealed under [BoxArchiveAAD].
type NewBoxArchive struct {
	Handle          string
	Turn            string
	ConversationKey string

	Object objstore.Object

	Base     executorkeep.BoxBase
	BaseKey  string
	ImageID  string
	Harness  string
	Cell     string
	Setup    string
	BoxSince time.Time

	// LeftOut are the paths its box's credential scan removed, at most
	// [executorkeep.BoxLeftOutMax], and LeftOutMore how many more.
	LeftOut     []string `untrusted:"name"`
	LeftOutMore int

	// MemoryLaunch is the digest of its box's last launch's memory record, ""
	// for none: a SHA-256, in hex.
	MemoryLaunch string

	// Budget is the seat's box archive budget as the revision the fleet runs
	// states it: no smaller than [executorkeep.BoxArchiveMaxBytes].
	Budget int64
}

// NewBoxArchiveOf is the name of row's sealed box under the seat's budget:
// every field the row's name records, so the engine's port drops none of the
// sandbox's row on its way to the log.
func NewBoxArchiveOf(row executorkeep.BoxArchiveRow, budget int64) NewBoxArchive {
	return NewBoxArchive{Handle: row.Handle, Turn: row.Turn, ConversationKey: row.ConversationKey,
		Object: row.Object, Base: row.Base, BaseKey: row.BaseKey, ImageID: row.ImageID, Harness: row.Harness,
		Cell: row.Cell, Setup: row.Setup, BoxSince: row.BoxSince, LeftOut: row.LeftOut,
		LeftOutMore: row.LeftOutMore, MemoryLaunch: row.MemoryLaunch, Budget: budget}
}

// validate refuses an archive the rows could not name.
func (n NewBoxArchive) validate() error {
	if err := checkTurn(n.Handle, n.Turn, n.ConversationKey, ""); err != nil {
		return err
	}
	switch {
	case n.ConversationKey == "":
		return invalid("a sealed box names its conversation: only a conversation's next turn restores it")
	case n.Object.Key.IsZero():
		return invalid("a sealed box names its object")
	case n.Object.Size <= 0 || n.Object.Size > executorkeep.BoxArchiveMaxBytes:
		return invalid("a sealed box is %d bytes, and is held to 1..%d", n.Object.Size,
			executorkeep.BoxArchiveMaxBytes)
	case !n.Base.Valid():
		return invalid("base %q is not one of delta, whole", n.Base)
	case n.Base == executorkeep.BoxBaseDelta && n.BaseKey == "":
		return invalid("a delta names the cached home it is held against")
	case n.Harness == "" || n.Cell == "" || n.Setup == "":
		return invalid("a sealed box names the harness, cell and setup its restore must match")
	case n.BoxSince.IsZero():
		return invalid("a sealed box names its box's date, which its age counts from")
	case n.MemoryLaunch != "" && !lowerSHA256(n.MemoryLaunch):
		return invalid("a sealed box's memory record digest %q is no SHA-256 in lowercase hex", n.MemoryLaunch)
	case len(n.LeftOut) > executorkeep.BoxLeftOutMax || n.LeftOutMore < 0:
		return invalid("a sealed box names at most %d paths it left out, and counts the rest",
			executorkeep.BoxLeftOutMax)
	case n.Budget < executorkeep.BoxArchiveMaxBytes:
		return invalid("the seat's box archive budget is %d bytes, below one box at its bound (%d)",
			n.Budget, executorkeep.BoxArchiveMaxBytes)
	}
	return nil
}

// lowerSHA256 reports whether s is a SHA-256 in lowercase hex.
func lowerSHA256(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 32 && hex.EncodeToString(b) == s
}

// NameBoxArchive names the sealed box a turn left, under the operation
// [BoxArchiveOpID] derives for it, releasing the seat's oldest archives where
// they pass its budget. Refused at the decide: an object minted longer than
// objstore.RecordWithin ago ([ErrUploadStale]); a turn whose row names no
// session or another conversation ([ErrNotFound]); and one that already has
// an archive ([ErrInvalid]: a box is sealed once). The apply may still write
// nothing, so it reads the row back: [ErrNotFound] where it did not land, and
// [ErrBoxArchivePassed] for a repeat whose first landed and whose row is gone since.
func (w *Writer) NameBoxArchive(ctx context.Context, c Call, n NewBoxArchive) (statelog.Result, error) {
	if err := c.validate(); err != nil {
		return statelog.Result{}, err
	}
	if err := n.validate(); err != nil {
		return statelog.Result{}, err
	}
	p := BoxArchive{Handle: n.Handle, Turn: n.Turn, ConversationKey: n.ConversationKey,
		Act: BoxArchiveName, Object: n.Object.Key.String(), ObjectHash: string(n.Object.Hash),
		ObjectSize: n.Object.Size, Base: n.Base, BaseKey: n.BaseKey, ImageID: n.ImageID, Harness: n.Harness,
		Cell: n.Cell, Setup: n.Setup, BoxSince: n.BoxSince.UTC(), Budget: n.Budget, LeftOut: n.LeftOut,
		LeftOutMore: n.LeftOutMore, MemoryLaunch: n.MemoryLaunch}
	subject := ConversationSubject(n.Handle, n.ConversationKey, n.Turn)
	scope := seatScope(n.Handle)
	res, err := publish(ctx, w.publisher, request(subject, scope, c.OpID,
		func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			at := w.now()
			if at.Sub(n.Object.Key.Minted()) > objstore.RecordWithin {
				return statelog.Decision{}, fmt.Errorf("%w: %s's box of turn %s", ErrUploadStale,
					n.Handle, n.Turn)
			}
			session, found, readErr := readSession(ctx, tx, n.Handle, n.Turn)
			switch {
			case readErr != nil:
				return statelog.Decision{}, readErr
			case !found || !session.hasObject || session.conversationKey != n.ConversationKey:
				return statelog.Decision{}, fmt.Errorf("%w: %s's turn %s keeps no session of conversation %s",
					ErrNotFound, n.Handle, n.Turn, n.ConversationKey)
			}
			switch _, named, readErr := readArchive(ctx, tx, n.Handle, n.Turn); {
			case readErr != nil:
				return statelog.Decision{}, readErr
			case named:
				return statelog.Decision{}, fmt.Errorf("%w: %w", ErrBoxArchiveNamed,
					invalid("%s's box of turn %s is sealed already", n.Handle, n.Turn))
			}
			return decision(stamp, c.By, subject, OpBoxArchive, scope, c.OpID, p, at)
		}))
	if err != nil || res.Outcome != statelog.OutcomeApplied {
		return res, err
	}
	row, found, err := w.archive(ctx, n.Handle, n.Turn)
	switch {
	case err != nil:
		return res, err
	case found && row.Object.Key == n.Object.Key:
		return res, nil
	case res.Collapsed:
		return res, fmt.Errorf("%w: %s's box of turn %s", ErrBoxArchivePassed, n.Handle, n.Turn)
	}
	return res, fmt.Errorf("%w: %s's box of turn %s was not named: its session was released "+
		"since the decide", ErrNotFound, n.Handle, n.Turn)
}

// BoxTaker is a turn taking one sealed box for its restore, or giving it back.
type BoxTaker struct {
	Handle          string
	Turn            string // whose box it is
	ConversationKey string
	Object          objstore.Key

	// By is the turn; Held the one that held the box, and Seen the row's version, as
	// By read the row before its act ([executorkeep.BoxArchiveRow.TakenBy], Version).
	By, Held string
	Seen     int64

	// Tries is what a return leaves counted ([executorkeep.BoxArchiveRow.Tries]).
	Tries int
}

// BoxTakerOf is by as the taker of row, as it read it.
func BoxTakerOf(row executorkeep.BoxArchiveRow, by string) BoxTaker {
	return BoxTaker{Handle: row.Handle, Turn: row.Turn, ConversationKey: row.ConversationKey,
		Object: row.Object.Key, By: by, Held: row.TakenBy, Seen: row.Version}
}

// validate refuses a taker the applier could make nothing of.
func (t BoxTaker) validate() error {
	if err := checkTurn(t.Handle, t.Turn, t.ConversationKey, ""); err != nil {
		return err
	}
	switch {
	case !canonicalTurn(t.By) || t.By == t.Turn:
		return invalid("the taker %q is not another turn's canonical id", t.By)
	case t.Held != "" && !canonicalTurn(t.Held):
		return invalid("the holder %q is no turn's canonical id", t.Held)
	case t.Tries < 0:
		return invalid("a sealed box cannot count %d restores", t.Tries)
	}
	return nil
}

// TakeBoxArchive records t.By as the turn restoring the sealed box t.Turn left, one
// restore more counted, where the row still names t.Object, t.By's row is live and
// continues that turn's session, and no other turn than t.Held holds it, which t.By
// judged over: the log cannot tell, since a turn's end may never reach it while the
// run row says at once. Under [BoxArchiveOpID]. A take that did not land is
// [ErrBoxArchiveTaken], which says which of the two it was and passes by itself, or
// [ErrNotFound] where the row is gone. A turn whose launch died in its restore takes again,
// counted again; a retry of one take finds the row its own by an act since t.Seen, and
// writes nothing.
func (w *Writer) TakeBoxArchive(ctx context.Context, c Call, t BoxTaker) (statelog.Result, error) {
	res, err := w.actOnArchive(ctx, c, t, BoxArchiveTake,
		func(row executorkeep.BoxArchiveRow, found bool) (tries int, write bool, err error) {
			if !found {
				return 0, false, fmt.Errorf("%w: %s's box archive of turn %s", ErrNotFound, t.Handle, t.Turn)
			}
			mine := row.TakenBy == t.By && row.Version == t.Seen
			return row.Tries + 1, mine || row.TakenBy != t.By && row.TakenBy == t.Held, nil
		})
	if err != nil || res.Outcome != statelog.OutcomeApplied {
		return res, err
	}
	row, found, err := w.archive(ctx, t.Handle, t.Turn)
	switch {
	case err != nil:
		return res, err
	case !found:
		return res, fmt.Errorf("%w: %s's box archive of turn %s", ErrNotFound, t.Handle, t.Turn)
	case row.TakenBy == t.By:
		return res, nil
	case row.TakenBy == t.Held:
		return res, fmt.Errorf("%w: the log does not hold %s's turn %s as a live one continuing turn %s, "+
			"whose box it is", ErrBoxArchiveTaken, t.Handle, t.By, t.Turn)
	}
	return res, fmt.Errorf("%w: %s's turn %s took the box of turn %s first", ErrBoxArchiveTaken,
		t.Handle, row.TakenBy, t.Turn)
}

// ReturnBoxArchive gives the sealed box t.Turn left back from t.By to the conversation's
// next turn, t.Tries counted from then on, under [BoxArchiveOpID]: where the row is t.By's,
// or nobody's and unchanged since t.Seen, whose count alone moves. Any other is left, and no
// error: a return that lands late finds what a later turn did with the box, and moves no
// count of it.
func (w *Writer) ReturnBoxArchive(ctx context.Context, c Call, t BoxTaker) (statelog.Result, error) {
	return w.actOnArchive(ctx, c, t, BoxArchiveReturn,
		func(row executorkeep.BoxArchiveRow, found bool) (tries int, write bool, err error) {
			return t.Tries, found && (row.TakenBy == t.By || row.TakenBy == "" && row.Version == t.Seen), nil
		})
}

// actOnArchive publishes act of t.By on the archive t names, decided on its row as the
// decide's snapshot holds it: decide answers what the act counts, and whether to write one.
func (w *Writer) actOnArchive(ctx context.Context, c Call, t BoxTaker, act BoxArchiveAct,
	decide func(row executorkeep.BoxArchiveRow, found bool) (tries int, write bool, err error),
) (statelog.Result, error) {

	if err := c.validate(); err != nil {
		return statelog.Result{}, err
	}
	if err := t.validate(); err != nil {
		return statelog.Result{}, err
	}
	subject := ConversationSubject(t.Handle, t.ConversationKey, t.Turn)
	scope := seatScope(t.Handle)
	return publish(ctx, w.publisher, request(subject, scope, c.OpID,
		func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			row, found, err := readArchive(ctx, tx, t.Handle, t.Turn)
			if err != nil {
				return statelog.Decision{}, err
			}
			tries, write, err := decide(row, found && row.Object.Key == t.Object)
			if err != nil || !write {
				return statelog.Decision{}, err
			}
			return decision(stamp, c.By, subject, OpBoxArchive, scope, c.OpID, BoxArchive{Handle: t.Handle,
				Turn: t.Turn, ConversationKey: t.ConversationKey, Act: act, Object: t.Object.String(),
				By: t.By, Held: &BoxHeld{By: heldAsRead(act, t.Held), Tries: tries}}, w.now())
		}))
}

// heldAsRead is the holder a record of act names: a return's is its own turn, which it says.
func heldAsRead(act BoxArchiveAct, holder string) string {
	if act == BoxArchiveReturn {
		return ""
	}
	return holder
}

// ReleaseBoxArchive takes the row of the sealed box turn left off, where it
// still names object and is held by holder ("" for nobody), for reason, under
// [BoxArchiveOpID]. A row already gone, or another turn's by now, is no error:
// what a release wants is done, or no longer its to do.
func (w *Writer) ReleaseBoxArchive(ctx context.Context, c Call, handle, conversationKey, turn, holder string,
	object objstore.Key, reason executorkeep.BoxRelease) (statelog.Result, error) {

	if err := c.validate(); err != nil {
		return statelog.Result{}, err
	}
	if err := checkTurn(handle, turn, conversationKey, ""); err != nil {
		return statelog.Result{}, err
	}
	if holder != "" && !canonicalTurn(holder) {
		return statelog.Result{}, invalid("the holder %q is no turn's canonical id", holder)
	}
	if !reason.Valid() || reason == executorkeep.BoxReleaseSession || reason == executorkeep.BoxReleaseOverBudget {
		return statelog.Result{}, invalid("release reason %q is not one a release record names", reason)
	}
	p := BoxArchive{Handle: handle, Turn: turn, ConversationKey: conversationKey,
		Act: BoxArchiveRelease, Object: object.String(), Reason: reason}
	if holder != "" {
		p.Held = &BoxHeld{By: holder}
	}
	subject := ConversationSubject(handle, conversationKey, turn)
	scope := seatScope(handle)
	return publish(ctx, w.publisher, request(subject, scope, c.OpID,
		func(tx *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			row, found, readErr := readArchive(ctx, tx, handle, turn)
			switch {
			case readErr != nil:
				return statelog.Decision{}, readErr
			case !found || row.Object.Key != object || row.TakenBy != holder:
				return statelog.Decision{}, nil
			}
			return decision(stamp, c.By, subject, OpBoxArchive, scope, c.OpID, p, w.now())
		}))
}

// archive reads one turn's archive back off this node's rows, as a write's
// own read-back.
func (w *Writer) archive(ctx context.Context, handle, turn string) (executorkeep.BoxArchiveRow, bool, error) {
	var (
		row   executorkeep.BoxArchiveRow
		found bool
	)
	err := w.db.Read(ctx, func(tx *sql.Tx) (readErr error) {
		row, found, readErr = readArchive(ctx, tx, handle, turn)
		return readErr
	})
	return row, found, err
}
