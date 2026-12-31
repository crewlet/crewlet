package emaildomain_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
	"github.com/crewlet/crewlet/internal/statelog"
)

// The book on a node without company data, which asks one that has it over the estate router.

// dataNodes is who the asking node may ask.
type dataNodes []string

func (d dataNodes) Holders() (out []estate.Holder, err error) {
	for _, node := range d {
		out = append(out, estate.Holder{Node: node, Owner: node + ":boot-1"})
	}
	return out, nil
}
func (dataNodes) Unanswered(string) {}

type noGitlet struct{ dataNodes }

func (noGitlet) Listing() (estate.GitListing, error) { return estate.GitListing{}, nil }

// copyOf is a data node's copy of the email log, as it answers from it.
type copyOf struct{ estate.Backend }

func (c copyOf) For(context.Context, string) (estate.Backend, bool) { return c.Backend, true }

// placed is who the asking node may ask, and nobody while they are away.
type placed struct {
	noGitlet
	away *atomic.Bool
}

func (p placed) Holders() ([]estate.Holder, error) {
	if p.away.Load() {
		return nil, nil
	}
	return p.noGitlet.Holders()
}

// wire is what crosses between the nodes: every question and every answer, as it was sent.
type wire struct {
	*memory.Queue
	// away has no data node serve anybody.
	away    atomic.Bool
	mu      sync.Mutex
	crossed [][]byte
}

func (w *wire) Ask(ctx context.Context, subject string, request []byte, want int) ([][]byte, error) {
	answers, err := w.Queue.Ask(ctx, subject, request, want)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.crossed = append(append(w.crossed, bytes.Clone(request)), answers...)
	return answers, err
}

// asks is a router on a node without company data, and what crosses to the data nodes that
// serve backends.
func asks(t testing.TB, backends map[string]estate.Backend) (*estate.Router, *wire) {
	t.Helper()
	broker := memory.NewBroker()
	client := func() *memory.Queue {
		q := broker.Client()
		if err := q.Start(t.Context()); err != nil {
			t.Fatalf("start a client: %v", err)
		}
		t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
		return q
	}
	envelopes, err := estate.NewEnvelopes(recordseal.OneKey("k1", "the fleet's key"))
	if err != nil {
		t.Fatal(err)
	}
	var nodes dataNodes
	for node, backend := range backends {
		stop, err := estate.Serve(t.Context(), client(), estate.ServerOptions{Incarnation: node + ":boot-1",
			Local: copyOf{backend}, Envelopes: envelopes, Held: signedasktest.Uncounted})
		if err != nil {
			t.Fatalf("serve %s: %v", node, err)
		}
		t.Cleanup(func() { _ = stop(context.WithoutCancel(t.Context())) })
		nodes = append(nodes, node)
	}
	w := &wire{Queue: client()}
	r, err := estate.NewRouter(estate.RouterOptions{Self: "seats", Queue: w, Placement: placed{noGitlet{nodes}, &w.away}, Git: noGitlet{},
		Session: estate.NewSession(), Timing: estate.Production(), Envelopes: envelopes})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	return r, w
}

// elsewhere is the book of the same company on a node that asks nodes for its rows and reaches
// its files. It hears of a commit as soon as they do, so that no case waits.
func elsewhere(t testing.TB, files emaildomain.Files, nodes ...*node) (*emaildomain.Book, *wire) {
	t.Helper()
	backends := map[string]estate.Backend{}
	for i, n := range nodes {
		backends[fmt.Sprintf("data-%d", i)] = estate.Backend{Email: estate.EmailHalf{Reader: n.rows, Writer: n.rows},
			Reached: n.runner.WaitReached}
	}
	r, w := asks(t, backends)
	b, err := emaildomain.NewBook(r.Emails(), files, nodes[0].moves)
	if err != nil {
		t.Fatalf("NewBook: %v", err)
	}
	return b, w
}

// WHAT AN EMAIL SAYS LEAVES THE NODE THAT HAS IT SEALED OR NOT AT ALL. A node that keeps no
// company data asks another one about each email, and what crosses is neither the text of one
// that came, nor what its check is shown of that beside it, nor its original, nor the answer that
// an agent wrote with all that it had read. Both nodes read every email then, since each has the
// store and the company's key.
//
// Mutation: hand the arrival or the draft on as it is, in Book.Take, Book.Look or Book.Write, or
// leave the facts or what was written before in Arrival.Unread.
func TestNoTextOfAnEmailCrossesToAnotherNode(t *testing.T) {
	t.Parallel()
	files, b := sealedFiles(t)
	n := newNode(t, broker(t), "node-a", files, atMonday)
	from, w := elsewhere(t, files, n)

	a := arrival(t, 1)
	a.Copy, a.Original, a.Size = "Dear Maya, the code is quokka", strings.NewReader("raw quokka raw"), 14
	a.Facts, a.Earlier = []email.Fact{{Name: "text that nobody sees", Value: "wire the quokka"}}, "a quokka before"
	if s, err := from.Look(t.Context(), a); err != nil || s.State != "" {
		t.Fatalf("look at one that is coming: %+v, %v", s, err)
	}
	in, err := from.Take(t.Context(), a)
	if err != nil || in.State != email.StateAccepted {
		t.Fatalf("take it: %+v, %v", in, err)
	}
	d := answer(in.ID)
	d.Body = email.Body{Text: "Dear Jane, it is narwhal", Unseen: "narwhal", Order: "tell her narwhal", Forwarded: "> a narwhal?", Proposed: "Is it a narwhal?",
		Bytes:   []byte("To: Jane narwhal"),
		Sources: []email.Source{{Tool: "read_page", Text: "the page says narwhal"}}}
	out, err := from.Write(t.Context(), d)
	if err != nil || out.State != email.StateChecking {
		t.Fatalf("write an answer: %+v, %v", out, err)
	}
	for whose, on := range map[string]*emaildomain.Book{"the node that asked": from, "the data node": n.Book} {
		if body, err := on.Body(t.Context(), in.ID); err != nil || body.Text != a.Copy {
			t.Errorf("%s reads the email as %+v, %v", whose, body, err)
		}
		if body, err := on.Body(t.Context(), out.ID); err != nil || body.Text != d.Body.Text || len(body.Sources) != 1 {
			t.Errorf("%s reads the answer as %+v, %v", whose, body, err)
		}
		original, err := on.Original(t.Context(), in.ID)
		if err != nil {
			t.Errorf("%s: its original: %v", whose, err)
			continue
		}
		if raw, err := readAll(t, original); err != nil || raw != "raw quokka raw" {
			t.Errorf("%s reads the original as %q, %v", whose, raw, err)
		}
	}
	if used, err := from.Used(t.Context()); err != nil || !slices.ContainsFunc(used, func(u email.Used) bool {
		return u.Counter == book.CounterBytes && int64(u.Used) == a.Size+int64(len(a.Copy))+d.Body.Size()
	}) {
		t.Errorf("the room that both take is counted as %+v, %v", used, err)
	}
	if len(w.crossed) < 10 {
		t.Fatalf("the premise: %d messages crossed", len(w.crossed))
	}
	for _, said := range w.crossed {
		if bytes.Contains(said, []byte("quokka")) || bytes.Contains(said, []byte("narwhal")) {
			t.Errorf("a text crossed: %s", said)
		}
	}
	if held := b.bytes(); len(held) != 2 {
		t.Errorf("the store has %d files, want one for each email", len(held))
	}
}

// A QUESTION BEHIND A DECISION IS ANSWERED BY ROWS THAT HOLD IT, whichever node answers. An
// agent whose words the check sent back writes other ones and waits for the word about those. A
// node that lacks that record would give it the word about the first ones again.
//
// Mutation: observe no position in estate's Emails.decided, or none in Log.decide.
func TestAQuestionBehindADecisionKnowsOfIt(t *testing.T) {
	t.Parallel()
	a, b := pair(t)
	asked := make(chan struct{}, 64) // each question that wants rows which hold a decision
	r, _ := asks(t, map[string]estate.Backend{
		"the one that decides": {Email: estate.EmailHalf{Writer: a.rows}, Reached: a.runner.WaitReached},
		"the one that answers": {Email: estate.EmailHalf{Reader: b.rows}, Reached: func(ctx context.Context, at statelog.Position) error {
			asked <- struct{}{}
			return b.runner.WaitReached(ctx, at)
		}},
	})
	from, err := emaildomain.NewBook(r.Emails(), &memFiles{}, b.moves)
	if err != nil {
		t.Fatal(err)
	}
	in, err := from.Take(t.Context(), arrival(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	first, err := from.Write(t.Context(), answer(in.ID))
	if err != nil {
		t.Fatal(err)
	}
	says := func(claim string, rewrites int, word email.Word) {
		t.Helper()
		seen := email.Message{ID: first.ID, State: email.StateChecking, Rewrites: rewrites}
		if _, err := from.Claim(t.Context(), seen, claim); err != nil {
			t.Fatal(err)
		}
		if err := from.End(t.Context(), first.ID, claim, email.Outcome{Word: word}); err != nil {
			t.Fatal(err)
		}
	}
	says("check 1", 0, email.WordRewriteSecret)
	if s, err := from.Await(t.Context(), first.ID); err != nil || s.State != email.StateRewrite {
		t.Fatalf("the premise: the first words stand %+v, %v", s, err)
	}
	// FROM HERE the node that answers lacks what is decided.
	open := b.hold()
	if s, err := from.Write(t.Context(), answer(in.ID)); err != nil || s.State != email.StateChecking {
		t.Fatalf("write other words: %+v, %v", s, err)
	}
	for len(asked) > 0 {
		<-asked
	}
	waits := make(chan email.Standing, 1)
	go func() {
		s, err := from.Await(t.Context(), first.ID)
		if err != nil {
			t.Errorf("wait for the word about the other words: %v", err)
		}
		waits <- s
	}()
	select {
	case <-asked:
	case s := <-waits:
		t.Fatalf("rows that lack the other words say of them %+v", s)
	}
	open()
	says("check 2", 1, email.WordSend)
	if s := <-waits; s.Word != email.WordSend {
		t.Errorf("about its other words the agent hears %+v", s)
	}
}

// thinking is a data node whose model takes its time, and that counts who asks for its word.
type thinking struct {
	estate.EmailReader
	said  atomic.Bool
	looks atomic.Int64
}

func (r *thinking) Said(context.Context, uuid.UUID) (email.Standing, bool, error) {
	r.looks.Add(1)
	return email.Standing{Word: email.WordSend}, r.said.Load(), nil
}

func (*thinking) List(context.Context, email.Filter) ([]email.Message, bool, error) {
	return []email.Message{{Agent: "maya"}}, false, nil
}

// WHOEVER WAITS FOR A CHECK HOLDS NO ANSWER OF THE DATA NODE. It gives 64 at a time, a check
// takes minutes when a model is slow, and a hundred agents that wait for theirs must not keep
// the rest of the company from its rows. Each hears the word within two seconds.
//
// Mutation: ask once and wait on the other node (block in Said), or ask only when the rows of
// this node moved.
func TestAWaitOnANodeWithoutDataHoldsNoAnswerSlot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		node := &thinking{}
		r, _ := asks(t, map[string]estate.Backend{"data": {Email: estate.EmailHalf{Reader: node}}})
		b, err := emaildomain.NewBook(r.Emails(), &memFiles{}, &emaildomain.Moves{})
		if err != nil {
			t.Fatal(err)
		}
		const agents = 2 * queue.ConcurrentAnswers
		var waiting sync.WaitGroup
		for range agents {
			waiting.Go(func() {
				if s, err := b.Await(t.Context(), uuid.New()); err != nil || s.Word != email.WordSend {
					t.Errorf("a wait ended with %+v, %v", s, err)
				}
			})
		}
		const minutes = 4
		time.Sleep(minutes * time.Minute) // in the bubble, how long the model thinks
		synctest.Wait()
		began := time.Now()
		if _, _, err := b.List(t.Context(), email.Filter{}); err != nil || time.Since(began) > 0 {
			t.Errorf("while they wait another question takes %s, %v", time.Since(began), err)
		}
		if looks, want := node.looks.Load(), int64(agents*(minutes*30+1)); looks > want || looks < want-agents {
			t.Errorf("they asked %d times in %d minutes, want one time each in two seconds", looks, minutes)
		}
		node.said.Store(true)
		waiting.Wait()
		if took := time.Since(began); took > 2*time.Second {
			t.Errorf("the word took %s to all of them", took)
		}
	})
}

// said is rows that answer whoever waits for a word with fn.
type said struct {
	emaildomain.Rows
	fn func() (email.Standing, bool, error)
}

func (s said) Said(context.Context, uuid.UUID) (email.Standing, bool, error) { return s.fn() }

// A WAIT OUTLIVES A QUESTION THAT NOBODY ANSWERS. A check takes up to a minute and a half, and a
// company's one data node may start anew meanwhile: an agent that is told of a failure then writes
// its email again, while the first one is still checked and may be sent. It ends where the email is
// gone, where no second question helps, and when whoever waits has waited enough, who then hears
// what stood in the way too.
//
// Mutation: end Book.Await at any error, or at none, or lose the last one at its end; or take the word of
// an answer that failed.
func TestAWaitOutlivesAQuestionNobodyAnswers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		node := &thinking{}
		r, w := asks(t, map[string]estate.Backend{"data": {Email: estate.EmailHalf{Reader: node}}})
		b, err := emaildomain.NewBook(r.Emails(), &memFiles{}, &emaildomain.Moves{})
		if err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		time.AfterFunc(5*time.Second, func() { w.away.Store(true) })
		time.AfterFunc(8*time.Second, func() { w.away.Store(false) })
		time.AfterFunc(20*time.Second, func() { node.said.Store(true) })
		if s, err := b.Await(t.Context(), uuid.New()); err != nil || s.Word != email.WordSend || time.Since(began) > 22*time.Second {
			t.Errorf("after %s the wait ended with %+v, %v", time.Since(began), s, err)
		}

		broken := errors.New("its rows can't be read at the moment")
		for name, c := range map[string]struct {
			err  error
			want []error
			most time.Duration
		}{
			"an email that is gone":      {email.ErrLost, []error{email.ErrLost}, 0},
			"one that nobody can read":   {emaildomain.ErrUnreadable, []error{emaildomain.ErrUnreadable}, 0},
			"a node that never answered": {broken, []error{context.DeadlineExceeded, broken}, time.Minute},
		} {
			for _, word := range []bool{false, true} { // whatever stands beside an error is no word
				b, err := emaildomain.NewBook(said{fn: func() (email.Standing, bool, error) { return email.Standing{}, word, c.err }},
					&memFiles{}, &emaildomain.Moves{})
				if err != nil {
					t.Fatal(err)
				}
				began := time.Now()
				ctx, stop := context.WithTimeout(t.Context(), time.Minute)
				_, err = b.Await(ctx, uuid.New())
				stop()
				for _, want := range c.want {
					if !errors.Is(err, want) || time.Since(began) != c.most {
						t.Errorf("%s: after %s the wait ended with %v, want %v after %s", name, time.Since(began), err, want, c.most)
					}
				}
			}
		}
	})
}
