// Package mcphttp is an MCP server reached over HTTP, as a harness's stdio
// server: a program in a box reads the harness's messages from its stdin, sends
// each to the server's address with the headers the company set, and writes what
// the server says to its stdout.
//
// # Why a relay
//
// A harness that reads its servers from a person's settings file is given a
// program to start there, and what the company set for the server stands in the
// run's own file ([Server]), which goes with the run. And a harness whose own
// client drops an answer that stays away five minutes reaches a server that
// may take longer through one.
//
// # It hands messages on as they are
//
// Each side negotiates with the other: nothing here answers for the server, so
// a tool list, a server's question and a field of tomorrow's protocol pass. It
// reads of a message only what the HTTP transport needs of it: its id and
// method, the protocol version, and in the newest revision the names and
// arguments its headers repeat ([headers]).
//
// # What it does that a copy would not
//
//   - An answer that comes as a stream is read to its end, and one cut short is
//     taken up again where the server numbers its events.
//   - A server that forgot the session is given the same two first messages
//     again, and the request it refused after them. Another message is not sent
//     again: it was about the session that is gone.
//   - A cancelled call reaches the server: as the harness's own notification, sent
//     after the call it names, or in a revision without one by the call's
//     stream being closed. For a harness that stops its stdio server with a
//     call it gives up, the relay does so first ([Server.CallLimitSeconds]).
//   - A message with no answer, whatever the reason, is answered with an error
//     that says why and never with a value of the company's.
package mcphttp

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/redact"
)

const (
	// stateless is the first revision without sessions: each request states its
	// own version and repeats what it asks for in its headers.
	stateless = "2026-07-28"

	// resumes is how often in a row a stream is taken up again that brings
	// nothing new, as the Go SDK's client has it.
	resumes = 5

	// firstPause and longestPause bound the wait before a stream is taken up
	// again where the server states none.
	firstPause, longestPause = time.Second, 30 * time.Second

	// farewell bounds what a harness that is stopping waits for: its last
	// messages on their way, then the request that ends the session.
	farewell = 2 * time.Second

	// lastWords is how long a stop with a call open still reads what the harness
	// wrote before it, a cancel above all. Chosen, not measured: a waiting line is
	// read in far less, and nobody notices the stop taking longer.
	lastWords = 50 * time.Millisecond

	// refusalSize bounds how much of a refusal is read for the server's own error.
	refusalSize = 1 << 20
)

// Server is where a server is, as the run's own file has it.
type Server struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
	// CallLimitSeconds is how long a tool's call may go unanswered: it is then
	// answered with an error and cancelled at the server, whose session goes
	// on. Zero leaves the limit to the harness.
	CallLimitSeconds int64 `json:"call_limit_seconds,omitempty"`
}

// Outcome is what is known of reaching the server: the state of it, never a
// text of the server's or an address, either of which may hold a value.
type Outcome string

// The outcomes, each a phrase after the server's name. UNANSWERED IS TOLD AS A START IS SENT, and
// stands until another is: a harness that stops waiting may end the relay with no chance to say more.
const (
	Reached     Outcome = "answered"
	Unanswered  Outcome = "did not answer"
	Unreachable Outcome = "could not be reached"
	SignedOut   Outcome = "refused the sign-in"
	Refused     Outcome = "refused the session"
)

// Relay hands the messages of one harness to one server.
type Relay struct {
	server Server
	client *http.Client
	// told hears each outcome of a session's start as it comes.
	told func(Outcome)

	out struct {
		sync.Mutex
		io.Writer
	}

	mu sync.Mutex
	// at is the session requests are made in.
	at session
	// first and second are the messages the session began with, for another one.
	first, second []byte
	// renewed is closed once the session was begun again, and replaced.
	renewed chan struct{}
	// listening ends the session's standing stream, nil for none.
	listening context.CancelFunc
	// calls are the requests under way, by id.
	calls map[string]*call
	// bound is each tool's arguments the server wants as headers, by tool.
	bound map[string][]binding

	// begun is closed once the messages that begin the session are answered, for
	// every later one to go after them. [Relay.take]'s alone.
	begun chan struct{}

	// renewing is the beginning of a forgotten session under way, nil for none.
	renewing *beginning

	// under is what a message set going, which [Relay.Run] waits for, and
	// notes the messages that want no answer, let out before the session ends.
	under, notes sync.WaitGroup
}

// session is what the server gave to state of one: its id and its revision, each
// "" before there is one and for a server that keeps none.
type session struct{ id, version string }

// beginning is a session being begun again: err is how it went, once over is closed.
type beginning struct {
	over chan struct{}
	err  error
}

// call is a request under way.
type call struct {
	// sent is closed once the request is with the server, or never will be.
	sent <-chan struct{}
	// stop drops the request, and version is the revision it was made in.
	stop    context.CancelFunc
	version string
	// answered is set by whoever answers it: the server, or the relay at the limit.
	answered atomic.Bool
	// drop says that it is given up, ahead of stop: no session is begun again for
	// it, and one begun again gets it no more.
	drop context.CancelFunc
}

// New is a relay to server over client, telling told how each start of a session went.
func New(server Server, client *http.Client, told func(Outcome)) *Relay {
	c := *client
	c.CheckRedirect = redirected
	r := &Relay{server: server, client: &c, told: told, renewed: make(chan struct{}), calls: map[string]*call{},
		bound: map[string][]binding{}, begun: make(chan struct{})}
	close(r.begun)
	return r
}

// redirected follows a redirect within the server's own origin alone, as the
// engine's client does (internal/mcp): another one would get the calls'
// arguments. Without a Referer, which is the whole last address, and may hold
// a value.
func redirected(next *http.Request, before []*http.Request) error {
	if len(before) >= 10 {
		return errors.New("it redirected 10 times without an answer")
	}
	if origin(next.URL) != origin(before[0].URL) {
		return fmt.Errorf("it redirects to %s, which is not the server's address. "+
			"Set the server's url to the address it redirects to if it is the one to use",
			redact.URL((&url.URL{Scheme: next.URL.Scheme, Host: next.URL.Host}).String()))
	}
	next.Header.Del("Referer")
	return nil
}

// origin is u's scheme, host and port, the port written out.
func origin(u *url.URL) string {
	port := cmp.Or(u.Port(), map[string]string{"http": "80", "https": "443"}[u.Scheme])
	return u.Scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

// Run relays between the harness on in and out and the server until in ends or
// ctx does, then ends the session. What wants no answer still goes out, a cancel above
// all; a call under way is dropped, as a harness that speaks HTTP itself drops it.
func (r *Relay) Run(ctx context.Context, in io.Reader, out io.Writer) error {
	stopped := ctx.Done()
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer func() {
		r.end(ctx)
		cancel()
		over := make(chan struct{})
		go func() {
			r.notes.Wait()
			r.under.Wait()
			close(over)
		}()
		select {
		case <-over:
		case <-time.After(farewell): // a harness that reads no more holds a write for ever
		}
	}()
	r.out.Writer = out
	lines, failed := make(chan []byte), make(chan error, 1)
	go func() {
		read := bufio.NewReader(in)
		for {
			line, err := read.ReadBytes('\n')
			if line = bytes.TrimSpace(line); len(line) > 0 {
				select {
				case lines <- line:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				failed <- err
				return
			}
		}
	}()
	for {
		select {
		case <-stopped:
			r.last(ctx, lines)
			return nil
		case err := <-failed:
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("mcphttp: reading the harness's messages: %w", err)
		case line := <-lines:
			r.take(ctx, line)
		}
	}
}

// last takes what the harness wrote before it stopped the relay, while a call is open.
func (r *Relay) last(ctx context.Context, lines <-chan []byte) {
	for over := time.After(lastWords); ; {
		r.mu.Lock()
		open := len(r.calls) > 0
		r.mu.Unlock()
		if !open {
			return
		}
		select {
		case line := <-lines:
			r.take(ctx, line)
		case <-over:
			return
		}
	}
}

// message is what the transport reads of one.
type message struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		Meta struct {
			Version string `json:"io.modelcontextprotocol/protocolVersion"`
		} `json:"_meta"`
		RequestID json.RawMessage            `json:"requestId"`
		Name      string                     `json:"name"`
		URI       string                     `json:"uri"`
		Arguments map[string]json.RawMessage `json:"arguments"`
	} `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

// asks reports whether m wants an answer.
func (m message) asks() bool { return m.Method != "" && len(m.ID) > 0 && string(m.ID) != "null" }

// answers reports whether m is the answer to id.
func (m message) answers(id json.RawMessage) bool {
	return m.Method == "" && len(id) > 0 && (m.Result != nil || m.Error != nil) && bytes.Equal(plain(m.ID), plain(id))
}

// plain is id as one spelling, however its sender escaped it.
func plain(id json.RawMessage) []byte {
	var v any
	if json.Unmarshal(id, &v) != nil {
		return id
	}
	text, _ := json.Marshal(v) // what was JSON a line above
	return text
}

// take hands one of the harness's messages on. The two that begin a session go
// one after the other and before every later one; the rest beside those under
// way, since an answer may take as long as a tool does. IT WAITS FOR NONE of
// them: a server may leave any unanswered, and the harness's stop has to be heard.
func (r *Relay) take(ctx context.Context, line []byte) {
	var m message
	// PARAMS OF ANOTHER SHAPE leave the rest read: only the id has to be known.
	_ = json.Unmarshal(line, &m)
	begun := r.begun
	switch {
	case m.Method == "initialize":
		over := make(chan struct{})
		r.begun = over
		r.under.Go(func() {
			defer close(over)
			if !came(ctx, begun) {
				return
			}
			r.mu.Lock()
			r.first, r.second, r.at = line, nil, session{}
			r.mu.Unlock()
			r.send(ctx, line, m)
		})
	case m.Method == "notifications/initialized":
		over := make(chan struct{})
		r.begun = over
		r.notes.Go(func() {
			defer close(over)
			if !came(ctx, begun) {
				return
			}
			r.mu.Lock()
			r.second = line
			r.mu.Unlock()
			r.send(ctx, line, m)
			r.listen(ctx)
		})
	case m.Method == "notifications/cancelled":
		r.cancelled(ctx, line, m)
	case m.asks():
		r.call(ctx, line, m, begun)
	default:
		r.notes.Go(func() {
			if came(ctx, begun) {
				r.send(ctx, line, m)
			}
		})
	}
}

// came waits for what done closes at; false where ctx ended first.
func came(ctx context.Context, done <-chan struct{}) bool {
	select {
	case <-done:
		return ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}

// call sends the request m once the session has begun, on record from here on
// for [Relay.cancelled].
func (r *Relay) call(whole context.Context, line []byte, m message, begun <-chan struct{}) {
	ctx, stop := context.WithCancel(whole)
	wanted, drop := context.WithCancel(ctx)
	sent := make(chan struct{})
	written := sync.OnceFunc(func() { close(sent) })
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(httptrace.WroteRequestInfo) { written() }})
	id := string(m.ID)
	r.mu.Lock()
	c := &call{sent: sent, stop: stop, drop: drop, version: m.Params.Meta.Version}
	r.calls[id] = c
	r.mu.Unlock()
	if limit := r.server.CallLimitSeconds; limit > 0 && m.Method == "tools/call" {
		r.under.Go(func() {
			if pause(ctx, time.Duration(limit)*time.Second) && c.answered.CompareAndSwap(false, true) {
				r.overdue(whole, c, m.ID)
			}
		})
	}
	r.under.Go(func() {
		defer stop()
		defer written()
		defer func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			if r.calls[id] == c {
				delete(r.calls, id)
			}
		}()
		if !came(ctx, begun) {
			return
		}
		r.sendFor(ctx, wanted, line, m, func(text []byte) {
			var said message
			_ = json.Unmarshal(text, &said)
			if said.answers(m.ID) && !c.answered.CompareAndSwap(false, true) {
				return // answered at the limit
			}
			r.give(text)
		})
	})
}

// overdue answers the call c, the request id, in the server's place and cancels
// it there. It says no more than that: the server may have done what it was asked.
func (r *Relay) overdue(ctx context.Context, c *call, id json.RawMessage) {
	defer c.stop()
	c.drop()
	r.refuse(id, errors.New("none came within the call's time limit, so the call was cancelled, "+
		"and the server may have done its work already"), r.give)
	select {
	case <-c.sent:
		r.giveUp(ctx, c, []byte(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":`+string(id)+
			`,"reason":"no answer within the call's limit"}}`))
	default: // the server never had it
	}
}

// cancelled hands on that the harness gave a call up.
func (r *Relay) cancelled(ctx context.Context, line []byte, m message) {
	r.mu.Lock()
	c := r.calls[string(m.Params.RequestID)]
	r.mu.Unlock()
	if c != nil {
		c.drop()
	}
	r.notes.Go(func() { r.giveUp(ctx, c, line) })
}

// giveUp sends line, the cancel of c, once c is with the server: what overtook
// it would name a call the server doesn't know. Then c's stream is closed, which
// in the revision without sessions says it alone. A nil c is one no longer under way.
func (r *Relay) giveUp(ctx context.Context, c *call, line []byte) {
	if c != nil {
		select {
		case <-c.sent:
		case <-ctx.Done():
			return
		}
		defer c.stop()
		if c.version >= stateless {
			return
		}
	}
	r.send(ctx, line, message{Method: "notifications/cancelled"})
}

// send posts line and hands on what the server says to it.
func (r *Relay) send(ctx context.Context, line []byte, m message) {
	r.sendFor(ctx, ctx, line, m, r.give)
}

// sendFor is [Relay.send] with every message for the harness handed to give.
// wanted ends once line is given up, ctx once its request is to be cut too.
//
// ONLY A REQUEST BEGINS A FORGOTTEN SESSION AGAIN: somebody waits for it and gives
// it up, which ends a beginning the server never answers, and any other message
// was about the session that is gone.
func (r *Relay) sendFor(ctx, wanted context.Context, line []byte, m message, give func([]byte)) {
	r.mu.Lock()
	was := r.at.id
	r.mu.Unlock()
	starts := m.Method == "initialize" || m.Method == "server/discover"
	if starts {
		r.told(Unanswered)
	}
	err := r.post(ctx, line, m, give)
	if errors.Is(err, errForgotten) && m.asks() {
		if err = r.renew(wanted, was); err == nil && wanted.Err() == nil {
			err = r.post(ctx, line, m, give)
		}
	}
	if starts && !errors.Is(err, context.Canceled) {
		r.tell(err)
	}
	if wanted.Err() != nil {
		return // given up, or the relay is ending: nobody waits
	}
	var refused refusal
	if err != nil && m.asks() && (!errors.As(err, &refused) || !refused.given) {
		r.refuse(m.ID, err, give)
	}
}

// tell says how the start of a session went. A server that knows no
// `server/discover` refuses it, and what is told of the `initialize` after it takes that one's place.
func (r *Relay) tell(err error) {
	outcome := Reached
	var refused refusal
	switch {
	case err == nil:
	case !errors.As(err, &refused):
		outcome = Unreachable
	case refused.status == http.StatusUnauthorized || refused.status == http.StatusForbidden:
		outcome = SignedOut
	default:
		outcome = Refused
	}
	r.told(outcome)
}

// noAnswer is JSON-RPC's internal error, the code of a request the relay answers
// itself. None of the protocol's own: Kimi Code takes a -32000 for a closed
// connection and ends its stdio server over it (measured on 2.11.1).
const noAnswer = -32603

// refuse gives the request id why it got no answer.
func (r *Relay) refuse(id json.RawMessage, err error, give func([]byte)) {
	why, _ := json.Marshal("the MCP server gave no answer: " + r.withheld(err))
	give([]byte(`{"jsonrpc":"2.0","id":` + string(id) + `,"error":{"code":` + strconv.Itoa(noAnswer) + `,"message":` + string(why) + `}}`))
}

// withheld is err without the address and what the company's headers hold.
func (r *Relay) withheld(err error) string {
	var u *url.Error
	if errors.As(err, &u) {
		err = u.Err
	}
	text := redact.Withhold(err.Error(), "the server's address", r.server.URL)
	for name, value := range r.server.Headers {
		text = redact.Withhold(text, "the header "+name, value)
	}
	return text
}

// give writes one message to the harness, on a line of its own.
func (r *Relay) give(text []byte) {
	var line bytes.Buffer
	if json.Compact(&line, text) != nil {
		return // no message, so nothing the harness could read
	}
	line.WriteByte('\n')
	r.out.Lock()
	defer r.out.Unlock()
	_, _ = r.out.Write(line.Bytes()) // a harness that is gone is told by its stdin's end
}

// renew begins the session again that the server forgot, with the two messages
// it began with, whose answer the harness has already. was is the forgotten one:
// another request may have begun it again meanwhile. THE NEW ONE COUNTS ONCE THE
// SERVER HAS BOTH: cut before that, the next request finds the old one forgotten
// and begins again, where a server may refuse all in a session half begun.
//
// IT ENDS WITH ctx, the request it is for, and within [handshake] where nobody
// gives that up. THE REQUESTS THAT WAITED FOR IT SHARE HOW IT WENT, so that a server which answers none keeps
// them no longer than one; only where it was given up does the next of them begin its own.
func (r *Relay) renew(ctx context.Context, was string) error {
	for {
		r.mu.Lock()
		if r.at.id != was || r.first == nil {
			r.mu.Unlock()
			return nil
		}
		under := r.renewing
		if under == nil {
			under = &beginning{over: make(chan struct{})}
			r.renewing = under
			first, second := r.first, r.second
			r.mu.Unlock()
			err := r.beginAgain(ctx, was, first, second)
			r.mu.Lock()
			under.err, r.renewing = err, nil
			r.mu.Unlock()
			close(under.over)
			return err
		}
		r.mu.Unlock()
		if !came(ctx, under.over) {
			return ctx.Err()
		}
		if !errors.Is(under.err, context.Canceled) {
			return under.err
		}
	}
}

// beginAgain is [Relay.renew]'s one beginning, with the messages first and second.
func (r *Relay) beginAgain(ctx context.Context, was string, first, second []byte) error {
	ctx, cancel := context.WithTimeoutCause(ctx, handshake, errUnbegun)
	defer cancel()
	var next session
	for _, line := range [][]byte{first, second} {
		if line == nil {
			continue
		}
		var m message
		_ = json.Unmarshal(line, &m)
		if err := r.postIn(ctx, &next, line, m, func([]byte) {}); err != nil {
			if errors.Is(context.Cause(ctx), errUnbegun) {
				return errUnbegun
			}
			var no refusal
			if errors.As(err, &no) { // told to nobody here, so the call it is for still needs its answer
				return unrenewed{refusal{status: no.status}}
			}
			return err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.at.id == was { // the harness may have begun one of its own
		r.at = next
		close(r.renewed)
		r.renewed = make(chan struct{})
	}
	return nil
}

// refusal is a server's no to a request, by its HTTP status; given where the
// server said why in a message of its own, which the harness has.
type refusal struct {
	status int
	given  bool
}

func (e refusal) Error() string {
	return "it answered " + strings.TrimSpace(strconv.Itoa(e.status)+" "+http.StatusText(e.status))
}

// unrenewed is a server's no to a session begun again, which the harness has not heard.
type unrenewed struct{ no refusal }

func (e unrenewed) Error() string {
	const why = "it ended the session and refused to begin another"
	if e.no.status/100 == 2 {
		return why // an error of its own under a status that says nothing of it
	}
	return why + ": " + e.no.Error()
}

// Unwrap is the refusal, for its status.
func (e unrenewed) Unwrap() error { return e.no }

// handshake is how long a session may take to begin again: what Codex and Kimi
// Code give one they begin themselves (measured on 0.180.0 and 2.11.1).
const handshake = 30 * time.Second

// errUnbegun is a session not begun again within [handshake].
var errUnbegun = errors.New("it ended the session and did not begin another in time")

// errForgotten is a server that doesn't know the session, which it answers 404.
var errForgotten = errors.New("the server ended the session")

// request is one to the server, with what the transport states of the session
// over what the company set, and what it states. m is nil for one without a message.
func (r *Relay) request(ctx context.Context, in *session, method string, line []byte, m *message) (*http.Request, session, error) {
	q, err := http.NewRequestWithContext(ctx, method, r.server.URL, bytes.NewReader(line))
	if err != nil {
		return nil, session{}, err
	}
	q.Header.Set("Accept", "text/event-stream")
	for name, value := range r.server.Headers {
		if strings.EqualFold(name, "Host") {
			q.Host = value
			continue
		}
		q.Header.Set(name, value)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	version, id := in.version, in.id
	if m != nil {
		q.Header.Set("Content-Type", "application/json")
		q.Header.Set("Accept", "application/json, text/event-stream")
		if m.Method == "initialize" {
			version, id = "", "" // what it is about to agree on
		}
		version = cmp.Or(m.Params.Meta.Version, version)
		if version >= stateless {
			r.repeat(q.Header, *m)
		}
	}
	if version != "" {
		q.Header.Set("MCP-Protocol-Version", version)
	}
	if id != "" {
		q.Header.Set("Mcp-Session-Id", id)
	}
	return q, session{id, version}, nil
}

// post sends line, the message m, and gives what comes back to give: the
// answer, and in a stream whatever the server says before it. An error is a request left unanswered.
func (r *Relay) post(ctx context.Context, line []byte, m message, give func([]byte)) error {
	return r.postIn(ctx, &r.at, line, m, give)
}

// postIn is [Relay.post] in the session in, which an `initialize` fills.
func (r *Relay) postIn(ctx context.Context, in *session, line []byte, m message, give func([]byte)) error {
	q, of, err := r.request(ctx, in, http.MethodPost, line, &m)
	if err != nil {
		return err
	}
	a, err := r.client.Do(q)
	if err != nil {
		return err
	}
	defer func() { _ = a.Body.Close() }()
	if a.StatusCode/100 != 2 {
		return r.refused(a, m, of.id, give)
	}
	if m.Method == "initialize" {
		of.id = a.Header.Get("Mcp-Session-Id")
		r.mu.Lock()
		in.id = of.id
		r.mu.Unlock()
	}
	answered, denied := !m.asks(), false
	hear := func(text []byte) {
		for _, one := range each(text) {
			var said message
			_ = json.Unmarshal(one, &said)
			if said.Method == "" && said.Result == nil && said.Error == nil {
				continue // an empty reply to a notification, as some servers send
			}
			if said.answers(m.ID) {
				answered, denied = true, said.Error != nil
				r.learn(in, m, said)
			}
			give(one)
		}
	}
	if !streamed(a) {
		text, readErr := io.ReadAll(a.Body)
		if readErr != nil {
			return readErr
		}
		if len(bytes.TrimSpace(text)) > 0 {
			hear(text)
		}
	} else if err = r.follow(ctx, &of, a.Body, hear, func() bool { return answered }); err != nil {
		return err
	}
	switch {
	case !answered:
		return errors.New("it ended its reply without one")
	case denied && m.Method == "initialize":
		return refusal{status: a.StatusCode, given: true}
	default:
		return nil
	}
}

// refused is the server's refusal of m, whose own error for the harness, where
// it sent one, is given.
func (r *Relay) refused(a *http.Response, m message, id string, give func([]byte)) error {
	if a.StatusCode == http.StatusNotFound && id != "" {
		return errForgotten
	}
	text, _ := io.ReadAll(io.LimitReader(a.Body, refusalSize))
	var said map[string]json.RawMessage
	if m.asks() && json.Unmarshal(text, &said) == nil && len(said["error"]) > 0 && said["error"][0] == '{' {
		// AN ERROR WITHOUT AN ID, as a server sends that read none, is this request's.
		said["id"], said["jsonrpc"] = m.ID, json.RawMessage(`"2.0"`)
		if whole, err := json.Marshal(said); err == nil {
			give(whole)
			return refusal{status: a.StatusCode, given: true}
		}
	}
	return refusal{status: a.StatusCode}
}

// learn keeps what later requests in the session in have to state of said, the answer to m.
func (r *Relay) learn(in *session, m, said message) {
	switch m.Method {
	case "initialize":
		var result struct {
			Version string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(said.Result, &result)
		r.mu.Lock()
		in.version = result.Version
		r.mu.Unlock()
	case "tools/list":
		r.mu.Lock()
		bind(r.bound, said.Result)
		r.mu.Unlock()
	}
}

// listen opens the session's standing stream, on which a server says what
// belongs to no call, and keeps it open while the session lasts. A server that
// offers none is asked again only in a session begun anew.
func (r *Relay) listen(ctx context.Context) {
	ctx, stop := context.WithCancel(ctx)
	r.mu.Lock()
	if r.listening != nil {
		r.listening()
	}
	r.listening = stop
	r.mu.Unlock()
	r.under.Go(func() {
		defer stop()
		after, wait := "", time.Duration(0)
		for tries := 1; ; tries++ {
			r.mu.Lock()
			renewed := r.renewed
			r.mu.Unlock()
			opened := time.Now()
			a, err := r.get(ctx, &r.at, after)
			switch {
			case err == nil && streamed(a):
				_ = events(a.Body, func(e event) { // however it ended, it is opened again
					tries, after, wait = 0, cmp.Or(e.id, after), cmp.Or(e.retry, wait)
					for _, one := range each(e.data) {
						r.give(one)
					}
				})
				_ = a.Body.Close()
				if time.Since(opened) > longestPause {
					tries = 0 // closed for its age, as a proxy closes an idle one
				}
			case err == nil:
				_ = a.Body.Close()
				if a.StatusCode/100 == 5 {
					break
				}
				select {
				case <-renewed:
					tries, after = 0, ""
					continue
				case <-ctx.Done():
					return
				}
			}
			if !pause(ctx, cmp.Or(wait, backoff.Doubling(max(tries, 1), firstPause, longestPause))) {
				return
			}
		}
	})
}

// get asks for a stream of the session in: its standing one, or after an event the rest of the one that was in.
func (r *Relay) get(ctx context.Context, in *session, after string) (*http.Response, error) {
	q, _, err := r.request(ctx, in, http.MethodGet, nil, nil)
	if err != nil {
		return nil, err
	}
	if after != "" {
		q.Header.Set("Last-Event-ID", after)
	}
	return r.client.Do(q)
}

// end lets the harness's last messages out, then tells the server the session
// is over, where there is one.
func (r *Relay) end(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, farewell)
	defer cancel()
	out := make(chan struct{})
	go func() {
		r.notes.Wait()
		close(out)
	}()
	select {
	case <-out:
	case <-ctx.Done():
		return
	}
	q, of, err := r.request(ctx, &r.at, http.MethodDelete, nil, nil)
	if err != nil || of.id == "" {
		return
	}
	if a, err := r.client.Do(q); err == nil {
		_ = a.Body.Close()
	}
}

// pause waits d out; false where ctx ended first.
func pause(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// each is the messages text holds: itself, or the entries of a batch, which an older
// server may answer with and no stdio peer has to read.
func each(text []byte) []json.RawMessage {
	var batch []json.RawMessage
	if text = bytes.TrimSpace(text); len(text) > 0 && text[0] == '[' && json.Unmarshal(text, &batch) == nil {
		return batch
	}
	return []json.RawMessage{text}
}
