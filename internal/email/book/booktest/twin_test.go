package booktest_test

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/book/booktest"
)

func inMemory(_ *testing.T, l func() book.Limits) booktest.Book { return booktest.New(l) }

func TestTheBookInMemory(t *testing.T) {
	t.Parallel()
	booktest.Run(t, inMemory)
}

// What a store on a disk plays a few of, the one in memory plays many of.
func TestNoHistoryLosesAnAcceptedEmail(t *testing.T) {
	t.Parallel()
	booktest.Histories(t, inMemory, 600)
}

// A longer run: go test -fuzz FuzzHistories -fuzztime 10m ./internal/email/book/booktest
func FuzzHistories(f *testing.F) {
	f.Add([]byte("\x01\x00\x00\x0a\x00\x00\x07\x02\x00\x07\x04\x00"))
	f.Fuzz(func(t *testing.T, steps []byte) {
		if len(steps) > 3*400 {
			return // a longer one shows nothing that two shorter ones don't
		}
		booktest.Play(t, inMemory, steps)
	})
}

// EVERY STORE IS TRIED ON EVERY STEP: the suite takes each one that is in the table of the
// book, so there is none in it that no email can take, and none that nobody has tried.
func TestTheSuiteTakesEveryStep(t *testing.T) {
	t.Parallel()
	taken := &steps{taken: map[book.Arrow]bool{}}
	t.Run("suite", func(t *testing.T) {
		booktest.Run(t, func(_ *testing.T, l func() book.Limits) booktest.Book {
			return &noted{Book: booktest.New(l), steps: taken, before: map[uuid.UUID]email.Message{}}
		})
	})
	for _, a := range book.Arrows() {
		why := a.Why
		if a.Why = ""; !taken.taken[a] {
			t.Errorf("no email of the suite goes from %q to %q by %q: %s", a.From, a.To, a.By, why)
		}
	}
}

type steps struct {
	mu    sync.Mutex
	taken map[book.Arrow]bool
}

// noted is a book that notes which steps the emails in it take.
type noted struct {
	booktest.Book
	steps  *steps
	mu     sync.Mutex
	before map[uuid.UUID]email.Message
}

// note calls a verb, which returns the email it was about, and compares the book with what
// it was before. One that a verb about another email only puts off has taken a step as well.
func (n *noted) note(ctx context.Context, by book.Verb, call func() (uuid.UUID, error)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	at, err := call()
	list, _, _ := n.List(ctx, email.Filter{})
	now := map[uuid.UUID]email.Message{}
	for _, m := range list {
		now[m.ID] = m
	}
	n.steps.mu.Lock()
	defer n.steps.mu.Unlock()
	for id, m := range now {
		if old := n.before[id]; old.State != m.State || !old.Due.Equal(m.Due) || old.Reason != m.Reason || id == at && err == nil {
			n.steps.taken[book.Arrow{From: old.State, To: m.State, By: by}] = true
		}
	}
	for id, old := range n.before {
		if now[id].State == "" {
			n.steps.taken[book.Arrow{From: old.State, By: by}] = true
		}
	}
	n.before = now
}

func (n *noted) Take(ctx context.Context, a email.Arrival) (s email.Standing, err error) {
	n.note(ctx, book.VerbTake, func() (uuid.UUID, error) {
		s, err = n.Book.Take(ctx, a)
		return s.ID, err
	})
	return s, err
}

func (n *noted) Write(ctx context.Context, d email.Draft) (s email.Standing, err error) {
	n.note(ctx, book.VerbWrite, func() (uuid.UUID, error) {
		s, err = n.Book.Write(ctx, d)
		return uuid.Nil, err
	})
	return s, err
}

func (n *noted) Close(ctx context.Context, id uuid.UUID, noMail bool) (err error) {
	n.note(ctx, book.VerbClose, func() (uuid.UUID, error) {
		err = n.Book.Close(ctx, id, noMail)
		return uuid.Nil, err
	})
	return err
}

func (n *noted) Claim(ctx context.Context, seen email.Message, by string) (m email.Message, err error) {
	n.note(ctx, book.VerbClaim, func() (uuid.UUID, error) {
		m, err = n.Book.Claim(ctx, seen, by)
		return seen.ID, err
	})
	return m, err
}

func (n *noted) Ahead(ctx context.Context, id uuid.UUID, by string) (err error) {
	n.note(ctx, book.VerbAhead, func() (uuid.UUID, error) {
		err = n.Book.Ahead(ctx, id, by)
		return id, err
	})
	return err
}

func (n *noted) End(ctx context.Context, id uuid.UUID, by string, o email.Outcome) (err error) {
	n.note(ctx, book.VerbEnd, func() (uuid.UUID, error) {
		err = n.Book.End(ctx, id, by, o)
		return id, err
	})
	return err
}

// Delete deletes the emails of an agent that has gone one agent at a time, and what goes on
// without it has taken a step as well.
func (n *noted) Delete(ctx context.Context, f email.Filter) (deleted int, err error) {
	had, _, _ := n.List(ctx, email.Filter{Agent: f.Agent})
	n.note(ctx, book.VerbDelete, func() (uuid.UUID, error) {
		deleted, err = n.Book.Delete(ctx, f)
		return uuid.Nil, err
	})
	if f.Agent == "" || err != nil {
		return deleted, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, m := range had {
		if n.before[m.ID].State == m.State {
			n.steps.mu.Lock()
			n.steps.taken[book.Arrow{From: m.State, To: m.State, By: book.VerbDelete}] = true
			n.steps.mu.Unlock()
		}
	}
	return deleted, nil
}
