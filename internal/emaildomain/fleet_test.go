package emaildomain_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/statelog"
)

// Several mail servers of one company, and one that dies or is of another version.

// arrival is an email from one of the company's people to maya, which both models found
// fine, and i tells it from every other.
func arrival(t testing.TB, i int) email.Arrival {
	seat := fmt.Sprintf("person-%d", i)
	text := fmt.Sprintf("Text %d", i)
	return email.Arrival{Case: email.Case{Writer: email.Party{Who: email.WhoPerson, Seat: seat, Name: seat,
		Address: address(t, seat+"@example.com"), Proof: "dkim"}, Copy: text}, With: "prompt 1", SPF: true, Own: true,
		Kind: email.KindMail, Subject: "Subject", MessageID: fmt.Sprintf("%d@mail.example", i), Date: monday,
		To: []email.Target{{Agent: "maya"}}, Original: strings.NewReader(text), Size: int64(len(text)),
		Word: email.WordFine, Looks: []email.Look{{Entry: "a", Word: email.WordFine}}}
}

// answer is maya's answer to an email.
func answer(in uuid.UUID) email.Draft {
	return email.Draft{ID: uuid.New(), Answers: in, Given: []uuid.UUID{in}, Agent: "maya", Body: email.Body{Text: "Dear Jane"}}
}

// accepted takes an email, and wants it to be the agent's.
func (n *node) accepted(t testing.TB, i int) uuid.UUID {
	t.Helper()
	s, err := n.Take(t.Context(), arrival(t, i))
	if err != nil || s.State != email.StateAccepted {
		t.Fatalf("take an email: %+v, %v", s, err)
	}
	return s.ID
}

// TWO SERVERS NEVER PASS ONE CEILING. Each takes emails as fast as it can under a budget of
// ten a day, and ten are taken by both together: neither can use up a place that the
// other's rows don't show yet.
//
// Mutation: publish with statelog.PatternAdditive.
func TestTwoServersNeverPassOneCeiling(t *testing.T) {
	t.Parallel()
	const ceiling, each = 10, 12
	limits := func() book.Limits {
		l := atMonday()
		l.Received = coord.Caps{period.Day: ceiling}
		return l
	}
	q, files := broker(t), &memFiles{}
	servers := []*node{newNode(t, q, "node-a", files, limits), newNode(t, q, "node-b", files, limits)}
	var taken, later atomic.Int32
	var wg sync.WaitGroup
	for s, n := range servers {
		for i := range each {
			wg.Go(func() {
				standing, err := n.Take(t.Context(), arrival(t, s*each+i))
				switch {
				case err != nil:
					t.Errorf("take an email: %v", err)
				case standing.State == email.StateAccepted:
					taken.Add(1)
				case standing.Room.Limit == book.LimitReceived:
					later.Add(1)
				default:
					t.Errorf("an email stands %+v", standing)
				}
			})
		}
	}
	wg.Wait()
	if taken.Load() != ceiling || later.Load() != 2*each-ceiling {
		t.Errorf("%d emails were taken and %d have to come again, want %d and %d", taken.Load(), later.Load(), ceiling, 2*each-ceiling)
	}
	for i, n := range servers {
		n.caughtUp(t)
		used, err := n.Used(t.Context())
		if err != nil {
			t.Fatalf("Used: %v", err)
		}
		if u := used[0]; u.Counter != book.CounterReceived || u.Used != ceiling {
			t.Errorf("server %d counts %+v, want %d received", i, u, ceiling)
		}
	}
}

// ONE SERVER WINS A CLAIM. Both see the same email due and reach for it at once: one gets
// it, and only that one can end the step. To lose costs no record, since every server but
// one loses each email.
//
// Mutation: publish with statelog.PatternAdditive, or settle in Log.Claim.
func TestOneServerWinsAClaim(t *testing.T) {
	t.Parallel()
	a, b := pair(t)
	for i := range 10 {
		s, err := a.Write(t.Context(), answer(a.accepted(t, i)))
		if err != nil || s.State != email.StateChecking {
			t.Fatalf("write an answer: %+v, %v", s, err)
		}
		b.caughtUp(t)
		before := len(a.payloads(t))
		seen := email.Message{ID: s.ID, State: email.StateChecking}
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for j, n := range []*node{a, b} {
			wg.Go(func() { _, errs[j] = n.Claim(t.Context(), seen, fmt.Sprintf("server %d", j)) })
		}
		wg.Wait()
		if got := len(a.payloads(t)) - before; got != 1 {
			t.Errorf("a claim that two servers reached for is %d records, want the winner's alone", got)
		}
		winner := 0
		if errs[0] != nil {
			winner = 1
		}
		if errs[winner] != nil || !errors.Is(errs[1-winner], email.ErrLost) {
			t.Fatalf("two servers claimed one email: %v and %v, want that one of them lost", errs[0], errs[1])
		}
		done := email.Outcome{Word: email.WordSend}
		if err := []*node{a, b}[1-winner].End(t.Context(), s.ID, fmt.Sprintf("server %d", 1-winner), done); !errors.Is(err, email.ErrLost) {
			t.Errorf("the one that lost ended the step: %v", err)
		}
		// Told on the other server than the one that claimed it: a claim is a name, no place.
		if err := []*node{a, b}[1-winner].End(t.Context(), s.ID, fmt.Sprintf("server %d", winner), done); err != nil {
			t.Errorf("the winner's end: %v", err)
		}
	}
}

// EACH COMMIT HAS EVERYBODY WHO WAITS LOOK AGAIN, AND NONE IS MISSED, also one that comes
// while somebody looks. A wait that missed one ends the case, as nothing else would come.
//
// Mutation: tell nobody in Applier.Committed, hand out one word for ever, or take the word
// after the look in Moves.until.
func TestEachCommitHasEveryWaitLookAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		moves := &emaildomain.Moves{}
		applier := emaildomain.NewApplier(moves)
		var looks [2]atomic.Int32
		var wg sync.WaitGroup
		for i := range looks {
			wg.Go(func() {
				if err := moves.Until(t.Context(), func() (bool, error) { return looks[i].Add(1) == 3, nil }); err != nil {
					t.Errorf("wait %d: %v", i, err)
				}
			})
		}
		for commits := range int32(3) {
			synctest.Wait()
			for i := range looks {
				if got := looks[i].Load(); got != commits+1 {
					t.Errorf("after %d commits wait %d has looked %d times", commits, i, got)
				}
			}
			applier.Committed(t.Context())
		}
		wg.Wait()
		looked := false
		if err := moves.Until(t.Context(), func() (bool, error) {
			before := looked
			if looked = true; !before {
				applier.Committed(t.Context())
			}
			return before, nil
		}); err != nil {
			t.Errorf("a commit while somebody looks: %v", err)
		}
	})
}

// WHOEVER WAITS FOR THE CHECK HEARS IT FROM ANY SERVER. The agent that wrote an email waits
// on one server and the check runs on another; and a wait ends with whoever waits, and for
// an email that is gone.
//
// Mutation: look once in Book.Await, listen to nothing, or take for a word a claim or a row that is not there.
func TestAWaitHearsTheWordOfAnotherServer(t *testing.T) {
	t.Parallel()
	a, b := pair(t)
	first, err := a.Write(t.Context(), answer(a.accepted(t, 1)))
	if err != nil {
		t.Fatalf("write an answer: %v", err)
	}
	type heard struct {
		email.Standing
		err error
	}
	hears := func(ctx context.Context, id uuid.UUID) <-chan heard {
		out := make(chan heard, 1)
		go func() { s, err := a.Await(ctx, id); out <- heard{s, err} }()
		return out
	}
	waits := hears(t.Context(), first.ID)
	b.caughtUp(t) // a claim is lost where the rows lack its email
	if _, err := b.Claim(t.Context(), email.Message{ID: first.ID, State: email.StateChecking}, "b"); err != nil {
		t.Fatalf("claim it on the other server: %v", err)
	}
	select {
	case h := <-waits:
		t.Fatalf("a claim is no word, and the wait ended with %+v", h)
	default:
	}
	if err := b.End(t.Context(), first.ID, "b", email.Outcome{Word: email.WordRewriteSecret}); err != nil {
		t.Fatalf("end the check: %v", err)
	}
	if h := <-waits; h.err != nil || h.State != email.StateRewrite || h.Word != email.WordRewriteSecret {
		t.Errorf("the wait heard %+v", h)
	}

	second, err := a.Write(t.Context(), answer(a.accepted(t, 2)))
	if err != nil {
		t.Fatalf("write an answer: %v", err)
	}
	ctx, leave := context.WithCancel(t.Context())
	left := hears(ctx, second.ID)
	leave()
	if h := <-left; !errors.Is(h.err, context.Canceled) {
		t.Errorf("a wait whose caller left: %+v", h)
	}
	erased := hears(t.Context(), second.ID)
	if n, err := b.Delete(t.Context(), email.Filter{ID: second.ID}); err != nil || n != 1 {
		t.Fatalf("erase it on the other server: %d, %v", n, err)
	}
	if h := <-erased; !errors.Is(h.err, email.ErrLost) {
		t.Errorf("a wait for an erased email: %+v", h)
	}
	if s, said, err := a.rows.Said(t.Context(), second.ID); said || !reflect.DeepEqual(s, email.Standing{}) || !errors.Is(err, email.ErrLost) {
		t.Errorf("the word about it is %+v, %t, %v, want none", s, said, err)
	}
}

// "NO SUCH EMAIL" IS SAID BY ROWS THAT HOLD THE WHOLE LOG, and so is "nothing to do". The
// agent that is woken for an email may work on a server whose rows are a moment behind, and
// a wake whose email is gone is thrown away; and a delivery that arrived may find no claim
// of it there, and goes out a second time.
//
// Mutation: answer from the first read alone in Log.certain, or from the first decision
// alone in Log.settle; or leave catchUp out of Log.Delete or Log.List.
func TestNoSuchEmailIsSaidOnlyByRowsThatHoldTheWholeLog(t *testing.T) {
	t.Parallel()
	a, b := pair(t)
	emails, sends := 0, email.Outcome{Word: email.WordSend}
	// Each case has the other server do something of which b's rows know nothing, and then
	// asks b.
	written := func(t *testing.T, in uuid.UUID) uuid.UUID {
		t.Helper()
		s, err := a.Write(t.Context(), answer(in))
		if err != nil || s.State != email.StateChecking {
			t.Fatalf("write an answer: %+v, %v", s, err)
		}
		return s.ID
	}
	steps := func(t *testing.T, errs ...error) {
		t.Helper()
		if err := errors.Join(errs...); err != nil {
			t.Fatalf("a step on the other server: %v", err)
		}
	}
	claims := func(t *testing.T, id uuid.UUID, state email.State, by string) error {
		_, err := a.Claim(t.Context(), email.Message{ID: id, State: state}, by)
		return err
	}
	for name, ask := range map[string]func(t *testing.T, in uuid.UUID, behind func()) error{
		"Body": func(t *testing.T, _ uuid.UUID, behind func()) error {
			behind()
			body, err := b.Body(t.Context(), a.accepted(t, 101))
			if err == nil && body.Text != "Text 101" {
				err = fmt.Errorf("it says %q", body.Text)
			}
			return err
		},
		"Write": func(t *testing.T, _ uuid.UUID, behind func()) error {
			behind()
			s, err := b.Write(t.Context(), answer(a.accepted(t, 102)))
			if err == nil && s.State != email.StateChecking {
				err = fmt.Errorf("the answer stands %+v", s)
			}
			return err
		},
		"Await": func(t *testing.T, in uuid.UUID, behind func()) error {
			behind()
			id := written(t, in)
			steps(t, claims(t, id, email.StateChecking, "check"), a.End(t.Context(), id, "check", sends))
			s, err := b.Await(t.Context(), id)
			if err == nil && s.Word != email.WordSend {
				err = fmt.Errorf("it heard %+v", s)
			}
			return err
		},
		"Close": func(t *testing.T, _ uuid.UUID, behind func()) error {
			behind()
			return b.Close(t.Context(), a.accepted(t, 103), false)
		},
		"Ahead": func(t *testing.T, in uuid.UUID, behind func()) error {
			id := written(t, in)
			steps(t, claims(t, id, email.StateChecking, "check"), a.End(t.Context(), id, "check", sends))
			behind()
			steps(t, claims(t, id, email.StateWaiting, "try"))
			return b.Ahead(t.Context(), id, "try")
		},
		"End": func(t *testing.T, in uuid.UUID, behind func()) error {
			id := written(t, in)
			steps(t, claims(t, id, email.StateChecking, "check"), a.End(t.Context(), id, "check", sends))
			behind()
			steps(t, claims(t, id, email.StateWaiting, "try"), a.Ahead(t.Context(), id, "try"))
			return b.End(t.Context(), id, "try", email.Outcome{State: email.StateDelivered})
		},
		"Delete": func(t *testing.T, _ uuid.UUID, behind func()) error {
			behind()
			gone := a.accepted(t, 104)
			n, err := b.Delete(t.Context(), email.Filter{Address: arrival(t, 104).Writer.Address})
			a.caughtUp(t)
			if _, lost := a.Body(t.Context(), gone); err == nil && (n != 1 || !errors.Is(lost, email.ErrLost)) {
				t.Errorf("%d went, and of the email itself the other server says: %v", n, lost)
			}
			return err
		},
		"List, of all there is by now": func(t *testing.T, _ uuid.UUID, behind func()) error {
			behind()
			id := a.accepted(t, 105)
			shown, _, err := b.List(t.Context(), email.Filter{ID: id, UpToDate: true})
			if err == nil && len(shown) != 1 {
				err = fmt.Errorf("it shows %d emails", len(shown))
			}
			return err
		},
	} {
		emails++
		in := a.accepted(t, emails)
		b.caughtUp(t)
		b.barriers.Store(0)
		behind := func() { open := b.hold(); b.barrier.Store(&open) }
		if err := ask(t, in, behind); err != nil {
			t.Errorf("%s about what this server's rows lack: %v", name, err)
		}
		if got := b.barriers.Load(); got != 1 {
			t.Errorf("%s asked for the whole log %d times, want once", name, got)
		}
		(*b.barrier.Load())()
	}
	if _, err := b.Body(t.Context(), uuid.New()); !errors.Is(err, email.ErrLost) {
		t.Errorf("an email that never was: %v", err)
	}
}

// WHAT STRANGERS ASK COSTS NO RECORD. Whoever connects can name return addresses that
// nobody has, and send emails that a rule refuses, as many as he likes: a log that each of
// them wrote to would be full in a day. A server that is too far behind to say that there
// is no such address says so, and one that comes later hears it.
//
// Mutation: ask wholeLog in Log.Returned, settle in Log.Take, or raise noticeLag.
func TestWhatStrangersAskCostsNoRecord(t *testing.T) {
	t.Parallel()
	n, _ := open(t)
	spam := func(i int) email.Arrival {
		a := arrival(t, i)
		a.Word, a.Looks, a.Rule = "", nil, "rule"
		return a
	}
	for i := range 3 {
		if s, err := n.Take(t.Context(), spam(1)); err != nil || s.State != email.StateRefused {
			t.Fatalf("a refused email, time %d: %+v, %v", i, s, err)
		}
	}
	nobody := address(t, "engine.nobody@agents.example.com")
	for range 3 {
		if _, err := n.Returned(t.Context(), nobody); !errors.Is(err, email.ErrNobody) {
			t.Errorf("a return address nobody has: %v", err)
		}
	}
	if got := len(n.payloads(t)); got != 1 {
		t.Errorf("the log holds %d records, want the one of the refused email", got)
	}
	// AN EMAIL OF OURS HAS FOUR RECORDS MORE before anybody can be told that it did not
	// arrive, so rows that lack three have it and rows that lack four may not.
	for lacks, known := range map[uint64]bool{3: true, 4: false} {
		n.lag.Store(lacks)
		if _, err := n.Returned(t.Context(), nobody); err == nil || errors.Is(err, email.ErrNobody) != known {
			t.Errorf("rows that lack %d records say of an address that nobody has: %v", lacks, err)
		}
	}
}

// newer puts a record on the log that a newer version wrote, and has n hold it.
func (n *node) newer(t testing.TB) {
	t.Helper()
	payload, err := emaildomain.Encode(emaildomain.Record{Envelope: emaildomain.Envelope{Needs: []string{"Change.Later"},
		OpID: "newer", Subject: emaildomain.BookSubject(), Op: emaildomain.OpChange, Writer: "node-newer"}, Mutation: []byte(`{}`)})
	if err != nil {
		t.Fatalf("encode a newer version's record: %v", err)
	}
	if _, _, err := n.log.Append(t.Context(), emaildomain.BookSubject().Wire(), "newer", nil, n.signer.Seal(payload)); err != nil {
		t.Fatalf("append it: %v", err)
	}
	n.caughtUp(t)
}

// A SERVER THAT CAN'T READ A RECORD ANSWERS NOTHING, for as long as it holds it. The record
// of a newer version may be an email, a count or a deletion, so what these rows say of any
// email may be wrong, and a decision made on them would be on the log for good.
//
// Mutation: ask with Set in Log.read, or decide without vouched.
func TestAServerThatCannotReadARecordAnswersNothing(t *testing.T) {
	t.Parallel()
	n, _ := open(t)
	id := n.accepted(t, 1)
	n.newer(t)
	calls := map[string]func() error{
		"Look":     func() error { _, err := n.Look(t.Context(), arrival(t, 2)); return err },
		"Take":     func() error { _, err := n.Take(t.Context(), arrival(t, 2)); return err },
		"Returned": func() error { _, err := n.Returned(t.Context(), address(t, "engine.x@agents.example.com")); return err },
		"Write":    func() error { _, err := n.Write(t.Context(), answer(id)); return err },
		"Said":     func() error { _, _, err := n.rows.Said(t.Context(), id); return err },
		"Close":    func() error { return n.Close(t.Context(), id, false) },
		"Due":      func() error { _, err := n.Due(t.Context(), email.Ripe{States: email.States, Most: 1}); return err },
		"Claim": func() error {
			_, err := n.Claim(t.Context(), email.Message{ID: id, State: email.StateChecking}, "a")
			return err
		},
		"Ahead":    func() error { return n.Ahead(t.Context(), id, "a") },
		"End":      func() error { return n.End(t.Context(), id, "a", email.Outcome{State: email.StateHanded}) },
		"Body":     func() error { _, err := n.Body(t.Context(), id); return err },
		"Original": func() error { _, err := n.Original(t.Context(), id); return err },
		"List":     func() error { _, _, err := n.List(t.Context(), email.Filter{}); return err },
		"Used":     func() error { _, err := n.Used(t.Context()); return err },
		"Delete":   func() error { _, err := n.Delete(t.Context(), email.Filter{Agent: "maya"}); return err },
	}
	for name, call := range calls {
		err := call()
		var refused *statelog.Refused
		if err == nil || errors.Is(err, email.ErrLost) || errors.Is(err, email.ErrNobody) ||
			!errors.As(err, &refused) && !errors.Is(err, statelog.ErrUnavailable) {
			t.Errorf("%s answered %v, want that this server can't say", name, err)
		}
	}
	if got := len(n.payloads(t)); got != 2 {
		t.Errorf("the log holds %d records, want the two from before", got)
	}
}

// AN EMAIL OF WHICH NOBODY CAN SAY WHETHER IT IS ON THE LOG IS NOT TAKEN: its sender's
// server is told to come again, and hears then that it was. Told yes, it would bring it no
// more, and the email might be nowhere.
//
// Mutation: answer a decision's standing in filed whatever became of the record, or
// take statelog.OutcomeUnknown for written in Log.decide.
func TestAnEmailNobodyCanVouchForIsNotTaken(t *testing.T) {
	t.Parallel()
	n, _ := open(t)
	found := n.answers.lose()
	if s, err := n.Take(t.Context(), arrival(t, 1)); !errors.Is(err, emaildomain.ErrUnsure) || !reflect.DeepEqual(s, email.Standing{}) {
		t.Errorf("an email whose record nobody answered for: %+v, %v", s, err)
	}
	found()
	n.caughtUp(t)
	in := n.accepted(t, 1)
	if got := len(n.payloads(t)); got != 1 {
		t.Errorf("the log holds %d records, want the first one alone", got)
	}
	found = n.answers.lose()
	draft := answer(in)
	if s, err := n.Write(t.Context(), draft); !errors.Is(err, emaildomain.ErrUnsure) || !reflect.DeepEqual(s, email.Standing{}) {
		t.Errorf("an answer whose record nobody answered for: %+v, %v", s, err)
	}
	found()
	n.caughtUp(t)
	if s, err := n.Write(t.Context(), draft); err != nil || s.ID != draft.ID || s.State != email.StateChecking {
		t.Errorf("the same call again: %+v, %v", s, err)
	}
	if sent, _, err := n.List(t.Context(), email.Filter{States: []email.State{email.StateChecking}}); err != nil || len(sent) != 1 {
		t.Errorf("%d answers wait for their check, %v; want the one", len(sent), err)
	}
}

// WHAT AN EMAIL SAYS IS READ WHERE NOBODY CAN SAY WHAT THE LIMITS ARE, since it depends on
// none, and so is a list, and one is erased there. What does depend on them is refused, and never
// taken for a company without any.
//
// Mutation: ask for the limits in Log.read, for a list or for a deletion, or pass over their error
// in Log.judge or Log.decide.
func TestWhatAnEmailSaysNeedsNoLimits(t *testing.T) {
	t.Parallel()
	n, _ := open(t)
	in := n.accepted(t, 1)
	n.noLimits.Store(true)
	if body, err := n.Body(t.Context(), in); err != nil || body.Text != "Text 1" {
		t.Errorf("Body: %+v, %v", body, err)
	}
	if shown, _, err := n.List(t.Context(), email.Filter{}); err != nil || len(shown) != 1 || shown[0].ID != in {
		t.Errorf("List: %+v, %v", shown, err)
	}
	if _, err := n.Await(t.Context(), in); err != nil {
		t.Errorf("Await: %v", err)
	}
	if _, err := n.Returned(t.Context(), address(t, "engine.x@agents.example.com")); !errors.Is(err, email.ErrNobody) {
		t.Errorf("Returned: %v", err)
	}
	for name, call := range map[string]func() error{
		"Look": func() error { _, err := n.Look(t.Context(), arrival(t, 2)); return err },
		"Take": func() error { _, err := n.Take(t.Context(), arrival(t, 2)); return err },
		"Due":  func() error { _, err := n.Due(t.Context(), email.Ripe{States: email.States, Most: 1}); return err },
		"Used": func() error { _, err := n.Used(t.Context()); return err },
		"End":  func() error { return n.End(t.Context(), in, "", email.Outcome{State: email.StateHanded}) },
	} {
		if err := call(); !errors.Is(err, errNoLimits) {
			t.Errorf("%s: %v, want that nobody can say what the limits are", name, err)
		}
	}
	if got := len(n.payloads(t)); got != 1 {
		t.Errorf("the log holds %d records, want the one email", got)
	}
	if gone, err := n.Delete(t.Context(), email.Filter{ID: in}); err != nil || gone != 1 {
		t.Errorf("Delete: %d went, %v", gone, err)
	}
}

// AN END WAITS FOR NOBODY WHO ASKS HOW MUCH ROOM THERE IS, though a process makes one decision after the
// other: that an agent was woken is written down while the file store still says nothing to somebody else.
//
// Mutation: ask for the room under the turn in Log.decide, or at an end too.
func TestAnEndWaitsForNobodyWhoAsksForTheRoom(t *testing.T) {
	t.Parallel()
	n, _ := open(t)
	in := n.accepted(t, 1)
	keys := func(context.Context) (*emaildomain.Keys, error) { return testKeys(t), nil }
	var log *emaildomain.Log
	asked, ended := 0, errors.New("it wasn't tried")
	log, err := emaildomain.NewLog(emaildomain.Options{Publisher: n.publisher, Reader: n.reader, Keys: keys, MakeKeys: keys,
		Clock:  func(context.Context) (time.Time, error) { return monday, nil },
		Limits: func(context.Context) (book.Limits, error) { return atMonday(), nil },
		Room: func(ctx context.Context) (int64, error) {
			if asked++; asked == 1 {
				_, ended = log.End(ctx, in, "", email.Outcome{State: email.StateHanded})
			}
			return 1 << 30, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), time.Minute) // or a wait for its turn would have no end
	defer stop()
	if _, err := log.Close(ctx, in, false); err != nil || ended != nil || asked != 1 {
		t.Errorf("an end while somebody asks for the room: %v; the room was asked for %d times, want once; and the other decision: %v",
			ended, asked, err)
	}
}

// ONE PROCESS DECIDES ONE EMAIL AFTER THE OTHER, and whoever stops waiting for his turn
// leaves. Many at once would race each other at the broker, each round a decision made in
// vain, and those that lose too often would lose their email.
//
// Mutation: decide without waiting for the turn in Log.decide, or wait whatever becomes of
// the context.
func TestOneProcessDecidesOneAfterTheOther(t *testing.T) {
	t.Parallel()
	n, _ := open(t)
	inside, goOn, first := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		first <- n.Decide(t.Context(), nil, func(book.View, book.Limits) (book.Change, error) {
			close(inside)
			<-goOn
			return book.Change{}, nil
		})
	}()
	<-inside
	ctx, leave := context.WithCancel(t.Context())
	leave()
	if err := n.Decide(ctx, nil, func(book.View, book.Limits) (book.Change, error) {
		t.Error("it decides while another decision is made")
		return book.Change{}, nil
	}); !errors.Is(err, context.Canceled) {
		t.Errorf("whoever left before his turn hears %v", err)
	}
	close(goOn)
	if err := <-first; err != nil {
		t.Fatalf("the first decision: %v", err)
	}
	// More than a decision that loses each time may lose, and fewer than a new domain sends.
	const many = 40
	var wg sync.WaitGroup
	for i := range many {
		wg.Go(func() {
			if s, err := n.Take(t.Context(), arrival(t, i)); err != nil || s.State != email.StateAccepted {
				t.Errorf("one of %d at once: %+v, %v", many, s, err)
			}
		})
	}
	wg.Wait()
}
