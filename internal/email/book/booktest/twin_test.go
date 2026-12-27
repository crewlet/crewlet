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

// What a store on a disk plays a few of, the one in memory plays many of.
func TestNoHistoryLosesAnAcceptedEmail(t *testing.T) {
	t.Parallel()
	booktest.Histories(t, inMemory, 1500)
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
