package engine

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A GESTURE THAT REACHED ONE LOG AND NOT THE OTHER SAYS SO, AND A RETRY UNDER
// THE SAME OPERATION FINISHES IT WITHOUT WRITING ANY LOG TWICE.
//
// Two shapes, because `unknown` is two facts: the pages record never landed,
// or it landed and the answer was lost. In both, the tracker's log answers the
// retry from its own rows at the position it already holds.
//
// The tracker is held to durable, not applied: `pending` counts as done
// ([DomainGate.done]), and asserting `applied` would test the applier's speed.
// Every log is written through a [recorder] that withholds the message id, so
// the broker's duplicate window cannot hide a second append: the rows answer.
func TestAPartialGateIsReportedAndARetryFinishesIt(t *testing.T) {
	t.Parallel()
	for name, landed := range map[string]bool{
		"the pages record never landed":       false,
		"the pages record landed, unanswered": true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, back, _ := trimmedTracker(t)
			s := e.core.Load().log
			const away = "node-away"
			identity := identityLogs(t, s)

			// THE ENGINE'S OWN GATE over recorded logs, the pages log's
			// write answering `unknown` once: the fault nothing on this side
			// can resolve.
			flaky, logs, recs := recordingGate(t, e, back)
			faulted := false
			trackerName, pagesName := worklet.Domain{}.Name(), doclet.Domain{}.Name()
			for i := range logs {
				if logs[i].domain != pagesName {
					continue
				}
				write := logs[i].write
				logs[i].write = func(ctx context.Context, by iam.Principal, opID, node string,
					readmit bool, past []statelog.Position) (statelog.Result, error) {

					if faulted {
						return write(ctx, by, opID, node, readmit, past)
					}
					faulted = true
					if landed {
						if _, err := write(ctx, by, opID, node, readmit, past); err != nil {
							return statelog.Result{}, err
						}
					}
					return statelog.Result{Outcome: statelog.OutcomeUnknown, OpID: opID}, nil
				}
			}

			req := GateRequest{Node: away, OpID: statelog.NewOpID(time.Now(), "partial"), By: gateOperator}
			first, err := flaky.Evict(t.Context(), req)
			if err != nil {
				t.Fatalf("evict: %v", err)
			}
			if first.Complete() {
				t.Fatalf("a gesture whose pages write answered unknown reported "+
					"itself complete: %+v", first)
			}
			got := byDomain(first)
			if !got[trackerName].done() || got[pagesName].Outcome != statelog.OutcomeUnknown {
				t.Fatalf("the partial gesture answered %+v, want the tracker's record "+
					"durable on its log (applied, or pending until this node's applier "+
					"reaches it) and the pages log unknown", first.Domains)
			}
			if !got[pagesName].Retry() {
				t.Fatalf("an unknown outcome is not advised a retry: %+v", got[pagesName])
			}
			if got[trackerName].OpID != domainOpID(req.OpID, false, trackerName, away) ||
				got[pagesName].OpID != domainOpID(req.OpID, false, pagesName, away) {
				t.Fatalf("the logs' operations are %q and %q, want each derived from "+
					"%q", got[trackerName].OpID, got[pagesName].OpID, req.OpID)
			}
			for _, running := range identity {
				waitApplied(t, running)
			}
			before, appended := logEnds(t, identity), appends(recs)

			second, err := flaky.Evict(t.Context(), req)
			if err != nil || !second.Complete() {
				t.Fatalf("the retry: %v (%+v)", err, second)
			}
			again := byDomain(second)
			if again[trackerName].Position != got[trackerName].Position {
				t.Fatalf("the tracker answered the retry at %s, want the %s it "+
					"already held — a retry is the same operation",
					again[trackerName].Position, got[trackerName].Position)
			}
			wantAppends := map[string]int{trackerName: 0, pagesName: 1}
			if landed {
				wantAppends[pagesName] = 0
			}
			for domain, want := range wantAppends {
				if got := appends(recs)[domain] - appended[domain]; got != want {
					t.Fatalf("the retry put %d record(s) on %s's log, want %d — a "+
						"log whose rows already hold the operation answers from "+
						"them, and only a missing one is written", got, domain, want)
				}
			}
			if after := logEnds(t, identity); after[trackerName] != before[trackerName] {
				t.Fatalf("the retry wrote the tracker's log again (%d → %d), which "+
					"already held the gesture", before[trackerName], after[trackerName])
			}
			for _, running := range identity {
				waitApplied(t, running)
				rows, err := running.domain.(evictionLister).Evictions(t.Context(), back.Store.Replicated().Reader())
				if err != nil {
					t.Fatalf("read %s's evictions: %v", running.domain.Name(), err)
				}
				if len(rows) != 1 || rows[0].NodeID != away || rows[0].Back {
					t.Fatalf("%s holds %+v after the retry, want %s evicted once",
						running.domain.Name(), rows, away)
				}
			}
		})
	}
}

// A GESTURE ID CARRIED TO ANOTHER NODE IS THAT NODE'S OWN OPERATION: each log's
// operation is derived from the node too, or evicting node-b under node-a's
// gesture id is answered from node-a's ledger and writes nothing for node-b.
func TestAGestureIDCarriedToAnotherNodeEvictsThatNode(t *testing.T) {
	t.Parallel()
	e, back, _ := trimmedTracker(t)
	gate := e.core.Load().gate
	identity := identityLogs(t, e.core.Load().log)
	opID := statelog.NewOpID(time.Now(), "evict")

	first, err := gate.Evict(t.Context(), GateRequest{Node: "node-a", OpID: opID, By: gateOperator})
	if err != nil || !first.Complete() {
		t.Fatalf("evict node-a: %v (%+v)", err, first)
	}
	second, err := gate.Evict(t.Context(), GateRequest{Node: "node-b", OpID: opID, By: gateOperator})
	if err != nil || !second.Complete() {
		t.Fatalf("evict node-b under node-a's gesture id: %v (%+v)", err, second)
	}
	a, b := byDomain(first), byDomain(second)
	for _, running := range identity {
		name := running.domain.Name()
		if b[name].Position == a[name].Position {
			t.Fatalf("%s answered node-b's eviction at %s, node-a's own position — "+
				"an answer for an operation that never ran", name, b[name].Position)
		}
		waitApplied(t, running)
		rows, err := running.domain.(evictionLister).Evictions(t.Context(), back.Store.Replicated().Reader())
		if err != nil {
			t.Fatalf("read %s's evictions: %v", name, err)
		}
		held := map[string]uint64{}
		for _, row := range rows {
			if !row.Back {
				held[row.NodeID] = row.From
			}
		}
		if held["node-a"] != uint64(a[name].Position.Packed()) ||
			held["node-b"] != uint64(b[name].Position.Packed()) {
			t.Fatalf("%s holds evictions %v, want node-a at %d and node-b at %d",
				name, held, a[name].Position.Packed(), b[name].Position.Packed())
		}
	}
}

// AN EVICTION RETRIED UNDER ITS ID AFTER A READMISSION TOOK THE NODE BACK IS
// REFUSED, AND WRITES NOTHING: the ledger holds the operation, but the node's
// standing no longer rests on it, and a retry is not a new eviction.
func TestAnEvictionRetriedAfterItsReadmissionIsSuperseded(t *testing.T) {
	t.Parallel()
	e, back, _ := trimmedTracker(t)
	gate := e.core.Load().gate
	identity := identityLogs(t, e.core.Load().log)
	const away = "node-away"
	evict := GateRequest{Node: away, OpID: statelog.NewOpID(time.Now(), "evict"), By: gateOperator}

	if res, err := gate.Evict(t.Context(), evict); err != nil || !res.Complete() {
		t.Fatalf("evict: %v (%+v)", err, res)
	}
	publishCaughtUp(t, back, identity, away)
	if res, err := gate.Readmit(t.Context(), GateRequest{
		Node: away, OpID: statelog.NewOpID(time.Now(), "readmit"), By: gateOperator}); err != nil || !res.Complete() {
		t.Fatalf("readmit: %v (%+v)", err, res)
	}
	for _, running := range identity {
		waitApplied(t, running)
	}
	before := logEnds(t, identity)

	res, err := gate.Evict(t.Context(), evict)
	if err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if res.Complete() {
		t.Fatalf("an eviction retried after its readmission reported itself "+
			"complete: %+v", res)
	}
	for _, d := range res.Domains {
		var refusal *statelog.Unavailable
		if !errors.As(d.Err, &refusal) || refusal.Reason != statelog.ReasonSuperseded {
			t.Fatalf("%s answered the retry %+v, want a superseded refusal", d.Domain, d)
		}
		if d.Retry() {
			t.Fatalf("%s advises running a superseded operation again: %+v",
				d.Domain, d.Remedy())
		}
	}
	if after := logEnds(t, identity); !maps.Equal(after, before) {
		t.Fatalf("a superseded retry moved the logs from %v to %v", before, after)
	}
	for _, running := range identity {
		rows, err := running.domain.(evictionLister).Evictions(t.Context(), back.Store.Replicated().Reader())
		if err != nil || len(rows) != 1 || !rows[0].Back {
			t.Fatalf("%s holds %+v (%v) after the refused retry, want %s still back",
				running.domain.Name(), rows, err, away)
		}
	}

	// A NEW GESTURE IS WHAT EVICTS IT AGAIN, which the refusal says.
	if res, err := gate.Evict(t.Context(), GateRequest{
		Node: away, OpID: statelog.NewOpID(time.Now(), "evict-again"), By: gateOperator}); err != nil || !res.Complete() {
		t.Fatalf("a fresh eviction after the refusal: %v (%+v)", err, res)
	}
}

// A RETRY THROUGH A NODE WHOSE APPLIER HAS NOT REACHED THE FIRST RECORD WRITES
// NO SECOND ONE.
//
// Such a node misses the ledger in front of the write; its append is refused
// against the first record and the publisher waits for the applier to reach
// it. The next round must look again rather than write against the anchor it
// caught up to: past the broker's duplicate window that is a second record,
// moving the eviction's position and restarting its fence window. The retry
// starts with the tracker's applier halted and resumes it once the write has
// found itself behind; message ids are withheld ([recorder]).
func TestARetryThroughALaggingApplierWritesNoSecondRecord(t *testing.T) {
	t.Parallel()
	e, back, _ := trimmedTracker(t)
	s := e.core.Load().log
	gate, _, recs := recordingGate(t, e, back)
	trackerName := worklet.Domain{}.Name()
	req := GateRequest{Node: "node-away", OpID: statelog.NewOpID(time.Now(), "lagging"), By: gateOperator}

	// THE FIRST GESTURE LANDS ON A LOG THIS NODE IS NOT APPLYING, so the
	// tracker's answer is durable and unresolved here — after
	// [haltedWriteBudget], since nothing it could wait for will move. The
	// retry below keeps the default: it waits on an applier that RESUMES.
	if !s.haltApplier(trackerName) {
		t.Fatal("the tracker's applier was not running to halt")
	}
	first, err := gate.Evict(statelog.WithResolveBudget(t.Context(), haltedWriteBudget), req)
	if err != nil || !first.Complete() {
		t.Fatalf("evict: %v (%+v)", err, first)
	}
	held := byDomain(first)[trackerName]
	if held.Outcome != statelog.OutcomePending {
		t.Fatalf("the tracker answered %+v with its applier halted, want pending", held)
	}

	// THE RETRY STARTS STILL BEHIND, and the applier comes back only once the
	// tracker's write has probed its subject — the probe is what tells a
	// write it is behind a record already on the log.
	probed := make(chan struct{})
	var once sync.Once
	recs[trackerName].setProbe(func() { once.Do(func() { close(probed) }) })
	appended := appends(recs)
	type answer struct {
		res GateResult
		err error
	}
	done := make(chan answer, 1)
	go func() {
		res, err := gate.Evict(t.Context(), req)
		done <- answer{res, err}
	}()
	select {
	case <-probed:
	case <-time.After(20 * time.Second):
		t.Fatal("the retry never probed the tracker's log")
	}
	s.resumeApplier(t.Context(), trackerName)

	got := <-done
	if got.err != nil || !got.res.Complete() {
		t.Fatalf("the retry: %v (%+v)", got.err, got.res)
	}
	if res := requireGate(t, s, "the retry", byDomain(got.res)[trackerName]); res.Position != held.Position {
		t.Fatalf("the retry applied at %s, want %s — where the first gesture's record landed",
			res.Position, held.Position)
	}
	for domain, n := range appends(recs) {
		if n != appended[domain] {
			t.Fatalf("the retry put %d record(s) on %s's log, want none — the "+
				"operation was already there", n-appended[domain], domain)
		}
	}
}

// A LOG WHOSE LEDGER CANNOT BE READ ANSWERS WITH THAT ERROR AND IS NOT WRITTEN:
// an unreadable ledger does not say the operation never landed. The pages
// log's ledger is taken away; the tracker's, intact, is written as ever.
func TestAnUnreadableLedgerIsThatLogsErrorAndNothingIsWritten(t *testing.T) {
	t.Parallel()
	e, back, _ := trimmedTracker(t)
	gate, _, recs := recordingGate(t, e, back)
	trackerName, pagesName := worklet.Domain{}.Name(), doclet.Domain{}.Name()
	if err := back.Store.Replicated().Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `DROP TABLE pages_ops`)
		return err
	}); err != nil {
		t.Fatalf("take the pages log's ledger away: %v", err)
	}

	res, err := gate.Evict(t.Context(), GateRequest{
		Node: "node-away", OpID: statelog.NewOpID(time.Now(), "unread"), By: gateOperator})
	if err != nil {
		t.Fatalf("evict: %v", err)
	}
	got := byDomain(res)
	// DURABLE, NOT APPLIED: `pending` counts as done ([DomainGate.done]).
	if !got[trackerName].done() {
		t.Fatalf("the tracker's log, whose ledger reads, answered %+v, want its record "+
			"durable (applied, or pending until this node's applier reaches it)", got[trackerName])
	}
	if d := got[pagesName]; d.Err == nil || !d.Retry() {
		t.Fatalf("the pages log, whose ledger cannot be read, answered %+v — want "+
			"the read's own error, which a retry can clear", d)
	}
	if n := appends(recs)[pagesName]; n != 0 {
		t.Fatalf("an unreadable ledger put %d record(s) on the pages log, want none", n)
	}
}

// A NODE ID NO NODE COULD RUN UNDER IS REFUSED BEFORE ANYTHING IS JUDGED: it is
// a subject token on every identity log, where a wildcard is an append the
// broker refuses, which the refusal classifier's catch-all reads as a full log.
func TestAGateOnANodeIDNoNodeCouldHaveIsRefused(t *testing.T) {
	t.Parallel()
	var wrote gateWrites
	g, _ := fakeGate(&wrote, nil)
	for _, node := range []string{"node*", "node 4", "-node", "node>", ""} {
		_, err := g.Evict(t.Context(), GateRequest{Node: node,
			OpID: statelog.NewOpID(time.Now(), "evict"), By: gateOperator})
		if !errors.Is(err, ErrInvalidGate) {
			t.Fatalf("evicting %q answered %v, want ErrInvalidGate", node, err)
		}
	}
	if got := wrote.sorted(); len(got) > 0 {
		t.Fatalf("a refused request wrote %v", got)
	}
}

// AN OPERATION ID THE GRAMMAR DID NOT MINT IS REFUSED BEFORE ANYTHING IS JUDGED.
//
// The publisher reads the id's mint instant to decide whether its ledger can
// vouch for a retry: an id carrying none reads as minted at the epoch, so after
// any ledger sweep the gesture answers `unknown` on every log for ever. The
// gate checks it itself, not only the HTTP route. Mutation: drop the gate's
// own check and these reach the logs.
func TestAGateUnderAnOperationIDTheGrammarDidNotMintIsRefused(t *testing.T) {
	t.Parallel()
	var wrote gateWrites
	g, _ := fakeGate(&wrote, nil)
	for _, opID := range []string{"op-evict", "evict", "0192f00d zzz",
		statelog.NewOpID(time.Now(), "evict") + " "} {
		_, err := g.Evict(t.Context(), GateRequest{Node: "node-away", OpID: opID,
			By: gateOperator})
		if !errors.Is(err, ErrInvalidGate) {
			t.Fatalf("evicting under %q answered %v, want ErrInvalidGate", opID, err)
		}
	}
	if got := wrote.sorted(); len(got) > 0 {
		t.Fatalf("a refused request wrote %v", got)
	}
}

// FORCE DECIDES A NODE NOBODY COULD LOOK FOR AS IT DECIDES ONE THAT IS THERE: force
// says that where the node is, the judgement's only input, does not decide it, and
// an absent node most wants evicting during exactly such a fault. Unforced,
// one nobody could look for is still refused, and by name.
func TestForceEvictsANodeNobodyCouldLookFor(t *testing.T) {
	t.Parallel()
	var wrote gateWrites
	g, _ := fakeGate(&wrote, errors.New("coordination is unreachable"))
	req := GateRequest{Node: "node-away", OpID: statelog.NewOpID(time.Now(), "unjudged"), By: gateOperator}

	_, err := g.Evict(t.Context(), req)
	var unjudged *GateUnjudged
	if !errors.As(err, &unjudged) || unjudged.Node != req.Node {
		t.Fatalf("an unforced eviction of a node nobody could look for answered %v, "+
			"want *GateUnjudged", err)
	}
	if got := wrote.sorted(); len(got) > 0 {
		t.Fatalf("an unjudged eviction wrote %v", got)
	}
	req.Force = true
	res, err := g.Evict(t.Context(), req)
	if err != nil || !res.Complete() {
		t.Fatalf("a forced eviction of a node nobody could look for: %v (%+v)", err, res)
	}
	if got := wrote.sorted(); !slices.Equal(got, []string{"pages", "tracker"}) {
		t.Fatalf("the forced eviction wrote %v, want both logs", got)
	}
}

// A GESTURE WHOSE CALLER GOES AWAY AFTER THE JUDGEMENT IS FINISHED ANYWAY, or a
// dropped connection leaves the node evicted on one log and counted on the
// other, with no answer to read the operation id from. The logs are written at
// once, so the second write here waits for the first to drop the caller.
func TestAGestureIsFinishedWhenItsCallerGoesAway(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var wrote gateWrites
	g, logs := fakeGate(&wrote, nil)
	gone := make(chan struct{})
	logs[0].write = func(context.Context, iam.Principal, string, string, bool, []statelog.Position) (statelog.Result, error) {
		wrote.add("tracker")
		cancel()
		close(gone)
		return statelog.Result{Outcome: statelog.OutcomeApplied}, nil
	}
	second := logs[1].write
	logs[1].write = func(ctx context.Context, by iam.Principal, opID, node string,
		readmit bool, past []statelog.Position) (statelog.Result, error) {
		<-gone
		if err := ctx.Err(); err != nil {
			return statelog.Result{}, err
		}
		return second(ctx, by, opID, node, readmit, past)
	}
	res, err := g.Evict(ctx, GateRequest{Node: "node-away", OpID: statelog.NewOpID(time.Now(), "dropped"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("a gesture whose caller left after the first log: %v (%+v)", err, res)
	}
	if got := wrote.sorted(); !slices.Equal(got, []string{"pages", "tracker"}) {
		t.Fatalf("the gesture wrote %v, want both logs", got)
	}
}

// EVERY LOG'S OPERATION IS DISTINCT PER SIGN, PER LOG AND PER NODE, AND NO TWO
// GESTURES SPELL ONE.
//
// A node id may hold dots and a gesture id anything, so a plain dotted join
// spells gesture `x` on node `y.evict.tracker.z` and gesture
// `x.evict.tracker.y` on node `z` alike: one ledger row answering two. And
// every id is the grammar's: two segments after the gesture, the second naming
// its log readably however the node had to be written.
func TestADomainOperationIDNamesOneOperation(t *testing.T) {
	t.Parallel()
	type parts struct {
		gesture string
		readmit bool
		domain  string
		node    string
	}
	seen := map[string]parts{}
	for _, p := range []parts{
		{"op-1", false, "tracker", "node-a"},
		{"op-1", true, "tracker", "node-a"},
		{"op-1", false, "pages", "node-a"},
		{"op-1", false, "tracker", "node-b"},
		{"x", false, "tracker", "y.evict.tracker.z"},
		{"x.evict.tracker.y", false, "tracker", "z"},
		{"a:b", false, "tracker", "c"},
		{"a", false, "tracker", "b"},
	} {
		id := domainOpID(p.gesture, p.readmit, p.domain, p.node)
		steps := strings.Split(strings.TrimPrefix(id, p.gesture+"."), ".")
		if len(steps) != 2 || !strings.HasPrefix(steps[1], p.domain+":") {
			t.Errorf("%+v derives %q, whose steps after the gesture are %q — "+
				"not the sign and a step naming the log", p, id, steps)
		}
		if other, dup := seen[id]; dup {
			t.Fatalf("%+v and %+v both derive %q", p, other, id)
		}
		seen[id] = p
	}
}

// A LOG IS ADVISED A RETRY ONLY WHERE RUNNING THE GESTURE AGAIN CAN FINISH IT,
// AND THE ADVICE IS AN ACTION RATHER THAN A FLAG.
//
// For an evicted node, a log rebuilt under it, a full log or an operation
// superseded since, the same command fails the same way for ever. The remedy
// is a closed set of actions each surface renders in its own words (the
// dashboard has no -op-id, -api or -force), so its detail names no flag.
func TestAGateLogIsAdvisedARetryOnlyWhereOneCanFinishIt(t *testing.T) {
	t.Parallel()
	refused := func(reason statelog.Reason) DomainGate {
		return DomainGate{Stream: "CREWLET_PAGES_LOG",
			Err: &statelog.Unavailable{Reason: reason}}
	}
	// landed is a refusal of a record of the gesture's operation that the log
	// holds at a position and a gate dropped there.
	landed := func(reason statelog.Reason) DomainGate {
		return DomainGate{Stream: "CREWLET_PAGES_LOG", Duplicates: 2 * time.Minute,
			Err: &statelog.Unavailable{Reason: reason, Dropped: true, Position: statelog.Position{
				Stream: "CREWLET_PAGES_LOG", Generation: 1, Seq: 7}}}
	}
	// held is a refusal at ANOTHER operation's record — newest on the subject
	// when the gesture's answer was lost — at which the gate holds this node:
	// a position, and no record of the gesture's.
	held := func(reason statelog.Reason) DomainGate {
		return DomainGate{Stream: "CREWLET_PAGES_LOG", Duplicates: 2 * time.Minute,
			Err: &statelog.Unavailable{Reason: reason, Position: statelog.Position{
				Stream: "CREWLET_PAGES_LOG", Generation: 1, Seq: 7}}}
	}
	// copied is a refusal of ANOTHER node's copy of the gesture's operation,
	// which this node's append was collapsed onto and a gate dropped.
	copied := func(reason statelog.Reason) DomainGate {
		return DomainGate{Stream: "CREWLET_PAGES_LOG", Duplicates: 2 * time.Minute,
			Err: &statelog.Unavailable{Reason: reason, CopyWriter: "node-x",
				Position: statelog.Position{Stream: "CREWLET_PAGES_LOG", Generation: 1, Seq: 7}}}
	}
	retry, other := statelog.GateRetrySameOp, statelog.GateOtherNode
	for name, tc := range map[string]struct {
		gate    DomainGate
		actions []statelog.GateAction
		detail  string
	}{
		"applied":     {gate: DomainGate{Outcome: statelog.OutcomeApplied}},
		"pending":     {gate: DomainGate{Outcome: statelog.OutcomePending}},
		"unknown":     {gate: DomainGate{Outcome: statelog.OutcomeUnknown}, actions: []statelog.GateAction{retry}, detail: "unknown"},
		"conflict":    {gate: DomainGate{Err: statelog.ErrConflict}, actions: []statelog.GateAction{retry}, detail: "changing"},
		"a failure":   {gate: DomainGate{Err: errors.New("broken pipe")}, actions: []statelog.GateAction{retry}, detail: "same operation id"},
		"behind":      {gate: refused(statelog.ReasonBehind), actions: []statelog.GateAction{retry}, detail: "catching up"},
		"deferred":    {gate: refused(statelog.ReasonDeferred), actions: []statelog.GateAction{retry, other}, detail: "newer build"},
		"floor":       {gate: refused(statelog.ReasonFloorUnknown), actions: []statelog.GateAction{retry}, detail: "coordination"},
		"below floor": {gate: refused(statelog.ReasonBelowFloor), actions: []statelog.GateAction{retry, other}, detail: "snapshot"},
		"evicted":     {gate: refused(statelog.ReasonEvicted), actions: []statelog.GateAction{other}, detail: "still counts"},
		// A RECORD THAT LANDED AND APPLIES NOWHERE holds the gesture's id
		// on the log for its duplicate window: the same id through another
		// node, but only once that has passed — never a fresh id, which
		// would write every other log's record again.
		"evicted, landed": {gate: landed(statelog.ReasonEvicted), actions: []statelog.GateAction{other},
			detail: "duplicate window, 2m0s, from when it landed. Once that has passed, run the gesture through a node the fleet still counts under the same operation id"},
		// A REFUSAL AT ANOTHER OPERATION'S RECORD names a position that is no
		// record of this gesture — it may be a healthy peer's — so it is this
		// node's own eviction: never "the record this gesture put on the log
		// there", and another node takes the gesture under the same id at
		// once, told by the broker if this node's own record did land.
		"evicted, held at another operation's record": {gate: held(statelog.ReasonEvicted),
			actions: []statelog.GateAction{other},
			detail:  "the newest record on CREWLET_PAGES_LOG, at CREWLET_PAGES_LOG@1:7, is another operation's"},
		// A RECORD A REANCHOR'S RULE VOIDED landed too, from rows the
		// reanchor did not keep: another node finishes it once the window
		// has passed.
		"abandoned": {gate: landed(statelog.ReasonAbandoned), actions: []statelog.GateAction{other},
			detail: "run the gesture through a node the fleet still counts under the same operation id"},
		// ANOTHER NODE'S COPY, which this node's append was collapsed onto:
		// the gate is about that node, and this one — counted, or it would
		// have been refused before appending — finishes the gesture itself
		// once the window has passed. Sent to another node, the operator
		// would be told their node is evicted when it is not.
		"evicted, another node's copy": {gate: copied(statelog.ReasonEvicted),
			actions: []statelog.GateAction{retry},
			detail:  "node node-x's copy, which this node's own write was collapsed onto, and it applies nowhere because that node is evicted, a fact about node node-x and not about this one. The broker holds its operation id for the log's duplicate window, 2m0s, from when it landed. Once that has passed, the same gesture under the same operation id finishes it here"},
		"abandoned, another node's copy": {gate: copied(statelog.ReasonAbandoned),
			actions: []statelog.GateAction{retry},
			detail:  "because that node wrote it in a generation a reanchor abandoned"},
		// A GATE A LATER BUILD ADDS to those that blame a writer, with no
		// sentence here yet: still this node's to finish, and named by its
		// reason rather than described as one of the three a gate record's
		// copy meets today.
		"a later gate, another node's copy": {gate: copied(statelog.Reason("a_later_gate")),
			actions: []statelog.GateAction{retry},
			detail:  "applies nowhere because a gate dropped it (a_later_gate), a fact about node node-x"},
		"wrong stream": {gate: refused(statelog.ReasonWrongStream),
			actions: []statelog.GateAction{statelog.GateReanchor}, detail: "re-anchor"},
		"evicted on a log built again": {gate: DomainGate{Err: &statelog.Unavailable{Reason: statelog.ReasonEvicted,
			Detail: "node-c evicted this node", Cause: statelog.ErrStreamRecreated}},
			actions: []statelog.GateAction{statelog.GateOtherNode}, detail: "node-c evicted this node"},
		"nobody knows whether, on one": {gate: DomainGate{Err: &statelog.Unavailable{Reason: statelog.ReasonWrongStream,
			Detail: "no longer holds its first records", Cause: statelog.ErrStreamRecreated}},
			actions: []statelog.GateAction{statelog.GateOtherNode}, detail: "no longer holds its first records"},
		"pending a reanchor": {gate: DomainGate{Stream: "CREWLET_PAGES_LOG", Outcome: statelog.OutcomePending,
			AfterReanchor: true}, detail: "applies the record once you re-anchor that log here"},
		"pending above a bad record": {gate: DomainGate{Stream: "CREWLET_PAGES_LOG", Outcome: statelog.OutcomePending,
			Position: statelog.Position{Stream: "CREWLET_PAGES_LOG", Seq: 9}, StandsAt: &statelog.BadRecord{
				Kind: statelog.BadForged, At: statelog.Position{Stream: "CREWLET_PAGES_LOG", Seq: 7}, Through: 7}},
			detail: "the record at CREWLET_PAGES_LOG@0:7 is not signed by this fleet"},
		"a record to name": {gate: DomainGate{Err: &statelog.Unavailable{Reason: statelog.ReasonNameRecord,
			Detail: "this node can't read it"}}, actions: []statelog.GateAction{statelog.GateNameRecord}, detail: "this node can't read it"},
		"a record to name, with its own on the log": {gate: DomainGate{Err: &statelog.Unavailable{Reason: statelog.ReasonNameRecord,
			Detail: "name it afresh", Uncounted: true}}, actions: []statelog.GateAction{statelog.GateNewGesture}, detail: "name it afresh"},
		"one about this node": {gate: DomainGate{Err: &statelog.Unavailable{Reason: statelog.ReasonEvictionUnknown,
			Detail: "on another node", Cause: statelog.UnreadGates{{Err: statelog.ErrRecordUnverified}}}},
			actions: []statelog.GateAction{statelog.GateOtherNode}, detail: "on another node"},
		"one about this node, with its own on the log": {gate: DomainGate{Err: &statelog.Unavailable{Reason: statelog.ReasonEvictionUnknown,
			Detail: "there, afresh", Cause: statelog.UnreadGates{{Err: statelog.ErrRecordUnverified}}, Uncounted: true}},
			actions: []statelog.GateAction{statelog.GateOtherNode, statelog.GateNewGesture}, detail: "there, afresh"},
		"log full": {gate: refused(statelog.ReasonLogFull),
			actions: []statelog.GateAction{statelog.GateMoreRoom}, detail: "raise its ceiling"},
		"superseded": {gate: refused(statelog.ReasonSuperseded),
			actions: []statelog.GateAction{statelog.GateNewGesture}, detail: "fresh operation id"},
		"op reused": {gate: refused(statelog.ReasonOpReused),
			actions: []statelog.GateAction{statelog.GateNewGesture}, detail: "fresh operation id"},
		"skew": {gate: refused(statelog.ReasonSkew),
			actions: []statelog.GateAction{statelog.GateRestore}, detail: "backup"},
		"unnamed refusal": {gate: refused(statelog.Reason("from_a_newer_build")),
			detail: "from_a_newer_build"},
		"eviction unknown": {gate: refused(statelog.ReasonEvictionUnknown),
			actions: []statelog.GateAction{retry}, detail: "eviction state"},
		// THE SHAPE A TOO-LARGE RECORD ACTUALLY HAS: a typed refusal whose
		// detail names the limit that refused it and what moves it, never a
		// bare queue.ErrTooLarge, which the state log never answers.
		"too large": {gate: DomainGate{Stream: "CREWLET_PAGES_LOG",
			Err: &statelog.Unavailable{Reason: statelog.ReasonRecordTooLarge,
				Detail: "the record is 9000000 bytes before its signature and no " +
					"retry places it, here or on any node: the NATS server's " +
					"max_payload refused it",
				Cause: queue.ErrTooLarge}},
			detail: "the NATS server's max_payload refused it"},
		"broker refused": {gate: DomainGate{Stream: "CREWLET_PAGES_LOG",
			Err: &statelog.Unavailable{Reason: statelog.ReasonBrokerRefused,
				Detail: "the broker refused the append: stream is sealed"}},
			detail: "stream is sealed"},
		// AN UNKNOWN THIS NODE'S LEDGER CANNOT VOUCH FOR is answered the
		// same way to the same gesture every time here, so it is sent to a
		// node whose ledger reaches back that far — never round the loop.
		"unvouched": {gate: DomainGate{Outcome: statelog.OutcomeUnknown, Unvouched: true},
			actions: []statelog.GateAction{other}, detail: "cannot tell"},
	} {
		remedy := tc.gate.Remedy()
		if !slices.Equal(remedy.Actions, tc.actions) {
			t.Errorf("%s: actions = %v, want %v", name, remedy.Actions, tc.actions)
		}
		if got, want := tc.gate.Retry(), slices.Contains(tc.actions, retry); got != want {
			t.Errorf("%s: Retry() = %v, want %v", name, got, want)
		}
		if (remedy.Detail == "") != (tc.detail == "") ||
			!strings.Contains(remedy.Detail, tc.detail) {
			t.Errorf("%s: detail = %q, want it to name %q", name, remedy.Detail, tc.detail)
		}
		for _, flag := range []string{"-op-id", "-api", "-force", "crewlet "} {
			if strings.Contains(remedy.Detail, flag) {
				t.Errorf("%s: detail %q names %q, which only the command line has",
					name, remedy.Detail, flag)
			}
		}
		for _, a := range remedy.Actions {
			if !a.Valid() {
				t.Errorf("%s: action %q is not one this build names", name, a)
			}
		}
	}
}

// A REFUSAL THAT CLEARS BY ITSELF IS NEVER ADVISED THAT NO RETRY CLEARS IT, and
// one with no sentence of its own is advised in its own words.
//
// Every reason this build names is walked, not only the table's: a retryable
// one offers the retry ([statelog.Reason.Retryable] decides, not a list here;
// `eviction_unknown` clears on the next read), and every one carries its
// refusal's detail, which says which limit to raise or what the broker
// objected to, unless the table above gives it a sentence of its own.
//
// Mutation: drop the retryable arm and the eviction_unknown case and the first
// half goes red; stop carrying the detail and the second does.
func TestEveryGateRefusalIsAdvisedInItsOwnClassAndWords(t *testing.T) {
	t.Parallel()
	const words = "the refusal's own words"
	// The reasons the table above gives a sentence of their own, which
	// stands in for the detail.
	sentenced := map[statelog.Reason]bool{
		statelog.ReasonEvicted: true, statelog.ReasonWrongStream: true,
		statelog.ReasonLogFull: true, statelog.ReasonSuperseded: true,
		statelog.ReasonOpReused: true, statelog.ReasonSkew: true,
		statelog.ReasonBehind: true, statelog.ReasonDeferred: true,
		statelog.ReasonFloorUnknown: true, statelog.ReasonBelowFloor: true,
		statelog.ReasonEvictionUnknown: true, statelog.ReasonAbandoned: true,
		statelog.ReasonStoreUnreadable: true,
	}
	for _, reason := range statelog.Reasons() {
		remedy := DomainGate{Stream: "CREWLET_PAGES_LOG",
			Err: &statelog.Unavailable{Reason: reason, Detail: words}}.Remedy()
		if reason.Retryable() && !remedy.Offers(statelog.GateRetrySameOp) {
			t.Errorf("%s clears on this node by itself, and the gate advises %v: %q",
				reason, remedy.Actions, remedy.Detail)
		}
		if !sentenced[reason] && !strings.Contains(remedy.Detail, words) {
			t.Errorf("%s is advised %q, without the refusal's own detail", reason,
				remedy.Detail)
		}
		// A DAMAGED ROW IS NOT SOMETHING TO WAIT FOR: what ends it is said, and the node to ask meanwhile.
		if reason == statelog.ReasonStoreUnreadable && (!strings.Contains(remedy.Detail, "`log_stopped`") ||
			!remedy.Offers(statelog.GateOtherNode)) {
			t.Errorf("%s is advised %v: %q, want what puts it right and another node", reason, remedy.Actions, remedy.Detail)
		}
	}
}

// gateWrites is the logs a fake gate wrote. In no order of their own: a gesture
// writes every log at once ([NodeGate.write]), so a case reads them sorted.
type gateWrites struct {
	mu   sync.Mutex
	logs []string
}

func (w *gateWrites) add(domain string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.logs = append(w.logs, domain)
}

// sorted is every log written, in name order.
func (w *gateWrites) sorted() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Sorted(slices.Values(w.logs))
}

// fakeGate is a gate over two logs that record which were written, on which no
// node is there — or nobody can say, for unread.
// The logs come back beside it, sharing the gate's own, so a case may replace
// one's write.
func fakeGate(wrote *gateWrites, unread error) (*NodeGate, []gateLog) {
	write := func(domain string) gateWrite {
		return func(context.Context, iam.Principal, string, string, bool, []statelog.Position) (statelog.Result, error) {
			wrote.add(domain)
			return statelog.Result{Outcome: statelog.OutcomeApplied}, nil
		}
	}
	logs := []gateLog{
		{domain: "tracker", stream: "CREWLET_TRACKER_LOG", write: write("tracker")},
		{domain: "pages", stream: "CREWLET_PAGES_LOG", write: write("pages")},
	}
	return &NodeGate{
		seen:         func(context.Context, string) (statelog.NodeSeen, error) { return statelog.NodeSeen{}, unread },
		readmissible: func(context.Context, string, bool) ([]*statelog.ReadmissionRefusal, error) { return nil, nil },
		staysOut:     func(context.Context, string) error { return nil },
		logs:         logs,
	}, logs
}

// A FORCED READMISSION SAYS SO IN THE LOG, with the logs it went past and who forced it, as an eviction that no evidence cleared does. One
// that had nothing to go past is an ordinary one, whatever it was sent with.
//
// Mutations: write no line; write one for every readmission; ask the judgement without the flag.
func TestAForcedReadmissionIsLoggedWithWhatItWentPast(t *testing.T) {
	logs := captureEngineLogs(t)
	wrote := &gateWrites{}
	gate, _ := fakeGate(wrote, nil)
	gate.readmissible = func(_ context.Context, node string, force bool) ([]*statelog.ReadmissionRefusal, error) {
		past := &statelog.ReadmissionRefusal{NodeID: node, Domain: "tracker", Published: true, Bound: statelog.ReadmissionBound{Generation: 1}}
		switch {
		case node == "node-current":
			return nil, nil
		case !force:
			return nil, past
		}
		return []*statelog.ReadmissionRefusal{past}, nil
	}
	readmits := func(node string, force bool) error {
		out, err := gate.Readmit(t.Context(), GateRequest{Node: node, OpID: statelog.NewOpID(time.Now(), "back"), By: gateOperator, Force: force})
		if told := out.WentPast != nil; told != (force && node == "node-back") {
			t.Errorf("the readmission of %s, force %v, answers what it went past %v", node, force, told)
		}
		return err
	}
	if err := readmits("node-back", false); err == nil || len(wrote.sorted()) > 0 {
		t.Errorf("a plain readmission answered %v and wrote %q, want it refused", err, wrote.sorted())
	}
	for _, node := range []string{"node-back", "node-current"} {
		if err := readmits(node, true); err != nil {
			t.Errorf("the forced readmission of %s: %v", node, err)
		}
	}
	lines := logs.about("retention_readmission_forced", "node", "node-back")
	if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["by"] != iam.ActorFor(gateOperator).Name || !slices.Equal(lines[0]["domains"].([]any), []any{"tracker"}) {
		t.Errorf("a forced readmission wrote %v, want one warning with the tracker's log and who forced it", lines)
	}
	if more := logs.about("retention_readmission_forced", "node", "node-current"); len(more) > 0 {
		t.Errorf("one with nothing to go past was written as forced: %v", more)
	}
}

// recorder is one domain's real log behind a counter: every append that
// reaches the broker is counted, and its MESSAGE ID IS WITHHELD, so the broker's
// duplicate window cannot collapse a second append onto a first — what a
// retry later than that window meets.
type recorder struct {
	log *jetstream.DomainLog

	mu      sync.Mutex
	appends int
	probe   func()
}

func (r *recorder) Append(ctx context.Context, subject, _ string, expect *uint64,
	body []byte) (uint64, bool, error) {
	r.mu.Lock()
	r.appends++
	r.mu.Unlock()
	return r.log.Append(ctx, subject, "", expect, body)
}

func (r *recorder) LastSeq(ctx context.Context, subject string) (uint64, bool, error) {
	r.mu.Lock()
	probe := r.probe
	r.mu.Unlock()
	if probe != nil {
		probe()
	}
	return r.log.LastSeq(ctx, subject)
}

func (r *recorder) setProbe(fn func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.probe = fn
}

// recordingGate is the engine's own gate over every identity log, each written
// through its own domain's production write authority publishing via a
// [recorder] in front of the real log. The logs come back beside it, as
// [fakeGate]'s do.
func recordingGate(t *testing.T, e *Engine, back *Backends) (*NodeGate, []gateLog,
	map[string]*recorder) {
	t.Helper()
	s := e.core.Load().log
	g := &NodeGate{seen: e.core.Load().gate.seen, readmissible: e.core.Load().gate.readmissible,
		staysOut: e.core.Load().gate.staysOut}
	recs := map[string]*recorder{}
	var logs []gateLog
	for _, running := range identityLogs(t, s) {
		name := running.domain.Name()
		rec := &recorder{log: running.log}
		pub, _, err := s.publisherOver(running.domain, running.spec, rec, running.log, running.runner,
			running.reserve, nil)
		if err != nil {
			t.Fatalf("a recorded publisher for %s: %v", name, err)
		}
		gl, err := gateLogFor(s, running, pub)
		if err != nil {
			t.Fatalf("the gate's writer for %s: %v", name, err)
		}
		logs = append(logs, gl)
		recs[name] = rec
	}
	g.logs = logs
	return g, logs, recs
}

// appends is how many appends each recorder has passed to the broker.
func appends(recs map[string]*recorder) map[string]int {
	out := make(map[string]int, len(recs))
	for name, r := range recs {
		r.mu.Lock()
		out[name] = r.appends
		r.mu.Unlock()
	}
	return out
}

// byDomain indexes one gesture's answers by log.
func byDomain(res GateResult) map[string]DomainGate {
	out := map[string]DomainGate{}
	for _, d := range res.Domains {
		out[d.Domain] = d
	}
	return out
}

// logEnds is every identity log's last sequence.
func logEnds(t *testing.T, identity []*runningLog) map[string]uint64 {
	t.Helper()
	out := map[string]uint64{}
	for _, running := range identity {
		_, last, err := running.log.Bounds(t.Context())
		if err != nil {
			t.Fatalf("read %s's end: %v", running.domain.Name(), err)
		}
		out[running.domain.Name()] = last
	}
	return out
}

// publishCaughtUp publishes node's position at every identity log's current
// end, which is what a readmission is judged on.
func publishCaughtUp(t *testing.T, back *Backends, identity []*runningLog, node string) {
	t.Helper()
	row := coord.NodePositions{NodeID: node, At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{}}
	for _, running := range identity {
		at := running.runner.Committed()
		row.Domains[running.domain.Name()] = coord.DomainPosition{
			Generation: at.Generation, Seq: at.Seq, AppliedThrough: at.Seq,
			StreamCreatedAt: running.runner.KeyedTo()}
	}
	if err := back.Fleet.PutPositions(t.Context(), row); err != nil {
		t.Fatalf("publish %s's position: %v", node, err)
	}
}

// AN UNVOUCHED UNKNOWN REACHES THE ANSWER AS ONE: the state log's "this node
// cannot vouch for the operation" survives to the remedy, which sends the
// gesture elsewhere, since here it answers `unknown` again for ever.
func TestAnUnvouchedGateLogIsSentToAnotherNode(t *testing.T) {
	t.Parallel()
	answer := func(unvouched bool) gateWrite {
		return func(context.Context, iam.Principal, string, string, bool, []statelog.Position) (statelog.Result, error) {
			return statelog.Result{Outcome: statelog.OutcomeUnknown, Unvouched: unvouched}, nil
		}
	}
	g := &NodeGate{
		logs: []gateLog{
			{domain: "tracker", stream: "CREWLET_TRACKER_LOG", write: answer(false)},
			{domain: "pages", stream: "CREWLET_PAGES_LOG", write: answer(true)},
		},
		seen: func(context.Context, string) (statelog.NodeSeen, error) { return statelog.NodeSeen{}, nil },
	}
	got, err := g.Evict(t.Context(), GateRequest{Node: "node-4", By: gateOperator,
		OpID: statelog.NewOpID(time.Now(), "evict-node-4")})
	if err != nil {
		t.Fatalf("evict: %v", err)
	}
	lost, unvouched := got.Domains[0], got.Domains[1]
	if lost.Unvouched || !lost.Retry() {
		t.Errorf("a lost acknowledgement is %+v and offers %v, want the same "+
			"gesture again", lost, lost.Remedy().Actions)
	}
	if !unvouched.Unvouched || unvouched.Retry() ||
		!unvouched.Remedy().Offers(statelog.GateOtherNode) {
		t.Errorf("the unvouched log is %+v and offers %v, want another node and "+
			"no retry here", unvouched, unvouched.Remedy().Actions)
	}
}
