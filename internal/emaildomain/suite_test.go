package emaildomain_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/book/booktest"
	"github.com/crewlet/crewlet/internal/emaildomain"
)

var _ booktest.Book = (*emaildomain.Book)(nil)

// THE BOOK ON THE LOG KEEPS EVERY RULE OF THE BOOK, over rows, records and a broker, as
// the one in memory does: what is tested against that one is tested against this.
func TestTheBookOnTheLogKeepsEveryRuleOfTheBook(t *testing.T) {
	t.Parallel()
	booktest.Run(t, func(t *testing.T, limits func() book.Limits) booktest.Book {
		return newNode(t, broker(t), "node-a", &memFiles{}, limits).Book
	})
}
