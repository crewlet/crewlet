package smtptalk

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// here is a client's address in every test that does not care.
var here = netip.MustParseAddr("192.0.2.7")

// taken is a door's yes.
var taken = Answer{Code: 250, Enhanced: "2.0.0", Text: "Taken"}

// mail is a message as a door got it.
type mail struct {
	envelope Envelope
	text     string // with the Received line on top
	err      error  // nil where it came to an io.EOF
}

// record is a door that writes down what it is asked. A question without a function of
// its own is answered with a yes, and a message only if it came whole.
type record struct {
	connect func(netip.Addr) Answer
	mail    func(Envelope) Answer
	rcpt    func(mailtext.Address) Answer
	message func(context.Context, Envelope, io.Reader) Answer

	asked   []string // a word for each question
	mails   []mail
	unheard int
}

func (r *record) Connect(_ context.Context, client netip.Addr) Answer {
	r.asked = append(r.asked, "connect "+client.String())
	if r.connect != nil {
		return r.connect(client)
	}
	return taken
}

func (r *record) Mail(_ context.Context, envelope Envelope) Answer {
	r.asked = append(r.asked, "mail "+envelope.From.String())
	if r.mail != nil {
		return r.mail(envelope)
	}
	return taken
}

func (r *record) Rcpt(_ context.Context, to mailtext.Address) Answer {
	r.asked = append(r.asked, "rcpt "+to.String())
	if r.rcpt != nil {
		return r.rcpt(to)
	}
	return taken
}

func (r *record) Message(ctx context.Context, envelope Envelope, message io.Reader) Answer {
	r.asked = append(r.asked, "message")
	if r.message != nil {
		return r.message(ctx, envelope, message)
	}
	return r.read(envelope, message)
}

// read takes a message the way an honest door does.
func (r *record) read(envelope Envelope, message io.Reader) Answer {
	text, err := io.ReadAll(message)
	r.mails = append(r.mails, mail{envelope: envelope, text: string(text), err: err})
	if err != nil {
		return Answer{}
	}
	return taken
}

func (r *record) Unheard(ctx context.Context) {
	r.asked = append(r.asked, "unheard")
	r.unheard++
	if ctx.Err() != nil {
		panic("the door is told that nobody heard it in a context that is over")
	}
}

// discards is a door that takes everything and keeps nothing.
type discards struct{}

func (discards) Connect(context.Context, netip.Addr) Answer    { return taken }
func (discards) Mail(context.Context, Envelope) Answer         { return taken }
func (discards) Rcpt(context.Context, mailtext.Address) Answer { return taken }
func (discards) Unheard(context.Context)                       {}
func (discards) Message(_ context.Context, _ Envelope, message io.Reader) Answer {
	if _, err := io.Copy(io.Discard, message); err != nil {
		return Answer{}
	}
	return taken
}

// received takes the Received line off a message, and returns it apart.
func received(t testing.TB, text string) (line, message string) {
	t.Helper()
	first, rest, _ := strings.Cut(text, "\r\n")
	second, message, ok := strings.Cut(rest, "\r\n")
	if !ok || !strings.HasPrefix(first, "Received: ") || !strings.HasPrefix(second, "\t") {
		t.Fatalf("the message begins with %q, want a Received line of two", first+"\r\n"+second)
	}
	return first + second, message
}

// far is the other end of a talk inside a synctest bubble. What it says waits until the
// talk reads it, and what it hears is collected, so neither side can hold up the test.
type far struct {
	t    testing.TB
	conn net.Conn
	out  chan []byte

	mu     sync.Mutex
	heard  bytes.Buffer
	closed bool // the talk has closed the connection
	full   bool // nothing more is heard
}

// newFar returns one end for the test and the other one for the talk.
func newFar(t testing.TB) (*far, net.Conn) {
	near, conn := net.Pipe()
	f := &far{t: t, conn: conn, out: make(chan []byte, 4096)}
	go func() {
		for data := range f.out {
			_, _ = f.conn.Write(data) // where the talk is over, it is for nobody
		}
	}()
	go f.listen()
	t.Cleanup(func() { close(f.out); _ = conn.Close() })
	return f, near
}

// listen collects what the talk says, until the connection ends or the far end is deaf.
func (f *far) listen() {
	buffer := make([]byte, 4096)
	for {
		count, err := f.conn.Read(buffer)
		f.mu.Lock()
		f.heard.Write(buffer[:count])
		f.closed = err != nil && !f.full
		f.mu.Unlock()
		if err != nil {
			return
		}
	}
}

// deaf has the far end read nothing any more, while its connection stays open.
func (f *far) deaf() {
	f.mu.Lock()
	f.full = true
	f.mu.Unlock()
	_ = f.conn.SetReadDeadline(past)
}

// says queues text as it stands.
func (f *far) says(text string) { f.out <- []byte(text) }

// lines queues lines, each with its CRLF, in one piece.
func (f *far) lines(lines ...string) { f.says(strings.Join(lines, "\r\n") + "\r\n") }

// watched lets the moment pass for which a server watches whoever has connected or said EHLO,
// HELO, STARTTLS or DATA, and waits until it has answered.
//
//fixedwait:bubble
func (f *far) watched() {
	time.Sleep(lookTime)
	synctest.Wait()
}

// hears waits until nothing moves any more, and holds what came since the last time to
// the lines that are wanted: as many of them, each beginning as its want.
func (f *far) hears(want ...string) {
	f.t.Helper()
	synctest.Wait()
	f.mu.Lock()
	text := f.heard.String()
	f.heard.Reset()
	f.mu.Unlock()
	var lines []string
	if text != "" {
		whole, ok := strings.CutSuffix(text, "\r\n")
		if !ok {
			f.t.Fatalf("heard %q, which ends in no line end", text)
		}
		lines = strings.Split(whole, "\r\n")
	}
	for at := range max(len(lines), len(want)) {
		if at >= len(lines) || at >= len(want) || !strings.HasPrefix(lines[at], want[at]) {
			f.t.Fatalf("heard\n  %s\nwant\n  %s", strings.Join(lines, "\n  "), strings.Join(want, "\n  "))
		}
	}
}

// isClosed reports whether the talk has closed the connection.
func (f *far) isClosed() bool {
	synctest.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

// served is a talk under way in a bubble, seen from the client.
type served struct {
	*far
	stop context.CancelFunc
	done chan error
	took time.Duration // from the first byte to the end
	over time.Time     // when that was
}

// talking begins a talk with a door, as far as its greeting.
//
//fixedwait:bubble
func talking(t testing.TB, server *Server, door Door) *served {
	s := connected(t, server, door)
	s.watched()
	return s
}

// connected begins a talk that has not said a word yet.
//
//fixedwait:bubble
func connected(t testing.TB, server *Server, door Door) *served {
	client, conn := newFar(t)
	ctx, stop := context.WithCancel(t.Context())
	s := &served{far: client, stop: stop, done: make(chan error, 1)}
	go func() {
		start := time.Now()
		err := server.Serve(ctx, conn, here, door)
		s.over = time.Now()
		s.took = s.over.Sub(start)
		s.done <- err
	}()
	t.Cleanup(stop)
	return s
}

// ended waits until the talk is over, and returns what Serve said.
func (s *served) ended() error {
	s.t.Helper()
	synctest.Wait()
	select {
	case err := <-s.done:
		if !s.full && !s.isClosed() {
			s.t.Fatal("the talk is over and its connection open")
		}
		return err
	default:
		s.t.Fatal("the talk goes on, want its end")
		return nil
	}
}

// goesOn fails the test where the talk is over.
func (s *served) goesOn() {
	s.t.Helper()
	synctest.Wait()
	select {
	case err := <-s.done:
		s.t.Fatalf("the talk is over (%v), want it to go on", err)
	default:
	}
}

// mx is the server in every test that does not care.
var mx = &Server{Name: "mx.example.com"}

// converse plays a script against a server: "C: " lines are the client's, and those that
// follow each other go out in one piece; "S: " lines are how the server's lines begin.
// A script that ends in "S: END" wants the connection closed, and any other one wants the
// talk to go on.
func converse(t *testing.T, server *Server, door Door, script ...string) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		t.Helper()
		s := talking(t, server, door)
		end := false
		for len(script) > 0 {
			var said, want []string
			for len(script) > 0 && strings.HasPrefix(script[0], "C: ") {
				said, script = append(said, script[0][3:]), script[1:]
			}
			for len(script) > 0 && strings.HasPrefix(script[0], "S: ") {
				want, script = append(want, script[0][3:]), script[1:]
			}
			if len(want) > 0 && want[len(want)-1] == "END" {
				end, want = true, want[:len(want)-1]
			}
			if len(said) > 0 {
				s.lines(said...)
				s.watched()
			}
			s.hears(want...)
		}
		if end {
			_ = s.ended()
		} else {
			s.goesOn()
		}
	})
}

// after is a script behind a greeting and an EHLO.
func after(script ...string) []string {
	return append([]string{
		"S: 220 mx.example.com ESMTP",
		"C: EHLO client.example",
		"S: 250-mx.example.com", "S: 250-PIPELINING", "S: 250-SIZE 26214400", "S: 250-8BITMIME",
		"S: 250 ENHANCEDSTATUSCODES",
	}, script...)
}
