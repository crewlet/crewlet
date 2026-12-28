package smtptalk

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

func address(t testing.TB, text string) mailtext.Address {
	t.Helper()
	a, err := mailtext.ParseAddress(text)
	if err != nil {
		t.Fatalf("ParseAddress(%q): %v", text, err)
	}
	return a
}

// TestATalkFromGreetingToQuit has one message go all the way, and holds what the door
// is asked, what it is handed and what the client hears.
func TestATalkFromGreetingToQuit(t *testing.T) {
	door := &record{}
	converse(t, mx, door, after(
		"C: MAIL FROM:<ann@client.example> SIZE=100 BODY=8BITMIME",
		"S: 250 2.0.0 Taken",
		"C: RCPT TO:<maya@mx.example.com>",
		"S: 250 2.0.0 Taken",
		"C: RCPT TO:<bo@mx.example.com>",
		"S: 250 2.0.0 Taken",
		"C: DATA",
		"S: 354 ",
		"C: Subject: hello", "C: ", "C: ..dots", "C: ...", "C: end", "C: .",
		"S: 250 2.0.0 Taken",
		"C: QUIT",
		"S: 221 2.0.0 ", "S: END",
	)...)

	want := []string{
		"connect 192.0.2.7", "mail ann@client.example", "rcpt maya@mx.example.com", "rcpt bo@mx.example.com", "message",
	}
	if !slices.Equal(door.asked, want) {
		t.Errorf("the door was asked %q, want %q", door.asked, want)
	}
	if len(door.mails) != 1 || door.mails[0].err != nil {
		t.Fatalf("the door has %+v, want one whole message", door.mails)
	}
	envelope := Envelope{
		Client: here, Helo: "client.example", From: address(t, "ann@client.example"),
		To: []mailtext.Address{address(t, "maya@mx.example.com"), address(t, "bo@mx.example.com")},
	}
	if got := door.mails[0].envelope; !reflect.DeepEqual(got, envelope) {
		t.Errorf("the envelope is %+v, want %+v", got, envelope)
	}
	if _, text := received(t, door.mails[0].text); text != "Subject: hello\r\n\r\n.dots\r\n..\r\nend\r\n" {
		t.Errorf("the message is %q, want the lines sent with one dot less where they begin with one", text)
	}
}

// TestWhatIsSaidIsTheDoorsAnswer: a code, an enhanced code and a text, held to one line
// a client can read; and NO ANSWER IS A YES BUT 250.
func TestWhatIsSaidIsTheDoorsAnswer(t *testing.T) {
	const none = "451 4.3.0 No answer just now, try again later"
	for name, test := range map[string]struct {
		answer Answer
		line   string
	}{
		"yes":                              {Answer{Code: 250, Enhanced: "2.1.0", Text: "Fine"}, "250 2.1.0 Fine"},
		"a no for now":                     {Answer{Code: 451, Enhanced: "4.7.0", Text: "Later"}, "451 4.7.0 Later"},
		"a no for good":                    {Answer{Code: 550, Enhanced: "5.1.1", Text: "Nobody here"}, "550 5.1.1 Nobody here"},
		"three digits":                     {Answer{Code: 550, Enhanced: "5.1.10", Text: "No mail"}, "550 5.1.10 No mail"},
		"nothing":                          {Answer{}, none},
		"another yes":                      {Answer{Code: 251, Enhanced: "2.1.0", Text: "Forwarded"}, none},
		"a yes of another question":        {Answer{Code: 354, Text: "Go on"}, none},
		"a number too high":                {Answer{Code: 600, Enhanced: "6.0.0"}, none},
		"a negative number":                {Answer{Code: -250}, none},
		"no enhanced code":                 {Answer{Code: 550, Text: "No"}, "550 5.0.0 No"},
		"one of another class":             {Answer{Code: 550, Enhanced: "2.0.0", Text: "No"}, "550 5.0.0 No"},
		"one with something behind it":     {Answer{Code: 550, Enhanced: "5.1.1 x", Text: "No"}, "550 5.0.0 No"},
		"one that is none":                 {Answer{Code: 550, Enhanced: "5.1.1234", Text: "No"}, "550 5.0.0 No"},
		"no text":                          {Answer{Code: 250, Enhanced: "2.0.0"}, "250 2.0.0"},
		"a text of two lines":              {Answer{Code: 550, Enhanced: "5.0.0", Text: "No\r\n250 Yes"}, "550 5.0.0 No  250 Yes"},
		"a text with other letters":        {Answer{Code: 550, Enhanced: "5.0.0", Text: "Größe\x00\x7f\xff"}, "550 5.0.0 Gr??e  ?"},
		"a text longer than a line can be": {Answer{Code: 550, Enhanced: "5.0.0", Text: strings.Repeat("x", 600)}, "550 5.0.0 " + strings.Repeat("x", 500)},
	} {
		t.Run(name, func(t *testing.T) {
			got := string(replyLine(test.answer.fair().Code, test.answer.fair().Enhanced, test.answer.fair().Text))
			if got != test.line+"\r\n" {
				t.Errorf("the client hears %q, want %q", got, test.line+"\r\n")
			}
			if len(got) > 512 {
				t.Errorf("the line has %d bytes, and RFC 5321 allows 512", len(got))
			}
		})
	}
}

// TestTheDoorSaysNoAtEachQuestion, and nothing that hangs on the question goes on.
func TestTheDoorSaysNoAtEachQuestion(t *testing.T) {
	no := Answer{Code: 550, Enhanced: "5.7.1", Text: "No"}
	t.Run("connect", func(t *testing.T) {
		converse(t, mx, &record{connect: func(netip.Addr) Answer { return no }}, "S: 550 5.7.1 No", "S: END")
	})
	t.Run("mail", func(t *testing.T) {
		door := &record{mail: func(Envelope) Answer { return no }}
		converse(t, mx, door, after(
			"C: MAIL FROM:<ann@client.example>", "S: 550 5.7.1 No",
			"C: RCPT TO:<maya@mx.example.com>", "S: 503 5.5.1 ",
			"C: DATA", "S: 503 5.5.1 ",
		)...)
		if slices.Contains(door.asked, "rcpt maya@mx.example.com") {
			t.Error("the door was asked about a recipient behind its no to the sender")
		}
	})
	t.Run("rcpt", func(t *testing.T) {
		door := &record{rcpt: func(to mailtext.Address) Answer {
			if to.Local() == "maya" {
				return taken
			}
			return no
		}}
		converse(t, mx, door, after(
			"C: MAIL FROM:<ann@client.example>", "S: 250 ",
			"C: RCPT TO:<nobody@mx.example.com>", "S: 550 5.7.1 No",
			"C: DATA", "S: 503 5.5.1 ",
			"C: RCPT TO:<maya@mx.example.com>", "S: 250 ",
			"C: RCPT TO:<none@mx.example.com>", "S: 550 5.7.1 No",
			"C: DATA", "S: 354 ", "C: .", "S: 250 ",
		)...)
		if to := door.mails[0].envelope.To; len(to) != 1 || to[0] != address(t, "maya@mx.example.com") {
			t.Errorf("the message is for %v, want only the recipient the door took", to)
		}
	})
	t.Run("message", func(t *testing.T) {
		door := &record{message: func(_ context.Context, _ Envelope, message io.Reader) Answer {
			_, _ = io.Copy(io.Discard, message)
			return no
		}}
		converse(t, mx, door, after(
			"C: MAIL FROM:<>", "S: 250 ", "C: RCPT TO:<maya@mx.example.com>", "S: 250 ", "C: DATA", "S: 354 ",
			"C: .", "S: 550 5.7.1 No",
			"C: MAIL FROM:<>", "S: 250 ",
		)...)
		if door.unheard != 0 {
			t.Error("the door is told that nobody heard an answer that was heard")
		}
	})
}

// mute is a connection that nobody may read from.
type mute struct {
	net.Conn
	t *testing.T
}

func (m mute) Read([]byte) (int, error) {
	m.t.Error("something is read")
	return 0, io.EOF
}

// TestARefusalWithoutATalk says what a server says whose door has that answer to the
// connection, and does not listen.
func TestARefusalWithoutATalk(t *testing.T) {
	const later = "451 4.3.0 No answer just now, try again later"
	for name, c := range map[string]struct {
		no   Answer
		want string
	}{
		"for good":           {Answer{Code: 554, Enhanced: "5.7.1", Text: "Not from there"}, "554 5.7.1 Not from there"},
		"for now":            {Answer{Code: 421, Text: "Too many"}, "421 4.0.0 Too many"},
		"with a line in it":  {Answer{Code: 450, Enhanced: "4.7.0", Text: "Later\r\n250 OK"}, "450 4.7.0 Later  250 OK"},
		"none":               {Answer{}, later},
		"a yes":              {taken, later},
		"a yes, and the end": {Answer{Code: 250, End: true}, later},
	} {
		t.Run(name, func(t *testing.T) {
			client, conn := loopback(t)
			Refuse(mute{conn, t}, c.no)
			if heard, err := io.ReadAll(client); err != nil || string(heard) != c.want+"\r\n" {
				t.Errorf("the client hears %q (%v), want %q and the end", heard, err, c.want)
			}
			if c.no.Code == yes {
				return
			}
			door := &record{connect: func(netip.Addr) Answer { return c.no }}
			converse(t, mx, door, "S: "+c.want, "S: END")
		})
	}
}

// TestTheDoorEndsTheTalk with any of its answers, and a 421 does by itself.
func TestTheDoorEndsTheTalk(t *testing.T) {
	last := Answer{Code: 550, Enhanced: "5.1.1", Text: "One too many", End: true}
	converse(t, mx, &record{rcpt: func(mailtext.Address) Answer { return last }}, after(
		"C: MAIL FROM:<>", "S: 250 ",
		"C: RCPT TO:<a@mx.example.com>", "C: RCPT TO:<b@mx.example.com>", "S: 550 5.1.1 One too many", "S: END",
	)...)
	yesAndEnd := Answer{Code: 250, End: true}
	converse(t, mx, &record{connect: func(netip.Addr) Answer { return yesAndEnd }}, "S: 220 mx.example.com ESMTP", "S: END")
	converse(t, mx, &record{mail: func(Envelope) Answer { return yesAndEnd }}, after("C: MAIL FROM:<>", "S: 250 2.0.0", "S: END")...)
	none := Answer{End: true}
	converse(t, mx, &record{mail: func(Envelope) Answer { return none }}, after("C: MAIL FROM:<>", "S: 451 4.3.0 ", "S: END")...)
	closing := Answer{Code: 421, Enhanced: "4.7.0", Text: "Later"}
	converse(t, mx, &record{mail: func(Envelope) Answer { return closing }}, after(
		"C: MAIL FROM:<>", "S: 421 4.7.0 Later", "S: END",
	)...)
	// An end is one too where the client hears the server's own word about the message.
	begins := after("C: MAIL FROM:<>", "S: 250 ", "C: RCPT TO:<maya@mx.example.com>", "S: 250 ", "C: DATA", "S: 354 ")
	converse(t, mx, &record{message: func(_ context.Context, _ Envelope, message io.Reader) Answer {
		_, _ = io.Copy(io.Discard, message)
		return closing
	}}, slices.Concat(begins, []string{"C: a NUL \x00", "C: .", "S: 550 5.6.0 ", "S: END"})...)
	converse(t, mx, &record{message: func(context.Context, Envelope, io.Reader) Answer { return yesAndEnd }},
		slices.Concat(begins, []string{"C: unread", "C: .", "S: 451 4.3.0 ", "S: END"})...)
}

// TestNothingIsAYesBeforeTheDoorSaidSo: the client hears nothing while the door has the
// whole message and thinks.
func TestNothingIsAYesBeforeTheDoorSaidSo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		thinks := make(chan struct{})
		door := &record{}
		door.message = func(_ context.Context, envelope Envelope, message io.Reader) Answer {
			answer := door.read(envelope, message)
			<-thinks
			return answer
		}
		s := begun(t, door)
		s.lines("Subject: x", "", ".")
		s.hears()
		if len(door.mails) != 1 || door.mails[0].err != nil {
			t.Fatalf("the door has %+v, want the whole message", door.mails)
		}
		close(thinks)
		s.hears("250 2.0.0 Taken")
	})
}

// TestAYesToAMessageThatWasNotReadIsNone: a door that says yes without having come to
// the end of the message cannot know what it said yes to.
func TestAYesToAMessageThatWasNotReadIsNone(t *testing.T) {
	for name, message := range map[string]func(message io.Reader){
		"nothing read": func(io.Reader) {},
		"one byte read": func(message io.Reader) {
			_, _ = message.Read(make([]byte, 1))
		},
		"all but the end read": func(message io.Reader) {
			text := make([]byte, 0, 1024)
			for !strings.HasSuffix(string(text), "last\r") {
				one := make([]byte, 1)
				_, _ = message.Read(one)
				text = append(text, one...)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			door := &record{message: func(_ context.Context, _ Envelope, m io.Reader) Answer {
				message(m)
				return taken
			}}
			converse(t, mx, door, after(
				"C: MAIL FROM:<>", "S: 250 ", "C: RCPT TO:<maya@mx.example.com>", "S: 250 ", "C: DATA", "S: 354 ",
				"C: QUIT", "C: RSET", "C: last", "C: .", "S: 451 4.3.0 ",
				"C: NOOP", "S: 250 ",
			)...)
			if door.unheard != 1 {
				t.Errorf("the door was told %d times that its yes was not heard, want once", door.unheard)
			}
		})
	}
	// Its no needs no whole message, and is given behind the end of it.
	no := Answer{Code: 554, Enhanced: "5.7.1", Text: "Not this one"}
	door := &record{message: func(context.Context, Envelope, io.Reader) Answer { return no }}
	converse(t, mx, door, after(
		"C: MAIL FROM:<>", "S: 250 ", "C: RCPT TO:<maya@mx.example.com>", "S: 250 ", "C: DATA", "S: 354 ",
		"C: QUIT", "C: .", "S: 554 5.7.1 Not this one",
		"C: NOOP", "S: 250 ",
	)...)
	if door.unheard != 0 {
		t.Error("the door is told that nobody heard a no that was heard")
	}
}

// TestTheOrderOfCommands is RFC 5321 section 4.1.4: what comes too early is 503, and
// EHLO, HELO and RSET forget the message under way.
func TestTheOrderOfCommands(t *testing.T) {
	for name, script := range map[string][]string{
		"nothing before hello": {
			"S: 220 ", "C: MAIL FROM:<>", "S: 503 5.5.1 ", "C: RCPT TO:<a@b.example>", "S: 503 5.5.1 ",
			"C: DATA", "S: 503 5.5.1 ", "C: RSET", "S: 250 ", "C: NOOP", "S: 250 ", "C: VRFY a", "S: 252 ",
			"C: QUIT", "S: 221 ", "S: END",
		},
		"HELO is enough": {
			"S: 220 ", "C: HELO client.example", "S: 250 mx.example.com", "C: MAIL FROM:<>", "S: 250 ",
		},
		"any case": {
			"S: 220 ", "C: helo client.example", "S: 250 ", "C: mail from:<>", "S: 250 ",
			"C: Rcpt To:<maya@mx.example.com>", "S: 250 ", "C: data", "S: 354 ", "C: .", "S: 250 ", "C: quit", "S: 221 ", "S: END",
		},
		"no recipient before a sender": after("C: RCPT TO:<a@b.example>", "S: 503 5.5.1 "),
		"no message without a recipient": after(
			"C: DATA", "S: 503 5.5.1 ", "C: MAIL FROM:<>", "S: 250 ", "C: DATA", "S: 503 5.5.1 "),
		"no second sender": after(
			"C: MAIL FROM:<a@b.example>", "S: 250 ", "C: MAIL FROM:<c@d.example>", "S: 503 5.5.1 ",
			"C: RSET", "S: 250 ", "C: MAIL FROM:<c@d.example>", "S: 250 "),
		"RSET forgets": after(
			"C: MAIL FROM:<>", "S: 250 ", "C: RCPT TO:<a@b.example>", "S: 250 ", "C: RSET", "S: 250 ",
			"C: DATA", "S: 503 5.5.1 ", "C: MAIL FROM:<>", "S: 250 ", "C: DATA", "S: 503 5.5.1 "),
		"HELO forgets": after(
			"C: MAIL FROM:<>", "S: 250 ", "C: RCPT TO:<a@b.example>", "S: 250 ", "C: HELO other.example", "S: 250 ",
			"C: DATA", "S: 503 5.5.1 ", "C: RCPT TO:<a@b.example>", "S: 503 5.5.1 "),
		"a message forgets itself": after(
			"C: MAIL FROM:<>", "S: 250 ", "C: RCPT TO:<a@b.example>", "S: 250 ", "C: DATA", "S: 354 ", "C: .", "S: 250 ",
			"C: DATA", "S: 503 5.5.1 ", "C: RCPT TO:<a@b.example>", "S: 503 5.5.1 "),
	} {
		t.Run(name, func(t *testing.T) { converse(t, mx, &record{}, script...) })
	}
}

// TestAClientOfAnotherProtocol: whoever can choose where another server sends a request, and
// what stands in it, could write from that server, whose address speaks for its domains. What
// such a client says before the talk in its request is no command, and ends it, also where
// it waited for the greeting.
func TestAClientOfAnotherProtocol(t *testing.T) {
	const talk = "EHLO client.example\r\nMAIL FROM:<ann@client.example>\r\nRCPT TO:<maya@mx.example.com>\r\nDATA\r\nSubject: x\r\n.\r\nNOOP\r\n"
	for name, test := range map[string]struct{ before, hears string }{
		"HTTP":                      {"POST / HTTP/1.1\r\nHost: mx.example.com:25\r\n\r\n", "421 4.5.1 "},
		"HTTP, and a word of ours":  {"NOOP / HTTP/1.1\r\nHost: mx.example.com:25\r\n\r\n", "421 4.5.1 "},
		"HTTP, and a hello":         {"EHLO / HTTP/1.1\r\nHost: mx.example.com:25\r\n\r\n", "421 4.5.0 "},
		"FTP":                       {"USER anonymous\r\n", "421 4.5.1 "},
		"TLS":                       {"\x16\x03\x01\x02\x00\x01\x00\x01\xfc\x03\x03\r\n", "421 4.5.1 "},
		"nothing in the first line": {"\r\n", "421 4.5.1 "},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				door := &record{}
				s := talking(t, mx, door)
				for line := range strings.SplitAfterSeq(test.before+talk, "\r\n") {
					s.says(line)
				}
				_ = s.ended()
				if heard := s.heard.String(); !strings.Contains(heard, "\r\n"+test.hears) {
					t.Errorf("the client hears %q, want its last line to be %q", heard, test.hears)
				}
				if len(door.asked) != 1 {
					t.Errorf("the door was asked %q, want nothing behind the greeting", door.asked)
				}
			})
		})
	}
}

// TestAClientThatDoesNotListen: a client waits for the greeting (RFC 5321 section 4.3.1), and
// behind EHLO, HELO and DATA for its answer (RFC 2920 section 3.1). One that has said more by
// then has written its talk down beforehand, and brings no message, also where it reckoned
// what the server reads at once and filled that.
func TestAClientThatDoesNotListen(t *testing.T) {
	t.Run("the greeting", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := connected(t, mx, &record{})
			s.lines("EHLO client.example")
			s.hears("421 4.5.0 ")
			_ = s.ended()
		})
	})
	const mail, rcpt = "MAIL FROM:<>", "RCPT TO:<maya@mx.example.com>"
	fill := func(lines ...string) string {
		return strings.Repeat(" ", 2048-len(strings.Join(lines, "\r\n")+"\r\n"))
	}
	for name, script := range map[string][]string{
		"EHLO":           {"S: 220 ", "C: EHLO client.example", "C: " + mail},
		"HELO":           {"S: 220 ", "C: HELO client.example", "C: " + mail},
		"EHLO, one read": {"S: 220 ", "C: EHLO client.example" + fill("EHLO client.example"), "C: " + mail},
		"DATA":           after("C: "+mail, "C: "+rcpt, "C: DATA", "C: Subject: x", "C: .", "S: 250 ", "S: 250 "),
		"DATA, one read": after("C: "+mail, "C: "+rcpt+fill(mail, rcpt, "DATA"), "C: DATA", "C: Subject: x", "C: .", "S: 250 ", "S: 250 "),
	} {
		t.Run(name, func(t *testing.T) {
			door := &record{}
			converse(t, mx, door, append(script, "S: 421 4.5.0 ", "S: END")...)
			if slices.Contains(door.asked, "message") {
				t.Error("the door was handed a message whose sender did not wait to be asked for it")
			}
		})
	}
}

// TestWhatIsOfferedAndWhatNot: CHUNKING, SMTPUTF8, AUTH and the rest are not in the
// answer to EHLO, and asking for them anyway changes nothing.
func TestWhatIsOfferedAndWhatNot(t *testing.T) {
	door := &record{}
	converse(t, mx, door, after(
		"C: VRFY maya", "S: 252 2.0.0 ",
		"C: EXPN all", "S: 502 5.5.1 ",
		"C: HELP", "S: 502 5.5.1 ",
		"C: AUTH PLAIN AGEAYg==", "S: 502 5.5.1 ",
		"C: STARTTLS", "S: 502 5.5.1 ",
		"C: MAIL FROM:<>", "S: 250 ", "C: RCPT TO:<a@b.example>", "S: 250 ",
		"C: BDAT 10 LAST", "S: 502 5.5.1 ",
		"C: XCLIENT ADDR=198.51.100.1", "S: 500 5.5.1 ",
		"C: ", "S: 500 5.5.1 ",
		"C: NOOP a word", "S: 250 2.0.0 ",
		"C: DATA now", "S: 501 5.5.4 ", "C: RSET now", "S: 501 5.5.4 ", "C: QUIT now", "S: 501 5.5.4 ",
	)...)
	if slices.Contains(door.asked, "message") {
		t.Error("the door was handed a message nobody sent")
	}
}

// TestOnlySIZEAndBODYAreTaken: any other parameter is refused with 555, and the door is not
// even asked.
func TestOnlySIZEAndBODYAreTaken(t *testing.T) {
	for params, want := range map[string]string{
		"":                                "250 ",
		" SIZE=26214400":                  "250 ",
		" SIZE=26214401":                  "552 5.3.4 ",
		" SIZE=99999999999999999999":      "552 5.3.4 ",
		" SIZE=1 SIZE=26214401":           "552 5.3.4 ",
		" SIZE=":                          "501 5.5.4 ",
		" SIZE":                           "501 5.5.4 ",
		" SIZE=-1":                        "501 5.5.4 ",
		" SIZE=1e9":                       "501 5.5.4 ",
		" size=0  body=7bit":              "250 ",
		" BODY=8BITMIME ":                 "250 ",
		" BODY=BINARYMIME":                "501 5.5.4 ",
		" SMTPUTF8":                       "555 5.5.4 ",
		" AUTH=<>":                        "555 5.5.4 ",
		" RET=HDRS":                       "555 5.5.4 ",
		"SIZE=1":                          "501 5.5.4 ",
		" SIZE=1 REQUIRETLS BODY=8BIT":    "555 5.5.4 ",
		" SIZE=1\tBODY=7BIT":              "500 5.5.2 ",
		" SIZE=0000000000000000000000001": "250 ",
	} {
		t.Run(params, func(t *testing.T) {
			door := &record{}
			converse(t, mx, door, after("C: MAIL FROM:<ann@client.example>"+params, "S: "+want)...)
			if asked := len(door.asked) > 1; asked != (want == "250 ") {
				t.Errorf("the door was asked: %v, with the answer %q", asked, want)
			}
		})
	}
	converse(t, mx, &record{}, after(
		"C: MAIL FROM:<>", "S: 250 ", "C: RCPT TO:<maya@mx.example.com> NOTIFY=NEVER", "S: 555 5.5.4 ",
	)...)
}

// TestWhatMailtextRefusesIsRefusedHere, with a code that says which address it was. The two
// that have no domain are the ones the standard names.
func TestWhatMailtextRefusesIsRefusedHere(t *testing.T) {
	for text, want := range map[string]struct{ mail, rcpt string }{
		"<ann@client.example>":              {"250 ", "250 "},
		" <ann@client.example>":             {"250 ", "250 "},
		"<>":                                {"250 ", "553 5.1.3 "},
		"<postmaster>":                      {"553 5.1.7 ", "250 "},
		"<PostMaster>":                      {"553 5.1.7 ", "250 "},
		"<postmaster@mx.example.com>":       {"250 ", "250 "},
		"<ann>":                             {"553 5.1.7 ", "553 5.1.3 "},
		`<"ann"@client.example>`:            {"553 5.1.7 ", "553 5.1.3 "},
		`<"a>b"@client.example>`:            {"501 5.5.4 ", "501 5.5.4 "},
		"<ann@[192.0.2.1]>":                 {"553 5.1.7 ", "553 5.1.3 "},
		"<@relay.example:ann@b.example>":    {"553 5.1.7 ", "553 5.1.3 "},
		"< ann@client.example >":            {"553 5.1.7 ", "553 5.1.3 "},
		"ann@client.example":                {"501 5.5.4 ", "501 5.5.4 "},
		"<ann@client.example":               {"501 5.5.4 ", "501 5.5.4 "},
		"ann@client.example>":               {"501 5.5.4 ", "501 5.5.4 "},
		"<ann@client.example>x":             {"501 5.5.4 ", "501 5.5.4 "},
		"<ann@client.example><b@c.example>": {"501 5.5.4 ", "501 5.5.4 "},
		"":                                  {"501 5.5.4 ", "501 5.5.4 "},
	} {
		t.Run(text, func(t *testing.T) {
			converse(t, mx, &record{}, after("C: MAIL FROM:"+text, "S: "+want.mail)...)
			converse(t, mx, &record{}, after("C: MAIL FROM:<>", "S: 250 ", "C: RCPT TO:"+text, "S: "+want.rcpt)...)
		})
	}
	// Large senders write the recipient's address into the return address, which gets long.
	converse(t, mx, &record{}, after("C: MAIL FROM:<"+strings.Repeat("a", 200)+"@client.example>", "S: 250 ")...)
	door := &record{}
	converse(t, mx, door, after(
		"C: MAIL FROM:<>", "S: 250 ", "C: RCPT TO:<Postmaster>", "S: 250 ", "C: DATA", "S: 354 ", "C: .", "S: 250 ",
	)...)
	envelope := door.mails[0].envelope
	if !envelope.From.IsZero() || len(envelope.To) != 1 || !envelope.To[0].IsZero() {
		t.Errorf("the envelope is %+v, want the empty return address and <postmaster> as zero addresses", envelope)
	}
	converse(t, mx, &record{}, after("C: MAIL <>", "S: 501 ", "C: MAIL", "S: 501 ", "C: MAIL TO:<a@b.example>", "S: 501 ")...)
}

// TestAHelloIsOneWordOfPrintableASCII, no longer than a domain can be, and is handed on as
// it was said.
func TestAHelloIsOneWordOfPrintableASCII(t *testing.T) {
	for name, want := range map[string]string{
		"client.example": "250 ", "[192.0.2.7]": "250 ", "localhost": "250 ", "%x$(id)": "250 ",
		"": "501 ", "two words": "501 ",
		"caf\xc3\xa9.example": "500 ", "a\tb": "500 ", "a\x00b": "500 ", "a\x7fb": "500 ",
	} {
		t.Run(name, func(t *testing.T) {
			door := &record{}
			script := []string{"S: 220 ", "C: HELO " + name, "S: " + want}
			if want == "250 " {
				script = append(script, "C: MAIL FROM:<>", "S: 250 ")
				door.mail = func(envelope Envelope) Answer {
					if envelope.Helo != name {
						t.Errorf("the door hears of %q, want what the client said, %q", envelope.Helo, name)
					}
					return taken
				}
			}
			converse(t, mx, door, script...)
		})
	}
	longest := strings.Repeat("a", 255)
	converse(t, mx, &record{}, "S: 220 ", "C: EHLO "+longest+"a", "S: 501 ", "C: HELO "+longest, "S: 250 ")
}

// TestTheReceivedLine holds what this server knows and nothing a stranger made up: a
// name that is no domain is left out, and the address stands there always.
func TestTheReceivedLine(t *testing.T) {
	for name, test := range map[string]struct {
		hello, client, want string
	}{
		"a domain":          {"EHLO Client.example", "192.0.2.7", "Received: from client.example ([192.0.2.7])\tby mx.example.com with ESMTP; "},
		"HELO":              {"HELO client.example", "192.0.2.7", "Received: from client.example ([192.0.2.7])\tby mx.example.com with SMTP; "},
		"no domain":         {"EHLO a;b)(from", "192.0.2.7", "Received: from [192.0.2.7] ([192.0.2.7])\tby mx.example.com with ESMTP; "},
		"IPv6":              {"EHLO client.example", "2001:db8::7", "Received: from client.example ([IPv6:2001:db8::7])\tby mx.example.com with ESMTP; "},
		"IPv4 in IPv6":      {"EHLO client.example", "::ffff:192.0.2.7", "Received: from client.example ([192.0.2.7])\tby mx.example.com with ESMTP; "},
		"IPv6 on one cable": {"EHLO client.example", "fe80::7%eth0", "Received: from client.example ([IPv6:fe80::7])\tby mx.example.com with ESMTP; "},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				door := &record{}
				client, conn := newFar(t)
				done := make(chan error, 1)
				go func() { done <- mx.Serve(t.Context(), conn, netip.MustParseAddr(test.client), door) }()
				client.watched()
				client.lines(test.hello)
				client.watched()
				client.lines("MAIL FROM:<>", "RCPT TO:<maya@mx.example.com>", "DATA")
				client.watched()
				client.lines("Received: x", "", ".", "QUIT")
				if err := <-done; err != nil {
					t.Fatalf("Serve: %v", err)
				}
				line, text := received(t, door.mails[0].text)
				// A bubble begins at midnight of the first of January 2000.
				if want := test.want + "Sat, 01 Jan 2000 00:00:00 +0000"; line != want {
					t.Errorf("the line is\n%q, want\n%q", line, want)
				}
				if text != "Received: x\r\n\r\n" {
					t.Errorf("under it stands %q, want the message as it came", text)
				}
			})
		})
	}
	// MaxMessage promises a door that the line has less than 1,000 bytes.
	name := strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 57) + ".ex"
	longest := &talk{server: &Server{Name: name}, protocol: "ESMTP"}
	longest.envelope = Envelope{Helo: name, Encryption: "x", Client: netip.MustParseAddr("2001:db8:1111:2222:3333:4444:5555:6666")}
	if _, err := mailtext.ParseDomain(name); err != nil {
		t.Fatalf("the longest name is none: %v", err)
	}
	if size := len(longest.received()); size >= 1000 {
		t.Errorf("the longest line has %d bytes, want less than 1,000", size)
	}
}

// TestAServerWithoutANameOrAClientWithoutAnAddress is refused before a word is said: the
// name goes into the protocol, and the door judges by the address.
func TestAServerWithoutANameOrAClientWithoutAnAddress(t *testing.T) {
	for name, test := range map[string]struct {
		server *Server
		client netip.Addr
	}{
		"no name":             {&Server{}, here},
		"a name of two lines": {&Server{Name: "mx.example.com\r\n250 yes"}, here},
		"no address":          {mx, netip.Addr{}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				door := &record{}
				client, conn := newFar(t)
				if err := test.server.Serve(t.Context(), conn, test.client, door); err == nil {
					t.Error("Serve took it")
				}
				client.hears()
				if !client.isClosed() || len(door.asked) > 0 {
					t.Errorf("closed: %v, asked: %q; want a closed connection and nothing asked", client.isClosed(), door.asked)
				}
			})
		})
	}
}

// TestAnErrorHoldsNoWordOfAStranger, since the caller may log it.
func TestAnErrorHoldsNoWordOfAStranger(t *testing.T) {
	const word = "sesame"
	for name, lines := range map[string][]string{
		"unknown commands": slices.Repeat([]string{word}, 21),
		"a long line":      {strings.Repeat(word, 1000)},
		"a bare LF":        {word + "\n" + word},
		"many messages":    slices.Repeat([]string{"MAIL FROM:<" + word + "@b.example>", "RSET"}, 11),
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := talking(t, mx, &record{})
				s.lines("EHLO " + word)
				s.watched()
				s.lines(lines...)
				if err := s.ended(); err == nil || strings.Contains(err.Error(), word) {
					t.Errorf("Serve says %v, want an error without a word of the client's", err)
				}
			})
		})
	}
	synctest.Test(t, func(t *testing.T) {
		s := talking(t, mx, &record{})
		s.lines(word)
		if err := s.ended(); err == nil || strings.Contains(err.Error(), word) {
			t.Errorf("Serve says %v to a client of another protocol, want an error without a word of its", err)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		s := talking(t, mx, &record{})
		s.hears("220 ")
		_ = s.conn.Close()
		if err := s.ended(); !errors.Is(err, errGone) {
			t.Errorf("Serve says %v, want that the client left", err)
		}
	})
}
