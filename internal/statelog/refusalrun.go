package statelog

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

// ErrStoreUnreadable marks a health nobody could read because THIS NODE'S OWN
// DATABASE did not answer (its eviction row is read from there), which says
// nothing of the broker. Whoever assembles a health wraps that error in it
// ([ReaderDeps.Health]); every other failure is the broker's.
var ErrStoreUnreadable = errors.New("this node could not read its own database")

// UnreadRefusal is what a health nobody could read refuses with: the ONE
// classification, for a read, seat admission and the retention report alike.
func UnreadRefusal(err error) ReadRefusal {
	if errors.Is(err, ErrStoreUnreadable) {
		return RefuseStoreUnreadable
	}
	return RefuseBrokerUnreachable
}

// RefusalRunIdle is how long after its last refusal a run still stands with no
// read of its log and level served or refused since. An hour, because a quiet
// node reads some logs only every few minutes and a shorter one would lose a
// fault between two reads; past it nobody is refused anything, which is not the
// same as repaired, and the alarm's words say so.
const RefusalRunIdle = time.Hour

// RefusedRun is reads of one log refused at one level with NONE SERVED between
// the first and the last, for a reason [KindReadRefusals] judges.
//
// WHAT WAS SEEN AND NO MORE: two refusals fifty minutes apart are two refusals,
// so a surface says their count and both instants, never "refused for 50m".
type RefusedRun struct {
	Level ReadLevel

	// Code is what the last of them was refused with.
	Code ReadRefusal

	Count       int
	First, Last time.Time
}

// Span is how far apart the run's first and last refusals are: zero for one
// refusal, however long ago.
func (r RefusedRun) Span() time.Duration { return r.Last.Sub(r.First) }

// said is the run in the alarm's words.
func (r RefusedRun) said() string {
	return fmt.Sprintf("%d `%s` reads of this log have been refused since %s and none was "+
		"served in between; the last, at %s, was refused `%s`", r.Count, r.Level,
		r.First.UTC().Format(time.RFC3339), r.Last.UTC().Format(time.RFC3339), r.Code)
}

// refusalKey is what one run is of. held is a refusal over a record this node
// cannot decode, a run of its own: it refuses only what the record covers, so a
// served read of anything else says nothing about it.
type refusalKey struct {
	level ReadLevel
	held  bool
}

// refusalRuns is a reader's runs of refusals. The zero value holds none.
type refusalRuns struct {
	mu   sync.Mutex
	runs map[refusalKey]RefusedRun
}

// refused adds one refusal. An ordinary lag ([ReadRefusal.lag]) neither begins
// a run nor ends one: nothing was served.
func (r *refusalRuns) refused(level ReadLevel, code ReadRefusal, at time.Time) {
	if code.lag() {
		return
	}
	key := refusalKey{level, code == RefuseDeferred || code == RefuseDeferredScopeUnknown}
	r.mu.Lock()
	defer r.mu.Unlock()
	run, stands := r.runs[key]
	if !stands || at.Sub(run.Last) >= RefusalRunIdle {
		run = RefusedRun{Level: level, First: at}
	}
	run.Count, run.Code, run.Last = run.Count+1, code, at
	if r.runs == nil {
		r.runs = make(map[refusalKey]RefusedRun)
	}
	r.runs[key] = run
}

// served ends the level's run, and the one over held records only where the
// node holds none any more.
func (r *refusalRuns) served(level ReadLevel, holdsRecords bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.runs, refusalKey{level, false})
	if !holdsRecords {
		delete(r.runs, refusalKey{level, true})
	}
}

// longest is the run whose refusals lie furthest apart, zero where none stands
// at now. The earlier of two alike, so an alarm does not alternate between them.
func (r *refusalRuns) longest(now time.Time) RefusedRun {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out RefusedRun
	for _, run := range r.runs {
		if now.Sub(run.Last) >= RefusalRunIdle {
			continue
		}
		if out.Count == 0 || run.Span() > out.Span() ||
			run.Span() == out.Span() && run.First.Before(out.First) {
			out = run
		}
	}
	return out
}
