package emaildomain

import (
	"errors"
	"fmt"
)

// The sentinels: each is a fact a caller acts on differently. What a decision says of an
// email itself is in its standing and in internal/email's own errors.
var (
	// ErrNotFound reports an email the book does not hold, or no longer.
	ErrNotFound = errors.New("emaildomain: no such email")

	// ErrUnreadable reports a stored value the company's key for email does not open.
	ErrUnreadable = errors.New("emaildomain: a stored value does not open under the company's key for email")

	// ErrUnsure reports a decision whose record may be on the log and may not. Whoever
	// asked for it asks again, and finds in the rows whether it was made.
	ErrUnsure = errors.New("emaildomain: nobody can say whether this was written")

	// ErrConflict reports a write that lost its compare-and-set every round.
	ErrConflict = errors.New("emaildomain: the book kept changing under this write")

	// ErrInvalid reports a write or a query whose input the domain refuses, naming the
	// field and what to change.
	ErrInvalid = errors.New("emaildomain: invalid")
)

// invalid is an [ErrInvalid] naming what to change.
func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}
