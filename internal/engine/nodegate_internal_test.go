package engine

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// AN EVICTION STOPS EVERY IDENTITY-CLAIMING LOG COUNTING THE NODE ONCE ITS
// FENCE WINDOW HAS PASSED, AND THE PAGES APPLIER DROPS WHAT THE NODE WRITES
// AFTER IT — on real streams, through the gesture the route calls. A gesture
// that wrote only the tracker's log would leave the node counted on the pages
// log for ever, its applied term pinned until the log hit its ceiling, and the
// node's pages records applying everywhere.
func TestAnEvictionStopsEveryIdentityLogCountingTheNode(t *testing.T) {
	t.Parallel()
	e, back, _ := trimmedTracker(t)
	s := e.core.Load().log
	self := s.nodeID
	const away = "node-away"
	r := onDutysClock(&retention{fleet: back.Fleet, state: s, db: back.Store, nodeID: self,
		estate: func() statelog.ReadEstate { return s.estate().Reader() },
		cfg:    config.TrackerRetention{MinAgeRaw: "1ns"}})
	identity := identityLogs(t, s)
	for _, running := range identity {
		for range 3 {
			barrierOn(t, running)
		}
	}

	// THE ABSENT NODE, as the register remembers it: it applied the first
	// record of each log and was never heard from again.
	positions := func() []coord.NodePositions {
		rows := []coord.NodePositions{{NodeID: self, At: time.Now().UTC(),
			Domains: map[string]coord.DomainPosition{}},
			{NodeID: away, At: time.Now().UTC().Add(-time.Hour),
				Domains: map[string]coord.DomainPosition{}}}
		for _, running := range identity {
			at := running.runner.Committed()
			rows[0].Domains[running.domain.Name()] = coord.DomainPosition{
				Generation: at.Generation, Seq: at.Seq, AppliedThrough: at.Seq,
				StreamCreatedAt: running.runner.KeyedTo()}
			rows[1].Domains[running.domain.Name()] = coord.DomainPosition{
				Generation: at.Generation, Seq: 1, AppliedThrough: 1,
				StreamCreatedAt: running.runner.KeyedTo()}
		}
		return rows
	}

	// ITS ROW IS IN THE REGISTER, as a node that applied the first records
	// and went away leaves it.
	if err := back.Fleet.PutPositions(t.Context(), positions()[1]); err != nil {
		t.Fatalf("publish %s's row: %v", away, err)
	}

	res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{
		Node: away, OpID: statelog.NewOpID(time.Now(), "evict"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("evict %s: %v (%+v)", away, err, res)
	}
	if len(res.Domains) != len(identity) {
		t.Fatalf("the gesture answered for %d log(s), want every identity-claiming "+
			"one (%d)", len(res.Domains), len(identity))
	}
	// AND STAYS THERE: the eviction takes the node out of the trim through
	// its tombstone, never by removing its row, which is what a readmission
	// of that node is judged by. Mutation: purge the row in the eviction,
	// and this is red.
	rows, _, err := back.Fleet.ReadablePositions(t.Context())
	if err != nil {
		t.Fatalf("read the register: %v", err)
	}
	kept := false
	for _, row := range rows {
		if row.NodeID != away {
			continue
		}
		kept = true
		for _, running := range identity {
			if at := row.Domains[running.domain.Name()]; at.Seq != 1 {
				t.Errorf("the evicted node's row says %s at %d after the eviction, want the 1 "+
					"it last published: a readmission is judged by it", running.domain.Name(), at.Seq)
			}
		}
	}
	if !kept {
		t.Fatalf("the eviction removed %s's row from the register, so a readmission of it "+
			"would be judged as a node that never reported anything", away)
	}
	targets := map[string]uint64{}
	for _, running := range identity {
		name := running.domain.Name()
		waitApplied(t, running)
		_, last, err := running.log.Bounds(t.Context())
		if err != nil {
			t.Fatalf("read %s's end: %v", name, err)
		}
		targets[name] = last
		if group := running.domain.FeedGroup(); group != "" {
			waitUntil(t, 20*time.Second, name+"'s wake feed to scan its log", func() bool {
				floor, exists, err := running.log.GroupAckFloor(t.Context(), group)
				return err == nil && exists && floor >= last
			})
		}
	}

	// EACH TICK READS at ON THE DUTY'S CLOCK and onLog on every log's: the
	// fence window and min_age are aged on the logs' (ADR-0210).
	tick := func(at, onLog time.Time) {
		t.Helper()
		r.logClocks = func(*runningLog) logClock { return logClockAt(onLog) }
		shared := fleetInputs{at: at, readable: true, positions: positions(),
			previous: map[string]coord.TrimFloor{}}
		floors, err := fleetFloors(t.Context(), back.Fleet)
		if err != nil {
			t.Fatalf("floors: %v", err)
		}
		for _, f := range floors {
			shared.previous[f.Domain] = f
		}
		// ONE VERIFIED BACKUP COVERING EVERY LOG, as `crewlet backup`
		// records one: the newest point is what the backup term reads.
		point := coord.BackupPoint{Owner: self, At: provedAt(at), Verified: true,
			Streams: map[string]coord.Position{}}
		for _, running := range identity {
			stream := running.spec.Name
			point.Streams[stream] = coord.Position{Stream: stream,
				Generation: running.runner.Committed().Generation,
				Seq:        targets[running.domain.Name()]}
		}
		shared.backups = []coord.BackupPoint{point}
		s.publishPositions(t.Context()) // the register has this node's row too, as where a tick reads it
		for _, running := range identity {
			if err := trimLog(t.Context(), r, running, shared); err != nil {
				t.Fatalf("the tick on %s: %v", running.domain.Name(), err)
			}
		}
	}
	counted := func(running *runningLog, at time.Time) bool {
		t.Helper()
		gen := running.runner.Committed().Generation
		tombs, read := r.tombstones(t.Context(), running, gen)
		if !read {
			t.Fatalf("%s's evictions could not be read", running.domain.Name())
		}
		set := statelog.CountedSet(coord.LogAt(at), reportedPositions(positions(), running.domain.Name()),
			nil, tombs)
		return slices.ContainsFunc(set, func(n statelog.NodePosition) bool {
			return n.NodeID == away
		})
	}
	trimTo := func(name string) uint64 {
		t.Helper()
		floors, err := fleetFloors(t.Context(), back.Fleet)
		if err != nil {
			t.Fatalf("floors: %v", err)
		}
		for _, f := range floors {
			if f.Domain == name {
				return f.TrimTo
			}
		}
		return 0
	}

	// INSIDE THE FENCE WINDOW THE NODE IS STILL COUNTED, on every log — the
	// window a live node has to read its own tombstone.
	now := time.Now().UTC()
	tick(now, now)
	for _, running := range identity {
		name := running.domain.Name()
		if !counted(running, now) {
			t.Fatalf("%s stopped counting %s inside the fence window", name, away)
		}
		if got := trimTo(name); got >= targets[name] {
			t.Fatalf("%s's trim reached %d with %s still counted at 1", name, got, away)
		}
	}

	// A DUTY PAST IT ON ITS OWN CLOCK ALONE STILL COUNTS IT: the logs' clocks
	// have not passed the window. Mutation: count on the duty's, and this is red.
	later := now.Add(statelog.EvictionFenceWindow + time.Second)
	tick(later, now)
	for _, running := range identity {
		if name := running.domain.Name(); trimTo(name) >= targets[name] {
			t.Fatalf("%s's trim passed %s on the duty's clock with the window unpassed on the log",
				name, away)
		}
	}

	// PAST IT, EVERY LOG STOPS COUNTING IT and trims past where it stood.
	tick(later, later)
	for _, running := range identity {
		name := running.domain.Name()
		if counted(running, later) {
			t.Fatalf("%s still counts %s a fence window after its eviction — the "+
				"log's applied term stays pinned at its last position for ever",
				name, away)
		}
		if got := trimTo(name); got != targets[name] {
			t.Fatalf("%s's trim licensed %d past an evicted node, want %d — the "+
				"record the backup covers", name, got, targets[name])
		}
		if first, _, err := running.log.Bounds(t.Context()); err != nil ||
			first != targets[name] {
			t.Fatalf("%s's log starts at %d (err %v) after the tick, want %d",
				name, first, err, targets[name])
		}
	}

	// AND THE PAGES APPLIER DROPS WHAT THE EVICTED NODE WRITES AFTER IT —
	// beside a record from a node nobody evicted, which applies.
	wiki := s.Domain(doclet.Domain{}.Name())
	appendRecord(t, wiki, doclet.ContainerSubject("AWAY").String(),
		containerRecord(t, "AWAY", away))
	appendRecord(t, wiki, doclet.ContainerSubject("STILL").String(),
		containerRecord(t, "STILL", "node-still-here"))
	waitApplied(t, wiki)
	requireRow(t, back, "pages_containers", "key", "AWAY", false)
	requireRow(t, back, "pages_containers", "key", "STILL", true)
}

// A READMISSION IS THE INVERSE COMMIT ON EVERY IDENTITY-CLAIMING LOG: each log
// holds both records, and its own rows say the node is back from the position
// its own readmission landed at.
func TestAReadmissionWritesTheInverseCommitToEveryLog(t *testing.T) {
	t.Parallel()
	e, back, _ := trimmedTracker(t)
	s := e.core.Load().log
	gate := e.core.Load().gate
	const away = "node-away"
	identity := identityLogs(t, s)

	if res, err := gate.Evict(t.Context(), GateRequest{
		Node: away, OpID: statelog.NewOpID(time.Now(), "evict"), By: gateOperator}); err != nil || !res.Complete() {
		t.Fatalf("evict: %v (%+v)", err, res)
	}
	// CAUGHT UP ON EVERY LOG, which is what a readmission is judged on.
	row := coord.NodePositions{NodeID: away, At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{}}
	for _, running := range identity {
		at := running.runner.Committed()
		row.Domains[running.domain.Name()] = coord.DomainPosition{
			Generation: at.Generation, Seq: at.Seq, AppliedThrough: at.Seq,
			StreamCreatedAt: running.runner.KeyedTo()}
	}
	if err := back.Fleet.PutPositions(t.Context(), row); err != nil {
		t.Fatalf("publish %s's position: %v", away, err)
	}

	res, err := gate.Readmit(t.Context(), GateRequest{
		Node: away, OpID: statelog.NewOpID(time.Now(), "readmit"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("readmit: %v (%+v)", err, res)
	}
	for i, running := range identity {
		name := running.domain.Name()
		d := res.Domains[i]
		if d.Domain != name {
			t.Fatalf("the readmission's answer for %s is %+v, want that log's own", name, d)
		}
		requireGate(t, s, "the readmission", d)
		rows, err := running.domain.(evictionLister).Evictions(t.Context(), back.Store.Replicated().Reader())
		if err != nil {
			t.Fatalf("read %s's evictions: %v", name, err)
		}
		if len(rows) != 1 || !rows[0].Back ||
			rows[0].Readmitted != uint64(d.Position.Packed()) {
			t.Fatalf("%s holds %+v, want %s back at its own readmission %d — the "+
				"inverse commit on THIS log", name, rows, away, d.Position.Packed())
		}
	}
}

// AN EVICTION IS JUDGED ONCE, BEFORE ANY LOG IS WRITTEN: a node that is still there,
// at work or only drained, is refused on every log, and only force overrides it.
// Otherwise evicting a running machine (a mistyped node id) moves its seats
// and drops its records everywhere.
//
// Mutation: have the gate go by the presence leases alone.
func TestAnEvictionOfANodeThatIsThereIsRefusedBeforeAnyLogIsWritten(t *testing.T) {
	t.Parallel()
	e, back, _ := trimmedTracker(t)
	s := e.core.Load().log
	gate := e.core.Load().gate
	identity := identityLogs(t, s)
	holdsPresence(t, back.Coord, "node-live", "node-live:1")
	drained := isAway("node-drained", coord.AwayDrained)
	drained.Reason = coord.AwayDrain
	writesAway(t.Context(), t, back.Fleet, drained)
	ends := func() []uint64 {
		t.Helper()
		var out []uint64
		for _, running := range identity {
			_, last, err := running.log.Bounds(t.Context())
			if err != nil {
				t.Fatalf("read %s's end: %v", running.domain.Name(), err)
			}
			out = append(out, last)
		}
		return out
	}
	for node, says := range map[string]string{
		"node-live":    "it holds a live presence lease",
		"node-drained": "it is drained",
	} {
		before := ends()
		opID := statelog.NewOpID(time.Now(), "evict")
		_, err := gate.Evict(t.Context(), GateRequest{Node: node, OpID: opID, By: gateOperator})
		refusal, refused := errors.AsType[*statelog.EvictionRefusal](err)
		if !refused || refusal.NodeID != node || !strings.HasPrefix(refusal.Detail, says) {
			t.Fatalf("evicting %s answered %v, want a refusal that says that %s", node, err, says)
		}
		if after := ends(); !slices.Equal(after, before) {
			t.Fatalf("a refused eviction moved the logs from %v to %v", before, after)
		}
		res, err := gate.Evict(t.Context(), GateRequest{Node: node, OpID: opID, By: gateOperator, Force: true})
		if err != nil || !res.Complete() {
			t.Fatalf("a forced eviction of %s: %v (%+v)", node, err, res)
		}
	}
}

// gateOperator is who runs the gesture in these cases: a machine credential
// holding admin, the permission the route asks and the identity estate's
// writer asks again at the record.
var gateOperator = iam.Principal{
	Login: "ops:cli", Kind: iam.KindMachine,
	Grants: []iam.Grant{iam.GrantAdmin},
}

// identityLogs is every identity-claiming domain this node runs, in the
// register's own order.
func identityLogs(t *testing.T, s *stateLog) []*runningLog {
	t.Helper()
	var out []*runningLog
	for _, running := range s.running() {
		if running.domain.ClaimsIdentity() {
			out = append(out, running)
		}
	}
	if len(out) < 2 {
		t.Fatalf("this node runs %d identity-claiming log(s), and the case is about "+
			"a gesture that has to reach more than one", len(out))
	}
	return out
}

// A LOG THAT CARRIES NO EVICTIONS LETS A NODE GO ONCE EVERY LOG THAT DOES HAS, past the
// fence window. The node's last position names a deleted stream, which is no place on the
// log, so nothing the fleet does moves it: counted for good, it would hold the trim until
// the log was full. Evicted on one log alone it may come back with usage only it holds, so
// it stays counted, by the trim, the snapshot loop and the report alike.
func TestALogWithoutEvictionsLetsGoOfANodeEvictedOnEveryOther(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	e.stopRetention()
	s := e.core.Load().log
	const away = "node-away"
	// A RECORD ON IT, so that nothing but the node holds its trim.
	publishTurns(t, s.Domain(usage.Domain{}.Name()), s.nodeID, time.Now().UTC().Format(time.DateOnly), 1)
	for _, running := range s.running() {
		if !running.domain.ClaimsIdentity() {
			waitApplied(t, running)
		}
	}
	r := onDutysClock(&retention{fleet: e.backends.Fleet, state: s, db: e.backends.Store, nodeID: s.nodeID,
		estate: func() statelog.ReadEstate { return s.estate().Reader() },
		cfg:    config.TrackerRetention{MinAgeRaw: "1ns"}})
	gone := coord.NodePositions{NodeID: away, At: time.Now().UTC().Add(-time.Hour),
		Domains: map[string]coord.DomainPosition{}}
	point := coord.BackupPoint{Owner: s.nodeID, At: provedAt(time.Now()), Verified: true,
		Streams: map[string]coord.Position{}}
	var none []*runningLog
	for _, running := range s.running() {
		at := running.runner.Committed()
		point.Streams[running.spec.Name] = coord.Position{Stream: running.spec.Name, Generation: at.Generation, Seq: at.Seq}
		if running.domain.ClaimsIdentity() {
			continue
		}
		none = append(none, running)
		gone.Domains[running.domain.Name()] = coord.DomainPosition{Generation: at.Generation,
			StreamCreatedAt: time.Now().UTC().Add(-48 * time.Hour)}
	}
	if len(none) != 1 {
		t.Fatalf("the premise: %d logs carry no evictions, want the usage days' alone", len(none))
	}
	if err := e.backends.Fleet.PutPositions(t.Context(), gone); err != nil {
		t.Fatalf("publish %s's row: %v", away, err)
	}
	if err := e.backends.Fleet.PutBackupPoint(t.Context(), point); err != nil {
		t.Fatalf("record the backup: %v", err)
	}
	s.publishPositions(t.Context())

	// held is whether each trim is blocked on the node at a reading of every log's
	// clock, and what the snapshot loop and the report say of it.
	check := func(when string, onLog time.Time, want bool) {
		t.Helper()
		r.logClocks = func(*runningLog) logClock { return logClockAt(onLog) }
		shared, err := r.read(t.Context())
		if err != nil {
			t.Fatalf("read the tick's inputs: %v", err)
		}
		for _, running := range none {
			name := running.domain.Name()
			if err := trimLog(t.Context(), r, running, shared); err != nil {
				t.Fatalf("the tick on %s: %v", name, err)
			}
			floors, err := fleetFloors(t.Context(), e.backends.Fleet)
			if err != nil {
				t.Fatalf("floors: %v", err)
			}
			i := slices.IndexFunc(floors, func(f coord.TrimFloor) bool { return f.Domain == name })
			if i < 0 {
				t.Fatalf("%s: %s published no floor", when, name)
			}
			row, detail := floors[i], ""
			for _, term := range row.Terms {
				if term.Name == row.BlockedBy {
					detail = term.Detail
				}
			}
			if row.Blocked() != want {
				t.Errorf("%s: %s's trim is blocked by %q (%s), want blocked %v", when, name, row.BlockedBy,
					detail, want)
			}
			if want && (row.BlockedBy != string(statelog.TermApplied) ||
				!strings.Contains(detail, "crewlet fleet remove "+away+" -confirm "+away)) {
				t.Errorf("%s: %s's trim is blocked by %q (%s), want the applied term, naming %s and how to remove it",
					when, name, row.BlockedBy, detail, away)
			}
		}
		counted, err := e.counted(t.Context(), s, func(context.Context, string) coord.LogReading { return coord.LogAt(onLog) })
		if err != nil || slices.Contains(counted, away) != want {
			t.Errorf("%s: the snapshot loop counts %v (err %v), want %s among them %v", when, counted, err, away, want)
		}
		for _, n := range r.Report(t.Context()).Nodes {
			if n.NodeID == away && n.Counted != want {
				t.Errorf("%s: the report marks %s counted %v, want %v", when, away, n.Counted, want)
			}
		}
	}
	now := time.Now().UTC()
	past := now.Add(statelog.EvictionFenceWindow + time.Minute)
	check("before any eviction", past, true)
	mustApply(t, e, "evict the node on the tracker's log alone", func() (worklet.WriteResult, error) {
		return e.native.Load().writer.EvictNode(t.Context(), statelog.NewOpID(now, "evict-one"), away)
	})
	check("evicted on one log", past, true)
	res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{
		Node: away, OpID: statelog.NewOpID(time.Now(), "evict"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("evict %s: %v (%+v)", away, err, res)
	}
	for _, running := range identityLogs(t, s) {
		waitApplied(t, running)
	}
	check("evicted on every log, inside the window", now, true)
	check("evicted on every log, past the window", past, false)
}

// containerRecord is a container's settings as writer's page store would
// publish them.
func containerRecord(t *testing.T, key, writer string) []byte {
	t.Helper()
	body, err := json.Marshal(doclet.ContainerPayload{
		V: doclet.DocumentVersion, Key: key, Name: "The " + key + " space"})
	if err != nil {
		t.Fatalf("encode the container: %v", err)
	}
	payload, err := doclet.Encode(doclet.MutationRecord{
		RecordEnvelope: doclet.RecordEnvelope{
			OpID:    statelog.NewOpID(time.Now(), "container-"+key),
			Subject: doclet.ContainerSubject(key), Op: doclet.OpPatch,
			Writer: writer, Scope: doclet.ScopeSet{Subject: true},
		},
		Mutation: body, Actor: writer, ActorKind: doclet.AuthorOperator,
	})
	if err != nil {
		t.Fatalf("encode the container record: %v", err)
	}
	return payload
}

// THE NODE BLOCK SHOWS A NODE EVICTED ONLY WHERE EVERY LOG HOLDS ITS TOMBSTONE,
// AS OF THE LATEST OF THEM: the trim counts nodes per log, so "evicted" is a
// claim about every log at once. A node evicted on the tracker's log alone is
// still counted on the pages log, and a window measured from the earliest
// tombstone calls the eviction effective while one log still counts the node.
func TestTheReportShowsANodeEvictedOnlyOnceEveryLogHoldsIt(t *testing.T) {
	t.Parallel()
	at := time.Date(2031, 4, 2, 3, 0, 0, 0, time.UTC)
	tomb := func(node string, offset time.Duration) statelog.Tombstone {
		return statelog.Tombstone{NodeID: node, At: at.Add(offset), By: "operator"}
	}
	// THE LATEST IS TAKEN WHOLE: the eviction that reached the last log is
	// the one that made it the fleet's, so it names who ran that one.
	latest := tomb("both", 30*time.Second)
	latest.By = "ops-2"
	got := fleetTombstones([][]statelog.Tombstone{
		{tomb("both", 0), tomb("tracker-only", 0), tomb("both", 0)},
		{latest, tomb("pages-only", 0)},
	})
	if len(got) != 1 || got[0].NodeID != "both" {
		t.Fatalf("tombstones = %+v, want only the node every log holds", got)
	}
	if !got[0].At.Equal(at.Add(30*time.Second)) || got[0].By != "ops-2" {
		t.Fatalf("the tombstone is %+v, want the latest of the logs' — the "+
			"eviction at %s, by ops-2", got[0], at.Add(30*time.Second))
	}
	if got := fleetTombstones(nil); got != nil {
		t.Fatalf("no log at all produced tombstones %+v", got)
	}
}

// THE GATE'S BUDGETS COVER WHAT EACH PHASE WAITS ON: the judgement's
// coordination reads, which one election of that group may stall once
// (jsprovision's clustered ask term); each log's append, two resolve budgets
// behind at most one election of its stream group. A budget at or under its
// phase's wait cuts short a gesture that would have finished, leaving logs
// half-written; the answer budget, which the command line and the dashboard
// wait past, is the two phases end to end.
func TestTheGateBudgetsCoverWhatEachPhaseWaitsOn(t *testing.T) {
	t.Parallel()
	election := jsprovision.AskTerm(true)
	if GateJudgeBudget <= election {
		t.Errorf("GateJudgeBudget is %v, which one election's stall (%v) spends before "+
			"the judgement's first read answers", GateJudgeBudget, election)
	}
	if waits := election + 2*statelog.DefaultResolveBudget; GateLogBudget <= waits {
		t.Errorf("GateLogBudget is %v, and one log's append behind an election waits %v",
			GateLogBudget, waits)
	}
	if GateBudget != GateLogBudget {
		t.Errorf("GateBudget is %v, want the logs' own budget %v", GateBudget, GateLogBudget)
	}
	if want := GateJudgeBudget + GateLogBudget; GateAnswerBudget != want {
		t.Errorf("GateAnswerBudget is %v, want the judgement and the logs end to end, %v",
			GateAnswerBudget, want)
	}
}

// THE REPORT READS AN EVICTION EFFECTIVE ON ITS LOGS' CLOCKS: a duty an hour
// past the fence window on its own clock reads it pending while the logs have
// not passed it, and logs past it read it effective (ADR-0210).
//
// Mutation: age the report's tombstones on the duty's clock, and this is red.
func TestTheReportReadsAnEvictionEffectiveOnItsLogsClocks(t *testing.T) {
	t.Parallel()
	e := bootDirectoryNode(t, nil)
	r := quietRetention(t, e)
	const away = "node-away"
	row := coord.NodePositions{NodeID: away, At: time.Now().UTC().Add(-time.Hour),
		Domains: map[string]coord.DomainPosition{}}
	for _, running := range identityLogs(t, e.core.Load().log) {
		at := running.runner.Committed()
		row.Domains[running.domain.Name()] = coord.DomainPosition{Generation: at.Generation,
			Seq: at.Seq, AppliedThrough: at.Seq,
			StreamCreatedAt: running.runner.KeyedTo()}
	}
	if err := e.backends.Fleet.PutPositions(t.Context(), row); err != nil {
		t.Fatalf("publish %s's row: %v", away, err)
	}
	res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{
		Node: away, OpID: statelog.NewOpID(time.Now(), "evict"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("evict %s: %v (%+v)", away, err, res)
	}

	now := time.Now().UTC()
	evicted := func(duty, onLog time.Time) *statelog.EvictionReport {
		t.Helper()
		r.now = func() time.Time { return duty }
		r.logClocks = func(*runningLog) logClock { return logClockAt(onLog) }
		for _, node := range r.Report(t.Context()).Nodes {
			if node.NodeID == away {
				return node.Evicted
			}
		}
		return nil
	}
	waitUntil(t, 20*time.Second, "the report to name the eviction", func() bool {
		return evicted(now, now) != nil
	})
	past := now.Add(statelog.EvictionFenceWindow + time.Hour)
	if ev := evicted(past, now); ev == nil || ev.Effective {
		t.Errorf("a duty past the window on its own clock alone reads the eviction %+v, want it pending", ev)
	}
	if ev := evicted(now, past); ev == nil || !ev.Effective {
		t.Errorf("logs past the window read the eviction %+v, want it effective", ev)
	}
}
