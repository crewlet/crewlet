package emaildomain_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/book/booktest"
	"github.com/crewlet/crewlet/internal/emaildomain"
)

var _ booktest.Book = (*emaildomain.Book)(nil)

// THE BOOK ON THE LOG KEEPS EVERY RULE OF THE BOOK, as it ships: asked on a node without
// company data, over the estate router, a data node's rows, records and a broker, its files
// sealed in a store. What is tested against the one in memory is tested against this.
func TestTheBookOnTheLogKeepsEveryRuleOfTheBook(t *testing.T) {
	t.Parallel()
	booktest.Run(t, func(t *testing.T, limits func() book.Limits) booktest.Book {
		files, _ := sealedFiles(t)
		b, _ := elsewhere(t, files, newNode(t, broker(t), "node-a", files, limits))
		return b
	})
}
