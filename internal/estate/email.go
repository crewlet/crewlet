package estate

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE BOOK OF ALL EMAILS AS OPERATIONS: every decision about one and every answer
// (internal/email/book), made on a data node's rows for whichever node asks.
//
// NO QUESTION HOLDS WHAT AN EMAIL SAYS: the asking node seals and stores the file itself
// ([emaildomain.Book]), and a digest and a length cross in place of a text. Who writes to whom
// and under which subject does cross, as a page's title and a person's address do.
//
// EVERY WRITE MAY BE ASKED TWICE, since a decision finds its own first one in the rows. A claim
// or a delivery's last bytes are refused the second time, which costs a wait and never a second
// copy; a deletion then counts only what the first one left. NOBODY WAITS HERE FOR A CHECK
// ([opEmailSaid]): an answer that waited for a model would hold one of the few that a node gives.

// EmailReader is what the rows say of emails.
type EmailReader interface {
	Look(ctx context.Context, a email.Arrival) (email.Standing, error)
	Returned(ctx context.Context, to mailtext.Address) (uuid.UUID, error)
	Said(ctx context.Context, id uuid.UUID) (s email.Standing, said bool, err error)
	Due(ctx context.Context, r email.Ripe) ([]email.Message, error)
	File(ctx context.Context, id uuid.UUID) (objstore.Object, error)
	List(ctx context.Context, f email.Filter) (shown []email.Message, more bool, err error)
	Used(ctx context.Context) ([]email.Used, error)
	WayIn(ctx context.Context) (last time.Time, err error)
}

// EmailWriter is every decision that changes something.
type EmailWriter interface {
	Take(ctx context.Context, a email.Arrival, file *objstore.Object) (emaildomain.Decided, error)
	Write(ctx context.Context, d email.Draft, file *objstore.Object) (emaildomain.Decided, error)
	Close(ctx context.Context, id uuid.UUID, noMail bool) (emaildomain.Decided, error)
	Claim(ctx context.Context, seen email.Message, by string) (emaildomain.Decided, error)
	Ahead(ctx context.Context, id uuid.UUID, by string) (emaildomain.Decided, error)
	End(ctx context.Context, id uuid.UUID, by string, o email.Outcome) (emaildomain.Decided, error)
	Delete(ctx context.Context, f email.Filter, goesOn bool) (emaildomain.Decided, error)
}

// The domain's own side is what a data node serves the log with.
var (
	_ EmailReader = (*emaildomain.Log)(nil)
	_ EmailWriter = (*emaildomain.Log)(nil)
)

// EmailHalf is the email log a data node serves; a nil writer beside a reader is a node that
// publishes nothing, whose writes move on to one that does.
type EmailHalf struct {
	Reader EmailReader
	Writer EmailWriter
}

// emailReader is the half's reader, or [errNoHalf].
func (b Backend) emailReader() (EmailReader, error) {
	if b.Email.Reader == nil {
		return nil, errNoHalf
	}
	return b.Email.Reader, nil
}

// emailWriter is the half's writer, or [errNoHalf].
func (b Backend) emailWriter() (EmailWriter, error) {
	if b.Email.Writer == nil {
		return nil, errNoHalf
	}
	return b.Email.Writer, nil
}

// ---- the reads ------------------------------------------------------------ //

type emailLookArgs struct{ Arrival email.Arrival }

var opEmailLook = define("email.look", opRead, emailDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a emailLookArgs) (email.Standing, error) {
		r, err := b.emailReader()
		if err != nil {
			return email.Standing{}, err
		}
		return r.Look(ctx, a.Arrival)
	}).oneAnswer()

type emailReturnedArgs struct{ To mailtext.Address }

var opEmailReturned = define("email.returned", opRead, emailDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a emailReturnedArgs) (uuid.UUID, error) {
		r, err := b.emailReader()
		if err != nil {
			return uuid.Nil, err
		}
		return r.Returned(ctx, a.To)
	}).oneAnswer()

// emailArgs names one email.
type emailArgs struct{ ID uuid.UUID }

// emailSaid is how an email that goes out stands, and whether its check has said its word.
type emailSaid struct {
	Standing email.Standing
	Said     bool
}

var opEmailSaid = define("email.said", opRead, emailDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a emailArgs) (emailSaid, error) {
		r, err := b.emailReader()
		if err != nil {
			return emailSaid{}, err
		}
		s, said, err := r.Said(ctx, a.ID)
		return emailSaid{Standing: s, Said: said}, err
	}).oneAnswer()

type emailDueArgs struct{ Ripe email.Ripe }

var opEmailDue = define("email.due", opRead, emailDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a emailDueArgs) ([]email.Message, error) {
		r, err := b.emailReader()
		if err != nil {
			return nil, err
		}
		return r.Due(ctx, a.Ripe)
	}).rowsTo(statelog.AnswerBytes)

// WHERE ITS FILE LIES, never what it says: the asking node opens it with the company's key.
var opEmailFile = define("email.file", opRead, emailDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a emailArgs) (objstore.Object, error) {
		r, err := b.emailReader()
		if err != nil {
			return objstore.Object{}, err
		}
		return r.File(ctx, a.ID)
	}).oneAnswer()

type emailListArgs struct{ Filter email.Filter }

// emailPage is one page of a list, and whether there are more behind it.
type emailPage struct {
	Shown []email.Message
	More  bool
}

var opEmailList = define("email.list", opRead, emailDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a emailListArgs) (emailPage, error) {
		r, err := b.emailReader()
		if err != nil {
			return emailPage{}, err
		}
		shown, more, err := r.List(ctx, a.Filter)
		return emailPage{Shown: shown, More: more}, err
	}).rowsTo(statelog.AnswerBytes)

// emailUsedArgs carries nothing: what is used up is the whole company's, and each agent's.
type emailUsedArgs struct{}

var opEmailUsed = define("email.used", opRead, emailDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, _ emailUsedArgs) ([]email.Used, error) {
		r, err := b.emailReader()
		if err != nil {
			return nil, err
		}
		return r.Used(ctx)
	}).rowsTo(statelog.AnswerBytes)

type emailWayInArgs struct{}

var opEmailWayIn = define("email.way_in", opRead, emailDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, _ emailWayInArgs) (time.Time, error) {
		r, err := b.emailReader()
		if err != nil {
			return time.Time{}, err
		}
		return r.WayIn(ctx)
	}).oneAnswer()

// ---- the writes --------------------------------------------------------- //

type emailTakeArgs struct {
	Arrival email.Arrival
	File    *objstore.Object
}

var opEmailTake = define("email.take", opIdempotentWrite, emailDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a emailTakeArgs) (emaildomain.Decided, error) {
		w, err := b.emailWriter()
		if err != nil {
			return emaildomain.Decided{}, err
		}
		return w.Take(ctx, a.Arrival, a.File)
	})

type emailWriteArgs struct {
	Draft email.Draft
	File  *objstore.Object
}

var opEmailWrite = define("email.write", opIdempotentWrite, emailDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a emailWriteArgs) (emaildomain.Decided, error) {
		w, err := b.emailWriter()
		if err != nil {
			return emaildomain.Decided{}, err
		}
		return w.Write(ctx, a.Draft, a.File)
	})

type emailCloseArgs struct {
	ID     uuid.UUID
	NoMail bool
}

var opEmailClose = define("email.close", opIdempotentWrite, emailDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a emailCloseArgs) (emaildomain.Decided, error) {
		w, err := b.emailWriter()
		if err != nil {
			return emaildomain.Decided{}, err
		}
		return w.Close(ctx, a.ID, a.NoMail)
	})

// emailClaimArgs names an email, how it stood for whoever claims it, and the claim.
type emailClaimArgs struct {
	ID       uuid.UUID
	State    email.State
	Rewrites int
	By       string
}

var opEmailClaim = define("email.claim", opIdempotentWrite, emailDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a emailClaimArgs) (emaildomain.Decided, error) {
		w, err := b.emailWriter()
		if err != nil {
			return emaildomain.Decided{}, err
		}
		return w.Claim(ctx, email.Message{ID: a.ID, State: a.State, Rewrites: a.Rewrites}, a.By)
	})

// emailAheadArgs names an email and the claim that its last bytes are to go under.
type emailAheadArgs struct {
	ID uuid.UUID
	By string
}

var opEmailAhead = define("email.ahead", opIdempotentWrite, emailDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a emailAheadArgs) (emaildomain.Decided, error) {
		w, err := b.emailWriter()
		if err != nil {
			return emaildomain.Decided{}, err
		}
		return w.Ahead(ctx, a.ID, a.By)
	})

type emailEndArgs struct {
	ID      uuid.UUID
	By      string
	Outcome email.Outcome
}

var opEmailEnd = define("email.end", opIdempotentWrite, emailDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a emailEndArgs) (emaildomain.Decided, error) {
		w, err := b.emailWriter()
		if err != nil {
			return emaildomain.Decided{}, err
		}
		return w.End(ctx, a.ID, a.By, a.Outcome)
	})

type emailDeleteArgs struct {
	Filter email.Filter
	GoesOn bool
}

// AS MANY AS ONE RECORD HOLDS, and the asking node asks again for the rest: a deletion of
// thousands would take longer than one answer may.
var opEmailDelete = define("email.delete", opIdempotentWrite, emailDomain, false,
	func(ctx context.Context, b Backend, _ *Actor, a emailDeleteArgs) (emaildomain.Decided, error) {
		w, err := b.emailWriter()
		if err != nil {
			return emaildomain.Decided{}, err
		}
		return w.Delete(ctx, a.Filter, a.GoesOn)
	})

// ---- the asking half ---------------------------------------------------- //

// Emails is the book of all emails without what they say, answered by a data node whose copy
// serves (this one where it does), so [emaildomain.Book] over it is the same on every node.
type Emails struct{ r *Router }

// Emails answers for the book of all emails.
func (r *Router) Emails() Emails { return Emails{r: r} }

var _ emaildomain.Rows = Emails{}

// Look answers how an email that is coming stands.
func (x Emails) Look(ctx context.Context, a email.Arrival) (email.Standing, error) {
	return call(ctx, x.r, opEmailLook, nil, emailLookArgs{Arrival: a})
}

// Returned answers which email of ours has a return address.
func (x Emails) Returned(ctx context.Context, to mailtext.Address) (uuid.UUID, error) {
	return call(ctx, x.r, opEmailReturned, nil, emailReturnedArgs{To: to})
}

// Said answers how an email that goes out stands, and whether its check has said its word.
func (x Emails) Said(ctx context.Context, id uuid.UUID) (email.Standing, bool, error) {
	out, err := call(ctx, x.r, opEmailSaid, nil, emailArgs{ID: id})
	return out.Standing, out.Said, err
}

// Due answers what can be worked now.
func (x Emails) Due(ctx context.Context, r email.Ripe) ([]email.Message, error) {
	return call(ctx, x.r, opEmailDue, nil, emailDueArgs{Ripe: r})
}

// File answers where what an email says is stored.
func (x Emails) File(ctx context.Context, id uuid.UUID) (objstore.Object, error) {
	return call(ctx, x.r, opEmailFile, nil, emailArgs{ID: id})
}

// List answers one page of the emails that f names.
func (x Emails) List(ctx context.Context, f email.Filter) ([]email.Message, bool, error) {
	page, err := call(ctx, x.r, opEmailList, nil, emailListArgs{Filter: f})
	return page.Shown, page.More, err
}

// Used answers how much of each limit is used up.
func (x Emails) Used(ctx context.Context) ([]email.Used, error) {
	return call(ctx, x.r, opEmailUsed, nil, emailUsedArgs{})
}

// WayIn answers when the last email came that a mail server outside is seen to have brought.
func (x Emails) WayIn(ctx context.Context) (time.Time, error) {
	return call(ctx, x.r, opEmailWayIn, nil, emailWayInArgs{})
}

// Take decides what becomes of an email that came in.
func (x Emails) Take(ctx context.Context, a email.Arrival, file *objstore.Object) (emaildomain.Decided, error) {
	return x.decided(call(ctx, x.r, opEmailTake, nil, emailTakeArgs{Arrival: a, File: file}))
}

// Write decides what becomes of an email an agent wrote.
func (x Emails) Write(ctx context.Context, d email.Draft, file *objstore.Object) (emaildomain.Decided, error) {
	return x.decided(call(ctx, x.r, opEmailWrite, nil, emailWriteArgs{Draft: d, File: file}))
}

// Close ends the promise to answer an email.
func (x Emails) Close(ctx context.Context, id uuid.UUID, noMail bool) (emaildomain.Decided, error) {
	return x.decided(call(ctx, x.r, opEmailClose, nil, emailCloseArgs{ID: id, NoMail: noMail}))
}

// Claim takes the next step of an email. Of what its caller saw of that, only what the claim is
// held to goes to another node.
func (x Emails) Claim(ctx context.Context, seen email.Message, by string) (emaildomain.Decided, error) {
	return x.decided(call(ctx, x.r, opEmailClaim, nil, emailClaimArgs{ID: seen.ID, State: seen.State, Rewrites: seen.Rewrites, By: by}))
}

// Ahead asks whether the last bytes of a delivery may go.
func (x Emails) Ahead(ctx context.Context, id uuid.UUID, by string) (emaildomain.Decided, error) {
	return x.decided(call(ctx, x.r, opEmailAhead, nil, emailAheadArgs{ID: id, By: by}))
}

// End says how a step ended.
func (x Emails) End(ctx context.Context, id uuid.UUID, by string, o email.Outcome) (emaildomain.Decided, error) {
	return x.decided(call(ctx, x.r, opEmailEnd, nil, emailEndArgs{ID: id, By: by, Outcome: o}))
}

// Delete deletes the first emails that f names.
func (x Emails) Delete(ctx context.Context, f email.Filter, goesOn bool) (emaildomain.Decided, error) {
	return x.decided(call(ctx, x.r, opEmailDelete, nil, emailDeleteArgs{Filter: f, GoesOn: goesOn}))
}

// decided observes where a decision is on the log, so that whatever this node asks next is
// answered on rows that hold it: an agent that wrote other words would hear the check's word
// about the first ones otherwise.
func (x Emails) decided(out emaildomain.Decided, err error) (emaildomain.Decided, error) {
	x.r.Observe(out.At)
	return out, err
}
