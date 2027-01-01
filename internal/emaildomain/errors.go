package emaildomain

import (
	"errors"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/statelog"
)

// The sentinels: each is a fact a caller acts on differently. What a decision says of an
// email itself is in its standing and in internal/email's own errors, and an email that is
// not in the book is an [email.ErrLost].
var (
	// ErrUnreadable reports what is stored of an email and can't be read: the company's key
	// for email does not open it, or its file is gone or broken. No second try helps.
	ErrUnreadable = errors.New("emaildomain: what is stored of an email can't be read with the company's key for email")

	// ErrUnsure reports a decision whose record may be on the log and may not. Whoever
	// asked for it asks again, and finds in the rows whether it was made.
	ErrUnsure = errors.New("emaildomain: nobody can say whether this was written")

	// ErrUploadStale reports a file that was stored so long ago that no record may name it any
	// more (objstore.RecordWithin): the object store may have deleted it. Nothing is written, and
	// whoever has the email stores it again.
	ErrUploadStale = errors.New("emaildomain: what an email says was stored too long ago for a record to name it")

	// ErrConflict reports a write that lost its compare-and-set every round.
	ErrConflict = errors.New("emaildomain: the company's emails kept changing under this write")

	// ErrInvalid reports a write or a query whose input the domain refuses, naming the
	// field and what to change.
	ErrInvalid = errors.New("emaildomain: invalid")

	// ErrNoKeys reports a company that lacks a key for email: nobody has made one yet, or it was
	// lost. Which of the two it is the book says ([Log.read]).
	ErrNoKeys = errors.New("emaildomain: the company has no keys for email, which a node with its data makes once they are needed")

	// ErrKeyDeleted reports a company whose book holds something and that lacks a key all the same.
	// None is made in its place, since a new one opens nothing of the book and finds nothing in it.
	ErrKeyDeleted = fmt.Errorf("emaildomain: a key of the company's emails (%s or %s) was deleted from the secret "+
		"store, and they can't be opened without it. Restore the secrets from a backup "+
		"(docs/guides/backup.md, Restoring)", ContentKeyName, LookupKeyName)
)

// invalid is an [ErrInvalid] naming what to change.
func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Sentence is a refusal of this domain worded for whoever reads it. The state log's own
// refusals take the framework's words for a person ([statelog.Sentence]); every other loses
// the package and class words it opens with, which say nothing about what to change.
func Sentence(err error) string {
	if said, ok := statelog.Sentence(err); ok {
		return said
	}
	text := strings.ReplaceAll(err.Error(), ErrInvalid.Error()+": ", "")
	return strings.ReplaceAll(text, "emaildomain: ", "")
}
