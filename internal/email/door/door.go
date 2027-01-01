package door

import (
	"context"
	"io"
	"os"

	"github.com/crewlet/crewlet/internal/costlimit"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/mailtext"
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
	Keep(ctx context.Context, from email.Network, message io.Reader) (*os.File, error)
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
	// In is what they say. IT ENDS BY ITSELF, whatever the models do: nobody else ends it. The
	// door stops waiting for the word after a while and lets the check go on, and the email
	// keeps its place until that has ended.
	//
	// AN ERROR IS NO WORD, whatever comes with it. The looks are those of the models that were
	// asked, also beside an error and also of one that broke off, since the book counts the email
	// by them ([email.Arrival.Looks]). One that could not be asked has none.
	In(ctx context.Context, c email.Case) (email.Word, []email.Look, error)
}

// Company knows who is who, and whether email may come.
type Company interface {
	// Now is whether an email may come at this moment, and the error why not. The other server
	// hears [Closed] or [LaterClosed], and nothing of the reason.
	Now(ctx context.Context) error
	// Target is whom an address of the company's stands for. [email.ErrNobody] is nobody,
	// for good. Any other error is that nobody can say now.
	Target(ctx context.Context, to mailtext.Address) (email.Target, error)
	// Writer is who the proven writer of an email to one of its addresses is to the company. ONE OF
	// ITS PEOPLE IS AN OUTSIDER WHERE THERE IS A DOUBT that they sent it there now, and the party
	// has it then ([email.Party.Doubt]). At a private address ([email.Target.Private]) the writer
	// is the listed system or site, where p proves that it wrote, and else an outsider.
	Writer(ctx context.Context, to email.Target, p mailproof.Result, doubt email.Doubt) (email.Party, error)
	// Own are the company's own domains, the one that the agents' mail domain is below among
	// them, and with them every name below one. They are in lower case, as [mailtext.Address.Domain] is.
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

	// Domain is the agents' mail domain, in lower case, and Contact where a person can turn, as the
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
	asks Options

	connections, places *crowd
	pace, hosts         *costlimit.Limiter // of new connections, by network and by address
	lines               *costlimit.Limiter // of the log, by outcome
	rooms               rooms
	checks              checks
}

// New makes a door. A part that is missing is a mistake in this program, so it panics.
func New(o Options) *Door {
	if o.Mail == nil || o.Checks == nil || o.Company == nil || o.Book == nil ||
		o.Domain == nil || o.Contact == nil || o.Broken == nil || o.Count == nil {
		panic("door: one of the options is missing")
	}
	d := &Door{
		asks:        o,
		connections: newCrowd(MaxConnections, connectionsOf, keptConnections),
		places:      newCrowd(maxPlaces, placesOf, keptPlaces),
		pace:        newPace(newOfNetwork, 2), // a wide network has as many as two
		hosts:       newPace(newOfAddress, 1),
		lines:       newPace(1, 1),
	}
	d.places.atCheck, d.places.short = true, d.connections.short
	return d
}

// Talk is what answers for one new connection. Whoever took that connection calls
// [Talk.End] once it is over.
func (d *Door) Talk() *Talk { return &Talk{door: d} }

// know has the address of n find room that strangers can't use up, at the port and at the check.
func (d *Door) know(n email.Network) {
	d.connections.know(n)
	d.places.know(n)
}

// Close ends the checks that are under way, and returns once they have ended. A message
// that waits for one hears "later", and so do each connection and each message that come
// behind: a closed door does not open again.
func (d *Door) Close() { d.checks.close() }
