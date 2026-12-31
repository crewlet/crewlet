package statelog_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// A WRITE NEVER DECIDES FROM A STATE BELOW THE CALLER'S OWN PREVIOUS WRITE.
//
// [statelog.Request.Session] is the one input the framework cannot derive:
// only the caller knows the record that last moved this subject is its own and
// still in flight. The wait is OUTSIDE the round loop, so a mark the node has
// not reached stops the decide from running at all, and a mark it has passed
// costs nothing: the two arms below.
func TestASessionMarkIsWaitedForBeforeAnySnapshotOpens(t *testing.T) {
	t.Parallel()

	t.Run("behind refuses before the decide runs", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		// AN APPLIER THAT DOES NOT ANSWER, as a node that cannot catch up
		// looks from here: the wait spends its whole budget.
		h.applier.mu.Lock()
		h.applier.stalled = true
		h.applier.mu.Unlock()

		mark := statelog.Position{Stream: probeStream, Generation: 1, Seq: 9_000}
		decided := 0
		res, err := h.pub.Publish(t.Context(), sessionWrite(probeSubject("a"),
			"op-1", mark, func() { decided++ }))
		var refusal *statelog.Unavailable
		switch {
		case err == nil:
			t.Fatal("a write below the caller's own previous write was accepted")
		case !errors.As(err, &refusal):
			t.Fatalf("the refusal is %v, want a named one a caller can act on", err)
		case refusal.Reason != statelog.ReasonBehind:
			t.Fatalf("the reason is %q, want %q", refusal.Reason, statelog.ReasonBehind)
		case refusal.Position != mark:
			t.Fatalf("the refusal names %s and the caller's own write is at %s "+
				"— the position is what the caller retries against",
				refusal.Position, mark)
		}
		// THE DECIDE NEVER RAN: no expectation formed from rows the caller's
		// own record is about to move, no decision computed and thrown away.
		if decided != 0 {
			t.Errorf("the decide ran %d time(s) against a state below the "+
				"caller's own write; the session wait is outside the round "+
				"loop precisely so it cannot", decided)
		}
		if res.Rounds != 0 {
			t.Errorf("the write reports %d round(s) and opened no snapshot",
				res.Rounds)
		}
		// AND IT SAYS WHOSE WRITE IT IS. "A colleague is editing this"
		// and "my own applier is lagging" are the same refusal reason
		// and different things to do about it.
		if !strings.Contains(refusal.Detail, "own") {
			t.Errorf("the detail is %q and does not say the write it is "+
				"waiting for is the caller's own", refusal.Detail)
		}
	})

	t.Run("a mark already reached costs nothing", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		first, err := h.write(probeSubject("a"), "op-1", "hello")
		if err != nil {
			t.Fatalf("the first write: %v", err)
		}
		decided := 0
		if _, err := h.pub.Publish(t.Context(), sessionWrite(probeSubject("a"),
			"op-2", first.Position, func() { decided++ })); err != nil {
			t.Fatalf("a write marked with a position this node has already "+
				"applied was refused: %v", err)
		}
		if decided == 0 {
			t.Error("the decide never ran, so the wait did not fall through " +
				"for a mark the node is already past")
		}
	})
}

// formerLeader is a log whose word on where it ends is from before what the others have
// written since, as a leader's that was cut off is.
type formerLeader struct {
	statelog.StandingReads
	ended uint64
}

func (l formerLeader) Span(ctx context.Context) (created time.Time, first, last uint64, err error) {
	created, first, _, err = l.StandingReads.Span(ctx)
	return created, first, l.ended, err
}

// provedBy is h's publisher with the log's end proved by barriers that go to log, nil
// for none.
func provedBy(t *testing.T, h *harness, log statelog.Appender) *statelog.Publisher {
	t.Helper()
	deps := h.deps
	if log != nil {
		index, err := statelog.NewReadIndex(probeDomain{}, specOf(probeDomain{}), log, members(1),
			testSigner(t, probeDomain{}), noCeiling(t), probeEncode, h.gen.Load, nil)
		if err != nil {
			t.Fatalf("NewReadIndex: %v", err)
		}
		deps.Index = index
	}
	pub, err := statelog.NewPublisher(deps)
	if err != nil {
		t.Fatalf("NewPublisher: %v", err)
	}
	return pub
}

var errBrokerAway = errors.New("the broker is away")

// A WRITE THAT HANGS ON ANOTHER OBJECT THAN ITS OWN IS DECIDED ON THE WHOLE LOG: a peer's
// record about that one, which these rows lack, raises no conflict at the broker, so the
// decision would miss it. A BARRIER SAYS HOW FAR THE LOG GOES: the broker's word on it is
// old in every case here. Where this node doesn't get that far, or no barrier lands,
// nothing is decided. The CONTROL is a write that doesn't ask for it.
//
// Mutations: wait for nothing; take the broker's word; decide where no barrier landed.
func TestAWriteDecidedOnTheWholeLogWaitsForAllOfIt(t *testing.T) {
	t.Parallel()
	its := func(h *harness) statelog.Appender { return h.log }
	refusedFor := func(reason statelog.Reason, err error) (at uint64, ok bool) {
		var refusal *statelog.Unavailable
		if !errors.As(err, &refusal) || refusal.Reason != reason || refusal.OpID != "op-2" {
			return 0, false
		}
		return refusal.Position.Seq, true
	}
	for name, tc := range map[string]struct {
		whole, stalled bool
		barriers       func(h *harness) statelog.Appender
		refused        func(err error, end uint64) bool // nil where it is decided
	}{
		"it doesn't ask":       {barriers: its},
		"these rows get there": {whole: true, barriers: its},
		"these rows don't": {whole: true, stalled: true, barriers: its, refused: func(err error, end uint64) bool {
			at, ok := refusedFor(statelog.ReasonBehind, err)
			return ok && at == end
		}},
		"no barrier lands": {whole: true, barriers: func(*harness) statelog.Appender { return refusingAppender{err: errBrokerAway} },
			refused: func(err error, _ uint64) bool {
				at, ok := refusedFor(statelog.ReasonBehind, err)
				return ok && at == 0 && errors.Is(err, errBrokerAway)
			}},
		"the log is full": {whole: true, barriers: func(*harness) statelog.Appender { return fullLog() },
			refused: func(err error, _ uint64) bool {
				_, ok := refusedFor(statelog.ReasonLogFull, err)
				return ok
			}},
		"its publisher appends none": {whole: true, barriers: func(*harness) statelog.Appender { return nil },
			refused: func(err error, _ uint64) bool {
				return err != nil && strings.Contains(err.Error(), "appends no barrier")
			}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			if _, err := h.write(probeSubject("a"), "op-1", "hello"); err != nil {
				t.Fatalf("the first write: %v", err)
			}
			other := probeSubject("b")
			end, _, err := h.log.Append(t.Context(), probePrefix+"."+other.String(), "peer-op", nil,
				signedByPeer(t, h, probeRecord(statelog.Stamp{Gen: h.gen.Load(), Writer: "node-b"}, other,
					statelog.ScopeSet{Paths: []string{other.String()}}, "peer-op", "peer")))
			if err != nil {
				t.Fatalf("the peer's write: %v", err)
			}
			h.applier.mu.Lock()
			h.applier.stalled = tc.stalled
			h.applier.mu.Unlock()
			h.deps.Standings = formerLeader{StandingReads: h.log, ended: end - 1}
			var rowsAt []uint64
			write := sessionWrite(probeSubject("a"), "op-2", statelog.Position{}, func() {
				rowsAt = append(rowsAt, h.applier.Reached().Seq)
			})
			write.WholeLog = tc.whole
			_, err = provedBy(t, h, tc.barriers(h)).Publish(t.Context(), write)
			if tc.refused != nil {
				if !tc.refused(err, end) || len(rowsAt) != 0 {
					t.Errorf("the write = %v, decided on rows at %v; want it refused before, of a log that ends at %d", err, rowsAt, end)
				}
				return
			}
			if err != nil || len(rowsAt) != 1 || (rowsAt[0] >= end) != tc.whole {
				t.Errorf("the write = %v, decided on rows at %v of a log that ends at %d", err, rowsAt, end)
			}
		})
	}
}

// EACH WRITE THAT ONE BARRIER FAILED NAMES ITSELF: those that wait together are handed one
// refusal, and a caller asks again under the id it reads there.
//
// Mutation: write the id on the refusal as it came.
func TestEachWriteThatOneBarrierFailedNamesItself(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	gate := &gatedBarrier{inner: fullLog(), started: make(chan struct{}), release: make(chan struct{})}
	pub := provedBy(t, h, gate)
	waits := make(chan struct{}, 8)
	answers := map[string]chan error{"op-a": make(chan error, 1), "op-b": make(chan error, 1)}
	for opID, answer := range answers {
		write := sessionWrite(probeSubject("a"), opID, statelog.Position{}, func() {})
		write.WholeLog = true
		go func() {
			_, err := pub.Publish(&waitReporter{Context: t.Context(), waits: waits}, write)
			answer <- err
		}()
	}
	<-gate.started
	for range answers {
		<-waits // both are waiting on the one barrier
	}
	gate.release <- struct{}{}
	for opID, answer := range answers {
		var refusal *statelog.Unavailable
		if err := <-answer; !errors.As(err, &refusal) || refusal.Reason != statelog.ReasonLogFull || refusal.OpID != opID {
			t.Errorf("the write %s = %+v, want it refused by its own name", opID, err)
		}
	}
}

// sessionWrite is one arbitrated write carrying a session mark, counting every
// time its decide is entered.
func sessionWrite(subject statelog.Subject, opID string, session statelog.Position,
	decided func()) statelog.Request {

	return statelog.Request{
		Subject: subject,
		Scope:   statelog.ScopeSet{Paths: []string{subject.String()}},
		OpID:    opID,
		Pattern: statelog.PatternArbitrated,
		Session: session,
		Decide: func(_ *sql.Tx, stamp statelog.Stamp) (statelog.Decision, error) {
			decided()
			return statelog.Decision{Payload: probeRecord(stamp, subject,
				statelog.ScopeSet{Paths: []string{subject.String()}}, opID, "body"), Version: 1}, nil
		},
	}
}
