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
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// letter is a delivery to a server that takes everything. Its message is lines, each
// given its CRLF.
func letter(t testing.TB, lines ...string) Delivery {
	return Delivery{
		Name: "crewlet.example", From: address(t, "maya@crewlet.example"), To: address(t, "ann@client.example"),
		Message: strings.NewReader(strings.Join(lines, "\r\n") + "\r\n"),
	}
}

// delivered is one Deliver under way in a bubble, seen from the other server.
type delivered struct {
	*far
	stop   context.CancelFunc
	done   chan struct{}
	result Result
	err    error
	took   time.Duration
}

// delivering begins a delivery.
//
//fixedwait:bubble
func delivering(t testing.TB, delivery Delivery) *delivered {
	return visiting(t, func(ctx context.Context, conn net.Conn) (Result, error) { return Deliver(ctx, conn, delivery) })
}

// visiting begins a visit to another server.
//
//fixedwait:bubble
func visiting(t testing.TB, visit func(context.Context, net.Conn) (Result, error)) *delivered {
	server, conn := newFar(t)
	ctx, stop := context.WithCancel(t.Context())
	d := &delivered{far: server, stop: stop, done: make(chan struct{})}
	go func() {
		defer close(d.done)
		start := time.Now()
		d.result, d.err = visit(ctx, conn)
		d.took = time.Since(start)
	}()
	t.Cleanup(stop)
	return d
}

// ended waits until the delivery is over.
func (d *delivered) ended() Result {
	d.t.Helper()
	synctest.Wait()
	select {
	case <-d.done:
	default:
		d.t.Fatal("the delivery goes on, want its end")
	}
	if !d.isClosed() {
		d.t.Fatal("the delivery is over and its connection open")
	}
	if d.err != nil {
		d.t.Fatalf("Deliver: %v", d.err)
	}
	if !d.result.Valid() {
		d.t.Errorf("this is no result that Deliver can give: %+v", d.result)
	}
	return d.result
}

// respond plays a script from the other server's side: "S: " lines go out in one piece
// as they stand, "C: " lines are the whole of what the client says next, and "S: END"
// closes the connection.
func respond(t *testing.T, delivery Delivery, script ...string) (result Result) {
	t.Helper()
	return respondTo(t, func(ctx context.Context, conn net.Conn) (Result, error) { return Deliver(ctx, conn, delivery) }, script...)
}

// respondTo is respond for any visit.
func respondTo(t *testing.T, visit func(context.Context, net.Conn) (Result, error), script ...string) (result Result) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		t.Helper()
		d := visiting(t, visit)
		for len(script) > 0 {
			var said, want []string
			for len(script) > 0 && strings.HasPrefix(script[0], "S: ") {
				said, script = append(said, script[0][3:]), script[1:]
			}
			for len(script) > 0 && strings.HasPrefix(script[0], "C: ") {
				want, script = append(want, script[0][3:]+"\r"), script[1:]
			}
			end := len(said) > 0 && said[len(said)-1] == "END"
			if end {
				said = said[:len(said)-1]
			}
			if len(said) > 0 {
				d.lines(said...)
				synctest.Wait()
			}
			if end {
				_ = d.conn.Close()
				synctest.Wait()
			}
			d.exactly(want)
		}
		result = d.ended()
	})
	return result
}

// exactly holds what came since the last time to whole lines.
func (f *far) exactly(want []string) {
	f.t.Helper()
	synctest.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	got := strings.Split(strings.TrimSuffix(f.heard.String(), "\n"), "\n")
	if f.heard.Len() == 0 {
		got = nil
	}
	f.heard.Reset()
	if !slices.Equal(got, want) {
		f.t.Fatalf("the client said\n  %q\nwant\n  %q", got, want)
	}
}

// upTo is the talk of a server that takes everything, up to a word of the client's.
func upTo(word string) []string {
	script := []string{
		"S: 220 mx.client.example ESMTP", "C: EHLO crewlet.example",
		"S: 250-mx.client.example", "S: 250-SIZE 1000", "S: 250 PIPELINING", "C: MAIL FROM:<maya@crewlet.example>",
		"S: 250 2.1.0 OK", "C: RCPT TO:<ann@client.example>",
		"S: 250 2.1.5 OK", "C: DATA",
		"S: 354 Go on", "C: Subject: x", "C: ", "C: Hello.", "C: .",
	}
	return script[:1+slices.IndexFunc(script, func(line string) bool { return strings.HasPrefix(line, "C: "+word) })]
}

func hello(t testing.TB) Delivery { return letter(t, "Subject: x", "", "Hello.") }

// TestNothingIsChangedButTheDots: each command is said, each answer waited for, and the
// message goes out as it was given, but for a second dot where one begins a line.
func TestNothingIsChangedButTheDots(t *testing.T) {
	d := letter(t, "Subject: x", "", ".", "..", ".a", "a.", "", ".")
	got := respond(t, d, slices.Concat(upTo("DATA"), []string{
		"S: 354 Go on",
		"C: Subject: x", "C: ", "C: ..", "C: ...", "C: ..a", "C: a.", "C: ", "C: ..", "C: .",
		"S: 250 2.0.0 Queued as 7K2F", "C: QUIT",
	})...)
	if want := (Result{Outcome: Delivered, Step: StepMessage, Code: 250, Enhanced: "2.0.0", Text: "Queued as 7K2F"}); got != want {
		t.Errorf("Deliver gives %+v, want %+v", got, want)
	}

	d = hello(t)
	d.From = mailtext.Address{}
	script := upTo("MAIL")
	script[len(script)-1] = "C: MAIL FROM:<>"
	if got = respond(t, d, append(script, "S: 550 5.7.1 No bounces", "C: QUIT")...); got.Outcome != Refused {
		t.Errorf("Deliver gives %+v, want a no", got)
	}
}

// TestTheMessageIsReadOnlyOnceItIsWanted: until the other server has said 354, whoever has the
// message may keep it back.
func TestTheMessageIsReadOnlyOnceItIsWanted(t *testing.T) {
	for _, word := range []string{"EHLO", "MAIL", "RCPT", "DATA"} {
		read := false
		d := hello(t)
		d.Message = stopping(func() { read = true })
		if got := respond(t, d, append(upTo(word), "S: 454 4.7.0 Later", "C: QUIT")...); got.Outcome != Later || read {
			t.Errorf("behind a no to %s Deliver gives %+v, and the message was read: %v", word, got, read)
		}
	}
}

// TestTheMessageGoesOutByteForByte in whatever pieces it is read.
func TestTheMessageGoesOutByteForByte(t *testing.T) {
	for name, pieces := range map[string]func(io.Reader) io.Reader{
		"whole": func(r io.Reader) io.Reader { return r }, "one byte": iotest.OneByteReader,
		"halves": iotest.HalfReader, "the end with the last bytes": iotest.DataErrReader,
	} {
		t.Run(name, func(t *testing.T) {
			lines := slices.Repeat([]string{"." + strings.Repeat("x", 997), "", ".", "~ \t\x01\x7f"}, 40)
			d := letter(t, lines...)
			d.Message = pieces(d.Message)
			script := append(upTo("DATA"), "S: 354 Go on")
			for _, line := range lines {
				if strings.HasPrefix(line, ".") {
					line = "." + line
				}
				script = append(script, "C: "+line)
			}
			got := respond(t, d, append(script, "C: .", "S: 250 OK", "C: QUIT")...)
			if got.Outcome != Delivered {
				t.Errorf("Deliver gives %+v, want it delivered", got)
			}
		})
	}
}

// TestWhatBecameOfIt: a no for now, a no for good, nonsense, silence and an end, at each
// step. A no says which step it was to, since one to the sender is about us and one to
// the recipient about the address; and FROM THE LAST DOT ON, WHAT IS NO ANSWER IS UNSURE.
func TestWhatBecameOfIt(t *testing.T) {
	steps := []struct {
		step   Step
		script []string
		wait   time.Duration
	}{
		{StepGreeting, nil, 5 * time.Minute},
		{StepHello, upTo("EHLO"), 5 * time.Minute},
		{StepMail, upTo("MAIL"), 5 * time.Minute},
		{StepRcpt, upTo("RCPT"), 5 * time.Minute},
		{StepData, upTo("DATA"), 2 * time.Minute},
		{StepMessage, upTo("."), 10 * time.Minute},
	}
	for _, at := range steps {
		broken := Later
		if at.step == StepMessage {
			broken = Unsure
		}
		t.Run(string(at.step), func(t *testing.T) {
			for name, test := range map[string]struct {
				script []string
				want   Result
			}{
				"a no for now":  {[]string{"S: 451 4.7.1 Come back", "C: QUIT"}, Result{Outcome: Later, Code: 451, Enhanced: "4.7.1", Text: "Come back"}},
				"closing":       {[]string{"S: 421 4.3.2 Closing", "C: QUIT"}, Result{Outcome: Later, Code: 421, Enhanced: "4.3.2", Text: "Closing"}},
				"a no for good": {[]string{"S: 554 5.7.1 No", "C: QUIT"}, Result{Outcome: Refused, Code: 554, Enhanced: "5.7.1", Text: "No"}},
				"the end":       {[]string{"S: END"}, Result{Outcome: broken}},
				"half a line":   {[]string{"S: 250-one", "S: END"}, Result{Outcome: broken}},
				"no number":     {[]string{"S: OK"}, Result{Outcome: broken}},
				"a short one":   {[]string{"S: 25"}, Result{Outcome: broken}},
				"a long one":    {[]string{"S: 2500 OK"}, Result{Outcome: broken}},
				"a sign":        {[]string{"S: +25 OK"}, Result{Outcome: broken}},
				"one of 100":    {[]string{"S: 150 OK"}, Result{Outcome: broken}},
				"one of 600":    {[]string{"S: 650 OK"}, Result{Outcome: broken}},
				"two numbers":   {[]string{"S: 250-OK", "S: 550 No"}, Result{Outcome: broken}},
				"an empty line": {[]string{"S: "}, Result{Outcome: broken}},
			} {
				t.Run(name, func(t *testing.T) {
					script := slices.Concat(at.script, test.script)
					if at.step == StepHello && test.want.Code == 554 {
						script = slices.Insert(script, len(script)-1, "C: HELO crewlet.example", "S: 554 5.7.1 No")
					}
					test.want.Step = at.step
					if got := respond(t, hello(t), script...); got != test.want {
						t.Errorf("Deliver gives %+v, want %+v", got, test.want)
					}
				})
			}
			t.Run("silence", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					d := delivering(t, hello(t))
					for _, line := range at.script {
						if said, is := strings.CutPrefix(line, "S: "); is {
							d.lines(said)
						}
						synctest.Wait()
					}
					time.Sleep(at.wait)
					if got := d.ended(); got.Outcome != broken || got.Step != at.step || d.took != at.wait {
						t.Errorf("Deliver gives %+v after %v, want %s at %s after %v", got, d.took, broken, at.step, at.wait)
					}
				})
			})
			t.Run("the caller has no more time", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					d := delivering(t, hello(t))
					for _, line := range at.script {
						if said, is := strings.CutPrefix(line, "S: "); is {
							d.lines(said)
						}
						synctest.Wait()
					}
					time.Sleep(time.Minute)
					d.stop()
					if got := d.ended(); got.Outcome != broken || got.Step != at.step || d.took != time.Minute {
						t.Errorf("Deliver gives %+v after %v, want %s at %s after a minute", got, d.took, broken, at.step)
					}
				})
			})
		})
	}
}

// TestOnlyA250IsAYesToAMessage: another number of the same class is a yes to nothing
// that was asked, and one of the wrong class is no answer.
func TestOnlyA250IsAYesToAMessage(t *testing.T) {
	for _, line := range []string{"200 OK", "251 OK", "252 OK", "299 OK", "354 Go on", "235 OK"} {
		got := respond(t, hello(t), slices.Concat(upTo("."), []string{"S: " + line, "C: QUIT"})...)
		if got.Outcome != Unsure || got.Text == "" {
			t.Errorf("Deliver gives %+v for %q, want unsure, and the words", got, line)
		}
	}
	// On the way there, the first digit decides (RFC 5321 section 4.2.1), and a wrong one
	// ends the talk: a client that went on would be answered by one question too few.
	for _, test := range []struct {
		word, line string
		step       Step
	}{
		{"EHLO", "354 Go on", StepHello}, {"MAIL", "354 Go on", StepMail}, {"RCPT", "354 Go on", StepRcpt}, {"DATA", "250 OK", StepData},
	} {
		got := respond(t, hello(t), slices.Concat(upTo(test.word), []string{"S: " + test.line, "C: QUIT"})...)
		if got.Outcome != Later || got.Step != test.step {
			t.Errorf("Deliver gives %+v for %q to %s, want later", got, test.line, test.word)
		}
	}
	got := respond(t, hello(t), slices.Concat(upTo("RCPT"), []string{"S: 251 Will forward", "C: DATA", "S: 554 No", "C: QUIT"})...)
	if got.Step != StepData {
		t.Errorf("Deliver gives %+v, want it to go on behind a 251 to the recipient", got)
	}
}

// TestAnAnswerBeforeItsQuestion is none: a server that says yes to the message along
// with its go-ahead has not seen it.
func TestAnAnswerBeforeItsQuestion(t *testing.T) {
	got := respond(t, hello(t), slices.Concat(upTo("DATA"), []string{"S: 354 Go on", "S: 250 OK", "C: Subject: x", "C: ", "C: Hello."})...)
	if got.Outcome != Later || got.Step != StepMessage {
		t.Errorf("Deliver gives %+v, want later: the end was never sent", got)
	}
	got = respond(t, hello(t), slices.Concat(upTo("MAIL"), []string{"S: 250 OK", "S: 250 OK"})...)
	if got.Outcome != Later || got.Step != StepRcpt {
		t.Errorf("Deliver gives %+v, want later", got)
	}
	// Behind the last answer nothing is asked any more, so what stands there is no matter.
	got = respond(t, hello(t), slices.Concat(upTo("."), []string{"S: 250 OK", "S: 421 Closing"})...)
	if got.Outcome != Delivered {
		t.Errorf("Deliver gives %+v, want it delivered", got)
	}
}

// TestHELOForAServerWithoutEHLO, whichever 5yz it says that with (RFC 5321 section 3.2).
func TestHELOForAServerWithoutEHLO(t *testing.T) {
	rest := upTo(".")
	rest = rest[slices.Index(rest, "C: MAIL FROM:<maya@crewlet.example>"):]
	for _, no := range []string{"500 What", "502 No", "550 No", "554 No"} {
		got := respond(t, hello(t), slices.Concat([]string{
			"S: 220 old", "C: EHLO crewlet.example", "S: " + no, "C: HELO crewlet.example", "S: 250 old",
		}, rest, []string{"S: 250 OK", "C: QUIT"})...)
		if got.Outcome != Delivered {
			t.Errorf("Deliver gives %+v behind %q to EHLO, want it delivered", got, no)
		}
	}
}

// TestANoFromAServerThatClosesBehindIt, as one does that has us on a list: it is a no with its
// words, at every step. Without them the caller would try for days and could not say why. Only
// 500 and 502 to EHLO say no more than that the word is unknown (RFC 5321 section 4.2.4).
func TestANoFromAServerThatClosesBehindIt(t *testing.T) {
	for _, at := range []struct {
		step         Step
		script       []string
		last, answer string
	}{
		{StepGreeting, nil, "QUIT", "554 5.7.1"},
		{StepHello, upTo("EHLO"), "HELO crewlet.example", "550 5.7.1"},
		{StepHello, upTo("EHLO"), "HELO crewlet.example", "501 5.5.2"}, // our name is none
		{StepMail, upTo("MAIL"), "QUIT", "550 5.7.1"},
		{StepRcpt, upTo("RCPT"), "QUIT", "550 5.7.1"},
		{StepData, upTo("DATA"), "QUIT", "550 5.7.1"},
		{StepMessage, upTo("."), "QUIT", "550 5.7.1"},
	} {
		got := respond(t, hello(t), append(at.script, "S: "+at.answer+" See client.example/why", "S: END", "C: "+at.last)...)
		want := Result{Outcome: Refused, Step: at.step, Enhanced: at.answer[4:], Text: "See client.example/why"}
		if want.Code, _ = strconv.Atoi(at.answer[:3]); got != want {
			t.Errorf("Deliver gives %+v behind %q, want %+v", got, at.answer, want)
		}
	}
	for _, unknown := range []string{"500 What", "502 No"} {
		got := respond(t, hello(t), append(upTo("EHLO"), "S: "+unknown, "S: END", "C: HELO crewlet.example")...)
		if want := (Result{Outcome: Later, Step: StepHello}); got != want {
			t.Errorf("Deliver gives %+v behind %q, want %+v", got, unknown, want)
		}
	}
}

// TestAnAnswerHasAnyShape a server may give it, and one that is too much is no answer.
func TestAnAnswerHasAnyShape(t *testing.T) {
	long := strings.Repeat("x", 10_000)
	for name, test := range map[string]struct {
		said string
		want Result
	}{
		"many lines":            {"550-5.1.1 The email account that you tried to reach\r\n550-5.1.1 does not exist.\r\n550 5.1.1 Learn more\r\n", Result{Code: 550, Enhanced: "5.1.1", Text: "The email account that you tried to reach does not exist. Learn more"}},
		"the code in one line":  {"550-No\r\n550 5.1.1 Nobody\r\n", Result{Code: 550, Enhanced: "5.1.1", Text: "No Nobody"}},
		"two codes":             {"550-5.7.1 No\r\n550 5.1.1 Nobody\r\n", Result{Code: 550, Enhanced: "5.7.1", Text: "No Nobody"}},
		"no text":               {"550\r\n", Result{Code: 550}},
		"no text, a space":      {"550 \r\n", Result{Code: 550}},
		"no text, many lines":   {"550-\r\n550-\r\n550\r\n", Result{Code: 550}},
		"a bare LF":             {"550-5.1.1 No\n550 5.1.1 body\n", Result{Code: 550, Enhanced: "5.1.1", Text: "No body"}},
		"another class":         {"550 4.1.1 No\r\n", Result{Code: 550, Text: "4.1.1 No"}},
		"no code of RFC 3463":   {"550 5.1 No\r\n", Result{Code: 550, Text: "5.1 No"}},
		"a number in the text":  {"550 5.1.1.1 No\r\n", Result{Code: 550, Text: "5.1.1.1 No"}},
		"other letters":         {"550 5.1.1 Gr\xc3\xb6\xc3\x9fe\x00\x1b[31m\xff\r\n", Result{Code: 550, Enhanced: "5.1.1", Text: "Gr??e  [31m?"}},
		"a line of 10,000":      {"550 5.1.1 " + long + "\r\n", Result{Code: 550, Enhanced: "5.1.1", Text: long[:500]}},
		"many of them":          {strings.Repeat("550-"+long+"\r\n", 6) + "550 5.1.1 x\r\n", Result{Code: 550, Enhanced: "5.1.1", Text: long[:500]}},
		"65,536 bytes":          {strings.Repeat("550-"+long[:506]+"\r\n", 127) + "550 " + long[:506] + "\r\n", Result{Code: 550, Text: long[:500]}},
		"one byte more":         {strings.Repeat("550-"+long[:506]+"\r\n", 127) + "550 " + long[:507] + "\r\n", Result{}},
		"a line without an end": {"550 " + strings.Repeat(long, 10), Result{}},
		"lines without an end":  {strings.Repeat("550-x\r\n", 20_000), Result{}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := delivering(t, hello(t))
				for _, line := range upTo("RCPT") {
					if said, is := strings.CutPrefix(line, "S: "); is {
						d.lines(said)
					}
					synctest.Wait()
				}
				d.says(test.said)
				test.want.Step, test.want.Outcome = StepRcpt, Refused
				if test.want.Code == 0 {
					test.want.Outcome = Later
				}
				if got := d.ended(); got != test.want {
					t.Errorf("Deliver gives %+v, want %+v", got, test.want)
				}
				if d.took != 0 {
					t.Errorf("it took %v, want no waiting for more", d.took)
				}
			})
		})
	}
	for name, piece := range map[string]string{"one byte a second": "2", "one line a second": "220-hi\r\n"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := delivering(t, hello(t))
				for range 300 {
					d.says(piece)
					time.Sleep(time.Second)
				}
				if got := d.ended(); got.Outcome != Later || d.took != 5*time.Minute {
					t.Errorf("Deliver gives %+v after %v, want later after the five minutes a greeting has", got, d.took)
				}
			})
		})
	}
}

// TestAServerThatStopsReading holds a delivery for the time that what it does not take may
// wait, and no longer. An end that it did not take was not sent, so nobody has the message.
func TestAServerThatStopsReading(t *testing.T) {
	answers := []string{"250 EHLO", "250 MAIL", "250 RCPT", "354 DATA", "", "250 Taken"}
	for name, test := range map[string]struct {
		takes int // what the client writes: four commands, the message and its end
		want  Result
		took  time.Duration
	}{
		"at the first command":      {0, Result{Outcome: Later, Step: StepHello}, 5 * time.Minute},
		"in the message":            {4, Result{Outcome: Later, Step: StepMessage}, 3 * time.Minute},
		"at the end of the message": {5, Result{Outcome: Later, Step: StepMessage}, 3 * time.Minute},
		"behind its last answer":    {6, Result{Outcome: Delivered, Step: StepMessage, Code: 250, Text: "Taken"}, 2 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				conn, near := net.Pipe()
				done := make(chan Result, 1)
				var took time.Duration
				go func() {
					start := time.Now()
					result, err := Deliver(t.Context(), near, hello(t))
					if err != nil {
						t.Errorf("Deliver: %v", err)
					}
					took = time.Since(start)
					done <- result
				}()
				server := newDialog(t, conn)
				server.says("220 hi")
				for _, answer := range answers[:test.takes] {
					if _, err := conn.Read(make([]byte, 4096)); err != nil {
						t.Fatal(err)
					}
					if answer != "" {
						server.says(answer)
					}
				}
				if got := <-done; got != test.want || took != test.took {
					t.Errorf("Deliver gives %+v after %v, want %+v after %v", got, took, test.want, test.took)
				}
			})
		})
	}
}

// stopping is a stream that ends a context when it is read, and holds nothing.
type stopping context.CancelFunc

func (s stopping) Read([]byte) (int, error) {
	s()
	return 0, io.EOF
}

// TestAMessageStopsWithTheContext, however well the other server listens: it gets no more
// of it, and no end.
func TestAMessageStopsWithTheContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		line := strings.Repeat("x", 1022) + "\r\n"
		delivery := hello(t)
		ctx, stop := context.WithCancel(t.Context())
		delivery.Message = io.MultiReader(strings.NewReader(strings.Repeat(line, 100)), stopping(stop), strings.NewReader(strings.Repeat(line, 1000)))
		server, conn := newFar(t)
		done := make(chan struct{})
		var got Result
		go func() {
			defer close(done)
			got, _ = Deliver(ctx, conn, delivery)
		}()
		server.lines("220 hi")
		synctest.Wait()
		server.lines("250 EHLO")
		synctest.Wait()
		server.lines("250 MAIL")
		synctest.Wait()
		server.lines("250 RCPT")
		synctest.Wait()
		server.exactly([]string{"EHLO crewlet.example\r", "MAIL FROM:<maya@crewlet.example>\r", "RCPT TO:<ann@client.example>\r", "DATA\r"})
		server.lines("354 DATA")
		<-done
		synctest.Wait()
		if got != (Result{Outcome: Later, Step: StepMessage}) {
			t.Errorf("Deliver gives %+v, want later: the message has no end", got)
		}
		if heard := server.heard.Len(); heard > 100*len(line) {
			t.Errorf("the other server has %d bytes, want none that were read behind the end of the context", heard)
		}
	})
}

// stopsAt is a connection that calls while a word is written to it.
type stopsAt struct {
	net.Conn
	word string
	call func()
}

func (s stopsAt) Write(data []byte) (int, error) {
	if strings.Contains(string(data), s.word) {
		s.call()
	}
	return s.Conn.Write(data)
}

// TestTheEndIsNotSentBehindTheContext: one that ends while the last piece goes out leaves the
// message without an end, so that it reached nobody and is not unsure.
func TestTheEndIsNotSentBehindTheContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn, near := net.Pipe()
		ctx, stop := context.WithCancel(t.Context())
		done := make(chan Result, 1)
		go func() {
			got, err := Deliver(ctx, stopsAt{Conn: near, word: "Hello.", call: stop}, hello(t))
			if err != nil {
				t.Errorf("Deliver: %v", err)
			}
			done <- got
		}()
		d := newDialog(t, conn)
		d.says("220 hi")
		for _, answer := range []string{"250 EHLO", "250 MAIL", "250 RCPT", "354 DATA"} {
			d.hears("")
			d.says(answer)
		}
		said, _ := io.ReadAll(d.in)
		if got := <-done; got != (Result{Outcome: Later, Step: StepMessage}) || !strings.HasSuffix(string(said), "Hello.\r\n") {
			t.Errorf("Deliver gives %+v, and the other server has %q; want later, and no end", got, said)
		}
	})
}

// TestAMessageThatCannotBeSentAsItIs is the caller's mistake and no server's: the end is
// never sent, so nobody has it, and nothing is mended, which would break its signature.
func TestAMessageThatCannotBeSentAsItIs(t *testing.T) {
	broke := errors.New("the stream broke off")
	for name, test := range map[string]struct {
		message io.Reader
		want    error
	}{
		"nothing":            {strings.NewReader(""), errNotLines},
		"no last line end":   {strings.NewReader("a\r\nb"), errNotLines},
		"half a line end":    {strings.NewReader("a\r\nb\r"), errNotLines},
		"a bare LF":          {strings.NewReader("a\nb\r\n"), errNotLines},
		"a bare LF at first": {strings.NewReader("\nb\r\n"), errNotLines},
		"a bare CR":          {strings.NewReader("a\rb\r\n"), errNotLines},
		"two CR":             {strings.NewReader("a\r\r\n"), errNotLines},
		"a hidden end":       {strings.NewReader("a\n.\r\nMAIL FROM:<>\r\n"), errNotLines},
		"a NUL":              {strings.NewReader("a\x00\r\n"), errNotASCII},
		"another letter":     {strings.NewReader("\xc3\xa4\r\n"), errNotASCII},
		"a broken stream":    {io.MultiReader(strings.NewReader("a\r\n"), iotest.ErrReader(broke)), broke},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				delivery := hello(t)
				delivery.Message = test.message
				d := delivering(t, delivery)
				for _, line := range upTo("Subject") {
					if said, is := strings.CutPrefix(line, "S: "); is {
						d.lines(said)
					}
					synctest.Wait()
				}
				<-d.done
				if !errors.Is(d.err, test.want) || d.result != (Result{}) {
					t.Errorf("Deliver gives %+v and %v, want nothing and %v", d.result, d.err, test.want)
				}
				if unfit := errors.Is(d.err, ErrUnfit); unfit == errors.Is(test.want, broke) {
					t.Errorf("that it can't be sent as it is, by %v, is %t", d.err, unfit)
				}
				synctest.Wait()
				if said := d.heard.String(); strings.HasSuffix(said, ".\r\n") || strings.Contains(said, "QUIT") {
					t.Errorf("the other server heard %q, want no end of the message", said)
				}
			})
		})
	}
	for name, change := range map[string]func(*Delivery){
		"no name": func(d *Delivery) { d.Name = "" }, "a name of two lines": func(d *Delivery) { d.Name = "a.example\r\nRSET" },
		"no recipient": func(d *Delivery) { d.To = mailtext.Address{} }, "no message": func(d *Delivery) { d.Message = nil },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				delivery := hello(t)
				change(&delivery)
				d := delivering(t, delivery)
				d.lines("220 hi")
				<-d.done
				if !errors.Is(d.err, ErrUnfit) {
					t.Errorf("Deliver gives %+v and %v, want that it can't be sent as it is", d.result, d.err)
				}
				d.exactly(nil)
			})
		})
	}
}

// TestNothingIsSmuggledOutEither: a message with a line end of another kind is not sent, in
// whatever pieces it is read, so no server can take one of them for its end.
func TestNothingIsSmuggledOutEither(t *testing.T) {
	const before, second = "Subject: first\r\n\r\ntext", "MAIL FROM:<>\r\n"
	for name, sequence := range smuggled {
		t.Run(name, func(t *testing.T) {
			text := before + sequence + second
			for at := range len(text) {
				synctest.Test(t, func(t *testing.T) {
					delivery := hello(t)
					delivery.Message = io.MultiReader(strings.NewReader(text[:at]), strings.NewReader(text[at:]))
					d := delivering(t, delivery)
					for _, line := range upTo("Subject") {
						if said, is := strings.CutPrefix(line, "S: "); is {
							d.exactly(nil)
							d.lines(said)
						}
						synctest.Wait()
						if said, is := strings.CutPrefix(line, "C: "); is && said != "Subject: x" {
							d.exactly([]string{said + "\r"})
						}
					}
					<-d.done
					if !errors.Is(d.err, errNotLines) && !errors.Is(d.err, errNotASCII) {
						t.Fatalf("read in two at %d, Deliver gives %+v and %v, want that it cannot be sent", at, d.result, d.err)
					}
					d.exactly(nil)
				})
			}
		})
	}
}

// TestOnlyACodeThatSaysSoMakesAnAddressGone, at a step that is about the recipient, since a
// caller never writes there first again.
func TestOnlyACodeThatSaysSoMakesAnAddressGone(t *testing.T) {
	for _, test := range []struct {
		result Result
		want   bool
	}{
		{Result{Outcome: Refused, Step: StepRcpt, Code: 550, Enhanced: "5.1.1"}, true},
		{Result{Outcome: Refused, Step: StepRcpt, Code: 550, Enhanced: "5.1.2"}, true},
		{Result{Outcome: Refused, Step: StepRcpt, Code: 553, Enhanced: "5.1.3"}, true},
		{Result{Outcome: Refused, Step: StepRcpt, Code: 551, Enhanced: "5.1.6"}, true},
		{Result{Outcome: Refused, Step: StepRcpt, Code: 556, Enhanced: "5.1.10"}, true},
		{Result{Outcome: Refused, Step: StepData, Code: 550, Enhanced: "5.1.1"}, true},
		{Result{Outcome: Refused, Step: StepMessage, Code: 550, Enhanced: "5.1.1"}, true},
		{Result{Outcome: Refused, Step: StepRcpt, Code: 550}, false},
		{Result{Outcome: Refused, Step: StepRcpt, Code: 550, Enhanced: "5.7.1"}, false},
		{Result{Outcome: Refused, Step: StepRcpt, Code: 552, Enhanced: "5.2.2"}, false},
		{Result{Outcome: Refused, Step: StepMail, Code: 550, Enhanced: "5.1.1"}, false},
		{Result{Outcome: Refused, Step: StepGreeting, Code: 550, Enhanced: "5.1.1"}, false},
		{Result{Outcome: Later, Step: StepRcpt, Code: 450, Enhanced: "4.1.1"}, false},
		{Result{Outcome: Unsure, Step: StepMessage}, false},
		{Result{}, false},
	} {
		if got := test.result.NoSuchAddress(); got != test.want {
			t.Errorf("NoSuchAddress is %v for %+v", got, test.result)
		}
	}
}

// TestTheSetsAreClosed: a word off a wire that is none of them is no outcome and no step.
func TestTheSetsAreClosed(t *testing.T) {
	for _, outcome := range []Outcome{Delivered, Later, Refused, Unsure, Greeted} {
		if !outcome.Valid() {
			t.Errorf("%q is no outcome", outcome)
		}
	}
	for _, step := range []Step{StepGreeting, StepHello, StepEncrypt, StepMail, StepRcpt, StepData, StepMessage} {
		if !step.Valid() {
			t.Errorf("%q is no step", step)
		}
	}
	if Outcome("").Valid() || Outcome("Delivered").Valid() || Step("").Valid() || Step("quit").Valid() {
		t.Error("a word that is none of them is one")
	}
}
