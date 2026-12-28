package smtptalk

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// Delivery is one message to one recipient.
type Delivery struct {
	// Name is the host name to say in EHLO, which the other server compares with the
	// address the connection comes from.
	Name string
	// From is the return address. The zero one is the empty address of a failure notice.
	From mailtext.Address
	// To is the recipient.
	To mailtext.Address
	// Message is read once the other server has agreed to take it, and never before. Every
	// line of it ends in CRLF, the last one too, and every byte of it is ASCII: a server
	// that takes no other byte would have to change the message, which breaks its
	// signature (RFC 6376 section 5.3). A Read that waits has to end with the context.
	Message io.Reader
	// Plain asks for no encryption even where it is offered, for the next try after
	// [Result.EncryptionFailed].
	Plain bool
	// Ready is a talk that somebody else has begun: the other server waits for MAIL FROM, as a
	// relay does behind [LogIn]. Neither a greeting nor a hello comes before that then, and
	// the Result does not say that it is encrypted.
	Ready bool
}

// Outcome is what became of a delivery.
type Outcome string

// The outcomes.
const (
	// Delivered is a message the other server answers for from now on.
	Delivered Outcome = "delivered"
	// Later is one it did not take, for now: it said so, it said nothing in time, or the
	// connection broke before the end of the message.
	Later Outcome = "later"
	// Refused is one it will not take. [Result.Step] tells what it said no to.
	Refused Outcome = "refused"
	// Unsure is one that was sent to its end without an answer that says yes or no. The
	// other server may have it. Send it again with the same Message-ID, by which the
	// other side can tell that it is the same one.
	Unsure Outcome = "unsure"
	// Greeted is a server that would have gone on, where nothing was to be delivered
	// ([Greet]).
	Greeted Outcome = "greeted"
)

// Valid reports whether this is one of the five.
func (o Outcome) Valid() bool {
	return slices.Contains([]Outcome{Delivered, Later, Refused, Unsure, Greeted}, o)
}

// Step is where in the talk the outcome was decided.
type Step string

// The steps, in their order.
const (
	// StepGreeting is the first word of the other server. A no here is about us.
	StepGreeting Step = "greeting"
	// StepHello is EHLO, or HELO. A no here is about us.
	StepHello Step = "hello"
	// StepEncrypt is STARTTLS and the handshake.
	StepEncrypt Step = "encrypt"
	// StepMail is MAIL FROM. A no here is about us, or about the return address.
	StepMail Step = "mail"
	// StepRcpt is RCPT TO. A no here is about the recipient, or a late one about us:
	// [Result.NoSuchAddress] tells the two apart.
	StepRcpt Step = "rcpt"
	// StepData is DATA. A no here is mostly a late one to an earlier step.
	StepData Step = "data"
	// StepMessage is the message itself. A no here is mostly about its content.
	StepMessage Step = "message"
)

// Valid reports whether this is one of the steps.
func (s Step) Valid() bool {
	return slices.Contains([]Step{StepGreeting, StepHello, StepEncrypt, StepMail, StepRcpt, StepData, StepMessage}, s)
}

// Result is what became of a delivery, and why.
type Result struct {
	Outcome Outcome
	// Step is where it was decided: the last thing the other server was asked.
	Step Step
	// Code, Enhanced and Text are its answer there: the number, the code of RFC 3463 where
	// it gave one, and the first 500 characters of the rest, in printable ASCII. They are a
	// stranger's words. They are empty where no answer came that can be read.
	Code     int
	Enhanced string
	Text     string `untrusted:"fence"`
	// Encrypted is whether the message went, or would have gone, over TLS.
	Encrypted bool
	// EncryptionFailed is whether the talk ended because no encryption could be agreed on.
	// The same delivery over a new connection may do with [Delivery.Plain].
	EncryptionFailed bool
}

// NoSuchAddress reports whether the other server says that the recipient does not
// exist, so that nothing should be sent there again. It takes more than a no: a server
// that has something against us says so at RCPT too, and only the code of RFC 3463 tells
// the two apart. Where a server gives none, as Exim does by itself, nobody can tell and
// this is false. A no to MAIL is never one, whatever code it has.
func (r Result) NoSuchAddress() bool {
	if !slices.Contains([]Step{StepRcpt, StepData, StepMessage}, r.Step) {
		return false
	}
	switch r.Enhanced {
	case "5.1.1", // no such mailbox
		"5.1.2",  // no such domain
		"5.1.3",  // no such address can be
		"5.1.6",  // moved, nobody knows where to
		"5.1.10": // the domain takes no mail at all (RFC 7505)
		return true
	}
	return false
}

// Valid reports whether r is one that [Deliver] or [Greet] can give: its answer is one a
// server can have given, and leads to its outcome at its step. It is for whoever gets r from
// the process that talked with the other server, since that one may have got into it.
func (r Result) Valid() bool {
	class := r.Code / 100
	enhanced, rest := cutEnhanced(r.Code, r.Enhanced)
	switch {
	case !r.Outcome.Valid() || !r.Step.Valid(),
		r.Code == 0 && r.Enhanced+r.Text != "", r.Code != 0 && (class < 2 || class > 5),
		r.Enhanced != "" && (enhanced == "" || rest != ""), len(r.Text) > maxText || !printable(r.Text),
		r.Encrypted && (r.Step == StepGreeting || r.Step == StepEncrypt || r.Outcome == Greeted),
		r.EncryptionFailed && (r.Code != 0 || r.Step != StepEncrypt && r.Step != StepHello):
		return false
	}
	switch r.Outcome {
	case Delivered:
		return r.Step == StepMessage && r.Code == 250
	case Unsure:
		return r.Step == StepMessage && r.Code != 250 && class < 4
	case Refused:
		return r.Step != StepEncrypt && class == 5
	case Greeted:
		return r.Step == StepHello && class == 2
	}
	switch r.Step {
	case StepEncrypt:
		return r.Code == 0 || r.Code == 421
	case StepData:
		return class != 3 && class != 5
	case StepMessage:
		return class == 0 || class == 4
	}
	return class != 2 && class != 5
}

// ErrUnfit is a message, or a name to say hello with, that can't be sent as it is given. No
// other server has it, and none will: the next try would come to the same.
var ErrUnfit = errors.New("smtptalk: it can't be sent as it is given")

// What is wrong with a [Delivery] that is unfit.
var (
	errIncomplete = fmt.Errorf("%w: Delivery.To or Delivery.Message is missing", ErrUnfit)
	errNotLines   = fmt.Errorf("%w: Delivery.Message must end every line in CRLF, the last one too, and hold no other CR or LF", ErrUnfit)
	errNotASCII   = fmt.Errorf("%w: Delivery.Message must be ASCII without a NUL", ErrUnfit)
)

// Deliver offers one message to the server at the other end of conn, which it closes.
// It takes as long as the other server lets it: the context is what bounds it, and four
// seconds behind that it is over. An error is about the [Delivery] alone, which then
// reached nobody, and leaves the Result empty. It is [ErrUnfit], or its reader's own.
func Deliver(ctx context.Context, conn net.Conn, delivery Delivery) (Result, error) {
	return visit(ctx, conn, delivery.Name, func(c *client) error {
		if delivery.To.IsZero() || delivery.Message == nil {
			return errIncomplete
		}
		return c.deliver(ctx, delivery)
	})
}

// Greet says hello to the server at the other end of conn, which it closes, and leaves. It
// shows whether a server can be reached from here and what it has against us, which many say
// at their greeting. The Result is [Greeted], or as [Deliver]'s where that gets no further
// than [StepHello]. An error is [ErrUnfit]: name is no host's.
func Greet(ctx context.Context, conn net.Conn, name string) (Result, error) {
	return visit(ctx, conn, name, func(c *client) error {
		if c.greet() {
			c.result.Outcome = Greeted
		}
		return nil
	})
}

// visit has a client say what it is there for, and leave.
func visit(ctx context.Context, conn net.Conn, called string, what func(*client) error) (Result, error) {
	wire := newWire(conn)
	defer wire.close()
	name, err := mailtext.ParseDomain(called)
	if err != nil {
		return Result{}, fmt.Errorf("%w: the name to say hello with: %w", ErrUnfit, err)
	}
	defer context.AfterFunc(ctx, wire.cut)()
	c := &client{wire: wire, name: name}
	if err := what(c); err != nil {
		return Result{}, err
	}
	// Only behind an answer is a QUIT a command: in a message it would be a line of it. The
	// answer to it says nothing, and Postfix waits for none either (smtp_skip_quit_response).
	if c.result.Code != 0 {
		c.say("QUIT", lastTime)
	}
	return c.result, nil
}

// client is the sending half's state.
type client struct {
	wire   *wire
	name   string
	offers offered // in the last answer
	result Result  // as it stands if the talk ends now
}

// deliver goes through the talk, and leaves the outcome in result.
func (c *client) deliver(ctx context.Context, d Delivery) error {
	if !d.Ready && (!c.greet() || c.offers.encryption && !d.Plain && !c.encrypt(ctx)) {
		return nil
	}
	if !c.ask(StepMail, "MAIL FROM:<"+d.From.String()+">", 2, commandTime) ||
		!c.ask(StepRcpt, "RCPT TO:<"+d.To.String()+">", 2, commandTime) ||
		!c.ask(StepData, "DATA", 3, dataTime) {
		return nil
	}
	c.begin(StepMessage)
	if err := c.send(ctx, d.Message); errors.Is(err, errGone) {
		return nil
	} else if err != nil {
		return err
	}
	if !c.say(".", messageTime) {
		return nil // the end did not go out whole, so nobody has the message
	}
	// From here on the other server may have the message, whatever goes wrong.
	c.result.Outcome = Unsure
	if !c.hear(endTime) {
		return nil
	}
	switch {
	case c.result.Code == 250:
		c.result.Outcome = Delivered
	case c.result.Code/100 == 4:
		c.result.Outcome = Later
	case c.result.Code/100 == 5:
		c.result.Outcome = Refused
	}
	return nil
}

// begin starts a step, which ends in Later unless something better is known.
func (c *client) begin(step Step) {
	c.result = Result{Outcome: Later, Step: step, Encrypted: c.result.Encrypted}
}

// ask says one line, or none at the greeting, and hears the answer. It reports whether
// the answer is of the class that lets the talk go on.
func (c *client) ask(step Step, line string, class int, most time.Duration) bool {
	c.begin(step)
	if line != "" && !c.say(line, commandTime) || !c.hear(most) {
		return false
	}
	if c.result.Code/100 == 5 {
		c.result.Outcome = Refused
	}
	return c.result.Code/100 == class
}

// greet hears the greeting and says hello.
func (c *client) greet() bool { return c.ask(StepGreeting, "", 2, commandTime) && c.hello() }

// hello says EHLO, and HELO to a server that says no to it, since an old one has no EHLO
// (RFC 5321 section 3.2). Where nothing answers that, the no was meant for us, and stands. A
// 500 and a 502 do not: they say that there is no such command (section 4.2.4), and no more.
func (c *client) hello() bool {
	if c.ask(StepHello, "EHLO "+c.name, 2, commandTime) {
		return true
	}
	no := c.result
	if no.Outcome != Refused {
		return false
	}
	taken := c.ask(StepHello, "HELO "+c.name, 2, commandTime)
	if c.result.Code == 0 && no.Code != 500 && no.Code != 502 {
		c.result = no
	}
	return taken
}

// insecure is the TLS of a talk that would go on in the clear without it, which is worse
// than anything here (RFC 7435, RFC 9325 section 5.2). THE CERTIFICATE IS NOT CHECKED, since
// nothing says which name it should have. And a server that knows no better than an old
// version or cipher gets that one. So this keeps out who listens between the two servers,
// and not who can change what passes there.
func insecure() *tls.Config {
	config := &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS10}
	for _, suite := range slices.Concat(tls.CipherSuites(), tls.InsecureCipherSuites()) {
		config.CipherSuites = append(config.CipherSuites, suite.ID)
	}
	return config
}

// encrypt goes on over TLS ([insecure]), or in the clear where the other server takes back
// its offer.
func (c *client) encrypt(ctx context.Context) bool {
	if c.ask(StepEncrypt, "STARTTLS", 2, commandTime) {
		c.begin(StepEncrypt)
		conn := tls.Client(timed{c.wire.raw}, insecure())
		c.wire.readUntil(time.Now().Add(commandTime))
		c.wire.writeUntil(time.Now().Add(commandTime))
		if conn.HandshakeContext(ctx) == nil {
			c.wire.encrypt(conn)
			c.result.Encrypted = true
			// The server offered this in its answer to EHLO, so it knows the word.
			if c.ask(StepHello, "EHLO "+c.name, 2, commandTime) {
				return true
			}
		}
	} else if c.result.Code != 0 {
		return c.result.Code != 421
	}
	// Nothing came that can be read: no answer to STARTTLS, no handshake, or no word
	// behind it, which is where a server of TLS 1.3 says that it dislikes the client's part.
	c.result.EncryptionFailed = c.result.Code == 0 && ctx.Err() == nil
	return false
}

// send writes the message as DATA wants it: a dot that begins a line is doubled (RFC
// 5321 section 4.5.2), and nothing else is changed. errGone says that the other server
// did not take it all, or said something before its end. Any other error is about the
// message, which is then left without an end and reaches nobody.
func (c *client) send(ctx context.Context, message io.Reader) error {
	out := bufio.NewWriterSize(writerFunc(func(block []byte) (int, error) {
		if ctx.Err() != nil || c.wire.write(block, messageTime) != nil {
			return 0, errGone
		}
		return len(block), nil
	}), blockSize)
	in := make([]byte, blockSize)
	last := byte(0) // of the message; before its first byte, a line begins
	for {
		count, readErr := message.Read(in)
		for _, char := range in[:count] {
			if char == 0 || char > 0x7f {
				return errNotASCII
			}
			if (last == '\r') != (char == '\n') {
				return errNotLines
			}
			if char == '.' && (last == '\n' || last == 0) {
				_ = out.WriteByte('.')
			}
			if err := out.WriteByte(char); err != nil {
				return err
			}
			last = char
		}
		if readErr == io.EOF { // itself: an error with one in it is a stream that broke off
			break
		}
		if readErr != nil {
			return fmt.Errorf("smtptalk: read Delivery.Message: %w", readErr)
		}
	}
	if last != '\n' {
		return errNotLines
	}
	if err := out.Flush(); err != nil {
		return err
	}
	if ctx.Err() != nil || c.wire.in.Buffered() > 0 {
		return errGone
	}
	return nil
}

// writerFunc is a function as an [io.Writer].
type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(data []byte) (int, error) { return f(data) }

// say sends one line. NOTHING MAY HAVE COME BEFORE IT IS SAID: what stands there now
// was said before it could be asked, and would be taken for the answer.
func (c *client) say(line string, most time.Duration) bool {
	return c.wire.in.Buffered() == 0 && c.wire.write([]byte(line+"\r\n"), most) == nil
}

// hear reads one answer into result, and reports whether it was one. Its lines may end
// in a bare LF: whoever waits for a CR that does not come has the message sent twice.
func (c *client) hear(most time.Duration) bool {
	c.wire.readUntil(time.Now().Add(most))
	c.offers = offered{}
	code, enhanced := 0, ""
	var text strings.Builder
	for left, more := maxAnswer, true; more; {
		line, err := c.wire.in.ReadSlice('\n')
		head := string(bytes.TrimRight(line, "\r\n"))
		for left -= len(line); errors.Is(err, bufio.ErrBufferFull) && left > 0; left -= len(line) {
			line, err = c.wire.in.ReadSlice('\n')
		}
		if err != nil || left < 0 || len(head) < 3 {
			return false
		}
		number, _ := strconv.Atoi(head[:3]) // 0 where it is none
		if number < 200 || number > 599 || code != 0 && code != number {
			return false
		}
		words := head[3:]
		if words, more = strings.CutPrefix(words, "-"); !more && words != "" && words[0] != ' ' {
			return false
		}
		words = strings.Trim(words, " ")
		if code != 0 { // the first line has the server's name
			c.offers.note(words)
		}
		code = number
		found, words := cutEnhanced(code, words)
		enhanced = cmp.Or(enhanced, found)
		text.WriteString(" " + words)
	}
	c.result.Code, c.result.Enhanced = code, enhanced
	c.result.Text = clean(strings.TrimLeft(text.String(), " "), maxText)
	return true
}
