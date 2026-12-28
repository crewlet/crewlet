package smtptalk

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// Server is the receiving half, the same for every connection.
type Server struct {
	// Name is the host name it greets with and writes into every Received line.
	Name string
	// TLS is what it offers STARTTLS with. Nil offers none. A client that can't agree on it
	// sends its message in the clear, so what is too strict here costs encryption (RFC 9325
	// section 5.2). If the private key is a [crypto.Signer] that asks somebody else, that
	// signer has to limit its own waiting and to report its own errors: the talk's context
	// does not reach it, and [Server.Serve] only says that no encryption was agreed on.
	TLS *tls.Config
}

// Door is what a talk asks. A Door is for one talk: it is asked one question at a
// time, in the order the client goes, and may keep what it heard.
//
// Every question has the talk's context, which ends when the server stops or the talk
// has taken too long. A Door answers soon after, since the talk waits for it.
type Door interface {
	// Connect is asked before the greeting. A no is said in its place, and ends the talk.
	Connect(ctx context.Context, client netip.Addr) Answer
	// Mail is asked at MAIL FROM, with an envelope that has no recipient yet.
	Mail(ctx context.Context, envelope Envelope) Answer
	// Rcpt is asked about the first 100 recipients that a message names. It never hears of an
	// address that mailtext refuses, nor again of one it has taken, in whatever case that is
	// written ([mailtext.Address.Key]). The zero address is <postmaster>, which RFC 5321
	// section 4.5.1 has every server take without a domain.
	Rcpt(ctx context.Context, to mailtext.Address) Answer
	// Message is handed the message, which is good until it returns. ONLY AN [io.EOF]
	// SAYS THAT IT IS WHOLE: at any other error, drop what came. A yes to a message that
	// was not read to its end is not passed on. The context also ends when the client
	// leaves before it has its answer, unless it has sent its next command already.
	Message(ctx context.Context, envelope Envelope, message io.Reader) Answer
	// Unheard says that the client did not get the answer of the last Message, as far as
	// anybody can tell: it had closed its side, the answer could not be sent, or it heard
	// something else because of what was wrong with the message. It may bring it again.
	// NOTHING MAY REST ON THIS: a client that had sent its next command by then and has left
	// is not noticed. The context does not end, so the Door sets its own time.
	Unheard(ctx context.Context)
}

// Envelope is what is known about a message besides itself.
type Envelope struct {
	// Client is the address the connection came from.
	Client netip.Addr
	// Helo is the name the client gave itself: one to 255 characters of printable ASCII,
	// which prove nothing.
	Helo string `untrusted:"name"`
	// Encryption is the version and the cipher, and empty where the talk is in the clear.
	Encryption string
	// From is the return address, and zero for the empty one that failure notices have.
	From mailtext.Address
	// To are the recipients the door took, each once, in the client's order. A zero one is
	// <postmaster>.
	To []mailtext.Address
}

// Answer is what a [Door] says to a question.
type Answer struct {
	// Code is 250 for yes, to every question. From 400 to 499 it is a no for now, and the
	// client tries again; from 500 to 599 it is a no for good. ANYTHING ELSE IS NO YES,
	// the zero Answer included: the client hears 451, try again later.
	Code int
	// Enhanced is the code of RFC 3463 to go with it, such as 5.1.1. Where it is missing
	// or of another class than Code, the client hears the one that says no more than Code.
	Enhanced string
	// Text is the reason, for the person who reads it at the other end. It is sent as one
	// line of printable ASCII.
	Text string
	// End closes the connection behind the answer. 421 does so by itself.
	End bool
}

const yes = 250

// notNow is the answer where there is none.
var notNow = Answer{Code: 451, Enhanced: "4.3.0", Text: "No answer just now, try again later"}

// fair is the answer as a client may hear it.
func (a Answer) fair() Answer {
	if a.Code != yes && (a.Code < 400 || a.Code > 599) {
		a.Code, a.Enhanced, a.Text = notNow.Code, notNow.Enhanced, notNow.Text
	}
	if enhanced, rest := cutEnhanced(a.Code, a.Enhanced); enhanced == "" || rest != "" {
		a.Enhanced = strconv.Itoa(a.Code/100) + ".0.0"
	}
	a.End = a.End || a.Code == 421
	return a
}

// How a talk ended.
var (
	errDone  = errors.New("smtptalk: the talk is over") // as talks do
	errGone  = errors.New("smtptalk: the other server left")
	errLong  = errors.New("smtptalk: the talk took too long")
	errNoTLS = errors.New("smtptalk: the encryption could not be agreed on")
)

// Serve holds one talk, from the greeting to its end, and closes the connection. The
// error says what ended the talk where that was not the client's QUIT or the door, in
// words of this package and never the client's.
func (s *Server) Serve(ctx context.Context, conn net.Conn, client netip.Addr, door Door) error {
	wire := newWire(conn)
	defer wire.close()
	if _, err := mailtext.ParseDomain(s.Name); err != nil {
		return fmt.Errorf("smtptalk: Server.Name: %w", err)
	}
	if !client.IsValid() {
		return errors.New("smtptalk: the client's address is missing")
	}
	ctx, cancel := context.WithTimeoutCause(ctx, MaxTalk, errLong)
	defer cancel()
	defer context.AfterFunc(ctx, wire.cut)()
	t := &talk{server: s, door: door, wire: wire}
	t.envelope.Client = client.Unmap().WithZone("")

	err := t.run(ctx)
	if !errors.Is(err, errGone) {
		wire.leave()
	}
	if errors.Is(err, errDone) {
		return nil
	}
	return err
}

// Refuse says no in place of a greeting, as a [Server] says it whose door has that answer to the
// connection, and closes that. IT READS NOTHING, so it is also for whoever may not look at what
// a stranger says. A yes is no answer here, and the client hears 451.
func Refuse(conn net.Conn, no Answer) {
	if no = no.fair(); no.Code == yes {
		no = notNow
	}
	_ = conn.SetWriteDeadline(time.Now().Add(lastTime))
	_, _ = conn.Write(replyLine(no.Code, no.Enhanced, no.Text))
	_ = conn.Close()
}
