package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
	"github.com/crewlet/crewlet/internal/worklet"
)

// splitOf is what a reanchor of running's log here would split the fleet over, "" for nothing, read as the status reads it, WHICH SAYS IT
// ONLY WHERE THERE IS SOMETHING TO RE-ANCHOR.
func splitOf(t *testing.T, e *Engine, running *runningLog) string {
	t.Helper()
	in, err := e.reanchorInputs(t.Context(), running)
	if err != nil {
		t.Fatalf("read what a reanchor of %s goes by: %v", running.spec.Name, err)
	}
	if in.Elsewhere, err = e.reanchoredElsewhere(t.Context(), running); err != nil {
		t.Fatalf("read who re-anchored the other logs: %v", err)
	}
	e.evictionElsewhere(t.Context(), running, &in, 0)
	if split := in.Splitting(); split != nil {
		return toldOrError(split)
	}
	return ""
}

// A LOG THAT NOTHING WAS WRITTEN TO ANSWERS FOR ITSELF, though a peer that re-anchored another one stands at its beginning:
// that peer had read no record of it, so there is none to look for.
//
// Mutation: look for the record that a peer at 0 stands on.
func TestTheStatusOfAnEmptyLogIsReadBesideAPeerThatStandsAtItsBeginning(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	quietHeartbeat(s)
	tracker, pages := s.Domain(worklet.Domain{}.Name()), s.Domain(doclet.Domain{}.Name())
	stats, err := pages.log.Stats(t.Context())
	if err != nil || stats.FirstSeq != 0 || stats.LastSeq != 0 {
		t.Fatalf("the pages' log holds %d to %d (%v), want nothing", stats.FirstSeq, stats.LastSeq, err)
	}
	if err = e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-b", At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{
			tracker.domain.Name(): {Generation: tracker.runner.Committed().Generation + 1, Seq: 1, AppliedThrough: 1,
				StreamCreatedAt: tracker.runner.StreamCreatedAt()},
			pages.domain.Name(): {StreamCreatedAt: stats.CreatedAt},
		}}); err != nil {
		t.Fatalf("publish node-b's row: %v", err)
	}
	if _, err := e.ReanchorStatus(t.Context(), pages.spec.Name); err != nil {
		t.Errorf("the status of a log that is empty: %v", err)
	}
	if said, named := splitOf(t, e, pages), "node-b already re-anchored "+tracker.spec.Name; !strings.Contains(said, named) {
		t.Errorf("of a log that is empty it says %q, want %q", said, named)
	}
}

// A LOG IS NOT RE-ANCHORED HERE WHILE A PEER RE-ANCHORED ANOTHER ONE, and the
// refusal says what to do by where that peer's rows stand on this log. The peer
// is found by its row, or by the record it left on the log before it went down;
// an evicted one counts for nothing. ITS EVICTION COUNTS ON EVERY LOG, so the answer names the others where that gives something up: the one
// it re-anchored, and each that lost what its rows hold.
//
// Mutations: name no log beside this one; name one on which that peer's rows end within the log, or one it has no row of; say that the other log is trimmed only where it was built again.
func TestAReanchorIsRefusedWhileAPeerReanchoredAnotherLog(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	quietHeartbeat(s)
	tracker, pages := s.Domain(worklet.Domain{}.Name()), s.Domain(doclet.Domain{}.Name())
	if _, _, err := e.native.Load().pages.EnsureContainer(t.Context(), testActivation, "ENG", "Engineering", "here"); err != nil {
		t.Fatalf("a page write: %v", err)
	}
	mustEvict(t, e, "a tracker write", "op-1", "node-x")
	stats, err := pages.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the pages log: %v", err)
	}
	next := tracker.runner.Committed().Generation + 1
	splitting := func(peer string, trackerGen uint32, onPages *coord.DomainPosition) string {
		t.Helper()
		if peer != "" {
			row := coord.NodePositions{NodeID: peer, At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{
				tracker.domain.Name(): {Generation: trackerGen, Seq: 1, AppliedThrough: 1,
					StreamCreatedAt: tracker.runner.StreamCreatedAt()},
			}}
			if onPages != nil {
				row.Domains[pages.domain.Name()] = *onPages
			}
			if err := e.backends.Fleet.PutPositions(t.Context(), row); err != nil {
				t.Fatalf("publish %s's row: %v", peer, err)
			}
		}
		return splitOf(t, e, pages)
	}
	at := func(seq uint64) *coord.DomainPosition {
		return &coord.DomainPosition{Seq: seq, AppliedThrough: seq, StreamCreatedAt: stats.CreatedAt}
	}
	if says := splitting("", 0, nil); says != "" {
		t.Fatalf("with no peer the status says %q", says)
	}
	if says := splitting("node-b", next-1, at(stats.LastSeq)); says != "" {
		t.Fatalf("over a peer that re-anchored nothing the status says %q", says)
	}
	const there, nothing = "Re-anchor CREWLET_PAGES_LOG on node-b too", "nothing to re-anchor there"
	diverged := at(stats.LastSeq)
	diverged.LogDiverged = true
	for name, tc := range map[string]struct {
		pages *coord.DomainPosition
		says  string
	}{
		"its rows end within this log":  {at(stats.LastSeq), nothing},
		"its rows are past its end":     {at(stats.LastSeq + 7), there},
		"its rows hold another history": {diverged, there},
		"its row says nothing of it":    {nil, there},
	} {
		says := splitting("node-b", next, tc.pages)
		if !strings.Contains(says, "node-b already re-anchored "+tracker.spec.Name) || !strings.Contains(says, tc.says) {
			t.Errorf("where %s the status says %q, want node-b, the tracker's log and %q", name, says, tc.says)
		}
		if too := "run this verb on " + tracker.spec.Name + " before it too"; !strings.Contains(says, too) {
			t.Errorf("where %s the status says %q, want %q", name, says, too)
		}
		// The other way round, by the facts of the tracker's log, which has nothing to re-anchor here.
		in, err := e.reanchorInputs(t.Context(), tracker)
		if err != nil {
			t.Fatal(err)
		}
		e.evictionElsewhere(t.Context(), tracker, &in, 0)
		too := tc.says == there && tc.pages != nil
		if slices.ContainsFunc(in.EvictedOn, func(log words.Said) bool { return log == words.Said(pages.spec.Name) }) != too {
			t.Errorf("where %s the eviction counts beside the tracker's log on %v, the pages' among them: want %v", name, in.EvictedOn, too)
		}
	}

	// THE TRANSITION REFUSES TOO, whatever is forced: only the case comes first, so
	// the log is made to look lost.
	in, err := e.reanchorInputs(t.Context(), pages)
	if err != nil {
		t.Fatalf("reanchorInputs: %v", err)
	}
	if in.Elsewhere, err = e.reanchoredElsewhere(t.Context(), pages); err != nil || len(in.Elsewhere) != 1 {
		t.Fatalf("reanchoredElsewhere = %+v, %v, want node-b's tracker", in.Elsewhere, err)
	}
	in.Position, in.Diverged = in.LastSeq+3, true
	if _, err := statelog.PermitReanchor(in, statelog.ReanchorGuard{Confirm: statelog.ConfirmationOf(in.StreamCreatedAt),
		Force: true, Discard: true}); !errors.Is(err, statelog.ErrReanchorRefused) ||
		!strings.Contains(toldOrError(err), "neither can adopt from the other") {
		t.Fatalf("a forced reanchor = %v, want the split refused", err)
	}

	// EVICTED, it is nobody's donor.
	appendEvictionOf(t, s, tracker, "op-evict-b", "node-b")
	if says := splitting("", 0, nil); says != "" {
		t.Errorf("over an evicted peer the status says %q", says)
	}

	// A PEER THAT WENT DOWN BEFORE ITS ROW SAID SO left its record.
	stats, err = tracker.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the tracker's log: %v", err)
	}
	record, keeps, err := worklet.GenerationRecord{}.GenerationRecord(statelog.GenerationFacts{
		Generation: next, Case: statelog.ReanchorRestored, By: "ops-1", Writer: "node-c", At: time.Now().UTC(),
		Inputs: statelog.ReanchorInputs{Stream: tracker.spec.Name, StreamCreatedAt: stats.CreatedAt, KeyedTo: stats.CreatedAt},
	})
	if err != nil || !keeps {
		t.Fatalf("encode node-c's generation record: %v", err)
	}
	if _, _, err := tracker.log.Append(t.Context(), tracker.spec.SubjectPrefix+"."+record.Subject.String(),
		record.OpID, nil, tracker.signer.Seal(record.Payload)); err != nil {
		t.Fatalf("append node-c's generation record: %v", err)
	}
	if says := splitting("", 0, nil); !strings.Contains(says, "node-c already re-anchored "+tracker.spec.Name) {
		t.Errorf("over a record no row names the status says %q, want node-c", says)
	}

	// THAT LOG TRIMMED PAST WHERE THIS NODE'S ROWS STOPPED takes no eviction from it, which is told along. node-b
	// counts again then: these rows can't say that nobody took it back in what the trim removed.
	waitUntil(t, 20*time.Second, "the tracker's rows to stop at node-c's record", func() bool { return tracker.runner.Stopped() != nil })
	if says := splitting("node-c", next, nil); !strings.Contains(says, "node-c") {
		t.Fatalf("over node-c's row the status says %q, want node-c", says)
	}
	quietRetention(t, e)
	for _, want := range [][]string{{"node-c"}, {"node-b, trimmed", "node-c, trimmed"}} {
		others, err := e.reanchoredElsewhere(t.Context(), pages)
		var got []string
		for _, other := range others {
			if got = append(got, other.Peer); other.Trimmed {
				got[len(got)-1] += ", trimmed"
			}
		}
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("the tracker's log is re-anchored by %s (%v), want %s", strings.Join(got, "; "), err, strings.Join(want, "; "))
		}
		if len(want) == 1 {
			trimBelow(t, e.backends, tracker, appendEvictionOf(t, s, tracker, "op-evict-d", "node-d"))
		}
	}
}

// NOR WHERE THIS NODE NEVER READ A RECORD OF THAT OTHER LOG: each of the two would have re-anchored one, and neither
// could adopt from the other. ONLY A LOG THAT A PEER RE-ANCHORED COUNTS, so one that nobody did, as a release adds it,
// refuses nothing. Nor does one whose peer is evicted. And where that log takes no eviction from this node, whose next
// record a trim may take, the force flag goes on, or a last node would have no way left: unless the log holds a word on
// the peer, by which an eviction does count.
//
// Where the store doesn't answer for that log's floor, nothing tells whether an eviction counts, and the answer says that.
// Not where the row is damaged: an eviction goes past it.
//
// Mutations: leave out a log on which this node has no checkpoint; leave the trim's floor out; leave the word out; take
// an unread floor for one that lets every eviction through; say it of a peer that the log holds a word on.
func TestALogThatThisNodeNeverReadCountsOnceAPeerReanchoredIt(t *testing.T) {
	t.Parallel()
	front := &floorsUnreadAtTimes{}
	e, _ := aRunningNodeOver(t, nativeCleanupCompany, Options{}, func(back *Backends) {
		front.fleetRegister = back.Fleet
		back.Fleet = front
	})
	quietRetention(t, e)
	s := e.core.Load().log
	quietHeartbeat(s)
	tracker, pages := s.Domain(worklet.Domain{}.Name()), s.Domain(doclet.Domain{}.Name())
	if _, _, err := e.native.Load().pages.EnsureContainer(t.Context(), testActivation, "ENG", "Engineering", "here"); err != nil {
		t.Fatalf("a page write: %v", err)
	}
	s.haltApplier(tracker.domain.Name()) // so that what is appended stays unread
	appendEvictionOf(t, s, tracker, "op-1", "node-x")
	if _, found, err := statelog.CheckpointOf(t.Context(), s.estate().Reader(), tracker.spec.Name); err != nil || found {
		t.Fatalf("this node has a checkpoint on the tracker's log: %v (%v), want none", found, err)
	}
	stats, err := tracker.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the tracker's log: %v", err)
	}
	stands := func(gen uint32) func() {
		return func() {
			if err := e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-b", At: time.Now().UTC(),
				Domains: map[string]coord.DomainPosition{tracker.domain.Name(): {Generation: gen, Seq: 1, AppliedThrough: 1,
					StreamCreatedAt: stats.CreatedAt}}}); err != nil {
				t.Fatalf("publish node-b's row: %v", err)
			}
		}
	}
	const named, force = "node-b already re-anchored ", "a trim may take the next record they would read"
	doubt := "The floor that the trim published of " + tracker.spec.Name + " couldn't be read"
	const wait = "in a minute"
	cantRead := func(domain string) func() { return func() { front.damaged.Store(false); front.unread.Store(&domain) } }
	damaged := func() { cantRead(tracker.domain.Name())(); front.damaged.Store(true) }
	for _, step := range []struct {
		what              string
		do                func()
		says, past, blind bool
	}{
		{"node-b re-anchored nothing", stands(0), false, false, false},
		{"node-b re-anchored the tracker's log", stands(1), true, false, false},
		{"that log's floor can't be read", cantRead(tracker.domain.Name()), true, false, true},
		{"its row is damaged", damaged, true, false, false},
		{"it can again", cantRead(""), true, false, false},
		{"a trim may take that log's first record", func() {
			if err := coordtest.SetFloor(t.Context(), e.backends.Fleet, coord.TrimFloor{Domain: tracker.domain.Name(), TrimTo: 2, Floor: 2,
				RemovedFrom: stats.CreatedAt, At: time.Now().UTC(), By: "node-b"}); err != nil {
				t.Fatalf("publish the floor: %v", err)
			}
		}, true, true, false},
		{"that floor can't be read", cantRead(tracker.domain.Name()), true, false, true},
		{"that row is damaged", damaged, true, false, false},
		{"that floor can't be read again", cantRead(tracker.domain.Name()), true, false, true},
		{"the log holds a word on node-b", func() {
			appendEvictionOf(t, s, tracker, "op-2", "node-b")
			appendReadmission(t, tracker, "op-3", "node-b")
		}, true, false, false},
		{"it can again, with that word on it", cantRead(""), true, false, false},
		{"node-b is evicted", func() { appendEvictionOf(t, s, tracker, "op-4", "node-b") }, false, false, false},
	} {
		step.do()
		said := splitOf(t, e, pages)
		if strings.Contains(said, named+tracker.spec.Name) != step.says || strings.Contains(said, force) != step.past || !step.says && said != "" ||
			strings.Contains(said, doubt) != step.blind || strings.Contains(said, wait) != step.blind || strings.Contains(said, "damaged") {
			t.Errorf("once %s it says %q of the pages' log, want node-b named: %v, the force flag: %v, "+
				"and the floor's doubt with what ends it: %v", step.what, said, step.says, step.past, step.blind)
		}
	}
	// NOR IS IT LEFT OUT WHERE THERE IS NOTHING TO RE-ANCHOR on the log asked about, a peer having done so: what says
	// that sends the operator to evict it there.
	own, err := pages.log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the pages' log: %v", err)
	}
	if err := e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-c", At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{pages.domain.Name(): {Generation: 1, Seq: 1, AppliedThrough: 1,
			StreamCreatedAt: own.CreatedAt}}}); err != nil {
		t.Fatalf("publish node-c's row: %v", err)
	}
	doubt = "The floor that the trim published of " + pages.spec.Name + " couldn't be read"
	for _, unread := range []string{"", pages.domain.Name()} {
		cantRead(unread)()
		view, err := e.ReanchorStatus(t.Context(), pages.spec.Name)
		if err != nil || !strings.Contains(view.Barred, `"node-c" has re-anchored it past this node`) ||
			strings.Contains(view.Barred, doubt) != (unread != "") {
			t.Errorf("with the floor of %q unread the pages' status says %+v (%v), want node-c named and that doubt if "+
				"it's the pages'", unread, view, err)
		}
	}
	// BOTH AT ONCE, as the verb says it: the other log's floor is named in the refusal, not in the split alone.
	appendReadmission(t, tracker, "op-5", "node-b")
	stands(1)()
	if err := e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-d", At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{tracker.domain.Name(): {Generation: 1, Seq: 1, AppliedThrough: 1,
			StreamCreatedAt: stats.CreatedAt}}}); err != nil {
		t.Fatalf("publish node-d's row: %v", err)
	}
	cantRead(tracker.domain.Name())()
	view, err := e.ReanchorStatus(t.Context(), pages.spec.Name)
	if err != nil || !strings.Contains(view.Barred, `"node-c" has re-anchored it past this node`) ||
		!strings.Contains(view.Barred, "The floor that the trim published of "+tracker.spec.Name+" couldn't be read") {
		t.Errorf("with the tracker's floor unread the refusal over the pages' log says %+v (%v), want that floor named", view,
			err)
	}
}

// floorsUnreadAtTimes is a fleet that doesn't answer for the floor of the domain that unread names, or holds a damaged row there.
type floorsUnreadAtTimes struct {
	fleetRegister
	unread  atomic.Pointer[string]
	damaged atomic.Bool
}

func (f *floorsUnreadAtTimes) Floor(ctx context.Context, domain string) (coord.TrimFloor, bool, error) {
	if unread := f.unread.Load(); unread != nil && f.damaged.Load() {
		return (&oneFloorUnread{fleetRegister: f.fleetRegister, domain: *unread}).Floor(ctx, domain)
	} else if unread != nil && *unread == domain {
		return coord.TrimFloor{}, false, fmt.Errorf("read %s's floor: %w", domain, coord.ErrUnavailable)
	}
	return f.fleetRegister.Floor(ctx, domain)
}

// A LOG THAT TAKES NO EVICTION FROM THIS NODE is one a restore left behind its rows, by where
// they end, by the generation record they have yet to consume, or by what stands at their
// checkpoint. One built again is another log, whatever its sequences.
//
// Mutation: leave out any one of the four readings.
func TestALogARestoreLeftBehindTheseRowsIsTold(t *testing.T) {
	t.Parallel()
	born := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		stance   statelog.Stance
		diverged bool
		behind   bool
	}{
		"at its end":              {stance: statelog.Stance{KeyedTo: born, At: statelog.Position{Seq: 7}}},
		"rows past its end":       {stance: statelog.Stance{KeyedTo: born, At: statelog.Position{Seq: 8}}, behind: true},
		"their record past it":    {stance: statelog.Stance{KeyedTo: born, At: statelog.Position{Seq: 5}, Opener: statelog.Opener{Seq: 8}}, behind: true},
		"another record at them":  {stance: statelog.Stance{KeyedTo: born, At: statelog.Position{Seq: 5}}, diverged: true, behind: true},
		"built again, rows above": {stance: statelog.Stance{KeyedTo: born.Add(-time.Hour), At: statelog.Position{Seq: 8}}},
	} {
		if got := leftBehindBy(jetstream.LogStats{CreatedAt: born, LastSeq: 7}, tc.stance, tc.diverged); got != tc.behind {
			t.Errorf("%s: left behind = %t, want %t", name, got, tc.behind)
		}
	}
}

// A NODE GOES ON PAST THE ONE THAT RE-ANCHORED A LOG OF ITS REBUILT BROKER, by evicting it
// over its own rows, which are of the deleted logs, that one and every other.
//
// Mutation: read an eviction off this node's rows alone, and B never gets past A's reanchor.
func TestANodeEvictsThePeerThatReanchoredARebuiltLogAndGoesOn(t *testing.T) {
	t.Parallel()
	base := brokertest.TempDir(t)
	a := testBootstrap(t)
	a.Node.ID = "node-a"
	a.Store.Path = filepath.Join(base, "a", "crewlet.db")
	brokertest.StoreIn(&a.Stream, filepath.Join(base, "stream"))
	SeedStore(t, &a)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	tracker, pages := worklet.Domain{}.Name(), doclet.Domain{}.Name()

	// HISTORY ON BOTH LOGS, held by A and by B, then both deleted.
	e, back := bootNode(t, &a, cfg)
	waitUntil(t, 20*time.Second, "node A to admit seats", hydrated(t, e))
	for _, name := range []string{tracker, pages} {
		running := e.core.Load().log.Domain(name)
		seq := barrierOn(t, running)
		waitUntil(t, 10*time.Second, name+"'s applier to apply a barrier", func() bool {
			return running.runner.Committed().Seq >= seq
		})
	}
	js := jetStreamOn(t, back)
	e.Stop(context.Background())
	for _, stream := range []string{worklet.Domain{}.Stream().Name, doclet.Domain{}.Stream().Name} {
		if err := js.DeleteStream(t.Context(), stream); err != nil {
			t.Fatalf("delete %s: %v", stream, err)
		}
	}
	back.Close(context.Background())
	b := a
	b.Node.ID = "node-b"
	b.Store.Path = filepath.Join(base, "b", "crewlet.db")
	if err := os.CopyFS(filepath.Dir(b.Store.Path), os.DirFS(filepath.Dir(a.Store.Path))); err != nil {
		t.Fatalf("copy node A's store as node B's: %v", err)
	}
	reanchor := func(e *Engine, name string) (Reanchored, error) {
		running := e.core.Load().log.Domain(name)
		waitUntil(t, 10*time.Second, name+" to stop on its rebuilt log", func() bool {
			return errors.Is(running.runner.StreamIdentity(), statelog.ErrStreamRecreated)
		})
		view, err := e.ReanchorStatus(t.Context(), running.spec.Name)
		if err != nil {
			t.Fatalf("ReanchorStatus of %s: %v", name, err)
		}
		return e.Reanchor(t.Context(), ReanchorRequest{Stream: running.spec.Name,
			Confirm: statelog.ConfirmationOf(view.CreatedAt), By: reanchorOperator})
	}
	evict := func(e *Engine, op string) map[string]DomainGate {
		t.Helper()
		res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{Node: a.Node.ID,
			OpID: statelog.NewOpID(time.Now(), op), By: gateOperator, Force: true})
		if err != nil {
			t.Fatalf("evict %s: %v", a.Node.ID, err)
		}
		on := map[string]DomainGate{}
		for _, d := range res.Domains {
			on[d.Domain] = d
		}
		return on
	}

	// A RE-ANCHORS THE TRACKER, and goes down with its row on the register.
	e, back = bootNode(t, &a, cfg)
	if plan, err := reanchor(e, tracker); err != nil || plan.Generation != 1 {
		t.Fatalf("A's reanchor of the tracker = %+v, %v, want generation 1", plan, err)
	}
	e.core.Load().log.publishPositions(t.Context())
	e.Stop(context.Background())
	back.Close(context.Background())

	// B CAN'T RE-ANCHOR ANOTHER LOG WHILE A COUNTS, and evicts A on both.
	e, _ = bootNode(t, &b, cfg)
	if _, err := reanchor(e, pages); !errors.Is(err, statelog.ErrReanchorRefused) ||
		!strings.Contains(toldOrError(err), "node-a already re-anchored") {
		t.Fatalf("B's reanchor of the knowledge base = %v, want it refused over A's of the tracker", err)
	}
	on := evict(e, "from-b")
	for _, name := range []string{tracker, pages} {
		if gate := on[name]; gate.Err != nil || gate.Outcome != statelog.OutcomePending || !gate.AfterReanchor {
			t.Fatalf("B's eviction of A on the rebuilt %s = %+v, want it to wait on B's reanchor alone", name, gate)
		}
	}

	// AND B GOES ON, on both logs: on the tracker in the generation that A opened over the same rows.
	for name, want := range map[string]statelog.ReanchorCase{pages: statelog.ReanchorRecreated, tracker: statelog.ReanchorReplaced} {
		if plan, err := reanchor(e, name); err != nil || plan.Generation != 1 || plan.Case != want {
			t.Errorf("B's reanchor of %s once A is evicted = %+v, %v, want generation 1 by the %s case", name, plan, err, want)
		}
	}
}
