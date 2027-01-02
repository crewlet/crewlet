package statelog_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// EVERY STOP THAT WAITS FOR SOMEBODY SAYS WHY, and the alarm it raises tells an
// operator what ends that one: to upgrade the node only where a newer build
// wrote the record, and the reanchor of this stream where the log is another
// history. A hole's stop is held where its buffer is
// (TestTheReorderBufferStopsWhenAHoleWillNotClose).
//
// Mutation: drop a stopFor and its case names no cause; give a second cause the
// upgrade, or the newer build another advice, and its line fails.
func TestAHaltSaysWhyTheApplierStoppedAndWhatEndsIt(t *testing.T) {
	t.Parallel()
	born := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	reanchor := "crewlet retention reanchor -stream " + probeStream
	for _, tc := range []struct {
		cause statelog.StopCause
		stop  func(t *testing.T) *applyHarness
		says  string
	}{
		{statelog.StopNewerBuild, func(t *testing.T) *applyHarness {
			h := newApplyHarness(t, gatingDomain{})
			h.fetch.offer(1, env(1, "eviction", "node-b", "op-1", needsLater))
			return halted(t, h, statelog.ErrStopped)
		}, "Upgrade this node"},
		{statelog.StopUnknownKey, func(t *testing.T) *applyHarness {
			h := newApplyHarness(t, gatingDomain{})
			h.fetch.offerFramed(1, sealedUnder(t, "k9", env(1, "eviction", "node-b", "op-1", nil)))
			return halted(t, h, statelog.ErrStopped)
		}, "`secrets.keys`"},
		{statelog.StopForged, func(t *testing.T) *applyHarness {
			h := newApplyHarness(t, probeDomain{})
			h.fetch.offerFramed(1, []byte("not a frame"))
			return halted(t, h, statelog.ErrStopped)
		}, "Find what wrote the record"},
		{statelog.StopUnreadable, func(t *testing.T) *applyHarness {
			h := newApplyHarness(t, probeDomain{})
			h.fetch.offerFramed(1, probeSeal([]byte("not an envelope")))
			return halted(t, h, statelog.ErrStopped)
		}, "Check first what else writes the broker's stream "},
		{statelog.StopUnreadable, func(t *testing.T) *applyHarness {
			h := newApplyHarness(t, probeDomain{})
			scopeless := env(1, "edit", "a", "op-1", nil)
			scopeless.Scope = statelog.ScopeSet{}
			h.fetch.offer(1, scopeless)
			return halted(t, h, statelog.ErrStopped)
		}, "Check first what else writes the broker's stream "},
		// BEFORE THE LOOP MEETS IT, by the heartbeat's reading alone: its reads and
		// writes refuse from that reading on.
		{statelog.StopRecreated, func(t *testing.T) *applyHarness {
			h := newApplyHarness(t, probeDomain{})
			h.rebuild(probeDomain{}, born)
			if h.runner.ObserveStream(born.Add(time.Hour)) == nil {
				t.Fatal("a stream created an hour later established no rebuild")
			}
			return h
		}, reanchor},
		{statelog.StopDiverged, func(t *testing.T) *applyHarness {
			h := appliedThrough(t, 3)
			h.fetch.rewrite(3, otherHistory)
			if _, err := h.runner.VerifyCheckpoint(t.Context()); err != nil {
				t.Fatalf("VerifyCheckpoint: %v", err)
			}
			return halted(t, h, statelog.ErrLogDiverged)
		}, reanchor},
		{statelog.StopPassed, func(t *testing.T) *applyHarness {
			// Nobody un-evicted holds the generation, so there is nothing to adopt.
			h := appliedThrough(t, 1)
			passByPeer(t, h)
			if _, _, err := h.runner.RecheckPassed(t.Context(), holds(1, everyNodeRuns)); err != nil {
				t.Fatalf("RecheckPassed: %v", err)
			}
			return halted(t, h, statelog.ErrGenerationPassed)
		}, "also finishes one that stopped part-way"},
		// BY THE RECORD OF A PEER THAT IS GONE, which left the register no row for
		// this node to ask by.
		{statelog.StopNoDonor, func(t *testing.T) *applyHarness {
			h := passedByRecord(t, "node-gone")
			if _, _, err := h.runner.RecheckPassed(t.Context(), holds(1, noNodeRuns)); err != nil {
				t.Fatalf("RecheckPassed: %v", err)
			}
			return h
		}, "If none comes, ask `" + reanchor + "` here before you evict any node"},
		{statelog.StopNoDonor, func(t *testing.T) *applyHarness {
			h := appliedThrough(t, 1)
			passByPeer(t, h)
			h.runner.SnapshotAsked(statelog.StopNoDonor)
			return halted(t, h, statelog.ErrGenerationPassed)
		}, "goes on asking"},
		// REBUILT AS WELL, where the peer's eviction is this node's to write too.
		{statelog.StopNoDonorRebuilt, func(t *testing.T) *applyHarness {
			h := newApplyHarness(t, probeDomain{})
			h.rebuild(probeDomain{}, born)
			if h.runner.ObserveStream(born.Add(time.Hour)) == nil {
				t.Fatal("a stream created an hour later established no rebuild")
			}
			passByPeer(t, h)
			h.runner.SnapshotAsked(statelog.StopNoDonor)
			return h
		}, "If none comes, ask `" + reanchor + "` here before you evict any node"},
		{statelog.StopNotInstalled, func(t *testing.T) *applyHarness {
			h := appliedThrough(t, 1)
			passByPeer(t, h)
			h.runner.SnapshotAsked(statelog.StopNotInstalled)
			return halted(t, h, statelog.ErrGenerationPassed)
		}, "`statelog_join_unable`"},
		{statelog.StopNotAsked, func(t *testing.T) *applyHarness {
			h := appliedThrough(t, 1)
			passByPeer(t, h)
			h.runner.SnapshotUnasked()
			h.runner.SnapshotUnasked()
			return halted(t, h, statelog.ErrGenerationPassed)
		}, "`statelog_rejoin_deferred`"},
		// ITS PEER IS ALIVE, so the line says to look there and wait, never to evict it.
		{statelog.StopNotOffered, func(t *testing.T) *applyHarness {
			h := appliedThrough(t, 1)
			passByPeer(t, h)
			h.runner.SnapshotComing()
			return halted(t, h, statelog.ErrGenerationPassed)
		}, "nothing is lost by waiting"},
		{statelog.StopUndecided, func(t *testing.T) *applyHarness {
			h := appliedThrough(t, 1)
			passByPeer(t, h)
			h.runner.SnapshotKeptOut([]statelog.LostRows{{Stream: "CREWLET_OTHER", From: 4, To: 9},
				{Stream: "CREWLET_THIRD", To: 2}}, []string{"CREWLET_FOURTH", "CREWLET_FIFTH"}, false)
			return halted(t, h, statelog.ErrGenerationPassed)
		}, "with the records 4 to 9 of CREWLET_OTHER and records of CREWLET_THIRD up to 2, which no other node is known to hold and nobody has given up. " +
			"Whether this node's rows also hold records that CREWLET_FOURTH and CREWLET_FIFTH lost couldn't be read yet. Decide whose"},
		{statelog.StopUndecided, func(t *testing.T) *applyHarness {
			h := appliedThrough(t, 1)
			passByPeer(t, h)
			h.runner.SnapshotKeptOut([]statelog.LostRows{{Stream: "CREWLET_OTHER", From: 4, To: 9}}, nil, true)
			return halted(t, h, statelog.ErrGenerationPassed)
		}, statelog.KeepsNoRows},
		{statelog.StopUndecidedRebuilt, func(t *testing.T) *applyHarness {
			h := newApplyHarness(t, probeDomain{})
			h.rebuild(probeDomain{}, born)
			if h.runner.ObserveStream(born.Add(time.Hour)) == nil {
				t.Fatal("a stream created an hour later established no rebuild")
			}
			passByPeer(t, h)
			h.runner.SnapshotKeptOut([]statelog.LostRows{{Stream: "CREWLET_OTHER", From: 4, To: 9}}, nil, false)
			return h
		}, "with the records 4 to 9 of CREWLET_OTHER, which no other node is known to hold and nobody has given up"},
		// NO DATABASE AT ALL, whatever the log's rows were found to be before.
		{statelog.StopNotOpen, func(t *testing.T) *applyHarness {
			h := appliedThrough(t, 1)
			passByPeer(t, h)
			h.runner.EstateLost(errors.New("permission denied"))
			return h
		}, "not open, so it answers nothing from any log's copy (permission denied). This node tries to open the file again"},
		// NO PLACE IN THE DATABASE, whatever the rows before it were found to be.
		{statelog.StopUnplaced, func(t *testing.T) *applyHarness {
			h := appliedThrough(t, 1)
			passByPeer(t, h)
			losesItsPlace(t, h)
			failsToLoad(t, h)
			return h
		}, "can't say what this node's rows have of the log"},
	} {
		t.Run(string(tc.cause), func(t *testing.T) {
			t.Parallel()
			h := tc.stop(t)
			halt, stands := h.runner.Halted(afterGrace().Add(statelog.SnapshotAwaited))
			if !stands || halt.Cause != tc.cause || halt.At.Stream != probeStream {
				t.Fatalf("Halted = %+v (%v), want %s on %s", halt, stands, tc.cause, probeStream)
			}
			fired := statelog.Evaluate(statelog.Reading{Stopped: &halt})
			if len(fired) != 1 || fired[0].Kind != statelog.KindLogStopped {
				t.Fatalf("a halt raised %+v, want log_stopped alone", fired)
			}
			where := halt.At.String()
			if tc.cause == statelog.StopUnplaced {
				where = halt.At.Stream
			}
			if !strings.Contains(fired[0].Detail, tc.says) || !strings.Contains(fired[0].Detail, where) {
				t.Errorf("the alarm says %q, want it to name %s and say %q", fired[0].Detail, where, tc.says)
			}
			// A BROKER THAT LOST ONE LOG LOST THEM ALL, and a snapshot is adopted whole:
			// the advice to re-anchor says to do every log on one node.
			whole := tc.cause == statelog.StopRecreated || tc.cause == statelog.StopDiverged
			if says := strings.Contains(fired[0].Detail, "choose ONE") &&
				strings.Contains(fired[0].Detail, "Start every data node first") &&
				strings.Contains(fired[0].Detail, "`log_truncated` names over the same restore too"); says != whole {
				t.Errorf("the alarm over %s says %q: one node for every log is %v", tc.cause, fired[0].Detail, whole)
			}
			undecided := tc.cause == statelog.StopUndecided || tc.cause == statelog.StopUndecidedRebuilt
			if evicts := strings.Contains(fired[0].Detail, "retention evict"); evicts != undecided {
				t.Errorf("the alarm over %s says %q: an eviction is named to who decided against a peer's rows, alone",
					tc.cause, fired[0].Detail)
			}
			if upgrade := strings.Contains(fired[0].Detail, "Upgrade"); upgrade != (tc.cause == statelog.StopNewerBuild) {
				t.Errorf("the alarm over %s says %q: an upgrade ends a newer build's record alone",
					tc.cause, fired[0].Detail)
			}
			// A READ REFUSED FOR THIS STOP IS THIS ALARM'S, by the one code it
			// refuses with: another code on the same log is another fault.
			explained := statelog.RefuseStalled
			switch tc.cause {
			case statelog.StopNotOpen, statelog.StopUnplaced:
				explained = statelog.RefuseStoreUnreadable
			case statelog.StopRecreated, statelog.StopDiverged, statelog.StopPassed, statelog.StopNoDonor,
				statelog.StopNoDonorRebuilt, statelog.StopNotInstalled, statelog.StopNotAsked, statelog.StopNotOffered,
				statelog.StopUndecided, statelog.StopUndecidedRebuilt:
				explained = statelog.RefuseWrongStream
			}
			for _, code := range []statelog.ReadRefusal{statelog.RefuseStalled, statelog.RefuseWrongStream,
				statelog.RefuseBelowFloor, statelog.RefuseStoreUnreadable} {
				if explained == statelog.RefuseStoreUnreadable && code == statelog.RefuseWrongStream {
					continue // the peer's reanchor beneath it, which this alarm judges too
				}
				kind, named := h.runner.NamedBy(statelog.Health{}, code)
				if named != (code == explained) || (named && kind != statelog.KindLogStopped) {
					t.Errorf("over %s a %s refusal is named by %q (%v)", tc.cause, code, kind, named)
				}
			}
		})
	}
}

// THE WAY OUT OF A RESTORED LOG THAT EACH NODE KEEPS ITS OWN COPY OF is named where nobody has a snapshot too.
//
// Mutation: leave out what a node without peers does.
func TestARestoredCopyOfOnesOwnNamesTheWayOnWithoutAPeer(t *testing.T) {
	t.Parallel()
	for _, each := range []bool{true, false} {
		fired := statelog.Evaluate(statelog.Reading{Stopped: &statelog.Halt{Cause: statelog.StopDiverged, EachOwn: each,
			At: statelog.Position{Stream: probeStream, Seq: 3}}})
		if len(fired) != 1 {
			t.Fatalf("it raised %+v, want log_stopped alone", fired)
		}
		if named := strings.Contains(fired[0].Detail, "If no node has one, run it with `-force`"); named != each {
			t.Errorf("a copy of one's own %v: the alarm says %q", each, fired[0].Detail)
		}
	}
}

// A HALT OUTLIVES THE RUN IT ENDED. A rejoin that found no donor starts every
// loop again over the same rows, and until the broker hands one a record it can
// apply nothing has been repaired, so the alarm may not clear. The record that
// moves the checkpoint does.
//
// Mutation: clear the stop as a run starts, and the halt is gone while the rows
// stand still.
func TestAHaltOutlivesTheRunItEnded(t *testing.T) {
	t.Parallel()
	h := appliedThrough(t, 1)
	h.fetch.offerFramed(2, []byte("not a frame"))
	halted(t, h, statelog.ErrStopped)

	// NOTHING PAST THE CHECKPOINT YET, as from a member that is catching up.
	h.fetch.mu.Lock()
	delete(h.fetch.log, 2)
	h.fetch.mu.Unlock()
	fetched := h.fetch.fetchCount()
	loop := h.looping(t)
	// PAST ITS START, reading the log.
	until(t, "the second run fetching", func() bool { return h.fetch.fetchCount() > fetched+1 })
	if halt, stands := h.runner.Halted(time.Now()); !stands || halt.Cause != statelog.StopForged {
		t.Fatalf("Halted = %+v (%v) in a second run that applied nothing, want the first one's", halt, stands)
	}
	if kind, named := h.runner.NamedBy(statelog.Health{}, statelog.RefuseStalled); !named {
		t.Errorf("a read refused meanwhile is named by %q (%v)", kind, named)
	}
	h.fetch.offer(2, env(2, "edit", "b", "op-2", nil))
	until(t, "the record past the stop", func() bool { return h.runner.Committed().Seq == 2 })
	if halt, stands := h.runner.Halted(time.Now()); stands {
		t.Errorf("Halted = %+v once the checkpoint moved past the stop, want none", halt)
	}
	if err := loop.stop(); err != nil {
		t.Fatalf("the second run stopped: %v", err)
	}
}

// NOR DOES THE STOPPED RUN'S OWN LAST COMMIT ANSWER IT: the transaction beside
// the loop still commits the barriers it was handed, which are below the record
// the loop stopped at.
//
// Mutation: let any commit answer a stop, and a stop behind a slow fsync is said
// by nobody.
func TestAHaltOutlivesTheCommitBesideIt(t *testing.T) {
	t.Parallel()
	hold := storetest.HoldCommits(t)
	h := newApplyHarnessOn(t, probeDomain{}, store.Options{WrapDriver: hold.Wrap}, nil)
	h.fetch.offer(1, env(1, "edit", "a", "op-1", nil))
	ended := h.stopping(t)
	until(t, "the write before the hold", func() bool { return h.fetch.ackCount(1) >= 1 })
	hold.Arm()
	defer hold.Release()
	h.fetch.offer(2, barrierEnv())
	if err := hold.AwaitHeld(t.Context(), 1); err != nil {
		t.Fatalf("the barrier's checkpoint never reached its commit: %v", err)
	}
	h.fetch.offerFramed(3, []byte("not a frame"))
	until(t, "the stop, with the commit held", func() bool { return h.runner.Stopped() != nil })
	hold.Release()
	if err := stoppedWith(t, ended); !errors.Is(err, statelog.ErrStopped) {
		t.Fatalf("Run = %v, want the stop", err)
	}
	if got := h.runner.Committed().Seq; got != 2 {
		t.Fatalf("the checkpoint is at %d, want the barrier's 2 committed after the stop", got)
	}
	if halt, stands := h.runner.Halted(time.Now()); !stands || halt.Cause != statelog.StopForged {
		t.Errorf("Halted = %+v (%v) once the commit beside the stop landed, want the stop", halt, stands)
	}
}

// A START THAT GETS PAST WHAT STOPPED THE LAST ONE ANSWERS IT, though the
// checkpoint has not moved: the retained forgery is gone from the rows.
//
// Mutation: let only the checkpoint answer a stop, and a node whose log is quiet
// says it is halted until somebody writes.
func TestAStartPastItsOwnStopAnswersIt(t *testing.T) {
	t.Parallel()
	h := newApplyHarness(t, probeDomain{})
	h.fetch.offerFramed(1, sealedUnder(t, "k9", env(1, "edit", "a", "op-1", nil)))
	h.fetch.offer(2, env(2, "edit", "b", "op-2", nil))
	if err := h.run(2); err != nil {
		t.Fatalf("run: %v", err)
	}
	h.keyedRunner(recordseal.Keyring{ActiveID: "k1", Keys: []recordseal.Key{
		{ID: "k1", Material: "test-material"},
		{ID: "k9", Material: "the-fleets-real-k9"},
	}})
	halted(t, h, statelog.ErrStopped)
	at := h.runner.Committed()
	h.dropRetained()

	fetched := h.fetch.fetchCount()
	h.looping(t)
	until(t, "the second run fetching", func() bool { return h.fetch.fetchCount() > fetched })
	if halt, stands := h.runner.Halted(time.Now()); stands {
		t.Errorf("Halted = %+v in a run that started past the stop, want none", halt)
	}
	if got := h.runner.Committed(); got != at {
		t.Fatalf("the checkpoint moved from %s to %s, so nothing here was held", at, got)
	}
}

// A STOP THAT ENDS WITHOUT ANYBODY IS NO HALT: a loop its context ended, a log a
// peer re-anchored (this node adopts its snapshot), a recreation nobody has
// confirmed against the live stream, and a halt an adoption or a reanchor
// answered.
//
// Mutation: report every stop, or a passed generation whoever holds it, or drop
// the confirmation, and a case here is a halt.
func TestAStopThatNeedsNobodyIsNoHalt(t *testing.T) {
	t.Parallel()
	born := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	rebuilt := born.Add(time.Hour)
	quiet := func(t *testing.T, h *applyHarness, what string) {
		t.Helper()
		if halt, stands := h.runner.Halted(afterGrace()); stands {
			t.Errorf("%s is a halt (%+v), want none", what, halt)
		}
	}

	t.Run("a loop its context ended", func(t *testing.T) {
		t.Parallel()
		h := appliedThrough(t, 1) // its loop was cancelled at 1
		quiet(t, h, "a shutdown")
	})

	t.Run("a log a peer re-anchored", func(t *testing.T) {
		t.Parallel()
		h := appliedThrough(t, 1)
		passByPeer(t, h)
		quiet(t, h, "the register's generation")
		// THE READS REFUSED MEANWHILE ARE THAT ALARM'S TO JUDGE, or an ordinary
		// reanchor raises `read_refusals` in its place.
		namedByLogStopped(t, h)
		quiet(t, halted(t, h, statelog.ErrGenerationPassed), "the stop over it")
		namedByLogStopped(t, h)
	})

	// THE RECORD COMES BEFORE THE ROW, and between the two only the writer can say
	// whether there will be one. This node never asks until it stands.
	t.Run("a log a peer's record re-anchored, its row not out", func(t *testing.T) {
		t.Parallel()
		h := passedByRecord(t, "node-peer")
		recheck := func(fleet uint32, live func(context.Context, string) (bool, error)) {
			t.Helper()
			if _, _, err := h.runner.RecheckPassed(t.Context(), holds(fleet, live)); err != nil {
				t.Fatalf("RecheckPassed: %v", err)
			}
		}
		quiet(t, h, "a record no heartbeat has judged")
		// NOR CAN ONE THAT CANNOT READ WHO RUNS, which speaks from the second in a row.
		h.runner.PassedUnread()
		quiet(t, h, "one heartbeat that could not read who runs")
		recheck(1, everyNodeRuns)
		h.runner.PassedUnread()
		quiet(t, h, "a peer seen finishing its reanchor between two failures")
		h.runner.PassedUnread()
		if halt, stands := h.runner.Halted(afterGrace()); !stands || halt.Cause != statelog.StopNotAsked {
			t.Fatalf("Halted = %+v (%v) once two in a row could not, want %s", halt, stands, statelog.StopNotAsked)
		}
		recheck(1, everyNodeRuns)
		quiet(t, h, "a peer still finishing its reanchor")
		recheck(1, noNodeRuns)
		waits := func(when string) {
			t.Helper()
			if halt, stands := h.runner.Halted(time.Now()); !stands || halt.Cause != statelog.StopNoDonor {
				t.Fatalf("Halted = %+v (%v) %s, want %s", halt, stands, when, statelog.StopNoDonor)
			}
		}
		waits("once the peer is gone")
		// AN ASK ANOTHER LOG MADE says nothing of this one, nor does a view of the
		// fleet that cannot answer.
		h.runner.SnapshotAsked("")
		waits("after another log's ask")
		if _, _, err := h.runner.RecheckPassed(t.Context(), holds(1, func(context.Context, string) (bool, error) {
			return true, errors.New("not listed yet")
		})); err == nil {
			t.Error("RecheckPassed told nobody that it could not tell who runs")
		}
		waits("on a beat that could not tell who runs")
		recheck(2, noNodeRuns)
		quiet(t, h, "a peer whose row stands, which this node asks by")
	})

	// ITS SNAPSHOT IS THE ANSWER, whatever else this node found about its own rows,
	// and a reanchor here would be refused.
	t.Run("a recreated log a peer re-anchored", func(t *testing.T) {
		t.Parallel()
		h := newApplyHarness(t, probeDomain{})
		h.rebuild(probeDomain{}, born)
		if h.runner.ObserveStream(rebuilt) == nil {
			t.Fatal("a stream created an hour later established no rebuild")
		}
		if halt, stands := h.runner.Halted(time.Now()); !stands || halt.Cause != statelog.StopRecreated {
			t.Fatalf("Halted = %+v (%v) before the peer re-anchored, want the recreation", halt, stands)
		}
		passByPeer(t, h)
		quiet(t, h, "a recreated log whose peer re-anchored")
		namedByLogStopped(t, h)
		// AND THE REFUSAL SAYS THE SAME, leading with the peer: a reanchor is
		// refused while that one counts, and says so. It still IS a recreation,
		// which a node's gate is written by.
		refusal := h.runner.StreamIdentity()
		if !errors.Is(refusal, statelog.ErrGenerationPassed) || !errors.Is(refusal, statelog.ErrStreamRecreated) {
			t.Fatalf("StreamIdentity = %v, want the passed generation and the recreation", refusal)
		}
		if said := refusal.Error(); !strings.HasPrefix(said, statelog.ErrGenerationPassed.Error()) ||
			!strings.Contains(said, "adopts a snapshot") || !strings.Contains(said, "If none comes, ask `crewlet retention reanchor") {
			t.Errorf("the refusal says %q, want first that this node adopts the peer's snapshot, and then "+
				"whom to ask where none comes", said)
		}
		// ONCE ONLY EVICTED NODES HELD IT, the reanchor here is the answer to both.
		if _, _, err := h.runner.RecheckPassed(t.Context(), holds(1, everyNodeRuns)); err != nil {
			t.Fatalf("RecheckPassed: %v", err)
		}
		halt, stands := h.runner.Halted(time.Now())
		if refusal = h.runner.StreamIdentity(); !stands || halt.Cause != statelog.StopRecreated ||
			!strings.HasPrefix(refusal.Error(), statelog.ErrStreamRecreated.Error()) {
			t.Errorf("Halted = %+v (%v) beside the refusal %v, want both to name the recreation",
				halt, stands, refusal)
		}
	})

	// AN ASK THAT FAILS SAYS NOTHING of whether a snapshot is coming, even after one
	// that did: twice in a row, over a minute, somebody is told. What an ask concluded
	// stands.
	//
	// Mutation: speak at the first, inside the minute, or never, or keep the count over
	// an ask that was answered, and this fails.
	t.Run("a log a peer re-anchored, whose asks fail", func(t *testing.T) {
		t.Parallel()
		h := appliedThrough(t, 1)
		h.runner.SnapshotUnasked()
		h.runner.SnapshotUnasked()
		passByPeer(t, h)
		quiet(t, h, "a node whose asks failed before the reanchor")
		untold := func(when string) {
			t.Helper()
			before := time.Now()
			h.runner.SnapshotUnasked()
			first := time.Now()
			quiet(t, h, "one failed ask "+when)
			h.runner.SnapshotUnasked()
			// A MINUTE SINCE THE FIRST, however soon the second came.
			if halt, stands := h.runner.Halted(before.Add(statelog.StallGrace)); stands {
				t.Errorf("two failed asks %s are a halt (%+v) inside the grace, want none", when, halt)
			}
			if halt, stands := h.runner.Halted(first.Add(statelog.StallGrace + 1)); !stands || halt.Cause != statelog.StopNotAsked {
				t.Fatalf("Halted = %+v (%v) on the second failed ask %s, want %s", halt, stands, when,
					statelog.StopNotAsked)
			}
			namedByLogStopped(t, h)
		}
		untold("from the start")
		h.runner.SnapshotAsked("")
		quiet(t, h, "a node whose peer is taking its snapshot")
		untold("after one that said a snapshot is coming")
		h.runner.SnapshotFound()
		quiet(t, h, "a node a donor answered")
		untold("after a donor answered")
		h.runner.SnapshotAsked(statelog.StopNoDonor)
		h.runner.SnapshotUnasked()
		h.runner.SnapshotUnasked()
		if halt, stands := h.runner.Halted(afterGrace()); !stands || halt.Cause != statelog.StopNoDonor {
			t.Errorf("Halted = %+v (%v) as later asks fail, want %s, the last answer there was", halt, stands,
				statelog.StopNoDonor)
		}
	})

	// WHILE SOMEBODY CAN DONATE: a node that asked the fleet and got no offer
	// waits for somebody until one comes, and an evicted peer's generation moves
	// what it waits for.
	t.Run("a log a peer re-anchored, once a node offers its snapshot", func(t *testing.T) {
		t.Parallel()
		h := appliedThrough(t, 1)
		h.runner.SnapshotAsked(statelog.StopNoDonor)
		quiet(t, h, "a node nobody re-anchored past, offered nothing")
		passByPeer(t, h)
		quiet(t, h, "a node that has not asked")
		h.runner.SnapshotAsked(statelog.StopNoDonor)
		if halt, stands := h.runner.Halted(time.Now()); !stands || halt.Cause != statelog.StopNoDonor {
			t.Fatalf("Halted = %+v (%v) with no donor, want %s", halt, stands, statelog.StopNoDonor)
		}
		h.runner.SnapshotFound()
		quiet(t, h, "a node a donor answered")
		// ONE THIS NODE COULD NOT INSTALL is not installed by finding it again: the
		// next ask finds it first, and the alarm would clear and fire on each.
		h.runner.SnapshotAsked(statelog.StopNotInstalled)
		h.runner.SnapshotFound()
		if halt, stands := h.runner.Halted(time.Now()); !stands || halt.Cause != statelog.StopNotInstalled {
			t.Fatalf("Halted = %+v (%v) as the snapshot is offered again, want %s", halt, stands,
				statelog.StopNotInstalled)
		}
		h.runner.SnapshotAsked("")
		quiet(t, h, "a node whose peer is taking its snapshot")
		h.runner.SnapshotAsked(statelog.StopNoDonor)
		if _, _, err := h.runner.RecheckPassed(t.Context(), holds(1, everyNodeRuns)); err != nil {
			t.Fatalf("RecheckPassed: %v", err)
		}
		if halt, stands := h.runner.Halted(time.Now()); !stands || halt.Cause != statelog.StopPassed {
			t.Errorf("Halted = %+v (%v) once only evicted nodes hold it, want %s", halt, stands, statelog.StopPassed)
		}
	})

	// A PEER THAT SAYS A SNAPSHOT IS COMING IS BELIEVED FOR AN HOUR, however often it says
	// so: one whose copy never ends answers like one that has just begun, and no other
	// alarm speaks of the log. An offer ends the hour, and its transfer takes what it takes.
	//
	// Mutation: believe it for good, start the hour again on every answer, or let an offer
	// leave it running, and this fails.
	t.Run("a log a peer re-anchored, whose snapshot never comes", func(t *testing.T) {
		t.Parallel()
		h := appliedThrough(t, 1)
		passByPeer(t, h)
		before := time.Now()
		h.runner.SnapshotComing()
		first := time.Now()
		h.runner.SnapshotComing()
		if halt, stands := h.runner.Halted(before.Add(statelog.SnapshotAwaited)); stands {
			t.Errorf("Halted = %+v inside the hour, want none", halt)
		}
		if halt, stands := h.runner.Halted(first.Add(statelog.SnapshotAwaited + 1)); !stands ||
			halt.Cause != statelog.StopNotOffered {
			t.Errorf("Halted = %+v (%v) once the hour is over, want %s", halt, stands, statelog.StopNotOffered)
		}
		h.runner.SnapshotFound()
		if halt, stands := h.runner.Halted(first.Add(24 * statelog.SnapshotAwaited)); stands {
			t.Errorf("Halted = %+v as an offered snapshot transfers, want none", halt)
		}
	})

	t.Run("a recreation nobody confirmed", func(t *testing.T) {
		t.Parallel()
		h := newApplyHarness(t, probeDomain{})
		h.rebuild(probeDomain{}, born)
		h.fetch.offer(1, env(1, "edit", "a", "op-1", nil))
		if err := h.run(1); err != nil {
			t.Fatalf("run: %v", err)
		}
		// The runner is built on an instant its rows are not keyed to.
		h.rebuild(probeDomain{}, rebuilt)
		halted(t, h, statelog.ErrStreamRecreated)
		quiet(t, h, "a stop no live reading confirmed")
		namedByLogStopped(t, h)
		// THE LIVE STREAM IS THE ROWS' OWN: a rejoin re-keys the runner.
		h.runner.ObserveStream(born)
		quiet(t, h, "a stale verdict")
		// AND A READING THAT CONFIRMS IT IS WHAT MAKES IT ONE, through a re-run.
		h.runner.ObserveStream(rebuilt)
		for _, when := range []string{"confirmed", "confirmed, and run again"} {
			if halt, stands := h.runner.Halted(time.Now()); !stands || halt.Cause != statelog.StopRecreated {
				t.Fatalf("a recreation %s = %+v (%v), want the halt", when, halt, stands)
			}
			halted(t, h, statelog.ErrStreamRecreated)
		}
		// UNTIL THE ROWS ARE THE LIVE STREAM'S.
		if err := h.runner.Rejoined(h.runner.Committed(), rebuilt, rebuilt); err != nil {
			t.Fatalf("Rejoined: %v", err)
		}
		quiet(t, h, "an adoption")
	})
}

// EVERY CAUSE THIS BUILD DEFINES HAS WORDS, and a stop with none says where to
// read why rather than nothing.
func TestEveryStopCauseHasWords(t *testing.T) {
	t.Parallel()
	for _, cause := range append(slices.Clone(statelog.StopCauses), "") {
		if cause.Valid() == (cause == "") {
			t.Errorf("%q is valid = %v", cause, cause.Valid())
		}
		halt := statelog.Halt{Cause: cause, At: statelog.Position{Stream: probeStream, Generation: 1, Seq: 7}}
		fired := statelog.Evaluate(statelog.Reading{Stopped: &halt})
		where := halt.At.String()
		if cause == statelog.StopReadBefore || cause == statelog.StopUnplaced {
			where = halt.At.Stream // its rows read on, so a position would be another by the next beat; or nobody knows one
		}
		if len(fired) != 1 || !strings.Contains(fired[0].Detail, where) || strings.Contains(fired[0].Detail, "%") {
			t.Errorf("a halt over %q says %+v", cause, fired)
		}
		if named := strings.Contains(fired[0].Detail, "statelog_applier_stopped"); named != (cause == "") {
			t.Errorf("a halt over %q says %q", cause, fired[0].Detail)
		}
		// NO COMMAND ENDS FOUR OF THEM, and their lines say so and what to keep, rather than leave
		// somebody to try one that costs the log. NONE NAMES A COMMAND THERE ISN'T.
		unrepaired := cause == statelog.StopForged || cause == statelog.StopUnreadable || cause == statelog.StopHole ||
			cause == statelog.StopRowMissing
		if said := strings.Contains(fired[0].Detail, statelog.KeepAtBadRecord); said != unrepaired {
			t.Errorf("a halt over %q says %q", cause, fired[0].Detail)
		}
		if strings.Contains(fired[0].Detail, "-void") {
			t.Errorf("a halt over %q names a command that there isn't: %q", cause, fired[0].Detail)
		}
	}
}

// halted runs h's loop to a stop that wraps want.
func halted(t *testing.T, h *applyHarness, want error) *applyHarness {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := h.runner.Run(ctx); !errors.Is(err, want) || !errors.Is(err, statelog.ErrStopped) {
		t.Fatalf("Run = %v, want a stop over %v", err, want)
	}
	return h
}

// afterGrace is an instant at which failures recorded until now have lasted
// longer than [statelog.StallGrace].
func afterGrace() time.Time { return time.Now().Add(2 * statelog.StallGrace) }

// passByPeer has the register say a peer is a generation past h's rows.
func passByPeer(t *testing.T, h *applyHarness) {
	t.Helper()
	if !h.runner.ObserveFleetGeneration(2) {
		t.Fatal("the register's generation 2 established nothing")
	}
}

// passedByRecord is a node stopped at the record writer opened generation 2 with,
// which the register says nothing of.
func passedByRecord(t *testing.T, writer string) *applyHarness {
	t.Helper()
	h := newApplyHarness(t, probeDomain{})
	runner, err := statelog.NewRunner(statelog.RunnerDeps{
		Domain: probeDomain{}, Spec: specOf(probeDomain{}), Verifier: testVerifier(t, probeDomain{}),
		Applier: h.applier, Fetch: h.fetch, Log: h.fetch, Node: h.db, DB: h.estate, Metrics: h.metrics,
		Checkpoint: statelog.Position{Generation: 1}, NodeID: "node-self",
		Evicted: func(context.Context, string) (bool, error) { return false, nil },
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	h.runner = runner
	h.fetch.offer(1, env(1, "edit", "a", "op-a", nil))
	opened := env(2, "edit", "b", "op-b", nil)
	opened.Gen, opened.Writer = 2, writer
	h.fetch.offer(2, opened)
	return halted(t, h, statelog.ErrGenerationPassed)
}

// everyNodeRuns and noNodeRuns are the fleet's presence as
// [statelog.Runner.RecheckPassed] asks it.
func everyNodeRuns(context.Context, string) (bool, error) { return true, nil }
func noNodeRuns(context.Context, string) (bool, error)    { return false, nil }

// namedByLogStopped holds a read h refuses over its rows' history, and that read
// alone, to be `log_stopped`'s to judge.
func namedByLogStopped(t *testing.T, h *applyHarness) {
	t.Helper()
	for _, code := range []statelog.ReadRefusal{statelog.RefuseWrongStream, statelog.RefuseStalled} {
		kind, named := h.runner.NamedBy(statelog.Health{}, code)
		if named != (code == statelog.RefuseWrongStream) || (named && kind != statelog.KindLogStopped) {
			t.Errorf("a %s refusal is named by %q (%v)", code, kind, named)
		}
	}
}

// dropRetained takes every retained record out of h's rows, as adopting a peer's
// snapshot at the same checkpoint does.
func (h *applyHarness) dropRetained() {
	h.t.Helper()
	w, err := h.estate.Writer(h.t.Context())
	if err != nil {
		h.t.Fatalf("writer: %v", err)
	}
	defer func() { _ = w.Close() }()
	if err := w.Tx(h.t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(h.t.Context(), `DELETE FROM probe_log_deferred`)
		return err
	}); err != nil {
		h.t.Fatalf("drop the retained records: %v", err)
	}
}

// WHAT A LOG WITHOUT A PLACE COSTS THE AGENTS is said of the logs a seat needs, and of no other: this
// node takes on no more, while over any other log its agents go on.
//
// Mutation: say it of every log, or of none.
func TestALogWithoutAPlaceSaysWhetherAgentsWaitForIt(t *testing.T) {
	t.Parallel()
	for _, gates := range []bool{true, false} {
		halt := statelog.Halt{Cause: statelog.StopUnplaced, At: statelog.Position{Stream: probeStream}, Why: "damaged", Gates: gates}
		fired := statelog.Evaluate(statelog.Reading{Stopped: &halt})
		if len(fired) != 1 || strings.Contains(fired[0].Detail, "takes on no more agents") != gates ||
			!strings.Contains(fired[0].Detail, probeStream) || !strings.Contains(fired[0].Detail, "`crewlet restore` would replace them too") {
			t.Errorf("over a log that gates seats (%v) the alarm says %+v", gates, fired)
		}
		// Two things keep a snapshot out that it waits for otherwise, and only the log lines say which.
		for _, line := range []string{"`statelog_adoption_undecided`", "`statelog_join_unable`"} {
			if !strings.Contains(fired[0].Detail, line) {
				t.Errorf("the alarm doesn't name %s, where the reason stands: %s", line, fired[0].Detail)
			}
		}
	}
}

// THE REPORT SAYS IT FROM THE FIRST MOMENT, though the alarm waits for a second try, and nothing once the
// row reads.
//
// Mutation: say it only once the alarm stands.
func TestALostLogIsSaidBeforeItsAlarm(t *testing.T) {
	t.Parallel()
	h := appliedThrough(t, 1)
	if said := h.runner.LostSaid(time.Now()); said != "" {
		t.Errorf("a log that lost nothing says %q", said)
	}
	h.runner.Unplaced(t.Context(), errors.New("damaged"))
	if _, stands := h.runner.Halted(time.Now()); stands {
		t.Error("the alarm stands over the first try")
	}
	if said := h.runner.LostSaid(time.Now()); !strings.Contains(said, "damaged") || !strings.Contains(said, probeStream) {
		t.Errorf("it says %q, want the log and why", said)
	}
}
