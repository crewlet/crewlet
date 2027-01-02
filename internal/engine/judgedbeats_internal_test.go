package engine

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// settleEnd ends a wait whose claim rests on beats or asks, where none of those come: a node that never judges its rows, or a join
// that never ends. A loaded machine gives neither within a minute.
const settleEnd = 5 * time.Minute

// judgedBeats is how many beats that judged every log may leave a question open: one whose rows moved as it judged changes
// nothing, and the next can meet the loop's own start.
const judgedBeats = 3

// leftUnjudged is which of s's logs no beat has held to what the node had read since its rows were replaced, and why the last one
// may not have, empty where every one was.
func leftUnjudged(s *stateLog) string {
	var logs []string
	for _, running := range s.running() {
		if running.unjudged.Load() {
			logs = append(logs, running.spec.Name)
		}
	}
	switch {
	case len(logs) == 0:
		return ""
	case !s.estateOpen():
		return fmt.Sprintf("%q unjudged, with no replicated database open", logs)
	case !joinIsOver(s):
		return fmt.Sprintf("%q unjudged, while a join was under way", logs)
	}
	return fmt.Sprintf("%q unjudged, with the database open and no join under way", logs)
}

// endsItsQuestions runs beats until e asks nothing about what it had read. BY BEATS THAT JUDGED EVERY LOG, never by the clock: one that
// came as a swap held the rows judged nothing, and how long a beat takes is the machine's. A failure says which log asks about
// what, where its rows stand, and what the beats that don't count waited for.
func endsItsQuestions(t *testing.T, who string, e *Engine, beat func()) {
	t.Helper()
	s, skipped := e.core.Load().log, map[string]int{}
	asks := func() (open []string) {
		for _, running := range s.running() {
			if lost := running.runner.LostRead(); lost != nil {
				open = append(open, fmt.Sprintf("%s asks about %s (%s) at %s", running.spec.Name, lost.Read, lost.By, running.runner.Committed()))
			}
		}
		return open
	}
	for judged, end := 0, time.Now().Add(settleEnd); ; {
		beat()
		if why := leftUnjudged(s); why != "" {
			skipped[why]++
		} else if judged++; len(asks()) == 0 {
			return
		} else if judged == judgedBeats {
			t.Fatalf("%s still asks after %d beats that judged every log: %q; the others left %v", who, judged, asks(), skipped)
		}
		if time.Now().After(end) { //fixedwait:measure a poll's own deadline: its firing only ends the wait
			t.Fatalf("waited %s for %d beats of %s to judge every log, and %d did: it asks %q, and the others left %v",
				settleEnd, judgedBeats, who, judged, asks(), skipped)
		}
		time.Sleep(20 * time.Millisecond) //fixedwait:liveness
	}
}

// joinEnds waits for the join under way on e, if there is one.
func joinEnds(t *testing.T, who string, e *Engine) {
	t.Helper()
	s := e.core.Load().log
	for end := time.Now().Add(settleEnd); !joinIsOver(s); time.Sleep(20 * time.Millisecond) { //fixedwait:liveness
		if time.Now().After(end) { //fixedwait:measure a poll's own deadline: its firing only ends the wait
			t.Fatalf("waited %s for the join of %s to end: %s", settleEnd, who, howItJoined(t, e))
		}
	}
}

// snapshotAsks is how many joins may end without the snapshot on offer. The first takes it as a rule; a donor can be busy with one of
// its own, or have yet to read what the ask goes by.
const snapshotAsks = 20

// takesTheSnapshot runs beats until e has installed one more snapshot and the join that did is over. BY JOINS THAT ENDED, never by the
// clock: one under way is waited for, however long the swap takes, and a beat that began none doesn't count.
func takesTheSnapshot(t *testing.T, who string, e *Engine, beat func()) {
	t.Helper()
	s, before := e.core.Load().log, adoptions(t, e.backends)
	var ended atomic.Int64
	s.rejoinMu.Lock()
	join := s.rejoin
	s.rejoin = func(ctx context.Context) error {
		defer ended.Add(1)
		return join(ctx)
	}
	s.rejoinMu.Unlock()
	defer func() {
		s.rejoinMu.Lock()
		defer s.rejoinMu.Unlock()
		s.rejoin = join
	}()
	for end := time.Now().Add(settleEnd); ; time.Sleep(20 * time.Millisecond) { //fixedwait:liveness
		beat()
		joinEnds(t, who, e)
		if adoptions(t, e.backends) > before {
			return
		}
		if ended.Load() >= snapshotAsks || time.Now().After(end) { //fixedwait:measure a poll's own deadline: its firing only ends the wait
			t.Fatalf("%d joins of %s ended and brought no snapshot: %s", ended.Load(), who, howItJoined(t, e))
		}
	}
}

// refusals is what e found of each log that it refuses, for a failure to say: which finding stands, over which rows.
func refusals(e *Engine, refused map[string]statelog.ReadRefusal) (out []string) {
	for _, running := range e.core.Load().log.running() {
		if why, is := refused[running.spec.Name]; is {
			out = append(out, fmt.Sprintf("%s: %s at %s, over %v; asks %+v, stopped %v, unjudged %v", running.spec.Name, why,
				running.runner.Committed(), running.runner.StreamIdentity(), running.runner.LostRead(), running.runner.Stopped(), running.unjudged.Load()))
		}
	}
	return out
}
