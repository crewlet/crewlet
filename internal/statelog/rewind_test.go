package statelog_test

import (
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// A LOG THAT ENDS BELOW ROWS THE FLEET HOLDS IS NAMED BY EVERY NODE THAT REFUSES
// OVER IT, after the grace: the node with those rows, which on one data node has
// no peer to say it, and each peer refusing its writes. The line says first that
// nothing was deleted, then whose rows reach furthest, the ones to re-anchor.
//
// Mutation: drop this node's own reading and the single node raises nothing;
// name the nearer of two and the re-anchor gives up what only the other holds.
func TestALogBelowTheFleetsRowsIsNamedByWhoeverRefusesOverIt(t *testing.T) {
	t.Parallel()
	peer := func(seq uint64) *statelog.Truncation {
		return &statelog.Truncation{Peer: "node-newer", Seq: seq, Last: 2}
	}
	for _, tc := range []struct {
		name  string
		own   bool
		peer  *statelog.Truncation
		node  string
		seq   uint64
		ahead bool
		says  []string
	}{
		{"this node's rows alone", true, nil, "node-self", 3, true,
			[]string{"this node, node-self,", "ends at 2", "up to 3", "answers nothing from its copy"}},
		{"a peer's rows alone", false, peer(9), "node-newer", 9, false,
			[]string{"node node-newer has rows up to 9", "refuses to write to it"}},
		{"a peer the log was written past", false,
			&statelog.Truncation{Peer: "node-newer", Seq: 2, Last: 3, Diverged: true}, "node-newer", 2, false,
			[]string{"another record at 2 than node node-newer applied", "refuses to write to it"}},
		{"both, the peer's further", true, peer(9), "node-newer", 9, true,
			[]string{"node node-newer has rows up to 9", "answers nothing from its copy"}},
		{"both, this node's as far", true, peer(3), "node-self", 3, true,
			[]string{"this node, node-self,", "up to 3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, clock := clockedThrough(t, 3)
			began := *clock
			if tc.own {
				h.runner.ObserveEnd(h.runner.Stance(), 2)
			}
			if tc.peer != nil {
				h.runner.ObserveTruncation(h.runner.Stance(), tc.peer)
			}
			// READ AGAIN LATER, as every heartbeat does: the verdict began at the first.
			*clock = began.Add(statelog.StallGrace)
			if tc.own {
				h.runner.ObserveEnd(h.runner.Stance(), 2)
			}
			if tc.peer != nil {
				h.runner.ObserveTruncation(h.runner.Stance(), tc.peer)
			}

			within, _ := h.runner.Rewound(*clock)
			if fired := statelog.Evaluate(statelog.Reading{Rewound: &within}); len(fired) != 0 {
				t.Errorf("inside the grace it raised %+v", fired)
			}
			past, stands := h.runner.Rewound(clock.Add(time.Second))
			if !stands || past.For != statelog.StallGrace+time.Second {
				t.Fatalf("Rewound = %+v (%v), want one that began at the first reading", past, stands)
			}
			if past.Node != tc.node || past.At.Seq != tc.seq || past.Ahead != tc.ahead {
				t.Errorf("Rewound = %+v, want %s at %d, ahead %v", past, tc.node, tc.seq, tc.ahead)
			}
			fired := statelog.Evaluate(statelog.Reading{Rewound: &past})
			if len(fired) != 1 || fired[0].Kind != statelog.KindLogTruncated {
				t.Fatalf("past the grace it raised %+v, want log_truncated alone", fired)
			}
			if !strings.HasPrefix(fired[0].Detail, "no node's rows were deleted") {
				t.Errorf("the alarm says %q, want first that nothing was deleted", fired[0].Detail)
			}
			for _, want := range append(tc.says, "crewlet retention reanchor -stream "+probeStream) {
				if !strings.Contains(fired[0].Detail, want) {
					t.Errorf("the alarm says %q, want it to say %q", fired[0].Detail, want)
				}
			}
		})
	}
}

// A READ REFUSED OVER ROWS PAST THE LOG'S END IS THIS ALARM'S FROM THE FIRST ONE,
// though the runner learns of the end only on a later heartbeat, or never, where a
// member that has not caught up answered the read alone. Another code is another
// fault, and so is a read refused beside a peer's rows, which refuse none.
//
// Mutation: ask the runner, and `read_refusals` stands for a day over it.
func TestAReadRefusedPastTheLogsEndIsNamedBeforeTheRunnerIsTold(t *testing.T) {
	t.Parallel()
	h, _ := clockedThrough(t, 3)
	health := func(last uint64) statelog.Health {
		return statelog.Health{Position: h.runner.Committed(), LastSeq: &last}
	}
	if _, stands := h.runner.Rewound(time.Now()); stands {
		t.Fatal("the premise: the runner has been told of the end")
	}
	for _, tc := range []struct {
		name  string
		last  uint64
		code  statelog.ReadRefusal
		named bool
	}{
		{"past the end", 2, statelog.RefuseWrongStream, true},
		{"past the end, refused for something else", 2, statelog.RefuseStalled, false},
		{"at the end", 3, statelog.RefuseWrongStream, false},
	} {
		if kind, named := h.runner.NamedBy(health(tc.last), tc.code); named != tc.named ||
			(named && kind != statelog.KindLogTruncated) {
			t.Errorf("%s: a %s refusal is named by %q (%v), want %v", tc.name, tc.code, kind, named, tc.named)
		}
	}
	// WHAT `log_stopped` JUDGES IS ITS OWN, rows past the end or not.
	h.fetch.rewrite(3, otherHistory)
	if _, err := h.runner.VerifyCheckpoint(t.Context()); err != nil {
		t.Fatalf("VerifyCheckpoint: %v", err)
	}
	if kind, named := h.runner.NamedBy(health(2), statelog.RefuseWrongStream); kind != statelog.KindLogStopped {
		t.Errorf("a refusal on a diverged log is named by %q (%v), want %s", kind, named, statelog.KindLogStopped)
	}
}

// NOTHING IS NAMED WHERE THE STATE ENDED OR ANOTHER VERDICT STANDS on this
// node's rows: an end that caught up, a peer that stands past it no more, a log a
// peer re-anchored (this node adopts its snapshot), and an applier that stopped,
// which `log_stopped` names.
//
// Mutation: drop the guard on the other verdicts and one cause raises two alarms.
func TestALogIsNotNamedBelowRowsAnotherVerdictSpeaksFor(t *testing.T) {
	t.Parallel()
	for name, then := range map[string]func(t *testing.T, h *applyHarness){
		"the end caught up": func(_ *testing.T, h *applyHarness) {
			h.runner.ObserveEnd(h.runner.Stance(), 3)
			h.runner.ObserveTruncation(h.runner.Stance(), nil)
		},
		"a peer re-anchored it": passByPeer,
		"the applier stopped": func(t *testing.T, h *applyHarness) {
			h.fetch.rewrite(3, otherHistory)
			if _, err := h.runner.VerifyCheckpoint(t.Context()); err != nil {
				t.Fatalf("VerifyCheckpoint: %v", err)
			}
			if _, halted := h.runner.Halted(time.Now()); !halted {
				t.Fatal("the premise: a diverged log is no halt")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, clock := clockedThrough(t, 3)
			h.runner.ObserveEnd(h.runner.Stance(), 2)
			h.runner.ObserveTruncation(h.runner.Stance(),
				&statelog.Truncation{Peer: "node-newer", Seq: 9, Last: 2})
			if _, stands := h.runner.Rewound(*clock); !stands {
				t.Fatal("the premise: neither reading established anything")
			}
			then(t, h)
			if got, stands := h.runner.Rewound(clock.Add(time.Hour)); stands {
				t.Errorf("Rewound = %+v, want none", got)
			}
		})
	}
}

// clockedThrough is [appliedThrough] for a node named node-self, on a clock the
// case moves once its loop has ended.
func clockedThrough(t *testing.T, n uint64) (*applyHarness, *time.Time) {
	t.Helper()
	h := newApplyHarness(t, probeDomain{})
	clock := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	runner, err := statelog.NewRunner(statelog.RunnerDeps{
		Domain: probeDomain{}, Spec: specOf(probeDomain{}),
		Verifier: testVerifier(t, probeDomain{}),
		Applier:  h.applier, Fetch: h.fetch, Log: h.fetch,
		Node: h.db, DB: h.estate, Metrics: h.metrics,
		Checkpoint: statelog.Position{Generation: 1},
		NodeID:     "node-self",
		Now:        func() time.Time { return clock },
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	h.runner = runner
	for seq := uint64(1); seq <= n; seq++ {
		h.fetch.offer(seq, env(seq, "edit", "object", "op-"+string(rune('0'+seq)), 1))
	}
	if err := h.run(n); err != nil {
		t.Fatalf("run through %d: %v", n, err)
	}
	return h, &clock
}
