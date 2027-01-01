package engine

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A PEER THAT RE-ANCHORED A REBUILT LOG AND IS GONE IS EVICTED FROM THE NODE IT LEFT
// BEHIND, over that node's own rows, which are keyed to the stream that was deleted. The
// node then re-anchors past the peer's generation and writes again, with every row it had.
func TestAPeerLostAfterReanchoringARebuiltLogIsEvictedOverTheRowsItLeft(t *testing.T) {
	t.Parallel()
	for name, published := range map[string]bool{
		"its row names the generation it opened": true,
		"it died before its row said so":         false,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, cfg := leftOnARebuiltLog(t)
			e, _ := bootNode(t, &b, cfg)
			running := opensAsALostPeer(t, e, published)
			res := evictsTheLostPeer(t, e, statelog.NewOpID(time.Now(), "evict-x"))
			for _, d := range res.Domains {
				rebuilt := d.Domain == running.domain.Name()
				if d.AfterReanchor != rebuilt || rebuilt && !strings.Contains(d.Remedy().Detail, "re-anchor that log here") {
					t.Errorf("%s's answer is %+v (%q), want the log built again alone to wait on a reanchor",
						d.Domain, d, d.Remedy().Detail)
				}
			}
			if !res.Complete() {
				t.Fatalf("the eviction over the rows left behind = %+v, want every log to hold it", res)
			}
			goesOnPastTheLostPeer(t, e, running)
		})
	}
}

// A LOST PEER WHOSE RECORD A TRIM LEFT IS GONE PAST with the force flag, since the log takes no
// eviction from the node it left behind, and what it wrote there with the discard flag, since it
// still counts. The record and the answer name it: with what its row
// said, and where it has none with all it can hold, up to the log's end. WHILE IT RUNS, no flag does.
//
// The retention report shows it on the new log until then, to the node it left behind.
//
// Mutations: name the peers with a row alone; let the force flag give its records up; ask nobody whether
// it runs, or not for the status.
func TestAPeerLostOnATrimmedRebuiltLogIsGonePast(t *testing.T) {
	t.Parallel()
	for name, published := range map[string]bool{"its row is there": true, "it has no row": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, cfg := leftOnARebuiltLog(t)
			e, _ := bootNode(t, &b, cfg)
			appendEvictionAs(t, e.core.Load().log.Domain(worklet.Domain{}.Name()),
				statelog.NewOpID(time.Now(), "evict-w"), "node-w", 0, "node-v")
			running := opensAsALostPeer(t, e, published)
			end := appendEvictionAs(t, running, statelog.NewOpID(time.Now(), "evict-u"), "node-u", 1, "node-x")
			if err := running.log.Purge(t.Context(), 2); err != nil {
				t.Fatalf("trim the tracker's log: %v", err)
			}
			view, err := e.ReanchorStatus(t.Context(), running.spec.Name)
			if err != nil || !strings.Contains(view.Forcing, `stop "node-x" and re-run here with the force flag`) || view.Barred != "" {
				t.Fatalf("the status says %q and %q (%v), want the force flag offered", view.Forcing, view.Barred, err)
			}
			report, up := e.RetentionReport(t.Context())
			at := slices.IndexFunc(report.Nodes, func(n statelog.NodeReport) bool { return n.NodeID == "node-x" })
			if published && (!up || at < 0 ||
				report.Nodes[at].Domains[running.domain.Name()].GenerationState != statelog.GenerationAhead) {
				t.Errorf("the retention report's nodes are %+v, want node-x ahead on the new log", report.Nodes)
			}
			ask := ReanchorRequest{Stream: running.spec.Name, By: reanchorOperator,
				Force: true, Confirm: statelog.ConfirmationOf(view.CreatedAt)}
			if plan, err := e.Reanchor(t.Context(), ask); !errors.Is(err, statelog.ErrReanchorRefused) ||
				!strings.Contains(err.Error(), `by "node-x"`) || view.Discards == nil || view.Discards.Writer != "node-x" {
				t.Fatalf("forced alone the reanchor answers %+v, %v beside %+v, want node-x's records asked about",
					plan, err, view.Discards)
			}
			ask.Discard = true
			lease, _, err := e.backends.Coord.TryAcquire(t.Context(), coord.NodeResource("node-x"), coord.AcquireOptions{
				Owner: "node-x:1", TTL: standInLease, Meta: map[string]any{"roles": []string{"data"}}})
			if err != nil || lease == nil {
				t.Fatalf("node-x's presence: %v, %v", lease, err)
			}
			if plan, err := e.Reanchor(t.Context(), ask); !errors.Is(err, statelog.ErrReanchorRefused) ||
				!strings.Contains(err.Error(), "node-x is running") {
				t.Fatalf("with both flags beside node-x, which runs, the reanchor answers %+v, %v, want it refused", plan, err)
			}
			for _, within := range []time.Duration{0, time.Minute} {
				view, err := e.ReanchorStatusWithin(t.Context(), running.spec.Name, within)
				if err != nil || view.Forcing != "" || !strings.Contains(view.Barred, `THE FORCE FLAG DOESN'T HELP WHILE "node-x" runs`) {
					t.Errorf("beside node-x, which runs, the status within %s says %q and %q (%v), want that no flag helps", within, view.Forcing, view.Barred, err)
				}
			}
			if _, err := e.backends.Coord.Release(t.Context(), lease.Resource, lease.Owner, lease.Epoch); err != nil {
				t.Fatalf("stop node-x: %v", err)
			}
			plan, err := e.Reanchor(t.Context(), ask)
			if err != nil || plan.Generation != 2 {
				t.Fatalf("the forced reanchor = %+v, %v, want it into generation 2", plan, err)
			}
			upTo := end
			if published {
				upTo = 2
			}
			if len(plan.GivenUp) != 1 || plan.GivenUp[0].Node != "node-x" || plan.GivenUp[0].Generation != 1 ||
				plan.GivenUp[0].Seq != upTo || plan.GivenUp[0].StoredAt.IsZero() {
				t.Errorf("it went past %+v, want node-x at generation 1 up to %d", plan.GivenUp, upTo)
			}
			mustEvict(t, e, "a write after the reanchor", "op-after", "node-after")
		})
	}
}

// EACH NODE IS JUDGED BY THE LOG AS IT IS NOW where it was built again under this node while it
// ran, which holds the old one's instant until it re-anchors: a node on the new log is ahead,
// and one that never left the old one is left behind beside this one.
//
// Mutation: judge a node's row by the stream these rows are of.
func TestTheReportJudgesNodesByTheLogBuiltAgainUnderThisOne(t *testing.T) {
	t.Parallel()
	b, cfg := bootstrapOfB(t)
	e, back := bootNode(t, &b, cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	mustEvict(t, e, "a write before the log is rebuilt", "op-before", "node-before")
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())
	old := running.runner.StreamCreatedAt()
	rebuildLog(t, jetStreamOn(t, back), running.spec)
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the tracker's log: %v", err)
	}
	for node, at := range map[string]coord.DomainPosition{
		"node-x": {Generation: 1, Seq: 1, AppliedThrough: 1, StreamCreatedAt: stats.CreatedAt},
		"node-y": {Seq: 1, AppliedThrough: 1, StreamCreatedAt: old},
	} {
		if err := e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: node, At: time.Now().UTC(),
			Domains: map[string]coord.DomainPosition{running.domain.Name(): at}}); err != nil {
			t.Fatalf("publish %s's row: %v", node, err)
		}
	}
	report, up := e.RetentionReport(t.Context())
	got := map[string]statelog.GenerationState{}
	for _, n := range report.Nodes {
		got[n.NodeID] = n.Domains[running.domain.Name()].GenerationState
	}
	if !up || got["node-x"] != statelog.GenerationAhead || got["node-y"] != statelog.GenerationLeft {
		t.Errorf("the retention report says %v (%v), want node-x ahead on the new log and node-y left on the old", got, up)
	}
}

// A NODE THE LOST PEER EVICTED FIRST CAN'T EVICT IT: no node on the new log applies what
// that one writes. The refusal sends the gesture to a node that stands there, and one
// started with an empty database under another id is enough.
func TestAPeerLostAfterEvictingTheNodeItLeftIsEvictedFromANodeStartedEmpty(t *testing.T) {
	t.Parallel()
	b, cfg := leftOnARebuiltLog(t)
	e, back := bootNode(t, &b, cfg)
	running := opensAsALostPeer(t, e, true)
	appendEvictionAs(t, running, statelog.NewOpID(time.Now(), "evict-b"), b.Node.ID, 1, "node-x")
	refused := false
	for _, d := range evictsTheLostPeer(t, e, statelog.NewOpID(time.Now(), "evict-x")).Domains {
		if d.Domain != running.domain.Name() {
			continue
		}
		var refusal *statelog.Unavailable
		refused = errors.As(d.Err, &refusal) && refusal.Reason == statelog.ReasonEvicted &&
			strings.Contains(refusal.Detail, "node-x evicted this node") && d.Remedy().Offers(statelog.GateOtherNode)
		if !refused {
			t.Errorf("the eviction from the node node-x evicted = %+v, %q, want it sent elsewhere", d, d.Remedy())
		}
	}
	if !refused {
		t.Fatal("the tracker's log took an eviction from a node evicted on it")
	}
	stopNode(e, back)
	b.Node.ID, b.Store.Path = "node-d", filepath.Join(filepath.Dir(b.Store.Path), "..", "d", "crewlet.db")
	SeedStore(t, &b)
	e, _ = bootNode(t, &b, cfg)
	// THE SAME GESTURE ASKED AGAIN WHILE IT IS BEHIND, as the verb says to: it reads every log from the
	// start, and on a busy machine that outlasts the seconds an eviction waits.
	var res GateResult
	op := statelog.NewOpID(time.Now(), "evict-x")
	waitUntil(t, 60*time.Second, "node-d to have read its logs", func() bool {
		res = evictsTheLostPeer(t, e, op)
		return !slices.ContainsFunc(res.Domains, func(d DomainGate) bool {
			var refusal *statelog.Unavailable
			return errors.As(d.Err, &refusal) && refusal.Reason == statelog.ReasonBehind
		})
	})
	if !res.Complete() {
		t.Fatalf("the eviction from a node started empty = %+v, want every log to hold it", res)
	}
}

// A NODE OF AN OLDER BUILD WOULD STOP AT A RECORD THAT CARRIES EVICTIONS, so the reanchor that
// writes one waits until that node is upgraded, evicted or given up on.
//
// Mutation: publish without asking who reads it.
func TestAReanchorWaitsForANodeThatCantReadItsRecord(t *testing.T) {
	t.Parallel()
	b, cfg := leftOnARebuiltLog(t)
	e, _ := bootNode(t, &b, cfg)
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())
	says := func(fields []string) {
		t.Helper()
		if err := e.backends.Fleet.PutRecordReads(t.Context(), coord.RecordReads{Log: running.domain.Name(),
			NodeID: "node-old", Fields: fields, At: time.Now().UTC()}); err != nil {
			t.Fatalf("record what node-old reads: %v", err)
		}
	}
	if err := e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-old", At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{running.domain.Name(): {}}}); err != nil {
		t.Fatalf("publish node-old's row: %v", err)
	}
	reanchor := func() error {
		view, err := e.ReanchorStatus(t.Context(), running.spec.Name)
		if err != nil {
			t.Fatalf("ReanchorStatus: %v", err)
		}
		_, err = e.Reanchor(t.Context(), ReanchorRequest{Stream: running.spec.Name, By: reanchorOperator,
			Confirm: statelog.ConfirmationOf(view.CreatedAt)})
		return err
	}
	says([]string{})
	if err := reanchor(); !errors.Is(err, statelog.ErrReanchorRefused) ||
		!strings.Contains(toldOrError(err), "node-old runs an older build") {
		t.Fatalf("over a node that can't read the record = %v, want a refusal naming it", err)
	}
	says(running.domain.RecordFields().Names())
	if err := reanchor(); err != nil {
		t.Fatalf("once node-old is upgraded: %v", err)
	}
}

// saysItReads records that node's build reads every field of running's log, as a running node
// of this build does.
func saysItReads(t *testing.T, e *Engine, running *runningLog, nodes ...string) {
	t.Helper()
	for _, node := range nodes {
		if err := e.backends.Fleet.PutRecordReads(t.Context(), coord.RecordReads{Log: running.domain.Name(),
			NodeID: node, Fields: running.domain.RecordFields().Names(), At: time.Now().UTC()}); err != nil {
			t.Fatalf("record what %s reads: %v", node, err)
		}
	}
}

// bootstrapOfB is node-b's bootstrap over an empty store, and the company it runs.
func bootstrapOfB(t *testing.T) (config.Bootstrap, *config.Company) {
	t.Helper()
	base := brokertest.TempDir(t)
	b := testBootstrap(t)
	b.Node.ID = "node-b"
	b.Store.Path = filepath.Join(base, "b", "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(base, "stream"))
	SeedStore(t, &b)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	return b, cfg
}

// leftOnARebuiltLog is a stopped node with a row of the tracker's, whose log was deleted since.
func leftOnARebuiltLog(t *testing.T) (config.Bootstrap, *config.Company) {
	t.Helper()
	b, cfg := bootstrapOfB(t)
	e, back := bootNode(t, &b, cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	mustEvict(t, e, "a write before the log is rebuilt", "op-before", "node-before")
	js := jetStreamOn(t, back)
	e.Stop(context.Background())
	if err := js.DeleteStream(t.Context(), worklet.Domain{}.Stream().Name); err != nil {
		t.Fatalf("delete the tracker's log: %v", err)
	}
	back.Close(context.Background())
	return b, cfg
}

// opensAsALostPeer puts node-x's record opening generation 1 on the rebuilt log and, where
// published, its row on the register.
func opensAsALostPeer(t *testing.T, e *Engine, published bool) *runningLog {
	t.Helper()
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())
	stats, err := running.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the tracker's log: %v", err)
	}
	record, _, err := worklet.GenerationRecord{}.GenerationRecord(statelog.GenerationFacts{
		Generation: 1, Case: statelog.ReanchorRecreated, By: "ops-x", Writer: "node-x", At: time.Now().UTC(),
		Gates:  statelog.DecidedGates{Evicted: []statelog.CarriedEviction{{Node: "node-before", By: "ops", At: time.Now().UTC()}}},
		Inputs: statelog.ReanchorInputs{Stream: running.spec.Name, StreamCreatedAt: stats.CreatedAt},
	})
	if err != nil {
		t.Fatalf("encode node-x's generation record: %v", err)
	}
	zero := uint64(0)
	seq, _, err := running.log.Append(t.Context(), running.spec.SubjectPrefix+"."+record.Subject.String(),
		record.OpID, &zero, running.signer.Seal(record.Payload))
	if err != nil {
		t.Fatalf("append node-x's generation record: %v", err)
	}
	if published {
		_, _, stored, held, err := running.log.At(t.Context(), seq)
		if err != nil || !held {
			t.Fatalf("read node-x's generation record back: %v, %v", held, err)
		}
		if err := e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-x", At: time.Now().UTC(),
			Domains: map[string]coord.DomainPosition{running.domain.Name(): {Generation: 1, Seq: seq,
				AppliedThrough: seq, StreamCreatedAt: stats.CreatedAt,
				CheckpointStoredAt: statelog.AppliedInstant(stored)}}}); err != nil {
			t.Fatalf("publish node-x's row: %v", err)
		}
	}
	if _, err := e.Reanchor(t.Context(), ReanchorRequest{Stream: running.spec.Name, By: reanchorOperator, Force: true,
		Confirm: statelog.ConfirmationOf(stats.CreatedAt)}); err == nil {
		t.Fatal("the log was re-anchored while node-x still counts")
	} else {
		t.Logf("a forced reanchor while node-x counts: %s", toldOrError(err))
	}
	return running
}

func evictsTheLostPeer(t *testing.T, e *Engine, op string) GateResult {
	t.Helper()
	res, err := e.NodeGate().Evict(t.Context(), GateRequest{Node: "node-x", OpID: op, By: gateOperator})
	if err != nil {
		t.Fatalf("evict node-x: %v", err)
	}
	return res
}

func goesOnPastTheLostPeer(t *testing.T, e *Engine, running *runningLog) {
	t.Helper()
	view, err := e.ReanchorStatus(t.Context(), running.spec.Name)
	if err != nil {
		t.Fatalf("ReanchorStatus: %v", err)
	}
	plan, err := e.Reanchor(t.Context(), ReanchorRequest{Stream: running.spec.Name, By: reanchorOperator,
		Confirm: statelog.ConfirmationOf(view.CreatedAt)})
	if err != nil || plan.Generation != 2 || plan.Case != statelog.ReanchorRecreated {
		t.Fatalf("the reanchor once node-x is evicted = %+v, %v, want the rebuilt log's into generation 2", plan, err)
	}
	mustEvict(t, e, "a write after the reanchor", "op-after", "node-after")
	for _, node := range []string{"node-before", "node-x", "node-after"} {
		if got := countRows(t, e, `SELECT COUNT(*) FROM tracker_evictions
			WHERE node_id = ? AND readmitted_position IS NULL`, node); got != 1 {
			t.Errorf("%d eviction row(s) of %s, want 1", got, node)
		}
	}
}
