package smtptalk

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// stops ends a talk's context, and holds the talk to be over at once with these words.
//
//fixedwait:bubble
func (s *served) stops(want ...string) {
	s.t.Helper()
	before := time.Now()
	s.stop()
	s.hears(want...)
	if err := s.ended(); err == nil {
		s.t.Error("Serve says that all went well")
	}
	if took := time.Since(before); took != 0 {
		s.t.Errorf("the talk went on for %v", took)
	}
}

// TestAStoppingServerSaysSo: where it waits for a command or for a message it is a 421,
// and where the client waits for the door's answer it is a 451 first.
func TestAStoppingServerSaysSo(t *testing.T) {
	const closing = "421 4.3.2 This server has to end the connection"
	t.Run("before a command", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := talking(t, mx, &record{})
			s.hears("220 ")
			s.stops(closing)
		})
	})
	t.Run("in a command", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := talking(t, mx, &record{})
			s.hears("220 ")
			s.says("MAIL FR")
			s.stops(closing)
		})
	})
	t.Run("in a message", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			door := &record{}
			s := begun(t, door)
			s.lines("Subject: x", "", "half a")
			s.stops(closing)
			if door.mails[0].err == nil || door.unheard != 1 {
				t.Errorf("the door has %v, unheard %d; want half a message with an error, unheard once", door.mails[0].err, door.unheard)
			}
		})
	})
	t.Run("while the door thinks", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			door := &record{message: func(ctx context.Context, _ Envelope, message io.Reader) Answer {
				_, _ = io.Copy(io.Discard, message)
				<-ctx.Done()
				return Answer{}
			}}
			s := begun(t, door)
			s.lines(".")
			s.hears()
			s.stops("451 4.3.0 ", closing)
			if door.unheard != 0 {
				t.Error("the door is told that nobody heard the 451, which was heard")
			}
		})
	})
	t.Run("while the door thinks about a recipient", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			asked, stopped := make(chan struct{}), make(chan struct{})
			door := &record{mail: func(Envelope) Answer {
				close(asked)
				<-stopped
				return Answer{}
			}}
			s := talking(t, mx, door)
			s.lines("EHLO client.example")
			s.watched()
			// What the client sent ahead is not answered any more.
			s.lines("MAIL FROM:<>", "NOOP", "NOOP")
			<-asked
			s.hears("220 ", "250-", "250-", "250-", "250-", "250 ")
			s.stop()
			close(stopped)
			s.hears("451 4.3.0 ", closing)
			_ = s.ended()
		})
	})
	// The message is the door's from its yes on, whenever it said so. A client that did
	// not hear it would bring the message again.
	t.Run("and the door has just said yes", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			door := &record{message: func(ctx context.Context, _ Envelope, message io.Reader) Answer {
				_, _ = io.Copy(io.Discard, message)
				<-ctx.Done()
				time.Sleep(3 * time.Second) // it finishes what it began
				return taken
			}}
			s := begun(t, door)
			s.lines(".")
			s.hears()
			s.stop()
			time.Sleep(3 * time.Second)
			s.hears("250 2.0.0 Taken", closing)
			_ = s.ended()
			if door.unheard != 0 {
				t.Error("the door is told that nobody heard its yes, which was heard")
			}
		})
	})
	t.Run("and the client does not listen", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := talking(t, mx, &record{})
			s.hears("220 ")
			s.deaf()
			s.stop()
			time.Sleep(2 * time.Second)
			if _ = s.ended(); s.took != lookTime+2*time.Second {
				t.Errorf("the talk went on for %v, want two seconds for the last word", s.took)
			}
		})
	})
	t.Run("before the first word", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, stop := context.WithCancel(t.Context())
			stop()
			client, conn := newFar(t)
			err := mx.Serve(ctx, conn, here, &record{connect: nil})
			client.hears("220 ", closing)
			if err == nil {
				t.Error("Serve says that all went well")
			}
		})
	})
}

// waits is a door that thinks about one question until its context ends.
type waits struct {
	record
	at string
}

func (w *waits) answer(ctx context.Context, at string) Answer {
	if at == w.at {
		<-ctx.Done()
	}
	return taken
}

func (w *waits) Connect(ctx context.Context, _ netip.Addr) Answer    { return w.answer(ctx, "connect") }
func (w *waits) Mail(ctx context.Context, _ Envelope) Answer         { return w.answer(ctx, "mail") }
func (w *waits) Rcpt(ctx context.Context, _ mailtext.Address) Answer { return w.answer(ctx, "rcpt") }

// TestEveryQuestionEndsWithTheTalk: a door that waits for something else does not hold up a
// server that stops, whichever question it was asked.
func TestEveryQuestionEndsWithTheTalk(t *testing.T) {
	for _, at := range []string{"connect", "mail", "rcpt"} {
		t.Run(at, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := talking(t, mx, &waits{at: at})
				s.lines("HELO client.example")
				s.watched()
				s.lines("MAIL FROM:<>", "RCPT TO:<maya@mx.example.com>")
				s.goesOn()
				s.stop()
				_ = s.ended()
			})
		})
	}
}

// halfClosing is a connection that can say that it is done and be read all the same, as
// one over TCP can.
type halfClosing struct {
	net.Conn
	said chan time.Time
}

func (h halfClosing) CloseWrite() error {
	h.said <- time.Now()
	return nil
}

// TestALastWordHasTwoSeconds to be read, and a server that stops in the meantime does not
// take them back. That it is the last one is said at once.
func TestALastWordHasTwoSeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, conn := newFar(t)
		ctx, stop := context.WithCancel(t.Context())
		said, done := make(chan time.Time, 1), make(chan time.Time, 1)
		go func() {
			_ = mx.Serve(ctx, halfClosing{conn, said}, here, &record{})
			done <- time.Now()
		}()
		client.watched()
		start := time.Now()
		client.lines("QUIT")
		client.hears("220 ", "221 ")
		time.Sleep(time.Second)
		stop()
		if end := <-done; !end.Equal(start.Add(2 * time.Second)) {
			t.Errorf("the talk ended at %v, want two seconds behind the last word, at %v", end, start.Add(2*time.Second))
		}
		if end := <-said; !end.Equal(start) {
			t.Errorf("that nothing more comes was said at %v, want it behind the last word, at %v", end, start)
		}
	})
}

// TestTheDoorHearsThatNobodyHeardIt: a client that leaves behind its last byte has no
// answer and brings the message again. The door is told, and its context ends at once,
// so that it does not go on thinking for nobody.
func TestTheDoorHearsThatNobodyHeardIt(t *testing.T) {
	t.Run("the client leaves while the door thinks", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			door := &record{}
			door.message = func(ctx context.Context, envelope Envelope, message io.Reader) Answer {
				answer := door.read(envelope, message)
				<-ctx.Done()
				return answer // a yes, and too late
			}
			s := begun(t, door)
			s.lines("Subject: x", "", ".")
			time.Sleep(10 * time.Minute) // as long as a client waits
			s.goesOn()
			_ = s.conn.Close()
			if err := s.ended(); !errors.Is(err, errGone) {
				t.Errorf("Serve says %v, want that the client left", err)
			}
			if door.mails[0].err != nil || door.unheard != 1 || door.asked[len(door.asked)-1] != "unheard" {
				t.Errorf("the door was asked %q and has %+v, want a whole message and to be told that nobody heard", door.asked, door.mails)
			}
		})
	})
	t.Run("the client leaves in the message", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			door := &record{}
			s := begun(t, door)
			s.says("Subject: x\r\n\r\nhalf a line\r\n.\r")
			s.hears()
			_ = s.conn.Close()
			_ = s.ended()
			if len(door.mails) != 1 || !errors.Is(door.mails[0].err, io.ErrUnexpectedEOF) || door.unheard != 1 {
				t.Errorf("the door has %+v, unheard %d; want a message that broke off, unheard once", door.mails, door.unheard)
			}
		})
	})
	t.Run("the client takes no answer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			door := &record{}
			s := begun(t, door)
			// The far end of a pipe that nobody reads: the answer has nowhere to go.
			s.deaf()
			s.lines(".")
			time.Sleep(5 * time.Minute)
			if err := s.ended(); !errors.Is(err, errGone) {
				t.Errorf("Serve says %v, want that the client is as good as gone", err)
			}
			if door.unheard != 1 {
				t.Errorf("the door was told %d times that nobody heard it, want once", door.unheard)
			}
		})
	})
	t.Run("the client goes on before it has its answer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			door := &record{}
			door.message = func(ctx context.Context, envelope Envelope, message io.Reader) Answer {
				answer := door.read(envelope, message)
				time.Sleep(time.Minute)
				if ctx.Err() != nil {
					t.Error("the door's context has ended, and the client is there")
				}
				return answer
			}
			s := begun(t, door)
			s.lines(".", "MAIL FROM:<bo@client.example>", "RCPT TO:<maya@mx.example.com>", "DATA")
			time.Sleep(time.Minute)
			s.watched()
			s.hears("250 ", "250 ", "250 ", "354 ")
			s.lines("second", ".", "QUIT")
			time.Sleep(time.Minute)
			s.hears("250 ", "221 ")
			_ = s.ended()
			if len(door.mails) != 2 || door.unheard != 0 {
				t.Errorf("the door has %d messages, unheard %d; want two, all heard", len(door.mails), door.unheard)
			}
		})
	})
}
