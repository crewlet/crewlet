// Package jsapitest stands between a stream's LEADER READS and the broker
// that answers them, so a case can make the broker do what a re-electing
// group and a backed-up API queue do to them: drop a read without a word, and
// answer one late.
//
// # Why at the broker, and not a seam in the reader
//
// Because what a case has to hold is that every read only a stream's leader
// answers — coordination's single-key reads, a certified listing's index and
// its certifying reads, the lease gates' stream reads, the object store's
// metadata reads, the write fence's floor read, and a consumer's info, which
// only the consumer's own leader answers — reaches the broker through
// the one hedged read in [jsprovision.ReadWith], and a seam in the reader is
// exactly the thing that would let a caller build its own. A broker that drops
// the request proves it for any reader, whatever it was built with.
//
// The one seam there is sits BELOW the hedge, for what no broker can give: a
// [jsapi.Meta] puts its pages on a client that answers requests itself, so a
// case can answer them inside a synctest bubble, where a claim about the
// clock — the bound a page was given, the instant a listing ended — is exact,
// and where no broker's reply can reach a request. Every term, bound and
// re-ask above it is the reader's own, and a case answering through it holds
// that the pages it asked about reached it; whether a read is asked again
// across a broker that drops it is proved here.
//
// # How
//
// A subject MAPPING in the account: every request on one leader read's API
// subject — [MsgGet], [StreamInfo] or [ConsumerInfo] of a stream, or one of
// the metadata leader's: [StreamNames], [ConsumerList], [ConsumerNames],
// [AccountInfo] — is
// mapped to a subject only this package listens on, so it reaches the case
// rather than JetStream: held, or never answered at all. Releasing removes the mapping, and every later
// read reaches the stream's leader again; a held read is then sent on to the
// leader with its own reply subject, which is a reply arriving late to the
// request that asked.
//
// A consumer's CREATION is held the same way ([ConsumerCreate]): the broker
// answers it only once it has found where the consumer begins, which for a
// listing of every subject's newest message means reading the stream's blocks.
// And so are a consumer's REMOVAL ([ConsumerDelete]) and its PULLS
// ([ConsumerNext]), which a cluster drops for a consumer just made as it drops
// a leader read, and ends unserved where the message loads slower than the pull
// stands ([SlowLoads]).
//
// A leader that was REPLACED and goes on answering is staged from what a member
// held at one moment ([CopyOf], [Copy.Leads]): it gives a stream's first info and
// its messages from there until the leader of today is asked.
//
// It intercepts the ACCOUNT's own API (`$JS.API.>`) of a server with no
// JetStream domain. A domain's API reaches JetStream through mappings of its
// own, which the broker consults before any added after them, so a case reads
// through [jsapi.Account] on a server it started without one.
package jsapitest

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

// MsgGet is the account API subject a read of one of stream's messages is
// asked on ([jsapi.Leader]).
func MsgGet(stream string) string { return fmt.Sprintf(server.JSApiMsgGetT, stream) }

// StreamInfo is the account API subject stream's info is asked on.
func StreamInfo(stream string) string { return fmt.Sprintf(server.JSApiStreamInfoT, stream) }

// StreamUpdate is the account API subject what stream is set to is changed on: a
// proposal only the metadata leader takes.
func StreamUpdate(stream string) string { return fmt.Sprintf(server.JSApiStreamUpdateT, stream) }

// ConsumerInfo is the account API subject the info of stream's consumer is
// asked on — which only the consumer's own leader answers, as only a stream's
// leader answers its info.
func ConsumerInfo(stream, consumer string) string {
	return fmt.Sprintf(server.JSApiConsumerInfoT, stream, consumer)
}

// StreamNames is the account API subject the stream names are listed on —
// which only the metadata leader answers ([jsapi.Meta]).
func StreamNames() string { return server.JSApiStreams }

// ConsumerList is the account API subject stream's consumers are listed on —
// which only the metadata leader answers ([jsapi.Meta]).
func ConsumerList(stream string) string { return fmt.Sprintf(server.JSApiConsumerListT, stream) }

// ConsumerNames is the account API subject the names of stream's consumers are
// listed on — which only the metadata leader answers ([jsapi.Meta]).
func ConsumerNames(stream string) string { return fmt.Sprintf(server.JSApiConsumersT, stream) }

// AccountInfo is the account API subject the account's JetStream limits are
// read on — which only the metadata leader answers.
func AccountInfo() string { return server.JSApiAccountInfo }

// ConsumerCreate is the account API subjects a consumer of stream is made on
// under a name, whatever its filter, as the client names every consumer it
// makes: answered once the consumer's leader has found where it begins.
func ConsumerCreate(stream string) string {
	return fmt.Sprintf(server.JSApiConsumerCreateT, stream) + "." + fullWildcard
}

// ConsumerDelete is the account API subjects a consumer of stream is removed
// on, whatever its name: a proposal only the metadata leader takes, which one
// that is leaving drops.
func ConsumerDelete(stream string) string {
	return fmt.Sprintf(server.JSApiConsumerDeleteT, stream, fullWildcard)
}

// ConsumerNext is the account API subjects every consumer of stream is pulled
// on, whatever its name: the request for its next messages, answered by the
// consumer's own server with deliveries to the request's reply subject.
func ConsumerNext(stream string) string {
	return fmt.Sprintf(server.JSApiRequestNextT, stream, fullWildcard)
}

// fullWildcard is the last token of a subject that stands for every subject
// with the tokens before it ([ConsumerCreate], [ConsumerDelete], [ConsumerNext]).
const fullWildcard = ">"

// heldSeq makes every interception's subject its own, so two in one process
// never hear each other's reads.
var heldSeq atomic.Uint64

// Read is one leader read the broker handed to the case rather than to the
// stream's leader.
type Read struct {
	// N is the read's place among those this interception held, from 1.
	N   int
	msg *nats.Msg
	h   *Held
	// asked is the subject the read was asked on, which [Read.Answer] sends
	// it on to: the interception's own, or one it stands for ([ConsumerCreate]).
	asked string
	// past is the subject [Read.Pass] sends it on through.
	past string
}

// Reply is the subject the reader listens on for this read's answer — what
// tells one request of a read from another.
func (r *Read) Reply() string { return r.msg.Reply }

// Answer sends the read on to the stream's leader, which answers the reply
// subject the reader is listening on — late, by however long the case held
// it. Only after [Held.Release]: before it, the broker would map the read
// straight back here.
func (r *Read) Answer() error {
	r.h.mu.Lock()
	released := r.h.released
	r.h.mu.Unlock()
	if !released {
		return fmt.Errorf("jsapitest: read %d answered while reads on %s are still held — "+
			"release them first, or the broker maps it straight back", r.N, r.h.subject)
	}
	return r.h.nc.PublishMsg(&nats.Msg{Subject: r.asked, Reply: r.msg.Reply,
		Header: r.msg.Header, Data: r.msg.Data})
}

// Subject is what the read was asked on, which for a consumer's create or
// removal names the consumer.
func (r *Read) Subject() string { return r.asked }

// Consumer is the name of the consumer a create or a removal asks for
// ([ConsumerCreate], [ConsumerDelete]).
func (r *Read) Consumer() string { return strings.Split(r.asked, ".")[5] }

// GivenUp waits until the removal of every consumer asks asked for has been asked
// for on h, which holds their stream's ([ConsumerDelete]), and answers those that
// were not before ctx ended.
func (h *Held) GivenUp(ctx context.Context, asks ...*Read) error {
	kept := map[string]struct{}{}
	for _, ask := range asks {
		kept[ask.Consumer()] = struct{}{}
	}
	for len(kept) > 0 {
		removal, err := h.Next(ctx)
		if err != nil {
			return fmt.Errorf("jsapitest: %d of %d consumers asked for were never given up, %q: %w",
				len(kept), len(asks), slices.Sorted(maps.Keys(kept)), err)
		}
		delete(kept, removal.Consumer())
	}
	return nil
}

// Request is what the read asked for, as the reader encoded it.
func (r *Read) Request() []byte { return r.msg.Data }

// Pass sends the read on to the stream's leader while the reads after it are
// still held, through a subject the broker maps onto the one it was asked on:
// it maps a message once, so this one never comes back here.
func (r *Read) Pass() error {
	return r.h.nc.PublishMsg(&nats.Msg{Subject: r.past, Reply: r.msg.Reply,
		Header: r.msg.Header, Data: r.msg.Data})
}

// OwnClock is the time by [Read.OwnCopy]'s member, which no leader's clock says.
var OwnClock = time.Unix(0, 0).UTC()

// OwnCopy answers a [StreamInfo] read as a member does from its own copy while
// its stream's group has no leader: an info that names none, by that member's
// clock ([OwnClock]), of a copy that holds nothing yet.
func (r *Read) OwnCopy() error {
	body, err := json.Marshal(server.JSApiStreamInfoResponse{
		ApiResponse: server.ApiResponse{Type: server.JSApiStreamInfoResponseType},
		StreamInfo: &server.StreamInfo{Config: server.StreamConfig{Storage: server.FileStorage},
			Cluster: &server.ClusterInfo{Name: "jsapitest"}, TimeStamp: OwnClock},
	})
	if err != nil {
		return fmt.Errorf("jsapitest: encode a member's own copy: %w", err)
	}
	return r.h.nc.Publish(r.msg.Reply, body)
}

// Unled answers a [StreamInfo] read as a member does whose stream's group has no leader and
// whose copy holds all there is: the true info, naming nobody as the leader.
func (r *Read) Unled() error {
	return r.Changed(func(info *server.StreamInfo) { info.Cluster = &server.ClusterInfo{Name: "jsapitest"} })
}

// Truth is what the stream's leader says to the read, told to the case and not to the reader.
func (r *Read) Truth() ([]byte, error) {
	reply, err := r.h.nc.RequestWithContext(r.h.done, r.past, r.msg.Data)
	if err != nil {
		return nil, fmt.Errorf("jsapitest: ask what is true: %w", err)
	}
	return reply.Data, nil
}

// Say answers the read with body, whatever is true.
func (r *Read) Say(body []byte) error { return r.h.nc.Publish(r.msg.Reply, body) }

// Changed answers a [StreamInfo] read with the true info as change leaves it.
func (r *Read) Changed(change func(*server.StreamInfo)) error {
	reply, err := r.Truth()
	if err != nil {
		return err
	}
	var resp server.JSApiStreamInfoResponse
	if err = json.Unmarshal(reply, &resp); err != nil || resp.StreamInfo == nil {
		return fmt.Errorf("jsapitest: decode the true info %q: %w", reply, err)
	}
	change(resp.StreamInfo)
	body, err := json.Marshal(resp)
	if err != nil {
		return fmt.Errorf("jsapitest: encode the info: %w", err)
	}
	return r.Say(body)
}

// Copy is what a member of a stream's group holds, cut off from the others as it was taken
// ([CopyOf]).
type Copy struct {
	srv    *server.Server
	stream string
	signIn []nats.Option
	info   server.StreamInfo
	held   []*server.StoredMsg
}

// CopyOf takes one of stream, of a few messages. signIn is [Hold]'s.
func CopyOf(t testing.TB, srv *server.Server, stream string, signIn ...nats.Option) *Copy {
	t.Helper()
	nc, err := nats.Connect("", append([]nats.Option{nats.InProcessServer(srv)}, signIn...)...)
	if err != nil {
		t.Fatalf("jsapitest: connect to copy %s: %v", stream, err)
	}
	defer nc.Close()
	asked := func(subject string, req, resp any) {
		t.Helper()
		body, err := json.Marshal(req)
		if err != nil {
			t.Fatalf("jsapitest: encode %+v: %v", req, err)
		}
		reply, err := nc.RequestWithContext(t.Context(), subject, body)
		if err == nil {
			err = json.Unmarshal(reply.Data, resp)
		}
		if err != nil {
			t.Fatalf("jsapitest: copy %s: %v", stream, err)
		}
	}
	c := &Copy{srv: srv, stream: stream, signIn: signIn}
	info := server.JSApiStreamInfoResponse{StreamInfo: &c.info}
	if asked(StreamInfo(stream), struct{}{}, &info); info.Error != nil {
		t.Fatalf("jsapitest: copy %s: %v", stream, info.Error)
	}
	for next := uint64(1); ; {
		var resp server.JSApiMsgGetResponse
		if asked(MsgGet(stream), server.JSApiMsgGetRequest{Seq: next, NextFor: fullWildcard}, &resp); resp.Message == nil {
			return c
		}
		c.held, next = append(c.held, resp.Message), resp.Message.Sequence+1
	}
}

// Leads has the copy answer whatever is asked of the stream's leader, as a leader does that was
// replaced and doesn't know. Its first info ([StreamInfo]) says that no other member was heard
// from for a minute. The leader of today answers from the second on, so only a reader that asks
// again gets to hear it. It is over as t ends.
func (c *Copy) Leads(t testing.TB) {
	t.Helper()
	var over atomic.Bool
	var answering sync.WaitGroup
	t.Cleanup(answering.Wait) // waited for once the interceptions have ended, as in OwnCopyFirst
	answered := func(subject string, old func(*Read) error) {
		h := Hold(t, c.srv, subject, c.signIn...)
		answering.Go(func() {
			for {
				r, err := h.Next(h.done)
				if err != nil {
					return
				}
				answer := old
				if over.Load() {
					answer = (*Read).Pass
				}
				if err = answer(r); err != nil && h.done.Err() == nil {
					t.Errorf("jsapitest: answer a read on %s: %v", subject, err)
				}
			}
		})
	}
	answered(StreamInfo(c.stream), func(r *Read) error {
		if r.N > 1 {
			over.Store(true)
			return r.Pass()
		}
		return r.say(c.led(r.msg.Data))
	})
	answered(MsgGet(c.stream), func(r *Read) error { return r.say(c.message(r.msg.Data)) })
}

// led is the copy's info as its member gives it that takes itself for the leader.
func (c *Copy) led(req []byte) (any, error) {
	var asked server.JSApiStreamInfoRequest
	if len(req) > 0 {
		if err := json.Unmarshal(req, &asked); err != nil {
			return nil, fmt.Errorf("decode %q: %w", req, err)
		}
	}
	info := c.info
	info.Cluster = &server.ClusterInfo{Name: "jsapitest", Leader: "replaced", Replicas: []*server.PeerInfo{
		{Name: "b", Active: time.Minute}, {Name: "c", Active: time.Minute}}}
	resp := server.JSApiStreamInfoResponse{ApiResponse: server.ApiResponse{Type: server.JSApiStreamInfoResponseType},
		StreamInfo: &info}
	if filter := asked.SubjectsFilter; filter != "" {
		info.State.Subjects = map[string]uint64{}
		for _, msg := range c.held {
			if server.SubjectMatchesFilter(msg.Subject, filter) {
				info.State.Subjects[msg.Subject]++
			}
		}
		resp.Total = len(info.State.Subjects)
	}
	return resp, nil
}

// message is what the copy holds of what req, a [MsgGet]'s, asks for.
func (c *Copy) message(req []byte) (any, error) {
	var asked server.JSApiMsgGetRequest
	if err := json.Unmarshal(req, &asked); err != nil {
		return nil, fmt.Errorf("decode %q: %w", req, err)
	}
	resp := server.JSApiMsgGetResponse{ApiResponse: server.ApiResponse{Type: server.JSApiMsgGetResponseType}}
	for _, msg := range c.held {
		switch {
		case asked.LastFor != "" && server.SubjectMatchesFilter(msg.Subject, asked.LastFor):
			resp.Message = msg
		case resp.Message != nil:
		case asked.NextFor != "" && msg.Sequence >= asked.Seq && server.SubjectMatchesFilter(msg.Subject, asked.NextFor),
			asked.NextFor == "" && asked.LastFor == "" && msg.Sequence == asked.Seq:
			resp.Message = msg
		}
	}
	if resp.Message == nil {
		resp.Error = server.NewJSNoMessageFoundError()
	}
	return resp, nil
}

// say answers the read with what, unless err kept it from being told.
func (r *Read) say(what any, err error) error {
	if err != nil {
		return err
	}
	body, err := json.Marshal(what)
	if err != nil {
		return fmt.Errorf("jsapitest: encode the answer: %w", err)
	}
	return r.h.nc.Publish(r.msg.Reply, body)
}

// UnledAll has every [StreamInfo] read asked on subject answered by [Read.Unled], until
// [Held.Release] or the case ends. signIn is [Hold]'s.
func UnledAll(t testing.TB, srv *server.Server, subject string, signIn ...nats.Option) *Held {
	t.Helper()
	return AnswerAll(t, srv, subject, (*Read).Unled, signIn...)
}

// AnswerAll has every request asked on subject answered by answer, until [Held.Release] or the
// case ends. signIn is [Hold]'s.
func AnswerAll(t testing.TB, srv *server.Server, subject string, answer func(*Read) error,
	signIn ...nats.Option) *Held {

	t.Helper()
	var answering sync.WaitGroup
	t.Cleanup(answering.Wait) // waited for once the interception has ended, as in OwnCopyFirst
	h := Hold(t, srv, subject, signIn...)
	answering.Go(func() {
		for {
			r, err := h.Next(h.done)
			if err != nil {
				return
			}
			if err = answer(r); err != nil && h.done.Err() == nil {
				t.Errorf("jsapitest: answer a read on %s: %v", subject, err)
			}
		}
	})
	return h
}

// Leaderless answers the read as a member does that knows its stream's group,
// or the metadata group, has no leader: 503, err_code 10008
// (server.NewJSClusterNotAvailError).
func (r *Read) Leaderless() error { return r.Refuse(server.NewJSClusterNotAvailError()) }

// Refuse answers the read with JetStream's own error apiErr, on the reply
// subject the reader listens on. Any time, held or released: it goes to the
// reader, not on.
func (r *Read) Refuse(apiErr *server.ApiError) error {
	body, err := json.Marshal(server.ApiResponse{Error: apiErr})
	if err != nil {
		return fmt.Errorf("jsapitest: encode the answer %q: %w", apiErr.Description, err)
	}
	return r.h.nc.Publish(r.msg.Reply, body)
}

// Held is an interception of the leader reads asked on one subject.
type Held struct {
	acc     *server.Account
	nc      *nats.Conn
	subject string
	reads   chan *Read

	// done ends with the case, and with it every goroutine this
	// interception started.
	done context.Context

	mu       sync.Mutex
	released bool
	n        int
}

// Hold maps every leader read asked on subject — one of this package's API
// subjects — by a client of srv's global account to the case, until
// [Held.Release] or the case ends.
//
// srv must have no JetStream domain — see the package doc. signIn is how the
// interception's own connection authenticates to srv, where srv requires it
// (a token, say).
func Hold(t testing.TB, srv *server.Server, subject string, signIn ...nats.Option) *Held {
	t.Helper()
	if cfg := srv.JetStreamConfig(); cfg != nil && cfg.Domain != "" {
		t.Fatalf("jsapitest: the server serves the JetStream domain %q, whose own "+
			"mappings the broker consults first — start it without one", cfg.Domain)
	}
	nc, err := nats.Connect("", append([]nats.Option{nats.InProcessServer(srv)}, signIn...)...)
	if err != nil {
		t.Fatalf("jsapitest: connect the interception: %v", err)
	}
	done, end := context.WithCancel(context.Background())
	h := &Held{
		acc:     srv.GlobalAccount(),
		nc:      nc,
		subject: subject,
		reads:   make(chan *Read, 64),
		done:    done,
	}
	n := heldSeq.Add(1)
	held, past := fmt.Sprintf("jsapitest.held.%d", n), fmt.Sprintf("jsapitest.past.%d", n)
	// A FULL WILDCARD is mapped onto one of the interception's own, since a
	// mapping keeps the tokens it stands for, and those tokens name the
	// subject each request was asked on.
	prefix, wild := strings.CutSuffix(subject, "."+fullWildcard)
	dest, through := held, past
	if wild {
		dest, through = held+"."+fullWildcard, past+"."+fullWildcard
	}
	if _, err := nc.Subscribe(dest, func(msg *nats.Msg) {
		asked, on := subject, past
		if wild {
			tokens := strings.TrimPrefix(msg.Subject, held)
			asked, on = prefix+tokens, past+tokens
		}
		h.mu.Lock()
		h.n++
		r := &Read{N: h.n, msg: msg, h: h, asked: asked, past: on}
		h.mu.Unlock()
		select {
		case h.reads <- r:
		default:
			t.Errorf("jsapitest: more than %d leader reads on %s held and not "+
				"taken by the case", cap(h.reads), subject)
		}
	}); err != nil {
		end()
		nc.Close()
		t.Fatalf("jsapitest: listen for the held reads: %v", err)
	}
	if err := nc.Flush(); err != nil {
		end()
		nc.Close()
		t.Fatalf("jsapitest: flush the interception's subscription: %v", err)
	}
	for from, to := range map[string]string{through: subject, subject: dest} {
		if err := h.acc.AddMapping(from, to); err != nil {
			end()
			nc.Close()
			t.Fatalf("jsapitest: map %s onto %s: %v", from, to, err)
		}
	}
	t.Cleanup(func() {
		end()
		h.Release()
		h.acc.RemoveMapping(through)
		nc.Close()
	})
	return h
}

// Next is the next leader read the broker held, or ctx's error.
func (h *Held) Next(ctx context.Context) (*Read, error) {
	select {
	case r := <-h.reads:
		return r, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("jsapitest: no leader read on %s was held: %w", h.subject, ctx.Err())
	}
}

// Release removes the interception: every leader read sent after it reaches
// the stream's leader, and a read held before it may be [Read.Answer]ed.
func (h *Held) Release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.released {
		return
	}
	h.released = true
	h.acc.RemoveMapping(h.subject)
}

// Count is how many leader reads the broker has held so far.
func (h *Held) Count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n
}

// Fence is how many leader reads the broker held, and the case had not yet
// taken, among those nc sent before Fence was called — every one of them,
// however late the broker hands it over, which [Held.Count] read straight
// after the read that sent them cannot promise.
//
// A FENCE, through the reads' own path: a request of Fence's own, published on
// nc to the held subject, reaches the interception after every message nc
// published before it (a subscriber hears one connection's messages in order),
// and Fence takes each read until the fence. So nc must be the connection the
// reads were sent on, and they must still be held: a fence sent after
// [Held.Release] reaches the stream's leader and Fence waits for ctx. The
// fence is counted by [Held.Count] and taken here.
func (h *Held) Fence(ctx context.Context, nc *nats.Conn) (int, error) {
	fence := fmt.Sprintf("jsapitest.fence.%d", heldSeq.Add(1))
	if err := nc.PublishRequest(h.subject, fence, nil); err != nil {
		return 0, fmt.Errorf("jsapitest: send the fence on %s: %w", h.subject, err)
	}
	taken := 0
	for {
		r, err := h.Next(ctx)
		if err != nil {
			return taken, fmt.Errorf("jsapitest: the fence on %s never arrived, after %d reads: %w",
				h.subject, taken, err)
		}
		if r.Reply() == fence {
			return taken, nil
		}
		taken++
	}
}

// DropFirst makes the broker DROP the next n leader reads asked on subject —
// each reaches a subscriber that never answers, as a member that still
// believes in a leader its group just lost drops one — and lets every read
// after them through to the stream's leader. signIn is [Hold]'s.
func DropFirst(t testing.TB, srv *server.Server, subject string, n int, signIn ...nats.Option) *Held {
	t.Helper()
	return first(t, srv, subject, n, func(*Read) error { return nil }, signIn...)
}

// UnservedFirst is [DropFirst] for pulls, a [ConsumerNext], each answered with the bare
// status `503` the reader's own server gives while it knows of nobody serving the
// consumer.
func UnservedFirst(t testing.TB, srv *server.Server, subject string, n int, signIn ...nats.Option) *Held {
	t.Helper()
	return first(t, srv, subject, n, (*Read).unserved, signIn...)
}

// unserved answers a request with the status its sender's own server gives where it knows
// of nobody to serve it.
func (r *Read) unserved() error {
	return r.h.nc.PublishMsg(&nats.Msg{Subject: r.msg.Reply, Header: nats.Header{"Status": {"503"}}})
}

// SetMeanwhile leaves the next change of stream unserved, and has others change it before
// the one who asked hears that: its request after that is made of what they set, or takes
// it back. signIn is [Hold]'s.
func SetMeanwhile(t testing.TB, srv *server.Server, stream string, others func() error, signIn ...nats.Option) *Held {
	t.Helper()
	return first(t, srv, StreamUpdate(stream), 1, func(r *Read) error {
		if err := others(); err != nil {
			return fmt.Errorf("change %s for the others: %w", stream, err)
		}
		return r.unserved()
	}, signIn...)
}

// first has the broker do with the next n reads asked on subject what each says, and
// lets every read after them through to the stream's leader.
func first(t testing.TB, srv *server.Server, subject string, n int, each func(*Read) error,
	signIn ...nats.Option) *Held {

	t.Helper()
	// WAITED FOR ONCE THE INTERCEPTION HAS ENDED, as in [OwnCopyFirst].
	var taking sync.WaitGroup
	t.Cleanup(taking.Wait)
	h := Hold(t, srv, subject, signIn...)
	taking.Go(func() {
		for left := n; left > 0; left-- {
			r, err := h.Next(h.done)
			if err != nil {
				return
			}
			if left == 1 {
				h.Release() // before its answer, which the reader may ask again on at once
			}
			if err = each(r); err != nil && h.done.Err() == nil {
				t.Errorf("jsapitest: answer a read on %s: %v", subject, err)
			}
		}
	})
	return h
}

// SlowLoads has the broker load the message of every pull asked on subject, a
// [ConsumerNext], for longer than the pull stands: it looks at a wait only once the
// message is loaded, so each is passed on standing for a nanosecond. One that states no
// wait has none to outlast, and passes as it was asked. asked, where not nil, is called
// as each reaches the broker, before it goes on. signIn is [Hold]'s.
func SlowLoads(t testing.TB, srv *server.Server, subject string, asked func(), signIn ...nats.Option) *Held {
	t.Helper()
	var passing sync.WaitGroup
	t.Cleanup(passing.Wait) // waited for once the interception has ended, as in OwnCopyFirst
	h := Hold(t, srv, subject, signIn...)
	passing.Go(func() {
		for {
			r, err := h.Next(h.done)
			if err != nil {
				return
			}
			if asked != nil {
				asked()
			}
			// ONE HELD AS THE CASE ENDS goes nowhere: the connection may be closed.
			if err := r.hurry(); err != nil && h.done.Err() == nil {
				t.Errorf("jsapitest: pass a pull on %s on: %v", subject, err)
			}
		}
	})
	return h
}

// hurry is [Read.Pass] for a pull, whose wait is a nanosecond where it states one.
func (r *Read) hurry() error {
	var pull server.JSApiConsumerGetNextRequest
	if err := json.Unmarshal(r.msg.Data, &pull); err != nil {
		return fmt.Errorf("decode %q: %w", r.msg.Data, err)
	}
	if pull.Expires <= 0 {
		return r.Pass()
	}
	pull.Expires = time.Nanosecond
	body, err := json.Marshal(pull)
	if err != nil {
		return err
	}
	return r.h.nc.PublishMsg(&nats.Msg{Subject: r.past, Reply: r.msg.Reply, Header: r.msg.Header, Data: body})
}

// OwnCopyFirst has a member answer the next read asked on subject, a
// [StreamInfo], from its own copy ([Read.OwnCopy]), and lets every read after it
// through to the stream's leader, as an election that is over by then does.
// signIn is [Hold]'s.
func OwnCopyFirst(t testing.TB, srv *server.Server, subject string, signIn ...nats.Option) *Held {
	t.Helper()
	// WAITED FOR ONCE THE INTERCEPTION HAS ENDED, whose own cleanup, set after this
	// one, runs before it.
	var answering sync.WaitGroup
	t.Cleanup(answering.Wait)
	h := Hold(t, srv, subject, signIn...)
	answering.Go(func() {
		r, err := h.Next(h.done)
		if err != nil {
			return
		}
		h.Release()
		if err := r.OwnCopy(); err != nil {
			t.Errorf("jsapitest: answer a read on %s from a member's own copy: %v", subject, err)
		}
	})
	return h
}

// Handle has takes answer what comes on subject over conn until the test is over. NONE OUTLIVES THE TEST, which its failure to answer
// would take the whole binary down with: the cleanup waits for the one that runs, before those that were set earlier close conn. One that
// waits for what the test says next ends with the test's context.
func Handle(t testing.TB, conn *nats.Conn, subject string, takes nats.MsgHandler) {
	t.Helper()
	var runs sync.Mutex // A subscription's handler runs once at a time, so this holds up none.
	over := false
	if _, err := conn.Subscribe(subject, func(m *nats.Msg) {
		runs.Lock()
		defer runs.Unlock()
		if !over {
			takes(m)
		}
	}); err != nil {
		t.Errorf("jsapitest: answer what comes on %s: %v", subject, err)
	}
	t.Cleanup(func() {
		runs.Lock()
		defer runs.Unlock()
		over = true
	})
}
