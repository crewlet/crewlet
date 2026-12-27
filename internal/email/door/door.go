package door

import (
	"context"
	"io"
	"net/netip"
	"os"

	"github.com/crewlet/crewlet/internal/costlimit"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/logging"
)

var log = logging.Get("email.door")

// Mail keeps, proves and reads an email, each in a process that can reach nothing. The
// engine opens none itself.
//
// Its errors, and those of the three below, are logged. So they are the engine's own words,
// and hold none of an email's.
type Mail interface {
	// Keep puts a message into a file that is gone once it is closed, where there is room
	// for one more from that network. It reads the message to its end.
	Keep(ctx context.Context, client netip.Addr, message io.Reader) (*os.File, error)
	// Prove says who wrote it, and what proves that.
	Prove(ctx context.Context, e mailproof.Envelope, message *os.File) (mailproof.Result, error)
	// Read says what it says.
	Read(ctx context.Context, message *os.File) (mailread.Message, error)
}

// Checks asks the company's models about an email.
type Checks interface {
	// Ready is whether both models can be asked now, which it knows without asking one.
	// with names them and the prompt ([email.Arrival.With]).
	Ready(ctx context.Context) (with string, err error)
	// In is what they say. AN ERROR IS NO WORD, whatever comes with it.
	In(ctx context.Context, c email.Case) (email.Word, []email.Look, error)
}

// Company knows who is who, and whether email may come.
type Company interface {
	// Now is whether an email may come at this moment. A yes is a 250. Any other answer is
	// a no, which the other server hears as it is, or in the door's words where it is zero.
	Now(ctx context.Context) smtptalk.Answer
	// Target is whom an address of the company's stands for. [email.ErrNobody] is nobody,
	// for good. Any other error is that nobody can say now.
	Target(ctx context.Context, to mailtext.Address) (email.Target, error)
	// Writer is who the proven writer of an email is to the company.
	Writer(ctx context.Context, p mailproof.Result) (email.Party, error)
	// Own are the company's own domains, and with them every name below one.
	Own(ctx context.Context) ([]string, error)
}

// Book is the book of all emails, for all servers (internal/email/book).
type Book interface {
	// Look is how an email stands before a model is asked, and changes nothing.
	Look(ctx context.Context, a email.Arrival) (email.Standing, error)
	// Take enters it. ONLY THE STATE IT GIVES BACK SAYS THAT AN EMAIL IS TAKEN.
	Take(ctx context.Context, a email.Arrival) (email.Standing, error)
}

// Options are what a [Door] is made of. Each is needed.
type Options struct {
	Mail    Mail
	Checks  Checks
	Company Company
	Book    Book

	// Domain is the agents' mail domain and Contact where a person can turn, as the
	// company's settings have them now.
	Domain, Contact func() string

	// Broken is whether an error of [Mail] is the email's own fault, as where it ended
	// the process that read it. Such an email is refused. After any other error its
	// sender is told to try again.
	Broken func(error) bool

	// Count is told what became of each connection, and of each message or recipient that
	// had its answer, by several talks at once.
	Count func(Outcome)
}

// Door answers for every connection that comes to this server.
type Door struct {
	mail            Mail
	models          Checks
	company         Company
	book            Book
	domain, contact func() string
	isBroken        func(error) bool
	count           func(Outcome)

	connections, places *crowd
	pace                *costlimit.Limiter // of new connections, by network
	lines               *costlimit.Limiter // of the log, by outcome
	checks              checks
}

// New makes a door. A part that is missing is a mistake in this program, so it panics.
func New(o Options) *Door {
	if o.Mail == nil || o.Checks == nil || o.Company == nil || o.Book == nil ||
		o.Domain == nil || o.Contact == nil || o.Broken == nil || o.Count == nil {
		panic("door: one of the options is missing")
	}
	return &Door{
		mail: o.Mail, models: o.Checks, company: o.Company, book: o.Book,
		domain: o.Domain, contact: o.Contact, isBroken: o.Broken, count: o.Count,
		connections: newCrowd(maxConnections, maxOfNetwork),
		places:      newCrowd(maxPlaces, placesOfNetwork),
		pace:        newPace(newPerMinute),
		lines:       newPace(1),
	}
}

// Talk is what answers for one new connection. Whoever took that connection calls
// [Talk.End] once it is over.
func (d *Door) Talk() *Talk { return &Talk{door: d} }

// Close ends the checks that are under way, and returns once they have ended. A message
// that waits for one hears "later", and so does each that comes behind: a closed door does
// not open again.
func (d *Door) Close() { d.checks.close() }
