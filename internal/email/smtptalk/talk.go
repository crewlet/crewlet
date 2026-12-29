package smtptalk

import (
	"bufio"
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// talk is the state of one connection. Its functions return an error once it is over.
type talk struct {
	server *Server
	door   Door
	wire   *wire

	envelope Envelope // of the message under way, or of the next one
	protocol string   // SMTP or ESMTP, by how the client said hello
	open     bool     // the door took the return address
	rcpts    int      // recipients named for this message
	mails    int      // messages begun on this connection
	useless  int      // commands on this connection that were wrong or led nowhere
}

func (t *talk) run(ctx context.Context) error {
	answer := t.door.Connect(ctx, t.envelope.Client).fair()
	switch {
	case answer.Code != yes:
		answer.End = true
	case t.wire.early():
		return t.hasty("the greeting")
	default:
		answer = Answer{Code: 220, Text: t.server.Name + " ESMTP", End: answer.End}
	}
	if err := t.answer(answer); err != nil {
		return err
	}
	for {
		line, err := t.wire.command()
		if err = cmp.Or(ctx.Err(), err); err != nil {
			return t.broke(ctx, err)
		}
		if err = t.command(ctx, string(line)); err != nil {
			return err
		}
	}
}

// send sends an answer.
func (t *talk) send(lines []byte) error {
	if t.wire.write(lines, commandTime) != nil {
		return errGone
	}
	return nil
}

// say sends one line of the server's own.
func (t *talk) say(code int, enhanced, text string) error {
	return t.send(replyLine(code, enhanced, text))
}

// answer sends what the door said, or what is said in its place.
func (t *talk) answer(a Answer) error {
	if err := t.say(a.Code, a.Enhanced, a.Text); err != nil {
		return err
	}
	if a.End {
		return errDone
	}
	return nil
}

// bye ends the talk for a reason of the server's own. It is a 421, since RFC 5321
// section 3.8 has a server that closes unasked say so.
func (t *talk) bye(enhanced, text string) error {
	if err := t.say(421, enhanced, text); err != nil {
		return err
	}
	return errors.New("smtptalk: the client was told: " + text)
}

// hasty ends the talk of a client that did not wait for what the server had to say.
func (t *talk) hasty(what string) error {
	return t.bye("4.5.0", "SMTP synchronization error: more came before "+what)
}

// spend counts a command that is wrong, or brings no message nearer. A client has
// maxUseless of them.
func (t *talk) spend() error {
	if t.useless++; t.useless > maxUseless {
		return t.bye("4.7.0", "Too many commands that bring no message")
	}
	return nil
}

// aside answers such a command.
func (t *talk) aside(code int, enhanced, text string) error {
	if err := t.spend(); err != nil {
		return err
	}
	return t.say(code, enhanced, text)
}

// broke ends the talk where nothing more could be read.
func (t *talk) broke(ctx context.Context, err error) error {
	switch {
	case errors.Is(context.Cause(ctx), errLong):
		return t.bye("4.4.2", "This connection is too old, open a new one")
	case ctx.Err() != nil:
		return t.bye("4.3.2", "This server has to end the connection, try again later")
	case errors.Is(err, os.ErrDeadlineExceeded):
		return t.bye("4.4.2", "You took too long")
	case errors.Is(err, bufio.ErrBufferFull):
		return t.bye("4.5.2", "This line is too long")
	case errors.Is(err, errBareLF):
		return t.bye("4.5.2", "A line ends in CR and LF")
	case errors.Is(err, errWordless):
		return t.bye("4.5.2", "Too much of TLS came without a word of SMTP")
	}
	return errGone
}

// spoken are the words of SMTP. One that has no answer of its own below is not offered.
var spoken = []string{
	"EHLO", "HELO", "STARTTLS", "MAIL", "RCPT", "DATA", "RSET", "NOOP", "VRFY", "QUIT", "EXPN", "HELP", "AUTH", "BDAT",
}

// awaited are the words behind which a client says nothing before it has its answer (RFC
// 2920 section 3.1). HELO is one too, since who says it has not heard of PIPELINING.
var awaited = []string{"EHLO", "HELO", "STARTTLS", "DATA"}

// command answers one line. It ends the talk of a client that speaks something else, or that
// does not listen: the package doc says whom that keeps out.
func (t *talk) command(ctx context.Context, line string) error {
	word, rest, _ := strings.Cut(line, " ")
	word, rest = strings.ToUpper(word), strings.Trim(rest, " ")
	switch known := slices.Contains(spoken, word); {
	case !known && t.envelope.Helo == "":
		return t.bye("4.5.1", "This is a mail server, say EHLO first")
	case !printable(line):
		return t.aside(500, "5.5.2", "A command is printable ASCII")
	case !known:
		return t.aside(500, "5.5.1", "This command is unknown")
	case slices.Contains(awaited, word) && t.wire.early():
		return t.hasty("the answer to " + word)
	}
	switch word {
	case "EHLO", "HELO":
		return t.hello(word, rest)
	case "MAIL":
		return t.mail(ctx, rest)
	case "RCPT":
		return t.rcpt(ctx, rest)
	case "NOOP":
		return t.aside(250, "2.0.0", "OK")
	case "VRFY":
		return t.aside(252, "2.0.0", "Nobody is looked up here, send the message and see")
	case "DATA", "RSET", "STARTTLS", "QUIT":
		if rest != "" {
			return t.aside(501, "5.5.4", word+" takes no parameter")
		}
		return t.alone(ctx, word)
	}
	return t.aside(502, "5.5.1", "This is not offered here")
}

// alone answers a command that is one word.
func (t *talk) alone(ctx context.Context, word string) error {
	switch word {
	case "DATA":
		return t.data(ctx)
	case "STARTTLS":
		return t.startTLS(ctx)
	case "RSET":
		// Postfix asks with it whether a connection can carry one more message, and opens a
		// new one where it cannot. At MAIL it would put that message off for minutes.
		if t.mails == MaxMails && !t.open {
			return t.enough()
		}
		t.reset()
		return t.aside(250, "2.0.0", "OK")
	}
	return t.answer(Answer{Code: 221, Enhanced: "2.0.0", Text: "Goodbye", End: true})
}

// enough ends a talk that has begun as many messages as it may.
func (t *talk) enough() error {
	return t.bye("4.7.0", "Enough messages for one connection, open a new one")
}

// reset forgets the message under way. What is counted for the connection stays.
func (t *talk) reset() {
	t.open, t.rcpts, t.envelope.To = false, 0, nil // a new list, since the door may keep the old
}

// hello answers EHLO and HELO, which forget the message under way too (RFC 5321
// section 4.1.4). To say it twice brings nothing nearer.
func (t *talk) hello(word, name string) error {
	if name == "" || len(name) > MaxHelo || strings.Contains(name, " ") {
		return t.aside(501, "", word+" takes the name of your server, which is one word")
	}
	if t.envelope.Helo != "" {
		if err := t.spend(); err != nil {
			return err
		}
	}
	t.reset()
	t.envelope.Helo = name
	if word == "HELO" {
		t.protocol = "SMTP"
		return t.say(yes, "", t.server.Name)
	}
	t.protocol = "ESMTP"
	offers := []string{t.server.Name, "PIPELINING", "SIZE " + strconv.Itoa(MaxMessage), "8BITMIME"}
	if t.server.TLS != nil && t.envelope.Encryption == "" {
		offers = append(offers, "STARTTLS")
	}
	return t.send([]byte("250-" + strings.Join(offers, "\r\n250-") + "\r\n250 ENHANCEDSTATUSCODES\r\n"))
}

// startTLS encrypts the talk, which then begins anew: what was said in the clear may
// have been said by somebody between the two servers (RFC 3207 section 4.2).
func (t *talk) startTLS(ctx context.Context) error {
	switch {
	case t.server.TLS == nil:
		return t.aside(502, "5.5.1", "This is not offered here")
	case t.envelope.Encryption != "":
		return t.aside(503, "5.5.1", "This connection is encrypted already")
	case t.envelope.Helo == "":
		return t.aside(503, "5.5.1", "Say EHLO first")
	}
	if err := t.say(220, "2.0.0", "Go ahead"); err != nil {
		return err
	}
	under := &scant{timed: timed{t.wire.raw}, left: maxWordless}
	conn := tls.Server(under, t.server.TLS)
	t.wire.readUntil(time.Now().Add(commandTime)) // the answer gave the writes theirs
	if err := conn.HandshakeContext(ctx); err != nil {
		return errNoTLS
	}
	t.wire.encrypt(worded{Conn: conn, under: under})
	state := conn.ConnectionState()
	t.reset()
	t.envelope.Helo = ""
	t.envelope.Encryption = tls.VersionName(state.Version) + " " + tls.CipherSuiteName(state.CipherSuite)
	return nil
}

// path reads what follows MAIL and RCPT: FROM: or TO:, an address in angle brackets,
// and what else is said of it. No address with a > in it is a good one, so the first
// ends it. A space behind the colon is wrong, and common enough to be let pass.
func path(rest, word string) (address string, more []string, is bool) {
	if len(rest) < len(word) || !strings.EqualFold(rest[:len(word)], word) {
		return "", nil, false
	}
	address, tail, closed := strings.Cut(strings.TrimLeft(rest[len(word):], " "), ">")
	address, opened := strings.CutPrefix(address, "<")
	if !opened || !closed || tail != "" && tail[0] != ' ' {
		return "", nil, false
	}
	return address, strings.Fields(tail), true
}

// mail answers MAIL FROM.
func (t *talk) mail(ctx context.Context, rest string) error {
	address, params, is := path(rest, "FROM:")
	switch {
	case t.envelope.Helo == "":
		return t.aside(503, "5.5.1", "Say EHLO first")
	case t.open:
		return t.aside(503, "5.5.1", "One message at a time, and this one has its sender")
	case !is:
		return t.aside(501, "5.5.4", "Say MAIL FROM:<address>")
	}
	var from mailtext.Address
	if address != "" {
		var err error
		if from, err = mailtext.ParseAddress(address); err != nil {
			return t.aside(553, "5.1.7", "The return address is not a valid email address")
		}
	}
	for _, param := range params {
		if a := declared(param); a.Code != yes {
			return t.aside(a.Code, a.Enhanced, a.Text)
		}
	}
	if t.mails++; t.mails > MaxMails {
		return t.enough()
	}
	t.envelope.From = from
	answer := t.door.Mail(ctx, t.envelope).fair()
	t.open = answer.Code == yes
	return t.answer(answer)
}

// declared judges one parameter of MAIL. SIZE is held to the limit (RFC 1870), BODY
// tells what is taken anyway (RFC 6152), and nothing else is offered.
func declared(param string) Answer {
	key, value, _ := strings.Cut(strings.ToUpper(param), "=")
	switch key {
	case "SIZE":
		size, err := strconv.ParseUint(value, 10, 64)
		if errors.Is(err, strconv.ErrRange) || err == nil && size > MaxMessage {
			return tooBig
		}
		if err != nil {
			return Answer{Code: 501, Enhanced: "5.5.4", Text: "SIZE is a number of bytes"}
		}
	case "BODY":
		if value != "7BIT" && value != "8BITMIME" {
			return Answer{Code: 501, Enhanced: "5.5.4", Text: "BODY is 7BIT or 8BITMIME"}
		}
	default:
		return Answer{Code: 555, Enhanced: "5.5.4", Text: "This parameter is not offered here"}
	}
	return Answer{Code: yes}
}

// rcpt answers RCPT TO.
func (t *talk) rcpt(ctx context.Context, rest string) error {
	address, params, is := path(rest, "TO:")
	switch {
	case !t.open:
		return t.aside(503, "5.5.1", "Say MAIL first")
	case !is:
		return t.aside(501, "5.5.4", "Say RCPT TO:<address>")
	case len(params) > 0:
		return t.aside(555, "5.5.4", "This parameter is not offered here")
	}
	var to mailtext.Address
	if !strings.EqualFold(address, "postmaster") {
		var err error
		if to, err = mailtext.ParseAddress(address); err != nil {
			return t.aside(553, "5.1.3", "This is not a valid email address")
		}
	}
	switch t.rcpts++; {
	case t.rcpts > maxAnswered:
		return t.bye("4.5.3", "Far too many recipients")
	case t.rcpts > MaxRecipients:
		return t.say(452, "4.5.3", "Too many recipients, send the rest in another message")
	case slices.ContainsFunc(t.envelope.To, func(taken mailtext.Address) bool { return taken.Key() == to.Key() }):
		return t.say(yes, "2.1.5", "This recipient is taken already")
	}
	answer := t.door.Rcpt(ctx, to).fair()
	if answer.Code == yes {
		t.envelope.To = append(t.envelope.To, to)
	}
	return t.answer(answer)
}

// What the server says of a message itself, whatever the door said.
var (
	broken = Answer{Code: 550, Enhanced: "5.6.0", Text: "The message begins with a space or a tab, or has a bare CR, a bare LF or a NUL in it"}
	tooBig = Answer{Code: 552, Enhanced: "5.3.4", Text: "The message is too large: it may have " + strconv.Itoa(MaxMessage>>20) +
		" MB as it is sent, which is some " + strconv.Itoa(MaxMessage/78*57/1_000_000) + " MB of files"}
)

// data answers DATA.
func (t *talk) data(ctx context.Context) error {
	if len(t.envelope.To) == 0 {
		return t.aside(503, "5.5.1", "The message has no recipient")
	}
	if err := t.say(354, "", "End it with a dot on a line of its own"); err != nil {
		return err
	}
	heard, err := t.take(ctx)
	if !heard {
		t.door.Unheard(context.WithoutCancel(ctx))
	}
	t.reset()
	return err
}

// take hands one message to the door and gives the client its answer. NOTHING IS A YES
// BUT THE DOOR'S, to a message it was given whole. It reports whether the client heard
// what the door said, as far as anybody can tell.
func (t *talk) take(ctx context.Context) (heard bool, err error) {
	asked, stop := context.WithCancel(ctx)
	defer stop()
	left, unwatch := false, func() {}
	message := &mailData{wire: t.wire, top: t.received(), patience: messageTime}
	message.whole = sync.OnceFunc(func() {
		unwatch = t.wire.watch(func() { left = true; stop() })
	})
	said := t.door.Message(asked, t.envelope, message).fair()
	unwatch()

	answer, whole := said, message.ended
	if err = message.skip(); errors.Is(err, errEndless) {
		_ = t.answer(tooBig)
		return false, err
	} else if err != nil {
		return false, t.broke(ctx, err)
	}
	switch fault := message.fault(); {
	case errors.Is(fault, errBroken):
		answer = broken
	case errors.Is(fault, errTooBig):
		answer = tooBig
	case said.Code == yes && !whole:
		answer = notNow
	}
	answer.End = said.End // whatever is said, the door says whether it is the last word
	if err = t.answer(answer); left {
		err = errGone // or it has closed its own side alone, and hears this
	}
	return answer == said && !errors.Is(err, errGone), err
}

// received is the line this server puts on top of a message (RFC 5321 section 4.4). It
// holds what the server knows itself. The client's own name stands in it only where it
// is a domain name, since it could be anything else, and its address always.
func (t *talk) received() string {
	address := literal(t.envelope.Client)
	from, err := mailtext.ParseDomain(t.envelope.Helo)
	if err != nil {
		from = address
	}
	with := t.protocol
	if t.envelope.Encryption != "" {
		with = "ESMTPS"
	}
	return fmt.Sprintf("Received: from %s (%s)\r\n\tby %s with %s; %s\r\n",
		from, address, t.server.Name, with, time.Now().UTC().Format(time.RFC1123Z))
}

// literal writes an address as SMTP does (RFC 5321 section 4.1.3).
func literal(address netip.Addr) string {
	if address.Is6() {
		return "[IPv6:" + address.String() + "]"
	}
	return "[" + address.String() + "]"
}
