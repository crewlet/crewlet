package executordomain

import (
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// The sentinels, each a fact a caller acts on differently.
var (
	// ErrNotFound reports a turn this seat holds no row for.
	ErrNotFound = errors.New("executordomain: not found")

	// ErrTurnEnded reports a write to a turn that has ended, or whose row a
	// retention or a seat's removal took: its tombstone takes no further
	// capture and no second end. For a capture it is no fault of its own: the
	// turn is over.
	ErrTurnEnded = errors.New("executordomain: the turn has ended")

	// ErrStaleCapture reports a capture whose (launch, capture) ordinals are
	// not newer than the turn's row holds: a late or retried capture. Nothing
	// was written, and the newer session stays.
	ErrStaleCapture = errors.New("executordomain: a newer capture of the turn is " +
		"already recorded")

	// ErrUploadStale reports a write naming an object (a session's, a sealed
	// box's, a harness file's) minted longer than objstore.RecordWithin before
	// it was decided: the collector may already be reclaiming it, so it is
	// never named. Upload it again.
	ErrUploadStale = errors.New("executordomain: an uploaded object is too old " +
		"to name")

	// ErrUnknownFormat reports a capture of a harness's files naming a file's
	// format or kind, or an author's kind, this node's build does not know. A
	// NEWER BUILD'S, SO NO REFUSAL FOR GOOD: the same capture asked of a node of
	// that build, or of this one once upgraded, lands, so a caller keeps it and
	// asks again, where [ErrInvalid] says no later try would.
	ErrUnknownFormat = errors.New("executordomain: the capture names a format or kind this " +
		"node's build does not know, so it waits for a node that does")

	// ErrObjectNotHeld reports a harness write whose record would name an object
	// this node's object store holds no bytes of yet: naming it would replace a
	// good stored copy with one nobody can open. Nothing was written, and the
	// same write lands once the store holds it (a copy between stores still
	// under way, or a node of the right one).
	ErrObjectNotHeld = errors.New("executordomain: this node's object store does not hold " +
		"an object the write names yet")

	// ErrSeatRemoved reports a late apply of a harness's files whose job
	// started before its seat was last removed ([HarnessTurn.FiledAt]): a new seat
	// of the same handle is not given the old one's memory. No later try lands.
	ErrSeatRemoved = errors.New("executordomain: the seat was removed after the " +
		"job started")

	// ErrOverBudget reports a capture the seat's byte budget cannot hold even
	// with every ended session no live turn holds as its base released: the
	// live turns and their bases already fill it. Nothing was written; the
	// turn's next launch starts from the session its row names, or fresh.
	ErrOverBudget = errors.New("executordomain: the seat's session budget cannot " +
		"hold this capture")

	// ErrCarryGone reports a capture carrying a media object neither the
	// turn's own row nor the base that row holds names any more: a
	// retirement or the retention took it since the keep read the rows.
	// Nothing was written; upload the media fresh and capture again.
	ErrCarryGone = errors.New("executordomain: a media object the capture carries " +
		"is no longer named by its turn or its base")

	// ErrNotDue reports a retention delete of a turn that is no longer past
	// the cutoff (captured again since it was listed), one a live turn holds
	// as its base, or one no longer there.
	ErrNotDue = errors.New("executordomain: the session is not past its retention")

	// ErrUnreadable reports a session's object that cannot be read back as
	// the session its row names: gone from the store, its bytes not the
	// ones it was stored with, or sealed under a keyring key this node no
	// longer holds. A restorer reads it as NO SESSION and starts the turn
	// fresh with the account of the turns before it, never as a failed
	// launch.
	ErrUnreadable = errors.New("executordomain: the session's object cannot be read")

	// ErrUnanswered reports a sealed object no byte of which came from the object
	// store: refused, timed out or failed before the first. It says nothing of the
	// object, where one that began and broke off may be one that never comes whole.
	ErrUnanswered = errors.New("executordomain: the object store gave none of the object")

	// ErrConflict reports a write that lost its compare-and-set every round:
	// something kept changing the conversation, or the harness's files.
	ErrConflict = errors.New("executordomain: what this write decides from kept " +
		"changing under it")

	// ErrNoObjects reports a harness write on a node that runs no object
	// store ([WriterDeps.Objects]): a file past its record's room is kept in
	// one, and a merge reads a kept one back from it.
	ErrNoObjects = errors.New("executordomain: this node runs no object store, which a seat's " +
		"harness files are kept in past a record's room: configure store.objects")

	// ErrInvalid reports a write whose input the domain refuses, naming the
	// field and what to change.
	ErrInvalid = errors.New("executordomain: invalid")

	// ErrIncomplete reports a listing this node's rows cannot answer whole:
	// it holds a record of the log it could not decode, whose rows may be
	// the very ones asked about. Another node, or this one once a build that
	// reads the record has applied it, answers.
	ErrIncomplete = errors.New("executordomain: this node may be missing rows the " +
		"answer needs")

	// ErrBoxArchiveTaken reports a take of a sealed box that another turn took
	// since its taker read it, or whose taker the log does not hold as a live turn
	// continuing the archived one's session, its begin unwritten among them.
	// Either passes, so it says nothing of the box: the
	// taker tries again, and starts in a new one only once the row is gone.
	ErrBoxArchiveTaken = errors.New("executordomain: the sealed box is not this turn's to take now")

	// ErrBoxArchiveNamed is a turn whose sealed box is named already, beside
	// [ErrInvalid]: a turn's box is sealed once.
	ErrBoxArchiveNamed = errors.New("executordomain: the turn's sealed box is named already")

	// ErrBoxArchivePassed is a name asked again whose first try landed, and whose
	// row is gone since: the box was restored elsewhere, or released.
	ErrBoxArchivePassed = errors.New("executordomain: the sealed box was named, and is gone since")
)

// PartOfSkillError is a delete of one file of a skill directory alone: the
// directory and every file under it are one entry ([executorkeep.SkillDir]),
// so Skill, the directory, is what to delete instead. It is an [ErrInvalid].
type PartOfSkillError struct {
	Path  string
	Skill string
}

func (e *PartOfSkillError) Error() string {
	return fmt.Sprintf("executordomain: %q is part of the skill %q, which is deleted whole: delete %q",
		e.Path, e.Skill, e.Skill)
}

func (e *PartOfSkillError) Unwrap() error { return ErrInvalid }

// TakenError is a read of a turn whose row a later turn's end took: how it ended,
// as is kept for a run that waited ([Reader.EndedSince]), and CarriedIn, the head of
// its conversation now, whose session carries it on, "" where it has none. It is an
// [ErrNotFound]: the turn keeps no session.
type TakenError struct {
	Handle, Turn string
	Ending       executorkeep.Ending
	CarriedIn    string

	// Emails is what the turn held of its agent's emails ([Session.Emails]).
	Emails executorkeep.EmailHeld
}

func (e *TakenError) Error() string {
	return fmt.Sprintf("%v: %s's turn %s, whose row a later turn's end took", ErrNotFound, e.Handle, e.Turn)
}

func (e *TakenError) Unwrap() error { return ErrNotFound }

// invalid is an [ErrInvalid] naming what to change.
func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// checkText refuses a text field outside its bounds.
func checkText(field, value string, maxBytes int) error {
	switch {
	case !utf8.ValidString(value):
		return invalid("%s is not valid UTF-8", field)
	case len(value) > maxBytes:
		return invalid("%s is %d bytes and the maximum is %d", field, len(value), maxBytes)
	}
	return nil
}
