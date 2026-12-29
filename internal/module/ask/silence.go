package ask

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
)

// Unreached is a question without an answer because the vendor gave the program none: a
// request of the program's that nobody answered is what it gave up with, or was still
// waiting for as its time ended.
type Unreached struct {
	Err *host.RunError

	// No is that request, as the engine saw it end.
	No *call.Error
}

func (u *Unreached) Error() string { return u.Err.Error() }

// Unwrap is the run's own error.
func (u *Unreached) Unwrap() error { return u.Err }

// Said is what the program gave up with.
func (u *Unreached) Said() string { return u.Err.Why }

// Heard is what a run heard of the vendor. AN ANSWER IS THE PROGRAM'S WORD, and may rest on
// nothing that the vendor said: a program that has nothing to ask yet says that all is well.
type Heard struct {
	// Anything says that the vendor answered a request of the run's, whatever it said.
	Anything bool

	// Silent is a request that it did not answer, nil where there was none.
	Silent *call.Error
}

// maxSilent is how many requests without an answer a run is remembered by. A program that
// goes on past so many gives up with one of the first, or for another reason.
const maxSilent = 32

// silence is what a run asked of the vendor that nobody answered, or not yet. ended is
// closed as the run's time ends, and ending says that it is about to: its program then
// waits no longer ([Question.stops]).
type silence struct {
	ended  <-chan struct{}
	ending func() bool

	mu   sync.Mutex
	open map[*call.Error]bool
	none []*call.Error
}

// over reports that the run's time has ended, or is about to.
func (s *silence) over() bool {
	select {
	case <-s.ended:
		return true
	default:
		return s.ending()
	}
}

// asking notes that r is on its way, until its caller says how it ended.
func (s *silence) asking(r protocol.Request) (ended func(error)) {
	address, _, _ := strings.Cut(r.URL, "?")
	waiting := &call.Error{Method: r.Method, Address: address, Outcome: module.Down, Err: context.DeadlineExceeded}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open == nil {
		s.open = map[*call.Error]bool{}
	}
	s.open[waiting] = true
	return func(err error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		// The end of the run's time ends its requests too, and either is heard first.
		select {
		case <-s.ended:
			if err != nil {
				return
			}
		default:
			if errors.Is(err, context.Canceled) && s.ending() {
				return // its program gave it up with the answer still to come
			}
		}
		delete(s.open, waiting)
		if no, ok := errors.AsType[*call.Error](err); ok && no.Unanswered() && len(s.none) < maxSilent {
			s.none = append(s.none, no)
		}
	}
}

// behind is the request that a program gave up with as why, nil where it failed for
// something else. IT IS THE PROGRAM'S OWN WORD, which repeats what the engine told it: one
// that did without an answer and failed later for another reason is no vendor out of reach.
func (s *silence) behind(why string) *call.Error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, no := range s.none {
		if strings.Contains(why, no.Error()) {
			return no
		}
	}
	return nil
}

// first is the first request that nobody answered, nil where each was.
func (s *silence) first() *call.Error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.none) == 0 {
		return nil
	}
	return s.none[0]
}

// atEnd is a request that a run was still waiting for as its time ended, nil where it was
// the program that took it.
func (s *silence) atEnd() *call.Error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for waiting := range s.open {
		return waiting
	}
	return nil
}
