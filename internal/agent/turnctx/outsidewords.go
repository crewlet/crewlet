package turnctx

import (
	"sync"

	"github.com/crewlet/crewlet/internal/events/types"
)

// OutsideWords is whose words from outside the company a turn was shown since it began: an outsider's, who
// has answered in the email conversation that the turn is on (internal/agent/builtin's EmailPast). Every call
// of the turn is held to them from then as if its carrier had brought them ([Turn.WordsOf]), which only ever
// takes from what it may do.
//
// In memory for the segment's life, shared by derived Turns as [Seen] is. A RESUMED SEGMENT STARTS WITH NONE:
// they stand on the run's row before the turn is shown them, and so on the carrier it is resumed with. Nil has
// none and takes none, so its turn is shown none.
type OutsideWords struct {
	mu sync.Mutex
	of string
}

// NewOutsideWords is for a turn that was shown none yet.
func NewOutsideWords() *OutsideWords { return &OutsideWords{} }

// Came says that the words of the outsider that of names came to the turn.
func (w *OutsideWords) Came(of string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.of = of
}

// Of is whose came, "" for nobody's.
func (w *OutsideWords) Of() string {
	if w == nil {
		return ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.of
}

// WordsOf is whose words from outside the company are in the turn's work by now ([types.WorkingFor.WordsOf]):
// those that came with it, and those that it was shown since ([Turn.OutsideWords]). "" for nobody's, and in
// the outsider's own turn.
func (t *Turn) WordsOf() string {
	if t == nil {
		return ""
	}
	if w := types.WithWords(t.WorkingFor, t.Handle(), t.OutsideWords.Of()); w != nil {
		return w.WordsOf
	}
	return ""
}
