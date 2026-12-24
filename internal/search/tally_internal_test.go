package search

import (
	"testing"
	"unsafe"

	"github.com/crewlet/crewlet/internal/textindex"
)

// A KEY A TALLY KEEPS IS A COPY OF ITS OWN: one kept as a piece of the list it
// came in would hold the list, thousands of postings long, for as long as the
// search runs, and a slice weighs a key a document ([matchHeldBytes]).
//
// Mutation: keep the key as it came.
func TestATallyKeepsNoPieceOfTheListItRead(t *testing.T) {
	t.Parallel()
	list := "1 40 page:one deployed 1"
	p, err := readPosting(list, textindex.QueryTerm{Term: "deploy"})
	if err != nil {
		t.Fatal(err)
	}
	var found tally
	found.add(p.DocID, 1)
	found.add(p.DocID, 2)
	got := found.best(5)
	if len(got) != 1 || got[0] != (Scored{Key: "page:one", Score: 3}) {
		t.Fatalf("two terms of one document tally as %+v, want one document at 3", got)
	}
	held := uintptr(unsafe.Pointer(unsafe.StringData(got[0].Key)))
	from := uintptr(unsafe.Pointer(unsafe.StringData(list)))
	if held >= from && held < from+uintptr(len(list)) {
		t.Fatal("the key a tally keeps is a piece of the list it was read from")
	}
}

// A LINE THAT IS NO POSTING IS REFUSED, never read as a document that holds the
// term no times: a search that dropped it would answer without a page it was
// told of.
//
// Mutation: read a number that does not parse as nought.
func TestALineThatIsNoPostingIsRefused(t *testing.T) {
	t.Parallel()
	for _, line := range []string{"", "page:one", "two 40 page:one ", "2 forty page:one ", "2 40 page:one"} {
		if p, err := readPosting(line, textindex.QueryTerm{Term: "deploy"}); err == nil {
			t.Errorf("%q reads as the posting %+v", line, p)
		}
	}
	p, err := readPosting("3 40 page:one deployed 1 deploys 2",
		textindex.QueryTerm{Term: "deploy", Forms: []string{"deploys"}})
	if want := (textindex.Posting{DocID: "page:one", Freq: 3, Typed: 2, Length: 40}); err != nil || p != want {
		t.Errorf("a posting with forms reads as %+v (%v), want %+v", p, err, want)
	}
}
