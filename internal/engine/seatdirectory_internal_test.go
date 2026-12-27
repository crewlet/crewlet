package engine

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
)

// seated is one node's rows with the founder at a stage and the colleague active,
// counting how often they are read.
type seated struct {
	listed
	founder iam.Stage
	reads   *atomic.Int64
}

func (s seated) SeatHolders(context.Context) ([]iamdomain.SeatHolder, error) {
	s.reads.Add(1)
	return []iamdomain.SeatHolder{{Seat: founderSeat, Person: "p-1", Stage: s.founder},
		{Seat: colleagueSeat, Person: "p-2", Stage: iam.StageActive}}, nil
}

func (s seated) SeatHoldersHeld(ctx context.Context) ([]iamdomain.SeatHolder, error) {
	return s.SeatHolders(ctx)
}

// seatRig is a data node's party registry over its own rows and one other data
// node's, each as a case sets it.
type seatRig struct {
	t      *testing.T
	engine *Engine
	served *directoryCopy
	dir    *seatDirectory

	out                bool
	alone              bool
	unknown            error
	ownReads, peerRead atomic.Int64
	at                 func() statelog.Position
}

func newSeatRig(t *testing.T) *seatRig {
	t.Helper()
	rig := &seatRig{t: t, served: &directoryCopy{}}
	rig.engine = statelessWithDirectory(t, rig.served)
	rig.dir = &seatDirectory{alone: func(context.Context) (bool, error) { return rig.alone, rig.unknown },
		rows: PeopleRows{peers: rig.engine.router, shown: &rig.engine.peopleShown,
			out: func(context.Context) bool { return rig.out }}}
	rig.dir.rows.written = func() iamdomain.Through { return rig.dir.rows.own.Through() }
	rig.at = func() statelog.Position { return rig.dir.rows.ownAt() }
	return rig
}

// own has this node's rows current through seq with the founder at stage.
func (r *seatRig) own(seq uint64, stage iam.Stage) {
	r.dir.rows.own = seated{listed{through: peopleThrough(seq)}, stage, &r.ownReads}
}

// peer has the other node's be so.
func (r *seatRig) peer(seq uint64, stage iam.Stage) {
	r.served.listBy(seated{listed{through: peopleThrough(seq)}, stage, &r.peerRead})
}

// silent has the other node hold no rows.
func (r *seatRig) silent() { r.served.listBy(nil) }

// boot builds the first registry.
func (r *seatRig) boot() {
	r.t.Helper()
	r.engine.useDirectory(r.dir, r.at)
	r.engine.refreshParties(r.t.Context(), directoryCompany(r.t, r.engine))
}

// tick is one pass of the net, and what a message of each of the two is read as.
func (r *seatRig) tick(when string, founder, colleague bool) {
	r.t.Helper()
	r.engine.refreshDirectory(r.t.Context(), false)
	r.matches(when, founder, colleague)
}

func (r *seatRig) matches(when string, founder, colleague bool) {
	r.t.Helper()
	for id, want := range map[string]bool{founderSlack: founder, colleagueSlack: colleague} {
		if _, ok := r.engine.Registry().ByExternalID("slack", id); ok != want {
			r.t.Errorf("%s: %s is matched to a seat = %v, want %v", when, id, ok, want)
		}
	}
}

// WHILE THE COPY IS OUT THE OTHER NODE'S ROWS SAY WHO HOLDS A SEAT, AND ONCE IT IS
// BACK THIS NODE'S OWN DO ONLY WHEN THEY HOLD AS MUCH. The founder is reinstated
// and then suspended again: the copy comes back holding the first of the two, and
// neither it nor a node that falls silent gives them their seat back.
//
// Mutations: read the own rows as soon as the copy is back; read them where no
// other node answers; skip a pass while the copy is out, or back but short.
func TestAHolderWhoChangedTwiceIsNotReadFromTheFirstChange(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newSeatRig(t)
		rig.own(40, iam.StageSuspended)
		rig.boot()
		rig.matches("in service", false, true)
		rig.own(41, iam.StageActive)
		rig.tick("in service, reinstated", true, true)

		rig.out = true
		rig.peer(42, iam.StageSuspended)
		rig.tick("out, suspended again on the other node", false, true)
		rig.silent()
		rig.tick("out, the other node silent", false, true)

		rig.out = false
		rig.tick("back with the first change, the other node silent", false, true)
		rig.peer(42, iam.StageSuspended)
		rig.tick("back with the first change", false, true)

		rig.peer(43, iam.StageActive)
		rig.tick("back with the first change, reinstated on the other node", true, true)

		rig.silent()
		rig.own(43, iam.StageActive)
		rig.tick("back with all of them", true, true)
		rig.own(44, iam.StageSuspended)
		rig.tick("back, suspended since", false, true)
	})
}

// EVERY PASS READS THE OTHER NODE WHILE THE COPY IS OUT, whose applier signals
// nobody here; in service a pass with nothing applied since reads nothing.
// Mutation: gate the net on this node's own position whatever the copy's state.
func TestThePartyDirectoryIsReadOnEveryPassWhileTheCopyIsOut(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newSeatRig(t)
		rig.own(40, iam.StageActive)
		rig.boot()
		for range 3 {
			rig.tick("in service", true, true)
		}
		if n := rig.ownReads.Load(); n != 1 {
			t.Errorf("the own rows were read %d times with nothing applied since the first, want once", n)
		}
		rig.out = true
		rig.peer(40, iam.StageActive)
		for range 3 {
			rig.tick("out", true, true)
		}
		rig.peer(41, iam.StageSuspended)
		rig.tick("out, suspended there", false, true)
		if own, peer := rig.ownReads.Load(), rig.peerRead.Load(); own != 1 || peer != 4 {
			t.Errorf("four passes while out read the own rows %d times and the other node's %d, want 0 and 4", own-1, peer)
		}
	})
}

// A NODE THAT BOOTS WITH ITS COPY OUT MATCHES NOBODY UNTIL ANOTHER NODE ANSWERS,
// where the company has one or that can't be told. Mutations: read the own rows
// where nobody answers; take what can't be told for no other node.
func TestABootWithTheCopyOutMatchesNobodyUntilANodeAnswers(t *testing.T) {
	t.Parallel()
	for name, unknown := range map[string]error{
		"another data node is down":           nil,
		"which nodes there are can't be told": coord.ErrUnavailable,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rig := newSeatRig(t)
				rig.alone, rig.unknown = unknown != nil, unknown
				rig.out = true
				rig.own(40, iam.StageActive)
				rig.boot()
				rig.tick("with nobody answering", false, false)
				if why, _ := rig.engine.Registry().Withholding(colleagueSeat); why != notify.WithheldUnread {
					t.Errorf("the colleague's seat reports %q, want %q", why, notify.WithheldUnread)
				}
				rig.peer(39, iam.StageActive)
				rig.tick("with a node behind this one's copy", false, false)
				rig.peer(41, iam.StageSuspended)
				rig.tick("once a node answers", false, true)
				if n := rig.ownReads.Load(); n != 0 {
					t.Errorf("the copy that is out was read %d times, want never", n)
				}
			})
		})
	}
}

// A COMPANY WITH NO OTHER DATA NODE READS ITS ONLY COPY, and the log says so once
// as it begins and once as it ends, however many passes and failed ones lie
// between; but never rows short of what a node since removed had answered.
//
// Mutations: ask for another node whatever the company has; log every pass; read
// the copy whatever was answered before.
func TestACompanyWithOneDataNodeReadsItsOnlyCopy(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		said := func(when string, began, ended int) {
			t.Helper()
			count := map[any]int{}
			for _, line := range logs.records(t) {
				count[line["msg"]]++
			}
			if count["party_directory_own_rows"] != began || count["party_directory_own_rows_ended"] != ended {
				t.Errorf("%s: the log says it began %d times and ended %d, want %d and %d", when,
					count["party_directory_own_rows"], count["party_directory_own_rows_ended"], began, ended)
			}
		}
		rig := newSeatRig(t)
		rig.out, rig.alone = true, true
		rig.own(40, iam.StageSuspended)
		rig.boot()
		rig.matches("alone", false, true)
		rig.own(41, iam.StageActive)
		rig.tick("alone, reinstated", true, true)
		rig.unknown = coord.ErrUnavailable
		rig.tick("alone, and nobody can say so", true, true)
		rig.unknown = nil
		rig.tick("alone again", true, true)
		said("while the copy is out", 1, 0)

		rig.out = false
		rig.tick("back", true, true)
		rig.tick("back", true, true)
		said("once it is back", 1, 1)

		rig.out, rig.alone = true, false
		rig.peer(42, iam.StageSuspended)
		rig.tick("a second node answers", false, true)
		rig.silent()
		rig.alone = true
		rig.tick("that node removed, this copy short of it", false, true)
		said("while another node's answer stands", 1, 1)
	})
}

// WHETHER THE COMPANY HAS ANOTHER DATA NODE IS READ FROM THE REGISTER AND THE LIVE
// NODES: one that is only down counts, one that every log has let go of does not,
// one without the estate never does, and one just joined counts before its row
// lands. What can't be read is an error. A copy that is out is judged before a
// boot reads it, and with a second node its rows are not read; nor are those of one
// in service that lacks a record this build can't read, however new that record is.
//
// Mutations: ask the live nodes alone; count a row whatever was evicted; leave the
// live nodes out; answer alone where a reading failed; ask whether the copy is out
// without waiting for its first verdict; ask only whether it is out; hold the net to
// the own position of a copy that lacks a record.
func TestWhetherTheCompanyHasAnotherDataNodeIsRead(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	quietRetention(t, e)
	is := func(when string, want bool) {
		t.Helper()
		if alone, err := e.onlyDataNode(t.Context()); err != nil || alone != want {
			t.Errorf("%s: this is the only data node = (%v, %v), want %v", when, alone, err, want)
		}
	}
	arrives := func(id string, role placement.NodeRole) {
		t.Helper()
		runs := placement.NodeProfile{ID: id, Roles: placement.Roles(role), Broker: placement.BrokerLeaf}
		if lease, _, err := e.backends.Coord.TryAcquire(t.Context(), coord.NodeResource(id),
			coord.AcquireOptions{Owner: id + ":1", TTL: time.Hour, Meta: runs.Meta()}); err != nil || lease == nil {
			t.Fatalf("hold %s's presence: %v, %v", id, lease, err)
		}
	}
	// THE SAME NODE, ITS COPY OUT AND NEVER JUDGED YET.
	booting := &Engine{id: e.id, backends: e.backends, dataView: e.dataView}
	booting.core.Store(e.core.Load())
	lacking := reading(func(d *domainVerdict) { d.deferred = true }, iamdomain.Domain{}.Name())
	var verdict copyVerdict
	booting.local = localWith(booting, time.Now, func(context.Context, *core) copyVerdict { return verdict })
	var err error
	if booting.router, err = booting.newRouter(silentAsker{}, e.id, routerEnvelopes(t)); err != nil {
		t.Fatal(err)
	}
	reads := func(when string, want bool) {
		t.Helper()
		for state, found := range map[string]copyVerdict{"is out": wrongOn(iamdomain.Domain{}.Name()),
			"lacks a record": lacking} {
			verdict = found
			booting.local.mu.Lock()
			booting.local.slot = verdictSlot{}
			booting.local.mu.Unlock()
			dir, at := booting.seatDirectory()
			if _, err := dir.SeatHolders(t.Context()); (err == nil) != want {
				t.Errorf("%s: reading the copy that %s answers %v, want it read = %v", when, state, err, want)
			}
			if from := at(); !from.IsZero() {
				t.Errorf("%s: the net goes by where the copy that %s stands, %s", when, state, from)
			}
		}
	}

	is("with nobody else", true)
	arrives("node-agents", placement.RoleSeats)
	is("beside a node without the estate", true)
	reads("beside a node without the estate", true)

	const away = "node-away"
	row := coord.NodePositions{NodeID: away, At: time.Now().UTC(), Domains: map[string]coord.DomainPosition{}}
	for _, running := range e.core.Load().log.running() {
		at := running.runner.Committed()
		row.Domains[running.domain.Name()] = coord.DomainPosition{Generation: at.Generation, Seq: at.Seq,
			AppliedThrough: at.Seq, StreamCreatedAt: running.runner.KeyedTo()}
	}
	if err := e.backends.Fleet.PutPositions(t.Context(), row); err != nil {
		t.Fatalf("publish %s's row: %v", away, err)
	}
	is("with a node that is down", false)
	reads("with a node that is down", false)
	res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{
		Node: away, OpID: statelog.NewOpID(time.Now(), "evict"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("evict %s: %v (%+v)", away, err, res)
	}
	for _, running := range identityLogs(t, e.core.Load().log) {
		waitApplied(t, running)
	}
	is("once that node is removed", true)
	arrives("node-new", placement.RoleData)
	is("beside a data node with no row yet", false)

	blind := &Engine{id: e.id, backends: &Backends{Fleet: e.backends.Fleet, Coord: e.backends.Coord}}
	if alone, err := blind.onlyDataNode(t.Context()); err == nil || alone {
		t.Errorf("with the removals unread this is the only data node = (%v, %v), want an error", alone, err)
	}
	if alone, err := (&Engine{id: e.id}).onlyDataNode(t.Context()); err == nil || alone {
		t.Errorf("with no register this is the only data node = (%v, %v), want an error", alone, err)
	}
}

// THE PARTY REGISTRY IS REBUILT AS THE COPY GOES OUT AND AS IT COMES BACK, once
// each, and not at the rounds between, which are the open connections'. Mutations:
// name no seat at either; name them at every round.
func TestACopyGoingOutAndComingBackRebuildsThePartyRegistry(t *testing.T) {
	t.Parallel()
	e := &Engine{directoryNudge: make(chan struct{}, 1)}
	out := false
	watch := &vouching{lag: func(time.Time) time.Duration { return 0 },
		out: func(context.Context) bool { return out }, moved: e.identityMoved}
	start := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	for _, step := range []struct {
		when   string
		after  time.Duration
		out    bool
		nudged bool
	}{
		{"in service", 0, false, false},
		{"going out", time.Second, true, true},
		{"the next round", time.Second + openCheckEvery, true, false},
		{"coming back", 2*time.Second + openCheckEvery, false, true},
		{"back", 3*time.Second + openCheckEvery, false, false},
	} {
		out = step.out
		watch.observe(t.Context(), start.Add(step.after))
		nudged := false
		select {
		case <-e.directoryNudge:
			nudged = true
		default:
		}
		if nudged != step.nudged {
			t.Errorf("%s: the party registry is told to read again = %v, want %v", step.when, nudged, step.nudged)
		}
	}
}
