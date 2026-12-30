package collect

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
)

// lacking is the files whose objects in lacks by h's rows and more, one that it only didn't answer for with a question mark, and whether every row was
// read.
func (h *harness) lacking(in objstore.Backend, more ...Source) (files []string, whole bool) {
	h.t.Helper()
	whole, err := append(References{h.source}, more...).Lacking(h.t.Context(), in, func(ref objstore.Reference, open bool) error {
		if open {
			ref.NamedBy += "?"
		}
		files = append(files, ref.NamedBy)
		return nil
	})
	if err != nil {
		h.t.Fatal(err)
	}
	slices.Sort(files)
	return files, whole
}

// WHAT A STORE LACKS OF ALL THAT THE ROWS NAME IS HANDED ON: what it doesn't hold, what it holds otherwise than the row says, and what it
// doesn't answer for, whichever way it can be asked. What only its listing leaves out it has. An object that several rows name is one.
//
// Mutations: go by the listing alone; leave out what it holds otherwise, or what it doesn't answer for; say that it answered for that; hand an object on
// for each row.
func TestWhatAStoreLacksOfWhatTheRowsName(t *testing.T) {
	t.Parallel()
	for how, made := range map[string]func(t *testing.T) (h *harness, in objstore.Backend, hide func(name string)){
		"by its listing": func(t *testing.T) (*harness, objstore.Backend, func(string)) {
			h := newHarness(t)
			return h, h.backend, func(name string) { h.backend.hide(name) }
		},
		"range by range": func(t *testing.T) (*harness, objstore.Backend, func(string)) {
			h, r := newRangedHarness(t)
			return h, r, func(name string) { r.hidden[name] = true }
		},
		"name by name": func(t *testing.T) (*harness, objstore.Backend, func(string)) {
			h := newHarness(t)
			h.askByName()
			return h, h.backend, func(string) {}
		},
	} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			h, in, hide := made(t)
			again := &fakeSource{named: map[objstore.Key]objstore.Reference{}}
			h.file("kept.md", "kept")
			hide(h.file("unlisted.md", "there all the same").Key.Name())
			lost, bent, silent := h.file("lost.md", "lost"), h.file("bent.md", "the whole of it"), h.file("silent.md", "no answer")
			again.name(lost, "lost again.md")
			again.name(bent, "bent again.md")
			if err := h.store.Delete(t.Context(), lost.Key); err != nil {
				t.Fatal(err)
			}
			h.backend.Corrupt(bent.Key.Name(), []byte("part"))
			hide(silent.Key.Name())
			h.backend.onStat = func(_ context.Context, name string, _ int) error {
				if name == silent.Key.Name() {
					return errors.New("InternalError: please try again")
				}
				return nil
			}
			files, whole := h.lacking(in, again)
			if want := []string{"ENG/bent.md", "ENG/lost.md", "ENG/silent.md?"}; !whole || !slices.Equal(files, want) {
				t.Errorf("the store lacks %q, with every row read: %v; want %q", files, whole, want)
			}
		})
	}
}

// becoming is a source whose rows are read only once what waited to be one of them has left the records.
type becoming struct {
	*fakeSource
	gone bool
}

func (b *becoming) Barrier(ctx context.Context) (statelog.Position, error) {
	b.gone = true
	return b.fakeSource.Barrier(ctx)
}

// WHAT A COORDINATION RECORD NAMES COUNTS BESIDE THE ROWS, by its key alone: once, where a row has come to name it too, and also where it is
// becoming a row just then. Records that don't answer are never none.
//
// Mutations: go by the rows alone; ask for the records once the rows were read; hand an object on for each that names it; take no answer for
// no records; hand on what the store has.
func TestWhatAStoreLacksOfWhatTheRecordsName(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	kept, waits, both := h.put("kept"), objstore.KeyAt(time.Now()), h.file("both.md", "both").Key
	if err := h.store.Delete(t.Context(), both); err != nil {
		t.Fatal(err)
	}
	rows := &becoming{fakeSource: h.source}
	named := func(context.Context) ([]objstore.Key, error) {
		if rows.gone {
			return nil, nil
		}
		return []objstore.Key{kept, waits, both}, nil
	}
	var lacks []objstore.Reference
	whole, err := References{rows, Records("waiting", named), Records("again", named)}.Lacking(t.Context(), h.backend,
		func(ref objstore.Reference, open bool) error {
			if open {
				t.Errorf("%s is said to have got no answer", ref.Object.Key)
			}
			lacks = append(lacks, ref)
			return nil
		})
	keys := make([]objstore.Key, 0, len(lacks))
	for _, ref := range lacks {
		keys = append(keys, ref.Object.Key)
		if ref.Object.Hash != "" {
			t.Errorf("%s is said to be %s, which no record says", ref.Object.Key, ref.Object.Hash)
		}
	}
	slices.SortFunc(keys, objstore.Key.Compare)
	want := []objstore.Key{waits, both}
	slices.SortFunc(want, objstore.Key.Compare)
	if err != nil || !whole || !slices.Equal(keys, want) {
		t.Errorf("the store lacks %v, with every row read: %v (%v); want %v", keys, whole, err, want)
	}
	silent := errors.New("the coordination store is away")
	if _, err = (References{h.source, Records("waiting", func(context.Context) ([]objstore.Key, error) { return nil, silent })}).Lacking(
		t.Context(), h.backend, func(objstore.Reference, bool) error { return nil }); !errors.Is(err, silent) {
		t.Errorf("without a word from the records it answers %v", err)
	}
}

// ROWS THAT CAN'T ALL BE READ ARE SAID, with what is lacking of the others. Where nobody can say how new they are nothing is.
//
// Mutations: say nothing of it; go by the rows as this node holds them.
func TestWhatAStoreLacksIsNeverGuessed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if err := h.store.Delete(t.Context(), h.file("lost.md", "lost").Key); err != nil {
		t.Fatal(err)
	}
	h.source.incomplete = true
	if files, whole := h.lacking(h.backend); whole || !slices.Equal(files, []string{"ENG/lost.md"}) {
		t.Errorf("with rows that this node can't read the store lacks %q, with every row read: %v", files, whole)
	}
	h.source.barrierErr = errors.New("the log has no leader")
	_, err := References{h.source}.Lacking(t.Context(), h.backend, func(ref objstore.Reference, _ bool) error {
		t.Errorf("%s was handed on", ref.NamedBy)
		return nil
	})
	if !errors.Is(err, h.source.barrierErr) {
		t.Errorf("without a word from the log it answers %v", err)
	}
}

// WHOEVER IS HANDED WHAT IS LACKING MAY END IT, and hears of it as they said it. They are handed nothing more, though the store answers for
// others in the same moment.
//
// Mutations: go on; answer that it was cancelled; hand on what was asked for by then.
func TestWhoeverIsHandedWhatIsLackingMayEndIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for i := range 3 * auditConcurrency {
		if err := h.store.Delete(t.Context(), h.file(fmt.Sprintf("%03d.md", i), "lost").Key); err != nil {
			t.Fatal(err)
		}
	}
	g := newGate()
	h.backend.onStat = func(ctx context.Context, _ string, _ int) error {
		return cmp.Or(g.pass(context.WithoutCancel(ctx)), objstore.ErrNotFound)
	}
	var (
		over   = errors.New("the store is full")
		handed int
		whole  bool
		err    error
		ended  = make(chan struct{})
	)
	go func() {
		defer close(ended)
		whole, err = References{h.source}.Lacking(t.Context(), h.backend, func(objstore.Reference, bool) error {
			handed++
			return over
		})
	}()
	g.waitHeld(t, auditConcurrency)
	close(g.open)
	<-ended
	if whole || !errors.Is(err, over) || errors.Is(err, context.Canceled) || handed != 1 {
		t.Errorf("it answers %v, %v, and %d were handed on", whole, err, handed)
	}
}
