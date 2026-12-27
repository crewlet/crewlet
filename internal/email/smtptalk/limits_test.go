package smtptalk

import (
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// begun is a talk as far as it takes a message, with nothing left to hear.
//
//fixedwait:bubble
func begun(t *testing.T, door Door) *served {
	t.Helper()
	s := talking(t, mx, door)
	s.lines("EHLO client.example")
	s.watched()
	s.hears("220 ", "250-", "250-", "250-", "250-", "250 ")
	s.lines("MAIL FROM:<ann@client.example>", "RCPT TO:<maya@mx.example.com>", "DATA")
	s.watched()
	s.hears("250 ", "250 ", "354 ")
	return s
}

// TestALineHasAtMost2048Bytes, its CRLF included, and one that never ends is over as
// soon as it is longer.
func TestALineHasAtMost2048Bytes(t *testing.T) {
	line := "NOOP " + strings.Repeat("x", 2048-len("NOOP \r\n"))
	converse(t, mx, &record{}, "S: 220 ", "C: "+line, "S: 250 ")
	converse(t, mx, &record{}, "S: 220 ", "C: "+line+"x", "S: 421 4.5.2 ", "S: END")
	synctest.Test(t, func(t *testing.T) {
		s := talking(t, mx, &record{})
		s.hears("220 ")
		s.says(strings.Repeat("x", 2047))
		s.hears()
		s.goesOn()
		s.says(strings.Repeat("x", 100_000))
		s.hears("421 4.5.2 ")
		_ = s.ended()
	})
}

// TestALineEndsInCRLF: a command that ends in a bare LF is no command, and neither is
// one with a CR in it.
func TestALineEndsInCRLF(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		door := &record{}
		s := talking(t, mx, door)
		s.hears("220 ")
		s.says("EHLO client.example\r\n")
		s.watched()
		s.hears("250-", "250-", "250-", "250-", "250 ")
		s.says("MAIL FROM:<a@b.example>\rRCPT TO:<c@d.example>\r\n")
		s.hears("500 5.5.2 ")
		s.says("MAIL FROM:<a@b.example>\nRCPT TO:<c@d.example>\r\n")
		s.hears("421 4.5.2 ")
		_ = s.ended()
		if len(door.asked) != 1 {
			t.Errorf("the door was asked %q, want nothing behind the greeting", door.asked)
		}
	})
}

// TestTheTwentyFirstUselessCommandEndsTheTalk, whichever they were, and a new start by
// STARTTLS or EHLO gives none back.
func TestTheTwentyFirstUselessCommandEndsTheTalk(t *testing.T) {
	for useless, answer := range map[string]string{
		"NOOP": "250 ", "RSET": "250 ", "VRFY a": "252 ", "HELP": "502 ", "XYZZY": "500 ", "\x01": "500 ", "DATA": "503 ",
		"RCPT TO:<a@b.example>": "503 ", "MAIL FROM:nobody": "501 ", "MAIL FROM:<nobody>": "553 ", "MAIL FROM:<> X=1": "555 ",
		"EHLO": "501 ", "STARTTLS": "502 ",
	} {
		t.Run(useless, func(t *testing.T) {
			script := slices.Concat(after(), slices.Repeat([]string{"C: " + useless, "S: " + answer}, 20))
			converse(t, mx, &record{}, slices.Concat(script, []string{"C: MAIL FROM:<>", "S: 250 "})...)
			converse(t, mx, &record{}, slices.Concat(script, []string{"C: " + useless, "S: 421 4.7.0 ", "S: END"})...)
		})
	}
	hello := []string{"C: HELO client.example", "S: 250 "}
	converse(t, mx, &record{}, slices.Concat([]string{"S: 220 "}, slices.Repeat(hello, 21),
		[]string{"C: HELO client.example", "S: 421 4.7.0 ", "S: END"})...)
}

// TestAHundredRecipients are asked about, taken or not. Each one more hears 452 without
// the door, so that a sender with more brings the rest in another message, and it is
// not cut off for them before there are a thousand.
func TestAHundredRecipients(t *testing.T) {
	rcpt := func(from, to int) (lines []string) {
		for at := from; at <= to; at++ {
			lines = append(lines, "C: RCPT TO:<a"+strconv.Itoa(at)+"@mx.example.com>")
		}
		return lines
	}
	hears := func(answer string, count int) []string { return slices.Repeat([]string{"S: " + answer}, count) }
	for name, others := range map[string]Answer{"taken": taken, "refused": {Code: 550, Enhanced: "5.1.1"}} {
		t.Run(name, func(t *testing.T) {
			door := &record{rcpt: func(to mailtext.Address) Answer {
				if to.Local() == "a1" {
					return taken
				}
				return others
			}}
			script := slices.Concat(after("C: MAIL FROM:<>", "S: 250 "), rcpt(1, 1000),
				hears("250 ", 1), hears(strconv.Itoa(others.Code)+" ", 99), hears("452 4.5.3 ", 900))
			converse(t, mx, door, slices.Concat(script, []string{"C: DATA", "S: 354 ", "C: .", "S: 250 "})...)
			asked := slices.DeleteFunc(door.asked, func(word string) bool { return !strings.HasPrefix(word, "rcpt ") })
			if len(asked) != 100 {
				t.Errorf("the door was asked about %d recipients, want 100", len(asked))
			}
			converse(t, mx, door, slices.Concat(script, rcpt(1001, 1001), []string{"S: 421 4.5.3 ", "S: END"})...)
		})
	}
}

// TestARecipientIsAskedAboutOnce for each message, however often it is named and in whatever
// case, since each question may cost the door several looks into a store. All the same each
// naming is one of the hundred.
func TestARecipientIsAskedAboutOnce(t *testing.T) {
	door := &record{rcpt: func(to mailtext.Address) Answer {
		if to.Local() == "nobody" {
			return Answer{Code: 550, Enhanced: "5.1.1"}
		}
		return taken
	}}
	converse(t, mx, door, after(slices.Concat([]string{"C: MAIL FROM:<>", "S: 250 "},
		slices.Repeat([]string{"C: RCPT TO:<Maya@mx.example.com>", "S: 250 ", "C: RCPT TO:<maya@MX.example.com>", "S: 250 "}, 48),
		slices.Repeat([]string{"C: RCPT TO:<postmaster>", "S: 250 "}, 2),
		slices.Repeat([]string{"C: RCPT TO:<nobody@mx.example.com>", "S: 550 "}, 2),
		[]string{"C: RCPT TO:<maya@mx.example.com>", "S: 452 ", "C: DATA", "S: 354 ", "C: .", "S: 250 "},
		[]string{"C: MAIL FROM:<>", "S: 250 ", "C: RCPT TO:<maya@mx.example.com>", "S: 250 "})...)...)
	want := []string{
		"connect 192.0.2.7", "mail ", "rcpt Maya@mx.example.com", "rcpt ", "rcpt nobody@mx.example.com", "rcpt nobody@mx.example.com",
		"message", "mail ", "rcpt maya@mx.example.com",
	}
	if !slices.Equal(door.asked, want) {
		t.Errorf("the door was asked %q, want %q", door.asked, want)
	}
	if to := door.mails[0].envelope.To; !slices.Equal(to, []mailtext.Address{address(t, "Maya@mx.example.com"), {}}) {
		t.Errorf("the message is for %q, want each recipient once", to)
	}
}

// TestEachMessageHasRecipientsOfItsOwn: a second one begins to count anew, and does not
// write over the list of the first, which the door may still have.
func TestEachMessageHasRecipientsOfItsOwn(t *testing.T) {
	var script []string
	for _, message := range []string{"first", "second"} {
		script = append(script, "C: MAIL FROM:<>", "S: 250 ")
		for at := range 100 {
			script = append(script, "C: RCPT TO:<"+message+strconv.Itoa(at)+"@mx.example.com>", "S: 250 ")
		}
		script = append(script, "C: DATA", "S: 354 ", "C: .", "S: 250 ")
	}
	door := &record{}
	converse(t, mx, door, after(script...)...)
	for at, message := range []string{"first", "second"} {
		to := door.mails[at].envelope.To
		if len(to) != 100 || to[0].Local() != message+"0" || to[99].Local() != message+"99" {
			t.Errorf("the %s message is for %v", message, to)
		}
	}
}

// TestTenMessagesAConnection: the eleventh MAIL ends the talk, whether the ten became
// messages or not.
func TestTenMessagesAConnection(t *testing.T) {
	whole := []string{"C: MAIL FROM:<>", "S: 250 ", "C: RCPT TO:<maya@mx.example.com>", "S: 250 ", "C: DATA", "S: 354 ", "C: .", "S: 250 "}
	door := &record{}
	converse(t, mx, door, after(slices.Concat(slices.Repeat(whole, 10), []string{"C: MAIL FROM:<>", "S: 421 4.7.0 ", "S: END"})...)...)
	if len(door.mails) != 10 {
		t.Errorf("the door has %d messages, want 10", len(door.mails))
	}
	// Postfix asks with RSET whether a connection is still good, and opens a new one where it is
	// not. Where it hears so at MAIL, it puts that message off for five minutes.
	converse(t, mx, &record{}, after(slices.Concat(slices.Repeat(whole, 9), []string{"C: RSET", "S: 250 "}, whole,
		[]string{"C: RSET", "S: 421 4.7.0 ", "S: END"})...)...)
	converse(t, mx, &record{}, after(slices.Concat(slices.Repeat(whole, 9), whole[:4],
		[]string{"C: RSET", "S: 250 ", "C: RSET", "S: 421 4.7.0 ", "S: END"})...)...)
	refused := []string{"C: MAIL FROM:<>", "S: 550 "}
	door = &record{mail: func(Envelope) Answer { return Answer{Code: 550} }}
	converse(t, mx, door, after(slices.Concat(slices.Repeat(refused, 10), []string{"C: MAIL FROM:<>", "S: 421 4.7.0 ", "S: END"})...)...)
}

// TestTheLargestMessage has 26,214,400 bytes, where neither the doubled dots count nor
// the end. One byte more is refused behind its end, and the talk goes on; a message
// that has not ended at twice the size is not waited for.
func TestTheLargestMessage(t *testing.T) {
	line := strings.Repeat("x", 1022) + "\r\n"
	most := strings.Repeat(line, MaxMessage/len(line)-1)
	dots := ".." + line[:1021] + "\r\n" // one byte is taken off
	for name, test := range map[string]struct {
		body, last, answer string
	}{
		"the most":        {most, dots, "250 "},
		"one byte more":   {most, "x" + dots[1:], "552 5.3.4 "},
		"all in one line": {strings.Repeat("x", MaxMessage-2), "\r\n", "250 "},
		"far more":        {most + most, "", "552 5.3.4 "},
		"and an odd byte": {most + "\n", dots, "550 5.6.0 "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				size := 0
				door := &record{message: func(_ context.Context, _ Envelope, message io.Reader) Answer {
					count, err := io.Copy(io.Discard, message)
					size = int(count)
					if err != nil {
						return Answer{}
					}
					return taken
				}}
				s := begun(t, door)
				s.says(test.body)
				s.says(test.last + ".\r\n")
				s.hears(test.answer)
				s.lines("NOOP")
				s.hears("250 ")
				if heard := test.answer == "250 "; heard != (door.unheard == 0) {
					t.Errorf("the door was told %d times that nobody heard it, and the client heard %q", door.unheard, test.answer)
				}
				if size > MaxMessage+1000 {
					t.Errorf("the door was handed %d bytes, want at most the message and a Received line", size)
				}
			})
		})
	}
	t.Run("without an end", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			door := &record{message: func(_ context.Context, _ Envelope, message io.Reader) Answer {
				_, _ = io.Copy(io.Discard, message)
				return Answer{}
			}}
			s := begun(t, door)
			for range 2 {
				s.says(most)
			}
			s.hears()
			s.goesOn()
			s.says(line + line)
			s.hears("552 5.3.4 ")
			if err := s.ended(); !errors.Is(err, errEndless) || door.unheard != 1 {
				t.Errorf("Serve says %v, and the door was told %d times that nobody heard it; want that the message had no end, and once", err, door.unheard)
			}
		})
	})
}

// TestACommandHasFiveMinutes from the wait for it to its last byte, so that one byte a
// second buys nothing.
func TestACommandHasFiveMinutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := talking(t, mx, &record{})
		time.Sleep(5*time.Minute - time.Second)
		s.lines("NOOP")
		for range 299 {
			time.Sleep(time.Second)
			s.says("x")
		}
		s.hears("220 ", "250 ")
		s.goesOn()
		time.Sleep(time.Second)
		s.hears("421 4.4.2 ")
		_ = s.ended()
		if want := 10*time.Minute - time.Second; s.took != want {
			t.Errorf("the talk took %v, want %v: five minutes behind the last command", s.took, want)
		}
	})
}

// TestAMessageKeepsAPace: a wait costs what is left of three minutes, 500 bytes give a
// second back, and more than three minutes are never held.
func TestAMessageKeepsAPace(t *testing.T) {
	line := strings.Repeat("x", 498) + "\r\n"
	for name, test := range map[string]struct {
		pause time.Duration // before each piece
		times int
		piece string
		took  time.Duration // zero where the talk goes on
	}{
		"nothing at all":     {0, 0, "", 3 * time.Minute},
		"one byte a second":  {time.Second, 180, "x", 3*time.Minute + 180*2*time.Millisecond},
		"499 bytes a second": {time.Second, 20 * 60, line[1:], 0},
		"500 bytes a second": {time.Second, 20 * 60, line, 0},
		// 0.18 seconds are lost with each, and the last wait gets the 0.9 that are left.
		"410 bytes a second":              {time.Second, 20 * 60, line[90:], 995900 * time.Millisecond},
		"a megabyte, and then nothing":    {0, 1, strings.Repeat(line, 2000), 3 * time.Minute},
		"a line behind two and a half":    {150 * time.Second, 1, line, 150*time.Second + 31*time.Second},
		"much between any two long waits": {170 * time.Second, 6, strings.Repeat(line, 180), 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				door := &record{}
				s := begun(t, door)
				start := time.Now()
				for range test.times {
					time.Sleep(test.pause)
					s.says(test.piece)
				}
				if test.took == 0 {
					s.lines("", ".")
					s.hears("250 ")
					return
				}
				time.Sleep(4 * time.Minute)
				s.hears("421 4.4.2 ")
				_ = s.ended()
				if took := s.over.Sub(start); took != test.took {
					t.Errorf("the message took %v, want %v", took, test.took)
				}
				if door.mails[0].err == nil || door.unheard != 1 {
					t.Errorf("the door has %v, and was told %d times that nobody heard it; want an error, and once", door.mails[0].err, door.unheard)
				}
			})
		})
	}
}

// TestASlowDoorCostsTheClientNothing: the three minutes are for what the client takes. A door
// that takes fourteen for a message all of which has come has no client that is too slow.
func TestASlowDoorCostsTheClientNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		door := &record{message: func(_ context.Context, _ Envelope, message io.Reader) Answer {
			for piece := make([]byte, 2048); ; time.Sleep(2 * time.Minute) {
				if _, err := message.Read(piece); errors.Is(err, io.EOF) {
					return taken
				} else if err != nil {
					t.Errorf("the door reads the message: %v", err)
					return Answer{}
				}
			}
		}}
		s := begun(t, door)
		s.lines(strings.Repeat("x", 5*2048), ".")
		time.Sleep(15 * time.Minute)
		s.hears("250 ")
	})
}

// TestATalkHasThirtyMinutes, however busy it is.
func TestATalkHasThirtyMinutes(t *testing.T) {
	line := strings.Repeat("x", 998) + "\r\n"
	t.Run("between two commands", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := talking(t, mx, &record{})
			for range 7 {
				time.Sleep(4 * time.Minute)
				s.lines("NOOP")
			}
			s.hears("220 ", "250 ", "250 ", "250 ", "250 ", "250 ", "250 ", "250 ")
			time.Sleep(2 * time.Minute)
			s.hears("421 4.4.2 This connection is too old")
			if err := s.ended(); err == nil || s.took != 30*time.Minute {
				t.Errorf("the talk took %v and ended with %v, want 30 minutes and an error", s.took, err)
			}
		})
	})
	t.Run("in a message", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := begun(t, &record{})
			for range 30*60 + 1 {
				s.says(line)
				time.Sleep(time.Second)
			}
			s.hears("421 4.4.2 This connection is too old")
			if _ = s.ended(); s.took != 30*time.Minute {
				t.Errorf("the talk took %v, want 30 minutes", s.took)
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
			time.Sleep(30 * time.Minute)
			s.hears("451 4.3.0 ", "421 4.4.2 ")
			_ = s.ended()
			if door.unheard != 0 {
				t.Error("the door is told that nobody heard the 451, which was heard")
			}
		})
	})
}

// TestAClientThatNeverReads holds a talk for as long as one answer may wait, and a server
// that stops for a moment only.
func TestAClientThatNeverReads(t *testing.T) {
	for name, test := range map[string]struct{ stop, want time.Duration }{
		"for one answer":      {time.Hour, 5 * time.Minute},
		"and the server ends": {time.Minute, time.Minute + 2*time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client, conn := net.Pipe()
				ctx, stop := context.WithTimeout(t.Context(), test.stop)
				defer stop()
				start := time.Now()
				go func() { _, _ = client.Write([]byte("EHLO client.example\r\n")) }()
				if err := mx.Serve(ctx, conn, here, &record{}); !errors.Is(err, errGone) {
					t.Errorf("Serve says %v, want that the client is as good as gone", err)
				}
				if took := time.Since(start); took != test.want {
					t.Errorf("the talk took %v, want %v", took, test.want)
				}
				_ = client.Close()
			})
		})
	}
}
