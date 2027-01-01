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
		{"a peer that can't say where its rows are", false, &statelog.Truncation{Peer: "node-newer", Seq: 9, Last: 2, Unplaced: true},
			"node-newer", 9, false, []string{"node node-newer had read", "up to 9", "can't say where its rows are", "stop it",
				"never on node node-newer", "refuses to write to it"}},
		{"both, the peer's further", true, peer(9), "node-newer", 9, true,
			[]string{"node node-newer has rows up to 9", "answers nothing from its copy"}},
		{"both as far, the peer's id the lower", true, peer(3), "node-newer", 3, true,
			[]string{"node node-newer has rows up to 3", "answers nothing from its copy"}},
		{"both as far, this node's id the lower", true, &statelog.Truncation{Peer: "node-z", Seq: 3, Last: 2},
			"node-self", 3, true, []string{"this node, node-self,", "up to 3"}},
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
			for _, want := range append(tc.says, "`crewlet retention reanchor -stream "+probeStream+
				"` on the node you choose for every such log") {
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
// Mutation: ask the runner, and `read_refusals` stands over it too.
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

// THE WAIT BEGINS ONCE, at the first reading of either finding: later readings
// move the end, name another peer or come before the checkpoint is loaded, and
// none starts the minute again or counts it from nowhere.
//
// Mutation: drop the start where only the end moves, and the alarm fires on the
// spot; take the later of two starts, and it is late by the difference.
func TestTheWaitOfARewoundLogBeginsAtTheFirstReading(t *testing.T) {
	t.Parallel()
	own := func(h *applyHarness, last uint64) { h.runner.ObserveEnd(h.runner.Stance(), last) }
	unloaded := func(h *applyHarness, last uint64) {
		at := h.runner.Committed()
		h.runner.ObserveEnd(h.runner.StanceAt(statelog.Position{Stream: at.Stream, Generation: at.Generation}), last)
	}
	peer := func(h *applyHarness, last uint64) {
		h.runner.ObserveTruncation(h.runner.Stance(), &statelog.Truncation{Peer: "node-newer", Seq: 9, Last: last})
	}
	for _, tc := range []struct {
		name        string
		first, then func(*applyHarness, uint64)
	}{
		{"this node's end moves", own, own},
		{"its end moves before the checkpoint is loaded", own, unloaded},
		{"a peer's end moves", peer, peer},
		{"this node's, then a peer's", own, peer},
		{"a peer's, then this node's", peer, own},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, clock := clockedThrough(t, 3)
			tc.first(h, 1)
			*clock = clock.Add(30 * time.Second)
			tc.then(h, 2)
			if got, _ := h.runner.Rewound(*clock); got.For != 30*time.Second {
				t.Errorf("Rewound = %+v, want 30 s from the first reading", got)
			}
		})
	}
}

// EVERY NODE'S LINE NAMES THE SAME NODE, two that reach as far included: with each
// naming itself, an operator who follows both re-anchors on both, and neither can
// adopt from the other.
//
// Mutation: let a tie name whoever looks.
func TestEveryNodeNamesTheSameNodeOfTwoThatReachAsFar(t *testing.T) {
	t.Parallel()
	named := map[string]string{}
	for self, peer := range map[string]string{"node-a": "node-b", "node-b": "node-a"} {
		h, clock := clockedAs(t, self, 3)
		h.runner.ObserveEnd(h.runner.Stance(), 2)
		h.runner.ObserveTruncation(h.runner.Stance(), &statelog.Truncation{Peer: peer, Seq: 3, Last: 2})
		got, _ := h.runner.Rewound(*clock)
		named[self] = got.Node
	}
	if named["node-a"] != "node-a" || named["node-b"] != "node-a" {
		t.Errorf("the nodes name %v, want node-a on both", named)
	}
}

// A LOG EACH DATA NODE KEEPS ITS OWN COPY OF is re-anchored on each: sent to the one
// node chosen for the restore, an operator would leave every other copy refused.
//
// Mutation: say one node for every log, and the usage log's line says it too.
func TestALogEachNodeKeepsItselfIsReanchoredOnEach(t *testing.T) {
	t.Parallel()
	h := newApplyHarness(t, anonymousProbe{})
	for seq := uint64(1); seq <= 3; seq++ {
		h.fetch.offer(seq, env(seq, "edit", "object", "op-"+string(rune('0'+seq)), nil))
	}
	if err := h.run(3); err != nil {
		t.Fatalf("run through 3: %v", err)
	}
	h.runner.ObserveEnd(h.runner.Stance(), 2)
	rewind, stands := h.runner.Rewound(time.Now().Add(time.Hour))
	if !stands {
		t.Fatal("the premise: rows past the end established nothing")
	}
	h.fetch.rewrite(3, otherHistory)
	if _, err := h.runner.VerifyCheckpoint(t.Context()); err != nil {
		t.Fatalf("VerifyCheckpoint: %v", err)
	}
	halt, halted := h.runner.Halted(time.Now())
	if !halted {
		t.Fatal("the premise: a diverged log is no halt")
	}
	for _, a := range statelog.Evaluate(statelog.Reading{Rewound: &rewind, Stopped: &halt}) {
		if !strings.Contains(a.Detail, "re-anchors its own copy of this log") ||
			strings.Contains(a.Detail, "choose") {
			t.Errorf("%s says %q, want each node to re-anchor its own copy", a.Kind, a.Detail)
		}
	}
}

// WHERE EACH LOG'S ROWS REACH FURTHEST ON ANOTHER NODE, one alarm carries both
// lines and its advice is one node for the whole restore: what each line says of
// the one log would send the operator to two.
func TestTwoLogsThatNameTwoNodesAreAnsweredOnOne(t *testing.T) {
	t.Parallel()
	first, second := healthyDomain("first", true), healthyDomain("second", true)
	rewound := func(d *statelog.DomainInputs, node string) {
		d.Rewound = &statelog.Rewind{Self: "node-1", Node: node, Last: 5, For: 2 * time.Minute,
			At: statelog.Position{Stream: d.Stream, Generation: 1, Seq: 9}}
	}
	rewound(&first, "node-2")
	rewound(&second, "node-3")
	rep := statelog.NewReport(statelog.ReportInputs{NodeID: "node-1", At: reportAt, RegisterReadable: true,
		ReplayWindow: replayWindow, BackupMaxAge: 24 * time.Hour,
		Domains: []statelog.DomainInputs{first, second}})
	for _, a := range rep.Alarms {
		if a.Kind != statelog.KindLogTruncated {
			continue
		}
		if len(a.Domains) != 2 {
			t.Errorf("the alarm is about %+v, want both logs", a.Domains)
		}
		for _, want := range []string{"start every data node", "evict one that is gone for good",
			"choose ONE node for the whole restore", "crewlet retention status", "adopt from neither",
			// The same restore can stop this node on another log, under an alarm of its
			// own: two alarms, each saying to choose, must not send anybody to two nodes.
			"`log_stopped` names over the same restore counts too: re-anchor it on the same node",
			"and `log_stopped` does not name that log there"} {
			if !strings.Contains(a.Remedy, want) {
				t.Errorf("the advice says %q, want it to say %q", a.Remedy, want)
			}
		}
		return
	}
	t.Errorf("two rewound logs raised %+v, want log_truncated", rep.Alarms)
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
		"this node re-anchored it": func(t *testing.T, h *applyHarness) {
			if err := h.runner.Reanchored(statelog.Checkpoint{
				At:      statelog.Position{Stream: probeStream, Generation: 2, Seq: 2},
				KeyedTo: time.Now(), StoredAt: time.Now(),
			}); err != nil {
				t.Fatalf("Reanchored: %v", err)
			}
		},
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

// clockedThrough is [clockedAs] for a node named node-self.
func clockedThrough(t *testing.T, n uint64) (*applyHarness, *time.Time) {
	t.Helper()
	return clockedAs(t, "node-self", n)
}

// clockedAs is [appliedThrough] for a node of that name, on a clock the case
// moves once its loop has ended.
func clockedAs(t *testing.T, node string, n uint64) (*applyHarness, *time.Time) {
	t.Helper()
	h := newApplyHarness(t, probeDomain{})
	clock := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	runner, err := statelog.NewRunner(statelog.RunnerDeps{
		Domain: probeDomain{}, Spec: specOf(probeDomain{}),
		Verifier: testVerifier(t, probeDomain{}),
		Applier:  h.applier, Fetch: h.fetch, Log: h.fetch,
		Node: h.db, DB: h.estate, Metrics: h.metrics,
		Checkpoint: statelog.Position{Generation: 1},
		NodeID:     node,
		Now:        func() time.Time { return clock },
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	h.runner = runner
	for seq := uint64(1); seq <= n; seq++ {
		h.fetch.offer(seq, env(seq, "edit", "object", "op-"+string(rune('0'+seq)), nil))
	}
	if err := h.run(n); err != nil {
		t.Fatalf("run through %d: %v", n, err)
	}
	return h, &clock
}
