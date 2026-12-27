package smtptalk

import (
	"bytes"
	"context"
	"io"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
)

// ofTheServer is any line of the server's.
var ofTheServer = regexp.MustCompile(`^[2-5][0-9][0-9][ -][ -~]*$`)

// manners are what a client waits for.
type manners uint8

const (
	forAnswers  manners = iota // the greeting too
	forGreeting                // and for nothing else
	forNothing
)

// lastWord is a line behind which a client waits for its answer.
var lastWord = regexp.MustCompile(`(?i)^(EHLO|HELO|STARTTLS|DATA)\b`)

// holdsUp serves what a client sent, to its end, and holds the talk to what is true of
// every one: THE DOOR HAS NO WHOLE MESSAGE THAT DID NOT END IN CRLF.CRLF, the client has
// no yes to another one, every line it hears is one it can read, and the door is told of
// each answer that did not arrive. A client that waits for no answer brings no message, and
// one that does not even wait for the greeting has no question asked.
func holdsUp(t *testing.T, sent []byte, piece int, waits manners) {
	t.Helper()
	if len(sent) > 8<<10 {
		return // the second opinion is a slow one
	}
	const yesToIt = "250 2.6.0 This one is taken"
	door, whole := &record{}, 0
	door.message = func(_ context.Context, envelope Envelope, message io.Reader) Answer {
		if door.read(envelope, message) != taken {
			return Answer{}
		}
		whole++
		return Answer{Code: 250, Enhanced: "2.6.0", Text: "This one is taken"}
	}
	var said string
	synctest.Test(t, func(t *testing.T) {
		s := connected(t, mx, door)
		if waits != forNothing {
			s.watched()
		}
		for line := range bytes.SplitAfterSeq(sent, []byte("\n")) {
			for part := range slices.Chunk(line, piece) {
				s.says(string(part))
			}
			if waits == forAnswers && lastWord.Match(line) {
				s.watched()
			}
		}
		s.watched() // it hears all that there is before it leaves
		_ = s.conn.Close()
		_ = s.ended()
		said = s.heard.String()
	})

	if waits != forAnswers && len(door.mails) > 0 || waits == forNothing && len(sent) > 0 && len(door.asked) > 1 {
		t.Fatalf("the door has %+v and was asked %q for a client that did not wait", door.mails, door.asked)
	}
	for _, mail := range door.mails {
		if mail.err != nil {
			continue
		}
		if _, message := received(t, mail.text); !wasSent(sent, message) {
			t.Fatalf("the door has the whole message %q, which was never sent with its end", message)
		}
	}
	heard, isLine := strings.CutSuffix(said, "\r\n")
	if !isLine {
		t.Fatalf("the client hears %q, which ends in no line end", heard)
	}
	answered := 0
	for line := range strings.SplitSeq(heard, "\r\n") {
		if !ofTheServer.MatchString(line) || len(line) > 510 {
			t.Fatalf("the client hears %q, which is no answer", line)
		}
		if line == yesToIt {
			answered++
		}
	}
	if answered+door.unheard != len(door.mails) || answered > whole {
		t.Fatalf("the door had %d messages, %d of them whole; the client has %d yes, and the door was told %d times that nobody heard it",
			len(door.mails), whole, answered, door.unheard)
	}
}

// wasSent reports whether a message stands somewhere behind a line end with nothing wrong
// in it and an end of its own, by the second opinion.
func wasSent(sent []byte, message string) bool {
	for at := range sent {
		if bytes.HasPrefix(sent[at:], []byte("\r\n")) {
			if text, broken, ended := whole(sent[at+2:]); ended && !broken && string(text) == message {
				return true
			}
		}
	}
	return false
}

// FuzzServe has a client that sends anything.
func FuzzServe(f *testing.F) {
	const before = "EHLO a.example\r\nMAIL FROM:<a@b.example>\r\nRCPT TO:<c@d.example>\r\nDATA\r\n"
	for _, waits := range []manners{forAnswers, forGreeting, forNothing} {
		f.Add([]byte(before+"Subject: x\r\n\r\n..\r\n.\r\nQUIT\r\n"), uint8(255), uint8(waits))
		f.Add([]byte(before+".\r\n"+before[len("EHLO a.example\r\n"):]+"half"), uint8(1), uint8(waits))
	}
	for _, sequence := range smuggled {
		f.Add([]byte(before+"a"+sequence+"MAIL FROM:<>\r\n.\r\nMAIL FROM:<>\r\n"), uint8(7), uint8(forAnswers))
	}
	f.Add([]byte("\r\n\n\r\x00\xff"), uint8(0), uint8(forAnswers))
	f.Add([]byte(""), uint8(0), uint8(forNothing))
	f.Fuzz(func(t *testing.T, sent []byte, piece, waits uint8) { holdsUp(t, sent, int(piece)+1, manners(waits%3)) })
}

// commands are lines a client may well say, and texts that may follow DATA.
var commands = []string{
	"EHLO a.example\r\n", "HELO a.example\r\n", "MAIL FROM:<a@b.example>\r\n", "MAIL FROM:<>\r\n",
	"MAIL FROM:<a@b.example> SIZE=100 BODY=8BITMIME\r\n", "MAIL FROM:<a@b.example> SIZE=99999999\r\n", "MAIL FROM:<a>\r\n",
	"RCPT TO:<c@d.example>\r\n", "RCPT TO:<postmaster>\r\n", "RCPT TO:<>\r\n", "DATA\r\n", "DATA\r\n", "RSET\r\n",
	"NOOP\r\n", "QUIT\r\n", "VRFY a\r\n", "STARTTLS\r\n", "BDAT 3 LAST\r\nabc", "EHLO a.example\n",
	"Subject: x\r\n\r\n", "a line\r\n", "..\r\n", ".a\r\n", ".\r\n", ".\r\n", ".\r\n", ".", "\r", "\n", "\x00", "\xe4",
	"\r\n.\n", "\n.\r\n", "\r.\r\n", "\r\n.\r", ".\r\r\n",
}

// FuzzCommands has a client that knows the words, in any order.
func FuzzCommands(f *testing.F) {
	f.Add([]byte{0, 2, 7, 10, 19, 20, 23, 14}, uint8(255), uint8(forAnswers))
	f.Add([]byte{0, 2, 7, 10, 19, 20, 23, 14}, uint8(255), uint8(forGreeting))
	f.Add([]byte{0, 3, 8, 10, 20, 32, 23, 3, 7, 10, 23, 14}, uint8(255), uint8(forAnswers))
	f.Add([]byte{0, 3, 7, 10, 31, 3, 23, 1, 4, 7, 9, 11, 21, 22, 24, 13}, uint8(2), uint8(forAnswers))
	f.Fuzz(func(t *testing.T, program []byte, piece, waits uint8) {
		var sent []byte
		for _, word := range program {
			sent = append(sent, commands[int(word)%len(commands)]...)
		}
		holdsUp(t, sent, int(piece)+1, manners(waits%3))
	})
}
