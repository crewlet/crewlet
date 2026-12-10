package holderask_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser/holderask"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
)

// The loop over a channel of the suite's own, apart from every channel the
// browser's packages ask a seat's holder on, so what it sends and reads is
// the channel's it was given, never one it knows, and each judgment the
// package doc states holds whatever channel asks through it. What a channel's
// own messages tell the loop is that channel's suite's to hold.

// The suite channel's version, budget and holder, another process of the
// holder's node, and the incarnation a seat moving off the holder goes to:
// none of them a view's.
const (
	suiteVersion = 3
	suiteBudget  = 5 * time.Second
	owner        = "node-b:3e8a1f20-0000-4000-8000-0000000000b1"
	sibling      = "node-b:another-process"
	next         = "node-c:3e8a1f20-0000-4000-8000-0000000000c1"
)

// seat is the seat every case asks the holder of, and asking the question
// every case asks, about it for turn-1.
var (
	seat   = uuid.MustParse("6f1c2a9e-0000-4000-8000-000000000001")
	asking = question{Seat: seat, TurnID: "turn-1"}
)

// quiet is the logger of a case that reads no line.
var quiet = slog.New(slog.DiscardHandler)

// question is the suite channel's request.
type question struct {
	V        int       `json:"v"`
	ID       string    `json:"id"`
	Deadline time.Time `json:"deadline"`
	BudgetMS int64     `json:"budget_ms"`
	Holder   string    `json:"holder"`
	Seat     uuid.UUID `json:"seat"`
	TurnID   string    `json:"turn_id"`
}

func (q question) Binding() (string, time.Time) { return q.ID, q.Deadline }

// Writes is false, as a holder's request's is: its incarnation is new at every
// boot, so no replay outlives the process it names.
func (q question) Writes() bool { return false }

func (q question) About() (uuid.UUID, string) { return q.Seat, q.TurnID }

func (q question) Bound(b holderask.Binding) question {
	q.V, q.ID, q.Deadline, q.BudgetMS, q.Holder = b.V, b.ID, b.Deadline, b.BudgetMS, b.Holder
	return q
}

// response is the suite channel's reply.
type response struct {
	V       int    `json:"v"`
	Request string `json:"request"`
	Holder  string `json:"holder"`
	Result  string `json:"result"`
	Why     string `json:"why,omitempty"`
}

func (r response) Answers() string { return r.Request }

func (r response) Said() holderask.Said {
	return holderask.Said{V: r.V, Holder: r.Holder, Answer: r.Result, Why: r.Why}
}

func (r response) Foreign(why string) response {
	return response{V: r.V, Request: r.Request, Holder: r.Holder, Result: holderask.Undeclared, Why: why}
}

// newerResponse is the suite channel's reply as a build writing its version as
// a word sends it: the fleet signs it, and this build cannot decode it.
type newerResponse struct {
	V       string `json:"v"`
	Request string `json:"request"`
}

func (r newerResponse) Answers() string { return r.Request }

// suiteSubject is the subject a node answers the suite channel on.
func suiteSubject(node string) string { return "suite.holder." + node }

// fleet is the suite fleet's keyring, and elsewhere another fleet's.
var (
	fleet     = recordseal.OneKey("k1", "the holder ask suite's fleet key material")
	elsewhere = recordseal.OneKey("k9", "another fleet's key material")
)

// suiteWire is the suite channel's signature in the suite fleet, built once.
var suiteWire = sync.OnceValue(func() *signedask.Channel[question, response] { return wireOf[response](fleet) })

// wireOf is the suite channel's signature under ring, its replies read as R.
func wireOf[R signedask.Reply](ring recordseal.Keyring) *signedask.Channel[question, R] {
	w, err := signedask.New[question, R]("holderask.suite", ring, 0)
	if err != nil {
		panic(err)
	}
	return w
}

// leasesFunc is a stand-in for the coordination store's leases, read through a
// case's own function, which a bubble hands its waits as a literal
// (internal/fixedwait).
type leasesFunc func(ctx context.Context, resource string) (*coord.Lease, error)

func (f leasesFunc) Get(ctx context.Context, resource string) (*coord.Lease, error) {
	return f(ctx, resource)
}

// seatLease is a stand-in for the coordination store's leases, naming who
// holds the seat, or nobody.
type seatLease struct {
	mu    sync.Mutex
	owner string
}

func (l *seatLease) Get(context.Context, string) (*coord.Lease, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.owner == "" {
		return nil, nil
	}
	return &coord.Lease{Resource: coord.SeatResource(seat), Owner: l.owner}, nil
}

// set has the lease name owner from now on, nobody for "".
func (l *seatLease) set(owner string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.owner = owner
}

// startedClient is a started client of broker, stopped as t ends.
func startedClient(t *testing.T, broker *memory.Broker) *memory.Queue {
	t.Helper()
	q := broker.Client()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	return q
}

// answer is what a stand-in answers a request the fleet signed with, sealed,
// or why it says nothing.
type answer func(question) ([]byte, error)

// standIn is one process of a seat's holder on its node's subject of the suite
// channel, answering each request the fleet signed with its answer, and
// keeping what it was asked.
type standIn struct {
	mu     sync.Mutex
	answer answer
	asked  []question
}

// serve has process answer the suite channel with a, on a client of broker.
func serve(t *testing.T, broker *memory.Broker, process string, a answer) *standIn {
	t.Helper()
	s := &standIn{answer: a}
	guard := suiteWire().Guard(signedasktest.Uncounted)
	unsub, err := startedClient(t, broker).Serve(t.Context(), suiteSubject(config.IncarnationNode(process)),
		queue.ConcurrentAnswers, func(ctx context.Context, raw []byte) ([]byte, error) {
			admitted := suiteWire().Admit(ctx, raw, guard, time.Now())
			if admitted.Disposition != signedask.Admitted {
				return nil, errors.New(admitted.Why)
			}
			s.mu.Lock()
			s.asked = append(s.asked, admitted.Request)
			reply := s.answer
			s.mu.Unlock()
			return reply(admitted.Request)
		})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unsub(context.WithoutCancel(t.Context())) })
	return s
}

// answering has the stand-in answer with a from now on.
func (s *standIn) answering(a answer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = a
}

// requests is everything the stand-in was asked.
func (s *standIn) requests() []question {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]question(nil), s.asked...)
}

// says is process answering result in the suite's version, signed by the
// fleet for the request it answers.
func says(process, result string) answer {
	return func(q question) ([]byte, error) {
		return suiteWire().SealReply(response{V: suiteVersion, Request: q.ID, Holder: process, Result: result})
	}
}

// silent is a process that answers nothing.
func silent(question) ([]byte, error) { return nil, errors.New("the stand-in says nothing") }

// sent is a broker counting the requests sent on it, on any subject.
type sent struct {
	holderask.Broker
	n atomic.Int64
}

func (s *sent) AskEach(ctx context.Context, subject string, request []byte, each func(reply []byte) bool) error {
	s.n.Add(1)
	return s.Broker.AskEach(ctx, subject, request, each)
}

// newAsker is an asker on the suite channel over broker.
func newAsker(t *testing.T, broker holderask.Broker, leases coord.LeaseGetter,
	logger *slog.Logger) *holderask.Asker[question, response] {
	t.Helper()
	a, err := holderask.New(holderask.Options[question, response]{Broker: broker, Leases: leases,
		Wire: suiteWire(), Version: suiteVersion, Subject: suiteSubject, Budget: suiteBudget,
		Event: "suite_ask", Log: logger})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// lines is a logger's lines, each as its JSON handler wrote it.
type lines struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// all is every line written, decoded.
func (l *lines) all(t *testing.T) []map[string]any {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []map[string]any
	for _, raw := range bytes.Split(bytes.TrimSpace(l.buf.Bytes()), []byte("\n")) {
		if len(raw) == 0 {
			continue
		}
		var line map[string]any
		if err := json.Unmarshal(raw, &line); err != nil {
			t.Fatalf("a line no JSON handler wrote: %s: %v", raw, err)
		}
		out = append(out, line)
	}
	return out
}

// A HOLDER IS ASKED ON THE CHANNEL ITS ASKER WAS GIVEN, in every respect the
// channel gives: on the subject the holder's node answers it on, in its
// version, its reply read in that version, and within its own budget, the
// request carrying what the lease's read left of it in whole milliseconds
// rounded up (signedask.WaitMS), its end the deadline.
//
// Mutations, each red: ask on the subject of the holder's incarnation rather
// than its node, and nobody answers; bind no version, and the request is sent
// in none; read the reply against another version, and its answer is
// undeclared; ask within the fleet's two-second read budget rather than the
// channel's, and the request carries 1,001 ms; carry the wait truncated to its
// milliseconds, and it carries 4,000.
func TestAHolderIsAskedOnTheChannelItsAskerWasGiven(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		holder := serve(t, broker, owner, says(owner, "taken"))
		a := newAsker(t, startedClient(t, broker), leasesFunc(func(context.Context, string) (*coord.Lease, error) {
			time.Sleep(time.Second - 500*time.Microsecond)
			return &coord.Lease{Resource: coord.SeatResource(seat), Owner: owner}, nil
		}), quiet)
		start := time.Now()
		h, err := a.Ask(t.Context(), asking)
		if err != nil || !h.Answered || h.Holder != owner || h.Node != "node-b" || h.Reply.Result != "taken" {
			t.Fatalf("the ask came to %+v, %v; want %s on node-b answering taken", h, err, owner)
		}
		asked := holder.requests()
		if len(asked) != 1 {
			t.Fatalf("the holder was asked %d times, want once", len(asked))
		}
		got := asked[0]
		if got.V != suiteVersion || got.Holder != owner || got.Seat != seat || got.TurnID != "turn-1" {
			t.Errorf("the holder was asked %+v; want version %d, naming %s, seat %s and turn-1", got,
				suiteVersion, owner, seat)
		}
		if got.BudgetMS != 4001 || !got.Deadline.Equal(start.Add(suiteBudget)) {
			t.Errorf("the request carried %d ms to %v; want the channel's budget less the lease's read, "+
				"4,000.5 ms rounded up to 4001, to %v", got.BudgetMS, got.Deadline, start.Add(suiteBudget))
		}
	})
}

// AN ASK'S LINES ARE ITS CHANNEL'S: named for the channel and written through
// the logger of the channel's package, so they carry its component; a seat
// whose lease cannot be read asks nobody, and its line names the run, the seat
// and why.
//
// Mutations, each red: name the line for the view channel whatever the
// channel, or write it through the default logger, and the channel's logger
// hears no line named for it.
func TestAnAsksLinesAreItsChannels(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		holder := serve(t, broker, owner, says(owner, "taken"))
		var heard lines
		a := newAsker(t, startedClient(t, broker), leasesFunc(func(context.Context, string) (*coord.Lease, error) {
			return nil, errors.New("the store did not answer")
		}), slog.New(slog.NewJSONHandler(&heard, nil)))
		h, err := a.Ask(t.Context(), asking)
		if err != nil || h.Answered || h.Holder != "" {
			t.Fatalf("an ask whose seat's lease could not be read came to %+v, %v; want nobody asked", h, err)
		}
		if n := len(holder.requests()); n != 0 {
			t.Errorf("an ask whose seat's lease could not be read asked the holder %d times", n)
		}
		got := heard.all(t)
		if len(got) != 1 || got[0]["msg"] != "suite_ask_unasked" || got[0]["level"] != "WARN" ||
			got[0]["turn_id"] != "turn-1" || got[0]["seat"] != seat.String() ||
			got[0]["error"] != "the store did not answer" {
			t.Errorf("the channel's logger heard %v; want one warning suite_ask_unasked naming turn-1, %s and "+
				"the store's error", got, seat)
		}
	})
}

// THE HOLDER THE SEAT'S LEASE NAMES DECIDES, AND A MOVE IS FOLLOWED: another
// process of the holder's node, answering moved first, does not decide while
// the incarnation the lease names answers within the budget, and is heard
// where it says nothing, the lease naming it again ending the ask there; a
// holder answering moved, the lease then naming another incarnation, is
// followed there within what is left of the budget, and naming nobody, is
// heard as nobody's, nobody more asked.
//
// Mutations, each red: take the first reply believed, whichever process sent
// it; drop the other process's answer; ask an incarnation the lease names
// again; ask once and never again; give each holder asked a budget of its
// own; ask the holder of a seat nobody holds.
func TestTheHolderTheSeatsLeaseNamesDecidesAndAMoveIsFollowed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		leases := &seatLease{owner: owner}
		named := serve(t, broker, owner, func(q question) ([]byte, error) {
			// THE INCARNATION THE LEASE NAMES answers after its node's other
			// process, which the bubble's clock orders exactly.
			time.Sleep(suiteBudget / 4)
			return says(owner, "taken")(q)
		})
		serve(t, broker, sibling, func(q question) ([]byte, error) {
			// ITS ANSWER TAKES A MOMENT, so a loop asking again spends the
			// budget rather than spinning while the bubble's clock stands.
			time.Sleep(suiteBudget / 50)
			return says(sibling, holderask.Moved)(q)
		})
		counted := &sent{Broker: startedClient(t, broker)}
		a := newAsker(t, counted, leases, quiet)
		if h, err := a.Ask(t.Context(), asking); err != nil || !h.Answered || h.Reply.Holder != owner ||
			h.Reply.Result != "taken" {
			t.Errorf("an ask another process of the holder's node answered moved first came to %+v, %v; "+
				"want the named incarnation's taken", h, err)
		}

		named.answering(silent)
		if h, err := a.Ask(t.Context(), asking); err != nil || !h.Answered || h.Holder != owner ||
			h.Reply.Holder != sibling || h.Reply.Result != holderask.Moved {
			t.Errorf("an ask the named incarnation was silent to came to %+v, %v; want its node's other "+
				"process's moved", h, err)
		}
		if n := len(named.requests()); n != 2 {
			t.Errorf("the incarnation the lease names was asked %d times in two asks, want once in each", n)
		}

		named.answering(func(q question) ([]byte, error) {
			time.Sleep(time.Second)
			leases.set(next)
			return says(owner, holderask.Moved)(q)
		})
		moved := serve(t, broker, next, says(next, "taken"))
		start := time.Now()
		if h, err := a.Ask(t.Context(), asking); err != nil || !h.Answered || h.Holder != next ||
			h.Node != "node-c" || h.Reply.Result != "taken" {
			t.Errorf("an ask of a seat moving to %s came to %+v, %v; want the new holder's taken", next, h, err)
		}
		if asked := moved.requests(); len(asked) != 1 || asked[0].BudgetMS != 4000 ||
			!asked[0].Deadline.Equal(start.Add(suiteBudget)) {
			t.Errorf("the seat's new holder was asked %+v; want once, carrying the 4000 ms the move left of "+
				"the budget, to its end %v", asked, start.Add(suiteBudget))
		}

		leases.set(owner)
		named.answering(func(q question) ([]byte, error) {
			leases.set("")
			return says(owner, holderask.Moved)(q)
		})
		before := counted.n.Load()
		if h, err := a.Ask(t.Context(), asking); err != nil || h != (holderask.Heard[response]{}) {
			t.Errorf("an ask of a seat its holder left to nobody came to %+v, %v; want nobody heard", h, err)
		}
		if n := counted.n.Load() - before; n != 1 {
			t.Errorf("an ask of a seat its holder left to nobody sent %d requests, want its holder's alone", n)
		}
	})
}

// ONLY A REPLY BOUND TO THE ASK IS BELIEVED: replies arriving before the
// holder's own, one not the fleet's, one under a key this node does not hold
// and one bound to another request, each claiming the holder's moved, are each
// logged and passed over while the ask goes on, and the holder's own answer is
// heard.
//
// Mutations, each red: end the ask at a reply not believed; open each reply
// against an id other than its request's.
func TestOnlyAReplyBoundToTheAskIsBelieved(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		serve(t, broker, owner, func(q question) ([]byte, error) {
			// THE HOLDER'S OWN answers after every reply not believed, which
			// the bubble's clock orders exactly.
			time.Sleep(suiteBudget / 4)
			return says(owner, "taken")(q)
		})
		claim := func(q question) response {
			return response{V: suiteVersion, Request: q.ID, Holder: owner, Result: holderask.Moved}
		}
		serve(t, broker, "node-b:not-the-fleet", func(q question) ([]byte, error) {
			sealed, err := suiteWire().SealReply(claim(q))
			if err == nil {
				sealed[len(sealed)-1] ^= 0xff
			}
			return sealed, err
		})
		serve(t, broker, "node-b:another-fleet", func(q question) ([]byte, error) {
			return wireOf[response](elsewhere).SealReply(claim(q))
		})
		serve(t, broker, "node-b:another-request", func(q question) ([]byte, error) {
			r := claim(q)
			r.Request = "another request"
			return suiteWire().SealReply(r)
		})
		var heard lines
		a := newAsker(t, startedClient(t, broker), &seatLease{owner: owner},
			slog.New(slog.NewJSONHandler(&heard, nil)))
		if h, err := a.Ask(t.Context(), asking); err != nil || !h.Answered || h.Reply.Holder != owner ||
			h.Reply.Result != "taken" {
			t.Errorf("an ask answered first by three replies not believed came to %+v, %v; want the holder's "+
				"own taken", h, err)
		}
		got := heard.all(t)
		refused := 0
		for _, line := range got {
			if line["msg"] == "suite_ask_reply_refused" && line["level"] == "WARN" {
				refused++
			}
		}
		if len(got) != 3 || refused != 3 {
			t.Errorf("the channel's logger heard %v; want a warning suite_ask_reply_refused for each reply "+
				"not believed", got)
		}
	})
}

// A REPLY IN ANOTHER VERSION IS ANOTHER BUILD'S: one in a version other than
// the channel's is heard as undeclared, saying why, never as this build's
// shape whatever it says, and is logged so, whether the incarnation the lease
// names sent it or, that incarnation silent, another process of its node.
//
// Mutations, each red: read the incarnation's reply in any version as this
// build's, and its taken is heard; read the other process's so, and its moved
// is heard.
func TestAReplyInAnotherVersionIsAnotherBuilds(t *testing.T) {
	t.Parallel()
	newer := func(process, result string) answer {
		return func(q question) ([]byte, error) {
			return suiteWire().SealReply(response{V: suiteVersion + 1, Request: q.ID, Holder: process,
				Result: result})
		}
	}
	for _, c := range []struct {
		name         string
		named, other answer
		from         string
	}{
		{"the incarnation the lease names", newer(owner, "taken"), silent, owner},
		{"another process of its node, the incarnation silent", silent, newer(sibling, holderask.Moved), sibling},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				broker := memory.NewBroker()
				serve(t, broker, owner, c.named)
				serve(t, broker, sibling, c.other)
				var heard lines
				a := newAsker(t, startedClient(t, broker), &seatLease{owner: owner},
					slog.New(slog.NewJSONHandler(&heard, nil)))
				const why = "v is 4, and this build reads 3"
				h, err := a.Ask(t.Context(), asking)
				if err != nil || !h.Answered || h.Holder != owner || h.Reply.V != suiteVersion+1 ||
					h.Reply.Holder != c.from || h.Reply.Result != holderask.Undeclared || h.Reply.Why != why {
					t.Errorf("an ask answered in version %d came to %+v, %v; want %s's reply heard as "+
						"undeclared: %s", suiteVersion+1, h, err, c.from, why)
				}
				got := heard.all(t)
				if len(got) != 1 || got[0]["msg"] != "suite_ask_undeclared" || got[0]["level"] != "WARN" ||
					got[0]["detail"] != "the holder is of another build: "+why {
					t.Errorf("the channel's logger heard %v; want one warning suite_ask_undeclared saying why",
						got)
				}
			})
		})
	}
}

// A REPLY THIS BUILD CANNOT READ ENDS THE ASK: one the fleet signed that this
// build cannot decode is a newer build's, so the ask ends unanswered and is
// logged, and the answer of the incarnation the lease names, arriving after
// it, is never heard in its place.
//
// Mutation: pass a reply this build cannot read over as one not believed, and
// the incarnation's later taken is heard.
func TestAReplyThisBuildCannotReadEndsTheAsk(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		serve(t, broker, owner, func(q question) ([]byte, error) {
			// THE INCARNATION'S OWN answers after the newer build's reply,
			// which the bubble's clock orders exactly.
			time.Sleep(suiteBudget / 4)
			return says(owner, "taken")(q)
		})
		serve(t, broker, sibling, func(q question) ([]byte, error) {
			return wireOf[newerResponse](fleet).SealReply(newerResponse{V: "four", Request: q.ID})
		})
		var heard lines
		a := newAsker(t, startedClient(t, broker), &seatLease{owner: owner},
			slog.New(slog.NewJSONHandler(&heard, nil)))
		if h, err := a.Ask(t.Context(), asking); err != nil || h.Answered || h.Holder != owner ||
			h.Node != "node-b" {
			t.Errorf("an ask answered first in a shape this build cannot decode came to %+v, %v; want %s "+
				"asked and unanswered", h, err, owner)
		}
		if got := heard.all(t); len(got) != 1 || got[0]["msg"] != "suite_ask_unreadable" ||
			got[0]["level"] != "WARN" {
			t.Errorf("the channel's logger heard %v; want one warning suite_ask_unreadable", got)
		}
	})
}

// AN ASK SENDS NOTHING PAST ITS BUDGET OR ITS CONTEXT: a lease whose read spent
// the whole budget leaves the holder it names nothing to be asked with, so it
// is silent to the ask; and an ask whose context ends as the lease is read is
// that end. Neither sends a request.
//
// Mutations, each red: send a request with nothing left of the budget; go on
// once the context has ended, or hear its end as silence.
func TestAnAskSendsNothingPastItsBudgetOrItsContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		broker := memory.NewBroker()
		holder := serve(t, broker, owner, says(owner, "taken"))
		counted := &sent{Broker: startedClient(t, broker)}
		spent := leasesFunc(func(context.Context, string) (*coord.Lease, error) {
			time.Sleep(suiteBudget)
			return &coord.Lease{Resource: coord.SeatResource(seat), Owner: owner}, nil
		})
		h, err := newAsker(t, counted, spent, quiet).Ask(t.Context(), asking)
		if err != nil || h != (holderask.Heard[response]{Holder: owner, Node: "node-b"}) {
			t.Errorf("an ask whose lease's read spent the budget came to %+v, %v; want %s silent", h, err, owner)
		}
		ctx, end := context.WithCancel(t.Context())
		defer end()
		ending := leasesFunc(func(context.Context, string) (*coord.Lease, error) {
			end()
			return &coord.Lease{Resource: coord.SeatResource(seat), Owner: owner}, nil
		})
		h, err = newAsker(t, counted, ending, quiet).Ask(ctx, asking)
		if !errors.Is(err, context.Canceled) || h != (holderask.Heard[response]{}) {
			t.Errorf("an ask whose context ended as the lease was read came to %+v, %v; want that end", h, err)
		}
		if n := counted.n.Load(); n != 0 || len(holder.requests()) != 0 {
			t.Errorf("asks past their budget or their context sent %d requests, want none", n)
		}
	})
}
