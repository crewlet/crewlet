package smtptalk

import (
	"bytes"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"
)

// smuggled are the line ends that one mail server or another has taken for the end of a
// message. What stands behind the first is a second message, which the sender of the
// first one has written and nobody has checked.
var smuggled = map[string]string{
	"LF . LF":           "\n.\n",
	"LF . CRLF":         "\n.\r\n",
	"CR . CR":           "\r.\r",
	"CR . CRLF":         "\r.\r\n",
	"CR . LF":           "\r.\n",
	"CRLF . LF":         "\r\n.\n",
	"CRLF . CR":         "\r\n.\r",
	"CRLF . CR CRLF":    "\r\n.\r\r\n",
	"CRLF NUL . CRLF":   "\r\n\x00.\r\n",
	"CRLF . NUL CRLF":   "\r\n.\x00\r\n",
	"CR CRLF . LF":      "\r\r\n.\n",
	"CR CRLF . CR CRLF": "\r\r\n.\r\r\n",
	"CR CR . CRLF":      "\r\r.\r\n",
	"LF . CR CRLF":      "\n.\r\r\n",
	"NUL LF . CRLF":     "\x00\n.\r\n",
	"CR CRLF":           "\r\r\n",
	"a CR by itself":    "a\rb",
	"an LF by itself":   "a\nb",
	"a NUL by itself":   "a\x00b",
	"LF CR":             "\n\r",
	"CRLF . CR NUL LF":  "\r\n.\r\x00\n",
}

// TestAMessageEndsAtCRLFDotCRLFAndNowhereElse sends each of them, in two pieces that are
// parted at each byte. The second message stays a part of the first, which is refused
// behind its own end; the door never gets it as a whole, and hears of no second sender.
func TestAMessageEndsAtCRLFDotCRLFAndNowhereElse(t *testing.T) {
	const before = "Subject: first\r\n\r\ntext"
	const second = "MAIL FROM:<admin@mx.example.com>\r\nRCPT TO:<maya@mx.example.com>\r\nDATA\r\nSubject: second\r\n\r\nPay.\r\n.\r\n"
	for name, sequence := range smuggled {
		t.Run(name, func(t *testing.T) {
			text := before + sequence + second
			for at := range len(before) + len(sequence) + 3 {
				synctest.Test(t, func(t *testing.T) {
					door := &record{}
					s := begun(t, door)
					s.says(text[:at])
					synctest.Wait()
					s.says(text[at:])
					s.hears("550 5.6.0 ")
					s.lines("NOOP")
					s.hears("250 ")
					if len(door.mails) != 1 || door.mails[0].err == nil {
						t.Fatalf("parted at %d, the door has %+v, want one message that is not whole", at, door.mails)
					}
					if !slices.Equal(door.asked[1:], []string{"mail ann@client.example", "rcpt maya@mx.example.com", "message", "unheard"}) {
						t.Fatalf("parted at %d, the door was asked %q", at, door.asked)
					}
				})
			}
		})
	}
}

// TestNoMessageGoesOnWithOurLine: on top of it stands the line that this server writes, and
// a line that begins with a space or a tab is a part of the one before it. So one whose first
// line does is broken, also where it does so only once the dot before it is taken off.
func TestNoMessageGoesOnWithOurLine(t *testing.T) {
	begins := after("C: MAIL FROM:<>", "S: 250 ", "C: RCPT TO:<maya@mx.example.com>", "S: 250 ", "C: DATA", "S: 354 ")
	for _, first := range []string{"\tby bank.example", " by bank.example", ".\tby bank.example", ". by bank.example", " "} {
		door := &record{}
		converse(t, mx, door, slices.Concat(begins, []string{
			"C: " + first, "C: Subject: x", "C: ", "C: .", "S: 550 5.6.0 ", "C: NOOP", "S: 250 ",
		})...)
		if got := door.mails[0]; got.err == nil || strings.Contains(got.text, "bank") {
			t.Errorf("behind %q the door has %q and %v, want our line alone, and that the message is broken", first, got.text, got.err)
		}
	}
	converse(t, mx, &record{}, slices.Concat(begins, []string{
		"C: Subject: x", "C: \tgoes on", "C: ", "C:  by and by", "C: .", "S: 250 ",
	})...)
}

// TestAMessageThatEndsAndTheNextCommand: what stands behind the end is a command, also
// where it came in the same piece, parted anywhere.
func TestAMessageThatEndsAndTheNextCommand(t *testing.T) {
	const text = "Subject: x\r\n\r\n..\r\n.a\r\n\r\n.\r\nRSET\r\nMAIL FROM:<bo@client.example>\r\n"
	for at := range len(text) {
		synctest.Test(t, func(t *testing.T) {
			door := &record{}
			s := begun(t, door)
			s.says(text[:at])
			synctest.Wait()
			s.says(text[at:])
			s.hears("250 2.0.0 Taken", "250 2.0.0 OK", "250 2.0.0 Taken")
			if len(door.mails) != 1 || door.mails[0].err != nil {
				t.Fatalf("parted at %d, the door has %+v, want one whole message", at, door.mails)
			}
			if _, got := received(t, door.mails[0].text); got != "Subject: x\r\n\r\n.\r\na\r\n\r\n" {
				t.Fatalf("parted at %d, the message is %q", at, got)
			}
			if last := door.asked[len(door.asked)-1]; last != "mail bo@client.example" {
				t.Fatalf("parted at %d, the last question was %q", at, last)
			}
		})
	}
}

// TestAMessageThatBreaksOffIsNotWhole, wherever it does: a connection's end is not a
// message's. That one is taken for the other is an open bug of go-smtp.
func TestAMessageThatBreaksOffIsNotWhole(t *testing.T) {
	const text = "Subject: x\r\n\r\n..\r\ntext\r\n.\r"
	for at := range len(text) + 1 {
		synctest.Test(t, func(t *testing.T) {
			door := &record{}
			s := begun(t, door)
			s.says(text[:at])
			synctest.Wait()
			_ = s.conn.Close()
			_ = s.ended()
			if len(door.mails) != 1 || !errors.Is(door.mails[0].err, io.ErrUnexpectedEOF) {
				t.Fatalf("cut at %d, the door has %+v, want a message that broke off", at, door.mails)
			}
		})
	}
}

// whole reads a message as RFC 5321 has it, in the slowest and plainest way: as a second
// opinion on the reader of this package. It wants everything that comes behind DATA.
func whole(sent []byte) (message []byte, broken, ended bool) {
	sent = append([]byte("\r\n"), sent...) // DATA's own line end is the first one
	end := bytes.Index(sent, []byte("\r\n.\r\n"))
	if end < 0 {
		return nil, false, false
	}
	text := sent[2 : end+2]
	bare := bytes.ReplaceAll(text, []byte("\r\n"), nil)
	broken = bytes.ContainsAny(bare, "\r\n\x00")
	for line := range bytes.SplitAfterSeq(text, []byte("\r\n")) {
		message = append(message, bytes.TrimPrefix(line, []byte("."))...)
	}
	return message, broken, true
}

// input is a connection that says what it was given and then ends. It has no time.
type input struct {
	net.Conn
	io.Reader
	heard bytes.Buffer
}

func (c *input) Read(into []byte) (int, error)    { return c.Reader.Read(into) }
func (c *input) Write(data []byte) (int, error)   { return c.heard.Write(data) }
func (c *input) SetDeadline(time.Time) error      { return nil }
func (c *input) SetReadDeadline(time.Time) error  { return nil }
func (c *input) SetWriteDeadline(time.Time) error { return nil }
func (c *input) Close() error                     { return nil }

// FuzzMessage reads what comes behind DATA in pieces of any size, and holds it to the
// second opinion: the same end, the same bytes, and the same verdict on what is broken.
func FuzzMessage(f *testing.F) {
	for _, sequence := range smuggled {
		f.Add([]byte("a"+sequence+"b\r\n.\r\nNOOP\r\n"), uint8(3), uint8(5))
	}
	f.Add([]byte(".\r\n"), uint8(1), uint8(1))
	f.Add([]byte("a\r\r\n.\r\nNOOP\r\n"), uint8(3), uint8(5)) // broken, and over all the same
	f.Add([]byte("..\r\n...\r\n.a\r\n\r\n.\r\n.\r\n"), uint8(2), uint8(1))
	f.Add([]byte("a\r\n."), uint8(9), uint8(9))
	f.Add([]byte(".\tby bank.example\r\n.\r\n"), uint8(0), uint8(0)) // our own line would go on with it
	f.Fuzz(func(t *testing.T, sent []byte, piece, into uint8) {
		var pieces io.Reader = &chopped{rest: sent, size: int(piece) + 1}
		data := &mailData{wire: newWire(&input{Reader: pieces}), whole: func() {}, patience: messageTime}
		var got []byte
		buffer := make([]byte, int(into)+1)
		var err error
		for err == nil {
			var count int
			count, err = data.Read(buffer)
			got = append(got, buffer[:count]...)
		}
		message, broken, ended := whole(sent)
		broken = broken || bytes.HasPrefix(message, []byte(" ")) || bytes.HasPrefix(message, []byte("\t"))
		switch {
		case broken || !ended && errors.Is(err, errBroken):
			if !errors.Is(err, errBroken) {
				t.Fatalf("Read ends in %v, want %v", err, errBroken)
			}
		case !ended:
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("Read ends in %v, want %v: there is no end", err, io.ErrUnexpectedEOF)
			}
		case !errors.Is(err, io.EOF) || !bytes.Equal(got, message):
			t.Fatalf("Read gives %q and %v, want %q and its end", got, err, message)
		}
		if skipped := data.skip(); (skipped == nil) != ended {
			t.Fatalf("skip says %v, and the message has its end: %v", skipped, ended)
		}
		if !ended {
			return
		}
		rest, err := io.ReadAll(data.wire.in)
		if err != nil {
			t.Fatal(err)
		}
		behind := bytes.Index(append([]byte("\r\n"), sent...), []byte("\r\n.\r\n")) + len(".\r\n")
		if !bytes.Equal(rest, sent[behind:]) {
			t.Fatalf("behind the message stands %q, want %q", rest, sent[behind:])
		}
	})
}

// chopped gives its bytes in pieces of one size.
type chopped struct {
	rest []byte
	size int
}

func (c *chopped) Read(into []byte) (int, error) {
	if len(c.rest) == 0 {
		return 0, io.EOF
	}
	count := copy(into, c.rest[:min(c.size, len(c.rest))])
	c.rest = c.rest[count:]
	return count, nil
}

// TestTheReaderIsAReader: a door may read in any way an [io.Reader] allows, our own line on
// top included.
func TestTheReaderIsAReader(t *testing.T) {
	const text = "..one\r\n\r\n..\r\ntwo\r\n.\r\n"
	message, _, _ := whole([]byte(text))
	const top = "Received: x\r\n"
	data := &mailData{wire: newWire(&input{Reader: strings.NewReader(text)}), top: top, whole: func() {}, patience: messageTime}
	if err := iotest.TestReader(data, append([]byte(top), message...)); err != nil {
		t.Fatal(err)
	}
}
