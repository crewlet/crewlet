package protocol_test

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/module/host/protocol"
)

// engine is the engine's side of a run's calls, as each case needs it.
type engine struct {
	send  func(context.Context, protocol.Request) (protocol.Response, error)
	read  func(context.Context, string) (json.RawMessage, error)
	write func(context.Context, string, json.RawMessage) error

	mu   sync.Mutex
	logs []string
}

func (e *engine) Send(ctx context.Context, r protocol.Request) (protocol.Response, error) {
	return e.send(ctx, r)
}

func (e *engine) Read(ctx context.Context, key string) (json.RawMessage, error) {
	return e.read(ctx, key)
}

func (e *engine) Write(ctx context.Context, key string, value json.RawMessage) error {
	return e.write(ctx, key, value)
}

func (e *engine) Log(_ context.Context, level slog.Level, line string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.logs = append(e.logs, level.String()+" "+line)
}

// program stands for a module's program: the case writes its lines and reads what
// it is told.
type program struct {
	t     *testing.T
	talk  *protocol.Talk
	ready chan struct{}
}

func begin(t *testing.T, e *engine, question string) *program {
	t.Helper()
	p := &program{t: t, ready: make(chan struct{}, 1)}
	talk, err := protocol.Begin(json.RawMessage(question), e, func() {
		select {
		case p.ready <- struct{}{}:
		default:
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	p.talk = talk
	t.Cleanup(talk.End)
	return p
}

// asked is begin with the question read.
func asked(t *testing.T, e *engine) *program {
	t.Helper()
	p := begin(t, e, `{}`)
	p.reads(`{"protocol":1,"question":{}}`)
	return p
}

// line is the next line the program is given.
func (p *program) line() string {
	p.t.Helper()
	var line []byte
	for !bytes.HasSuffix(line, []byte("\n")) {
		if said := p.talk.Say(1 << 10); len(said) > 0 {
			line = append(line, said...)
			continue
		}
		if !p.talk.Owes() {
			p.t.Fatal("the program reads, and nothing is owed to it")
		}
		<-p.ready
	}
	return strings.TrimSuffix(string(line), "\n")
}

func (p *program) reads(want string) {
	p.t.Helper()
	if got := p.line(); got != want {
		p.t.Fatalf("the program reads\n  %.300s\nwant\n  %.300s", got, want)
	}
}

// writes has the program write lines that end nothing.
func (p *program) writes(lines ...string) {
	p.t.Helper()
	for _, line := range lines {
		if answer, err := p.talk.Hear(p.t.Context(), []byte(line+"\n")); err != nil || answer != nil {
			p.t.Fatalf("%.200s: answer %s, error %v", line, answer, err)
		}
	}
}

// answers has the program write its last line.
func (p *program) answers(line string) (json.RawMessage, error) {
	return p.talk.Hear(p.t.Context(), []byte(line+"\n"))
}

func text(s string) io.ReadCloser { return io.NopCloser(strings.NewReader(s)) }

// The run doc.go shows is the run that happens, results in the order they are ready.
func TestARunIsAQuestionCallsAndAnAnswer(t *testing.T) {
	vendor := make(chan struct{})
	var sent protocol.Request
	e := &engine{
		send: func(_ context.Context, r protocol.Request) (protocol.Response, error) {
			<-vendor
			sent = r
			return protocol.Response{Status: 200, Body: text(`["ada"]`), Header: http.Header{
				"Content-Type": {"application/json"}, "Link": {"<a>", "<b>"}, "Set-Cookie": {"session=1"}}}, nil
		},
		read: func(_ context.Context, key string) (json.RawMessage, error) {
			return json.RawMessage(`"2026-12-01"`), nil
		},
	}
	p := begin(t, e, "{\n  \"do\": \"accounts <all>\"\n}")
	p.reads(`{"protocol":1,"question":{"do":"accounts <all>"}}`)
	p.writes(
		`{"call":1,"send":{"method":"GET","url":"https://api.example.com/v1/users","as":"company"}}`,
		`{"call":2,"read":"cursor"}`)
	p.reads(`{"result":2,"value":"2026-12-01"}`)
	close(vendor)
	p.reads(`{"result":1,"status":200,"headers":{"content-type":"application/json","link":"<a>, <b>"},"body":"[\"ada\"]"}`)
	p.writes(`{"log":"read 1 account"}`, `{"log":"slow","level":"warn"}`)
	answer, err := p.answers(`{"answer":["ada"]}`)
	if err != nil || string(answer) != `["ada"]` {
		t.Errorf("the answer is %s, %v", answer, err)
	}
	want := protocol.Request{Method: "GET", URL: "https://api.example.com/v1/users", As: "company"}
	if !reflect.DeepEqual(sent, want) {
		t.Errorf("sent %+v, want %+v", sent, want)
	}
	if got := strings.Join(e.logs, "; "); got != "INFO read 1 account; WARN slow" {
		t.Errorf("logged %q", got)
	}
}

// What the engine makes of an answer reaches the program beside it: what it means, and
// that something is not kept, which the program has to undo at the vendor.
func TestAResultSaysWhatTheEngineMakesOfTheAnswer(t *testing.T) {
	p := asked(t, &engine{send: func(context.Context, protocol.Request) (protocol.Response, error) {
		return protocol.Response{Status: 201, Outcome: "yes", Unkept: "the store is away", Body: text(`{}`)}, nil
	}})
	p.writes(`{"call":1,"send":{"method":"POST","url":"https://api.example.com/v1/tokens","as":"company","keeps":{"agent.token":"token"}}}`)
	p.reads(`{"result":1,"status":201,"outcome":"yes","unkept":"the store is away","body":"{}"}`)
}

// AN ANSWER OF NULL IS ONE, and so is a value of null: each is JSON the module meant.
func TestNullIsAValue(t *testing.T) {
	wrote := "nothing"
	e := &engine{
		read:  func(context.Context, string) (json.RawMessage, error) { return nil, nil },
		write: func(_ context.Context, _ string, v json.RawMessage) error { wrote = string(v); return nil },
	}
	p := asked(t, e)
	p.writes(`{"call":1,"read":"cursor"}`)
	p.reads(`{"result":1,"value":null}`)
	p.writes(`{"call":1,"write":{"key":"cursor","value":null}}`)
	if p.reads(`{"result":1}`); wrote != "null" {
		t.Errorf("wrote %s, want null", wrote)
	}
	p.writes(`{"call":1,"write":{"key":"cursor"}}`)
	p.reads(`{"result":1,"refused":"a write needs a value, or null to clear its key"}`)
	if answer, err := p.answers(`{"answer":null}`); err != nil || string(answer) != "null" {
		t.Errorf("the answer is %q, %v", answer, err)
	}
}

// A value that is no JSON is the engine's fault. The program is told so in a line it can
// read.
func TestAValueThatIsNoJSON(t *testing.T) {
	p := asked(t, &engine{read: func(context.Context, string) (json.RawMessage, error) { return json.RawMessage(`{`), nil }})
	p.writes(`{"call":1,"read":"cursor"}`)
	p.reads(`{"result":1,"failed":"the engine could not do this; the node's log says why"}`)
}

// ONLY WORDS MEANT FOR THE PROGRAM REACH IT. Another error's text can hold an
// address with the company's key in it.
func TestAProgramIsToldOnlyWhatItMayKnow(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"a refusal", fmt.Errorf("send: %w", protocol.Refusal("the module may not reach evil.example")),
			`{"result":1,"refused":"the module may not reach evil.example"}`},
		{"a failure", fmt.Errorf("send: %w", protocol.Failure{Why: "the vendor did not answer"}),
			`{"result":1,"failed":"the vendor did not answer"}`},
		{"a change that may have been made", fmt.Errorf("send: %w", protocol.Failure{Why: "the vendor did not answer", Unsure: true}),
			`{"result":1,"failed":"the vendor did not answer","unsure":true}`},
		{"any other error", errors.New(`Get "https://api.example.com/?key=SECRET": EOF`),
			`{"result":1,"failed":"the engine could not do this; the node's log says why"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := asked(t, &engine{
				send:  func(context.Context, protocol.Request) (protocol.Response, error) { return protocol.Response{}, c.err },
				read:  func(context.Context, string) (json.RawMessage, error) { return nil, c.err },
				write: func(context.Context, string, json.RawMessage) error { return c.err },
			})
			for _, line := range []string{
				`{"call":1,"send":{"method":"GET","url":"https://api.example.com/"}}`,
				`{"call":1,"read":"cursor"}`,
				`{"call":1,"write":{"key":"cursor","value":1}}`,
			} {
				p.writes(line)
				p.reads(c.want)
			}
		})
	}
}

// A CHARACTER IS NEVER CUT IN TWO, so a program that reads text piece by piece reads
// text, and what is no text comes as bytes.
func TestALongAnswerComesInPieces(t *testing.T) {
	for name, body := range map[string]string{
		"nothing":            "",
		"one byte short":     strings.Repeat("a", protocol.PieceBytes-1),
		"one piece":          strings.Repeat("a", protocol.PieceBytes),
		"one byte more":      strings.Repeat("a", protocol.PieceBytes+1),
		"three-byte letters": "a" + strings.Repeat("€", protocol.PieceBytes),
		"four-byte letters":  "abc" + strings.Repeat("😀", protocol.PieceBytes),
		"no text":            strings.Repeat("\xff\x00", protocol.PieceBytes),
	} {
		t.Run(name, func(t *testing.T) {
			p := asked(t, &engine{send: func(context.Context, protocol.Request) (protocol.Response, error) {
				return protocol.Response{Status: 200, Body: text(body)}, nil
			}})
			p.writes(`{"call":1,"send":{"method":"GET","url":"https://api.example.com/"}}`)
			var got []byte
			for pieces := 0; ; pieces++ {
				var r struct {
					Body  string
					Bytes []byte
					More  bool
				}
				if err := json.Unmarshal([]byte(p.line()), &r); err != nil {
					t.Fatal(err)
				}
				if len(r.Body)+len(r.Bytes) > protocol.PieceBytes {
					t.Fatalf("a piece of %d bytes", len(r.Body)+len(r.Bytes))
				}
				if utf8.ValidString(body) != (r.Bytes == nil) {
					t.Fatalf("piece %d came as text %v, and the answer is text %v", pieces, r.Bytes == nil, !utf8.ValidString(body))
				}
				if got = append(append(got, r.Body...), r.Bytes...); !r.More {
					break
				}
				p.writes(`{"call":2,"more":1}`)
			}
			if string(got) != body {
				t.Errorf("read %d bytes, want the %d sent", len(got), len(body))
			}
			// Its number is free again.
			p.writes(`{"call":1,"send":{"method":"GET","url":"https://api.example.com/"}}`)
		})
	}
}

func TestAnAnswerThatBreaksOffIsAFailure(t *testing.T) {
	closed := make(chan struct{})
	p := asked(t, &engine{send: func(context.Context, protocol.Request) (protocol.Response, error) {
		return protocol.Response{Status: 200, Body: &watched{
			Reader: io.MultiReader(strings.NewReader(strings.Repeat("a", protocol.PieceBytes+1)), broken{}), closed: closed}}, nil
	}})
	p.writes(`{"call":1,"send":{"method":"GET","url":"https://api.example.com/"}}`)
	if line := p.line(); !strings.HasSuffix(line, `"more":true}`) {
		t.Fatalf("the first piece says no more is to come: %.80s", line)
	}
	p.writes(`{"call":2,"more":1}`)
	p.reads(`{"result":2,"failed":"the vendor's answer broke off before its end"}`)
	<-closed
}

type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

// watched is an answer that tells when it is closed.
type watched struct {
	io.Reader
	closed chan struct{}
}

func (w *watched) Close() error { close(w.closed); return nil }

// A program that keeps to none of it is told what it did, in the words of whoever
// has to put it right.
func TestWhatBreaksTheProtocol(t *testing.T) {
	const send = `"send":{"method":"GET","url":"https://api.example.com/"}`
	for _, c := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"a print", []string{`hello`}, `it wrote "hello" to standard output, which holds lines of the protocol and nothing else`},
		{"an empty line", []string{``}, `it wrote ""`},
		{"a key it does not have", []string{`{"call":1,"seal":"x"}`}, `unknown`},
		{"a key a request does not have", []string{`{"call":1,"send":{"method":"GET","url":"https://a.example","token":"x"}}`}, `unknown`},
		{"a key twice", []string{`{"log":"a","log":"b"}`}, `duplicate`},
		{"another case", []string{`{"Log":"a"}`}, `unknown`},
		{"nothing", []string{`{}`}, `says 0 things`},
		{"two things", []string{`{"call":1,"read":"a","log":"b"}`}, `says 2 things`},
		{"a send with no number", []string{`{` + send + `}`}, `have a call number`},
		{"a log with one", []string{`{"call":1,"log":"a"}`}, `have a call number`},
		{"a level with no log", []string{`{"close":1,"level":"warn"}`}, `only a log line has a level`},
		{"a level there is not", []string{`{"log":"a","level":"loud"}`}, `"loud" is no level`},
		{"a number used twice", []string{`{"call":1,` + send + `}`, `{"call":1,"read":"a"}`}, `used call number 1 again`},
		{"more of nothing", []string{`{"call":1,"more":7}`}, `more of call 7, which has no more to give`},
		{"more before the first", []string{`{"call":1,` + send + `}`, `{"call":2,"more":1}`}, `more of call 1, which has no more to give`},
		{"closing a read", []string{`{"call":1,"read":"a"}`, `{"close":1}`}, `closed call 1, which is no open request`},
		{"closing twice", []string{`{"call":1,` + send + `}`, `{"close":1}`, `{"close":1}`}, `closed call 1, which is no open request`},
		{"answering too early", []string{`{"call":1,` + send + `}`, `{"answer":1}`}, `the results of 1 of its calls unread`},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := &engine{
				send: func(ctx context.Context, _ protocol.Request) (protocol.Response, error) {
					<-ctx.Done()
					return protocol.Response{}, ctx.Err()
				},
				read: func(ctx context.Context, _ string) (json.RawMessage, error) { <-ctx.Done(); return nil, ctx.Err() },
			}
			p := asked(t, e)
			last := len(c.lines) - 1
			p.writes(c.lines[:last]...)
			answer, err := p.answers(c.lines[last])
			var got *protocol.Broken
			if answer != nil || !errors.As(err, &got) || !strings.Contains(got.How, c.want) {
				t.Errorf("answer %s, error %v, want one that says %q", answer, err, c.want)
			}
		})
	}
}

func TestAProgramSaysItHasNoAnswer(t *testing.T) {
	p := asked(t, &engine{})
	_, err := p.answers(`{"failed":"the key lacks a scope"}`)
	var failed *protocol.Failed
	if !errors.As(err, &failed) || failed.Says != "the key lacks a scope" {
		t.Errorf("the run ended with %v", err)
	}
}

// WHETHER A PROGRAM ANSWERED TOO EARLY IS ITS OWN DOING. Both results are ready here,
// and it has read for one: were a line it did not read for counted as read, the same
// program would pass at a fast vendor and break at a slow one.
func TestAResultCountsAsReadOnceTheProgramReadsForIt(t *testing.T) {
	p := asked(t, &engine{write: func(context.Context, string, json.RawMessage) error { return nil }})
	p.writes(`{"call":1,"write":{"key":"a","value":1}}`)
	<-p.ready
	p.writes(`{"call":2,"write":{"key":"b","value":1}}`)
	<-p.ready
	if got := string(p.talk.Say(1 << 20)); got != "{\"result\":1}\n" {
		t.Fatalf("one read gives %q, want one line", got)
	}
	_, err := p.answers(`{"answer":1}`)
	if err == nil || !strings.Contains(err.Error(), "the results of 1 of its calls unread") {
		t.Fatalf("a program that never read a result answered: %v", err)
	}
	p.reads(`{"result":2}`)
	if answer, err := p.answers(`{"answer":1}`); err != nil || string(answer) != "1" {
		t.Errorf("with every result read the answer is %s, %v", answer, err)
	}
}

// A request given up is cancelled, and its number is still its own until its result
// has come, so a number never means two calls.
func TestARequestIsGivenUpBeforeItsResult(t *testing.T) {
	p := asked(t, &engine{send: func(ctx context.Context, _ protocol.Request) (protocol.Response, error) {
		<-ctx.Done()
		return protocol.Response{}, ctx.Err()
	}})
	p.writes(`{"call":1,"send":{"method":"GET","url":"https://api.example.com/"}}`, `{"close":1}`)
	if _, err := p.answers(`{"call":1,"read":"a"}`); err == nil || !strings.Contains(err.Error(), "used call number 1 again") {
		t.Errorf("its number was taken by another call: %v", err)
	}
	// It gave the request up, so it may answer without having read that.
	if answer, err := p.answers(`{"answer":1}`); err != nil || string(answer) != "1" {
		t.Errorf("the answer is %s, %v", answer, err)
	}
	p.reads(`{"result":1,"failed":"it was given up before it was done"}`)
}

func TestTheRestOfAnAnswerIsGivenUp(t *testing.T) {
	closed := make(chan struct{})
	e := &engine{send: func(context.Context, protocol.Request) (protocol.Response, error) {
		return protocol.Response{Status: 200,
			Body: &watched{Reader: strings.NewReader(strings.Repeat("a", 3*protocol.PieceBytes)), closed: closed}}, nil
	}}
	p := asked(t, e)
	p.writes(`{"call":1,"send":{"method":"GET","url":"https://api.example.com/"}}`)
	p.line()
	p.writes(`{"close":1}`)
	<-closed
	closed = make(chan struct{})
	p.writes(`{"call":1,"send":{"method":"GET","url":"https://api.example.com/"}}`)
	p.line()
	// What is still open when the run ends is closed then.
	p.talk.End()
	<-closed
}

// A piece on its way when its answer is given up still comes, and is the last.
func TestAPieceOnItsWayIsTheLast(t *testing.T) {
	reads, goOn, closed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	pieces := func(n int) io.Reader { return strings.NewReader(strings.Repeat("a", n*protocol.PieceBytes)) }
	slow := readerFunc(func([]byte) (int, error) { close(reads); <-goOn; return 0, io.EOF })
	p := asked(t, &engine{send: func(context.Context, protocol.Request) (protocol.Response, error) {
		return protocol.Response{Status: 200, Body: &watched{Reader: io.MultiReader(pieces(2), slow, pieces(2)), closed: closed}}, nil
	}})
	p.writes(`{"call":1,"send":{"method":"GET","url":"https://api.example.com/"}}`)
	p.line()
	p.writes(`{"call":2,"more":1}`)
	<-reads
	p.writes(`{"close":1}`)
	close(goOn)
	if line := p.line(); !strings.HasPrefix(line, `{"result":2,"body":"aaa`) || strings.Contains(line, `"more"`) {
		t.Errorf("the piece on its way came as %.40s … %s", line, line[max(0, len(line)-20):])
	}
	<-closed
}

// Nor has a program to wait for it: a piece says nothing of what was done.
func TestAProgramAnswersWithAPieceOnItsWay(t *testing.T) {
	reads := make(chan struct{})
	p := asked(t, &engine{send: func(ctx context.Context, _ protocol.Request) (protocol.Response, error) {
		slow := readerFunc(func([]byte) (int, error) { close(reads); <-ctx.Done(); return 0, ctx.Err() })
		return protocol.Response{Status: 200, Body: io.NopCloser(io.MultiReader(
			strings.NewReader(strings.Repeat("a", protocol.PieceBytes+1)), slow))}, nil
	}})
	p.writes(`{"call":1,"send":{"method":"GET","url":"https://api.example.com/"}}`)
	p.line()
	p.writes(`{"call":2,"more":1}`)
	<-reads
	if answer, err := p.answers(`{"answer":1}`); err != nil || string(answer) != "1" {
		t.Errorf("the answer is %s, %v", answer, err)
	}
}

// A PROGRAM MAY GIVE UP WHAT IS OVER. It does so when a time of its own is up, and
// cannot know that the end of the answer is on its way to it by then.
func TestGivingUpCrossesTheEndOfAnAnswer(t *testing.T) {
	p := asked(t, &engine{send: func(context.Context, protocol.Request) (protocol.Response, error) {
		return protocol.Response{Status: 200, Body: text(strings.Repeat("a", protocol.PieceBytes+1))}, nil
	}})
	p.writes(`{"call":1,"send":{"method":"GET","url":"https://api.example.com/"}}`)
	p.line()
	p.writes(`{"call":2,"more":1}`)
	start := p.talk.Say(1)
	for len(start) == 0 {
		<-p.ready
		start = p.talk.Say(1)
	}
	p.writes(`{"close":1}`)
	if got := string(start) + p.line(); got != `{"result":2,"body":"a"}` {
		t.Errorf("the last piece came as %.80s", got)
	}
	p.writes(`{"close":1}`)
	if answer, err := p.answers(`{"answer":1}`); err != nil || string(answer) != "1" {
		t.Errorf("the answer is %s, %v", answer, err)
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// NOTHING OF A RUN OUTLIVES ITS END: a write still under way is told to stop, and End
// waits until it has.
func TestEndWaitsForWhatIsStillBeingDone(t *testing.T) {
	began, stopped := make(chan struct{}), false
	p := asked(t, &engine{write: func(ctx context.Context, _ string, _ json.RawMessage) error {
		close(began)
		<-ctx.Done()
		stopped = true
		return ctx.Err()
	}})
	p.writes(`{"call":1,"write":{"key":"a","value":1}}`)
	<-began
	if p.talk.End(); !stopped {
		t.Error("End returned while a call was still being done")
	}
	p.writes(`{"call":2,"write":{"key":"a","value":1}}`)
	if p.talk.End(); !p.talk.Owes() {
		t.Error("nothing is owed, want the result the program never read")
	}
}

// A program may have so many calls open, and what asks for more of one is not among
// them: a program with an answer to each could otherwise read the rest of none.
func TestAProgramHasSoManyCallsOpen(t *testing.T) {
	p := asked(t, &engine{send: func(context.Context, protocol.Request) (protocol.Response, error) {
		return protocol.Response{Status: 200, Body: text(strings.Repeat("a", protocol.PieceBytes+1))}, nil
	}})
	for n := range protocol.MaxOpen {
		p.writes(fmt.Sprintf(`{"call":%d,"send":{"method":"GET","url":"https://api.example.com/"}}`, n))
	}
	for range protocol.MaxOpen {
		p.line()
	}
	_, err := p.answers(`{"call":99,"read":"a"}`)
	if err == nil || !strings.Contains(err.Error(), "more than 32 calls open") {
		t.Errorf("a call past the bound: %v", err)
	}
	for n := range protocol.MaxOpen {
		p.writes(fmt.Sprintf(`{"call":%d,"more":%d}`, 100+n, n))
	}
	for range protocol.MaxOpen {
		p.line()
	}
	p.writes(`{"call":1,"send":{"method":"GET","url":"https://api.example.com/"}}`)
}

// WHAT THE ENGINE HOLDS FOR A PROGRAM HAS AN END, whichever way it is reached.
func TestWhatAProgramWritesIsBounded(t *testing.T) {
	block := func(ctx context.Context, _ string, _ json.RawMessage) error { <-ctx.Done(); return ctx.Err() }
	t.Run("a line without an end", func(t *testing.T) {
		p := asked(t, &engine{})
		chunk := bytes.Repeat([]byte("a"), 64<<10)
		for n := 0; ; n += len(chunk) {
			if _, err := p.talk.Hear(t.Context(), chunk); err != nil {
				if n != protocol.MaxLine || !strings.Contains(err.Error(), "a line of more than 4 MiB") {
					t.Errorf("after %d bytes: %v", n, err)
				}
				return
			}
			if n > protocol.MaxLine {
				t.Fatalf("%d bytes are held", n)
			}
		}
	})
	t.Run("calls together", func(t *testing.T) {
		p := asked(t, &engine{write: block})
		value := strings.Repeat("a", 1<<20)
		for n := 0; ; n++ {
			_, err := p.answers(fmt.Sprintf(`{"call":%d,"write":{"key":"a","value":%q}}`, n, value))
			if err != nil {
				if n != 3 || !strings.Contains(err.Error(), "come to more than 4 MiB") {
					t.Errorf("after %d calls of 1 MiB: %v", n, err)
				}
				return
			}
		}
	})
	t.Run("the log", func(t *testing.T) {
		e := &engine{}
		p := asked(t, e)
		for range 500 {
			p.writes(`{"log":"` + strings.Repeat("a", 4<<10) + `"}`)
		}
		if len(e.logs) != 201 || !strings.Contains(e.logs[200], "the rest are left out") {
			t.Errorf("%d lines, the last %q", len(e.logs), e.logs[len(e.logs)-1])
		}
		if n := len(e.logs[0]); n > 2100 {
			t.Errorf("a line of %d bytes", n)
		}
	})
}

// One rule makes a file a whole body and a part of a form, and it is sent whole.
func TestTheBodyIsAListOfPieces(t *testing.T) {
	var sent protocol.Request
	e := &engine{send: func(_ context.Context, r protocol.Request) (protocol.Response, error) {
		sent = r
		return protocol.Response{Status: 204}, nil
	}}
	p := asked(t, e)
	p.writes(`{"call":1,"send":{"method":"POST","url":"https://api.example.com/","headers":{"a":"b"},` +
		`"agent":"ada","keeps":{"agent.token":"data.key"},"body":["text",{"bytes":"3q2+7w=="},{"file":"args.image"},{"from":"edit.id"},` +
		`{"secret":"company.signing_secret","in":"form"}]}}`)
	p.reads(`{"result":1,"status":204}`)
	want := protocol.Request{Method: "POST", URL: "https://api.example.com/",
		Agent: "ada", Headers: map[string]string{"a": "b"}, Keeps: map[string]string{"agent.token": "data.key"},
		Body: []protocol.Piece{{Text: "text"}, {Bytes: []byte{0xde, 0xad, 0xbe, 0xef}},
			{File: "args.image"}, {From: "edit.id"},
			{Secret: &protocol.Secret{Place: "company.signing_secret", In: protocol.InForm}}}}
	if !reflect.DeepEqual(sent, want) {
		t.Errorf("sent %+v\nwant %+v", sent, want)
	}
	for piece, says := range map[string]string{
		`{}`:                                  "a piece of a body is text, bytes, a file, a secret or from",
		`{"bytes":"","file":"a"}`:             "a piece of a body is text, bytes, a file, a secret or from",
		`{"secret":"company.key"}`:            "says what it is written in",
		`{"secret":"","in":"json"}`:           "a secret needs its name",
		`{"secret":"company.key","in":"xml"}`: "says what it is written in",
		`{"file":"a","in":"json"}`:            "in belongs to a secret",
		`{"file":""}`:                         "a file needs its name",
		`{"file":"a","of":1}`:                 "unknown",
		`{"file":"a","from":"edit.id"}`:       "a piece of a body is text, bytes, a file, a secret or from",
		`{"from":""}`:                         "from needs the name of what brings it",
		`{"from":"edit.id","in":"json"}`:      "in belongs to a secret",
		`7`:                                   "number",
		`{"bytes":"not base64 at all!"}`:      "base64",
	} {
		_, err := asked(t, e).answers(`{"call":1,"send":{"method":"POST","url":"https://api.example.com/","body":[` + piece + `]}}`)
		if err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("%s: %v, want one that says %q", piece, err, says)
		}
	}
}

// AN ADDRESS IS ONE TEXT, OR TEXTS WITH IDS BETWEEN THEM, and nothing else goes into one.
func TestAnAddressIsATextOrPieces(t *testing.T) {
	for said, want := range map[string]protocol.Address{
		`"https://a.example/v1"`:                 {{Text: "https://a.example/v1"}},
		`["https://a.example/",{"from":"a.id"}]`: {{Text: "https://a.example/"}, {From: "a.id"}},
		`[]`:                                     {},
	} {
		var got protocol.Address
		if err := jsonv2.Unmarshal([]byte(said), &got); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s is read as %+v, %v", said, got, err)
		}
	}
	for _, said := range []string{`[{"bytes":"3q2+7w=="}]`, `[{"file":"args.image"}]`, `[{"secret":"company.key","in":"form"}]`, `7`} {
		var got protocol.Address
		if err := jsonv2.Unmarshal([]byte(said), &got); err == nil {
			t.Errorf("%s is read as %+v", said, got)
		}
	}
}

// What the engine never does is refused as that, and nothing is sent.
func TestARequestIsHeldToItsShape(t *testing.T) {
	p := asked(t, &engine{send: func(context.Context, protocol.Request) (protocol.Response, error) {
		t.Error("it was sent")
		return protocol.Response{}, nil
	}})
	for send, want := range map[string]string{
		`{"method":"get","url":"https://a.example"}`:              `a request's method is one of \"GET\", \"HEAD\", \"POST\", \"PUT\", \"PATCH\" or \"DELETE\"`,
		`{"method":"GET"}`:                                        `a request needs a url`,
		`{"method":"GET","url":"https://a.example","body":["a"]}`: `a GET has no body`,
	} {
		p.writes(`{"call":1,"send":` + send + `}`)
		p.reads(`{"result":1,"refused":"` + want + `"}`)
	}
}
