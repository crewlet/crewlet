package booktest_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/book/booktest"
)

func inMemory(_ *testing.T, l func() book.Limits) booktest.Book { return booktest.New(l) }

func TestTheBookInMemory(t *testing.T) {
	t.Parallel()
	booktest.Run(t, inMemory)
}

// What a store on a disk plays a few of, the one in memory plays many of. They take every
// step there is, so each of them has been tried with a death before it and behind it.
func TestNoHistoryLosesAnAcceptedEmail(t *testing.T) {
	t.Parallel()
	walked := booktest.Histories(t, inMemory, 1500)
	if t.Failed() {
		return
	}
	for _, a := range book.Arrows() {
		t.Logf("%6d from %q to %q by %q", walked[book.Arrow{From: a.From, To: a.To, By: a.By}], a.From, a.To, a.By)
	}
}

// A longer run: go test -fuzz FuzzHistories -fuzztime 10m ./internal/email/book/booktest
func FuzzHistories(f *testing.F) {
	f.Add([]byte("\x00\x05\x01\x03\x00\x00\x03\x00\x00\x03\x00\x01"))
	f.Fuzz(func(t *testing.T, steps []byte) {
		if len(steps) > 3*400 {
			return // a longer one shows nothing that two shorter ones don't
		}
		booktest.Play(t, inMemory, steps)
	})
}
