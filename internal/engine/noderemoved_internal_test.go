package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A REMOVED NODE ENDS AS IT STARTS, and asks twice: before its broker joins the others, and once it has reached them, since there may
// have been nobody to ask. One that hasn't gone yet by its own judgement starts, as does one that somebody has back. WHERE NOBODY CAN SAY, IT
// JOINS, and goes no further before it knows. ONCE IT HAS JOINED IT STAYS WHERE THE OTHERS NEED IT to decide anything: they count it again.
//
// Mutations: leave out either of the two; go by a removal's being there, whatever it says, or by another node's; keep one from joining
// that nobody could say it of; take a removal that can't be read for none once it has joined; have it go although too few others run, or
// beside one that is to stay out too, or of which it can't tell, or stay although enough do; ask after one that is down.
func TestARemovedNodeEndsAsItStarts(t *testing.T) {
	t.Parallel()
	const node = "node-c"
	b := testBootstrap(t)
	b.Stream.Type, b.Stream.Token = config.StreamNATS, externaltest.Token
	b.Stream.URL = externaltest.Start(t, queue.MaxPayloadBytes).URL()
	nc, err := nats.Connect(b.Stream.URL, nats.Token(b.Stream.Token))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	js, err := jsapi.Account().Client(nc)
	if err != nil {
		t.Fatal(err)
	}
	cfg := jetstream.Config{ServerName: node}
	asksToJoin(&b, &cfg)
	hears := func(group jetstream.MetaGroup) func(context.Context) (jetstream.MetaGroup, error) {
		return func(context.Context) (jetstream.MetaGroup, error) { return ledBy(group), nil }
	}
	ofNobody := func(context.Context) (jetstream.MetaGroup, error) { // The broker of somebody else counts nobody.
		return jetstream.MetaGroup{}, jetstream.ErrNoMetaGroup
	}
	starts := func(where string, out bool) {
		t.Helper()
		_, asked := errors.AsType[*NodeRemoved](cfg.MayJoin(t.Context(), js))
		err := cfg.MayStay(t.Context(), js, ofNobody)
		_, reached := errors.AsType[*NodeRemoved](err)
		if asked != out || reached != out || !out && err != nil {
			t.Errorf("%s it is kept from joining: %v, and ended once it has: %v (%v), want %v", where, asked, reached, err, out)
		}
	}
	starts("where nothing is kept yet", false)
	records, err := kv.OpenFleet(t.Context(), js, coordinationStoresOf(&b).fleet)
	if err != nil {
		t.Fatalf("open the fleet's store: %v", err)
	}
	asksFor(t, records, func(is *coord.NodeRemoval) { is.Step = coord.RemovalOut }, "node-b")
	starts("where another node is out", false)
	asksFor(t, records, nil, node)
	for _, at := range []struct {
		step coord.RemovalStep
		out  bool
	}{{coord.RemovalMoves, false}, {coord.RemovalStops, false}, {coord.RemovalLeaves, true}, {coord.RemovalReturns, false},
		{coord.RemovalOut, true}, {coord.RemovalMoves, true}} { // The last as it goes a second time.
		cameTo(t, records, node, at.step)
		starts("while its removal is "+string(at.step), at.out)
	}
	group := groupOf("node-a", "node-b", node)
	if err := cfg.MayStay(t.Context(), js, hears(group)); err != nil {
		t.Errorf("it ends with %v beside another that is to stay out, which may be gone as soon", err)
	}
	if gone, err := records.DropNodeRemoval(t.Context(), "node-b", removalOf(t, records, "node-b").Version); err != nil || !gone {
		t.Fatalf("have node-b back: %v, %v", gone, err)
	}
	if err := cfg.MayStay(t.Context(), js, hears(group)); err == nil {
		t.Error("it stays although the two others run")
	}
	group = nameless(group, "node-b") // As one is that nobody has heard of since this one started.
	if _, gone := errors.AsType[*NodeRemoved](cfg.MayStay(t.Context(), js, hears(group))); gone || cfg.MayStay(t.Context(), js, hears(group)) == nil {
		t.Error("it goes by another that runs, of which it can't tell whether that is to stay out too")
	}
	group.Peers[1].Offline = true
	if err := cfg.MayStay(t.Context(), js, hears(group)); err != nil {
		t.Errorf("it ends with %v although the only other that runs decides nothing by itself", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	if err := cfg.MayStay(ctx, js, func(context.Context) (jetstream.MetaGroup, error) {
		cancel() // It waits for a leader no longer.
		return jetstream.MetaGroup{}, jetstream.ErrNoMetaLeader
	}); err != nil {
		t.Errorf("it ends with %v although nobody leads the others, who may need it for that", err)
	}
	nc.Close()
	ctx, cancel = context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := cfg.MayJoin(ctx, js); err != nil {
		t.Errorf("where nobody can say, it doesn't join: %v", err)
	}
	if err := cfg.MayStay(ctx, js, ofNobody); err == nil {
		t.Error("once it has joined it goes on although nobody could say")
	}
}

// A NODE THAT IS TO GO FOR GOOD KEEPS NOTHING THAT THE OTHERS LACK as it goes: no copy that another server could be given, or is being, none
// that may hold more than the others', and no data that no other node has all of. WHAT IT CAN'T TELL holds it as well.
//
// Mutations: ask only for a copy that it alone has; pass one that is on its way to another; pass what nobody can read; ask nothing of the data.
func TestANodeThatGoesForGoodKeepsNothingThatTheOthersLack(t *testing.T) {
	t.Parallel()
	const goes = "node-a" // as its own engine has it
	for name, tc := range map[string]struct {
		streams  []jetstream.FleetStream
		unjudged bool // whether nobody can tell who has the data
		unread   error
		keeps    string // "" for nothing
	}{
		"nothing":                         {},
		"what every other server has":     {streams: []jetstream.FleetStream{keptOn("ALL", 10, fleetServers...)}},
		"what others alone have":          {streams: []jetstream.FleetStream{keptOn("B", 10, "node-b")}},
		"the only copy of something":      {streams: []jetstream.FleetStream{keptOn("A", 10, goes)}, keeps: "another server is still to be given its copy of 1 stream"},
		"one that two of three have":      {streams: []jetstream.FleetStream{keptOn("TWO", 10, goes, "node-b")}, keeps: "another server is still to be given its copy of 1 stream"},
		"two, one of which is on its way": {streams: []jetstream.FleetStream{goesFrom(goes, "node-b", keptOn("A", 10, goes)), keptOn("TWO", 10, goes, "node-b")}, keeps: "another server is still to be given its copy of 2 streams"},
		"one that nobody can read":        {streams: []jetstream.FleetStream{{Name: "LOST", Unread: errors.New("no leader")}}, keeps: "LOST can't be read: no leader"},
		"data that nobody can judge":      {unjudged: true, keeps: "whether another node has all of the company's data can't be told: "},
		"nobody can say what it keeps":    {unread: errors.New("no answer in time"), keeps: "undecided"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, records := askedFleet(t, tc.streams...)
			asksFor(t, records, nil, goes)
			e.backends.Queue.(*copiesQueue).unread = tc.unread
			if tc.unjudged {
				e.core.Store(nil)
			}
			err := e.keepsNothing(t.Context())
			keeps, is := errors.AsType[*stillKeeps](err)
			switch {
			case tc.keeps == "":
				if err != nil {
					t.Errorf("it is held by %v", err)
				}
			case tc.unread != nil:
				if !errors.Is(err, ErrNodeUndecided) || is {
					t.Errorf("it is held by %v, want that nobody could judge it", err)
				}
			case !is || !strings.HasPrefix(keeps.what, tc.keeps):
				t.Errorf("it is held by %v, want that it keeps %q", err, tc.keeps)
			}
		})
	}
}

// keepsQueue is [hearsAll] over a broker that keeps streams.
type keepsQueue struct {
	hearsAll
	streams []jetstream.FleetStream
}

func (q *keepsQueue) FleetStreams(context.Context) ([]jetstream.FleetStream, error) {
	return q.streams, nil
}
func (q *keepsQueue) MoveCopy(context.Context, string, string) error {
	return errors.New("nobody asks it to")
}

// DATA THAT ONLY ONE THAT WENT HAS TOO IS WITH NO OTHER, however live that one is: somebody may have started it again, and it goes down once more
// as soon as that is seen. One that is to go after this node stays until then.
//
// Mutations: count on one that went, or on one that runs since.
func TestANodeThatGoesCountsOnNoneThatWent(t *testing.T) {
	t.Parallel()
	log, _ := openAged(t, brokertest.TempDir(t))
	for range 3 {
		if _, _, err := log.Append(t.Context(), "crewlet.aged.log.object", "", nil, []byte("{}")); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	if err := log.Purge(t.Context(), 3); err != nil {
		t.Fatalf("trim the log: %v", err)
	}
	stats, err := log.Stats(t.Context())
	if err != nil || stats.FirstSeq != 3 {
		t.Fatalf("the trimmed log is %+v (%v), want its third record first", stats, err)
	}
	e, records := askedFleet(t)
	days := usage.Domain{}
	entry, _ := registrationFor(days.Name())
	own := &stateLog{nodeID: e.id, db: e.backends.Store, ring: recordseal.OneKey("k1", "a-node-that-goes")}
	e.core.Load().log.logs = newLogSet([]*runningLog{{domain: days, spec: days.Stream(), log: log,
		runner: runnerAt(t, own, entry, statelog.Position{Seq: 3}, stats.CreatedAt)}})
	for node, seq := range map[string]uint64{"node-a": 3, "node-b": 3, "node-c": 1} { // The last can't read on: the second record is gone.
		if err := records.PutPositions(t.Context(), coord.NodePositions{NodeID: node, Domains: map[string]coord.DomainPosition{
			days.Name(): {Seq: seq, StreamCreatedAt: stats.CreatedAt}}}); err != nil {
			t.Fatalf("publish %s's position: %v", node, err)
		}
	}
	asksFor(t, records, nil, "node-a", "node-b")
	if err := e.keepsNothing(t.Context()); err != nil {
		t.Errorf("beside another with all of the data, which is to go after it, it is held by %v", err)
	}
	const alone = "no other node that runs has all of the company's data"
	for _, step := range []coord.RemovalStep{coord.RemovalLeaves, coord.RemovalMoves} { // Started again, it goes once more.
		cameTo(t, records, "node-b", step)
		if keeps, held := errors.AsType[*stillKeeps](e.keepsNothing(t.Context())); !held || keeps.what != alone {
			t.Errorf("beside one that went, and is %s, it is held by %v, want that %s", step, keeps, alone)
		}
	}
}

// A NODE THAT RE-ANCHORED A LOG STAYS UNTIL ANOTHER HAS ITS ROWS: who stands in the generation before has read none of what that one went on
// with, however much of the log it has. So whoever asks for its removal reads that it waits, and the node doesn't go. It does once one of them
// took its snapshot.
//
// Mutations: take who stands in an earlier generation for one that has all; hold it for good.
func TestANodeThatReanchoredStaysUntilAnotherHasItsRows(t *testing.T) {
	t.Parallel()
	q, err := jetstream.Open(t.Context(), jetstream.Config{ServerName: "member", StoreDir: brokertest.TempDir(t), StoreMaxBytes: brokertest.StoreMaxBytes})
	if err != nil {
		t.Fatalf("open the broker: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	tracker := worklet.Domain{}
	spec := tracker.Stream()
	if err := q.EnsureDomainStream(t.Context(), jetstream.DomainStream{Name: spec.Name, Subjects: []string{spec.SubjectPrefix + ".>"},
		MaxBytes: 16 << 20, Duplicates: time.Minute}); err != nil {
		t.Fatalf("create the log: %v", err)
	}
	log, err := q.DomainLog(t.Context(), spec.Name)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	e, records := askedFleet(t)
	entry, _ := registrationFor(tracker.Name())
	own := &stateLog{nodeID: e.id, db: e.backends.Store, ring: recordseal.OneKey("k1", "a-node-that-goes")}
	signer, err := recordseal.NewSigner(tracker.Name(), own.ring)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := own.verifierFor(tracker)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := log.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	opener, _, err := worklet.GenerationRecord{}.GenerationRecord(statelog.GenerationFacts{Generation: 1, Case: statelog.ReanchorRecreated, By: "ada",
		Writer: e.id, At: time.Now().UTC(), Inputs: statelog.ReanchorInputs{Stream: spec.Name, StreamCreatedAt: stats.CreatedAt}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := log.Append(t.Context(), spec.SubjectPrefix+"."+opener.Subject.String(), opener.OpID, nil, signer.Seal(opener.Payload)); err != nil {
		t.Fatalf("open the generation: %v", err)
	}
	e.core.Load().log.db = e.backends.Store
	e.core.Load().log.logs = newLogSet([]*runningLog{{domain: tracker, spec: spec, log: log, verifier: verifier,
		runner: runnerAt(t, own, entry, statelog.Position{Generation: 1, Seq: 1}, stats.CreatedAt)}})
	stands := func(node string, generation uint32) {
		t.Helper()
		if err := records.PutPositions(t.Context(), coord.NodePositions{NodeID: node, Domains: map[string]coord.DomainPosition{
			tracker.Name(): {Generation: generation, Seq: 1, AppliedThrough: 1, StreamCreatedAt: stats.CreatedAt}}}); err != nil {
			t.Fatalf("publish %s's position: %v", node, err)
		}
	}
	stands("node-a", 1)
	stands("node-b", 0)
	stands("node-c", 0)
	const alone = "no other node that runs has all of the company's data"
	for _, waits := range []bool{true, false} {
		said, err := e.NodeRemovals().Remove(t.Context(), NodeRemovalAsk{Node: e.id, Check: true, By: ada})
		if err != nil || strings.Contains(strings.Join(said.Warnings, " "), alone) != waits {
			t.Errorf("asked for, its removal says %q (%v), want that %s: %v", said.Warnings, err, alone, waits)
		}
		if waits {
			stands("node-b", 1) // as it does on the snapshot of the one that goes
		}
	}
	asksFor(t, records, nil, e.id)
	if err := e.keepsNothing(t.Context()); err != nil {
		t.Errorf("beside another with its rows it is held by %v", err)
	}
	stands("node-b", 0)
	if keeps, held := errors.AsType[*stillKeeps](e.keepsNothing(t.Context())); !held || keeps.what != alone {
		t.Errorf("with nobody else in its generation it is held by %v, want that %s", keeps, alone)
	}
}

// A NODE IS KEPT OUT FROM WHEN IT WENT, BY ITS OWN JUDGEMENT: until then it stays up with whatever it alone keeps, however much it is hurried,
// and starts again after a crash as any other does. A stop that waits for nothing is a person's, and says nothing of whether the node may start
// again; and one that somebody has back meanwhile goes down, and stays had back. That it goes for good holds whatever else it is told. NONE OF
// THIS TAKES THE COMPANY'S DATA: a node without it, as this one is, goes as any other does.
//
// Mutations: say it as the node is told; go with what it keeps, once it is hurried, or without its roles unasked, or stay for one that was given
// up; say it of a stop that nobody judged, or that is only a stop, or not of one that was out before; forget it once somebody else stops the node
// too; take back that it is had back; go although that couldn't be kept; ask a state log.
func TestANodeIsKeptOutFromWhenItWent(t *testing.T) {
	t.Parallel()
	removes, plain := NodeOrder{Op: NodeStop, Removes: true, By: ada}, NodeOrder{Op: NodeStop, By: grace}
	hurriedOut, forced := removes, plain
	hurriedOut.Now, forced.Force = true, true
	only := []jetstream.FleetStream{keptOn("A", 10, "node-a")}
	const keeps = "another server is still to be given its copy of 1 stream"
	for name, tc := range map[string]struct {
		order  NodeOrder
		then   NodeOrder // what it is told on top of that, the zero value for nothing
		keeps  []jetstream.FleetStream
		alone  bool // since it was told: no other node takes work
		sole   bool // since then too: the company needs a role that it alone has
		gives  bool // whether the company does without that
		again  bool // whether it was out before, and goes a second time
		had    bool // back, once it was told
		unread bool // whether who is away can't be read from then on
		unkept bool // whether that it went can't be written
		stays  string
		step   coord.RemovalStep
	}{
		"it keeps nothing":                       {order: removes, step: coord.RemovalLeaves},
		"it keeps something":                     {order: removes, keeps: only, stays: keeps, step: coord.RemovalStops},
		"it keeps something, and is hurried":     {order: hurriedOut, keeps: only, stays: keeps, step: coord.RemovalStops},
		"it is the last that takes work":         {order: removes, alone: true, stays: "no other node takes work", step: coord.RemovalStops},
		"it is the last with a role":             {order: removes, sole: true, stays: `has the role "gitlet"`, step: coord.RemovalStops},
		"the company does without that":          {order: removes, sole: true, gives: true, step: coord.RemovalLeaves},
		"it was out before":                      {order: removes, again: true, step: coord.RemovalLeaves},
		"a person stops it":                      {order: plain, step: coord.RemovalStops},
		"a person stops it without waiting":      {order: forced, keeps: only, step: coord.RemovalStops},
		"a person stops it too":                  {order: removes, then: plain, keeps: only, stays: keeps, step: coord.RemovalStops},
		"a person stops it too, without waiting": {order: removes, then: forced, keeps: only, step: coord.RemovalStops},
		"somebody has it back":                   {order: removes, had: true, step: coord.RemovalReturns},
		"nobody can say whether it may stay out": {order: removes, unread: true, stays: "couldn't be told", step: coord.RemovalStops},
		"that it went can't be kept":             {order: removes, unkept: true, stays: "keep that this node went for good", step: coord.RemovalStops},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f, seen := newToldFleet(), &fakeMember{group: groupOf(fleetServers...)}
				seen.group.Peers[0].Self = true
				for _, node := range fleetServers {
					seen.stores = append(seen.stores, shortcopy.Member{Node: node, Limit: -1, Copies: map[string]shortcopy.Copy{}})
				}
				seen.stores[0].Copies["A"] = shortcopy.Copy{Last: 100, Whole: true}
				e := f.started(t, "node-a", seen)
				f.started(t, "node-b", nil)
				f.started(t, "node-c", nil)
				e.boot = &config.Bootstrap{}
				e.backends.Queue = &keepsQueue{hearsAll: e.backends.Queue.(hearsAll), streams: tc.keeps}
				if tc.sole {
					e.profile.Roles = placement.Roles(placement.RoleSeats, placement.RoleGitlet)
				}
				asksFor(t, f.record, func(is *coord.NodeRemoval) {
					if is.Step, is.StaysOut = coord.RemovalStops, tc.again; tc.gives {
						is.WithoutRoles = string(placement.RoleGitlet)
					}
				}, "node-a")
				mustTake(t, e, tc.order)
				if tc.then.Op != "" {
					mustTake(t, e, tc.then)
				}
				if is := removalOf(t, f.record, "node-a"); is.Step != coord.RemovalStops {
					t.Fatalf("told to go, its removal is %s already", is.Step)
				}
				if tc.sole {
					e.epoch.current.Store(&Company{Config: &config.Company{Code: config.Code{Backend: config.CodeGitlet}}})
				}
				if tc.alone {
					f.gone(t, "node-b")
					f.gone(t, "node-c")
				}
				if tc.had {
					cameTo(t, f.record, "node-a", coord.RemovalReturns)
				}
				if tc.unread {
					f.unreadWhile(func() bool { return true })
				}
				if tc.unkept {
					e.backends.Fleet = &removalStore{fleetStore: f.record, unanswered: errors.New("coordination timed out")}
				}
				e.Drain(t.Context())
				bound, cancel := context.WithTimeout(t.Context(), time.Hour)
				defer cancel()
				went := make(chan struct{})
				go func() {
					defer close(went)
					e.AwaitSpared(bound)
				}()
				time.Sleep(10 * time.Minute)
				if entry, _ := e.away.current(); !strings.Contains(entry.Waits, tc.stays) {
					t.Errorf("it says that it waits for %q, want %q in that", entry.Waits, tc.stays)
				}
				<-went
				if stayed := bound.Err() != nil; stayed != (tc.stays != "") {
					t.Errorf("it stayed up: %v", stayed)
				}
				if is := removalOf(t, f.record, "node-a"); is.Step != tc.step || is.StaysOut != (tc.again || tc.step.Left()) {
					t.Errorf("its removal is %s, and it stays out: %v, want %s", is.Step, is.StaysOut, tc.step)
				}
			})
		})
	}
}
