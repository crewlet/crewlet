package mailserver

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/netip"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/walled"
)

// caught is an email as a door got it.
type caught struct {
	Envelope smtptalk.Envelope
	Text     string
	Whole    bool
}

// porter is a door that says yes, or what it has for a question, and writes down what it was
// asked. A question is its word, and behind that whom it is about.
type porter struct {
	answers map[string]smtptalk.Answer
	unread  bool                                                      // it answers without a look at the email
	ponders func(context.Context, *smtptalk.Answer)                   // before it answers to an email that it has read
	reads   func(context.Context, smtptalk.Envelope, io.Reader) error // in place of the porter

	mu     sync.Mutex
	asked  []string
	emails []caught
}

func (p *porter) ask(what, whom string) smtptalk.Answer {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked = append(p.asked, strings.TrimSpace(what+" "+whom))
	for _, question := range []string{strings.TrimSpace(what + " " + whom), what} {
		if a, is := p.answers[question]; is {
			return a
		}
	}
	return smtptalk.Answer{Code: 250, Enhanced: "2.0.0", Text: "Yes"}
}

func (p *porter) Connect(_ context.Context, client netip.Addr) smtptalk.Answer {
	return p.ask("connect", client.String())
}

func (p *porter) Mail(_ context.Context, e smtptalk.Envelope) smtptalk.Answer {
	return p.ask("mail", e.From.String())
}

func (p *porter) Rcpt(_ context.Context, to mailtext.Address) smtptalk.Answer {
	return p.ask("rcpt", to.String())
}

func (p *porter) Unheard(context.Context) { p.ask("unheard", "") }

func (p *porter) Message(ctx context.Context, e smtptalk.Envelope, message io.Reader) smtptalk.Answer {
	a := p.ask("message", "")
	if p.unread {
		return a
	}
	var text bytes.Buffer
	var err error
	if p.reads != nil {
		err = p.reads(ctx, e, message)
	} else {
		_, err = text.ReadFrom(message)
	}
	p.mu.Lock()
	p.emails = append(p.emails, caught{e, text.String(), err == nil})
	p.mu.Unlock()
	if p.ponders != nil {
		p.ponders(ctx, &a)
	}
	return a
}

// was is all that it was asked.
func (p *porter) was() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.asked)
}

// dialog is a mail server that brings an email, as far as a line at a time.
type dialog struct {
	conn net.Conn
	in   *bufio.Reader
}

func newDialog(conn net.Conn) *dialog { return &dialog{conn, bufio.NewReader(conn)} }

// hung is what a dialog hears where nothing comes any more.
const hung = "(nothing more)"

// hears is the last line of the next answer.
func (d *dialog) hears() string {
	for {
		line, err := d.in.ReadString('\n')
		if err != nil {
			return hung
		}
		if len(line) < 4 || line[3] != '-' {
			return strings.TrimSuffix(line, "\r\n")
		}
	}
}

// says sends some lines, and hears the answer to them.
func (d *dialog) says(lines string) string {
	_, _ = io.WriteString(d.conn, lines+"\r\n")
	return d.hears()
}

// encrypts goes on in secret, and is how.
func (d *dialog) encrypts(with *tls.Config) (tls.ConnectionState, error) {
	c := tls.Client(d.conn, with)
	if err := c.Handshake(); err != nil {
		return tls.ConnectionState{}, err
	}
	*d = *newDialog(c)
	return c.ConnectionState(), nil
}

// anyKey is the TLS of a mail server that asks nobody whose key that is, as all do by themselves.
func anyKey() *tls.Config { return &tls.Config{InsecureSkipVerify: true} }

// leaves is a mail server that has said all it had to.
func (d *dialog) leaves() { _ = d.conn.Close() }

// speaks has a server talk with a mail server, by the name that a stand-in takes for its script.
// That one's address is written as a listener has it that hears both kinds.
func speaks(ctx context.Context, t testing.TB, s *Server, name string, door smtptalk.Door) (*dialog, <-chan error) {
	t.Helper()
	its, mine := connected(t)
	over := make(chan error, 1)
	go func() {
		over <- s.serve(ctx, its, caller{Client: netip.MustParseAddr("::ffff:" + client), Name: name}, door)
	}()
	return newDialog(mine), over
}

// script is all that a mail server hears that says some lines, one after each answer.
func (d *dialog) script(t testing.TB, lines ...string) []string {
	t.Helper()
	heard := []string{d.hears()}
	for _, line := range lines {
		if line == "(encrypt)" {
			if _, err := d.encrypts(anyKey()); err != nil {
				t.Error(err)
			}
			continue
		}
		heard = append(heard, d.says(line))
	}
	d.leaves()
	return heard
}

// here is the name that these servers answer by.
const here = "mx.example.org"

// when is what differs in a letter by when it came.
var when = regexp.MustCompile(`; [^\r]*\r\n`)

// A TALK COMES TO THE SAME BEHIND THE WALLS AS IN FRONT OF THEM: the mail server hears the
// same, the door is asked the same, and an email arrives byte for byte.
func TestATalkBehindTheWalls(t *testing.T) {
	const hello, mail, ann, bob, data = "EHLO out.example.com", "MAIL FROM:<ada@example.com>", "RCPT TO:<ann@example.org>", "RCPT TO:<bob@example.org>", "DATA"
	letter := "Subject: Hello\r\n\r\n..a line with a dot, and an \u00e9\r\n" + strings.Repeat(strings.Repeat("x", 70)+"\r\n", 40_000) + "."
	no := smtptalk.Answer{Code: 550, Enhanced: "5.1.1", Text: "Nobody has this address"}
	for name, c := range map[string]struct {
		door  *porter
		says  []string
		last  string // which it hears
		whole int    // the emails that arrive
	}{
		"one email":                      {&porter{}, []string{hello, mail, ann, data, letter, "QUIT"}, "221 2.0.0 Goodbye", 1},
		"encrypted":                      {&porter{}, []string{hello, "STARTTLS", "(encrypt)", hello, mail, ann, data, letter}, "250 2.0.0 Yes", 1},
		"two, and one address is no one": {&porter{answers: map[string]smtptalk.Answer{"rcpt bob@example.org": no}}, []string{hello, mail, bob, ann, data, letter, mail, ann, data, letter, bob}, "503 5.5.1 Say MAIL first", 2},
		"to nobody":                      {&porter{answers: map[string]smtptalk.Answer{"rcpt": no}}, []string{hello, mail, bob, data}, "503 5.5.1 The message has no recipient", 0},
		"no to its connection":           {&porter{answers: map[string]smtptalk.Answer{"connect": {Code: 554, Text: "Not from there"}}}, nil, "554 5.0.0 Not from there", 0},
		"no to its return address":       {&porter{answers: map[string]smtptalk.Answer{"mail": {Code: 451, Text: "Later"}}}, []string{hello, mail, ann}, "503 5.5.1 Say MAIL first", 0},
		"enough in the middle":           {&porter{answers: map[string]smtptalk.Answer{"rcpt": {Code: 421, Text: "Enough"}}}, []string{hello, mail, ann, data}, hung, 0},
		"no to the email":                {&porter{answers: map[string]smtptalk.Answer{"message": {Code: 550, Enhanced: "5.7.1", Text: "Not proven", End: true}}}, []string{hello, mail, ann, data, letter}, "550 5.7.1 Not proven", 1},
		"no answer at all":               {&porter{answers: map[string]smtptalk.Answer{"message": {}}}, []string{hello, mail, ann, data, letter}, "451 4.3.0 No answer just now, try again later", 1},
		"to the postmaster, from nobody": {&porter{}, []string{"HELO [192.0.2.1]", "MAIL FROM:<>", "RCPT TO:<postmaster>", data, letter}, "250 2.0.0 Yes", 1},
		"an email that is broken":        {&porter{}, []string{hello, mail, ann, data, "Subject: Hello\r\n\r\na\nb\r\n.", "NOOP"}, "250 2.0.0 OK", 0},
		// A YES IS FOR A TEXT THAT THE DOOR HAS READ.
		"a yes to an email that was not read": {&porter{unread: true}, []string{hello, mail, ann, data, letter}, "451 4.3.0 No answer just now, try again later", 0},
		"a no to one":                         {&porter{unread: true, answers: map[string]smtptalk.Answer{"message": no}}, []string{hello, mail, ann, data, letter}, "550 5.1.1 Nobody has this address", 0},
		"another protocol":                    {&porter{}, []string{"GET / HTTP/1.1"}, "421 4.5.1 This is a mail server, say EHLO first", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inFront := &porter{answers: c.door.answers, unread: c.door.unread}
			its, mine := connected(t)
			go func() {
				_ = (&smtptalk.Server{Name: here, TLS: new(encryption).of(here)}).Serve(t.Context(), its, netip.MustParseAddr(client), inFront)
			}()
			want := newDialog(mine).script(t, c.says...)

			d, over := speaks(t.Context(), t, opened(t, Options{Folder: t.TempDir()}), here, c.door)
			got := d.script(t, c.says...)
			if err := <-over; err != nil {
				t.Errorf("the talk is %v", err)
			}
			if !slices.Equal(got, want) || got[len(got)-1] != c.last {
				t.Errorf("the mail server hears\n%q, want\n%q, and at last %q", got, want, c.last)
			}
			if !slices.Equal(c.door.was(), inFront.was()) {
				t.Errorf("the door is asked\n%q, want\n%q", c.door.was(), inFront.was())
			}
			whole := 0
			for n := range max(len(c.door.emails), len(inFront.emails)) {
				if n >= len(c.door.emails) || n >= len(inFront.emails) {
					t.Fatalf("%d emails arrive, want %d", len(c.door.emails), len(inFront.emails))
				}
				a, b := c.door.emails[n], inFront.emails[n]
				a.Text, b.Text = when.ReplaceAllString(a.Text, ""), when.ReplaceAllString(b.Text, "")
				if !reflect.DeepEqual(a, b) {
					t.Errorf("email %d is %+.200v, want %+.200v", n, a, b)
				}
				if a.Whole {
					whole++
				}
				if a.Whole && !strings.HasSuffix(a.Text, "\r\n.a line with a dot"+strings.TrimSuffix(strings.SplitAfterN(letter, "dot", 2)[1], ".")) {
					t.Errorf("email %d ends in %.100q", n, a.Text)
				}
			}
			if whole != c.whole {
				t.Errorf("%d emails arrive whole, want %d", whole, c.whole)
			}
		})
	}
}

// AN EMAIL OF ANY LENGTH THAT IS OFFERED ARRIVES BYTE FOR BYTE, encrypted too, and one byte more
// is told so. That is no lie of the process, which would end everybody else's talk with it.
func TestTheLongestEmailComesWhole(t *testing.T) {
	said := logged(t)
	s := keeping(t)
	var sum []byte
	door := &porter{reads: func(ctx context.Context, e smtptalk.Envelope, message io.Reader) error {
		f, err := s.Keep(ctx, e.Client, message)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		is, _ := f.Stat()
		text := bufio.NewReader(io.NewSectionReader(f, 0, is.Size()))
		for range 2 { // the line that this side puts on top
			if _, err := text.ReadString('\n'); err != nil {
				return err
			}
		}
		of := sha256.New()
		_, err = text.WriteTo(of)
		sum = of.Sum(nil)
		return err
	}}
	letter := bytes.Repeat([]byte("0123456789.12345678901234567890123456789012345678901234567890123456789\r\n.xy\r\n"), smtptalk.MaxMessage/77)
	letter = append(letter[:len(letter)-2], append(bytes.Repeat([]byte("x"), smtptalk.MaxMessage-len(letter)), "\r\n"...)...)
	want := sha256.Sum256(letter)
	for _, c := range []struct {
		letter []byte
		want   smtptalk.Result
	}{
		{letter, smtptalk.Result{Outcome: smtptalk.Delivered, Step: smtptalk.StepMessage, Code: 250, Enhanced: "2.0.0", Text: "Yes", Encrypted: true}},
		{append([]byte("x"), letter...), smtptalk.Result{Outcome: smtptalk.Refused, Step: smtptalk.StepMessage, Code: 552, Enhanced: "5.3.4", Encrypted: true}},
	} {
		sum = nil
		d, over := speaks(t.Context(), t, s, here, door)
		got, err := smtptalk.Deliver(t.Context(), d.conn, smtptalk.Delivery{Name: "out.example.com", From: address(t, "ada@example.com"),
			To: address(t, "ann@example.org"), Message: bytes.NewReader(c.letter)})
		if c.want.Text == "" {
			got.Text = ""
		}
		if err != nil || got != c.want {
			t.Errorf("one of %d bytes comes to %+v, %v, want %+v", len(c.letter), got, err, c.want)
		}
		if whole := bytes.Equal(sum, want[:]); whole != (c.want.Code == 250) {
			t.Errorf("that one of %d bytes arrives as it was sent is %t", len(c.letter), whole)
		}
		if err := <-over; err != nil {
			t.Error(err)
		}
	}
	if lines := said.String(); lines != "" {
		t.Errorf("the log says %q", lines)
	}
}

// Whoever has left waits for no answer, and a door that still works on his email hears so. That
// one has ended for him is nothing to anybody else.
func TestADoorHearsThatItsClientHasLeft(t *testing.T) {
	s := opened(t, Options{Folder: t.TempDir()})
	there := make(chan struct{})
	door := &porter{ponders: func(ctx context.Context, _ *smtptalk.Answer) { close(there); <-ctx.Done() }}
	d, over := speaks(t.Context(), t, s, here, door)
	d.hears()
	for _, line := range []string{"EHLO out.example.com", "MAIL FROM:<ada@example.com>", "RCPT TO:<ann@example.org>", "DATA"} {
		d.says(line)
	}
	if _, err := io.WriteString(d.conn, "Hello\r\n.\r\n"); err != nil {
		t.Fatal(err)
	}
	<-there
	d.leaves()
	if err := <-over; err != nil {
		t.Errorf("the talk is %v", err)
	}
	if was := door.was(); was[len(was)-1] != "unheard" {
		t.Errorf("the door is asked %q", was)
	}
}

// A TALK THAT THE ENGINE GIVES UP IS OVER IN ITS PROCESS TOO. The door has given its place back by
// then, so one that went on would be one more than it lets in, and nobody would hear of it. Here
// the answer is longer than any message between the two may be, which is a fault of this side
// alone: nobody else's talk ends for it, and the log says so.
func TestATalkThatIsGivenUpIsOver(t *testing.T) {
	said := logged(t)
	s := opened(t, Options{Folder: t.TempDir()})
	s.texts.free = 0
	d, over := speaks(t.Context(), t, s, here, &porter{answers: map[string]smtptalk.Answer{"mail": {Code: 250, Text: strings.Repeat("x", walled.MaxMessage)}}})
	if err := d.conn.SetReadDeadline(time.Now().Add(time.Minute)); err != nil { // else this would hang where a talk goes on
		t.Fatal(err)
	}
	d.hears()
	d.says("EHLO out.example.com")
	if heard := d.says("MAIL FROM:<ada@example.com>"); heard != "451 4.3.0 No answer just now, try again later" {
		t.Errorf("the mail server hears %q", heard)
	}
	if err := <-over; err == nil || !strings.Contains(err.Error(), "cannot be sent") {
		t.Errorf("the talk is %v", err)
	}
	if heard := d.hears(); heard != "421 4.3.2 This server is stopping, try again later" {
		t.Errorf("behind that it hears %q", heard)
	}
	if left := processes(); len(left) != 1 {
		t.Errorf("there are the processes %v, want the one that is not to blame", left)
	}
	if lines := said.String(); strings.Count(lines, "level=ERROR msg=email_not_served") != 1 || strings.Count(lines, "\n") != 1 {
		t.Errorf("the log says %q", lines)
	}
}

// puts is a step of a stand-in's: a question of a talk, and the wait for its answer.
func puts(question string) string { return "say " + question + "\nhear\n" }

// The questions of a talk, as its process says them.
const (
	aMail    = `{"what":"mail","helo":"out.example.com","address":"ada@example.com"}`
	anRcpt   = `{"what":"rcpt","address":"ann@example.org"}`
	aMessage = `{"what":"message"}`
)

// ONE LIE ENDS THE PROCESS, AND EVERY TALK IN IT: whoever got in has everybody's. Each is told by
// a closed connection, which has its email come again.
func TestATalkThatLiesEndsThemAll(t *testing.T) {
	first := puts(aMail) + puts(anRcpt)
	for name, script := range map[string]string{
		"a stream":                        "stream " + theirs,
		"another shape":                   `say {"` + theirs + `":1}`,
		"no object":                       `say "` + theirs + `"`,
		"a kind that there is not":        `say {"what":"` + theirs + `"}`,
		"an address that is none":         `say {"what":"mail","helo":"a.example","address":"` + theirs + `"}`,
		"a name that is too long":         `say {"what":"mail","helo":"` + strings.Repeat("a", 3_000) + `"}`,
		"a recipient before its email":    "say " + anRcpt,
		"an email to nobody":              puts(aMail) + "say " + aMessage,
		"a question before its answer":    "say " + aMail + "\nsay " + aMail,
		"whom it is from":                 `say {"what":"mail","helo":"a.example","client":"10.0.0.5"}`,
		"for whom it is":                  first + `say {"what":"message","to":["bob@example.org"]}`,
		"a question in place of the text": first + "say " + aMessage + "\nsay " + aMessage,
		"a text that is too long":         first + "say " + aMessage + "\nflood 26216000\nhear",
		"no text, and it leaves":          first + "say " + aMessage + "\nleave",
	} {
		t.Run(name, func(t *testing.T) {
			r := recorder(t)
			s := played(t, Options{Metrics: r, Folder: t.TempDir()})
			said := logged(t)
			there := make(chan struct{})
			beside := &porter{answers: map[string]smtptalk.Answer{}}
			other, cut := speaks(t.Context(), t, s, "tell 220 hello\nstay", beside)
			go func() { defer close(there); other.hears() }()
			<-there

			door := &porter{}
			d, over := speaks(t.Context(), t, s, script, door)
			err := <-over
			var bad lie
			var end *walled.EndError
			if !errors.As(err, &bad) && (!errors.As(err, &end) || end.Reason != walled.BrokeRules) || strings.Contains(err.Error(), theirs) {
				t.Errorf("it comes to %v, want a lie", err)
			}
			if err := <-cut; err == nil || strings.Contains(err.Error(), theirs) {
				t.Errorf("the talk beside it comes to %v", err)
			}
			if a, b := d.hears(), other.hears(); a != hung || b != hung {
				t.Errorf("the mail servers hear %q and %q", a, b)
			}
			if left := processes(); len(left) > 0 {
				t.Errorf("there still are the processes %v", left)
			}
			for _, e := range door.emails {
				if e.Whole {
					t.Errorf("the door has the email %+.200v", e)
				}
			}
			_ = s.Close()
			if got := counted(r, metrics.EmailWorkerRuns); !slices.Equal(got, []string{"talk lied 1"}) {
				t.Errorf("counted are %q", got)
			}
			if lines := said.String(); strings.Count(lines, "level=ERROR msg=email_worker_lied") != 1 || strings.Count(lines, "\n") != 1 ||
				!strings.Contains(lines, "job=talk") || strings.Contains(lines, theirs) {
				t.Errorf("the log says %q", lines)
			}
		})
	}
}

// THE ENGINE BELIEVES ITS OWN ENVELOPE: what a process that was broken into says of an email is
// who it says it is from, as anybody may, and nothing else.
func TestTheEngineBelievesItsOwnEnvelope(t *testing.T) {
	s := played(t, Options{Folder: t.TempDir()})
	door := &porter{answers: map[string]smtptalk.Answer{"rcpt bob@example.org": {Code: 550}}}
	d, over := speaks(t.Context(), t, s, puts(aMail)+puts(strings.Replace(anRcpt, "ann", "bob", 1))+puts(anRcpt)+
		"say "+aMessage+"\nstream "+theirs+"\nhear", door)
	if err := <-over; err != nil {
		t.Errorf("the truth is %v", err)
	}
	d.leaves()
	want := []caught{{smtptalk.Envelope{Client: netip.MustParseAddr(client), Helo: "out.example.com", From: address(t, "ada@example.com"),
		To: []mailtext.Address{address(t, "ann@example.org")}}, theirs, true}}
	if !reflect.DeepEqual(door.emails, want) {
		t.Errorf("the door has %+v, want %+v", door.emails, want)
	}
	if was := door.was(); was[0] != "connect "+client {
		t.Errorf("the door is asked %q", was)
	}
}
