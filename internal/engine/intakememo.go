package engine

import (
	"maps"
	"slices"
	"sync"
)

// maxIntakeAsks is the most decisions one seat is asked for between two changes
// of the runs it is working on: sixteen different pieces of work it put off in
// one stretch say what the seventeenth would be told, so the rest wait unasked
// until one of the runs stops working, or start where they wait no longer, and a
// meet's call is declined.
const maxIntakeAsks = 16

// intakeMemo is what each seat weighed on this node (intake.go), so that no
// message is asked about twice beside the same runs, none waits past the runs
// it was first weighed beside, and a writer's newer message of a conversation
// never runs before their waiting one. KEPT UNTIL THE MESSAGE IS GONE
// ([Engine.deliveryGone]) or its seat let go, never only until its turn starts or
// a run takes it ([Engine.tookOver]): a launch refused hands it back, and so may
// the run, and weighed anew each time it might wait for good. One a run took is
// kept past its delivery, until that run has ended: its ending may publish a copy.
type intakeMemo struct {
	mu    sync.Mutex
	seats map[string]*seatIntake
}

// seatIntake is one seat's: the runs working when it was last asked, how many
// decisions it was asked for beside them, each message it weighed, and how many
// it ever has.
type seatIntake struct {
	working []string
	asked   int
	waits   map[string]intakeWait
	kept    int
}

// intakeWait is one message its seat weighed: the partition its inbox drains it
// in ([notify.KeyOf]), its place among the seat's, the runs working when it was
// first weighed, those it was last put off beside, nil for one not decided on,
// whether it was let start, which ends its waiting by the seat's choice, and the
// turn whose run has it, which ends that until the run hands it back.
type intakeWait struct {
	partition   string
	place       int
	first, last []string
	started     bool
	taker       string
}

// waits reports whether w waits by its seat's choice.
func (w intakeWait) waits() bool { return !w.started && w.taker == "" }

// intakeStep is what a delivery meets before anybody is asked about it.
type intakeStep int

const (
	// intakeAsk: the seat is asked.
	intakeAsk intakeStep = iota
	// intakeStarted: a message of it was let start before, so it starts.
	intakeStarted
	// intakeDue: every run a message of it first waited on has stopped working,
	// so it waits no longer: it starts, or a run it is part of the work of has it.
	intakeDue
	// intakeUnchanged: the seat put it off beside these very runs, or an earlier
	// message of its partition waits, so it goes on waiting.
	intakeUnchanged
	// intakeRegroup: it is new and an earlier message of its partition waits, so
	// both are handed back to be weighed as one delivery.
	intakeRegroup
	// intakeSpent: the seat was asked [maxIntakeAsks] times beside these runs,
	// so it waits unasked.
	intakeSpent
)

// next is the step of handle's delivery of the messages ids, of partition,
// while working, sorted, is what the seat works on. Every step but [intakeStarted]
// records what it weighed, and [intakeAsk] counts one decision asked.
func (m *intakeMemo) next(handle string, ids []string, partition string, working []string) intakeStep {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.besideLocked(handle, working)
	known, unchanged, place, due := 0, 0, s.kept, false
	for _, id := range ids {
		w, waits := s.waits[id]
		if !waits {
			continue
		}
		w.taker = "" // Here to be weighed, it is no run's.
		s.waits[id] = w
		if w.started {
			return intakeStarted
		}
		due = due || !slices.ContainsFunc(w.first, func(run string) bool { return slices.Contains(working, run) })
		known++
		place = min(place, w.place)
		if slices.Equal(w.last, working) {
			unchanged++
		}
	}
	behind := s.waitsBefore(partition, place, ids)
	switch {
	case due:
		s.keep(ids, partition, working, nil)
		return intakeDue
	case behind && known < len(ids):
		s.keep(ids, partition, working, nil)
		return intakeRegroup
	case behind, unchanged == len(ids):
		return intakeUnchanged
	case s.asked >= maxIntakeAsks:
		s.keep(ids, partition, working, working)
		return intakeSpent
	}
	s.keep(ids, partition, working, nil)
	s.asked++
	return intakeAsk
}

// asks counts one decision handle's seat is asked for beside working, sorted, of a
// meet's call or of work that waits no longer; false where it was asked
// [maxIntakeAsks] beside them already.
func (m *intakeMemo) asks(handle string, working []string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.besideLocked(handle, working)
	if s.asked >= maxIntakeAsks {
		return false
	}
	s.asked++
	return true
}

// besideLocked is handle's seat working on working, sorted: a change of its runs
// starts the count of what it was asked over. Under mu.
func (m *intakeMemo) besideLocked(handle string, working []string) *seatIntake {
	if m.seats == nil {
		m.seats = map[string]*seatIntake{}
	}
	s := m.seats[handle]
	if s == nil {
		s = &seatIntake{waits: map[string]intakeWait{}}
		m.seats[handle] = s
	}
	if !slices.Equal(s.working, working) {
		s.working, s.asked = working, 0
	}
	return s
}

// waitsBefore reports whether a message of partition other than ids, kept
// before place, waits.
func (s *seatIntake) waitsBefore(partition string, place int, ids []string) bool {
	for id, w := range s.waits {
		if w.waits() && w.partition == partition && w.place < place && !slices.Contains(ids, id) {
			return true
		}
	}
	return false
}

// keep records ids weighed: beside working where they were not before, and last
// put off beside last.
func (s *seatIntake) keep(ids []string, partition string, working, last []string) {
	for _, id := range ids {
		w, waits := s.waits[id]
		if !waits {
			w = intakeWait{partition: partition, place: s.kept, first: working}
			s.kept++
		}
		if last != nil {
			w.last = last
		}
		s.waits[id] = w
	}
}

// wait records that handle's seat put ids off beside working.
func (m *intakeMemo) wait(handle string, ids []string, partition string, working []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.seats[handle]; s != nil {
		s.keep(ids, partition, working, working)
	}
}

// start records that handle's delivery of ids starts: what the seat weighed of
// it is not weighed again, and holds none of its conversation back.
func (m *intakeMemo) start(handle string, ids []string) {
	m.mark(handle, ids, func(w *intakeWait) { w.started = true })
}

// take records that turn's run, of handle's seat, took ids: until it hands them back
// ([intakeMemo.handBack]) they hold none of their conversation back. They are then
// weighed again, their writer told anew, to wait no longer than the runs they were
// first weighed beside.
func (m *intakeMemo) take(handle string, ids []string, turn string) {
	m.mark(handle, ids, func(w *intakeWait) { w.taker, w.last = turn, nil })
}

// handBack records that the run that took ids of handle's seat handed them back:
// they wait again AT ONCE, though their inbox keeps them until that run has left, or
// their writer's newer message would run ahead of them meanwhile.
func (m *intakeMemo) handBack(handle string, ids []string) {
	m.mark(handle, ids, func(w *intakeWait) { w.taker = "" })
}

// copied records that the run that took message id of handle's seat gives it back
// as a copy, as, its delivery being gone: the copy waits in its place from now on,
// before it is on the inbox, or their writer's newer message would run ahead of it.
func (m *intakeMemo) copied(handle, id, as string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.seats[handle]
	if s == nil {
		return
	}
	if w, weighed := s.waits[id]; weighed {
		w.taker = ""
		s.waits[as] = w
		delete(s.waits, id)
	}
}

// ended drops what turn's run took of handle's messages and did not hand back.
func (m *intakeMemo) ended(handle, turn string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.seats[handle]; s != nil {
		maps.DeleteFunc(s.waits, func(_ string, w intakeWait) bool { return w.taker == turn })
	}
}

// mark sets, with set, each of ids that handle's seat weighed.
func (m *intakeMemo) mark(handle string, ids []string, set func(*intakeWait)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.seats[handle]
	if s == nil {
		return
	}
	for _, id := range ids {
		if w, weighed := s.waits[id]; weighed {
			set(&w)
			s.waits[id] = w
		}
	}
}

// forget drops ids of handle: they are gone, less those a run has until it ends
// ([intakeMemo.ended]).
func (m *intakeMemo) forget(handle string, ids []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.seats[handle]; s != nil {
		for _, id := range ids {
			if s.waits[id].taker == "" {
				delete(s.waits, id)
			}
		}
	}
}

// forgetSeat drops everything of handle: this node no longer runs the seat, and
// its next holder is handed its mail again.
func (m *intakeMemo) forgetSeat(handle string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.seats, handle)
}

// waiting is every seat with a message waiting by its own choice, sorted.
func (m *intakeMemo) waiting() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for handle, s := range m.seats {
		for _, w := range s.waits {
			if w.waits() {
				out = append(out, handle)
				break
			}
		}
	}
	slices.Sort(out)
	return out
}
