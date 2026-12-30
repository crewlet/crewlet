package ask

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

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

// Failing is a question without an answer because the vendor answered the program with an
// error of its own.
type Failing struct {
	Err *host.RunError

	// No is what it answered.
	No *call.Error
}

func (f *Failing) Error() string { return f.Err.Error() }

// Unwrap is the run's own error.
func (f *Failing) Unwrap() error { return f.Err }

// Heard is what a run heard of the vendor. AN ANSWER IS THE PROGRAM'S WORD, and may rest on
// nothing that the vendor said: a program that has nothing to ask yet says that all is well.
type Heard struct {
	// Anything says that the vendor answered a request of the run's, whatever it said.
	Anything bool

	// Silent is a request that it did not answer, nil where there was none.
	Silent *call.Error

	// none are all that came to nothing, and late is one that the run still waited for as its
	// time ended.
	none []*call.Error
	late *call.Error

	// failing are the vendor's errors of its own, and well says that it answered another
	// request without one.
	failing []*call.Error
	well    bool
}

// Failed is the vendor's error of its own that something in a run failed for, why being the
// program's words for that, and nil where it failed for something else.
func (h Heard) Failed(why string) *call.Error { return failedFor(h.failing, h.well, why) }

// Fault is run, which something failed with, with what the vendor did where that is behind it:
// it gave no answer ([Unreached]), or an error of its own ([Failing]).
func (h Heard) Fault(run *host.RunError, why string) error {
	if no := h.Behind(why); no != nil {
		return &Unreached{Err: run, No: no}
	}
	if no := h.Failed(why); no != nil {
		return &Failing{Err: run, No: no}
	}
	return run
}

// Behind is the request without an answer that something in a run failed for, why being the
// program's words for that, and nil where it failed for something else: the request that why
// repeats, or the one that the time ran out on. WHERE THE VENDOR SAID NOTHING AT ALL it is any,
// whatever words the program has of its own.
func (h Heard) Behind(why string) *call.Error {
	if no := repeated(h.none, why); no != nil {
		return no
	}
	if h.Anything {
		return h.late
	}
	return h.Silent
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
	late *call.Error

	failing []*call.Error
	well    bool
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

// answered notes how the vendor answered r, where it did: with answer, or with one that came
// to err. The program is handed an error of the vendor's as any answer, and words it itself.
func (s *silence) answered(r protocol.Request, answer *call.Answer, err error) {
	status, outcome := 0, module.Outcome("")
	if no, ok := errors.AsType[*call.Error](err); ok {
		status, outcome = no.Status, no.Outcome
	} else if err == nil {
		status, outcome = answer.Status, answer.Outcome
	}
	if status == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case outcome != module.Down:
		s.well = true
	case len(s.failing) < maxSilent:
		address, _, _ := strings.Cut(r.URL, "?")
		s.failing = append(s.failing, &call.Error{Method: r.Method, Address: address, Outcome: outcome, Status: status})
	}
}

// failed is the vendor's error that a program gave up with as why, nil where it failed for
// something else.
func (s *silence) failed(why string) *call.Error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return failedFor(s.failing, s.well, why)
}

// failedFor is the one of failing that why tells of, by its status, since the words are the
// program's own. WHERE THE VENDOR ANSWERED NOTHING ELSE (well) it is any, whatever they are.
func failedFor(failing []*call.Error, well bool, why string) *call.Error {
	words := strings.FieldsFunc(why, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	for _, no := range failing {
		if !well || slices.Contains(words, strconv.Itoa(no.Status)) {
			return no
		}
	}
	return nil
}

// behind is the request that a program gave up with as why, nil where it failed for
// something else. IT IS THE PROGRAM'S OWN WORD, which repeats what the engine told it: one
// that did without an answer and failed later for another reason is no vendor out of reach.
func (s *silence) behind(why string) *call.Error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return repeated(s.none, why)
}

// repeated is the one of none that why repeats.
func repeated(none []*call.Error, why string) *call.Error {
	for _, no := range none {
		if strings.Contains(why, no.Error()) {
			return no
		}
	}
	return nil
}

// end notes what the run was still waiting for, where its time is over. IT IS CALLED AS THE
// PROGRAM HAS SPOKEN: the run's end cuts off whatever a program left on its way, and that is
// no vendor which let the time run out.
func (s *silence) end() {
	if !s.over() {
		return
	}
	late := s.atEnd()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.late = late
}

// heard is what the run heard, anything saying whether the vendor answered at all.
func (s *silence) heard(anything bool) Heard {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := Heard{Anything: anything, Silent: s.late, none: slices.Clone(s.none), late: s.late,
		failing: slices.Clone(s.failing), well: s.well}
	if len(h.none) > 0 {
		h.Silent = h.none[0]
	}
	return h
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
