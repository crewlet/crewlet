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
