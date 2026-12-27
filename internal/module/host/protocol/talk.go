package protocol

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/plainjson"
	"github.com/crewlet/crewlet/internal/textcut"
)

// Version is the protocol's version, which the first line of a run names.
const Version = 1

// The bounds of one run. What the engine holds for a program is at most a line it
// has not ended, the calls it has open and a piece of each of their answers:
// 4 + 4 + 32 * 64 KiB, so 10 MiB, and a little more where a piece is JSON, whose
// quotes are written with a backslash each.
const (
	// MaxOpen is how many calls a program has open at once, those that ask for
	// `more` of one aside. Four times the eight agents a reconcile pass asks a
	// vendor about at once (internal/provision).
	MaxOpen = 32

	// MaxLine is the longest line a program writes, and the most its calls
	// without a result come to together. Ten thousand accounts of a name, an id
	// and a few scopes each are 3 MB, and what is larger is a file.
	MaxLine = 4 << 20

	// PieceBytes is the most of an answer's body one line holds.
	PieceBytes = 64 << 10

	// maxLogs and maxLog bound what one run adds to the node's log: enough to
	// follow a pass over a hundred agents, a sentence or a short trace each.
	maxLogs = 200
	maxLog  = 2 << 10

	// maxWords bounds the sentence a program gives for having no answer.
	maxWords = 2 << 10
)

// Failed is a program that said it has no answer.
type Failed struct {
	Says string `untrusted:"fence"`
}

func (f *Failed) Error() string { return "the program says: " + f.Says }

// Broken is a program that did not keep to the protocol. How may quote it.
type Broken struct {
	How string `untrusted:"fence"`
}

func (b *Broken) Error() string { return "the program broke the protocol: " + b.How }

func broken(format string, args ...any) error { return &Broken{How: fmt.Sprintf(format, args...)} }

// Talk is the engine's side of one run: what the program asked for and is owed, and
// what it reads next.
//
// Whoever runs the program drives it, and nothing here waits for the program: what
// it writes goes in through [Talk.Hear], what it reads comes out of [Talk.Say].
type Talk struct {
	calls Calls
	ready func()

	// line is a line whose end has not come yet, and logs how many lines the
	// program has logged. Both are Hear's alone.
	line []byte
	logs int

	// running is what End waits for: Hear, and every call being answered.
	running sync.WaitGroup

	mu    sync.Mutex
	ended bool
	open  map[uint64]*call
	owed  int // calls being answered
	held  int // the bytes of their lines
	asks  int // calls open that count against MaxOpen
	next  []line
}

// line is one the program has not read whole yet.
type line struct {
	text []byte

	// read is told once it has, with t.mu held.
	read func()
}

// call is one the program has open.
type call struct {
	cancel context.CancelFunc

	// request is whether it is a send, which alone can be closed and asked for
	// more, and more whether it is what asks for more of one.
	request, more bool

	// closed is whether the program gave it up.
	closed bool

	// told is whether the program has read its result.
	told bool

	// answer is what is left of a request's, once its result has said `more`,
	// and reading whether its next piece is being read.
	answer  *body
	reading bool
}

// Begin is a run that asks question. Ready is called each time there is something
// new to [Talk.Say], from any goroutine and with no lock of the Talk's held.
func Begin(question json.RawMessage, calls Calls, ready func()) (*Talk, error) {
	first, err := plainjson.Marshal(struct {
		Protocol int             `json:"protocol"`
		Question json.RawMessage `json:"question"`
	}{Version, question}, "")
	if err != nil {
		return nil, fmt.Errorf("the question is no JSON: %w", err)
	}
	return &Talk{calls: calls, ready: ready, open: map[uint64]*call{},
		next: []line{{text: append(first, '\n')}}}, nil
}

// Say is what the program reads next: most bytes of it at the most, nothing where
// there is nothing for it yet, and NEVER MORE THAN ONE LINE. So a program has read a
// result when it has read for it, and not when its line happened to be ready beside
// another: whether a program answered too early is then its own doing on every run,
// and not the vendor's speed.
func (t *Talk) Say(most int) []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.next) == 0 {
		return nil
	}
	first := &t.next[0]
	n := min(most, len(first.text))
	out := first.text[:n:n]
	if first.text = first.text[n:]; len(first.text) == 0 {
		if first.read != nil {
			first.read()
		}
		t.next = append([]line(nil), t.next[1:]...)
	}
	return out
}

// Owes is whether anything is still to come for the program to read. One that reads
// where nothing is would read forever.
func (t *Talk) Owes() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.owed > 0 || len(t.next) > 0
}

// Hear takes what the program wrote and acts on each whole line of it. The answer
// is not nil once the program has given it, and an error is a [Failed] or a
// [Broken]. Either ends the run, and nothing is to be heard after it. What the
// program asked for is done under ctx.
func (t *Talk) Hear(ctx context.Context, wrote []byte) (answer json.RawMessage, err error) {
	t.mu.Lock()
	if t.ended {
		t.mu.Unlock()
		return nil, nil
	}
	t.running.Add(1)
	t.mu.Unlock()
	defer t.running.Done()
	for len(wrote) > 0 {
		part, rest, whole := bytes.Cut(wrote, []byte("\n"))
		if len(t.line)+len(part) > MaxLine {
			return nil, broken("a line of more than %d MiB", MaxLine>>20)
		}
		if wrote = rest; !whole {
			t.line = append(t.line, part...)
			break
		}
		if len(t.line) > 0 {
			part = append(t.line, part...)
			t.line = nil
		}
		if answer, err = t.act(ctx, part); answer != nil || err != nil {
			return answer, err
		}
	}
	return nil, nil
}

// End ends the run on the engine's side: what is still being done for the program is
// cancelled and waited for, and what is left of an answer is closed. NOTHING OF A
// RUN OUTLIVES IT, so whoever reads next what the program did finds all of it.
func (t *Talk) End() {
	t.mu.Lock()
	t.ended = true
	for _, c := range t.open {
		c.cancel()
	}
	t.mu.Unlock()
	t.running.Wait()
	for _, c := range t.open {
		c.drop()
	}
}

// drop closes what is left of the call's answer.
func (c *call) drop() {
	if c.answer != nil {
		_ = c.answer.from.Close()
		c.answer = nil
	}
}

// said is one line of a program's.
type said struct {
	Call  *uint64  `json:"call"`
	Send  *Request `json:"send"`
	More  *uint64  `json:"more"`
	Read  *string  `json:"read"`
	Write *struct {
		Key   string          `json:"key"`
		Value json.RawMessage `json:"value"`
	} `json:"write"`

	Close *uint64 `json:"close"`

	Log   *string `json:"log"`
	Level *string `json:"level"`

	Answer json.RawMessage `json:"answer"`
	Failed *string         `json:"failed"`
}

// result is the line a call is answered with.
type result struct {
	Result  uint64            `json:"result"`
	Status  int               `json:"status,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Outcome string            `json:"outcome,omitempty"`
	Unkept  string            `json:"unkept,omitempty"`
	Body    string            `json:"body,omitempty"`
	Bytes   []byte            `json:"bytes,omitempty"`
	More    bool              `json:"more,omitempty"`
	Value   json.RawMessage   `json:"value,omitempty"`
	Refused string            `json:"refused,omitempty"`
	Failed  string            `json:"failed,omitempty"`
	Unsure  bool              `json:"unsure,omitempty"`
}

// act does what one line says. It returns the answer where that is one.
func (t *Talk) act(ctx context.Context, text []byte) (json.RawMessage, error) {
	var s said
	if err := jsonv2.Unmarshal(text, &s, jsonv2.RejectUnknownMembers(true)); err != nil {
		return nil, broken("it wrote %s to standard output, which holds lines of the protocol and nothing else: %v",
			quoted(text), err)
	}
	asks := count(s.Send != nil, s.More != nil, s.Read != nil, s.Write != nil)
	says := count(s.Close != nil, s.Log != nil, s.Answer != nil, s.Failed != nil)
	switch {
	case asks+says != 1:
		return nil, broken("%s says %d things, and a line says one", quoted(text), asks+says)
	case (asks == 1) != (s.Call != nil):
		return nil, broken("%s: a send, a more, a read and a write have a call number, and nothing else has", quoted(text))
	case s.Level != nil && s.Log == nil:
		return nil, broken("%s: only a log line has a level", quoted(text))
	}
	switch {
	case s.Answer != nil:
		if n := t.unread(); n > 0 {
			return nil, broken("it answered with the results of %d of its calls unread", n)
		}
		return s.Answer, nil
	case s.Failed != nil:
		return nil, &Failed{Says: textcut.Within(*s.Failed, maxWords)}
	case s.Log != nil:
		return nil, t.log(ctx, *s.Log, s.Level)
	case s.Close != nil:
		return nil, t.close(*s.Close)
	case s.More != nil:
		return nil, t.more(ctx, *s.Call, *s.More)
	case s.Send != nil:
		return nil, t.ask(ctx, *s.Call, &call{request: true}, len(text), func(ctx context.Context) (result, *body) {
			return t.send(ctx, *s.Send)
		})
	}
	return nil, t.ask(ctx, *s.Call, &call{}, len(text), func(ctx context.Context) (result, *body) {
		if s.Read != nil {
			return t.read(ctx, *s.Read), nil
		}
		return t.write(ctx, s.Write.Key, s.Write.Value), nil
	})
}

func count(is ...bool) (n int) {
	for _, b := range is {
		if b {
			n++
		}
	}
	return n
}

// quoted is the start of a line, for a sentence about it.
func quoted(text []byte) string {
	return fmt.Sprintf("%q", textcut.Ellipsis(string(text), 120))
}

// unread is how many calls have a result the program has not read, those it gave up
// aside. Nor does a piece of an answer count: it says nothing of what was done.
func (t *Talk) unread() (n int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, c := range t.open {
		if !c.told && !c.closed && !c.more {
			n++
		}
	}
	return n
}

// ask opens call id, whose line was size bytes, and has do answer it: with a result,
// and with what is left of a request's answer.
func (t *Talk) ask(ctx context.Context, id uint64, c *call, size int, do func(context.Context) (result, *body)) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case t.ended:
		return nil
	case t.open[id] != nil:
		return broken("it used call number %d again before that call was over", id)
	case t.asks == MaxOpen && !c.more:
		return broken("it has more than %d calls open at once", MaxOpen)
	case t.held+size > MaxLine:
		return broken("its calls without a result come to more than %d MiB", MaxLine>>20)
	}
	ctx, c.cancel = context.WithCancel(ctx)
	t.open[id] = c
	t.owed++
	t.held += size
	if !c.more {
		t.asks++
	}
	t.running.Go(func() {
		r, rest := do(ctx)
		r.Result = id
		text, err := plainjson.Marshal(r, "")
		if err != nil { // a value of the state's that is no JSON
			text, _ = plainjson.Marshal(result{Result: id, Failed: notDone}, "")
		}
		t.mu.Lock()
		t.owed--
		t.held -= size
		c.answer = rest
		t.next = append(t.next, line{text: append(text, '\n'), read: func() {
			if c.told = true; c.closed {
				c.drop()
			}
			if c.answer == nil {
				t.over(id)
			}
		}})
		t.mu.Unlock()
		t.ready()
	})
	return nil
}

// over lets a call go, so its number is free. t.mu is held.
func (t *Talk) over(id uint64) {
	c := t.open[id]
	c.cancel()
	delete(t.open, id)
	if !c.more {
		t.asks--
	}
}

func (t *Talk) read(ctx context.Context, key string) result {
	value, err := t.calls.Read(ctx, key)
	if err != nil {
		return refusedOrFailed(ctx, err)
	}
	if value == nil {
		value = json.RawMessage("null")
	}
	return result{Value: value}
}

func (t *Talk) write(ctx context.Context, key string, value json.RawMessage) result {
	if value == nil {
		return result{Refused: "a write needs a value, or null to clear its key"}
	}
	if err := t.calls.Write(ctx, key, value); err != nil {
		return refusedOrFailed(ctx, err)
	}
	return result{}
}

func (t *Talk) send(ctx context.Context, r Request) (result, *body) {
	if err := r.check(); err != nil {
		return refusedOrFailed(ctx, err), nil
	}
	got, err := t.calls.Send(ctx, r)
	if err != nil {
		return refusedOrFailed(ctx, err), nil
	}
	out := result{Status: got.Status, Headers: headers(got.Header), Outcome: got.Outcome, Unkept: got.Unkept}
	if got.Body == nil {
		return out, nil
	}
	return (&body{from: got.Body}).into(ctx, out)
}

// more answers call id with the next piece of call of's answer.
func (t *Talk) more(ctx context.Context, id, of uint64) error {
	t.mu.Lock()
	c := t.open[of]
	if c == nil || !c.told || c.reading {
		t.mu.Unlock()
		return broken("it asked for more of call %d, which has no more to give now", of)
	}
	c.reading = true
	t.mu.Unlock()
	return t.ask(ctx, id, &call{more: true}, 0, func(ctx context.Context) (result, *body) {
		r, rest := c.answer.into(ctx, result{})
		t.mu.Lock()
		defer t.mu.Unlock()
		c.reading, c.answer = false, rest
		switch {
		case c.closed: // its number is free already
			c.drop()
			r.More = false
		case rest == nil:
			t.over(of)
		}
		return r, nil
	})
}

// close gives a request up. Its result still comes where the program has not read it
// yet, so a number never means two calls.
//
// ONE THAT IS OVER IS NO MISTAKE. A program gives up when a time of its own is up, and
// the end of the answer can be on its way to it by then.
func (t *Talk) close(id uint64) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	c := t.open[id]
	switch {
	case c == nil:
		return nil
	case !c.request, c.closed:
		return broken("it closed call %d, which is no open request", id)
	}
	c.closed = true
	c.cancel()
	if c.told {
		if !c.reading {
			c.drop()
		}
		t.over(id)
	}
	return nil
}

func (t *Talk) log(ctx context.Context, text string, level *string) error {
	at := slog.LevelInfo
	if level != nil {
		if err := at.UnmarshalText([]byte(*level)); err != nil {
			return broken("%q is no level: a line is debug, info, warn or error", *level)
		}
	}
	switch t.logs++; {
	case t.logs <= maxLogs:
		t.calls.Log(ctx, at, textcut.Within(text, maxLog))
	case t.logs == maxLogs+1:
		t.calls.Log(ctx, slog.LevelWarn, fmt.Sprintf("more than %d lines in one run: the rest are left out", maxLogs))
	}
	return nil
}

// notDone is what a program is told of an error whose words are not for it.
const notDone = "the engine could not do this; the node's log says why"

// refusedOrFailed is the result that tells a program of err.
func refusedOrFailed(ctx context.Context, err error) result {
	if refusal, ok := errors.AsType[Refusal](err); ok {
		return result{Refused: cmp.Or(string(refusal), notDone)}
	}
	failure, _ := errors.AsType[Failure](err)
	if ctx.Err() != nil {
		failure.Why = "it was given up before it was done"
	}
	return result{Failed: cmp.Or(failure.Why, notDone), Unsure: failure.Unsure}
}

// headers are an answer's as a program reads them: lower-case names, each with its
// values as one. A cookie is a credential, so it is not among them.
func headers(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for name, values := range h {
		if name = strings.ToLower(name); name != "set-cookie" {
			out[name] = strings.ToValidUTF8(strings.Join(values, ", "), "\uFFFD")
		}
	}
	return out
}

// body is what is left of a vendor's answer.
type body struct {
	from io.ReadCloser

	// rest is what was read of it past the last piece.
	rest []byte
}

// into adds the next piece to r, and returns what is left after it: nil, and the
// answer closed, where that was the last.
func (b *body) into(ctx context.Context, r result) (result, *body) {
	piece, more, err := b.piece()
	switch {
	case err != nil:
		r = refusedOrFailed(ctx, Failure{Why: "the vendor's answer broke off before its end"})
	case utf8.Valid(piece):
		r.Body = string(piece)
	default:
		r.Bytes = piece
	}
	if r.More = more; !more {
		_ = b.from.Close()
		return r, nil
	}
	return r, b
}

// piece is the body's next piece and whether there is more. A character is never cut
// in two, so text stays text piece by piece.
func (b *body) piece() (piece []byte, more bool, err error) {
	// One byte past the piece says whether there is more.
	p := make([]byte, PieceBytes+1)
	had := copy(p, b.rest)
	n, err := io.ReadFull(b.from, p[had:])
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return p[:had+n], false, nil
	case err != nil:
		return nil, false, err
	}
	end := PieceBytes
	for i := end - 1; i >= end-utf8.UTFMax; i-- {
		if utf8.RuneStart(p[i]) {
			if !utf8.FullRune(p[i:end]) {
				end = i
			}
			break
		}
	}
	b.rest = append([]byte(nil), p[end:]...)
	return p[:end], true, nil
}
