package statelog

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// AN ALARM OVER REFUSED READS SAYS HOW FAR APART THE REFUSALS LIE, never how long
// ago the first was: one refusal, however old, is none, and a lasting fault on a
// log read once a minute is one, since nothing was served in between.
//
// Mutation: age the run from now, end it after a quiet reconcile interval, or keep
// it for good once nobody reads any more.
func TestARunOfRefusalsIsWhatWasSeen(t *testing.T) {
	t.Parallel()
	start := time.Date(2031, 4, 2, 3, 14, 0, 0, time.UTC)
	fires := func(r *refusalRuns, now time.Time) bool {
		for _, rule := range table {
			if rule.kind == KindReadRefusals {
				_, up := rule.fires(Reading{Refused: r.longest(now)})
				return up
			}
		}
		t.Fatal("the table has no read_refusals")
		return false
	}

	var once refusalRuns
	once.refused(ReadLinearizable, RefuseNoQuorum, start)
	if fires(&once, start.Add(30*time.Minute)) {
		t.Error("one refusal half an hour ago raised the alarm")
	}

	var quiet refusalRuns
	for i := range 3 {
		quiet.refused(ReadStale, RefuseStoreUnreadable, start.Add(time.Duration(i)*time.Minute))
	}
	last := start.Add(2 * time.Minute)
	want := RefusedRun{Level: ReadStale, Code: RefuseStoreUnreadable, Count: 3, First: start, Last: last}
	if got := quiet.longest(last); got != want {
		t.Errorf("three refusals a minute apart are %+v, want %+v", got, want)
	}
	if !fires(&quiet, last) {
		t.Error("a log read once a minute and refused each time raised nothing")
	}
	// NOBODY READS IT ANY MORE: it stands for the hour and no longer, and a refusal
	// after that begins a run of its own.
	if !fires(&quiet, last.Add(RefusalRunIdle-time.Second)) || fires(&quiet, last.Add(RefusalRunIdle)) {
		t.Errorf("a run stands other than for %s after its last refusal", RefusalRunIdle)
	}
	quiet.refused(ReadStale, RefuseEvicted, last.Add(RefusalRunIdle))
	if got := quiet.longest(last.Add(RefusalRunIdle)); got.Count != 1 {
		t.Errorf("a refusal %s after the last went on with its run: %+v", RefusalRunIdle, got)
	}

	// THE THRESHOLD IS THE RECONCILE INTERVAL, so an election is no fault.
	var brief refusalRuns
	brief.refused(ReadLinearizable, RefuseNoQuorum, start)
	brief.refused(ReadLinearizable, RefuseNoQuorum, start.Add(coord.ReconcileInterval))
	if fires(&brief, start.Add(time.Minute)) {
		t.Errorf("refusals %s apart raised the alarm", coord.ReconcileInterval)
	}
	brief.refused(ReadLinearizable, RefuseNoQuorum, start.Add(coord.ReconcileInterval+time.Second))
	if !fires(&brief, start.Add(time.Minute)) {
		t.Errorf("refusals more than %s apart raised nothing", coord.ReconcileInterval)
	}
}

// EACH LEVEL'S RUN IS ITS OWN, and the alarm says the longest: a served stale read
// shows nothing of the linearizable ones a broker refuses.
//
// Mutation: key the runs on the log alone, or answer the newest.
func TestAServedReadEndsItsOwnLevelsRun(t *testing.T) {
	t.Parallel()
	start := time.Date(2031, 4, 2, 3, 14, 0, 0, time.UTC)
	var r refusalRuns
	for _, at := range []time.Duration{0, time.Minute, 2 * time.Minute} {
		r.refused(ReadLinearizable, RefuseLogFull, start.Add(at))
	}
	r.refused(ReadSession, RefuseStalled, start.Add(90*time.Second))
	r.refused(ReadSession, RefuseStalled, start.Add(2*time.Minute))
	now := start.Add(3 * time.Minute)
	r.served(ReadStale, false)
	if got := r.longest(now); got.Level != ReadLinearizable || got.Count != 3 {
		t.Errorf("the longest run is %+v, want the three linearizable refusals", got)
	}
	r.served(ReadLinearizable, false)
	if got := r.longest(now); got.Level != ReadSession || got.Count != 2 {
		t.Errorf("once a linearizable read was served the longest is %+v, want the session one", got)
	}
}
