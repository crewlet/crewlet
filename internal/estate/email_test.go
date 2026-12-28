package estate

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/emaildomain"
)

// THE FACADE ASKS EXACTLY THE EMAIL LOG'S OPERATIONS, each method one of its own, and a node that
// publishes nothing answers none that changes something.
//
// Mutation: point Emails.Ahead at opEmailClaim, or have a write asked of the half's reader.
func TestTheEmailFacadeAsksExactlyTheEmailOperations(t *testing.T) {
	t.Parallel()
	r, asker := atlasRouter(t)
	facade := reflect.ValueOf(r.Emails())
	got := map[string]bool{}
	for i := range facade.NumMethod() {
		m := facade.Method(i)
		in := []reflect.Value{reflect.ValueOf(t.Context())}
		for j := 1; j < m.Type().NumIn(); j++ {
			in = append(in, reflect.Zero(m.Type().In(j)))
		}
		before := len(asker.requests())
		m.Call(in)
		sent := asker.requests()[before:]
		if name := facade.Type().Method(i).Name; len(sent) != 1 {
			t.Errorf("%s asked %d operations, want one", name, len(sent))
		} else if op := opened(sent[0].payload).Op; got[op] {
			t.Errorf("%s asks %s, which another method does", name, op)
		} else {
			got[op] = true
		}
	}
	want := map[string]bool{}
	for name, spec := range registry {
		if spec.domain != emailDomain {
			continue
		}
		if want[name] = true; spec.class == opRead {
			continue
		}
		reads := Backend{Email: EmailHalf{Reader: &emaildomain.Log{}}}
		if _, err := spec.run(t.Context(), reads, nil, reflect.Zero(spec.args).Interface()); !errors.Is(err, errNoHalf) {
			t.Errorf("a node that publishes nothing answers %s with %v", name, err)
		}
	}
	if len(want) == 0 || !maps.Equal(got, want) {
		t.Errorf("the facade asks %v, want exactly %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}
}

// WHAT THE BOOK SAYS IN AN ERROR IS SAID ON EVERY NODE. A step that is another server's ends the
// step, an address that stands for nobody is refused to its sender, and a deletion of everything
// is a mistake: read as a fault, the first two would be tried for ever.
//
// Mutation: leave one of them out of estate's sentinels.
func TestWhatTheBookOfEmailsSaysInAnErrorCrosses(t *testing.T) {
	t.Parallel()
	for _, err := range []error{email.ErrLost, email.ErrNobody, book.ErrNoFilter, emaildomain.ErrUnsure, emaildomain.ErrConflict} {
		if got := throughWire(t, err); !errors.Is(got, err) {
			t.Errorf("%v crossed as %v", err, got)
		}
	}
}
