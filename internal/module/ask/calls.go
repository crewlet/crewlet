package ask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
	"github.com/crewlet/crewlet/internal/redact"
)

const (
	// maxAsks is how many things one run asks the engine for. A program uses none
	// of its own time while it waits, so nothing else ends one that asks for ever.
	// The longest pass over a vendor's accounts asks for some two hundred pages.
	maxAsks = 10_000

	// maxHeld is what the answers a run has not read yet come to together: eight
	// of the longest there are, or thirty-two of a megabyte, which is every call it
	// may have open.
	maxHeld = 32 << 20

	// sealing bounds the sealing of what an answer brought, which outlasts the run.
	sealing = 15 * time.Second
)

// calls is what one run may have the engine do.
type calls struct {
	asker *Asker
	do    Do
	may   allowed
	with  uint64 // what the company had given when the question was asked

	// known finds the secrets the engine held by then ([Asker.known]).
	known *redact.Known

	asks    atomic.Int64
	wrote   atomic.Bool // a request left that may have changed something
	heard   atomic.Bool // the vendor answered one, whatever it said
	held    held
	brought brought
	keeping sync.Mutex // held while something is sealed

	silence silence
}

var _ protocol.Calls = (*calls)(nil)

// one counts a thing the program asks for.
func (c *calls) one() error {
	if c.asks.Add(1) > maxAsks {
		return protocol.Refusal(fmt.Sprintf("this run has asked for %d things, and that is the most", maxAsks))
	}
	return nil
}

// Send sends a request of the program's, and keeps what it says the answer brings.
func (c *calls) Send(ctx context.Context, r protocol.Request) (protocol.Response, error) {
	if err := c.one(); err != nil {
		return protocol.Response{}, err
	}
	if c.may.silent {
		return protocol.Response{}, protocol.Refusal(fmt.Sprintf("%q is answered without a request: it is asked while somebody types", c.do))
	}
	passed, err := c.passed(ctx, r)
	if err != nil {
		return protocol.Response{}, err
	}
	keeps, err := c.keeps(r.Keeps, passed.Agent)
	if err != nil {
		return protocol.Response{}, err
	}
	room := &room{of: &c.held}
	passed.Writing, passed.Room = func() error { return c.writing(r.As) }, room.hold
	passed.Brought = func(place string) (string, bool) { return c.brought.of(passed.Agent, place) }
	ended := c.silence.asking(r)
	answer, err := c.asker.Sender.Pass(ctx, passed)
	ended(err)
	c.silence.answered(r, answer, err)
	no, ok := errors.AsType[*call.Error](err)
	if err == nil || ok && no.Status != 0 {
		c.heard.Store(true)
	}
	if c.may.busy != nil {
		switch {
		case ok && no.Outcome == module.Busy:
			c.may.busy.asked(no.Wait)
		case err == nil && answer.Outcome == module.Busy:
			c.may.busy.asked(answer.Wait)
		}
	}
	if err != nil {
		room.leave()
		if no := call.Unissued(err); no != nil && (!c.may.records || !call.Early(err)) {
			return protocol.Response{Status: no.Status, Header: no.Header, Outcome: string(no.Outcome),
				Body: io.NopCloser(strings.NewReader(c.withholding()(no.Body)))}, nil
		}
		return protocol.Response{}, c.told(ctx, err)
	}
	if c.may.sent != nil {
		c.may.sent.Add(1)
	}
	out := protocol.Response{Status: answer.Status, Header: answer.Header, Outcome: string(answer.Outcome)}
	if answer.Outcome == module.Yes && len(keeps) > 0 {
		out.Unkept = c.keep(ctx, keeps, answer)
	}
	withheld := c.withholding()
	for name, all := range out.Header {
		for i := range all {
			out.Header[name][i] = withheld(all[i])
		}
	}
	out.Body = &answered{Reader: strings.NewReader(withheld(answer.Body)), room: room}
	return out, nil
}

// withholding takes out of an answer every secret of the company's and of the agents the
// question is about, those among them that came since it was asked.
func (c *calls) withholding() func(string) string {
	both := []*redact.Known{c.known, c.brought.known()}
	return func(text string) string {
		for _, known := range both {
			if known.Within([]byte(text)) {
				text = known.Replace(text, call.Withheld)
			}
		}
		return text
	}
}

// answered is an answer's body, which is held until the program is done with it.
type answered struct {
	*strings.Reader
	room *room
}

func (a *answered) Close() error { a.room.leave(); return nil }

// held is what a run's answers come to that it has not read.
type held struct {
	mu    sync.Mutex
	bytes int
}

// room is one answer's part of it.
type room struct {
	of    *held
	bytes int
}

// hold makes the answer's part this many bytes, unless that is more than there is.
func (r *room) hold(bytes int) error {
	r.of.mu.Lock()
	defer r.of.mu.Unlock()
	r.of.bytes += bytes - r.bytes
	if r.bytes = bytes; r.of.bytes > maxHeld {
		return protocol.Refusal(fmt.Sprintf("the answers this run has not read come to more than %d MB: read them before asking for more",
			maxHeld>>20))
	}
	return nil
}

func (r *room) leave() { _ = r.hold(0) }

// brought is what a run's requests have brought so far, by whose it is and where it
// stands: the next one may be signed with it.
type brought struct {
	mu      sync.Mutex
	values  map[[2]string]string
	secrets []string
}

// hide has no answer show this secret from now on, whether it is kept or not.
func (b *brought) hide(secret string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.secrets = append(b.secrets, secret)
}

func (b *brought) known() *redact.Known {
	b.mu.Lock()
	defer b.mu.Unlock()
	return redact.NewKnown(b.secrets, math.MaxInt)
}

func (b *brought) of(agent, place string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if v, ok := b.values[[2]string{agent, place}]; ok {
		return v, true
	}
	v, ok := b.values[[2]string{"", place}] // the company's
	return v, ok
}

func (b *brought) add(agent, place, value string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.values == nil {
		b.values = map[[2]string]string{}
	}
	b.values[[2]string{agent, place}] = value
}

// writing is asked before a request leaves that may change something, signed as as.
func (c *calls) writing(as string) error {
	switch {
	case !c.may.writes:
		// The advice is on a change first: a write listed as a read is one that nobody is
		// asked about and nothing counts.
		return protocol.Refusal(fmt.Sprintf("the question %q only looks, and this request may change something at the app. "+
			"A change belongs in a tool that says writes: true, in the writes of a plan, or in a question that asks for one. "+
			"Only a request that changes nothing there goes under program.reads in the module's definition", c.do))
	case c.may.own && !c.asker.Sender.SignsForAgent(as):
		return protocol.Refusal(fmt.Sprintf("the question %q changes something in the agent's own name, and %q does not "+
			"sign with anything of the agent's", c.do, as))
	}
	c.wrote.Store(true)
	return nil
}

// passed is a request as the engine sends one, but for what a run adds to it.
func (c *calls) passed(ctx context.Context, r protocol.Request) (call.Passed, error) {
	agent, err := c.agent(r.Agent)
	if err != nil {
		return call.Passed{}, err
	}
	if c.may.alone && r.As != "" && !c.asker.Sender.SignsForAgent(r.As) {
		return call.Passed{}, protocol.Refusal(fmt.Sprintf("the question %q is about what this agent may see, and %q does not "+
			"sign with anything of the agent's", c.do, r.As))
	}
	header, err := headers(r.Headers)
	if err != nil {
		return call.Passed{}, err
	}
	out := call.Passed{Method: r.Method, URL: r.URL, As: r.As, Where: r.Where, Agent: agent, Header: header, Quiet: c.may.quiet}
	return out, c.body(ctx, &out, r.Body)
}

// agent is whose own credential a request is signed with where its auth takes one:
// the one it names, or the one the question is about.
func (c *calls) agent(named string) (string, error) {
	about := c.may.agents
	switch {
	case named == "" && len(about) == 1:
		return about[0], nil
	case named != "" && !slices.Contains(about, named):
		return "", protocol.Refusal(fmt.Sprintf("the question is not about an agent %q", named))
	}
	return named, nil
}

// headers are a request's. One written in two spellings is refused: which of them
// would be sent is nobody's to know.
func headers(of map[string]string) (http.Header, error) {
	out := make(http.Header, len(of))
	for name, v := range of {
		if out[http.CanonicalHeaderKey(name)] != nil {
			return nil, protocol.Refusal(fmt.Sprintf("the header %s is there twice", http.CanonicalHeaderKey(name)))
		}
		out.Set(name, v)
	}
	return out, nil
}

// body puts r's body together, but for the files in it and what an earlier request brings.
func (c *calls) body(ctx context.Context, r *call.Passed, pieces []protocol.Piece) error {
	for _, p := range pieces {
		switch {
		case p.File != "":
			f, err := c.file(p.File)
			if err != nil {
				return err
			}
			r.Files = append(r.Files, call.Placed{At: len(r.Body), File: f})
		case p.From != "":
			if !c.may.chained {
				return protocol.Refusal("what an earlier request brings stands in what a plan writes alone: the program has the answers of its own")
			}
			r.Body, r.InBody = call.Append(r.Body, r.InBody, p.From)
		case p.Secret != nil:
			told, err := c.tell(ctx, *p.Secret)
			if err != nil {
				return err
			}
			r.Body = append(r.Body, told...)
		case p.Bytes != nil:
			r.Body = append(r.Body, p.Bytes...)
		default:
			r.Body = append(r.Body, p.Text...)
		}
	}
	return nil
}

// file is the one of the call at place, for a body to hold.
func (c *calls) file(place string) (call.File, error) {
	if c.may.files == nil {
		return call.File{}, protocol.Refusal("a file is sent by what a plan writes alone, and never by the program")
	}
	for _, f := range c.may.files {
		if argsPlace+f.Place() == place {
			return f.File.File, nil
		}
	}
	return call.File{}, protocol.Refusal(fmt.Sprintf("%q is no file of this call: a body names one by its argument, such as args.image, "+
		"and one of a list by its place there, such as args.shots[0]", place))
}

// tell is a secret as a body holds it, for a vendor that has to know it.
//
// ONLY THE ONE THE ENGINE MADE FOR THAT. Where a request puts what it holds, others may
// read it again, and a key somebody typed is nobody's to see.
func (c *calls) tell(ctx context.Context, s protocol.Secret) (string, error) {
	switch only := c.may.tells.place; {
	case only == "":
		return "", protocol.Refusal(fmt.Sprintf("the question %q has no secret to write into a body", c.do))
	case s.Place != only:
		return "", protocol.Refusal(fmt.Sprintf("%q is written into no body: only %s is, which the engine made for the vendor", s.Place, only))
	}
	secret, err := c.asker.secret(ctx, c.may.tells)
	if err != nil {
		return "", err
	}
	switch {
	case secret == "":
		return "", protocol.Refusal(s.Place + " has no value yet")
	case s.In == protocol.InForm:
		return url.QueryEscape(secret), nil
	}
	quoted, err := json.Marshal(secret)
	if err != nil {
		return "", err
	}
	return string(quoted[1 : len(quoted)-1]), nil
}

// told is what the program hears of a request without an answer. What the engine
// knows no words for is logged, and told as nothing more than that.
func (c *calls) told(ctx context.Context, err error) error {
	// First, since it was sent, whatever kept its answer from here.
	if no, ok := errors.AsType[*call.Error](err); ok {
		return protocol.Failure{Why: no.Error(), Unsure: no.Unsure}
	}
	if refusal, ok := errors.AsType[protocol.Refusal](err); ok {
		return refusal
	}
	if no, ok := errors.AsType[*call.Unsent](err); ok {
		return protocol.Refusal(no.Why)
	}
	if missing, ok := errors.AsType[*module.Missing](err); ok {
		return protocol.Refusal(missing.Error() + " yet, and the request can't be signed without it")
	}
	if ctx.Err() == nil {
		log.WarnContext(ctx, "module_program_call_failed", "connection", c.asker.Connection, "do", c.do, "error", c.may.quiet(err.Error()))
	}
	return err
}

// bringing is one value a request is to bring.
type bringing struct {
	place, name string
	agent       string
	secret      bool
	from        module.Path
}

// keeps reads what a request is to keep, and refuses it before anything is sent.
func (c *calls) keeps(of map[string]string, agent string) ([]bringing, error) {
	if len(of) > 0 && c.may.keep == nil {
		return nil, protocol.Refusal(fmt.Sprintf("the question %q keeps nothing", c.do))
	}
	out := make([]bringing, 0, len(of))
	for _, place := range slices.Sorted(maps.Keys(of)) {
		half, name, _ := strings.Cut(place, ".")
		_, value := c.asker.Definition.Find(place)
		if value == nil || value.Name != name || value.By != module.ByProgram || half == "base" {
			return nil, protocol.Refusal(fmt.Sprintf("%q is no value the program brings: write by: %s where the definition keeps it",
				place, module.ByProgram))
		}
		b := bringing{place: place, name: name, secret: value.Secret}
		if half == "agent" {
			if agent == "" {
				return nil, protocol.Refusal(fmt.Sprintf("%q is an agent's own, and the request names no agent", place))
			}
			b.agent = agent
		}
		from, err := module.ParsePath(of[place])
		if err != nil {
			return nil, protocol.Refusal(fmt.Sprintf("%q is no path into an answer: it %s", of[place], err))
		}
		b.from = from
		out = append(out, b)
	}
	return out, nil
}

// keep seals what the answer brings. unkept says why something is not sealed.
//
// THE CREDENTIAL EXISTS BY NOW, whatever happens to the run, so the sealing lasts
// past it.
func (c *calls) keep(ctx context.Context, keeps []bringing, answer *call.Answer) (unkept string) {
	c.keeping.Lock()
	defer c.keeping.Unlock()
	ctx = context.WithoutCancel(ctx)
	var over error
	if c.may.stands != nil {
		over = c.may.stands(ctx) // BEFORE THE SEALING'S TIME BEGINS: it may have to wait for its answer
	}
	ctx, cancel := context.WithTimeout(ctx, sealing)
	defer cancel()
	doc := module.Doc{Header: answer.Doc.Header, Body: module.DecodeAnswer(answer.Body)}
	fail := func(format string, args ...any) {
		if unkept == "" {
			unkept = fmt.Sprintf(format, args...)
		}
	}
	for _, b := range keeps {
		value, _ := b.from.First(doc)
		if value == "" {
			fail("the answer has nothing at %s, where %s should be", b.from, b.place)
			continue
		}
		if b.secret {
			c.brought.hide(value)
		}
		if unkept != "" {
			continue // all of them, or it is undone
		}
		err := over
		if err == nil {
			err = c.may.keep(ctx, b.agent, b.name, value)
		}
		if err != nil {
			log.WarnContext(ctx, "module_program_value_not_kept", "connection", c.asker.Connection, "do", c.do,
				"value", b.place, "agent", b.agent, "error", err)
			fail("the engine could not seal %s", b.place)
			continue
		}
		c.brought.add(b.agent, b.place, value)
	}
	return unkept
}

// Read is a value the program had the engine remember.
func (c *calls) Read(_ context.Context, key string) (json.RawMessage, error) {
	if err := c.one(); err != nil {
		return nil, err
	}
	return c.asker.state.read(c.with, key), nil
}

// Write has the engine remember one.
func (c *calls) Write(_ context.Context, key string, value json.RawMessage) error {
	if err := c.one(); err != nil {
		return err
	}
	return c.asker.state.write(c.with, key, value)
}

// Log takes a line of the program's, whose words are its own at any level: the
// node's log has them where it is asked for everything.
func (c *calls) Log(ctx context.Context, level slog.Level, line string) {
	log.DebugContext(ctx, "module_program_said", "connection", c.asker.Connection, "do", c.do,
		"program_level", level.String(), "line", c.may.quiet(line))
}
