package collect

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
)

// moving says that a store's objects are being moved: new ones go into in, and also may hold others.
type moving struct {
	in   objstore.Backend
	also []objstore.Backend
}

func (m *moving) Kept() objstore.Kept {
	kept := objstore.Kept{In: objstore.Place{Backend: m.in}}
	for _, b := range m.also {
		kept.Also = append(kept.Also, objstore.Place{Backend: b})
	}
	return kept
}

func (m *moving) Putting() (objstore.Place, func()) { return m.Kept().In, func() {} }

func (*moving) Signed(string, time.Time) {}

func (*moving) Landed(context.Context, string) error { return nil }

func (*moving) Moved(context.Context, objstore.Kept) (bool, error) { return false, nil }

// move has h's store keep its objects in a second backend as well, into which new ones go, whose clock is at.
func (h *harness) move(at *clock) (*moving, *backend) {
	h.t.Helper()
	mem := memobj.NewAt(at.Now)
	next := &backend{Backend: mem, mem: mem, lagging: map[string]int{}, asks: map[string]int{},
		hidden: map[string]bool{}, nothing: map[string]error{}}
	m := &moving{in: next, also: []objstore.Backend{h.backend}}
	store, err := objstore.NewStoreKept(m, h.clock.Now)
	if err != nil {
		h.t.Fatal(err)
	}
	if h.c, err = New(Options{Store: store, References: References{h.source}, Now: h.clock.Now}); err != nil {
		h.t.Fatal(err)
	}
	h.store = store
	return m, next
}

// THE AUDIT FINDS A FILE WHEREVER IT IS while the company's are moved, and takes none for lost that is still where it was. Where both
// have it, what a read gets is what counts: the one's that new objects go into. A listing shows the most of them in one request, so what
// it shows is asked about by no name.
//
// Mutation: list the one that new objects go into; have the last one listed win.
func TestTheAuditFindsAFileWhereverItIs(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	still, moved, damaged := h.file("still.md", "where it was"), h.file("moved.md", "in both"), h.file("bent.md", "bent on its way")
	_, next := h.move(h.clock)
	h.c.window = 2 // several windows, each a listing of both
	for o, content := range map[objstore.Object]string{moved: "in both", damaged: "bent"} {
		if err := next.Put(t.Context(), o.Key.Name(), strings.NewReader(content), objstore.PutMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	h.file("new.md", "put since")
	r, err := h.c.Audit(t.Context())
	if err != nil || !r.Completed || r.Referenced != 4 || r.Missing != 0 || r.Damaged != 1 {
		t.Fatalf("audited %+v, %v, want all four there and one of them damaged", r, err)
	}
	if lost := h.c.Status().Audit.Found.MissingFiles; len(lost) != 1 || lost[0].Object != damaged.Key {
		t.Errorf("named %+v, want %s alone", lost, damaged.Key)
	}
	if n := h.backend.asks[still.Key.Name()]; n != 0 {
		t.Errorf("a file that a listing shows was asked about %d times by its name", n)
	}
	h.backend.hide(still.Key.Name())
	h.backend.lagging[still.Key.Name()] = 1 << 20
	if r, err = h.c.Audit(t.Context()); err != nil || r.Missing != 1 {
		t.Errorf("audited %+v, %v once neither has it, want it missing", r, err)
	}
}

// A COLLECTION GOES BY ONE BACKEND THROUGHOUT, whose own clock dates what it lists: new objects may go into another before it is over,
// and what that one holds would be judged by a clock that never dated it. What it deletes is gone from both.
//
// Mutation: list, or sweep, whichever backend new objects go into by then; delete from the one that was listed.
func TestACollectionGoesByOneBackend(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	ahead := &clock{now: h.clock.Now()}
	m, next := h.move(ahead)
	orphan := h.put("an upload whose record never came")
	if err := h.backend.Put(t.Context(), orphan.Name(), strings.NewReader("its copy"), objstore.PutMeta{}); err != nil {
		t.Fatal(err)
	}
	h.clock.advance(PendingGrace + time.Hour)
	ahead.advance(PendingGrace + time.Hour)
	next.begin(objstore.Pending{ID: "nameless", Started: ahead.Now().Add(-PendingGrace - time.Minute)})
	h.backend.begin(objstore.Pending{ID: "elsewhere", Started: ahead.Now().Add(-PendingGrace - time.Minute)})
	next.onClock = func() { m.in, m.also = h.backend, []objstore.Backend{next} }
	r, err := h.c.Collect(t.Context())
	if err != nil || r.Listed != 1 || r.Deleted != 1 || r.Abandoned != 1 {
		t.Fatalf("collected %+v, %v, want one object and one upload", r, err)
	}
	if next.listings() != 1 || h.backend.listings() != 0 || len(next.pendingIDs()) != 0 || len(h.backend.pendingIDs()) != 1 {
		t.Errorf("listed the one whose clock was read %d times and the other %d, whose uploads are now %v and %v",
			next.listings(), h.backend.listings(), next.pendingIDs(), h.backend.pendingIDs())
	}
	for name, b := range map[string]*backend{"the one listed": next, "the other": h.backend} {
		if _, err = b.Backend.Stat(t.Context(), orphan.Name()); err == nil {
			t.Errorf("%s still holds it", name)
		}
	}
}
