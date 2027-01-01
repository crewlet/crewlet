package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
	"github.com/crewlet/crewlet/internal/words"
)

// fleetStore is an alias, so that a store which embeds the memory fleet has no field that shadows [coord.Fleet]'s own Fleet method.
type fleetStore = coordmem.Fleet

// grace is another administrator than ada.
var grace = iam.Actor{Name: "grace", Kind: iam.ActorHuman, OperatorID: "op-2"}

// copiesQueue is a node's queue over a broker that keeps streams.
type copiesQueue struct {
	queue.EventQueue
	streams []jetstream.FleetStream
	unread  error
	given   time.Duration // how long the last look had, as it began
}

func (q *copiesQueue) FleetStreams(ctx context.Context) ([]jetstream.FleetStream, error) {
	if until, is := ctx.Deadline(); is {
		q.given = time.Until(until) //fixedwait:measure how long the look may take, never how long it took
	}
	return q.streams, q.unread
}
func (q *copiesQueue) MoveCopy(context.Context, string, string) error {
	return errors.New("nobody asks it to")
}

// removalStore is a fleet's store that fails at a removal as a case says.
type removalStore struct {
	*fleetStore
	unread, unanswered error
	moves              int // how often somebody else writes the record first
}

func (s *removalStore) NodeRemovals(ctx context.Context) ([]coord.NodeRemoval, error) {
	if s.unread != nil {
		return nil, s.unread
	}
	return s.fleetStore.NodeRemovals(ctx)
}

func (s *removalStore) NodeRemoval(ctx context.Context, node string) (coord.NodeRemoval, bool, error) {
	if s.unread != nil {
		return coord.NodeRemoval{}, false, s.unread
	}
	return s.fleetStore.NodeRemoval(ctx, node)
}

func (s *removalStore) SetNodeRemoval(ctx context.Context, is coord.NodeRemoval) (coord.NodeRemoval, bool, error) {
	if s.unanswered != nil {
		return coord.NodeRemoval{}, false, s.unanswered
	}
	if s.moves--; s.moves >= 0 {
		return coord.NodeRemoval{}, false, nil
	}
	return s.fleetStore.SetNodeRemoval(ctx, is)
}

// askedFleet is a fleet of fleetServers, each a data node with every role and one of the broker's servers, which keeps streams, and the
// first of them, which is asked. It runs no state log, so that no node lacks any.
func askedFleet(t *testing.T, streams ...jetstream.FleetStream) (*Engine, *removalStore) {
	t.Helper()
	return askedFleetBut(t, "", streams...)
}

// askedFleetBut is that fleet once the node called down is, without a word.
func askedFleetBut(t *testing.T, down string, streams ...jetstream.FleetStream) (*Engine, *removalStore) {
	t.Helper()
	return askedFleetWith(t, down, nil, streams...)
}

// askedFleetWith is that where some of the nodes have only the roles that roles says.
func askedFleetWith(t *testing.T, down string, roles map[string][]placement.NodeRole, streams ...jetstream.FleetStream) (*Engine, *removalStore) {
	t.Helper()
	fleet, seen := newBrokerFleet(t), &fakeMember{group: groupOf(fleetServers...)}
	for i, node := range fleetServers {
		if seen.group.Peers[i].Offline = node == down; node == down {
			continue
		}
		one := shortcopy.Member{Node: node, Limit: -1, Copies: map[string]shortcopy.Copy{}}
		for _, s := range streams {
			one.Copies[s.Name] = shortcopy.Copy{Last: s.Last, Whole: true}
		}
		seen.stores = append(seen.stores, one)
	}
	for _, node := range fleetServers {
		has, some := roles[node]
		if !some {
			has = everyRole
		}
		if node != down {
			fleet.node(t, member(node, has...), seen)
		}
	}
	e, records := fleet.engine(fleetServers[0]), &removalStore{fleetStore: fleet.record}
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "company.db"), store.Options{}, 1)
	e.boot, e.backends.Store, e.backends.Fleet = &config.Bootstrap{}, db, records
	e.core.Store(&core{nodeID: e.id, log: &stateLog{logs: newLogSet(nil), fleet: records}})
	e.backends.Queue = &copiesQueue{EventQueue: e.backends.Queue, streams: streams}
	return e, records
}

// NO COPY LEAVES WITH A NODE BY THE FIRST WORD ALONE that the others' are whole. Another server that holds one may have found them short,
// so each of those is heard before.
//
// Mutation: ask nobody more once one calls them whole.
func TestARemovalHearsWhoFoundTheOthersCopiesShort(t *testing.T) {
	t.Parallel()
	const goes = "node-c"
	s := keptOn("A", 10, fleetServers...)
	e, _ := askedFleet(t, s)
	others, is := e.backends.broker.(*fakeMember)
	if !is {
		t.Fatalf("the broker is a %T", e.backends.broker)
	}
	own := &fakeMember{group: others.group}
	for i, m := range others.stores {
		own.stores = append(own.stores, m)
		others.stores[i].Copies = map[string]shortcopy.Copy{s.Name: {Last: s.Last, Short: m.Node != goes}}
	}
	e.backends.broker = own
	fleet, err := e.fleetSight(t.Context())
	if err == nil {
		err = e.copiesOn(t.Context(), fleet, goes)
	}
	if err != nil {
		t.Fatal(err)
	}
	if why := fleet.servers.unsure(s, raftpeer.IDOf(goes)); !strings.Contains(why, "isn't known to hold all that the others do") {
		t.Errorf("%s may take its copy along (%q), though it found the others short", goes, why)
	}
}

// A REMOVAL IS KEPT AS IT WAS ASKED FOR, once: nothing is where it is only checked, one that is under way stays as it is, and whoever has it
// hurried is who it goes on for, with the time it was asked for, the operation that its evictions go by and what it waits for as they were. A
// loss that there isn't is on no record, and whoever would have it is told so.
//
// Mutations: keep one that is only checked; start one over that is under way; leave whoever asked first with what somebody else had it
// go past; mint another operation; have it wait for nothing once it is hurried; keep a loss that there isn't, as it begins or later.
func TestARemovalIsKeptAsItWasAskedFor(t *testing.T) {
	t.Parallel()
	const goes = "node-c"
	e, records := askedFleet(t, keptOn("A", 10, goes))
	removals := e.NodeRemovals()
	said, err := removals.Remove(t.Context(), NodeRemovalAsk{Node: goes, Check: true, By: ada})
	if err != nil || said.Again || said.Removal.Step != coord.RemovalMoves || said.Removal.Copies != 1 || said.Bytes != 10 || len(said.Warnings) == 0 {
		t.Fatalf("checked, it comes to %+v (%v)", said, err)
	}
	if _, found, err := records.NodeRemoval(t.Context(), goes); err != nil || found {
		t.Fatalf("one that was only checked is on record: %v (%v)", found, err)
	}
	if said, err = removals.Remove(t.Context(), NodeRemovalAsk{Node: goes, WithoutRoles: true, WithoutCopies: true, By: ada}); err != nil || said.Again ||
		said.Bytes != 10 {
		t.Fatalf("asked for, it comes to %+v (%v)", said, err)
	}
	is := removalOf(t, records, goes)
	if is.Step != coord.RemovalMoves || is.Copies != 1 || is.By != ada.Name || is.OperatorID != ada.OperatorID || is.Now || is.WithoutRoles != "" ||
		is.WithoutCopies || is.At.IsZero() {
		t.Errorf("the record says %+v", is)
	}
	if said, err = removals.Remove(t.Context(), NodeRemovalAsk{Node: goes, By: grace}); err != nil || !said.Again || said.Removal.By != ada.Name ||
		len(said.Warnings) != 0 {
		t.Errorf("asked for once more, it is %+v (%v)", said, err)
	}
	if said, err = removals.Remove(t.Context(), NodeRemovalAsk{Node: goes, WithoutRoles: true, WithoutCopies: true, By: grace}); err != nil || !said.Again ||
		said.Removal.By != ada.Name || len(said.Warnings) != 2 {
		t.Errorf("asked for once more without what there isn't, it is %+v (%v)", said, err)
	}
	if again := removalOf(t, records, goes); again.Version != is.Version {
		t.Errorf("asked for once more, the record says %+v, want it as it was", again)
	}
	is.Waits = "A can't leave it yet: node-b is full"
	if _, ok, err := records.SetNodeRemoval(t.Context(), is); err != nil || !ok {
		t.Fatalf("have it wait: %v, %v", ok, err)
	}
	if said, err = removals.Remove(t.Context(), NodeRemovalAsk{Node: goes, Now: true, By: grace}); err != nil || !said.Again || !said.Removal.Now {
		t.Errorf("hurried, it is %+v (%v)", said, err)
	}
	hurried := removalOf(t, records, goes)
	if !hurried.Now || hurried.WithoutRoles != "" || hurried.WithoutCopies || hurried.By != grace.Name || hurried.OperatorID != grace.OperatorID ||
		hurried.OpID != is.OpID || !hurried.At.Equal(is.At) || hurried.Step != is.Step || hurried.Waits != is.Waits || !hurried.Since.Equal(is.Since) {
		t.Errorf("hurried, the record says %+v, want %+v for grace", hurried, is)
	}
}

// NO NODE GOES BY WHOSE COPY ANOTHER THAT RUNS GOES, as that one says of itself: the streams come down to as many copies as there are servers.
//
// Mutation: judge a removal without what the nodes say of themselves.
func TestNoNodeGoesByWhoseCopyAnotherGoes(t *testing.T) {
	t.Parallel()
	e, records := askedFleet(t)
	fleet := &brokerFleet{leases: e.backends.Coord.(*coordmem.Backend), record: records.fleetStore}
	fleet.restsOn(t, "node-b", 3)
	_, err := e.NodeRemovals().Remove(t.Context(), NodeRemovalAsk{Node: "node-c", WithoutRoles: true, WithoutCopies: true, By: ada})
	if refused, is := errors.AsType[*RemovalRefused](err); !is || refused.Unless != "" || len(refused.Whys) != 1 ||
		!strings.HasPrefix(refused.Whys[0], `Each stream would be kept in 2 copies, and "node-b" acknowledges a write`) {
		t.Errorf("it is refused with %+v (%v)", refused, err)
	}
	fleet.restsOn(t, "node-b", 0)
	if _, err = e.NodeRemovals().Remove(t.Context(), NodeRemovalAsk{Node: "node-c", By: ada}); err != nil {
		t.Errorf("once node-b goes by none it is refused: %v", err)
	}
}

// ONE UNDER WAY GOES PAST WHAT ONLY THE NODE HAS ONCE SOMEBODY SAYS SO, who is told by name what that is, before it is kept and as it is. It
// waits for nothing from then on that anybody knows of, and the word for its roles is none for its copies.
//
// Mutations: take either word for the other; keep what is only checked; leave it waiting; name nothing; say of what was given up that it isn't.
func TestARemovalUnderWayGoesPastALossOnceSomebodySaysSo(t *testing.T) {
	t.Parallel()
	const goes = "node-c"
	e, records := askedFleetBut(t, goes, keptOn("A", 10, goes))
	removals := e.NodeRemovals()
	asksFor(t, records, func(is *coord.NodeRemoval) {
		is.Waits, is.Unless = "node-c is down, and nothing else has a copy of A", coord.LosesCopies
	}, goes)
	was := removalOf(t, records, goes)
	said, err := removals.Remove(t.Context(), NodeRemovalAsk{Node: goes, WithoutRoles: true, By: grace})
	if err != nil || said.Removal.WithoutRoles || said.Removal.WithoutCopies || len(said.Warnings) != 1 || !strings.HasPrefix(said.Warnings[0], "No role is given up") {
		t.Errorf("without its roles, it is %+v (%v)", said, err)
	}
	for _, check := range []bool{true, false} {
		if now := removalOf(t, records, goes); now.Version != was.Version {
			t.Fatalf("the record says %+v already, want %+v", now, was)
		}
		said, err = removals.Remove(t.Context(), NodeRemovalAsk{Node: goes, WithoutCopies: true, Check: check, By: grace})
		if err != nil || !said.Again || !said.Removal.WithoutCopies || said.Removal.Waits != "" || said.Removal.Unless != "" ||
			!slices.Equal(said.Warnings, []string{"node-c is down, and nothing else has a copy of A.", "Whatever only node-c has is lost for good then."}) {
			t.Errorf("without its copies, checked: %v, it is %+v (%v)", check, said, err)
		}
	}
	is := removalOf(t, records, goes)
	if !is.WithoutCopies || is.WithoutRoles != "" || is.Waits != "" || is.Unless != "" || is.By != grace.Name || is.OpID != was.OpID {
		t.Errorf("the record says %+v, after %+v", is, was)
	}
	said, err = removals.Remove(t.Context(), NodeRemovalAsk{Node: goes, WithoutCopies: true, By: ada})
	if now := removalOf(t, records, goes); err != nil || len(said.Warnings) != 0 || now.Version != is.Version {
		t.Errorf("asked for what was given up already it says %q (%v), and the record %+v", said.Warnings, err, now)
	}
}

// ONCE SOMEBODY GAVE UP WHAT A DEAD NODE HAS, THE ANSWER SAYS WHAT HOLDS IT UP NOW, and nothing of what did while the node ran: that every node
// which could see to it asks about a log. Of one that is out there is nothing left to see to.
//
// Mutations: leave it unsaid; say it of one that is out; leave it waiting for what the record says from before.
func TestOnceWhatADeadNodeHasIsGivenUpTheAnswerSaysWhatHoldsItUpNow(t *testing.T) {
	t.Parallel()
	const goes = "node-c"
	for step, asks := range map[coord.RemovalStep]bool{coord.RemovalMoves: true, coord.RemovalLeaves: true, coord.RemovalStops: false, coord.RemovalOut: true} {
		t.Run(fmt.Sprintf("%s, the others ask: %v", step, asks), func(t *testing.T) {
			t.Parallel()
			e, records := askedFleetBut(t, goes, keptOn("A", 10, goes))
			var others []words.Said
			for _, node := range fleetServers {
				if node == goes {
					continue
				}
				others = append(others, words.Said(node))
				if err := records.PutPositions(t.Context(), coord.NodePositions{NodeID: node, At: time.Now().UTC(),
					Domains: map[string]coord.DomainPosition{"kb": {Asks: &asks}}}); err != nil {
					t.Fatal(err)
				}
			}
			asksFor(t, records, func(is *coord.NodeRemoval) {
				is.Step, is.Waits = step, "it had read KB up to record 90, which the log doesn't hold: re-anchor that log on it, or stop it"
			}, goes)
			said, err := e.NodeRemovals().Remove(t.Context(), NodeRemovalAsk{Node: goes, WithoutCopies: true, By: grace})
			if err != nil {
				t.Fatal(err)
			}
			unseen := slices.ContainsFunc(said.Warnings, func(warning string) bool {
				return strings.HasPrefix(warning, "Nobody sees to it yet: "+words.And(others)+" had read more")
			})
			if want := asks && step != coord.RemovalOut; unseen != want {
				t.Errorf("it says %q, so that nobody sees to it: %v, want %v", said.Warnings, unseen, want)
			}
			if is := removalOf(t, records, goes); !is.WithoutCopies || is.Waits != "" || said.Removal.Waits != "" {
				t.Errorf("then the record says %+v, and the answer %+v", is, said.Removal)
			}
		})
	}
}

// A ROLE THAT ONLY THE NODE HAS SINCE IS GIVEN UP BY ITSELF, beside those that were: whoever gives it up is told of that one, it goes on from what
// it waits for only where that was its role, and to give up once more what is given up changes nothing.
//
// Mutations: take the word for one role for the next; forget the first; have it wait for nothing that it waits for still; write what is so already.
func TestARoleThatOnlyTheNodeHasSinceIsGivenUpByItself(t *testing.T) {
	t.Parallel()
	const goes = "node-c"
	for _, unless := range []coord.RemovalLoss{coord.LosesRoles, ""} {
		t.Run("waits for "+string(unless), func(t *testing.T) {
			t.Parallel()
			others := []placement.NodeRole{placement.RoleData, placement.RoleIngress, placement.RoleWorkers}
			e, records := askedFleetWith(t, "", map[string][]placement.NodeRole{"node-a": others, "node-b": others})
			removals := e.NodeRemovals()
			asksFor(t, records, func(is *coord.NodeRemoval) {
				is.WithoutRoles, is.Waits, is.Unless = "mail", "somebody has to see to it", unless
			}, goes)
			said, err := removals.Remove(t.Context(), NodeRemovalAsk{Node: goes, WithoutRoles: true, By: grace})
			is := removalOf(t, records, goes)
			if err != nil || !slices.Equal(said.Warnings, []string{`No other node that takes work has the role "seats", and the company does without from then on.`}) ||
				is.WithoutRoles != "mail,seats" || (is.Waits == "") != (unless != "") || is.Unless != "" || is.By != grace.Name {
				t.Errorf("it is %+v (%v), and the record says %+v", said, err, is)
			}
			said, err = removals.Remove(t.Context(), NodeRemovalAsk{Node: goes, WithoutRoles: true, By: ada})
			if err != nil || len(said.Warnings) != 0 || removalOf(t, records, goes).Version != is.Version {
				t.Errorf("once more it is %+v (%v), and the record says %+v", said, err, removalOf(t, records, goes))
			}
		})
	}
}

// A NODE IS HAD BACK ONCE SOMEBODY REMOVED IT, wherever its removal stands, and nothing of that goes with it: it is asked for anew, by
// another operation, and removing the node again starts over.
//
// Mutations: have one back that nobody removed; keep a loss, what it waited for or the operation; have it returned again and again.
func TestANodeIsHadBackThatSomebodyRemoved(t *testing.T) {
	t.Parallel()
	const goes = "node-c"
	e, records := askedFleet(t)
	removals := e.NodeRemovals()
	if _, err := removals.Readmit(t.Context(), goes, ada); !errors.Is(err, ErrNodeNotRemoved) {
		t.Errorf("having back one that nobody removed ends with %v", err)
	}
	asksFor(t, records, func(is *coord.NodeRemoval) {
		is.Step, is.Now, is.WithoutRoles, is.WithoutCopies, is.StaysOut, is.Copies = coord.RemovalStops, true, "mail", true, true, 2
		is.Waits, is.Unless, is.Behind = "ceo still works there", coord.LosesRoles, "node-b"
		is.Extra = map[string]json.RawMessage{"drains_for": json.RawMessage(`"90s"`)} // By a newer node.
	}, goes)
	was := removalOf(t, records, goes)
	view, err := removals.Readmit(t.Context(), goes, grace)
	is := removalOf(t, records, goes)
	if err != nil || view.Step != coord.RemovalReturns || view.By != grace.Name {
		t.Errorf("it is had back as %+v (%v)", view, err)
	}
	if is.Step != coord.RemovalReturns || is.By != grace.Name || is.Now || is.WithoutRoles != "" || is.WithoutCopies || is.Copies != 0 || is.Waits != "" ||
		is.Unless != "" || is.Behind != "" || is.StaysOut || is.OpID == was.OpID ||
		!is.At.After(was.At) { //fixedwait:stated the instants the two records carry
		t.Errorf("the record says %+v, after %+v", is, was)
	}
	if _, err := removals.Readmit(t.Context(), goes, ada); err != nil || removalOf(t, records, goes).Version != is.Version {
		t.Errorf("had back once more (%v), the record says %+v", err, removalOf(t, records, goes))
	}
	if said, err := removals.Remove(t.Context(), NodeRemovalAsk{Node: goes, By: ada}); err != nil || said.Again {
		t.Errorf("removed again, it is %+v (%v)", said, err)
	}
	if again := removalOf(t, records, goes); again.Step != coord.RemovalMoves || again.OpID == is.OpID || again.By != ada.Name ||
		string(again.Extra["drains_for"]) != `"90s"` {
		t.Errorf("removed again, the record says %+v", again)
	}
}

// WHAT KEEPS A REQUEST FROM ITS ANSWER IS SAID AS WHAT IT IS: a record that the duty writes meanwhile has it asked again, and one that never
// holds still, one that nobody can read and a write that nobody answered are three different things to whoever asked.
//
// Mutations: give up at the first write that comes in between; try for ever; say of a write without an answer that nothing was kept.
func TestARequestAboutARemovalSaysWhatKeptItFromItsAnswer(t *testing.T) {
	t.Parallel()
	const goes = "node-c"
	down := errors.New("coordination timed out")
	for name, tc := range map[string]struct {
		store removalStore
		want  error
		back  error // of a readmission, nil for want
	}{
		"nothing":                       {},
		"it is written meanwhile":       {store: removalStore{moves: removalTries - 1}},
		"it is written again and again": {store: removalStore{moves: removalTries}, want: ErrRemovalMoved},
		"it can't be read":              {store: removalStore{unread: down}, want: ErrRemovalUnjudged, back: ErrRemovalUnread},
		"nobody answers":                {store: removalStore{unanswered: down}, want: ErrRemovalUnanswered},
	} {
		for what, asks := range map[string]func(*NodeRemovals) error{
			"remove": func(r *NodeRemovals) error {
				_, err := r.Remove(t.Context(), NodeRemovalAsk{Node: goes, By: ada})
				return err
			},
			"readmit": func(r *NodeRemovals) error { _, err := r.Readmit(t.Context(), goes, ada); return err },
		} {
			t.Run(name+", to "+what, func(t *testing.T) {
				t.Parallel()
				e, records := askedFleet(t)
				if what == "readmit" {
					asksFor(t, records, nil, goes)
				}
				records.moves, records.unread, records.unanswered = tc.store.moves, tc.store.unread, tc.store.unanswered
				err, want := asks(e.NodeRemovals()), tc.want
				if what == "readmit" && tc.back != nil {
					want = tc.back
				}
				if !errors.Is(err, want) {
					t.Errorf("it ends with %v, want %v", err, want)
				}
				if fault := errors.Join(tc.store.unread, tc.store.unanswered); fault != nil && !errors.Is(err, down) {
					t.Errorf("%v doesn't say why", err)
				}
			})
		}
	}
}

// A NODE IS KNOWN BY ANY RECORD THAT IT KEPT: one without the company's data leaves nothing else once it has died, and holds the fleet up with
// just that ([Engine.fleetSight]).
//
// Mutations: know a node by its position rows alone; leave either of the other two records out.
func TestANodeIsKnownByAnyRecordThatItKept(t *testing.T) {
	t.Parallel()
	e, records := askedFleet(t)
	comesTo := func(node string) error {
		_, err := e.NodeRemovals().Remove(t.Context(), NodeRemovalAsk{Node: node, Check: true, By: ada})
		return err
	}
	for node, keeps := range map[string]func(node string) error{
		"node-x": func(node string) error { return records.PutClock(t.Context(), coord.NodeClock{NodeID: node}) },
		"node-y": func(node string) error {
			return records.PutCaptureStamp(t.Context(), coord.CaptureStampRecord{NodeID: node, CaptureStampVersion: 1})
		},
	} {
		if err := comesTo(node); !errors.Is(err, ErrNodeUnknown) {
			t.Errorf("before it kept anything the removal of %s ends with %v", node, err)
		}
		if err := keeps(node); err != nil {
			t.Fatal(err)
		}
		if err := comesTo(node); err != nil {
			t.Errorf("once it kept one the removal of %s ends with %v", node, err)
		}
	}
}

// HURRIED, IT WAITS ON FOR A LOSS THAT NOBODY GAVE UP, though the other one was given up before: a node may have died since that was asked of it.
//
// Mutation: take either word for the other.
func TestAHurriedRemovalWaitsForALossThatNobodyGaveUp(t *testing.T) {
	t.Parallel()
	const goes = "node-c"
	for _, unless := range coord.RemovalLosses {
		t.Run(string(unless), func(t *testing.T) {
			t.Parallel()
			e, records := askedFleet(t)
			asksFor(t, records, func(is *coord.NodeRemoval) {
				is.Waits, is.Unless = "somebody has to see to it", unless
				if is.WithoutCopies = true; unless == coord.LosesCopies {
					is.WithoutRoles, is.WithoutCopies = "mail", false
				}
			}, goes)
			was := removalOf(t, records, goes)
			said, err := e.NodeRemovals().Remove(t.Context(), NodeRemovalAsk{Node: goes, Now: true, By: grace})
			is := removalOf(t, records, goes)
			if err != nil || !is.Now || is.Waits != was.Waits || is.Unless != unless || !is.Since.Equal(was.Since) || said.Removal.Waits != was.Waits {
				t.Errorf("hurried, it is %+v (%v), and on record %+v, want it to wait as in %+v", said, err, is, was)
			}
		})
	}
}

// ONE THAT WENT BY ITS OWN JUDGEMENT HAD NOTHING THAT THE OTHERS LACK, so nobody gives up later what only had to be made sure of until then.
//
// Mutation: judge it as one that went without a word.
func TestARemovalThatWentGivesNothingUpThatWasOnlyToBeMadeSureOf(t *testing.T) {
	t.Parallel()
	const goes = "node-c"
	for step, lost := range map[coord.RemovalStep]bool{coord.RemovalMoves: true, coord.RemovalLeaves: false} {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			e, records := askedFleetBut(t, goes, keptOn("TWO", 10, "node-a", goes))
			e.backends.broker.(*fakeMember).stores[0].Copies["TWO"] = shortcopy.Copy{Last: 100} // Nobody compared node-a's.
			asksFor(t, records, func(is *coord.NodeRemoval) { is.Step = step }, goes)
			said, err := e.NodeRemovals().Remove(t.Context(), NodeRemovalAsk{Node: goes, WithoutCopies: true, By: grace})
			none := slices.Equal(said.Warnings, []string{"No copy is given up: the others have all that node-c has."})
			if err != nil || said.Removal.WithoutCopies != lost || none == lost || removalOf(t, records, goes).WithoutCopies != lost {
				t.Errorf("without its copies it is %+v (%v), want one given up: %v", said, err, lost)
			}
		})
	}
}

// A STREAM THAT NOBODY LEADS IS NAMED, AND HOLDS UP NO MORE THAN ITSELF: the look at the streams has all the time that it takes for such a one,
// so a node that is down goes past it by the word for that, and the removal is on record. What a request for it takes in all is more.
//
// Mutations: bound the look by what one question to the servers takes; take the unread one for none.
func TestARemovalNamesAStreamThatNobodyLeads(t *testing.T) {
	t.Parallel()
	const goes, unled = "node-c", "no server that leads it answered"
	e, records := askedFleetBut(t, goes, keptOn("A", 10, "node-a", "node-b"),
		jetstream.FleetStream{Name: "CREWLET_AGENT", Unread: errors.New(unled)})
	_, err := e.NodeRemovals().Remove(t.Context(), NodeRemovalAsk{Node: goes, By: ada})
	if refused, is := errors.AsType[*RemovalRefused](err); !is || refused.Unless != coord.LosesCopies ||
		!strings.Contains(strings.Join(refused.Whys, " "), "CREWLET_AGENT") {
		t.Errorf("with a stream that nobody leads it ends with %v", err)
	}
	if given := e.backends.Queue.(*copiesQueue).given; given <= jetstream.FleetLook {
		t.Errorf("the look at the streams has %v, and takes up to %v", given, jetstream.FleetLook)
	}
	if _, err := e.NodeRemovals().Remove(t.Context(), NodeRemovalAsk{Node: goes, WithoutCopies: true, By: ada}); err != nil {
		t.Errorf("without its copies it ends with %v", err)
	}
	if _, found, err := records.NodeRemoval(t.Context(), goes); !found || err != nil {
		t.Errorf("and it is on record: %v, %v", found, err)
	}
	if takes := copiesWait + 2*brokerReadWait + time.Second; NodeRemovalWait() <= takes {
		t.Errorf("a request has %v, and its looks alone take up to %v", NodeRemovalWait(), takes)
	}
}

// WHETHER THE OTHERS COULD GO ON IS JUDGED BY WHOM THE BROKER'S LEADER HEARS, whatever the member that is asked thinks of them: that one calls a
// server that was killed offline only minutes later. Without the leader's word nobody can judge it, and nothing is on record.
//
// Where the store can't be read either, it says which of the two it is, since something else helps then.
//
// Mutations: go by that member's own view; go on without the leader's word; say nothing of the leader where the store is unread; say it
// always, or where the servers only gave no answer; say of any node that the broker counts it.
func TestARemovalGoesByWhomTheLeaderHears(t *testing.T) {
	t.Parallel()
	const goes = "node-c"
	e, records := askedFleet(t)
	seen := e.backends.broker.(*fakeMember)
	led := ledBy(seen.group)
	led.Peers[1].Offline, led.Peers[1].Active = true, new(time.Hour)
	seen.ledAs(func() (jetstream.MetaGroup, error) { return led, nil })
	_, err := e.NodeRemovals().Remove(t.Context(), NodeRemovalAsk{Node: goes, By: ada})
	if refused, is := errors.AsType[*RemovalRefused](err); !is || !strings.Contains(strings.Join(refused.Whys, " "), "without node-c while node-b is down") {
		t.Errorf("while only its leader knows that node-b is down it ends with %v", err)
	}
	for _, streams := range []error{nil, context.DeadlineExceeded} { // Nobody can list them either then.
		// unled is a wait for a leader which ends once anybody has been asked for one.
		unled := func() context.Context {
			ctx, cancel := context.WithCancel(t.Context())
			seen.ledAs(func() (jetstream.MetaGroup, error) {
				cancel()
				return jetstream.MetaGroup{}, jetstream.ErrNoMetaLeader
			})
			return ctx
		}
		fleet, err := e.fleetSight(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		e.backends.Queue.(*copiesQueue).unread = streams
		if err := e.copiesOn(unled(), fleet, goes); !errors.Is(err, jetstream.ErrNoMetaLeader) {
			t.Errorf("while nobody leads, and the streams are listed with %v, a look ends with %v", streams, err)
		}
		if _, err := e.NodeRemovals().Remove(unled(), NodeRemovalAsk{Node: goes, By: ada}); !errors.Is(err, ErrRemovalUnjudged) {
			t.Errorf("while nobody leads, and the streams are listed with %v, it ends with %v", streams, err)
		}
	}
	e.backends.Queue.(*copiesQueue).unread = nil
	ctx, cancel := context.WithCancel(t.Context())
	seen.ledAs(func() (jetstream.MetaGroup, error) {
		cancel()
		return jetstream.MetaGroup{}, errors.New("no such question")
	})
	if _, err := e.FleetBroker().heard(ctx, jetstream.MetaGroup.Settled); err == nil || errors.Is(err, jetstream.ErrNoMetaLeader) {
		t.Errorf("where no server can say who runs, it is taken for one that nobody leads: %v", err)
	}
	if _, found, err := records.NodeRemoval(t.Context(), goes); found || err != nil {
		t.Errorf("and it is on record: %v, %v", found, err)
	}
	records.unread = fmt.Errorf("read the removals: %w", coord.ErrUnavailable)
	for _, nobody := range []error{jetstream.ErrNoMetaLeader, nil} {
		seen.ledAs(func() (jetstream.MetaGroup, error) { return led, nobody })
		_, err := e.NodeRemovals().Remove(t.Context(), NodeRemovalAsk{Node: goes, By: ada})
		if !errors.Is(err, coord.ErrUnavailable) || errors.Is(err, jetstream.ErrNoMetaLeader) != (nobody != nil) ||
			errors.Is(err, ErrStillVotes) != (nobody == nil) {
			t.Errorf("while the store can't be read, and the broker's leader answers with %v, it ends with %v", nobody, err)
		}
	}
	if _, err := e.NodeRemovals().Remove(t.Context(), NodeRemovalAsk{Node: "node-z", By: ada}); errors.Is(err, ErrStillVotes) {
		t.Errorf("of a node that the broker doesn't count it says that its vote is in the way: %v", err)
	}
}

// A REMOVAL IS JUDGED BY WHAT CAN BE READ, OR NOT AT ALL: where the broker's streams can't be, nobody knows what would be lost. WHO HAS THE
// COMPANY'S DATA IS A QUESTION OF ITS OWN, which one that runs waits for, and one that is down goes past by the word for that alone.
//
// Mutations: take streams that can't be read for none, or data that nobody can judge for data that others have.
func TestARemovalIsNotJudgedBlindly(t *testing.T) {
	t.Parallel()
	e, records := askedFleet(t)
	e.backends.Queue.(*copiesQueue).unread = errors.New("no answer in time")
	if _, err := e.NodeRemovals().Remove(t.Context(), NodeRemovalAsk{Node: "node-c", By: ada}); !errors.Is(err, ErrRemovalUnjudged) {
		t.Errorf("with the streams unread it ends with %v", err)
	}
	if _, found, _ := records.NodeRemoval(t.Context(), "node-c"); found {
		t.Error("and it is on record")
	}
	const untold = "hether another node has all of the company's data can't be told"
	e, _ = askedFleet(t)
	e.core.Store(nil)
	if said, err := e.NodeRemovals().Remove(t.Context(), NodeRemovalAsk{Node: "node-c", Check: true, By: ada}); err != nil ||
		!strings.HasPrefix(said.Warnings[0], "It has to wait for something first: w"+untold) {
		t.Errorf("with the data unjudged it comes to %+v (%v)", said, err)
	}
	e, _ = askedFleetBut(t, "node-c")
	if _, err := e.NodeRemovals().Remove(t.Context(), NodeRemovalAsk{Node: "node-c", Check: true, By: ada}); err != nil {
		t.Errorf("one that is down, and has nothing alone, ends with %v", err)
	}
	e.core.Store(nil)
	if err := e.backends.Fleet.PutPositions(t.Context(), coord.NodePositions{NodeID: "node-c", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	_, err := e.NodeRemovals().Remove(t.Context(), NodeRemovalAsk{Node: "node-c", Check: true, By: ada})
	if refused, is := errors.AsType[*RemovalRefused](err); !is || refused.Unless != coord.LosesCopies ||
		!strings.HasPrefix(refused.Whys[0], "node-c is down, and w"+untold) {
		t.Errorf("one that is down, with the data unjudged, ends with %v", err)
	}
}

// THEY ARE LISTED IN THE ORDER IN WHICH THEY WERE ASKED FOR, which is the one that they go in, each with whether nobody can start it.
//
// Mutations: list them by node; keep that to yourself.
func TestTheRemovalsAreListedAsTheyWereAskedFor(t *testing.T) {
	t.Parallel()
	e, records := askedFleet(t)
	asksFor(t, records, func(is *coord.NodeRemoval) {
		if is.Node == "node-c" {
			is.Step = coord.RemovalOut
		}
	}, "node-c", "node-b")
	all, err := e.NodeRemovals().All(t.Context())
	if err != nil || len(all) != 2 || all[0].Node != "node-c" || all[1].Node != "node-b" || !all[0].StaysOut || all[1].StaysOut {
		t.Errorf("the removals are %+v (%v)", all, err)
	}
	records.unread = errors.New("coordination timed out")
	if all, err := e.NodeRemovals().All(t.Context()); err == nil || len(all) != 0 {
		t.Errorf("unread, they are %+v (%v)", all, err)
	}
}

// A MEMBER WHOSE CLUSTER IS ONLY NAMED IS ALONE: with no route port nats-server runs its broker standalone, so there is no group to read
// and nobody else that counts anything. Read as a group that is down, no removal could ever be judged on it.
//
// Mutation: decide a member's group from its cluster's name.
func TestAMemberWhoseClusterIsOnlyNamedIsAlone(t *testing.T) {
	t.Parallel()
	srv, err := jetstream.StartServer(t.Context(), jetstream.Config{StoreDir: brokertest.TempDir(t),
		StoreMaxBytes: brokertest.StoreMaxBytes, ServerName: "node-00", ClusterName: "alone"})
	if err != nil {
		t.Fatalf("start the member: %v", err)
	}
	t.Cleanup(srv.Shutdown)
	db, _ := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "company.db"), store.Options{}, 1)
	e := &Engine{id: "node-00", incarnation: "node-00:boot-1",
		profile:  placement.NodeProfile{ID: "node-00", Roles: placement.Roles(placement.RoleData), Broker: placement.BrokerMember},
		backends: &Backends{Fleet: coordmem.NewFleet(), Coord: coordmem.New(), Store: db, broker: srv}}
	if seen, err := e.fleetSight(t.Context()); err != nil || seen.servers != nil {
		t.Errorf("a solo member sees %+v (%v), want nobody else", seen, err)
	}
}

// NOBODY STARTS A NODE THAT IS TO STAY OUT, and it says who removed it and how it comes back. One that is had back is started as any other
// is, one that was only told to go is told what any other is, and a record that can't be read leaves no node down.
//
// Mutations: start it; refuse its stop, or a restart before it went; refuse a start that nobody could judge.
func TestNobodyStartsANodeThatIsToStayOut(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		op     NodeOp
		step   coord.RemovalStep
		again  bool // whether it was out before, and goes a second time
		unread bool
		out    bool
	}{
		"to start one that is out":         {op: NodeStart, step: coord.RemovalOut, out: true},
		"to restart one that is to go":     {op: NodeRestart, step: coord.RemovalStops},
		"to restart one that went":         {op: NodeRestart, step: coord.RemovalLeaves, out: true},
		"to start one the broker let go":   {op: NodeStart, step: coord.RemovalLeaves, out: true},
		"to restart one that goes again":   {op: NodeRestart, step: coord.RemovalStops, again: true, out: true},
		"to restart one that gives copies": {op: NodeRestart, step: coord.RemovalMoves},
		"to start one that is had back":    {op: NodeStart, step: coord.RemovalReturns},
		"to stop one that goes":            {op: NodeStop, step: coord.RemovalStops},
		"to stop one that went":            {op: NodeStop, step: coord.RemovalLeaves},
		"nobody can say":                   {op: NodeStart, step: coord.RemovalOut, unread: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, records := askedFleet(t)
			asksFor(t, records, func(is *coord.NodeRemoval) { is.Step, is.StaysOut = tc.step, tc.again }, "node-x")
			if tc.unread {
				records.unread = errors.New("coordination timed out")
			}
			_, err := e.FleetNodes().Order(t.Context(), "node-x", NodeOrder{Op: tc.op, By: ada})
			removed, is := errors.AsType[*NodeRemoved](err)
			if is != tc.out {
				t.Fatalf("it ends with %v, want that it was removed: %v", err, tc.out)
			}
			if is && (!strings.Contains(removed.Why(), "node-x was removed from the fleet by ada on ") || !strings.Contains(removed.Why(), "`crewlet fleet readmit node-x`")) {
				t.Errorf("it says %q", removed.Why())
			}
			if !is && !errors.Is(err, ErrNodeNotRunning) {
				t.Errorf("it ends with %v, want that nothing runs it", err)
			}
		})
	}
}

// ONE THAT SOMEBODY REMOVED ISN'T COUNTED AGAIN BY THE LOGS ALONE: it is to stay down, so it takes having the node back. It may be evicted
// once more, which is what its removal does.
//
// Mutation: ask nobody.
func TestARemovedNodeIsNotReadmittedToTheLogsAlone(t *testing.T) {
	t.Parallel()
	var wrote gateWrites
	g, _ := fakeGate(&wrote, nil)
	g.staysOut = func(_ context.Context, node string) error {
		return &NodeRemoved{Removal: coord.NodeRemoval{Node: node, By: ada.Name, At: time.Now()}}
	}
	req := GateRequest{Node: "node-c", OpID: statelog.NewOpID(time.Now(), "removed"), By: gateOperator}
	_, err := g.Readmit(t.Context(), req)
	if _, removed := errors.AsType[*NodeRemoved](err); !removed || len(wrote.sorted()) != 0 {
		t.Errorf("its readmission ends with %v, and wrote %v", err, wrote.sorted())
	}
	if _, err := g.Evict(t.Context(), req); err != nil || len(wrote.sorted()) == 0 {
		t.Errorf("its eviction ends with %v, and wrote %v", err, wrote.sorted())
	}
}

// A NODE WITHOUT THE STATE LOGS CAN'T TELL WHO HAS THE COMPANY'S DATA, and says that instead of that everybody has it.
//
// Mutation: answer with no log at all.
func TestANodeWithoutTheLogsCannotTellWhoHasTheData(t *testing.T) {
	t.Parallel()
	if on := (&Engine{}).holdersOfData(t.Context(), nil); len(on) != 1 || on[0].unread == nil {
		t.Errorf("it says %+v, want that it can't tell", on)
	}
}
