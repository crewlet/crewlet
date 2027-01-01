package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/artifactdata"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/atlasdomain"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// THE FLOOR IS THE TRIM'S PUBLISHED FLOOR, NOT ITS LAST CONCLUSION, and every
// branch of reading it is reachable without a fleet.
//
// A blocked tick concludes zero, and a tick whose lowest counted node is below
// the log (readmitted, restored from a backup, up on its own history)
// concludes that node's own position, while records earlier ticks licensed
// removing are gone all the same: read as the floor, either clears that node
// to publish at an expectation of zero over records it never applied.
func TestTheFloorIsThePublishedFloorRatherThanTheTicksConclusion(t *testing.T) {
	t.Parallel()
	floors := []coord.TrimFloor{
		{Domain: worklet.Domain{}.Name(), Generation: 3, TrimTo: 4_200, Floor: 4_200},
		{Domain: doclet.Domain{}.Name(), Generation: 3, TrimTo: 0, Floor: 3_000, BlockedBy: "backup_floor"},
		{Domain: iamdomain.Domain{}.Name(), Generation: 3, TrimTo: 700, Floor: 3_000},
		{Domain: gitlet.Domain{}.Name(), Generation: 5, TrimTo: 90, Floor: 90},
		{Domain: chatlet.Domain{}.Name(), Generation: 5, TrimTo: 90, Floor: 90, RemovedFrom: logMade},
		{Domain: usage.Domain{}.Name(), Generation: 3, TrimTo: 90, Floor: 90, RemovedFrom: logMade},
	}
	anew := logMade.Add(time.Hour)
	// ONE READ OF EACH DOMAIN'S KEY, as every reader holds it: a row per
	// domain, one asked about and found absent, one never asked about.
	read := publishedFloors{domains: map[string]domainFloor{executordomain.Domain{}.Name(): {}}, at: time.Now()}
	for _, f := range floors {
		read.domains[f.Domain] = domainFloor{row: f, found: true}
	}
	for name, tc := range map[string]struct {
		domain statelog.Domain
		gen    uint32
		on     time.Time // when the log was created, zero where nobody could say
		want   uint64
		err    bool
	}{
		"the trim's own floor":                      {domain: worklet.Domain{}, gen: 3, want: 4_200},
		"a blocked trim keeps what it licensed":     {domain: doclet.Domain{}, gen: 3, want: 3_000},
		"a conclusion the counted minimum dragged":  {domain: iamdomain.Domain{}, gen: 3, want: 3_000},
		"a domain the trim never reached":           {domain: executordomain.Domain{}, gen: 3, want: 0},
		"a domain the read never asked about":       {domain: atlasdomain.Domain{}, gen: 3, err: true},
		"a floor from a previous generation":        {domain: worklet.Domain{}, gen: 4, want: 0},
		"a floor from a generation ahead":           {domain: gitlet.Domain{}, gen: 3, err: true},
		"one of this log, ahead":                    {domain: chatlet.Domain{}, gen: 3, on: logMade, err: true},
		"one ahead, of a log nobody could name":     {domain: chatlet.Domain{}, gen: 3, err: true},
		"one ahead, of a log deleted since":         {domain: chatlet.Domain{}, gen: 3, on: anew},
		"one level with it, of a log deleted since": {domain: chatlet.Domain{}, gen: 5, on: anew},
		// THE FLEET WENT ON ON A LOG BUILT SINCE, and rows of the one before must not serve.
		"one ahead, of a log built since":      {domain: chatlet.Domain{}, gen: 3, on: logMade.Add(-time.Hour), err: true},
		"on a log each node re-anchors itself": {domain: usage.Domain{}, gen: 3, on: logMade, want: 90},
		"there, of a log deleted since":        {domain: usage.Domain{}, gen: 3, on: anew},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := read.floor(tc.domain, tc.gen, tc.on)
			if (err != nil) != tc.err {
				t.Fatalf("err = %v, want error=%v", err, tc.err)
			}
			if got != tc.want {
				t.Fatalf("floor = %d, want %d", got, tc.want)
			}
		})
	}
}

// A PUBLISHED FLOOR AHEAD OF THIS NODE REFUSES IT, and says which of two
// things it is. The floor is published as the trim does, never a minimum over
// every node's position: one including this node's row can never exceed it.
//
// The trim publishes its floor BEFORE the purge it licenses, so until that
// purge lands (for good, if it fails) the log still holds what this node
// lacks: it is replaying, its reads told to come back, admitting no seats
// until caught up, and never sent to adopt a snapshot of records it can read.
// Once the purge lands it is below the log: refused as `below_floor`, its copy
// out of service (its seats stay, reading from another data node), and sent to
// adopt.
func TestANodeBelowThePublishedFloorRefusesToServe(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	SeedStore(t, &b)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	back, err := OpenBackends(t.Context(), &b, nil)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	t.Cleanup(func() { back.Close(context.Background()) })
	e, err := New(t.Context(), Options{Bootstrap: &b, Company: cfg, Backends: back})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })
	s := e.core.Load().log
	running := s.Domain(worklet.Domain{}.Name())
	if running == nil {
		t.Fatal("the tracker domain is not running")
	}
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	// THIS NODE'S OWN TRIM DUTY PUBLISHES THE SAME FIELD, ticking at boot to
	// `blocked_by backup_floor` at zero, which overwrites the floor published
	// below and reads back as ok. Stopped first (it waits out an in-flight
	// tick), the floor under test is the only one.
	e.stopRetention()

	// THE HEARTBEAT IS WATCHED RATHER THAN OBEYED: a requested rejoin is
	// counted and does nothing, so no adoption races the assertions.
	var rejoins atomic.Int64
	s.rejoinMu.Lock()
	s.rejoin = func(context.Context) error { rejoins.Add(1); return nil }
	s.rejoinMu.Unlock()
	rejoinRequested := func() bool {
		s.rejoinMu.Lock()
		defer s.rejoinMu.Unlock()
		return s.rejoining || rejoins.Load() > 0
	}
	at := running.runner.Committed()
	publish := func(floor uint64) {
		t.Helper()
		if err := coordtest.SetFloor(t.Context(), back.Fleet, coord.TrimFloor{
			Domain: worklet.Domain{}.Name(), Generation: at.Generation,
			TrimTo: floor, Floor: floor, At: time.Now().UTC(), By: "peer",
			RemovedFrom: running.runner.StreamCreatedAt(),
		}); err != nil {
			t.Fatalf("publish a floor: %v", err)
		}
	}
	health := func() statelog.Health {
		t.Helper()
		h, err := s.health(t.Context(), running, s.readFloors(t.Context()))
		if err != nil {
			t.Fatalf("health: %v", err)
		}
		return h
	}

	// A FLOOR EXACTLY AT THE NEXT RECORD IS NOT BELOW: the node has
	// consumed everything the trim may have removed.
	publish(at.Seq + 1)
	if got := health().Floor.State; got != statelog.FloorOK {
		t.Fatalf("health reads the floor as %s with a published floor at the next "+
			"record, want ok", got)
	}

	// THE TRIM LICENSES REMOVING RECORDS THIS NODE HAS NOT APPLIED, as a
	// node away while its peers were counted finds, and publishes that
	// before it purges them.
	//
	// THE CHECKPOINT IS READ AGAIN ONCE THE APPLIERS HAVE STOPPED: the node
	// writes its own log while it runs (a linearizable read's barrier lands
	// at boot), and a record applied between an earlier read and the halt
	// would leave it one past what the floors and purge are counted from,
	// rightly replaying rather than below.
	s.haltAppliers()
	at = running.runner.Committed()
	for range 5 {
		barrierOn(t, running)
	}
	publish(at.Seq + 5)
	replaying := health()
	var carried uint64
	if replaying.TrimFloor != nil {
		carried = *replaying.TrimFloor
	}
	if replaying.TrimFloor == nil || carried != at.Seq+5 {
		t.Fatalf("health carries a floor of %d (known=%v), want the published %d — "+
			"the positions minimum this replaces could never exceed this node's own row",
			carried, replaying.TrimFloor != nil, at.Seq+5)
	}
	if replaying.Floor.State != statelog.FloorReplaying {
		t.Fatalf("health reads the floor as %s with a published floor 5 past the "+
			"checkpoint and every record it licenses still on the log, want replaying",
			replaying.Floor.State)
	}
	if got := replaying.Refusal(time.Now()); got != statelog.RefuseBehind {
		t.Fatalf("a node replaying up to the floor refuses reads as %q, want %q — "+
			"the records are on the log and it clears on its own", got, statelog.RefuseBehind)
	}
	if e.StateLogHydrated(t.Context()) {
		t.Fatal("the node admits seats while below the published floor")
	}
	// AND IT KEEPS THE SEATS IT HOLDS: being behind is admission's concern
	// alone, since every record it lacks is on the log, and moving its seats
	// drops work in hand for a state that clears on its own. A replaying node
	// always has records pending (the floor is at most one past the log's
	// end), so a lag-derived term would get this case wrong.
	if ok, domain := e.SeatsServiceable(t.Context()); !ok {
		t.Fatalf("a node replaying records the log still holds shed its seats "+
			"(domain %q) — that is being behind, not being wrong", domain)
	}
	s.publishPositions(t.Context())
	if rejoinRequested() {
		t.Fatal("the heartbeat asked the fleet for a snapshot for a node whose " +
			"missing records are all still on the log — it halts its appliers to " +
			"fetch what it could simply replay")
	}
	// AND A WRITE AT ZERO IS REFUSED WITH THE SAME WORD: the floor theorem
	// holds only once the node has applied up to the floor, so the wired
	// fence refuses it as a wait, never as a snapshot it does not need.
	requireZeroRefused(t, e, "op-replaying", "node-replaying", statelog.ReasonBehind)

	// AND THE PURGE IT LICENSED LANDS: the next record this node needs is
	// gone, and only a snapshot can bring it back.
	if err := running.log.Purge(t.Context(), at.Seq+2); err != nil {
		t.Fatalf("purge: %v", err)
	}
	below := health()
	if below.Floor.State != statelog.FloorBelow {
		t.Fatalf("health reads the floor as %s with record %d purged and never "+
			"applied, want below", below.Floor.State, at.Seq+1)
	}
	if got := below.Refusal(time.Now()); got != statelog.RefuseBelowFloor {
		t.Fatalf("a node below the log refuses reads as %q, want %q", got,
			statelog.RefuseBelowFloor)
	}
	if e.StateLogHydrated(t.Context()) {
		t.Fatal("the node admits seats while below the log")
	}
	// A COPY WITH A HOLE IN IT GOES OUT OF SERVICE and the node keeps its
	// seats: their tracker calls go to a data node whose copy is sound (here
	// none, so refused as an estate nobody serves), and a peer would ask the
	// same data nodes. ONLY THE TRACKER'S, and the seat copy it is part of;
	// the knowledge base's keeps serving (ADR-0079).
	waitUntil(t, 5*time.Second, "the copy below the log to go out of service",
		func() bool {
			_, serves := e.local.For(t.Context(), worklet.Domain{}.Name())
			return !serves
		})
	if _, serves := e.local.For(t.Context(), doclet.Domain{}.Name()); !serves {
		t.Fatal("a tracker copy below its log took the knowledge base's copy out of service")
	}
	if _, serves := e.local.For(t.Context(), estate.SeatCopy); serves {
		t.Fatal("a tracker copy below its log left the seat copy in service")
	}
	if ok, reason := e.SeatsServiceable(t.Context()); !ok {
		t.Fatalf("the node shed its seats over a copy below the log (%s) — a "+
			"wrong copy goes out of service, and the seats stay", reason)
	}
	var unserved *estate.ErrUnserved
	if _, err := e.router.Work().Tasks(t.Context(), worklet.Query{}, time.Now()); !errors.As(err, &unserved) {
		t.Fatalf("a read of the only copy, below the log, answered %v — want it "+
			"refused as an estate nobody serves", err)
	}
	s.publishPositions(t.Context())
	if !rejoinRequested() {
		t.Fatalf("the heartbeat did not ask for a snapshot for a node whose next "+
			"record %d is gone", at.Seq+1)
	}
	requireZeroRefused(t, e, "op-below", "node-below", statelog.ReasonBelowFloor)
}

// requireZeroRefused publishes an eviction of a node nobody has ever evicted —
// a subject with no anchor, so the write reaches the expectation-zero fence —
// and requires the fence's refusal under want, with nothing appended.
func requireZeroRefused(t *testing.T, e *Engine, opID, nodeID string, want statelog.Reason) {
	t.Helper()
	running := e.core.Load().log.Domain(worklet.Domain{}.Name())
	_, before, err := running.log.Bounds(t.Context())
	if err != nil {
		t.Fatalf("read the log's end: %v", err)
	}
	_, err = e.native.Load().writer.EvictNode(t.Context(), opID, nodeID)
	var refusal *statelog.Unavailable
	if !errors.As(err, &refusal) || refusal.Reason != want {
		t.Fatalf("a write at an expectation of zero answered %v, want an "+
			"Unavailable naming %q", err, want)
	}
	if _, after, err := running.log.Bounds(t.Context()); err != nil || after != before {
		t.Fatalf("the log's last record is %d (err %v), want %d — a write the "+
			"fence refused was appended", after, err, before)
	}
}

// THE RECOVERY PATH DRAWS ITS LINE AT THE NEXT RECORD, on a real stream: the
// join's behind test, the running node's heartbeat that requests a rejoin, and
// the re-check after a transfer.
//
// Nothing else reports either side of the boundary: a node wrongly judged
// behind asks for a snapshot of a log it could read (halting its appliers when
// the heartbeat asks; on a lone node the ask returns in milliseconds, invisible
// to boot time), and one wrongly judged able to replay replays over a hole.
// So each question is put against what JetStream reports, not typed numbers:
// a stream a purge emptied says first = last+1, unlike a never-written
// stream's zero.
func TestTheRecoveryPathDrawsItsLineAtTheNextRecord(t *testing.T) {
	t.Parallel()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	SeedStore(t, &b)
	cfg, err := config.ParseCompany([]byte(nativeCleanupCompany))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	back, err := OpenBackends(t.Context(), &b, nil)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	t.Cleanup(func() { back.Close(context.Background()) })
	e, err := New(t.Context(), Options{Bootstrap: &b, Company: cfg, Backends: back})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	// The trim is the other thing that purges this log; stopped, every
	// purge below is this test's own.
	e.stopRetention()

	s := e.core.Load().log
	name := worklet.Domain{}.Name()
	spec := worklet.Domain{}.Stream()
	running := s.Domain(name)
	if running == nil {
		t.Fatal("the tracker domain is not running")
	}
	logs := map[string]*jetstream.DomainLog{}
	for _, domain := range registeredDomains() {
		r := s.Domain(domain.Name())
		if r == nil {
			t.Fatalf("%s is not running", domain.Name())
		}
		logs[domain.Name()] = r.log
	}
	behindNow := func() []string {
		t.Helper()
		need, err := s.replayable(t.Context(), logs)
		if err != nil {
			t.Fatalf("replayable: %v", err)
		}
		return need.behind
	}
	// THE HEARTBEAT IS WATCHED RATHER THAN OBEYED: a requested rejoin is
	// counted and does nothing, so no adoption races the assertions.
	// Installed while healthy, so no rejoin in flight holds the old one.
	var rejoins atomic.Int64
	s.rejoinMu.Lock()
	s.rejoin = func(context.Context) error { rejoins.Add(1); return nil }
	s.rejoinMu.Unlock()
	rejoinRequested := func() bool {
		s.rejoinMu.Lock()
		defer s.rejoinMu.Unlock()
		return s.rejoining || rejoins.Load() > 0
	}
	body, err := worklet.EncodeBarrier(statelog.Envelope{
		Kind:    statelog.BarrierKind,
		Subject: statelog.Subject{Kind: statelog.BarrierKind},
		Gen:     running.runner.Committed().Generation,
		Scope:   statelog.ScopeSet{Paths: []string{statelog.FrameworkScope}},
	})
	if err != nil {
		t.Fatalf("encode a barrier: %v", err)
	}
	appendBarrier := func() uint64 {
		t.Helper()
		seq, _, err := running.log.Append(t.Context(),
			spec.SubjectPrefix+"."+statelog.BarrierKind, "", nil, running.signer.Seal(body))
		if err != nil {
			t.Fatalf("append a barrier: %v", err)
		}
		return seq
	}
	purgeTo := func(upTo, wantLast uint64) {
		t.Helper()
		if err := running.log.Purge(t.Context(), upTo); err != nil {
			t.Fatalf("purge: %v", err)
		}
		first, last, err := running.log.Bounds(t.Context())
		if err != nil {
			t.Fatalf("bounds: %v", err)
		}
		if first != last+1 || last != wantLast {
			t.Fatalf("the purged log reports first %d and last %d, want %d and %d "+
				"— the case under test is a stream a purge emptied",
				first, last, wantLast+1, wantLast)
		}
	}

	// THE HEALTH READ, which decides whether the node keeps its seats, asks
	// of the higher of the published floor and the stream's first sequence.
	// With the trim stopped the floor cannot move; checked at or below the
	// next record, it leaves the stream's `first` alone to decide, the half
	// a published floor never exercises.
	floorOf := func(checkpoint uint64) statelog.FloorState {
		t.Helper()
		h, err := s.health(t.Context(), running, s.readFloors(t.Context()))
		if err != nil {
			t.Fatalf("health: %v", err)
		}
		if h.TrimFloor == nil {
			t.Fatal("the health read carries no published floor")
		}
		if *h.TrimFloor > checkpoint+1 {
			t.Fatalf("the published floor is %d with the trim stopped, want at "+
				"most %d — a floor past the next record would decide the case "+
				"on its own, and the stream's first sequence would go untested",
				*h.TrimFloor, checkpoint+1)
		}
		return h.Floor.State
	}

	// A FRESH NODE IS NOT BEHIND, whatever the stream's zero case is.
	if behind := behindNow(); len(behind) != 0 {
		t.Fatalf("a freshly booted node judged itself behind on %v — it has the "+
			"whole log ahead of it", behind)
	}

	// ONE RECORD, APPLIED, AND THEN PURGED: the log holds nothing and says
	// first = last+1, exactly the next record this node needs.
	applied := appendBarrier()
	waitUntil(t, 20*time.Second, "the node to apply the barrier", func() bool {
		return running.runner.Committed().Seq == applied
	})
	purgeTo(applied+1, applied)
	if behind := behindNow(); len(behind) != 0 {
		t.Fatalf("a node at %d against a log purged empty after it (first %d) "+
			"judged itself behind on %v — it applied every record that was removed",
			applied, applied+1, behind)
	}
	s.publishPositions(t.Context())
	if rejoinRequested() {
		t.Fatalf("the heartbeat requested a rejoin for a node at %d against a log "+
			"whose first record is %d — it applied every record that was removed, "+
			"and a rejoin halts its appliers to ask for nothing", applied, applied+1)
	}
	if state := floorOf(applied); state != statelog.FloorOK {
		t.Fatalf("the health read judged a node at %d against a log whose first "+
			"record is %d %s, want ok — it applied every record that was "+
			"removed, and a node read as below gives up its seats", applied,
			applied+1, state)
	}

	// AND ONE THIS NODE NEVER APPLIED, PURGED TOO: the next record it needs
	// is gone, and only a snapshot can bring it back.
	s.haltAppliers()
	missed := appendBarrier()
	if missed != applied+1 {
		t.Fatalf("the unapplied barrier landed at %d, want %d", missed, applied+1)
	}
	purgeTo(missed+1, missed)
	if behind := behindNow(); !slices.Equal(behind, []string{name}) {
		t.Fatalf("a node at %d against a log whose first record is %d judged "+
			"itself behind on %v, want exactly [%s] — record %d is gone and it "+
			"never applied it", applied, missed+1, behind, name, missed)
	}
	s.publishPositions(t.Context())
	if !rejoinRequested() {
		t.Fatalf("the heartbeat did not request a rejoin for a node at %d against "+
			"a log whose first record is %d — record %d is gone, and a running "+
			"node that does not notice serves over the hole", applied, missed+1, missed)
	}
	if state := floorOf(applied); state != statelog.FloorBelow {
		t.Fatalf("the health read judged a node at %d against a log whose first "+
			"record is %d %s, want below — record %d is gone, and a node read "+
			"as serving keeps seats it cannot answer for", applied, missed+1,
			state, missed)
	}

	// AND THE RE-CHECK AFTER A TRANSFER DRAWS THE SAME LINE: an artefact
	// through the last record removed leaves nothing missing, and one a
	// record short of it would be installed over a hole.
	artefactAt := func(seq uint64) statelog.Manifest {
		m := statelog.Manifest{Domains: map[string]statelog.DomainPosition{}}
		for _, domain := range registeredDomains() {
			m.Domains[domain.Name()] = statelog.DomainPosition{Stream: domain.Stream().Name}
		}
		m.Domains[name] = statelog.DomainPosition{Stream: spec.Name, Seq: seq}
		return m
	}
	if _, err := s.stillUsable(t.Context(), logs, artefactAt(missed)); err != nil {
		t.Fatalf("an artefact at %d against a log whose first record is %d was "+
			"refused: %v", missed, missed+1, err)
	}
	if _, err := s.stillUsable(t.Context(), logs, artefactAt(applied)); err == nil {
		t.Fatalf("an artefact at %d against a log whose first record is %d was "+
			"accepted — record %d is gone and it does not hold it",
			applied, missed+1, missed)
	}
}

// A NODE BELOW THE LOG IS NOT CLEARED TO PUBLISH AT ZERO, WHATEVER THE
// PUBLISHED FLOOR SAYS — the write fence as the engine wires it, on a real
// stream.
//
// The floor cannot see all the log has lost: one published at another
// generation reads as zero, as does one no trim wrote. The stream's first
// sequence is the second witness and the fence asks of the higher; on the
// floor alone, a node whose next record was purged publishes at an expectation
// of zero over history it never applied, the retry the floor theorem forbids.
func TestANodeBelowTheLogIsRefusedZeroWhateverThePublishedFloorSays(t *testing.T) {
	t.Parallel()
	e, _, running := trimmedTracker(t)
	s := e.core.Load().log
	writer := e.native.Load().writer
	if writer == nil {
		t.Fatal("the node runs no tracker writer")
	}

	// THE CONTROL: at the log, a write at zero goes through. Without it a
	// fence that refused everything would pass the case below.
	mustEvict(t, e, "a write at zero from a node at the log", "op-control", "node-control")

	// THE NODE MISSES A RECORD AND THE LOG LOSES IT: appliers halted, one
	// record appended past this node's checkpoint, and the log purged
	// through it — the next record this node needs is gone.
	s.haltAppliers()
	at := running.runner.Committed()
	missed := barrierOn(t, running)
	if missed != at.Seq+1 {
		t.Fatalf("the unapplied record landed at %d, want %d", missed, at.Seq+1)
	}
	if err := running.log.Purge(t.Context(), missed+1); err != nil {
		t.Fatalf("purge: %v", err)
	}

	// AND THE PUBLISHED FLOOR CANNOT SEE IT: the one this node's own trim
	// wrote at boot, before any of this, still clears the checkpoint.
	floor, err := s.trimFloor(t.Context(), running.domain, at.Generation)
	if err != nil {
		t.Fatalf("read the published floor: %v", err)
	}
	if !statelog.Replayable(at.Seq, floor) {
		t.Fatalf("the published floor %d already refuses checkpoint %d, so this "+
			"case would not show which bound the fence reads", floor, at.Seq)
	}

	_, err = writer.EvictNode(t.Context(), "op-below", "node-below")
	var refusal *statelog.Unavailable
	if !errors.As(err, &refusal) || refusal.Reason != statelog.ReasonBelowFloor {
		t.Fatalf("a node at %d against a log whose first record is %d wrote at "+
			"an expectation of zero (err %v), want a %s refusal — record %d is "+
			"gone and it never applied it", at.Seq, missed+1, err,
			statelog.ReasonBelowFloor, missed)
	}
	if _, last, err := running.log.Bounds(t.Context()); err != nil || last != missed {
		t.Fatalf("the log's last record is %d (err %v), want %d — an append "+
			"landed from a node the fence should have refused", last, err, missed)
	}
}

// A NODE BELOW THE TRIM FLOOR IS NOT READMITTED — through the node gate the
// readmission route calls, judged against the register, the published floors
// and the logs as the engine wires them, with nothing written to any log on a
// refusal.
//
// Each witness is exercised alone (the published floor, then the stream's
// first sequence with the floor at zero): the fence the node becomes subject
// to reads the higher, so a readmission judged on either alone clears a node
// that fence refuses. Every identity-claiming domain refuses on its own and is
// written on the readmission that succeeds; the compacted one is not judged.
func TestANodeBelowTheFloorIsNotReadmitted(t *testing.T) {
	t.Parallel()
	e, back, running := trimmedTracker(t)
	s := e.core.Load().log
	gate := e.core.Load().gate
	if gate == nil {
		t.Fatal("the node runs no node gate")
	}
	days := s.Domain(usageName)
	if days == nil {
		t.Fatal("the usage domain is not running")
	}
	// EVERY IDENTITY-CLAIMING LOG, the tracker's first: the gesture judges
	// and writes each.
	identity := identityLogs(t, s)
	if identity[0] != running || len(identity) < 9 {
		t.Fatalf("the identity-claiming logs are %v, want the tracker's first and "+
			"at least the knowledge base's, the identity estate's, the artifacts "+
			"log's, the artifact datastore's, the assistant's, chat's, the "+
			"executor log's and the code log's after it", logNames(identity))
	}
	others := identity[1:]

	const away = "node-away"
	if res, err := gate.Evict(t.Context(), GateRequest{
		Node: away, OpID: statelog.NewOpID(time.Now(), "evict"), By: gateOperator}); err != nil || !res.Complete() {
		t.Fatalf("evict %s: %v (%+v)", away, err, res)
	}
	at := running.runner.Committed()
	if at.Seq < 3 {
		t.Fatalf("this node is at %d, too near the start of the log for a floor "+
			"to pass anybody", at.Seq)
	}
	// THE ABSENT NODE'S LAST HEARTBEAT, from before the fleet moved on: the
	// tracker at trackerSeq, every other log it runs at its start.
	reportIn := func(generation uint32, trackerSeq uint64) {
		t.Helper()
		domains := map[string]coord.DomainPosition{
			running.domain.Name(): {Generation: generation, Seq: trackerSeq,
				AppliedThrough: trackerSeq, StreamCreatedAt: running.runner.KeyedTo()},
			days.domain.Name(): {Generation: days.runner.Committed().Generation + 1, // Its own number of it.
				StreamCreatedAt: days.runner.KeyedTo()},
		}
		for _, r := range others {
			domains[r.domain.Name()] = coord.DomainPosition{
				Generation: r.runner.Committed().Generation, StreamCreatedAt: r.runner.KeyedTo()}
		}
		if err := back.Fleet.PutPositions(t.Context(), coord.NodePositions{
			NodeID: away, At: time.Now().UTC(), Domains: domains,
		}); err != nil {
			t.Fatalf("publish %s's position: %v", away, err)
		}
	}
	report := func(trackerSeq uint64) {
		t.Helper()
		reportIn(at.Generation, trackerSeq)
	}
	floor := func(r *runningLog, f uint64) {
		t.Helper()
		if err := coordtest.SetFloor(t.Context(), back.Fleet, coord.TrimFloor{
			Domain: r.domain.Name(), Generation: r.runner.Committed().Generation,
			TrimTo: f, Floor: f, At: time.Now().UTC(), By: "peer",
			RemovedFrom: r.runner.StreamCreatedAt(),
		}); err != nil {
			t.Fatalf("publish %s's floor: %v", r.domain.Name(), err)
		}
	}
	// EVERY LOG'S END, because a refusal writes nothing to ANY.
	end := func() []uint64 {
		t.Helper()
		out := make([]uint64, len(identity))
		for i, r := range identity {
			_, last, err := r.log.Bounds(t.Context())
			if err != nil {
				t.Fatalf("read %s's end: %v", r.domain.Name(), err)
			}
			out[i] = last
		}
		return out
	}
	// WHO HAS ALL OF THE COMPANY'S DATA goes by the same witnesses, log by log ([stateLog.Holders]): the compacted one is judged there too, by
	// what it still holds alone, since each node numbers it by itself. unread is the one that nobody could judge.
	holds := func(lacks, unread string) {
		t.Helper()
		rows, _, err := back.Fleet.ReadablePositions(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		judged := map[string]bool{}
		for _, on := range s.Holders(t.Context(), rows) {
			judged[on.log] = true
			if has := on.nodes[away]; has != (on.log != lacks && on.log != unread) || (on.unread != nil) != (on.log == unread) {
				t.Errorf("%s has all of %s: %v (%v), want what it lacks to be in %q and what nobody can judge %q", away, on.log, has, on.unread, lacks, unread)
			}
		}
		if len(judged) != len(registeredDomains()) || !judged[usageName] {
			t.Errorf("only %v are judged, want every log", judged)
		}
	}
	readmit := GateRequest{Node: away, OpID: statelog.NewOpID(time.Now(), "readmit"), By: gateOperator}
	refusedIn := func(domain string, seq, floorWant, firstWant uint64) {
		t.Helper()
		before := end()
		_, err := gate.Readmit(t.Context(), readmit)
		var refusal *statelog.ReadmissionRefusal
		if !errors.As(err, &refusal) {
			t.Fatalf("readmitting %s answered %v, want a refusal naming %s", away,
				err, domain)
		}
		if refusal.Domain != domain || refusal.Seq != seq ||
			refusal.Bound.Floor != floorWant || refusal.Bound.First != firstWant {
			t.Fatalf("refused in %s at %d against floor %d / first %d, want %s at %d "+
				"against %d / %d", refusal.Domain, refusal.Seq, refusal.Bound.Floor,
				refusal.Bound.First, domain, seq, floorWant, firstWant)
		}
		if last := end(); !slices.Equal(last, before) {
			t.Fatalf("the logs moved from %v to %v on a refused readmission", before, last)
		}
	}

	// THE PUBLISHED FLOOR HAS PASSED IT — and the usage log's is further
	// still, which refuses nothing: a compacted domain forms no expectation
	// of zero, so a node behind in it is a coverage figure.
	report(1)
	floor(running, at.Seq)
	floor(days, 1_000_000)
	refusedIn(running.domain.Name(), 1, at.Seq, 1)
	holds(running.domain.Name(), "")

	// THE STREAM HAS LOST WHAT IT NEEDS while the published floor says
	// nothing — a floor at zero is what a floor from another generation
	// reads as.
	floor(running, 0)
	if err := running.log.Purge(t.Context(), at.Seq); err != nil {
		t.Fatalf("purge: %v", err)
	}
	refusedIn(running.domain.Name(), 1, 0, at.Seq)
	holds(running.domain.Name(), "")

	// CAUGHT UP ON THE TRACKER, BEHIND ON ANOTHER LOG — each in turn: a node
	// is a replica of every log it runs or of none.
	report(at.Seq - 1)
	for _, r := range others {
		floor(r, 5)
		refusedIn(r.domain.Name(), 0, 5, logFirstOf(t, r))
		holds(r.domain.Name(), "")
		floor(r, 0)
	}

	// A GENERATION THAT THE LOG LOST: the absent node last ran the tracker at a
	// later one, of which the log holds no record though no trim took any. The
	// refusal names the flag, writing nothing, and nobody can say whether that
	// node holds all of the log. Mutation: take it for one that this node has
	// still to apply.
	//
	// NO HEARTBEAT OF THIS NODE'S JUDGES THAT ROW: it counts an evicted node whose
	// row has moved on since, and would stop applying the log until it rejoined.
	holdHeartbeat(t, s)
	reportIn(at.Generation+1, 1)
	holds("", running.domain.Name())
	before := end()
	_, lostErr := gate.Readmit(t.Context(), readmit)
	if lost, is := errors.AsType[*statelog.ReadmissionRefusal](lostErr); !is || !lost.Lost() || !lost.Forceable() ||
		lost.Domain != running.domain.Name() {
		t.Fatalf("readmitting %s in a generation the log lost answered %v, want it refused on %s, with the flag",
			away, lostErr, running.domain.Name())
	}
	if last := end(); !slices.Equal(last, before) {
		t.Fatalf("the logs moved from %v to %v on an unjudged readmission", before, last)
	}
	report(at.Seq - 1)
	holds("", "")
	// WHERE THE BROKER GIVES NO ANSWER nobody can say who has all of a log, which is no word that none has.
	ended, stop := context.WithCancel(t.Context())
	stop()
	for _, on := range s.Holders(ended, []coord.NodePositions{{NodeID: away}}) {
		if on.unread == nil {
			t.Errorf("with no answer %s is read, and has %v", on.log, on.nodes)
		}
	}

	// AND ONCE IT HOLDS EVERYTHING THAT MAY BE GONE, IT IS TAKEN BACK — on
	// every log.
	res, err := gate.Readmit(t.Context(), readmit)
	if err != nil {
		t.Fatalf("a node one record short of every floor was refused: %v", err)
	}
	if len(res.Domains) != len(identity) {
		t.Fatalf("the readmission answered for %d log(s), want every "+
			"identity-claiming one (%d)", len(res.Domains), len(identity))
	}
	for _, d := range res.Domains {
		requireGate(t, s, "the readmission", d)
	}
	for _, r := range identity {
		lister, ok := r.domain.(evictionLister)
		if !ok {
			t.Fatalf("%s claims identity and cannot list its evictions", r.domain.Name())
		}
		rows, err := lister.Evictions(t.Context(), back.Store.Replicated().Reader())
		if err != nil {
			t.Fatalf("read %s's evictions: %v", r.domain.Name(), err)
		}
		if len(rows) != 1 || rows[0].NodeID != away || !rows[0].Back {
			t.Fatalf("%s's evictions = %+v, want %s readmitted", r.domain.Name(), rows, away)
		}
	}

	// A FLOOR OF A LATER GENERATION THAN ANY ON THE LOG, whose record the trim took, says the same as
	// the row of a node that stands there. Mutation: take it for a read that failed.
	if err := coordtest.SetFloor(t.Context(), back.Fleet, coord.TrimFloor{Domain: running.domain.Name(),
		Generation: at.Generation + 1, TrimTo: 1, Floor: 1, At: time.Now().UTC(), By: "peer",
		RemovedFrom: running.runner.StreamCreatedAt()}); err != nil {
		t.Fatal(err)
	}
	// ALSO WHERE THE NODE'S OWN ROW STANDS THERE: the trim took the record, so no restore did. Mutation: call it lost.
	var unjudged *ReadmissionUnjudged
	for _, generation := range []uint32{at.Generation, at.Generation + 1} {
		reportIn(generation, 1)
		if _, err := s.Readmissible(t.Context(), away, true); !errors.As(err, &unjudged) || !unjudged.Behind ||
			!errors.Is(err, statelog.ErrFloorAhead) {
			t.Fatalf("beside a floor of generation %d a readmission from %d is %v, want it unjudged as behind", at.Generation+1, generation, err)
		}
	}

	// AND WHERE NOBODY CAN SAY WHAT A TRIM TOOK. Mutation: drop the mapping in permitsReadmission.
	register := []coord.NodePositions{{NodeID: away, Domains: map[string]coord.DomainPosition{"tracker": {Generation: 3, Seq: 1}}}}
	_, err = permitsReadmission(away, register, nil, []statelog.ReadmissionBound{{Domain: "tracker", Generation: 2, First: 50}}, nil, true)
	if !errors.As(err, &unjudged) || !unjudged.Behind || unjudged.Log != "tracker" {
		t.Fatalf("a readmission from a generation that this node knows nothing of is %v, want it unjudged as behind", err)
	}
}

// A READMISSION READS THE REGISTER BEFORE THE LOGS AND THEIR FLOORS, AND THAT IS NO MATTER OF TASTE: whoever goes into a later
// generation after its row was read still shows on the log. The other way round the logs as read know nothing of it, its row alone
// stops nothing, and the readmission is permitted over what it wrote. Here the trim of a later generation publishes its floor in
// between, which leaves the readmission to a node that knows that generation.
//
// Mutation: read the logs and floors first.
func TestAReadmissionReadsTheRegisterBeforeTheLogs(t *testing.T) {
	t.Parallel()
	n := openRejoinNode(t)
	n.back.Fleet = readBetween{n.back.Fleet}
	e := n.start(t)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	e.stopRetention() // whose own floor would replace this one
	s := e.core.Load().log
	const away = "node-away"
	row := coord.NodePositions{NodeID: away, At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{}}
	for _, on := range identityLogs(t, s) {
		at := on.runner.Committed()
		row.Domains[on.domain.Name()] = coord.DomainPosition{Generation: at.Generation, Seq: at.Seq}
	}
	if err := n.back.Fleet.PutPositions(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Readmissible(t.Context(), away, false); err != nil {
		t.Fatalf("a node that had read every log to its end isn't readmitted: %v", err)
	}
	on := s.Domain(worklet.Domain{}.Name())
	later := func(of time.Time) {
		if err := coordtest.SetFloor(t.Context(), n.back.Fleet, coord.TrimFloor{Domain: on.domain.Name(),
			Generation: on.runner.Committed().Generation + 1, TrimTo: 1, Floor: 1, At: time.Now().UTC(), By: "peer", RemovedFrom: of}); err != nil {
			t.Error(err)
		}
	}
	// OF A LOG THAT WAS DELETED IT SAYS NOTHING HERE. Mutation: take any stream's for this one's, as a floor or as the trim's word.
	later(on.runner.StreamCreatedAt().Add(-time.Hour))
	if _, err := s.Readmissible(t.Context(), away, false); err != nil {
		t.Fatalf("beside a floor of a later generation of a log that was deleted: %v, want it readmitted", err)
	}
	// NOR DOES IT HIDE A LOSS: whoever reports a later generation of THIS log was in one that a restore took, and the flag takes it back.
	const lost = "node-lost"
	ahead := coord.NodePositions{NodeID: lost, At: time.Now().UTC(), Domains: maps.Clone(row.Domains)}
	at := on.runner.Committed()
	ahead.Domains[on.domain.Name()] = coord.DomainPosition{Generation: at.Generation + 1, Seq: at.Seq, StreamCreatedAt: on.runner.StreamCreatedAt()}
	if err := n.back.Fleet.PutPositions(t.Context(), ahead); err != nil {
		t.Fatal(err)
	}
	if past, err := s.Readmissible(t.Context(), lost, true); err != nil || len(past) != 1 || !past[0].Lost() {
		t.Fatalf("beside that floor, a node of a generation that a restore took is judged %+v (%v), want the flag to take it back", past, err)
	}
	_, err := s.Readmissible(onRead(t.Context(), func() { later(on.runner.StreamCreatedAt()) }), away, false)
	var unjudged *ReadmissionUnjudged
	if !errors.As(err, &unjudged) || !unjudged.Behind || !errors.Is(err, statelog.ErrFloorAhead) {
		t.Fatalf("beside a floor that a later generation published once the register was read: %v, want it unjudged as behind", err)
	}
}

// A LOG WHOSE EVICTIONS CAN'T BE READ IS NAMED by a reanchor's answer: that the node counts on it isn't known, and an answer without it
// says that it does.
//
// Mutation: leave out what can't be read.
func TestALogWhoseEvictionsCantBeReadIsNamedAsThat(t *testing.T) {
	t.Parallel()
	e, _, _ := trimmedTracker(t)
	s := e.core.Load().log
	if still := s.stillEvicted(t.Context()); still != nil {
		t.Fatalf("a node that nobody evicted is told %+v", still)
	}
	dead, cancel := context.WithCancel(t.Context())
	cancel()
	want := logNames(identityLogs(t, s))
	still := s.stillEvicted(dead)
	if still == nil || len(still.Logs) > 0 || !slices.Equal(slices.Sorted(slices.Values(still.Unread)), slices.Sorted(slices.Values(want))) {
		t.Fatalf("where nothing can be read the answer names %+v, want %q as unread", still, want)
	}
}

// logNames is each running log's domain name, for a message.
func logNames(logs []*runningLog) []string {
	out := make([]string, 0, len(logs))
	for _, r := range logs {
		out = append(out, r.domain.Name())
	}
	return out
}

// logFirstOf is a domain log's own first surviving sequence.
func logFirstOf(t *testing.T, r *runningLog) uint64 {
	t.Helper()
	first, _, err := r.log.Bounds(t.Context())
	if err != nil {
		t.Fatalf("read %s's bounds: %v", r.domain.Name(), err)
	}
	return first
}

// A WRITE FENCE READS THE PUBLISHED FLOOR AT THE GENERATION IT NAMES, for the
// domain it was built for, and at nothing else.
//
// [stateLog.floorOf] is the one line between the generation the fence's
// snapshot read and the register. Read a generation up, the fence's own floor
// reads as zero and the published-floor witness drops out of both fences; a
// generation down, every current floor refuses; bound to anything but its
// argument, it answers for another sequence space. One floor asked about at
// three generations tells each apart.
func TestAWriteFenceReadsTheFloorAtTheGenerationItNames(t *testing.T) {
	t.Parallel()
	fleet := coordmem.NewFleet()
	s := &stateLog{fleet: fleet}
	const generation = 4
	if err := coordtest.SetFloor(t.Context(), fleet, coord.TrimFloor{
		Domain: worklet.Domain{}.Name(), Generation: generation, TrimTo: 700,
		Floor: 700, At: time.Now().UTC(), By: "peer",
	}); err != nil {
		t.Fatalf("publish a floor: %v", err)
	}
	read := s.floorOf(worklet.Domain{})

	if got, err := read(t.Context(), generation); err != nil || got != 700 {
		t.Fatalf("the floor at the generation it was published at reads %d (err "+
			"%v), want 700", got, err)
	}
	if got, err := read(t.Context(), generation+1); err != nil || got != 0 {
		t.Fatalf("a floor from the generation before reads %d (err %v), want 0 — "+
			"it names a dead number space", got, err)
	}
	if got, err := read(t.Context(), generation-1); err == nil {
		t.Fatalf("a floor from the generation ahead reads %d, want a refusal — "+
			"the cursor is the one on the dead number space", got)
	}
	if got, err := s.floorOf(doclet.Domain{})(t.Context(), generation); err != nil || got != 0 {
		t.Fatalf("the pages fence reads the tracker's floor as %d (err %v), want 0",
			got, err)
	}
}

// A FLOOR FROM THE GENERATION AHEAD COUNTS ON A LOG EACH NODE RE-ANCHORS FOR
// ITSELF, for every reader, since its generations are one stream's; on every other
// log it is a dead number space against a live one, and refuses. A floor from the
// generation before licenses nothing on either.
func TestAFloorIsReadAcrossTheGenerationsOfOneStream(t *testing.T) {
	t.Parallel()
	const generation = 4
	read := publishedFloors{domains: map[string]domainFloor{}, at: time.Now()}
	for _, domain := range registeredDomains() {
		read.domains[domain.Name()] = domainFloor{found: true,
			row: coord.TrimFloor{Domain: domain.Name(), Generation: generation, Floor: 700}}
	}
	for _, domain := range registeredDomains() {
		if got, err := read.floor(domain, generation, time.Time{}); err != nil || got != 700 {
			t.Errorf("%s's floor at its own generation reads %d, %v, want 700", domain.Name(), got, err)
		}
		if got, err := read.floor(domain, generation+1, time.Time{}); err != nil || got != 0 {
			t.Errorf("%s's floor from the generation before reads %d, %v, want 0", domain.Name(), got, err)
		}
		got, err := read.floor(domain, generation-1, time.Time{})
		if domain.ClaimsIdentity() && err == nil {
			t.Errorf("%s's floor from the generation ahead reads %d, want a refusal", domain.Name(), got)
		}
		if !domain.ClaimsIdentity() && (err != nil || got != 700) {
			t.Errorf("%s's floor from the generation ahead reads %d, %v, want 700", domain.Name(), got, err)
		}
	}
}

// AN ARTEFACT IS HELD AGAINST EVERY LOG BY THE RECORD AT ITS CHECKPOINT: past the end of
// a log each node follows from its own rows it is placed below the first record written
// since, and where another log holds another record there it is refused. Before the
// transfer a log or a floor that does not answer refuses nothing; after it, it does. A floor
// above the artefact's generation answered, and refuses before a byte is transferred.
//
// PAST THE END OF ANOTHER LOG IT IS REFUSED TOO: the node would hold records the log doesn't,
// and apply none that is written up to there. A donor holds its own artefact to the same.
//
// Mutations: file that floor under what could not be read; take an artefact past the end for one
// nothing can be compared with; have a donor go by a log that doesn't answer, or by the usage log.
func TestAnArtefactIsHeldAgainstEveryLogByTheRecordAtItsCheckpoint(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	s := e.core.Load().log
	quietHeartbeat(s)
	// Its own trim publishes every log's floor at its start, over the one below.
	quietRetention(t, e)
	publishTurns(t, s.Domain(usageName), e.id, "2026-01-01", 1)
	mustApply(t, e, "a record on the tracker's log", func() (worklet.WriteResult, error) {
		return e.native.Load().writer.EvictNode(t.Context(), statelog.NewOpID(time.Now(), "evict"), "node-gone")
	})
	artefact := statelog.Manifest{Domains: map[string]statelog.DomainPosition{}}
	for _, domain := range registeredDomains() {
		cp, _, err := statelog.CheckpointOf(t.Context(), s.estate().Reader(), domain.Stream().Name)
		if err != nil {
			t.Fatalf("read %s's checkpoint: %v", domain.Name(), err)
		}
		artefact.Domains[domain.Name()] = statelog.DomainPosition{Stream: domain.Stream().Name, Seq: cp.At.Seq,
			Generation: cp.At.Generation, StreamCreatedAt: cp.KeyedTo, CheckpointStoredAt: cp.StoredAt, NewestStoredAt: cp.NewestAt}
	}
	if places, err := s.stillUsable(t.Context(), s.openLogs(), artefact); err != nil || len(places) != 0 {
		t.Fatalf("the control, an artefact of this node's own positions, answers %+v, %v", places, err)
	}
	moved := func(name string, move func(*statelog.DomainPosition)) statelog.Manifest {
		m := statelog.Manifest{Domains: maps.Clone(artefact.Domains)}
		at := m.Domains[name]
		move(&at)
		m.Domains[name] = at
		return m
	}

	stats, err := s.Domain(usageName).log.Stats(t.Context())
	if err != nil {
		t.Fatalf("read the usage log: %v", err)
	}
	past := moved(usageName, func(at *statelog.DomainPosition) { at.Seq = stats.LastSeq + 1_000 })
	places, err := s.stillUsable(t.Context(), s.openLogs(), past)
	if at := places[usageName].At; err != nil || at.Seq != stats.LastSeq || at.Generation != 1 {
		t.Errorf("an artefact past the usage log, which ends at %d, is placed at %s, %v, want its end in "+
			"generation 1", stats.LastSeq, at, err)
	}

	tracker := worklet.Domain{}.Name()
	if artefact.Domains[tracker].Seq == 0 {
		t.Fatal("the node's tracker checkpoint is at zero, so no record stands at it")
	}
	other := moved(tracker, func(at *statelog.DomainPosition) {
		at.CheckpointStoredAt = at.CheckpointStoredAt.Add(-time.Hour)
	})
	for name, weigh := range map[string]func(context.Context, map[string]*jetstream.DomainLog,
		statelog.Manifest) (map[string]statelog.Placement, error){"before": s.weighOffer, "after": s.stillUsable} {
		if _, err := weigh(t.Context(), s.openLogs(), other); err == nil || !strings.Contains(err.Error(), "another record") {
			t.Errorf("%s the transfer, an artefact of another history of the tracker answers %v, want a refusal", name, err)
		}
	}

	if stats, err = s.Domain(tracker).log.Stats(t.Context()); err != nil {
		t.Fatalf("read the tracker's log: %v", err)
	}
	beyond := moved(tracker, func(at *statelog.DomainPosition) { at.Seq = stats.LastSeq + 1 })
	for name, weigh := range map[string]func(context.Context, map[string]*jetstream.DomainLog,
		statelog.Manifest) (map[string]statelog.Placement, error){"before": s.weighOffer, "after": s.stillUsable} {
		if _, err := weigh(t.Context(), s.openLogs(), beyond); err == nil || !strings.Contains(err.Error(), "log ends at") {
			t.Errorf("%s the transfer, an artefact past the end of the tracker's log answers %v, want a refusal", name, err)
		}
	}

	unanswered, cancel := context.WithCancel(t.Context())
	cancel()
	for name, c := range map[string]struct {
		ctx  context.Context
		m    statelog.Manifest
		left bool
	}{
		"its own positions":                  {t.Context(), artefact, false},
		"past the end of the tracker's log":  {t.Context(), beyond, true},
		"another record on it":               {t.Context(), other, true},
		"past the end of the usage log":      {t.Context(), past, false},
		"past the end of one that is silent": {unanswered, beyond, false},
	} {
		if left := s.leftByItsLog(c.ctx, c.m); slices.Equal(left, []string{tracker}) != c.left || !c.left && len(left) != 0 {
			t.Errorf("%s: a donor takes its artefact for one that %v went on without, want the tracker's log: %v", name, left, c.left)
		}
	}
	theDonorAsksForAnother(t, e, artefact, beyond)
	if _, err := s.weighOffer(unanswered, s.openLogs(), artefact); err != nil {
		t.Errorf("before the transfer, logs that do not answer refuse the offer: %v", err)
	}
	if _, err := s.stillUsable(unanswered, s.openLogs(), artefact); err == nil {
		t.Error("after the transfer, logs that do not answer let the artefact in")
	}

	at := artefact.Domains[tracker]
	if err := coordtest.SetFloor(t.Context(), s.fleet, coord.TrimFloor{Domain: tracker, Generation: at.Generation + 1,
		TrimTo: 1, Floor: 1, RemovedFrom: at.StreamCreatedAt, At: time.Now().UTC(), By: "node-gone"}); err != nil {
		t.Fatalf("publish the floor an evicted peer left: %v", err)
	}
	unread := &stateLog{nodeID: s.nodeID, fleet: &oneFloorUnread{fleetRegister: s.fleet, domain: tracker}}
	if _, err := unread.weighOffer(t.Context(), s.openLogs(), artefact); err != nil {
		t.Errorf("before the transfer, a floor that does not answer refuses the offer: %v", err)
	}
	if _, err := unread.stillUsable(t.Context(), s.openLogs(), artefact); err == nil {
		t.Error("after the transfer, a floor that does not answer lets the artefact in")
	}
	for name, weigh := range map[string]func(context.Context, map[string]*jetstream.DomainLog,
		statelog.Manifest) (map[string]statelog.Placement, error){"before": s.weighOffer, "after": s.stillUsable} {
		if _, err := weigh(t.Context(), s.openLogs(), artefact); err == nil || !strings.Contains(err.Error(), "re-anchor "+at.Stream) {
			t.Errorf("%s the transfer, a floor above the artefact's generation answers %v, want a refusal", name, err)
		}
	}
}

// theDonorAsksForAnother holds what the engine makes of an artefact its log left: the donor asks its loop for another, or a
// joiner waits until the old one is stale; the loop takes that one in place of keeping the old for its interval; and the
// log says it once however often it is asked. good is an artefact every log goes on from.
//
// Mutations: decline without asking for another; don't tell the snapshotter; say it at every ask, or never again.
func theDonorAsksForAnother(t *testing.T, e *Engine, good, left statelog.Manifest) {
	t.Helper()
	s := e.core.Load().log
	// ITS OWN LOOP TAKES THE ASK off this node's channel, so the donor is one with another.
	aside := &stateLog{nodeID: s.nodeID, fleet: s.fleet, logs: s.logs, snapshotNudge: make(chan struct{}, 1)}
	donor := aside.donorDeps(t.TempDir(), nil)
	if by := donor.Left(t.Context(), good); len(by) != 0 || len(aside.snapshotNudge) != 0 {
		t.Errorf("a good artefact is left by %v, and another was asked for %d time(s)", by, len(aside.snapshotNudge))
	}
	if by := donor.Left(t.Context(), left); len(by) != 1 || len(aside.snapshotNudge) != 1 {
		t.Errorf("an artefact its log left is left by %v, and another was asked for %d time(s), want both once", by, len(aside.snapshotNudge))
	}

	if err := s.fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-joining", At: time.Now().UTC(),
		Domains: map[string]coord.DomainPosition{worklet.Domain{}.Name(): {Seq: 1}}}); err != nil {
		t.Fatalf("have another node counted, or no snapshot is taken at all: %v", err)
	}
	for name, c := range map[string]struct {
		newest statelog.Manifest
		taken  bool
	}{"one its logs go on from": {good, false}, "one its log left": {left, true}} {
		dir := t.TempDir()
		c.newest.TakenAt = time.Now().UTC()
		writeTestSnapshot(t, dir, c.newest)
		snap, err := e.snapshotterOf(s, dir, 24*time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		waitUntil(t, 30*time.Second, "every log to be read to its end", func() bool {
			_, err = snap.Take(t.Context())
			why, _ := statelog.Skipped(err)
			return why != statelog.SkipUnhydrated && why != statelog.SkipLagging
		})
		if why, _ := statelog.Skipped(err); (why == statelog.SkipRecent) == c.taken || c.taken && err != nil {
			t.Errorf("with %s as the newest the loop answers %v, want another taken: %v", name, err, c.taken)
		}
	}

	var said leftLogs
	for i, c := range []struct {
		standing statelog.CopyStanding
		news     bool
	}{{statelog.CopyPastEnd, true}, {statelog.CopyPastEnd, false}, {statelog.CopyDiverged, true}, {statelog.CopyFollows, false},
		{statelog.CopyDiverged, true}} {
		if got := said.news("tracker", left, c.standing); got != c.news {
			t.Errorf("answer %d, that the snapshot stands %q, is news: %v, want %v", i, c.standing, got, c.news)
		}
	}
}

// THE WRITE FENCES AS THE ENGINE WIRES THEM REFUSE ON THE PUBLISHED FLOOR
// ALONE, in every identity-claiming domain, while the log still holds
// everything: the trim publishes the floor before its purge, so until then it
// is the only witness. Each domain's fence reaches it through its own wiring,
// so each is asked with a floor one past its next record (refused) and AT it
// (cleared), the boundary [statelog.Replayable] draws.
//
// The domains are read off the running set, so a new identity-claiming log
// with no zero write here fails the case: a fence bound to ANOTHER log's floor
// reads the wrong sequence space, and nothing else catches it.
func TestTheWiredWriteFencesRefuseOnThePublishedFloorAlone(t *testing.T) {
	t.Parallel()
	e, back, _ := trimmedTracker(t)
	n, c := e.native.Load(), e.core.Load()
	s := c.log
	if n.writer == nil || n.pages == nil || n.chat == nil || c.iamWriter == nil ||
		c.artifactsWriter == nil || c.artifactDataWriter == nil || c.assistantWriter == nil ||
		c.executorWriter == nil || c.accessWriter == nil || c.atlasWriter == nil ||
		c.advisorWriter == nil {
		t.Fatal("the node runs no tracker writer, page store, chat store, identity " +
			"writer, artifacts writer, datastore writer, assistant writer, executor writer, " +
			"access writer, atlas writer or advisor writer")
	}
	// THE HEARTBEAT IS WATCHED RATHER THAN OBEYED: a node below a published
	// floor may ask for a snapshot, and an adoption would race the writes.
	s.rejoinMu.Lock()
	s.rejoin = func(context.Context) error { return nil }
	s.rejoinMu.Unlock()

	// zero is, per domain, a write on a subject nobody has written, which
	// is a write at an expectation of zero.
	zero := map[string]func(ctx context.Context, key string) error{
		worklet.Domain{}.Name(): func(ctx context.Context, key string) error {
			_, err := n.writer.EvictNode(ctx, "op-"+key, "node-"+key)
			return err
		},
		doclet.Domain{}.Name(): func(ctx context.Context, key string) error {
			_, _, err := n.pages.EnsureContainer(ctx, testActivation, key, key, "")
			return err
		},
		iamdomain.Domain{}.Name(): func(ctx context.Context, key string) error {
			_, err := c.iamWriter.EvictNode(ctx,
				statelog.NewOpID(time.Now(), "op-"+key), "node-"+key)
			return err
		},
		// A ROOM'S NAME IS ITS ADDRESS, so a create on a name nobody holds
		// arbitrates on a subject nobody has written.
		chatlet.Domain{}.Name(): func(ctx context.Context, key string) error {
			_, err := n.chat.CreateChannel(ctx,
				chatlet.Actor{Handle: "ceo", Kind: chatlet.AuthorAgent, WrittenFor: types.ForTurn(nil)},
				chatlet.NewChannel{Name: "floor-" + strings.ToLower(key), Kind: chatlet.KindPublic})
			return err
		},
		// AN EVICTION OF A NODE NOBODY HAS EVICTED is a write on its own
		// subject, which nobody has written, on each of the artifacts logs.
		artifactsdomain.Domain{}.Name(): func(ctx context.Context, key string) error {
			_, err := c.artifactsWriter.EvictNode(ctx, iam.ActorFor(gateOperator),
				statelog.NewOpID(time.Now(), "op-"+key), "node-"+key)
			return err
		},
		artifactdata.Domain{}.Name(): func(ctx context.Context, key string) error {
			_, err := c.artifactDataWriter.EvictNode(ctx, iam.ActorFor(gateOperator),
				statelog.NewOpID(time.Now(), "op-"+key), "node-"+key)
			return err
		},
		// AN EVICTION ON THE CODE LOG'S OWN GATE SUBJECT, through a store
		// over the running log's publisher: the native runtime builds none
		// for a company hosting no repositories, yet the code log always runs.
		gitlet.Domain{}.Name(): func(ctx context.Context, key string) error {
			store, err := gitlet.NewStore(gitlet.StoreOptions{
				Publisher: s.Domain(gitlet.Domain{}.Name()).publisher,
				DB:        s.estate().Reader(), NodeID: c.nodeID,
			})
			if err != nil {
				return err
			}
			_, err = store.EvictNode(ctx,
				gitlet.Actor{ID: "ops-1", Kind: gitlet.ActorOperator, OperatorID: "ops-1"},
				statelog.NewOpID(time.Now(), "op-"+key), "node-"+key)
			return err
		},
		// A CONVERSATION NOBODY HAS STARTED is a subject nobody has written,
		// so a person starting one through the writer the dashboard's
		// assistant records with is a write at zero.
		assistantdomain.Domain{}.Name(): func(ctx context.Context, key string) error {
			_, err := createConversation(ctx, c.assistantWriter, key)
			return err
		},
		// A CONVERSATION NO TURN HAS ENDED IN is a subject nobody has
		// written, so a turn's end recorded on it is a write at zero.
		executordomain.Domain{}.Name(): func(ctx context.Context, key string) error {
			_, err := c.executorWriter.End(ctx, executordomain.Call{
				By:   iam.Actor{Name: "executor", Kind: iam.ActorSystem},
				OpID: statelog.NewOpID(time.Now(), "op-"+strings.ToLower(key)),
			}, executordomain.NewEnd{
				Handle: "ceo", Turn: statelog.NewOpID(time.Now(), ""),
				ConversationKey: "chat:floor-" + key,
				Ending:          executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted},
			})
			return err
		},
		// A TURN NOBODY HAS TOLD ANYTHING is a subject nobody has written,
		// so its baseline is a write at zero.
		accessdomain.Domain{}.Name(): func(ctx context.Context, key string) error {
			_, err := c.accessWriter.Tell(ctx, accessdomain.Call{
				By:   iam.Actor{Name: "engine", Kind: iam.ActorSystem},
				OpID: statelog.NewOpID(time.Now(), "op-"+strings.ToLower(key)),
			}, accessdomain.NewTold{
				Handle: "ceo", Turn: uuid.NewSHA1(uuid.NameSpaceOID, []byte("floor-"+key)).String(),
				Digest: "sha256:" + strings.Repeat("0", 64), Snapshot: json.RawMessage(`{"v":1}`),
				Baseline: true,
			})
			return err
		},
		// AN ENTRY NOBODY HAS RECORDED ANYTHING ABOUT is a subject nobody has
		// written, so a person's first claim on it is a write at zero.
		atlasdomain.Domain{}.Name(): func(ctx context.Context, key string) error {
			claim, err := atlas.Exists(atlas.MustRef(atlas.KindService, "floor-"+atlasdomain.Digest(key)[:12]),
				atlas.PersonSource("ceo"), time.Now())
			if err != nil {
				return err
			}
			_, err = c.atlasWriter.Record(ctx, atlasdomain.Call{
				By:   iam.Actor{Name: "ceo", Kind: iam.ActorHuman},
				OpID: statelog.NewOpID(time.Now(), "op-"+strings.ToLower(key)),
			}, claim, atlasdomain.NoIfMatch)
			return err
		},
		// A FINDING KEY NOBODY HAS RECORDED is a subject nobody has written,
		// so the duty's first episode of it is a write at zero.
		advisordomain.Domain{}.Name(): func(ctx context.Context, key string) error {
			_, err := c.advisorWriter.Open(ctx, advisordomain.Call{
				By:   iam.Actor{Name: "engine", Kind: iam.ActorSystem},
				OpID: statelog.NewOpID(time.Now(), "op-"+strings.ToLower(key)),
			}, advisorOpening("floor.check:"+strings.ToLower(key)), advisordomain.IfNoRecord)
			return err
		},
		// AN EVICTION OF A NODE NOBODY HAS EVICTED: every email is decided on one
		// subject, which somebody writes once.
		emaildomain.Domain{}.Name(): func(ctx context.Context, key string) error {
			w, err := emaildomain.NewGateWriter(s.Domain(emaildomain.Domain{}.Name()).publisher)
			if err != nil {
				return err
			}
			_, err = w.EvictNode(ctx, iam.ActorFor(gateOperator), statelog.NewOpID(time.Now(), "op-"+key), "node-"+key)
			return err
		},
	}
	var cases []struct {
		domain string
		zero   func(ctx context.Context, key string) error
	}
	for _, running := range s.running() {
		if !running.domain.ClaimsIdentity() {
			continue
		}
		name := running.domain.Name()
		if zero[name] == nil {
			t.Fatalf("%s claims identity and this case holds no zero write for it, "+
				"so the floor its write fence reads is certified by nothing: add "+
				"its row", name)
		}
		cases = append(cases, struct {
			domain string
			zero   func(ctx context.Context, key string) error
		}{name, zero[name]})
	}
	for _, tc := range cases {
		running := s.Domain(tc.domain)
		if running == nil {
			t.Fatalf("the %s domain is not running", tc.domain)
		}
		// CAUGHT UP, so the checkpoint a write's snapshot reads is the
		// log's end, and a floor one past it is one record ahead.
		first, last, err := running.log.Bounds(t.Context())
		if err != nil {
			t.Fatalf("read %s's bounds: %v", tc.domain, err)
		}
		waitUntil(t, 20*time.Second, tc.domain+" to apply its whole log", func() bool {
			return running.runner.Committed().Seq >= last
		})
		at := running.runner.Committed()
		if !statelog.Replayable(at.Seq, first) {
			t.Fatalf("%s's log starts at %d past this node's %d, so the stream "+
				"would refuse on its own and this case would not show the floor",
				tc.domain, first, at.Seq)
		}
		publish := func(floor uint64) {
			t.Helper()
			if err := coordtest.SetFloor(t.Context(), back.Fleet, coord.TrimFloor{
				Domain: tc.domain, Generation: at.Generation,
				TrimTo: floor, Floor: floor, At: time.Now().UTC(), By: "peer",
				RemovedFrom: running.runner.StreamCreatedAt(),
			}); err != nil {
				t.Fatalf("publish %s's floor: %v", tc.domain, err)
			}
		}

		publish(at.Seq + 2)
		if err := tc.zero(t.Context(), "REFUSED"); !errors.Is(err, statelog.ErrUnavailable) {
			t.Fatalf("%s: a write at zero from a node one record short of the "+
				"published floor answered %v, want %v — the log still holds that "+
				"record, so the floor is the only witness", tc.domain, err,
				statelog.ErrUnavailable)
		}
		if _, after, err := running.log.Bounds(t.Context()); err != nil || after != last {
			t.Fatalf("%s's log ends at %d (err %v), want %d — the refused write "+
				"was appended", tc.domain, after, err, last)
		}

		publish(at.Seq + 1)
		if err := tc.zero(t.Context(), "CLEARED"); err != nil {
			t.Fatalf("%s: a write at zero from a node holding everything the "+
				"published floor licenses removing was refused: %v", tc.domain, err)
		}
	}
}

// ONE DOMAIN'S UNREADABLE FLOOR REFUSES THAT DOMAIN ALONE.
//
// Each domain's floor is its own key, and a row that does not decode (or a
// read that timed out) is that key's fault: read as a whole, one bad row would
// refuse every domain's health, copy verdict and, once the memo aged, every
// read on the node.
func TestOneDomainsUnreadableFloorRefusesThatDomainAlone(t *testing.T) {
	t.Parallel()
	const generation = 1
	fleet := &oneFloorUnread{fleetRegister: coordmem.NewFleet(), domain: doclet.Domain{}.Name()}
	if err := coordtest.SetFloor(t.Context(), fleet, coord.TrimFloor{
		Domain: trackerName, Generation: generation, TrimTo: 500, Floor: 500,
		At: time.Now().UTC(), By: "peer",
	}); err != nil {
		t.Fatalf("publish the tracker's floor: %v", err)
	}
	s := &stateLog{fleet: fleet}

	read := s.readFloors(t.Context())
	if floor, err := read.floor(worklet.Domain{}, generation, time.Time{}); err != nil || floor != 500 {
		t.Fatalf("the tracker's floor read (%d, %v) beside a knowledge base floor "+
			"that does not read, want its own 500", floor, err)
	}
	if _, err := read.floor(doclet.Domain{}, generation, time.Time{}); err == nil {
		t.Fatal("the knowledge base's floor does not read, and its floor was answered")
	}
	if floor, err := s.trimFloor(t.Context(), worklet.Domain{}, generation); err != nil || floor != 500 {
		t.Fatalf("the tracker's fence read (%d, %v), want its own 500", floor, err)
	}
	_, err := s.trimFloor(t.Context(), doclet.Domain{}, generation)
	if err == nil {
		t.Fatal("the knowledge base's fence cleared over a floor nobody could read")
	}
	// AND ITS CLASS REACHES THE FENCE through the engine's wrapping: the
	// row's fault, whose refusal names the row's removal, never a store that
	// did not answer.
	if !errors.Is(err, coord.ErrFloorUnreadable) || errors.Is(err, coord.ErrUnavailable) {
		t.Fatalf("the knowledge base's fence read %v, want the row's fault "+
			"(coord.ErrFloorUnreadable)", err)
	}
}

// oneFloorUnread is a fleet whose one domain's floor does not read — a row
// the store refuses as it refuses one that does not decode, in the class the
// register's contract gives that refusal ([coord.ErrFloorUnreadable]) — while
// every other domain's answers.
type oneFloorUnread struct {
	fleetRegister
	domain string
}

func (u *oneFloorUnread) Floor(ctx context.Context, domain string) (coord.TrimFloor, bool, error) {
	if domain == u.domain {
		return coord.TrimFloor{}, false, fmt.Errorf("%w: the trim floor at floor.%s "+
			"does not decode", coord.ErrFloorUnreadable, domain)
	}
	return u.fleetRegister.Floor(ctx, domain)
}

// A FLOOR PAST THE END OF A LOG EACH NODE RE-ANCHORS FOR ITSELF GOES WITH THE NEXT TRIM,
// at whatever generation it stands: it is from before the log came back shorter. Until
// then it is no reason to refuse a snapshot or a read of that log as behind.
//
// Mutations: carry the row by its generation alone, and the floor stays at 900; ask for
// what the row names, and until the tick no snapshot reaches it; judge the node's health
// by its floor, and it reads as behind.
func TestATrimDropsAFloorPastTheEndOfALogEachNodeReanchors(t *testing.T) {
	t.Parallel()
	days := usage.Domain{}.Name()
	for name, gen := range map[string]uint32{"at this node's generation": 0, "at a higher one": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := aRunningNode(t)
			s := e.core.Load().log
			running, fleet := s.Domain(days), e.backends.Fleet
			// The case ticks the trim itself: a tick of the node's own that read the
			// floor before this one was put would publish over it.
			trim := quietRetention(t, e)
			waitUntil(t, 20*time.Second, "the usage log to drain", func() bool { return running.runner.Drained() })
			stats, err := running.log.Stats(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if err := coordtest.SetFloor(t.Context(), fleet, coord.TrimFloor{Domain: days, Generation: gen, Floor: stats.LastSeq + 900,
				Removed: stats.LastSeq + 900, RemovedFrom: stats.CreatedAt.UTC(),
				At: time.Now().UTC(), By: "node-gone"}); err != nil {
				t.Fatal(err)
			}
			// BEFORE THAT TICK it already asks no donor for more than the log holds.
			if need, needErr := s.replayable(t.Context(), s.openLogs()); needErr != nil || need.want.Need[days] > stats.LastSeq {
				t.Errorf("under that floor a join asks for the usage log at %d (%v), past its end at %d",
					need.want.Need[days], needErr, stats.LastSeq)
			}
			if h, healthErr := s.health(t.Context(), running, s.readFloors(t.Context())); healthErr != nil ||
				h.Floor.State != statelog.FloorOK {
				t.Errorf("under that floor this node, which holds all the log does, reads as %s (%v)", h.Floor.State, healthErr)
			} else if keyed := running.runner.KeyedTo(); keyed.IsZero() || !h.KeyedTo.Equal(keyed) {
				t.Errorf("its health is about the stream of %s and its rows are on that of %s", h.KeyedTo, keyed)
			}
			var got coord.TrimFloor
			waitUntil(t, 20*time.Second, "this node's trim to publish over it", func() bool {
				trim.tick(t.Context())
				got, _, err = fleet.Floor(t.Context(), days)
				return err == nil && got.By != "node-gone"
			})
			if stats, err = running.log.Stats(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got.Floor > stats.LastSeq+1 || got.Generation != gen {
				t.Errorf("the floor is %d at generation %d over a log that ends at %d, want it on the log, at generation %d",
					got.Floor, got.Generation, stats.LastSeq, gen)
			}
			if need, err := s.replayable(t.Context(), s.openLogs()); err != nil || need.want.Need[days] > stats.LastSeq {
				t.Errorf("a join asks for the usage log at %d (%v), past its end at %d", need.want.Need[days], err, stats.LastSeq)
			}
		})
	}
}
