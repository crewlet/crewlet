package statelog_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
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
			h.fetch.offer(1, env(1, "eviction", "node-b", "op-1", 9))
			return halted(t, h, statelog.ErrStopped)
		}, "Upgrade this node"},
		{statelog.StopUnknownKey, func(t *testing.T) *applyHarness {
			h := newApplyHarness(t, gatingDomain{})
			h.fetch.offerFramed(1, sealedUnder(t, "k9", env(1, "eviction", "node-b", "op-1", 1)))
			return halted(t, h, statelog.ErrStopped)
		}, "`secrets.keys`"},
		{statelog.StopForged, func(t *testing.T) *applyHarness {
			h := newApplyHarness(t, probeDomain{})
			h.fetch.offerFramed(1, []byte("not a frame"))
			return halted(t, h, statelog.ErrStopped)
		}, "cut its access to the broker"},
		{statelog.StopUnreadable, func(t *testing.T) *applyHarness {
			h := newApplyHarness(t, probeDomain{})
			h.fetch.offerFramed(1, probeSeal([]byte("not an envelope")))
			return halted(t, h, statelog.ErrStopped)
		}, "only the engine writes this stream"},
		{statelog.StopUnreadable, func(t *testing.T) *applyHarness {
			h := newApplyHarness(t, probeDomain{})
			scopeless := env(1, "edit", "a", "op-1", 1)
			scopeless.Scope = statelog.ScopeSet{}
			h.fetch.offer(1, scopeless)
			return halted(t, h, statelog.ErrStopped)
		}, "only the engine writes this stream"},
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
			if _, err := h.runner.RecheckPassed(t.Context(), 1); err != nil {
				t.Fatalf("RecheckPassed: %v", err)
			}
			return halted(t, h, statelog.ErrGenerationPassed)
		}, reanchor},
	} {
		t.Run(string(tc.cause), func(t *testing.T) {
			t.Parallel()
			h := tc.stop(t)
			halt, stands := h.runner.Halted()
			if !stands || halt.Cause != tc.cause || halt.At.Stream != probeStream {
				t.Fatalf("Halted = %+v (%v), want %s on %s", halt, stands, tc.cause, probeStream)
			}
			fired := statelog.Evaluate(statelog.Reading{Stopped: &halt})
			if len(fired) != 1 || fired[0].Kind != statelog.KindLogStopped {
				t.Fatalf("a halt raised %+v, want log_stopped alone", fired)
			}
			if !strings.Contains(fired[0].Detail, tc.says) || !strings.Contains(fired[0].Detail, halt.At.String()) {
				t.Errorf("the alarm says %q, want it to name %s and say %q", fired[0].Detail, halt.At, tc.says)
			}
			if upgrade := strings.Contains(fired[0].Detail, "Upgrade"); upgrade != (tc.cause == statelog.StopNewerBuild) {
				t.Errorf("the alarm over %s says %q: an upgrade ends a newer build's record alone",
					tc.cause, fired[0].Detail)
			}
		})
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
		if halt, stands := h.runner.Halted(); stands {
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
		quiet(t, halted(t, h, statelog.ErrGenerationPassed), "the stop over it")
	})

	t.Run("a recreation nobody confirmed", func(t *testing.T) {
		t.Parallel()
		h := newApplyHarness(t, probeDomain{})
		h.rebuild(probeDomain{}, born)
		h.fetch.offer(1, env(1, "edit", "a", "op-1", 1))
		if err := h.run(1); err != nil {
			t.Fatalf("run: %v", err)
		}
		// The runner is built on an instant its rows are not keyed to.
		h.rebuild(probeDomain{}, rebuilt)
		halted(t, h, statelog.ErrStreamRecreated)
		quiet(t, h, "a stop no live reading confirmed")
		// THE LIVE STREAM IS THE ROWS' OWN: a rejoin re-keys the runner.
		h.runner.ObserveStream(born)
		quiet(t, h, "a stale verdict")
		// AND A READING THAT CONFIRMS IT IS WHAT MAKES IT ONE, through a re-run.
		h.runner.ObserveStream(rebuilt)
		for _, when := range []string{"confirmed", "confirmed, and run again"} {
			if halt, stands := h.runner.Halted(); !stands || halt.Cause != statelog.StopRecreated {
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
		if len(fired) != 1 || !strings.Contains(fired[0].Detail, halt.At.String()) ||
			strings.Contains(fired[0].Detail, "%") {
			t.Errorf("a halt over %q says %+v", cause, fired)
		}
		if named := strings.Contains(fired[0].Detail, "statelog_applier_stopped"); named != (cause == "") {
			t.Errorf("a halt over %q says %q", cause, fired[0].Detail)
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

// passByPeer has the register say a peer is a generation past h's rows.
func passByPeer(t *testing.T, h *applyHarness) {
	t.Helper()
	if !h.runner.ObserveFleetGeneration(2) {
		t.Fatal("the register's generation 2 established nothing")
	}
}
