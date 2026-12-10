package browserapi

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/browser/screen"
)

// toldStream is a stream that keeps every admission of its person's take it
// is told, in order.
type toldStream struct{ told []bool }

func (*toldStream) Ready() <-chan struct{}             { return nil }
func (*toldStream) Take() (screen.Record, bool, error) { return screen.Record{}, false, nil }
func (s *toldStream) SetTakeAdmitted(admitted bool)    { s.told = append(s.told, admitted) }
func (*toldStream) Close()                             {}

// AN OFFER DECIDED BEFORE ITS STREAM STARTS IS NEVER LOST: a stream's hold
// decides whether its person's take is admitted, which may_control is told
// from, from before the watch hands over its stream, so the newest decision is
// handed to the stream as it is attached, and each one made after as it is
// made, in order.
//
// Mutations, each red: attach hands the stream nothing; set keeps nothing
// before a stream is attached.
func TestAnOfferDecidedBeforeItsStreamStartsIsHandedAsItIsAttached(t *testing.T) {
	t.Parallel()
	o := &offered{admitted: false}
	o.set(true)
	st := &toldStream{}
	o.attach(st)
	o.set(false)
	o.set(true)
	if want := []bool{true, false, true}; !slices.Equal(st.told, want) {
		t.Errorf("the stream was told %v, want %v: the decision made before it started, then each after",
			st.told, want)
	}
}
