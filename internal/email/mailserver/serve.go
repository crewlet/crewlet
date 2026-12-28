package mailserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/walled"
)

// takes is a yes.
var takes = smtptalk.Answer{Code: 250}

// notServed is what a mail server hears for which there can be no talk.
var notServed = smtptalk.Answer{Code: 421, Enhanced: "4.3.0", Text: "This server can take no email at the moment, try again later"}

// noRoom is what a mail server hears before it sends a text for which the disk has no room, as
// Postfix has it where its own is full (queue_minfree, RFC 3463 section 3.4).
var noRoom = smtptalk.Answer{Code: 452, Enhanced: "4.3.1", Text: "There is no room for another email at the moment, try again later"}

// longestTalk is when the engine ends a process for a talk that does not end by itself, as each
// does after half an hour. The minute is for its last answer, for the goodbye, and for a machine
// with too little of everything.
const longestTalk = smtptalk.MaxTalk + time.Minute

// Serve talks with the mail server at the other end of c, which has connected from client, and
// closes c. It asks door what a [smtptalk.Server] asks, in the same order and one question at a
// time, on this goroutine. It returns once that is over, and then asks nothing any more.
//
// WHO MAY CONNECT IS ASKED BEFORE THE PROCESS HAS THE CONNECTION, so nobody who is turned away
// costs it anything, however many they are. It takes 256 talks at once (internal/walled), so a
// door lets fewer in.
//
// THE TALK HAPPENS IN A PROCESS THAT EVERY TALK IS IN, so all of them end where that one does,
// and whoever was to bring an email brings it again. The next talk has a new one. An error is
// why there was no talk, or why it was cut. What whoever runs this machine has to know of that
// is in the log already.
//
// Once ctx is over, or the server closes, the talk says goodbye: 421, or first the door's last
// answer, which has to come soon then ([smtptalk.Door]).
func (s *Server) Serve(ctx context.Context, c *net.TCPConn, client netip.Addr, door smtptalk.Door) error {
	name := ""
	if s.name != nil {
		name = s.name()
	}
	if _, err := mailtext.ParseDomain(name); err != nil {
		smtptalk.Refuse(c, notServed)
		return s.unserved(errors.New("email.server_name, by which this server answers, is missing or no host name"))
	}
	return s.serve(ctx, c, caller{Client: client, Name: name}, door)
}

// unserved has the log say why a connection came to nothing, where no process ended that says it.
func (s *Server) unserved(why error) error {
	s.tell(event{JobTalk, outcomeNotServed}, why.Error())
	return fmt.Errorf("mailserver: %s: %w", JobTalk, why)
}

func (s *Server) serve(ctx context.Context, c *net.TCPConn, with caller, door smtptalk.Door) error {
	if with.Client = with.Client.Unmap().WithZone(""); !with.Client.IsValid() {
		smtptalk.Refuse(c, notServed)
		return s.unserved(errors.New("the address of who has connected is missing"))
	}
	ctx, leave, err := s.enter(ctx)
	if err != nil {
		smtptalk.Refuse(c, notServed)
		return err
	}
	defer leave()
	if a := door.Connect(ctx, with.Client); a.Code != takes.Code || a.End {
		smtptalk.Refuse(c, a)
		return nil
	}
	one, ch, err := s.connect(ctx, c)
	if err != nil {
		smtptalk.Refuse(c, notServed)
		return err
	}
	defer func() { _ = ch.Close() }()
	t := &conversation{s: s, door: door, ch: ch, course: course{envelope: smtptalk.Envelope{Client: with.Client}}}
	err = t.run(ctx, order{Job: JobTalk, Caller: with})
	var said lie
	switch {
	case err == nil:
		return nil
	case errors.As(err, &said):
		one.lied(said)
	case one.p.Err() == nil && ctx.Err() == nil:
		return s.unserved(err) // so it was cut by this side, and nobody was told to stop
	}
	return fmt.Errorf("mailserver: %s: %w", JobTalk, err)
}

// conversation is the engine's side of one talk.
type conversation struct {
	s      *Server
	door   smtptalk.Door
	ch     channel
	course course
	stop   context.CancelFunc // of the last question, for whoever listens
	told   bool               // the door knows that nobody heard its last word on an email
}

// channel is the one to the talk's process, a [walled.Channel].
type channel interface {
	Send(ctx context.Context, v any) error
	Receive(ctx context.Context, v any) error
	ReceiveStream(ctx context.Context, w io.Writer, most int64) (int64, error)
}

// Why a talk was cut that went on for too long: its process did not end it, or the engine's door
// did not answer.
var (
	errLate     = errors.New("the talk did not end in its time")
	errDoorLate = errors.New("the door did not answer in the time of the talk")
)

// run answers a talk until that is over. The door is asked here, and somebody else listens
// meanwhile: to the text that the door reads, and for that nobody waits for its answer.
func (t *conversation) run(ctx context.Context, begin order) error {
	// The channel has a context of its own, or the end of ctx would leave no way to say so.
	talk, end := context.WithCancelCause(context.WithoutCancel(ctx))
	late := time.AfterFunc(longestTalk, func() { end(t.course.late()) })
	defer late.Stop()
	questions := make(chan func() smtptalk.Answer)
	var heard error
	var listening sync.WaitGroup
	defer func() { end(nil); listening.Wait() }()
	if err := t.ch.Send(talk, begin); err != nil && !isGone(err) {
		return err
	}
	listening.Go(func() {
		defer close(questions)
		heard = t.listen(ctx, talk, questions)
	})
	// What the process has left once it was told to end, and since when it runs. ONLY THE DOOR'S
	// OWN TIME DOES NOT COUNT: whoever got in could else ask on and on, and hold up [Server.Close].
	goodbye, since := smtptalk.MaxGoodbye, time.Time{}
	for told := ctx.Done(); ; {
		var say answering
		select {
		case <-told:
			told = nil
		case ask, more := <-questions:
			if !more {
				return t.cameTo(ctx, heard)
			}
			if told == nil {
				late.Stop()
				goodbye -= time.Since(since)
			}
			a := ask()
			t.course.hears(a)
			say.Answer = &a
		}
		if told == nil {
			since = time.Now()
			late.Reset(goodbye)
		}
		// Of a process that is gone the listener hears how it ended.
		if err := t.ch.Send(talk, say); err != nil && !isGone(err) {
			end(err)
		}
	}
}

// cameTo is how a talk ended, from the error that its listener stopped with.
func (t *conversation) cameTo(ctx context.Context, heard error) error {
	switch {
	case errors.Is(heard, io.EOF):
		return t.course.ends()
	case errors.Is(heard, io.ErrUnexpectedEOF):
		return lie("it left without a word")
	case errors.Is(heard, errLate) && ctx.Err() != nil:
		return context.Cause(ctx) // its goodbye was given up
	case errors.Is(heard, errLate):
		return lie("it did not end a talk that had gone on for longer than any may")
	}
	return heard
}

// listen hears the process out. Each question goes to whoever asks the door, and its context
// ends with ctx or once nobody waits for the answer. talk is the channel's.
func (t *conversation) listen(ctx, talk context.Context, questions chan<- func() smtptalk.Answer) error {
	t.stop = func() {}
	defer func() { t.stop() }()
	for {
		var said talking
		err := t.ch.Receive(talk, &said)
		if err != nil && talk.Err() != nil {
			return context.Cause(talk)
		}
		if err != nil {
			return err
		}
		envelope, err := t.course.asks(said)
		if err != nil {
			return err
		}
		t.stop()
		if said.What == notWaiting {
			continue
		}
		var open context.Context
		open, t.stop = context.WithCancel(ctx)
		var text *io.PipeReader
		var into *io.PipeWriter
		if said.What == askedMessage {
			text, into = io.Pipe()
			// Or the door would wait for the rest of it, and the talk could not end. It is no
			// io.EOF, whatever ctx ended for.
			context.AfterFunc(open, func() { _ = into.CloseWithError(fmt.Errorf("%w: %w", errCut, context.Cause(open))) })
		}
		select {
		case questions <- func() smtptalk.Answer { return t.ask(open, said, envelope, text) }:
		case <-talk.Done():
			return context.Cause(talk)
		}
		if into != nil {
			if err := t.takeIn(talk, into); err != nil {
				return err
			}
		}
	}
}

// takeIn hands a text on as it comes. ONLY WHERE NOTHING OF IT IS MISSING DOES IT END WITH
// [io.EOF].
func (t *conversation) takeIn(talk context.Context, into *io.PipeWriter) error {
	_, err := t.ch.ReceiveStream(talk, unwanted{into}, mailread.MaxMessage)
	if err == nil {
		return into.Close()
	}
	_ = into.CloseWithError(errCut)
	if errors.Is(err, walled.ErrBrokenOff) {
		return nil // what was wrong with it the other server hears from the process
	}
	if talk.Err() != nil {
		return context.Cause(talk)
	}
	return err
}

// unwanted is a text that goes on where its reader has left, since the other server hears its
// answer only behind the end.
type unwanted struct{ *io.PipeWriter }

func (u unwanted) Write(p []byte) (int, error) {
	_, _ = u.PipeWriter.Write(p)
	return len(p), nil
}

// ask has the door answer one question.
func (t *conversation) ask(ctx context.Context, q talking, e smtptalk.Envelope, text *io.PipeReader) smtptalk.Answer {
	switch q.What {
	case askedMail:
		if err := t.s.texts.room(email.NetworkOf(e.Client)); err != nil {
			t.s.tell(event{JobTalk, outcomeNoRoom}, err.Error())
			return noRoom
		}
		return t.door.Mail(ctx, e)
	case askedRcpt:
		return t.door.Rcpt(ctx, q.Address)
	case askedMessage:
		defer func() { _ = text.Close() }()
		whole := &toItsEnd{Reader: text}
		a := t.door.Message(ctx, e, whole)
		if t.told = a.Code == 250 && !whole.is; t.told {
			// A YES IS FOR A TEXT THAT THE DOOR HAS READ ([smtptalk.Door]), and the process
			// knows only that it handed all of it on.
			t.door.Unheard(context.WithoutCancel(ctx))
			return smtptalk.Answer{End: a.End}
		}
		return a
	}
	if !t.told {
		t.door.Unheard(context.WithoutCancel(ctx))
	}
	return smtptalk.Answer{}
}

// toItsEnd is a text, and whether somebody has read it to its end.
type toItsEnd struct {
	io.Reader
	is bool
}

func (r *toItsEnd) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.is = r.is || err == io.EOF //nolint:errorlint // only that itself is the end of a text
	return n, err
}
