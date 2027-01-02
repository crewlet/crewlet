package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// removalFleet is a fleet that does what a removal's duty has it do, or refuses to, and says what that was.
type removalFleet struct {
	seenFleet
	did     []string
	as      func() // is called as anything is done, where a case has it
	refuses map[removalDeed]error
	nowhere []string    // the streams that no other server takes
	gates   *GateResult // what the logs answer, nil where each of them takes it
	unread  error       // by the fleet's own sight
	unsaid  error       // by what its broker keeps
	may     []string    // the nodes that may see to the removals
	lands   int         // at how many looks more a copy that moves is still on its way
}

func (f *removalFleet) fleetSight(context.Context) (*fleetSight, error) {
	if f.unread != nil {
		return nil, f.unread
	}
	f.lands--
	for i, s := range f.streams {
		if !s.Moving || f.lands >= 0 {
			continue
		}
		to := raftpeer.IDOf("node-a")
		if slices.Contains(s.On, to) {
			to = raftpeer.IDOf("node-b")
		}
		s.On = append(slices.DeleteFunc(slices.Clone(s.On), func(peer string) bool { return slices.Contains(s.Leave, peer) }), to)
		s.Moving, s.Leave = false, nil
		f.streams[i] = s
	}
	out := f.sight()
	out.streams = nil
	return out, nil
}

func (f *removalFleet) carriers(context.Context) ([]string, error) { return f.may, nil }

func (f *removalFleet) copiesOn(_ context.Context, fleet *fleetSight, _ ...string) error {
	fleet.streams = slices.Clone(f.streams)
	return f.unsaid
}

// does is one deed for what, refused where the case has it so.
func (f *removalFleet) does(deed removalDeed, what string) error {
	if err := f.refuses[deed]; err != nil {
		return err
	}
	if f.as != nil {
		f.as()
	}
	f.did = append(f.did, string(deed)+" "+what)
	return nil
}

func (f *removalFleet) move(_ context.Context, stream, peer string) error {
	i := slices.IndexFunc(f.streams, func(s jetstream.FleetStream) bool { return s.Name == stream })
	if slices.Contains(f.nowhere, stream) {
		return jetstream.ErrNowhereElse
	}
	if err := f.does(removalMoves, stream); err != nil {
		return err
	}
	f.streams[i].Moving, f.streams[i].Leave, f.lands = true, []string{peer}, 1
	return nil
}

func (f *removalFleet) leave(_ context.Context, is coord.NodeRemoval) error {
	err := f.does(removalLeaves, is.Node)
	if err == nil {
		f.left = append(f.left, is.Node)
	}
	return err
}

func (f *removalFleet) order(_ context.Context, node string, o NodeOrder) error {
	what := node
	if o.Now {
		what += " now"
	}
	return f.does(removalDeed(o.Op), what+" for "+o.By.Name)
}

func (f *removalFleet) gate(_ context.Context, is coord.NodeRemoval, evict bool) (GateResult, error) {
	deed, counted, evicted := removalEvicts, 0, 3
	if !evict {
		deed, counted, evicted = removalReadmits, 3, 0
	}
	if err := f.does(deed, is.Node); err != nil {
		return GateResult{}, err
	}
	if f.gates != nil {
		return *f.gates, nil
	}
	if f.counted == nil {
		f.counted = map[string]int{}
	}
	if f.evicted == nil {
		f.evicted = map[string]int{}
	}
	f.counted[is.Node], f.evicted[is.Node] = counted, evicted
	return GateResult{Node: is.Node, OpID: is.OpID, Domains: []DomainGate{{Domain: "iam", Outcome: statelog.OutcomeApplied}}}, nil
}

// duty is one node's part in the removals of that fleet, with where they are kept.
func (f *removalFleet) duty() (*nodeRemovalsDuty, *coordmem.Fleet) {
	records := coordmem.NewFleet()
	return &nodeRemovalsDuty{claimedDuty: claimedDuty{of: nodeRemovalsDecline, every: nodeRemovalsLook}, node: "node-a", records: records, hands: f,
		clock: clockHere}, records
}

// asksFor has records say that ada had each of nodes removed, one after the other, as change has it.
func asksFor(t *testing.T, records coord.NodeRemovals, change func(*coord.NodeRemoval), nodes ...string) {
	t.Helper()
	for i, node := range nodes {
		at := coord.CutAt(clockHere()).Add(time.Duration(i-len(nodes)) * time.Minute)
		is := coord.NodeRemoval{Node: node, By: "ada", ByKind: iam.ActorHuman, OperatorID: "op-1", At: at, OpID: newRemovalOp(at),
			Step: coord.RemovalMoves, Since: clockHere().Started()}
		if change != nil {
			change(&is)
		}
		is.StaysOut = is.StaysOut || is.Step.Left()
		if _, ok, err := records.SetNodeRemoval(t.Context(), is); err != nil || !ok {
			t.Fatalf("ask for the removal of %s: %v, %v", node, ok, err)
		}
	}
}

// cameTo has records say that node's removal has come to step, where one that left is to stay out until somebody has it back.
func cameTo(t *testing.T, records coord.NodeRemovals, node string, step coord.RemovalStep) {
	t.Helper()
	is := removalOf(t, records, node)
	is.Step, is.StaysOut = step, step != coord.RemovalReturns && (is.StaysOut || step.Left())
	if _, ok, err := records.SetNodeRemoval(t.Context(), is); err != nil || !ok {
		t.Fatalf("have the removal of %s be %s: %v, %v", node, step, ok, err)
	}
}

// removalOf is node's as records have it, failing where there is none.
func removalOf(t *testing.T, records coord.NodeRemovals, node string) coord.NodeRemoval {
	t.Helper()
	is, found, err := records.NodeRemoval(t.Context(), node)
	if err != nil || !found {
		t.Fatalf("the removal of %s is %v, %v", node, found, err)
	}
	return is
}

// A NODE'S REMOVAL GOES ITS WHOLE WAY BY ITSELF, one thing at a time and each on the record before it is done: its copies, its stop, the
// broker's count of it and the logs'. It is looked at again a second after anything new and less and less often while there is
// nothing, and it is over, or taken back, without anybody but whoever asked.
//
// Mutations: do anything before the record says so; have the next copy go while one is under way; go on asking at full pace while nothing
// comes; keep a removal that is over on the record's way back, or look at one that is out as often.
func TestARemovalGoesItsWholeWay(t *testing.T) {
	t.Parallel()
	const goes = "node-c"
	f := &removalFleet{seenFleet: seenFleet{streams: []jetstream.FleetStream{keptOn("LARGE", 30, "node-a", goes), keptOn("ALL", 5, fleetServers...),
		keptOn("SMALL", 10, goes)}}}
	d, records := f.duty()
	asksFor(t, records, func(is *coord.NodeRemoval) { is.Copies = 2 }, goes)
	var as coord.NodeRemoval // it was on record as the last thing was done
	f.as = func() { as = removalOf(t, records, goes) }
	for i, at := range []struct {
		so     func()
		did    string
		step   coord.RemovalStep // "" once it is gone from the record
		copies int
		waits  string
		next   time.Duration
	}{
		{did: "move SMALL", step: coord.RemovalMoves, copies: 2, next: nodeRemovalsStep},
		{step: coord.RemovalMoves, copies: 2, next: 2 * nodeRemovalsStep},
		{did: "move LARGE", step: coord.RemovalMoves, copies: 1, next: nodeRemovalsStep},
		{step: coord.RemovalMoves, copies: 1, next: 2 * nodeRemovalsStep},
		{did: "stop node-c for ada", step: coord.RemovalStops, next: nodeRemovalsStep},
		{so: func() { f.away = finishes(goes, "ceo still works there.") }, step: coord.RemovalStops, waits: "ceo still works there", next: nodeRemovalsStep},
		{step: coord.RemovalStops, waits: "ceo still works there", next: 2 * nodeRemovalsStep},
		{step: coord.RemovalStops, waits: "ceo still works there", next: 4 * nodeRemovalsStep},
		{so: func() { f.away, f.stopped = nil, []string{goes} }, did: "leave node-c", step: coord.RemovalLeaves, next: nodeRemovalsStep},
		{did: "evict node-c", step: coord.RemovalLeaves, next: nodeRemovalsStep},
		{step: coord.RemovalOut, next: nodeRemovalsLook},
		{step: coord.RemovalOut, next: nodeRemovalsLook},
		{so: func() { cameTo(t, records, goes, coord.RemovalReturns) }, did: "start node-c for ada", step: coord.RemovalReturns, next: nodeRemovalsStep},
		{so: func() { f.stopped, f.left = nil, nil }, did: "readmit node-c", step: coord.RemovalReturns, next: nodeRemovalsStep},
		{next: nodeRemovalsLook},
		{next: nodeRemovalsLook},
	} {
		if at.so != nil {
			at.so()
		}
		f.did = nil
		next, err := d.look(t.Context())
		if did := strings.Join(f.did, ", "); err != nil || did != at.did || next != at.next {
			t.Fatalf("look %d did %q and comes again in %s (%v), want %q and %s", i+1, did, next, err, at.did, at.next)
		}
		if at.did != "" && (as.Step != at.step || as.Waits != "") {
			t.Fatalf("look %d did %q while the record said %q, waiting for %q", i+1, at.did, as.Step, as.Waits)
		}
		is, found, err := records.NodeRemoval(t.Context(), goes)
		if err != nil || found != (at.step != "") || is.Step != at.step || is.Copies != at.copies || is.Waits != at.waits {
			t.Fatalf("after look %d it is on record %v as %q with %d copies, waiting for %q (%v), want %q with %d, waiting for %q", i+1, found,
				is.Step, is.Copies, is.Waits, err, at.step, at.copies, at.waits)
		}
	}
}

// A NEW HOLDER GOES ON FROM THE RECORD: what the one before it did isn't done twice, and what only that one knew is asked for again.
//
// Mutation: start over from the first step.
func TestAnotherHolderGoesOnFromTheRecord(t *testing.T) {
	t.Parallel()
	const goes = "node-c"
	f := &removalFleet{seenFleet: seenFleet{away: finishes(goes, "ceo still works there."), streams: []jetstream.FleetStream{keptOn("A", 10, "node-a")}}}
	d, records := f.duty()
	asksFor(t, records, func(is *coord.NodeRemoval) { is.Step = coord.RemovalStops }, goes)
	f.refuses = map[removalDeed]error{removalStops: ErrNodeStopping}
	if _, err := d.look(t.Context()); err != nil || len(f.did) != 0 {
		t.Fatalf("the first look did %q (%v)", f.did, err)
	}
	if is := removalOf(t, records, goes); is.Step != coord.RemovalStops || is.Waits != "" {
		t.Errorf("a node that is stopping already is on record as %q, waiting for %q", is.Step, is.Waits)
	}
	if _, err := d.look(t.Context()); err != nil {
		t.Fatal(err)
	}
	if is := removalOf(t, records, goes); is.Waits != "ceo still works there" {
		t.Errorf("then it waits for %q", is.Waits)
	}
}

// WHAT KEEPS A REMOVAL FROM ITS NEXT STEP IS ON THE RECORD, in words that somebody can act on, and it is tried again at the next look. One
// that has yet to catch up needs nobody, so it waits for nothing.
//
// Mutations: leave it at the first refusal; go a step on all the same; have the logs asked for ever under an operation that can't finish; say
// "on a data node" whoever the record is about.
func TestWhatARemovalWaitsForIsOnItsRecord(t *testing.T) {
	t.Parallel()
	const goes = "node-c"
	down := seenFleet{stopped: []string{goes}}
	counted := seenFleet{stopped: []string{goes}, left: []string{goes}}
	copied := seenFleet{streams: []jetstream.FleetStream{keptOn("A", 10, goes)}}
	says := func(gates ...DomainGate) *GateResult { return &GateResult{Node: goes, Domains: gates} }
	taken := DomainGate{Domain: "tracker", Outcome: statelog.OutcomeApplied}
	asksAbout := func(nodes ...string) DomainGate {
		var unread statelog.UnreadGates
		for _, node := range nodes {
			unread = append(unread, statelog.UnreadGate{Node: node})
		}
		return DomainGate{Domain: "chatlet", Err: &statelog.Unavailable{Reason: statelog.ReasonNameRecord, Detail: "look at it", Cause: unread,
			Name: []statelog.Position{{Stream: "CREWLET_CHAT_LOG", Seq: 9}}}}
	}
	for name, tc := range map[string]struct {
		fleet   removalFleet
		step    coord.RemovalStep
		want    string
		stands  coord.RemovalStep // step where it is ""
		renewed bool              // whether it goes on under another operation
	}{
		"no other server takes a copy": {fleet: removalFleet{seenFleet: copied, refuses: map[removalDeed]error{removalMoves: jetstream.ErrNowhereElse}},
			step: coord.RemovalMoves, want: "the broker finds no other server for A"},
		"the broker gives no answer": {fleet: removalFleet{seenFleet: copied, refuses: map[removalDeed]error{removalMoves: errors.New("no answer in time")}},
			step: coord.RemovalMoves, want: "A can't leave it yet: no answer in time"},
		"it can't stop yet": {fleet: removalFleet{refuses: map[removalDeed]error{removalStops: &RolesNeedNode{Node: goes, Roles: []placement.NodeRole{placement.RoleGitlet}}}},
			step: coord.RemovalMoves, stands: coord.RemovalStops, want: `node-c can't stop yet: no other node that takes work has the role "gitlet"`},
		"the broker's servers keep it": {fleet: removalFleet{seenFleet: down, refuses: map[removalDeed]error{removalLeaves: ErrRemovalOutcomeUnknown}},
			step: coord.RemovalStops, stands: coord.RemovalLeaves, want: strings.TrimPrefix(ErrRemovalOutcomeUnknown.Error(), "engine: ")},
		"the logs can't be written": {fleet: removalFleet{seenFleet: counted, refuses: map[removalDeed]error{removalEvicts: errors.New("engine: this node keeps no state logs")}},
			step: coord.RemovalLeaves, want: "this node keeps no state logs"},
		"it is evicted itself": {fleet: removalFleet{seenFleet: counted, gates: says(taken, DomainGate{Domain: "iam", Stream: "CREWLET_IAM", Err: &statelog.Unavailable{
			Reason: statelog.ReasonEvicted}})}, step: coord.RemovalLeaves,
			want: "node-a sees to it, and can't finish it on the iam log yet: this node is evicted itself and writes nothing to any log: run the " +
				"gesture through a node the fleet still counts, under the same operation id"},
		"a log asks for a record to be named": {fleet: removalFleet{seenFleet: counted, gates: says(taken, DomainGate{Domain: "chatlet", Err: &statelog.Unavailable{
			Reason: statelog.ReasonNameRecord, Detail: "look at it", Name: []statelog.Position{{Stream: "CREWLET_CHAT_LOG", Seq: 9}}}},
			DomainGate{Domain: "iam", Err: &statelog.Unavailable{Reason: statelog.ReasonNameRecord, Name: []statelog.Position{{Stream: "CREWLET_IAM_LOG", Seq: 4}}}})},
			step: coord.RemovalLeaves, want: "the chatlet log asks for a record to be looked at first. To go past it, run `crewlet retention evict " +
				"node-c -confirm node-c -op-id <op> -past CREWLET_CHAT_LOG@0:9 -past CREWLET_IAM_LOG@0:4` on a data node, and the removal goes " +
				"on by itself. look at it"},
		"a record is about the one that evicted the node that sees to it": {fleet: removalFleet{seenFleet: counted, gates: says(taken, DomainGate{
			Domain: "chatlet", Err: &statelog.Unavailable{Reason: statelog.ReasonEvictionUnknown, Detail: "not here",
				Name: []statelog.Position{{Stream: "CREWLET_CHAT_LOG", Seq: 9}}, Cause: statelog.UnreadGates{{
					At: statelog.Position{Stream: "CREWLET_CHAT_LOG", Seq: 9}, Node: "node-b"}}}})}, step: coord.RemovalLeaves,
			want: "the chatlet log asks for a record to be looked at first. To go past it, run `crewlet retention evict node-c -confirm node-c " +
				"-op-id <op> -past CREWLET_CHAT_LOG@0:9` on a data node other than node-a or node-b, and the removal goes on by itself. not here"},
		"a record that it asks for is about a node": {fleet: removalFleet{seenFleet: counted, gates: says(taken, asksAbout("node-b", goes, ""))},
			step: coord.RemovalLeaves, want: "the chatlet log asks for a record to be looked at first. To go past it, run `crewlet retention evict " +
				"node-c -confirm node-c -op-id <op> -past CREWLET_CHAT_LOG@0:9` on a data node other than node-b, and the removal goes on by " +
				"itself. look at it"},
		"and about more than two": {fleet: removalFleet{seenFleet: counted, gates: says(taken, asksAbout("node-a", "node-b", "node-d"))},
			step: coord.RemovalLeaves, want: "the chatlet log asks for a record to be looked at first. To go past it, run `crewlet retention evict " +
				"node-c -confirm node-c -op-id <op> -past CREWLET_CHAT_LOG@0:9` on a data node that none of those records is about, and the " +
				"removal goes on by itself. look at it"},
		"a node that comes back, and a record about it": {fleet: removalFleet{seenFleet: seenFleet{evicted: map[string]int{goes: 3}},
			gates: says(taken, asksAbout("node-b", goes))}, step: coord.RemovalReturns,
			want: "the chatlet log asks for a record to be looked at first. To go past it, run `crewlet retention readmit node-c -confirm node-c " +
				"-op-id <op> -past CREWLET_CHAT_LOG@0:9` on a data node other than node-b or node-c, and its return goes on by itself. look at it"},
		"its database may be the last that gets a log past a record": {fleet: removalFleet{seenFleet: counted, gates: says(taken, DomainGate{Domain: "chatlet",
			Err: &statelog.Unavailable{Reason: statelog.ReasonNameRecord, Detail: "look at it", Name: []statelog.Position{{Stream: "CREWLET_CHAT_LOG", Seq: 9}}}},
			DomainGate{Domain: "iam", Err: &statelog.Unavailable{Reason: statelog.ReasonNameRecord, MayHold: true, Name: slices.Repeat(
				[]statelog.Position{{Stream: "CREWLET_IAM_LOG", Seq: 4}}, 9)}})},
			step: coord.RemovalLeaves, want: "its database may be the only one that gets the iam log past a record, and no node takes that once it is " +
				"evicted. Keep it, or have the node back with `crewlet fleet readmit node-c`. To evict it all the same, run `crewlet retention evict " +
				"node-c -confirm node-c -op-id <op>` on a data node: it writes nothing to such a log and lists what to name. Run it again with " +
				"each as `-past`. look at it"},
		"its record waits above one that the node can't get past": {fleet: removalFleet{seenFleet: counted, gates: says(taken, DomainGate{Domain: "chatlet",
			Outcome: statelog.OutcomePending, StandsAt: &statelog.BadRecord{Kind: statelog.BadForged}})}, step: coord.RemovalLeaves},
		"its record is on a log that counts it all the same": {fleet: removalFleet{seenFleet: counted, gates: says(taken, DomainGate{Domain: "chatlet",
			Outcome: statelog.OutcomePending, StandsAt: &statelog.BadRecord{Kind: statelog.BadForged}, Hidden: &statelog.Hides{By: statelog.UnreadGates{{
				At: statelog.Position{Stream: "CREWLET_CHAT_LOG", Seq: 9}}}, Everybody: true}})}, step: coord.RemovalLeaves,
			want: "the chatlet log has the record. Nobody can tell from it whether the node is evicted all the same, so it goes on counting the node: " +
				"CREWLET_CHAT_LOG@0:9 (opens a generation) can't be read here. Nothing ends that, no eviction and no re-anchor"},
		"its record is on a log and ends nothing, which another one can": {fleet: removalFleet{seenFleet: counted, gates: says(taken, DomainGate{
			Domain: "chatlet", Outcome: statelog.OutcomePending, Hidden: &statelog.Hides{By: statelog.UnreadGates{{Node: "node-a"}}}})},
			step: coord.RemovalLeaves, renewed: true},
		"and another node that is asked can't tell either": {fleet: removalFleet{seenFleet: counted, gates: says(taken, DomainGate{Domain: "chatlet",
			Err: &statelog.Unavailable{Reason: statelog.ReasonNameRecord, Uncounted: true}})}, step: coord.RemovalLeaves, renewed: true},
		"a record is about the node that sees to it": {fleet: removalFleet{seenFleet: counted, gates: says(taken, DomainGate{Domain: "chatlet",
			Err: &statelog.Unavailable{Reason: statelog.ReasonEvictionUnknown, Detail: "not here",
				Name: []statelog.Position{{Stream: "CREWLET_CHAT_LOG", Seq: 9}}, Cause: statelog.UnreadGates{{
					At: statelog.Position{Stream: "CREWLET_CHAT_LOG", Seq: 9}, Node: "node-a"}}}})}, step: coord.RemovalLeaves,
			want: "the chatlet log asks for a record to be looked at first. To go past it, run `crewlet retention evict node-c -confirm node-c " +
				"-op-id <op> -past CREWLET_CHAT_LOG@0:9` on a data node other than node-a, and the removal goes on by itself. not here"},
		"an operation that can't finish": {fleet: removalFleet{seenFleet: counted, gates: says(taken, DomainGate{Domain: "iam", Err: &statelog.Unavailable{
			Reason: statelog.ReasonSuperseded}})}, step: coord.RemovalLeaves, renewed: true},
		"back, and behind": {fleet: removalFleet{seenFleet: seenFleet{evicted: map[string]int{goes: 3}}, refuses: map[removalDeed]error{
			removalReadmits: fmt.Errorf("engine: %w", &statelog.ReadmissionRefusal{NodeID: goes, Domain: "iam"})}}, step: coord.RemovalReturns},
		"one that nobody takes holds no other up": {fleet: removalFleet{nowhere: []string{"A"}, seenFleet: seenFleet{streams: []jetstream.FleetStream{
			keptOn("A", 10, goes), keptOn("B", 20, goes)}}}, step: coord.RemovalMoves},
		"it starts already": {fleet: removalFleet{seenFleet: seenFleet{stopped: []string{goes}, evicted: map[string]int{goes: 3}},
			refuses: map[removalDeed]error{removalStarts: ErrNodeStarting}}, step: coord.RemovalReturns},
		"it restarts already": {fleet: removalFleet{seenFleet: seenFleet{away: finishes(goes, "")},
			refuses: map[removalDeed]error{removalRestarts: ErrNodeRestarting}}, step: coord.RemovalReturns},
		"it is as good as down, and starts after that": {fleet: removalFleet{seenFleet: seenFleet{away: finishes(goes, "")},
			refuses: map[removalDeed]error{removalRestarts: ErrNodeStopping}}, step: coord.RemovalReturns},
		"it can't restart yet": {fleet: removalFleet{seenFleet: seenFleet{away: finishes(goes, "")}, refuses: map[removalDeed]error{
			removalRestarts: &RolesNeedNode{Node: goes, Roles: []placement.NodeRole{placement.RoleGitlet}}}}, step: coord.RemovalReturns,
			want: `node-c can't restart yet: no other node that takes work has the role "gitlet"`},
		"the logs refuse it": {fleet: removalFleet{seenFleet: counted, refuses: map[removalDeed]error{removalEvicts: &statelog.EvictionRefusal{NodeID: goes,
			Detail: "it is live"}}}, step: coord.RemovalLeaves,
			want: "node-c may not be evicted: it is live: " + (&statelog.EvictionRefusal{NodeID: goes}).Remedy().Detail},
		"more is said of it than a record takes": {fleet: removalFleet{refuses: map[removalDeed]error{removalStops: errors.New(strings.Repeat("no", coord.MaxRemovalWaitsBytes))}},
			step: coord.RemovalMoves, stands: coord.RemovalStops,
			want: coord.FitText("node-c can't stop yet: "+strings.Repeat("no", coord.MaxRemovalWaitsBytes), coord.MaxRemovalWaitsBytes)},
		"nobody can say how it stands": {fleet: removalFleet{seenFleet: down, unread: errors.New("engine: no answer in time")},
			step: coord.RemovalStops, want: "how it stands couldn't be told: no answer in time"},
		"nor what it keeps": {fleet: removalFleet{seenFleet: down, unsaid: errors.New("no answer in time")},
			step: coord.RemovalStops, want: "how it stands couldn't be told: no answer in time"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := tc.fleet
			d, records := f.duty()
			asksFor(t, records, func(is *coord.NodeRemoval) { is.Step = tc.step }, goes)
			was := removalOf(t, records, goes)
			if tc.stands == "" {
				tc.stands = tc.step
			}
			tc.want = strings.ReplaceAll(tc.want, "<op>", was.OpID)
			for look := range 2 { // Twice, since the next one finds the same.
				if _, err := d.look(t.Context()); err != nil {
					t.Fatalf("look %d: %v", look+1, err)
				}
				is := removalOf(t, records, goes)
				if is.Step != tc.stands || is.Waits != tc.want {
					t.Fatalf("after look %d it is on record as %q, waiting for %q, want %q and %q", look+1, is.Step, is.Waits, tc.stands, tc.want)
				}
				if renewed := is.OpID != was.OpID; renewed != tc.renewed {
					t.Fatalf("after look %d it goes on under %s, and was asked for under %s", look+1, is.OpID, was.OpID)
				}
			}
		})
	}
}

// WHEN IT LAST CAME FURTHER IS WHEN IT DID: a step, a copy less or an end to what it waited for, and never that it now waits for something
// else, which would keep it from ever being said to be stuck.
//
// Mutations: move it with each word; never move it.
func TestARemovalComesFurtherOnlyByComingFurther(t *testing.T) {
	t.Parallel()
	const goes = "node-c"
	f := &removalFleet{seenFleet: seenFleet{away: finishes(goes, "3 agents still work there.")}}
	d, records := f.duty()
	now := time.Now()
	d.clock = func() fleettime.Clock { return fleettime.New(func() time.Time { return now }, nil) }
	asksFor(t, records, func(is *coord.NodeRemoval) { is.Step = coord.RemovalStops }, goes)
	looks := func() time.Time {
		t.Helper()
		now = now.Add(time.Minute)
		if _, err := d.look(t.Context()); err != nil {
			t.Fatal(err)
		}
		return removalOf(t, records, goes).Since.Shown()
	}
	looks() // It is told, and waits from the next one on.
	first := looks()
	f.away = finishes(goes, "1 agent still works there.")
	if again := looks(); !again.Equal(first) || removalOf(t, records, goes).Waits != "1 agent still works there" {
		t.Errorf("with something else to wait for it came further at %v, want %v still", again, first)
	}
	f.away, f.stopped = nil, []string{goes}
	if again := looks(); !again.After(first) { //fixedwait:stated instants of the clock this case moves
		t.Errorf("with a step taken it came further at %v, no later than %v", again, first)
	}
}

// A REMOVAL THAT WAITS FOR AN ANSWER GOES ON BY ITSELF ONCE SOMEBODY GAVE IT: the node, which had read more than a log holds, is told nothing
// until then, and is told to go down at the first look after. It says no more that it waits.
//
// Mutations: tell it to go down while it asks; keep what it waited for once it is answered.
func TestARemovalGoesOnOnceTheNodeIsAnswered(t *testing.T) {
	t.Parallel()
	const goes = "node-c"
	f := &removalFleet{seenFleet: seenFleet{asks: []string{goes},
		more: map[string]readMore{goes: {logs: []words.Said{"CREWLET_KB_LOG up to record 90 of generation 1"}}}}}
	d, records := f.duty()
	asksFor(t, records, nil, goes)
	looks := func() coord.NodeRemoval {
		t.Helper()
		if _, err := d.look(t.Context()); err != nil {
			t.Fatal(err)
		}
		return removalOf(t, records, goes)
	}
	if is := looks(); len(f.did) > 0 || is.Step != coord.RemovalMoves || !strings.HasPrefix(is.Waits, "it had read CREWLET_KB_LOG up to record 90") {
		t.Fatalf("while the node asks its removal did %q and stands as %+v, want nothing done and what it waits for", f.did, is)
	}
	f.more, f.asks = nil, nil
	if is := looks(); !slices.Equal(f.did, []string{"stop node-c for ada"}) || is.Step != coord.RemovalStops || is.Waits != "" {
		t.Errorf("once it is answered its removal did %q and stands as %+v, want it told to go down", f.did, is)
	}
}

// THEY GO ONE AFTER ANOTHER, in the order they were asked for, whatever their names. One that comes back waits for none of them, nor for what
// is to be known of the streams of one that goes, and holds none up; nor does one that is out.
//
// Mutations: have two go at once; go by the name; have one that comes back wait, or be waited for.
func TestRemovalsGoOneAfterAnother(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		unsaid error
		did    []string
		waits  string // of the first that goes
	}{
		"each in its turn": {did: []string{"readmit node-b", "stop node-e for ada"}},
		"what the broker keeps can't be read": {unsaid: errors.New("no answer in time"), did: []string{"readmit node-b"},
			waits: "how it stands couldn't be told: no answer in time"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := &removalFleet{unsaid: tc.unsaid, seenFleet: seenFleet{data: []string{"node-a", "node-b", "node-c", "node-d", "node-e", "node-f"},
				stopped: []string{"node-f"}, left: []string{"node-f"}, counted: map[string]int{"node-f": 0}, evicted: map[string]int{"node-b": 3}}}
			d, records := f.duty()
			asksFor(t, records, func(is *coord.NodeRemoval) {
				switch is.Node {
				case "node-f":
					is.Step = coord.RemovalOut
				case "node-b":
					is.Step = coord.RemovalReturns
				}
			}, "node-f", "node-b", "node-e", "node-d")
			if _, err := d.look(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(f.did, tc.did) {
				t.Errorf("it did %q, want %q", f.did, tc.did)
			}
			for node, want := range map[string]coord.NodeRemoval{"node-e": {Waits: tc.waits}, "node-d": {Behind: "node-e"}, "node-f": {}, "node-b": {}} {
				if is := removalOf(t, records, node); is.Waits != want.Waits || is.Behind != want.Behind {
					t.Errorf("%s waits for %q, behind %q, want %q, behind %q", node, is.Waits, is.Behind, want.Waits, want.Behind)
				}
			}
		})
	}
}

// WHOSE TURN IT IS FOLLOWS FROM WHO IS DONE, and each that waits for it says for whom, since nobody else can do anything about that.
//
// Mutation: write only what a removal waits for.
func TestTheNextRemovalComesOnceTheOneBeforeItIsOver(t *testing.T) {
	t.Parallel()
	f := &removalFleet{seenFleet: seenFleet{data: []string{"node-a", "node-b", "node-c", "node-d", "node-e", "node-f"}}}
	d, records := f.duty()
	asksFor(t, records, nil, "node-c", "node-d", "node-e")
	for i, at := range []struct {
		so     func()
		did    string
		behind map[string]string
	}{
		{did: "stop node-c for ada", behind: map[string]string{"node-d": "node-c", "node-e": "node-c"}},
		{so: func() {
			f.stopped, f.left, f.counted = []string{"node-c"}, []string{"node-c"}, map[string]int{"node-c": 0}
		}, did: "stop node-d for ada",
			behind: map[string]string{"node-e": "node-d"}},
	} {
		if at.so != nil {
			at.so()
		}
		f.did = nil
		if _, err := d.look(t.Context()); err != nil || strings.Join(f.did, ", ") != at.did {
			t.Fatalf("look %d did %q (%v), want %q", i+1, f.did, err, at.did)
		}
		for _, node := range []string{"node-c", "node-d", "node-e"} {
			if is := removalOf(t, records, node); is.Behind != at.behind[node] || is.Waits != "" {
				t.Errorf("after look %d %s is behind %q and waits for %q, want behind %q", i+1, node, is.Behind, is.Waits, at.behind[node])
			}
		}
	}
}

// ONE THAT IS DOWN WAITS FOR NONE THAT RUNS, which may wait for just this one: the broker could decide nothing with both gone while it still
// counts the dead one. While anything is done for it the other stands back, and what only somebody can put right of it holds nobody up.
//
// Mutations: have it wait for its turn; stop the other beside it; hold the other up for what it waits for.
func TestTheRemovalOfADeadNodeWaitsForNoOther(t *testing.T) {
	t.Parallel()
	const dead, runs = "node-c", "node-d"
	f := &removalFleet{seenFleet: seenFleet{data: []string{"node-a", "node-b", dead, runs}, silent: []string{dead}}}
	d, records := f.duty()
	asksFor(t, records, nil, runs)
	for i, at := range []struct {
		so            func()
		did           string
		waits, behind string // of the one that runs
		step          coord.RemovalStep
	}{
		{waits: "too few of the broker's servers would run to decide anything without node-d while node-c is down: start it, or remove it first"},
		{so: func() { asksFor(t, records, nil, dead) }, did: "leave node-c", behind: dead, step: coord.RemovalLeaves},
		{did: "evict node-c", behind: dead, step: coord.RemovalLeaves},
		{did: "stop node-d for ada", step: coord.RemovalOut},
	} {
		if at.so != nil {
			at.so()
		}
		f.did = nil
		if _, err := d.look(t.Context()); err != nil || strings.Join(f.did, ", ") != at.did {
			t.Fatalf("look %d did %q (%v), want %q", i+1, f.did, err, at.did)
		}
		if is := removalOf(t, records, runs); is.Waits != at.waits || is.Behind != at.behind {
			t.Errorf("after look %d the one that runs waits for %q, behind %q, want %q, behind %q", i+1, is.Waits, is.Behind, at.waits, at.behind)
		}
		if at.step != "" {
			if is := removalOf(t, records, dead); is.Step != at.step || is.Waits != "" {
				t.Errorf("after look %d the dead one is %s and waits for %q, want %s", i+1, is.Step, is.Waits, at.step)
			}
		}
	}

	f = &removalFleet{seenFleet: seenFleet{data: []string{"node-a", "node-b", dead, runs, "node-e"}, silent: []string{dead},
		streams: []jetstream.FleetStream{keptOn("A", 10, dead)}}}
	d, records = f.duty()
	asksFor(t, records, nil, dead, runs)
	if _, err := d.look(t.Context()); err != nil || !slices.Equal(f.did, []string{"stop node-d for ada"}) {
		t.Errorf("beside one that has something alone it did %q (%v)", f.did, err)
	}
	if is := removalOf(t, records, dead); is.Unless != coord.LosesCopies || !strings.Contains(is.Waits, "nothing else has a copy of A") {
		t.Errorf("the dead one waits for %q, unless %q", is.Waits, is.Unless)
	}
}

// OF SEVERAL THAT ARE DOWN NONE WAITS FOR ANOTHER, whatever only somebody can put right of one of them. Which loss that one goes past is on
// its record, though all it waits for was there already.
//
// Mutations: have them go one after another, as those that run do; stop at the first that waits; write only what it waits for.
func TestOfTheDeadNoneWaitsForAnother(t *testing.T) {
	t.Parallel()
	dead := []string{"node-c", "node-d", "node-e"}
	f := &removalFleet{seenFleet: seenFleet{data: append([]string{"node-a", "node-b", "node-f", "node-g"}, dead...), silent: dead,
		streams: []jetstream.FleetStream{keptOn("A", 10, "node-c")}}}
	d, records := f.duty()
	asksFor(t, records, func(is *coord.NodeRemoval) {
		if is.Node == dead[0] {
			is.Waits = "node-c is down, and nothing else has a copy of A: start it, or remove it without that"
		}
	}, dead...)
	for i, did := range []string{"leave node-d, leave node-e", "evict node-d, evict node-e", ""} {
		f.did = nil
		if _, err := d.look(t.Context()); err != nil || strings.Join(f.did, ", ") != did {
			t.Fatalf("look %d did %q (%v), want %q", i+1, f.did, err, did)
		}
		if is := removalOf(t, records, "node-c"); is.Unless != coord.LosesCopies || is.Behind != "" {
			t.Errorf("after look %d the first waits for %q, unless %q, behind %q", i+1, is.Waits, is.Unless, is.Behind)
		}
	}
	for _, node := range dead[1:] {
		if is := removalOf(t, records, node); is.Step != coord.RemovalOut || is.Waits != "" {
			t.Errorf("%s is %s and waits for %q, want it out", node, is.Step, is.Waits)
		}
	}
}

// ONE THAT IS HAD BACK AS IT GOES DOWN COMES BACK BY A RESTART: it takes no work any more, and what it waits for may never be over. It is told
// that once, and is back as it says so.
//
// Mutations: only take the removal back; have it start; tell it at each look.
func TestANodeThatIsHadBackAsItGoesDownRestarts(t *testing.T) {
	t.Parallel()
	const back = "node-c"
	f := &removalFleet{seenFleet: seenFleet{away: finishes(back, "one node would be left")}}
	f.as = func() { f.away = map[string]coord.NodeAway{back: isAway(back, coord.AwayDraining)} }
	d, records := f.duty()
	asksFor(t, records, func(is *coord.NodeRemoval) { is.Step = coord.RemovalReturns }, back)
	for look := range 2 {
		if _, err := d.look(t.Context()); err != nil || !slices.Equal(f.did, []string{"restart node-c for ada"}) {
			t.Fatalf("after look %d it did %q (%v), want that it restarts the node", look+1, f.did, err)
		}
	}
	if is, found, err := records.NodeRemoval(t.Context(), back); err != nil || found {
		t.Errorf("its removal is on record still: %+v (%v)", is, err)
	}
}

// WHAT WAS GIVEN UP OF A NODE THAT WAS DOWN ISN'T ONCE IT RUNS AGAIN, its engine or its broker's server alone: it gives its copies to others
// then, and what it alone has as it dies once more is another loss, of which nobody was told. A role was given up of one that ran, and stays so.
// ONE THAT THE OTHERS ONLY TAKE FOR RUNNING RUNS NO MORE THAN BEFORE: it is minutes until each of them has seen that it is down.
//
// Mutations: keep the word for its copies, or only leave it out of what is written; take it back of one that is down, or that is taken for one
// that runs; take the one for its roles back with it; go by its engine alone.
func TestWhatWasGivenUpOfADeadNodeIsNotOnceItRunsAgain(t *testing.T) {
	t.Parallel()
	for name, hangs := range map[string][]string{"its engine runs": nil, "its broker alone runs": {"node-c"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			givenUpUntilItRuns(t, hangs)
		})
	}
}

func givenUpUntilItRuns(t *testing.T, hangs []string) {
	t.Helper()
	const goes = "node-c"
	f := &removalFleet{seenFleet: seenFleet{hangs: hangs, streams: []jetstream.FleetStream{keptOn("A", 10, goes)},
		servers: map[string]shortcopy.Member{"node-b": {Limit: 10, Stored: 9}}}}
	d, records := f.duty()
	asksFor(t, records, func(is *coord.NodeRemoval) { // Nothing else of it is new at the next look.
		is.WithoutRoles, is.WithoutCopies, is.Copies = "mail", true, 1
		if is.Waits = "A can't leave it yet: node-b may store 10 B, and one more copy would leave less than a tenth of that free: " + moreRoom; hangs != nil {
			is.Waits = goes + " says nothing any more, though its broker still runs: if it hangs, end it on its machine"
		}
	}, goes)
	was := removalOf(t, records, goes)
	if _, err := d.look(t.Context()); err != nil {
		t.Fatal(err)
	}
	if is := removalOf(t, records, goes); is.WithoutCopies || is.WithoutRoles != "mail" || is.Waits != was.Waits || is.Copies != was.Copies {
		t.Errorf("while it runs the record says %+v, after %+v", is, was)
	}
	f.silent, f.hangs = []string{goes}, nil
	if _, err := d.look(t.Context()); err != nil {
		t.Fatal(err)
	}
	is := removalOf(t, records, goes)
	if is.Unless != coord.LosesCopies || len(f.did) != 0 {
		t.Errorf("once it is down again it did %q, and the record says %+v", f.did, is)
	}
	is.WithoutCopies = true // Somebody who was told of that says so once more.
	if _, ok, err := records.SetNodeRemoval(t.Context(), is); err != nil || !ok {
		t.Fatalf("give its copies up again: %v, %v", ok, err)
	}
	f.refuses, f.unseen = map[removalDeed]error{removalLeaves: errors.New("no answer in time")}, []string{goes}
	if _, err := d.look(t.Context()); err != nil {
		t.Fatal(err)
	}
	if is := removalOf(t, records, goes); !is.WithoutCopies || is.Waits != "" {
		t.Errorf("while the broker's servers take it for one that runs the record says %+v", is)
	}
	f.unseen = nil
	for range 2 { // The broker's servers take it at the second look.
		if _, err := d.look(t.Context()); err != nil {
			t.Fatal(err)
		}
		if is := removalOf(t, records, goes); !is.WithoutCopies || is.Unless != "" {
			t.Errorf("as long as it is down the record says %+v", is)
		}
		f.refuses = nil
	}
	if want := []string{"leave " + goes}; !slices.Equal(f.did, want) {
		t.Errorf("it did %q, want %q", f.did, want)
	}
}

// ONE THAT RAN AGAIN STAYS OUT ALL THE WHILE THAT IT GOES ONCE MORE, whichever step that takes it back to.
//
// Mutations: let it start again until it has gone a second time; have it stay out as it is only told to go.
func TestOneThatGoesOnceMoreStaysOut(t *testing.T) {
	t.Parallel()
	const again, first = "node-c", "node-d"
	f := &removalFleet{seenFleet: seenFleet{data: []string{"node-a", "node-b", again, first}, counted: map[string]int{again: 0}}}
	d, records := f.duty()
	asksFor(t, records, func(is *coord.NodeRemoval) { is.Step = coord.RemovalOut }, again)
	if _, err := d.look(t.Context()); err != nil {
		t.Fatal(err)
	}
	if is := removalOf(t, records, again); is.Step != coord.RemovalStops || !is.StaysOut {
		t.Errorf("one that was out, and runs, is on record as %+v", is)
	}
	f.stopped, f.left = []string{again}, []string{again}
	asksFor(t, records, nil, first)
	if _, err := d.look(t.Context()); err != nil {
		t.Fatal(err)
	}
	if is := removalOf(t, records, first); is.Step != coord.RemovalStops || is.StaysOut {
		t.Errorf("one that was only told to go is on record as %+v", is)
	}
}

// A STREAM THAT CHOOSES ITS LEADER ISN'T LOST WITH THE NODE THAT LED IT: nobody can read it for a moment, and it was seen on others just before.
// So nobody is told to have that node back.
//
// Mutation: forget what was seen of a stream that can't be read now.
func TestAStreamThatChoosesItsLeaderIsNotLost(t *testing.T) {
	t.Parallel()
	const goes = "node-c"
	f := &removalFleet{seenFleet: seenFleet{streams: []jetstream.FleetStream{keptOn("ALL", 10, goes, "node-a", "node-b")}}}
	d, records := f.duty()
	asksFor(t, records, nil, goes)
	if _, err := d.look(t.Context()); err != nil {
		t.Fatal(err)
	}
	cameTo(t, records, goes, coord.RemovalLeaves)
	f.stopped, f.streams = []string{goes}, []jetstream.FleetStream{{Name: "ALL", Unread: errors.New("no leader")}}
	if _, err := d.look(t.Context()); err != nil {
		t.Fatal(err)
	}
	if want := []string{"stop node-c for ada", "leave node-c"}; !slices.Equal(f.did, want) || removalOf(t, records, goes).Waits != "" {
		t.Errorf("it did %q and waits for %q, want %q", f.did, removalOf(t, records, goes).Waits, want)
	}
}

// WHAT A NODE IS TOLD IS WHAT ITS REMOVAL SAYS, by whoever that is for now: a stop for good, never forced, since what the company does without is
// for the node to read on the record as it goes; and a start or a restart with nothing of the removal.
//
// Mutations: force its stop by either word; hurry its start, or its restart; tell it to stop as anybody would.
func TestWhatARemovalTellsItsNode(t *testing.T) {
	t.Parallel()
	is := coord.NodeRemoval{Node: "node-c", By: grace.Name, ByKind: grace.Kind, OperatorID: grace.OperatorID, Now: true, WithoutRoles: "mail", WithoutCopies: true}
	for op, want := range map[NodeOp]NodeOrder{NodeStop: {Op: NodeStop, Now: true, Removes: true, By: grace}, NodeStart: {Op: NodeStart, By: grace},
		NodeRestart: {Op: NodeRestart, By: grace}} {
		if got := removalOrder(is, op); got != want {
			t.Errorf("to %s it is told %+v, want %+v", op, got, want)
		}
	}
}

// ONE THAT CAN'T CATCH UP IS SAID TO ONCE THAT TAKES TOO LONG, and for as long as it does: until then it is only on its way, and nobody has
// anything to do about it.
//
// Mutations: say it at once; never say it; say it anew at each look, or only at one of them.
func TestANodeThatCannotCatchUpIsSaidTo(t *testing.T) {
	t.Parallel()
	const back = "node-c"
	f := &removalFleet{seenFleet: seenFleet{evicted: map[string]int{back: 3}}, refuses: map[removalDeed]error{
		removalReadmits: &statelog.ReadmissionRefusal{NodeID: back, Domain: "iam"}}}
	d, records := f.duty()
	now := time.Now()
	d.clock = func() fleettime.Clock { return fleettime.New(func() time.Time { return now }, nil) }
	asksFor(t, records, func(is *coord.NodeRemoval) { is.Step, is.Since = coord.RemovalReturns, d.clock().Started() }, back)
	const late = "node-c has yet to catch up with the others, and hasn't in 10m: see `crewlet retention status`"
	var said time.Time
	for i, at := range []struct {
		after time.Duration
		waits string
	}{{after: time.Second}, {after: NodeReturnWait() - 2*time.Second}, {after: 2 * time.Second, waits: late}, {after: time.Second, waits: late},
		{after: NodeReturnWait(), waits: late}} {
		now = now.Add(at.after)
		if _, err := d.look(t.Context()); err != nil {
			t.Fatal(err)
		}
		is := removalOf(t, records, back)
		if is.Waits != at.waits {
			t.Fatalf("after look %d it waits for %q, want %q", i+1, is.Waits, at.waits)
		}
		if since := is.Since.Shown(); is.Waits != "" && said.IsZero() {
			said = since
		} else if is.Waits != "" && !since.Equal(said) {
			t.Errorf("after look %d it waits since %v, want %v still", i+1, since, said)
		}
	}
	f.refuses = nil
	if _, err := d.look(t.Context()); err != nil || !slices.Equal(f.did, []string{"readmit node-c"}) || removalOf(t, records, back).Waits != "" {
		t.Errorf("once it has caught up it did %q (%v) and waits for %q", f.did, err, removalOf(t, records, back).Waits)
	}
}

// A LATER REMOVAL OF A NODE STARTS ANEW: neither how its copies came along the time before nor what it was told then says anything of this
// one.
//
// Mutations: keep the streams as they were seen while no node goes; keep what a node was told once it is back.
func TestALaterRemovalStartsAnew(t *testing.T) {
	t.Parallel()
	const goes, other = "node-c", "node-d" // The other one is out all the while, so that there is a removal to look at.
	f := &removalFleet{lands: 100, seenFleet: seenFleet{data: []string{"node-a", "node-b", goes, other}, stopped: []string{other}, left: []string{other},
		counted: map[string]int{other: 0}, streams: []jetstream.FleetStream{goesFrom(goes, "node-b", keptOn("A", 10, goes))}}}
	d, records := f.duty()
	now := time.Now()
	d.clock = func() fleettime.Clock { return fleettime.New(func() time.Time { return now }, nil) }
	looks := func() {
		t.Helper()
		if _, err := d.look(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	asksFor(t, records, func(is *coord.NodeRemoval) { is.Step = coord.RemovalOut }, other)
	asksFor(t, records, nil, goes)
	looks()
	if gone, err := records.DropNodeRemoval(t.Context(), goes, removalOf(t, records, goes).Version); err != nil || !gone {
		t.Fatalf("take it back: %v, %v", gone, err)
	}
	now = now.Add(time.Hour)
	looks()
	asksFor(t, records, nil, goes)
	looks()
	if is := removalOf(t, records, goes); is.Waits != "" || len(f.did) != 0 {
		t.Errorf("with a copy on its way since a moment ago it did %q and waits for %q", f.did, is.Waits)
	}

	f.streams = nil
	looks()
	cameTo(t, records, goes, coord.RemovalReturns)
	looks()
	f.away = finishes(goes, "ceo still works there.") // Somebody else stops it.
	asksFor(t, records, nil, goes)
	looks()
	if want := []string{"stop node-c for ada", "stop node-c for ada"}; !slices.Equal(f.did, want) {
		t.Errorf("removed twice, it was told %q, want %q", f.did, want)
	}
}

// A REQUEST IS TAKEN UP AS IT IS MADE, until the node stops: nobody waits for the next look.
//
// Mutations: leave the watch out; go on after the stop.
func TestARemovalIsTakenUpAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &removalFleet{seenFleet: seenFleet{data: []string{"node-a", "node-b", "node-c", "node-d"}}}
		f.as = func() { f.away = finishes("node-c", "") } // Which it says before it answers the stop.
		d, records := f.duty()
		d.start(t.Context())
		time.Sleep(nodeRemovalsLook + nodeRemovalsLook/2) // Halfway to the next look.
		asksFor(t, records, nil, "node-c")
		synctest.Wait()
		want := []string{"stop node-c for ada"}
		if !slices.Equal(f.did, want) {
			t.Errorf("a request has it do %q, want %q at once", f.did, want)
		}
		d.loop.stop()
		asksFor(t, records, nil, "node-d")
		time.Sleep(2 * nodeRemovalsLook)
		if !slices.Equal(f.did, want) {
			t.Errorf("after the stop it did %q", f.did)
		}
	})
}

// ONE THAT WAS OUT GOES ONCE MORE WHERE IT CAME BACK BY ITSELF, or where a log counts it that a newer build added.
//
// Mutation: be done with it once it was out.
func TestOneThatWasOutGoesOnceMoreWhereItCameBack(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		fleet seenFleet
		node  string // node-c where it is ""
		did   string
	}{
		"it runs":               {fleet: seenFleet{counted: map[string]int{"node-c": 0}}, did: "stop node-c for ada"},
		"it runs seats alone":   {fleet: seenFleet{seats: []string{"node-s"}}, node: "node-s", did: "stop node-s for ada"},
		"the broker counts it":  {fleet: seenFleet{stopped: []string{"node-c"}, counted: map[string]int{"node-c": 0}}, did: "leave node-c"},
		"another log counts it": {fleet: seenFleet{stopped: []string{"node-c"}, left: []string{"node-c"}, counted: map[string]int{"node-c": 1}}, did: "evict node-c"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := &removalFleet{seenFleet: tc.fleet}
			d, records := f.duty()
			asksFor(t, records, func(is *coord.NodeRemoval) { is.Step = coord.RemovalOut }, cmp.Or(tc.node, "node-c"))
			if next, err := d.look(t.Context()); err != nil || next != nodeRemovalsStep || !slices.Equal(f.did, []string{tc.did}) {
				t.Errorf("it did %q and looks again in %s (%v), want %q", f.did, next, err, tc.did)
			}
		})
	}
}

// WHOM THE LOGS COUNT IS READ OF THE LOGS THEMSELVES by whoever sees to the removals. Nobody else needs it, and a node without the company's data
// couldn't tell.
//
// Mutations: see to them without it; ask it of every node that looks at the fleet; go by the nodes that have a row.
func TestWhoSeesToTheRemovalsReadsWhomTheLogsCount(t *testing.T) {
	t.Parallel()
	e, records := askedFleet(t)
	e.backends.Store = evictedOnExecutorLog(t, "node-b", false)
	for _, node := range []string{"node-b", "node-c"} {
		row := coord.NodePositions{NodeID: node, Domains: map[string]coord.DomainPosition{executordomain.Domain{}.Name(): {}}}
		if err := records.PutPositions(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
	seen, err := (removalByEngine{e}).fleetSight(t.Context())
	if err != nil || seen.evicted["node-b"] != 1 || seen.evicted["node-c"] != 0 || seen.counted["node-b"] != 0 || seen.counted["node-c"] != 1 {
		t.Errorf("the logs are read to count %v, and to have evicted %v (%v)", seen.counted, seen.evicted, err)
	}
	e.backends.Store = evictedOnExecutorLog(t, "node-x", false)
	if seen, err := (removalByEngine{e}).fleetSight(t.Context()); err != nil || seen.evicted["node-x"] != 1 {
		t.Errorf("of a node without a row the logs are read to have evicted %v (%v), want it evicted on one", seen, err)
	}
	e.backends.Store = nil
	if _, err := e.fleetSight(t.Context()); err != nil {
		t.Errorf("without the logs it can't see the fleet: %v", err)
	}
	if seen, err := (removalByEngine{e}).fleetSight(t.Context()); err == nil || seen != nil {
		t.Errorf("without the logs it knows whom they count: %+v (%v)", seen, err)
	}
}

// NOBODY IS TAKEN FOR BACK WHOM A LOG MAY STILL HAVE EVICTED: while the logs can't be read, a removal that is taken back stays on record and says
// so, and one that is over stays as it is.
//
// Mutations: go by the fleet without its logs; have every removal wait for that.
func TestNobodyIsBackWhileTheLogsCannotBeRead(t *testing.T) {
	t.Parallel()
	e, records := askedFleet(t)
	e.backends.Store = nil
	for node, step := range map[string]coord.RemovalStep{"node-b": coord.RemovalReturns, "node-c": coord.RemovalOut} {
		asksFor(t, records, func(is *coord.NodeRemoval) { is.Step = step }, node)
		row := coord.NodePositions{NodeID: node, Domains: map[string]coord.DomainPosition{executordomain.Domain{}.Name(): {}}}
		if err := records.PutPositions(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
	was := removalOf(t, records, "node-c")
	d := &nodeRemovalsDuty{node: e.id, records: records, hands: removalByEngine{e}, clock: clockHere}
	if _, err := d.look(t.Context()); err != nil {
		t.Fatal(err)
	}
	if is := removalOf(t, records, "node-b"); is.Step != coord.RemovalReturns || !strings.HasPrefix(is.Waits, "how it stands couldn't be told: ") {
		t.Errorf("one that is had back is on record as %+v", is)
	}
	if is := removalOf(t, records, "node-c"); is.Version != was.Version {
		t.Errorf("one that is out is on record as %+v, after %+v", is, was)
	}
}

// hurried is a store on which somebody has changed a removal since it was read, the first time that this node writes it.
type hurried struct {
	*fleetStore
	change func()
}

func (h *hurried) SetNodeRemoval(ctx context.Context, is coord.NodeRemoval) (coord.NodeRemoval, bool, error) {
	if change := h.change; change != nil {
		h.change = nil
		change()
	}
	return h.fleetStore.SetNodeRemoval(ctx, is)
}

// NOTHING IS DONE FOR A STEP THAT THE RECORD DOESN'T SAY: where somebody took the removal back or hurried it since it was read, the next
// look goes by that.
//
// Mutations: do it and write it afterwards; write over what the record says since.
func TestNothingIsDoneThatTheRecordDoesNotSay(t *testing.T) {
	t.Parallel()
	const goes = "node-c"
	f := &removalFleet{}
	d, records := f.duty()
	asksFor(t, records, nil, goes)
	d.records = &hurried{fleetStore: records, change: func() {
		is := removalOf(t, records, goes)
		is.Now, is.By = true, "grace"
		if _, ok, err := records.SetNodeRemoval(t.Context(), is); err != nil || !ok {
			t.Fatalf("hurry it: %v, %v", ok, err)
		}
	}}
	if _, err := d.look(t.Context()); err != nil || len(f.did) != 0 {
		t.Fatalf("it did %q (%v) for a step that isn't on the record", f.did, err)
	}
	if is := removalOf(t, records, goes); is.Step != coord.RemovalMoves || !is.Now {
		t.Errorf("the record says %q, hurried %v", is.Step, is.Now)
	}
	if _, err := d.look(t.Context()); err != nil || !slices.Equal(f.did, []string{"stop node-c now for grace"}) {
		t.Errorf("the next look did %q (%v)", f.did, err)
	}
}

// WHOEVER DOESN'T HOLD THE DUTY DOES NOTHING, AND KEEPS NOTHING OF WHAT IT KNEW: by the time it holds it again another one may have done
// anything. Nor is it asked for where nobody was removed.
//
// Mutations: look at the removals without it; keep what a node was told.
func TestOnlyWhoHoldsTheDutySeesToTheRemovals(t *testing.T) {
	t.Parallel()
	const goes = "node-c"
	f := &removalFleet{}
	d, records := f.duty()
	asked, held := 0, true
	d.claim = func(context.Context) (bool, error) { asked++; return held, nil }
	if next, err := d.look(t.Context()); err != nil || next != nodeRemovalsLook || asked != 0 {
		t.Fatalf("with nobody removed it asked for the duty %d times, and looks again in %s (%v)", asked, next, err)
	}
	asksFor(t, records, nil, goes)
	for range 2 { // It has the duty for as long as a look, and asks no more often.
		if _, err := d.look(t.Context()); err != nil || asked != 1 || len(f.did) != 1 || len(d.told) != 1 {
			t.Fatalf("it asked %d times, did %q and told %v (%v)", asked, f.did, d.told, err)
		}
		f.away = finishes(goes, "ceo still works there.")
	}
	held, d.claimed = false, time.Time{}
	if next, err := d.look(t.Context()); err != nil || next != nodeRemovalsLook || len(f.did) != 1 || d.told != nil || d.seen != nil {
		t.Errorf("without the duty it did %q, knows of %v and looks again in %s (%v)", f.did, d.told, next, err)
	}
	d.claimed, d.claim = time.Time{}, func(context.Context) (bool, error) { return false, errors.New("store unreachable") }
	if _, err := d.look(t.Context()); err == nil {
		t.Error("a duty that couldn't be asked for is no error")
	}
}

// WHOEVER SEES TO THE REMOVALS HAS ALL THAT THE LOGS SAY OF WHOM THEY COUNT, and is counted by them itself. One that hasn't, or isn't, leaves
// them to another, and gives back the duty that it may hold: by its own rows a node that is evicted may be one that never was. A copy that is
// wrong stays so until somebody acts, which is said as a warning. One that is out of service since its log has the node evicted is said as that:
// nobody can put the copy right.
//
// Mutations: say each copy that is out as wrong; say the eviction before another copy that is wrong; take one that is out for an eviction that
// is over for one that serves; ask whether a copy is wrong and not whether it has caught up, or say the one as the other; ask it of the log that carries no
// evictions; have one see to them that a log evicted; keep the duty.
func TestWhoSeesToTheRemovalsKnowsWhomTheLogsCount(t *testing.T) {
	t.Parallel()
	executorName := executordomain.Domain{}.Name()
	evictedBesideAWrongCopy := faultyOn(statelog.RefuseEvicted, executorName)
	evictedBesideAWrongCopy.domains[trackerName] = wrongOn(trackerName).domains[trackerName]
	for name, tc := range map[string]struct {
		copies  copyVerdict
		evicted string // by one of the logs
		leaves  bool
		said    slog.Level
		since   string
	}{
		"it has all of them": {copies: soundCopy()},
		"it is evicted, and its copy is out for that": {copies: faultyOn(statelog.RefuseEvicted, executorName), evicted: "node-a", leaves: true,
			said: slog.LevelDebug, since: "it is evicted itself"},
		"the same, and another copy is wrong": {copies: evictedBesideAWrongCopy, evicted: "node-a", leaves: true, said: slog.LevelWarn,
			since: "its copy of the " + trackerName + " log is out of service"},
		"a copy is out for an eviction that is over": {copies: faultyOn(statelog.RefuseEvicted, executorName), leaves: true, said: slog.LevelWarn,
			since: "its copy of the " + executorName + " log is out of service"},
		"one is to catch up":                       {copies: laggingOn(iamdomain.Domain{}.Name()), leaves: true, said: slog.LevelDebug},
		"one that carries no evictions is":         {copies: laggingOn(usageName)},
		"it is evicted itself":                     {copies: soundCopy(), evicted: "node-a", leaves: true, said: slog.LevelDebug},
		"another node is evicted by one of them":   {copies: soundCopy(), evicted: "node-c"},
		"one is wrong":                             {copies: wrongOn(trackerName), leaves: true, said: slog.LevelWarn},
		"one is wrong, which it is evicted by too": {copies: wrongOn(trackerName), evicted: "node-a", leaves: true, said: slog.LevelWarn},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := &Engine{id: "node-a", backends: &Backends{}}
			if tc.evicted != "" {
				e.backends.Store = evictedOnExecutorLog(t, tc.evicted, false)
			}
			withCore(e)
			e.local = localWith(e, time.Now, func(context.Context, *core) copyVerdict { return tc.copies })
			f, claim := &removalFleet{}, &countingClaim{}
			d, records := f.duty()
			d.claim, d.giveBack, d.declines = claim.claim, claim.giveBack, e.declinesRemovals
			asksFor(t, records, nil, "node-c")
			if next, err := d.look(t.Context()); err != nil || next != nodeRemovalsLook {
				t.Fatalf("it looks again in %s (%v)", next, err)
			}
			if asked, gaveBack := claim.asked.Load() != 0, claim.gaveBack.Load() != 0; asked == tc.leaves || gaveBack != tc.leaves {
				t.Errorf("it asked for the duty: %v, and gave it back: %v, want that it leaves them: %v", asked, gaveBack, tc.leaves)
			}
			if why := e.declinesRemovals(t.Context()); why.level != tc.said || tc.since != "" && why.since != tc.since {
				t.Errorf("it says %q at %s, want %q at %s", why.since, why.level, tc.since, tc.said)
			}
		})
	}
}

// A REMOVAL THAT NOBODY TAKES ON SAYS SO ON ITS RECORD, or no alarm would come of it: once the duty was seen free for as long as a claim of it
// lasts, by one node that leaves the removals to another. What it couldn't read isn't free, and isn't held either.
//
// Mutations: say it at once; take a lease that couldn't be read for one that nobody holds, or begin anew after it; count the time in which the
// removals themselves couldn't be read; say it while another one
// holds the duty; go on counting from before that; write over what a node that runs says already, or leave what one says that doesn't run any
// more; say it of a removal that is over; have a node say it that may never see to them.
func TestARemovalThatNobodyTakesOnSaysSo(t *testing.T) {
	t.Parallel()
	const goes, over, held, unread, unlisted = "node-c", "node-d", "node-b", "?", "!"
	copyOut := copyDeclineReason(t.Context(), nodeRemovalsDecline, func(context.Context, ...string) (string, bool) { return trackerName, true }, nil)
	says := func(node string) string {
		return "nobody has taken it on: " + node + " leaves it to another one, since its copy of the " + trackerName + " log is out of service, and " +
			"`crewlet retention status` there says what to do"
	}
	both := []string{"node-a", "node-b"}
	for name, tc := range map[string]struct {
		looks []string // who holds the duty at each look, one every [nodeRemovalsLook]
		waits string   // what the record says before
		may   []string
		at    int    // the look that writes it, 0 for none
		want  string // what the record says at last
	}{
		"nobody holds the duty":                   {looks: []string{"", "", "", "", ""}, may: both, at: 4, want: says("node-a")},
		"the last holder waited for something":    {looks: []string{"", "", "", ""}, waits: "room", may: both, at: 4, want: says("node-a")},
		"another one holds it":                    {looks: []string{held, held, held, held, held}, waits: "room", may: both, want: "room"},
		"another one held it in between":          {looks: []string{"", "", held, "", "", "", ""}, may: both, at: 7, want: says("node-a")},
		"the lease can't be read for a while":     {looks: []string{"", "", unread, "", "", ""}, may: both, at: 6, want: says("node-a")},
		"the removals can't be read for a while":  {looks: []string{"", "", unlisted, unlisted, "", "", ""}, may: both, at: 7, want: says("node-a")},
		"the lease can't be read":                 {looks: []string{unread, unread, unread, unread, unread}, may: both},
		"another one that runs says so":           {looks: []string{"", "", "", "", ""}, waits: says("node-b"), may: both, want: says("node-b")},
		"another one that is gone said so":        {looks: []string{"", "", "", ""}, waits: says("node-b"), may: both[:1], at: 4, want: says("node-a")},
		"one that another's name begins said so":  {looks: []string{"", "", "", ""}, waits: says("node-bb"), may: both, at: 4, want: says("node-a")},
		"it may never see to the removals itself": {looks: []string{"", "", "", "", ""}, may: both[1:]},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := &removalFleet{may: tc.may}
				d, records := f.duty()
				d.declines = func(context.Context) declineReason { return copyOut }
				d.claim = func(context.Context) (bool, error) { t.Error("it asks for the duty"); return false, nil }
				by := ""
				d.holder = func(context.Context) (string, error) {
					if by == unread {
						return "", errors.New("store unreachable")
					}
					return by, nil
				}
				d.records = &unlistedRemovals{fleetStore: records, now: func() bool { return by == unlisted }}
				asksFor(t, records, func(is *coord.NodeRemoval) { is.Waits = tc.waits }, goes)
				asksFor(t, records, func(is *coord.NodeRemoval) { is.Step = coord.RemovalOut }, over)
				was, out := removalOf(t, records, goes), removalOf(t, records, over)
				wrote := 0
				for i, holds := range tc.looks {
					by = holds
					if next, err := d.look(t.Context()); next != nodeRemovalsLook || (err != nil) != (by == unread || by == unlisted) {
						t.Fatalf("look %d is answered %v, and the next comes in %s", i+1, err, next)
					}
					if is := removalOf(t, records, goes); is.Version != was.Version {
						was, wrote = is, wrote*10+i+1
					}
					time.Sleep(nodeRemovalsLook)
				}
				if wrote != tc.at || was.Waits != tc.want {
					t.Errorf("it was written at look %d, and says %q, want at %d and %q", wrote, was.Waits, tc.at, tc.want)
				}
				if is := removalOf(t, records, over); is.Version != out.Version || len(f.did) != 0 {
					t.Errorf("one that is over says %+v, and it did %q", is, f.did)
				}
			})
		})
	}
}

// unlistedRemovals is a coordination store whose removals can't be read while now says so.
type unlistedRemovals struct {
	*fleetStore
	now func() bool
}

func (u *unlistedRemovals) NodeRemovals(ctx context.Context) ([]coord.NodeRemoval, error) {
	if u.now() {
		return nil, errors.New("store unreachable")
	}
	return u.fleetStore.NodeRemovals(ctx)
}

// WHOEVER TAKES THE DUTY HAS THE LAST WORD: what a node writes that found it free goes over nothing that was written since it read the record,
// and is gone once somebody sees to the removal.
//
// Mutations: write whatever the record says by then; keep the word of nobody.
func TestWhoTakesARemovalOnHasTheLastWord(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const goes = "node-c"
		f := &removalFleet{may: []string{"node-a"}}
		d, records := f.duty()
		leaves := declineReason{key: "copy", since: "its copy is out", ends: "somebody has to help"}
		d.declines = func(context.Context) declineReason { return leaves }
		d.holder = func(context.Context) (string, error) { return "", nil }
		asksFor(t, records, nil, goes)
		d.free.span = nodeRemovalsDutyTTL
		d.records = &hurried{fleetStore: records, change: func() {
			is := removalOf(t, records, goes)
			is.Waits = "room"
			if _, ok, err := records.SetNodeRemoval(t.Context(), is); err != nil || !ok {
				t.Fatalf("have another one write: %v, %v", ok, err)
			}
		}}
		if _, err := d.look(t.Context()); err != nil || removalOf(t, records, goes).Waits != "room" {
			t.Errorf("over the word of who took it it wrote %q (%v)", removalOf(t, records, goes).Waits, err)
		}
		if _, err := d.look(t.Context()); err != nil || !strings.HasPrefix(removalOf(t, records, goes).Waits, nobodyTook+"node-a ") {
			t.Fatalf("the premise: the next look has it say %q (%v)", removalOf(t, records, goes).Waits, err)
		}
		leaves = declineReason{}
		if _, err := d.look(t.Context()); err != nil || len(f.did) != 1 || removalOf(t, records, goes).Waits != "" || d.free != (seenFree{}) {
			t.Errorf("once it sees to it it did %q, and the record says %q (%v)", f.did, removalOf(t, records, goes).Waits, err)
		}
	})
}
