package book

import (
	"errors"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailtext"
)

var errNotYet = errors.New("book: this decision is not written")

// Look is how an email that is coming stands, before any model is asked: whether it is in
// the book already, whether it answers an email of ours, whether its writer is new or shut
// out, and whether there is room for it. It changes nothing.
func Look(v View, l Limits, a email.Arrival) (email.Standing, error) {
	return email.Standing{}, errNotYet
}

// Take decides what becomes of an email that came in, once a rule or the check has spoken
// or was asked in vain. Whoever brought it may be told yes only when the change is written
// and its Standing says accepted, held, handed, answered or closed.
func Take(v View, l Limits, a email.Arrival) (Change, email.Standing, error) {
	return Change{}, email.Standing{}, errNotYet
}

// Returned is the email of ours that has this return address, or [email.ErrNobody].
func Returned(v View, to mailtext.Address) (uuid.UUID, error) { return uuid.Nil, errNotYet }

// Write decides what becomes of an email an agent wrote. The Standing says what stands
// there afterwards: the draft, or whatever kept it from being saved.
func Write(v View, l Limits, d email.Draft) (Change, email.Standing, error) {
	return Change{}, email.Standing{}, errNotYet
}

// Said is how an email that goes out stands, and whether its check has said its word. It is
// what waits for one ask.
func Said(r Row) (email.Standing, bool) { return email.Standing{}, false }

// Close ends the promise to answer an email, and those of the earlier ones of its thread
// that its agent has. noMail notes that nobody writes first to that address any more.
func Close(v View, l Limits, id uuid.UUID, noMail bool) (Change, error) {
	return Change{}, errNotYet
}

// Due is what can be worked now, the longest due first.
func Due(v View, l Limits, r email.Ripe) ([]email.Message, error) { return nil, errNotYet }

// Claim takes the next step of an email that waits for its check or for its delivery. by
// names this one claim and no other. ITS CHANGE IS WRITTEN ALSO WHERE THE ERROR IS
// [email.ErrLost]: the step is then not the caller's, and the change says what became of
// the email instead.
func Claim(v View, l Limits, id uuid.UUID, by string) (Change, email.Message, error) {
	return Change{}, email.Message{}, errNotYet
}

// Ahead asks whether the last bytes of a delivery may go. Without a nil error they may not.
func Ahead(v View, l Limits, id uuid.UUID, by string) (Change, error) { return Change{}, errNotYet }

// End says how a step ended: a wake, a check, a delivery, or that its agent was told.
func End(v View, l Limits, id uuid.UUID, by string, o email.Outcome) (Change, error) {
	return Change{}, errNotYet
}

// Picks is whether f names r. The empty filter names nothing.
func Picks(v View, f email.Filter, r Row) bool { return false }

// Delete is what becomes of rows that f named.
func Delete(v View, l Limits, f email.Filter, rows []Row) (Change, error) { return Change{}, errNotYet }

// Used is how much of each limit is used up: the whole company's, then each agent's.
func Used(v View, l Limits) ([]email.Used, error) { return nil, errNotYet }

// Prints are the two digests an email is known again by: same tells it from every other
// email, and word tells what its check was asked from everything else it could be asked.
func Prints(a email.Arrival) (same, word [32]byte) { return same, word }

// MailService is whether anybody can get an address at domain, as at Gmail.
func MailService(domain string) bool { return false }
