package metaterm

import (
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// moduleScan is the module's own scan, taken once for the suite.
var moduleScan = sync.OnceValues(func() (*Report, error) {
	root, err := sourcetree.ModuleRoot()
	if err != nil {
		return nil, err
	}
	return Scan(root)
})

// EVERY METADATA REQUEST GOES THROUGH A TERM'S HELPER OR NAMES ITS BOUND
// (#2482). A stream's or consumer's create, update, delete, purge or info is
// file-store work a loaded member takes seconds over; asked with no deadline
// it waits the client's request term, five seconds, and fails as an outage
// while the member is still at it (#2468). Each one is refused with its place.
func TestEveryMetadataRequestGoesThroughATermsHelperOrNamesItsBound(t *testing.T) {
	t.Parallel()
	r, err := moduleScan()
	if err != nil {
		t.Fatal(err)
	}
	if r.Packages == 0 {
		t.Fatal("the scan judged no package")
	}
	for _, refused := range r.Refused {
		t.Error(refused)
	}
	for _, site := range r.Sites {
		t.Errorf("%s reaches the member with the client's five-second request term. Hand it, "+
			"in a function literal, to a jsprovision helper (Lookup, ReadWith or ReadBounded for "+
			"a read; Timing.Write, Place or Ask at AskTerm for a write), or mark its line %s "+
			"<why its bound is its real one>", site, Marker)
	}
}

// A STREAM IS LOOKED UP THROUGH ITS LEADER (#4008): no code takes the client's own
// request for it, which holds the first answer, that of a member whose copy
// stopped among them. A MEMBER'S WORD COUNTS IN ONE PLACE, internal/jsapi's
// SettingsOf, for what the stream is set to and nothing else.
func TestEveryStreamIsLookedUpThroughItsLeader(t *testing.T) {
	t.Parallel()
	r, err := moduleScan()
	if err != nil {
		t.Fatal(err)
	}
	for _, site := range r.FirstAnswers {
		t.Errorf("%s takes the first member's answer for the stream's. Ask jsapi.LookupStream, or "+
			"jsapi.SettingsOf where what it is set to is all that is asked", site)
	}
}
