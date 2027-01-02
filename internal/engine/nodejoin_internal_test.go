package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/nodejoin"
	"github.com/crewlet/crewlet/internal/nodeprogram"
	"github.com/crewlet/crewlet/internal/queue"
	queuememory "github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// joinStore is a fleet's store that fails at a join as a case says.
type joinStore struct {
	*removalStore
	unread, unanswered error
	moves              int    // how often somebody else writes the record first
	looks              int    // how often one was read
	meanwhile          func() // what somebody else does just before the next write
	beforeLook         func() // and just before all are read the next time
}

func (s *joinStore) NodeJoins(ctx context.Context) ([]coord.NodeJoin, error) {
	s.looks++
	if does := s.beforeLook; does != nil {
		s.beforeLook = nil
		does()
	}
	if s.unread != nil {
		return nil, s.unread
	}
	return s.fleetStore.NodeJoins(ctx)
}

func (s *joinStore) NodeJoin(ctx context.Context, id string) (coord.NodeJoin, bool, error) {
	s.looks++
	if s.unread != nil {
		return coord.NodeJoin{}, false, s.unread
	}
	return s.fleetStore.NodeJoin(ctx, id)
}

func (s *joinStore) SetNodeJoin(ctx context.Context, is coord.NodeJoin) (coord.NodeJoin, bool, error) {
	if s.unanswered != nil {
		return coord.NodeJoin{}, false, s.unanswered
	}
	if s.moves--; s.moves >= 0 {
		return coord.NodeJoin{}, false, nil
	}
	if does := s.meanwhile; does != nil {
		s.meanwhile = nil
		does()
	}
	return s.fleetStore.SetNodeJoin(ctx, is)
}

// joining is a fleet that servers join: the first of its nodes, which serves the dashboard, its store, and how long the case has run by
// the clock that it goes by.
type joining struct {
	*Engine
	store *joinStore
	said  *queuememory.Queue
	ran   atomic.Int64
}

func (f *joining) passes(d time.Duration) { f.ran.Add(int64(d)) }

func joiningFleet(t *testing.T) *joining {
	t.Helper()
	e, records := askedFleet(t)
	said, ok := e.backends.Queue.(*copiesQueue).EventQueue.(*queuememory.Queue)
	if !ok {
		t.Fatalf("the node publishes to %T", e.backends.Queue)
	}
	f := &joining{Engine: e, store: &joinStore{removalStore: records}, said: said}
	began := time.Now()
	e.clock = func() time.Time { return began.Add(time.Duration(f.ran.Load())) }
	b := testBootstrap(t)
	b.API.Port, b.API.ExternalURL = config.DefaultAPIPort, "https://crewlet.example.com"
	e.boot, e.backends.Fleet = &b, f.store
	f.usesKeys(t, runtoken.OneKey("k1", "the company's first key"))
	f.joinPrograms = func() (*nodeprogram.Programs, error) { return nil, errors.New("this node has none to give") }
	return f
}

// usesKeys has the node make its codes of ring.
func (f *joining) usesKeys(t *testing.T, ring runtoken.Material) {
	t.Helper()
	var err error
	if f.joinCodes, err = codesOf(ring); err != nil {
		t.Fatal(err)
	}
}

// newcomer is a machine that asks with a code.
type newcomer struct {
	of     *joining
	code   nodejoin.Code
	key    nodejoin.Key
	name   string
	memory uint64
}

// joins is a machine with the name that has a code of its own.
func (f *joining) joins(t *testing.T, name string) *newcomer {
	t.Helper()
	made, err := f.NodeJoins().Start(t.Context(), ada)
	if err != nil {
		t.Fatalf("make a code: %v", err)
	}
	code, err := nodejoin.ParseCode(made.Code)
	if err != nil {
		t.Fatal(err)
	}
	return f.with(t, code, name)
}

func (f *joining) with(t *testing.T, code nodejoin.Code, name string) *newcomer {
	t.Helper()
	key, err := nodejoin.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return &newcomer{of: f, code: code, key: key, name: name, memory: 32 << 30}
}

// handedOver is each time that the nodes put on record that a server was given its settings.
func (f *joining) handedOver(t *testing.T) (out []types.NodeJoinActed) {
	t.Helper()
	for _, ev := range f.said.History() {
		if is, ok := ev.Data.(*types.NodeJoinActed); ok && is.Action == types.NodeJoinGive {
			out = append(out, *is)
		}
	}
	return out
}

// says is the machine's request as it crosses.
func (m *newcomer) says(t *testing.T) NodeJoinAsk {
	t.Helper()
	body, err := json.Marshal(nodejoin.Ask{Key: m.key.Public(), Nonce: nodejoin.NewNonce(),
		Machine: nodejoin.Machine{Name: m.name, System: "linux", Arch: "amd64", Cores: 8, Memory: m.memory, Version: "v0.2.0"},
		Wants:   nodejoin.Wants{Address: "https://crewlet.example.com", Dir: "/home/ada/.crewlet", Port: 8001}})
	if err != nil {
		t.Fatal(err)
	}
	at := nodejoin.AskPath + m.code.ID()
	return NodeJoinAsk{ID: m.code.ID(), Signature: m.code.Asks(http.MethodPost, at, body), Method: http.MethodPost, Path: at, Body: body,
		From: "203.0.113.7"}
}

// hears is what it is answered, which the company signed.
func (m *newcomer) hears(t *testing.T) (NodeJoinReply, error) {
	t.Helper()
	ask := m.says(t)
	reply, err := m.of.NodeJoins().Hear(t.Context(), ask)
	if said := reply.Signs(200, []byte("{}")); said == "" || said != m.code.Answers(ask.Signature, 200, []byte("{}")) {
		t.Errorf("%s can't tell that the company answers it (%v)", m.name, err)
	}
	return reply, err
}

// asks fails the case where the machine isn't answered that its join is at step.
func (m *newcomer) asks(t *testing.T, step nodejoin.Step) NodeJoinReply {
	t.Helper()
	reply, err := m.hears(t)
	if err != nil || reply.Answer.Step != step {
		t.Fatalf("%s hears %q, %v; want %q", m.name, reply.Answer.Step, err, step)
	}
	return reply
}

// shown is its join as a person sees it, false where nothing is shown of it.
func (m *newcomer) shown(t *testing.T) (NodeJoinView, bool) {
	t.Helper()
	all, err := m.of.NodeJoins().All(t.Context())
	if err != nil {
		t.Fatalf("list the joins: %v", err)
	}
	i := slices.IndexFunc(all, func(v NodeJoinView) bool { return v.ID == m.code.ID() })
	if i < 0 {
		return NodeJoinView{}, false
	}
	return all[i], true
}

// A SERVER IS GIVEN ITS SETTINGS ONCE SOMEBODY LET IT IN, and not before: until then it hears that it waits, and whoever decides sees
// what it says of itself beside the characters that it shows too. They open for its key alone, it is given them again should it have lost
// them, and once it runs it is a node like any other.
//
// Mutations, each red: give them while it waits; seal them for another join; put on record nothing, or the first time alone; show one that runs.
func TestAServerJoinsOnceSomebodyLetsItIn(t *testing.T) {
	t.Parallel()
	f := joiningFleet(t)
	box := f.joins(t, "build-box.example.com")
	if is, there := box.shown(t); !there || is.Step != nodejoin.Open || is.By != ada.Name || is.Machine != nil || is.Characters != "" {
		t.Errorf("before any machine asked it is shown as %+v, %v", is, there)
	}
	for range 2 {
		if reply := box.asks(t, nodejoin.Asked); reply.Answer.Node != "" || reply.Answer.Sealed != nil || len(f.handedOver(t)) != 0 {
			t.Fatalf("while it waits it is given %+v", reply)
		}
	}
	is, _ := box.shown(t)
	if is.Step != nodejoin.Asked || is.Machine == nil || is.Machine.Name != box.name || is.Machine.Cores != 8 || is.From != "203.0.113.7" ||
		is.AskedAt == nil || is.Characters != nodejoin.Characters(box.key.Public()) || is.Node != "build-box" {
		t.Errorf("while it waits it is shown as %+v", is)
	}
	if let, err := f.NodeJoins().Approve(t.Context(), box.code.ID(), "box-1", grace); err != nil || let.Step != nodejoin.Approved ||
		let.Node != "box-1" || let.By != grace.Name || let.OperatorID != grace.OperatorID {
		t.Fatalf("it is let in as %+v, %v", let, err)
	}
	given := types.NewNodeJoinActed(types.NodeJoinActed{ActorName: "Crewlet", ActorKind: string(iam.ActorSystem), Action: types.NodeJoinGive,
		Join: box.code.ID(), Node: "box-1", Machine: box.name, Remote: "203.0.113.7", Outcome: types.AuditApplied})
	for n := range 2 {
		reply := box.asks(t, nodejoin.Given)
		if said := f.handedOver(t); reply.Answer.Node != "box-1" || !slices.Equal(said, slices.Repeat([]types.NodeJoinActed{given}, n+1)) {
			t.Fatalf("it is given its settings as %q, and on record are %+v", reply.Answer.Node, said)
		}
		plain, err := box.key.Open(box.code.ID(), reply.Answer.Sealed)
		var settings nodejoin.Settings
		if err == nil {
			err = json.Unmarshal(plain, &settings)
		}
		if err != nil {
			t.Fatalf("what it is given: %v", err)
		}
		if b, err := config.ParseBootstrap([]byte(settings.File), config.EnvOnly()); err != nil || b.Node.ID != "box-1" || b.API.Port != 8001 {
			t.Fatalf("its settings are %v, %v", b, err)
		}
	}
	if is, there := box.shown(t); !there || is.Step != nodejoin.Given || is.Node != "box-1" {
		t.Errorf("until it runs it is shown as %+v, %v", is, there)
	}
	runs := placement.NodeProfile{ID: "box-1", Roles: placement.Roles(placement.RoleSeats), Broker: placement.BrokerLeaf}
	if _, _, err := f.backends.Coord.TryAcquire(t.Context(), coord.NodeResource(runs.ID), coord.AcquireOptions{Owner: testBoot(runs.ID),
		TTL: time.Minute, Meta: runs.Meta()}); err != nil {
		t.Fatal(err)
	}
	if is, there := box.shown(t); there {
		t.Errorf("once it runs it is still shown as %+v", is)
	}
}

// A CODE IS ONE MACHINE'S. Whoever read it over somebody's shoulder asks with another key, and hears that it is used, whatever became of
// the first; and nothing of them is on the record, which a person goes by.
//
// Mutations, each red: answer whoever has the code; keep the last that asked.
func TestACodeIsOneMachines(t *testing.T) {
	t.Parallel()
	f := joiningFleet(t)
	box := f.joins(t, "build-box")
	other := f.with(t, box.code, "build-box")
	box.asks(t, nodejoin.Asked)
	refused := func(when string) {
		t.Helper()
		reply, err := other.hears(t)
		if !errors.Is(err, ErrJoinUsed) || reply.Answer.Step != "" || reply.Answer.Sealed != nil {
			t.Errorf("%s another machine hears %+v, %v", when, reply.Answer, err)
		}
		if is, _ := box.shown(t); is.Characters != nodejoin.Characters(box.key.Public()) {
			t.Errorf("%s the characters shown are the other machine's", when)
		}
	}
	refused("while the first waits")
	if _, err := f.NodeJoins().Approve(t.Context(), box.code.ID(), "box-1", ada); err != nil {
		t.Fatal(err)
	}
	refused("once the first was let in")
	box.asks(t, nodejoin.Given)
	refused("once the first has its settings")
}

// WHOEVER HAS NO CODE OF THE COMPANY'S HEARS NOTHING THAT IT SIGNED, AND COSTS IT NOTHING: no record is read for them. That of a code which
// was made is no exception, so nobody learns which there are.
//
// Mutations, each red: look for the join first; take a signature for another request's; sign what they hear.
func TestWhoeverHasNoCodeIsTurnedAwayUnread(t *testing.T) {
	t.Parallel()
	f := joiningFleet(t)
	box := f.joins(t, "build-box")
	guess := nodejoin.CodeOf(box.code.ID(), []byte("somebody's guess"))
	looks := f.store.looks
	for what, spoil := range map[string]func(ask *NodeJoinAsk){
		"with a secret of their own": func(ask *NodeJoinAsk) { ask.Signature = guess.Asks(ask.Method, ask.Path, ask.Body) },
		"with no signature":          func(ask *NodeJoinAsk) { ask.Signature = "" },
		"with another's signature":   func(ask *NodeJoinAsk) { ask.Signature = box.says(t).Signature },
		"with another body":          func(ask *NodeJoinAsk) { ask.Body = append(ask.Body, ' ') },
		"on another path":            func(ask *NodeJoinAsk) { ask.Path += "/approve" },
		"with another id":            func(ask *NodeJoinAsk) { ask.ID = nodejoin.NewID() },
		"with no id":                 func(ask *NodeJoinAsk) { ask.ID = "../fleet" },
	} {
		ask := box.says(t)
		spoil(&ask)
		reply, err := f.NodeJoins().Hear(t.Context(), ask)
		if !errors.Is(err, ErrNoJoin) || reply.Signs(404, nil) != "" || reply.Answer.Step != "" {
			t.Errorf("%s they hear %+v, %v, signed %q", what, reply.Answer, err, reply.Signs(404, nil))
		}
	}
	if f.store.looks != looks {
		t.Errorf("their requests had the store read %d times", f.store.looks-looks)
	}
	ask := box.says(t)
	ask.Body = []byte(`{"key":"AA=="}`)
	ask.Signature = box.code.Asks(ask.Method, ask.Path, ask.Body)
	if reply, err := f.NodeJoins().Hear(t.Context(), ask); !errors.Is(err, nodejoin.ErrNoAsk) || reply.Signs(400, nil) == "" ||
		f.store.looks != looks {
		t.Errorf("a code's own request that says nothing is answered with %v, signed %q, after %d reads", err, reply.Signs(400, nil),
			f.store.looks-looks)
	}
}

// A CODE HOLDS WHEN THE COMPANY GOES ON TO ANOTHER KEY, as it does by itself: whoever has it pasted it on a machine that is still starting. It
// ends with the key that it was made of.
//
// Mutation: go by the key alone that is in use.
func TestACodeOutlivesTheKeyInUse(t *testing.T) {
	t.Parallel()
	f := joiningFleet(t)
	box := f.joins(t, "build-box")
	first := runtoken.KeyMaterial{ID: "k1", Material: "the company's first key"}
	second := runtoken.KeyMaterial{ID: "k2", Material: "the company's second key"}
	f.usesKeys(t, runtoken.Material{ActiveID: "k2", Keys: []runtoken.KeyMaterial{first, second}})
	box.asks(t, nodejoin.Asked)
	f.joins(t, "another-box").asks(t, nodejoin.Asked)
	f.usesKeys(t, runtoken.Material{ActiveID: "k2", Keys: []runtoken.KeyMaterial{second}})
	if _, err := f.NodeJoins().Hear(t.Context(), box.says(t)); !errors.Is(err, ErrNoJoin) {
		t.Errorf("with the key gone that its code was made of, a machine hears %v", err)
	}
}

// A JOIN IS OVER BY ITSELF, a while after it last came any further: a code that lies about opens nothing, nor does a yes that nobody came for.
//
// Mutations, each red: leave the time of the step before; hear a machine after it; list one; let one in.
func TestAJoinIsOverByItself(t *testing.T) {
	t.Parallel()
	for step, c := range map[nodejoin.Step]struct {
		lasts time.Duration
		to    func(t *testing.T, f *joining, box *newcomer)
	}{
		nodejoin.Open:  {joinOpens, func(*testing.T, *joining, *newcomer) {}},
		nodejoin.Asked: {joinAsks, func(t *testing.T, _ *joining, box *newcomer) { box.asks(t, nodejoin.Asked) }},
		nodejoin.Approved: {joinComes, func(t *testing.T, f *joining, box *newcomer) {
			box.asks(t, nodejoin.Asked)
			f.lets(t, box, "box-1")
		}},
		nodejoin.Given: {joinStarts, func(t *testing.T, f *joining, box *newcomer) {
			box.asks(t, nodejoin.Asked)
			f.lets(t, box, "box-1")
			box.asks(t, nodejoin.Given)
		}},
		nodejoin.Refused: {joinHearsNo, func(t *testing.T, f *joining, box *newcomer) {
			box.asks(t, nodejoin.Asked)
			f.ends(t, box)
		}},
	} {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			f := joiningFleet(t)
			box := f.joins(t, "build-box")
			f.passes(joinOpens / 2) // so that no step's time is counted from when the code was made
			c.to(t, f, box)
			lasts := c.lasts - time.Second
			if step == nodejoin.Open {
				lasts -= joinOpens / 2
			}
			f.passes(lasts)
			if is, there := box.shown(t); !there || is.Step != step {
				t.Fatalf("a second before its time is over it is shown as %+v, %v", is, there)
			}
			f.passes(2 * time.Second)
			if is, there := box.shown(t); there {
				t.Errorf("after its time it is shown as %+v", is)
			}
			if _, err := box.hears(t); !errors.Is(err, ErrNoJoin) {
				t.Errorf("after its time the machine hears %v", err)
			}
			if _, err := f.NodeJoins().Approve(t.Context(), box.code.ID(), "box-1", ada); !errors.Is(err, ErrNoJoin) {
				t.Errorf("after its time it is let in with %v", err)
			}
			if _, err := f.NodeJoins().End(t.Context(), box.code.ID(), ada); !errors.Is(err, ErrNoJoin) {
				t.Errorf("after its time it is ended with %v", err)
			}
		})
	}
}

func (f *joining) lets(t *testing.T, box *newcomer, node string) {
	t.Helper()
	if _, err := f.NodeJoins().Approve(t.Context(), box.code.ID(), node, ada); err != nil {
		t.Fatalf("let %s in as %s: %v", box.name, node, err)
	}
}

func (f *joining) ends(t *testing.T, box *newcomer) NodeJoinView {
	t.Helper()
	was, err := f.NodeJoins().End(t.Context(), box.code.ID(), grace)
	if err != nil {
		t.Fatalf("end the join of %s: %v", box.name, err)
	}
	return was
}

// A SERVER IS LET IN UNDER AN ID THAT IS ITS OWN: none that a node has, had before it was removed or went down, or that another was let in
// under. Two servers of one name are offered two ids, and neither is one that a node can't have.
//
// Mutations, each red: leave out the nodes that run, those removed, those that only the records name, or the other joins; offer what is
// taken, or the same twice.
func TestAServerIsLetInUnderAnIdOfItsOwn(t *testing.T) {
	t.Parallel()
	f := joiningFleet(t)
	if err := f.store.PutClock(t.Context(), coord.NodeClock{NodeID: "box"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.SetNodeRemoval(t.Context(), coord.NodeRemoval{Node: "box-2", By: ada.Name, ByKind: ada.Kind, At: f.now(),
		OpID: "op", Step: coord.RemovalOut, StaysOut: true, Since: f.FleetTime().Started()}); err != nil {
		t.Fatal(err)
	}
	var boxes []*newcomer
	for _, name := range []string{"Box", "box.example.com", coord.OperatorBackupOwner, "the last to ask"} {
		box := f.joins(t, name)
		box.asks(t, nodejoin.Asked)
		boxes = append(boxes, box)
		f.passes(time.Second)
	}
	one, two, reserved := boxes[0], boxes[1], boxes[2]
	f.lets(t, boxes[3], "box-3")
	offered := map[string]bool{}
	for _, box := range []*newcomer{one, two, reserved} {
		is, _ := box.shown(t)
		if !config.ValidNodeID(is.Node) || offered[is.Node] || slices.Contains([]string{"box", "box-2", "box-3"}, is.Node) {
			t.Errorf("%s is offered the id %q", box.name, is.Node)
		}
		offered[is.Node] = true
	}
	f.store.meanwhile = func() { t.Error("a server was let in for a moment under an id that it can't have") }
	for id, want := range map[string]error{"": ErrJoinNodeID, "a box": ErrJoinNodeID, coord.OperatorBackupOwner: ErrJoinNodeID,
		fleetServers[1]: ErrJoinNodeTaken, "box": ErrJoinNodeTaken, "box-2": ErrJoinNodeTaken, "box-3": ErrJoinNodeTaken} {
		if _, err := f.NodeJoins().Approve(t.Context(), one.code.ID(), id, ada); !errors.Is(err, want) {
			t.Errorf("let in as %q: %v, want %v", id, err, want)
		}
	}
	if is, _ := one.shown(t); is.Step != nodejoin.Asked {
		t.Errorf("after each refusal it is at %q, want it to wait on", is.Step)
	}
	f.store.meanwhile = nil
	f.lets(t, one, "box-4")
}

// WHO WAITS FOR SOMEBODY IS READ OFF THE JOINS ALONE, and is none that asked with no code yet, was let in or was turned away.
//
// Mutations, each red: list every join; propose an id; answer that nobody waits where the store can't be read.
func TestWhoWaitsToBeLetInIsReadOffTheJoinsAlone(t *testing.T) {
	t.Parallel()
	f := joiningFleet(t)
	f.joins(t, "hasn't asked")
	waits, in, out := f.joins(t, "build-box"), f.joins(t, "let in"), f.joins(t, "turned away")
	for _, box := range []*newcomer{waits, in, out} {
		box.asks(t, nodejoin.Asked)
	}
	f.lets(t, in, "box-1")
	f.ends(t, out)
	before := f.store.looks
	got, err := f.NodeJoins().Waiting(t.Context())
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v wait (%v), want %s alone", got, err, waits.name)
	}
	if is := got[0]; is.ID != waits.code.ID() || is.Machine.Name != waits.name || is.Characters != nodejoin.Characters(waits.key.Public()) ||
		is.AskedAt == nil || is.Node != "" {
		t.Errorf("it is shown as %+v, want what it says of itself and no id", is)
	}
	if looks := f.store.looks - before; looks != 1 {
		t.Errorf("the joins were read %d times, want once", looks)
	}
	f.store.unread = errors.New("the store blinked")
	if got, err := f.NodeJoins().Waiting(t.Context()); !errors.Is(err, f.store.unread) {
		t.Errorf("with a store that can't be read %+v wait (%v), want why nobody can tell", got, err)
	}
}

// TWO SERVERS LET IN UNDER ONE ID AT ONCE ARE NOT BOTH LET IN, though each found it free: the later waits on, as it did before.
//
// Mutations, each red: don't look again; have both give way; leave the later one let in.
func TestOneOfTwoServersIsLetInUnderOneId(t *testing.T) {
	t.Parallel()
	f := joiningFleet(t)
	earlier, later := f.joins(t, "one"), f.joins(t, "two")
	earlier.asks(t, nodejoin.Asked)
	later.asks(t, nodejoin.Asked)
	f.store.meanwhile = func() { f.lets(t, earlier, "box-1") }
	if is, err := f.NodeJoins().Approve(t.Context(), later.code.ID(), "box-1", grace); !errors.Is(err, ErrJoinNodeTaken) {
		t.Errorf("the later is let in as %+v, %v", is, err)
	}
	if is, _ := earlier.shown(t); is.Step != nodejoin.Approved || is.Node != "box-1" {
		t.Errorf("the earlier is at %+v", is)
	}
	if is, _ := later.shown(t); is.Step != nodejoin.Asked || is.By != ada.Name {
		t.Errorf("the later is at %+v, want it as it waited", is)
	}
	later.asks(t, nodejoin.Asked)

	// AND WHERE THE LATER IS WRITTEN BEFORE THE EARLIER LOOKS AGAIN, the earlier stays let in: else neither would be.
	third := f.joins(t, "three")
	third.asks(t, nodejoin.Asked)
	f.store.meanwhile = func() {
		f.store.beforeLook = func() {
			is, _, err := f.store.fleetStore.NodeJoin(t.Context(), later.code.ID())
			if err != nil {
				t.Fatal(err)
			}
			is.Step, is.Node = nodejoin.Approved, "box-3"
			if _, ok, err := f.store.fleetStore.SetNodeJoin(t.Context(), is); err != nil || !ok {
				t.Fatalf("let the later in: %t, %v", ok, err)
			}
		}
	}
	f.lets(t, third, "box-3")
}

// SOMEBODY ENDS A JOIN WHEREVER IT STANDS, and hears where that was. A machine that waits, or was let in and hasn't come, hears no; one
// that has its settings, which nobody can take back, or that never asked, finds no join any more. A yes after that lets nobody in, and a
// yes or an end that was given already is given again.
//
// Mutations, each red: drop one that waits; leave one let in; keep the id of one that was refused; refuse a second yes, or a second end;
// take a yes for another id as the same.
func TestSomebodyEndsAJoinWhereverItStands(t *testing.T) {
	t.Parallel()
	f := joiningFleet(t)
	unasked, waits, let, given := f.joins(t, "one"), f.joins(t, "two"), f.joins(t, "three"), f.joins(t, "four")
	for _, box := range []*newcomer{waits, let, given} {
		box.asks(t, nodejoin.Asked)
	}
	f.lets(t, let, "box-3")
	f.lets(t, let, "box-3")
	if _, err := f.NodeJoins().Approve(t.Context(), let.code.ID(), "box-9", ada); !errors.Is(err, ErrJoinNotWaiting) {
		t.Errorf("a yes for another id once it was let in: %v", err)
	}
	f.lets(t, given, "box-4")
	given.asks(t, nodejoin.Given)
	f.lets(t, given, "box-4")
	if _, err := f.NodeJoins().Approve(t.Context(), unasked.code.ID(), "box-1", ada); !errors.Is(err, ErrJoinNotWaiting) {
		t.Errorf("a yes to a machine that never asked: %v", err)
	}
	for _, c := range []struct {
		box  *newcomer
		was  nodejoin.Step
		then nodejoin.Step // what the machine hears, "" where there is no join any more
	}{{unasked, nodejoin.Open, ""}, {waits, nodejoin.Asked, nodejoin.Refused}, {let, nodejoin.Approved, nodejoin.Refused},
		{given, nodejoin.Given, ""}} {
		if was := f.ends(t, c.box); was.Step != c.was {
			t.Errorf("%s was at %q, and its end says %q", c.box.name, c.was, was.Step)
		}
		if c.then == "" {
			if _, err := c.box.hears(t); !errors.Is(err, ErrNoJoin) {
				t.Errorf("%s hears %v after the end", c.box.name, err)
			}
			continue
		}
		c.box.asks(t, c.then)
		if is, _ := c.box.shown(t); is.By != grace.Name || is.Node != "" {
			t.Errorf("%s is shown as %+v after the end", c.box.name, is)
		}
		if again := f.ends(t, c.box); again.Step != c.then {
			t.Errorf("the end of %s, asked for again, says %q", c.box.name, again.Step)
		}
		if _, err := f.NodeJoins().Approve(t.Context(), c.box.code.ID(), "box-7", ada); !errors.Is(err, ErrJoinNotWaiting) {
			t.Errorf("a yes to %s after the end: %v", c.box.name, err)
		}
	}
}

// NO ANSWER OF THE STORE'S IS SAID AS THAT, never as a no, and one that somebody else moved meanwhile is read again: whoever asked may ask
// once more. And what is done in two steps is finished though whoever asked for it has gone.
//
// Mutations, each red: say that there is no join where none was read; give up at the first move; go on for ever; end with the request.
func TestWhatTheStoreDoesNotAnswerIsNoRefusal(t *testing.T) {
	t.Parallel()
	f := joiningFleet(t)
	box := f.joins(t, "build-box")
	box.asks(t, nodejoin.Asked)
	joins, id := f.NodeJoins(), box.code.ID()
	each := map[string]func(ctx context.Context) error{
		"a code": func(ctx context.Context) error { _, err := joins.Start(ctx, ada); return err },
		"a yes":  func(ctx context.Context) error { _, err := joins.Approve(ctx, id, "box-1", ada); return err },
		"an end": func(ctx context.Context) error { _, err := joins.End(ctx, id, ada); return err },
	}
	down := errors.New("no leader")
	for what, ask := range each {
		f.store.unread = down
		if err := ask(t.Context()); !errors.Is(err, ErrJoinUnanswered) || !errors.Is(err, down) {
			t.Errorf("%s with nothing read ends with %v", what, err)
		}
		f.store.unread, f.store.unanswered = nil, down
		if err := ask(t.Context()); !errors.Is(err, ErrJoinUnanswered) || !errors.Is(err, down) {
			t.Errorf("%s that wasn't kept ends with %v", what, err)
		}
		f.store.unanswered, f.store.moves = nil, joinTries
		if err := ask(t.Context()); !errors.Is(err, ErrJoinUnanswered) {
			t.Errorf("%s that somebody else is always ahead of ends with %v", what, err)
		}
		f.store.moves = 0
	}
	f.store.unread = down
	if _, err := box.hears(t); !errors.Is(err, ErrJoinUnanswered) {
		t.Errorf("with nothing read a machine hears %v", err)
	}
	if _, err := joins.All(t.Context()); !errors.Is(err, down) {
		t.Errorf("with nothing read the list is %v", err)
	}
	f.store.unread, f.store.moves = nil, joinTries-1
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if err := each["a yes"](gone); err != nil {
		t.Errorf("a yes of somebody who has gone, with others ahead a few times: %v", err)
	}
	f.store.moves = joinTries - 1
	box.asks(t, nodejoin.Given)
}

// NO SETTINGS LEAVE THE COMPANY THAT NO RECORD SAYS OF, since the company's keys are in them: with the broker gone the machine gets none, and asks
// again.
//
// Mutation: give them whatever became of the record.
func TestNoSettingsAreGivenThatNoRecordSaysOf(t *testing.T) {
	t.Parallel()
	f := joiningFleet(t)
	box := f.joins(t, "build-box")
	box.asks(t, nodejoin.Asked)
	f.lets(t, box, "box-1")
	works, gone := f.backends.Queue, errors.New("no responders")
	f.backends.Queue = takesNothing{EventQueue: works, err: gone}
	if reply, err := box.hears(t); !errors.Is(err, ErrJoinUnanswered) || !errors.Is(err, gone) || reply.Answer.Sealed != nil {
		t.Errorf("with the broker gone it is given %d bytes, %v", len(reply.Answer.Sealed), err)
	}
	f.backends.Queue = works
	if box.asks(t, nodejoin.Given); len(f.handedOver(t)) != 1 {
		t.Errorf("once it is back the record has %d times that it was given them", len(f.handedOver(t)))
	}
}

// takesNothing is a queue whose broker takes nothing.
type takesNothing struct {
	queue.EventQueue
	err error
}

func (q takesNothing) Publish(context.Context, string, *events.Event) error { return q.err }

// NO CODE IS MADE THAT NO SERVER COULD JOIN WITH, and what keeps one out that nobody sees on the new machine is said with it.
//
// Mutations, each red: make one where the keys are in Vault, or where no settings can be written; go past the most there may be; count
// those that are over; leave either warning out, or give it for nothing.
func TestACodeIsMadeWhereAServerCanJoin(t *testing.T) {
	t.Parallel()
	f := joiningFleet(t)
	joins, boot := f.NodeJoins(), f.boot
	made, err := joins.Start(t.Context(), ada)
	if err != nil || len(made.Warnings) != 0 || made.Address != boot.API.ExternalURL || !strings.HasPrefix(made.Code, made.Join.ID+"-") ||
		made.Command != "crewlet join "+boot.API.ExternalURL+" "+made.Code || made.Installs != "" {
		t.Fatalf("a code is %+v, %v", made, err)
	}
	if raw, err := json.Marshal(made.Join); err != nil || bytes.Contains(raw, []byte(strings.TrimPrefix(made.Code, made.Join.ID+"-"))) {
		t.Errorf("the join that everybody sees holds the code: %s, %v", raw, err)
	}
	goesBy := func(change func(b *config.Bootstrap)) {
		b := *boot
		change(&b)
		f.boot = &b
	}
	goesBy(func(b *config.Bootstrap) { b.Secrets.Vault = &config.SecretsVault{} })
	if _, err := joins.Start(t.Context(), ada); !errors.Is(err, ErrJoinKeysInVault) {
		t.Errorf("with the keys in Vault: %v", err)
	}
	goesBy(func(b *config.Bootstrap) {
		b.Stream = config.Stream{Type: config.StreamNATS, URL: "nats://127.0.0.1:4222", Token: "t"}
	})
	_, err = joins.Start(t.Context(), ada)
	if _, none := errors.AsType[*NoJoinSettings](err); !none {
		t.Errorf("with a broker that only this machine reaches: %v", err)
	}
	for what, change := range map[string]func(b *config.Bootstrap){
		"http://localhost:8000": func(b *config.Bootstrap) { b.API.ExternalURL = "http://localhost:8000" },
		"bucket": func(b *config.Bootstrap) {
			b.Store.Objects = config.StoreObjects{Backend: config.ObjectBackendS3, S3: config.S3Bucket{Region: "auto", Bucket: "acme"}}
		},
	} {
		goesBy(change)
		if said, err := joins.Start(t.Context(), ada); err != nil || len(said.Warnings) != 1 || !strings.Contains(said.Warnings[0], what) {
			t.Errorf("with %s the warnings are %q, %v", what, said.Warnings, err)
		}
	}
	goesBy(func(b *config.Bootstrap) {
		b.Store.Objects = config.StoreObjects{Backend: config.ObjectBackendS3, S3: config.S3Bucket{Region: "auto", Bucket: "acme",
			AccessKeyID: "id", SecretAccessKey: "key"}}
	})
	for range maxNodeJoins - 3 {
		if said, err := joins.Start(t.Context(), ada); err != nil || len(said.Warnings) != 0 {
			t.Fatalf("with a sign-in to the bucket in the file the warnings are %q, %v", said.Warnings, err)
		}
	}
	if _, err := joins.Start(t.Context(), ada); !errors.Is(err, ErrJoinTooMany) {
		t.Errorf("one more than there may be: %v", err)
	}
	f.passes(joinOpens + time.Second)
	if _, err := joins.Start(t.Context(), ada); err != nil {
		t.Errorf("once those are over: %v", err)
	}
}

// A SERVER THAT NO AGENT WOULD GO TO IS SAID TO BE ONE WITH ITS CODE: where every role asks for a node by its name or its labels, a new one
// stands idle until it has them, and nothing else says why.
//
// Mutations, each red: say it where one agent goes anywhere, or of a company without agents; say it of labels alone, or of names alone.
func TestACodeSaysThatEveryAgentIsPinnedElsewhere(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		roles string
		says  bool
	}{
		"nobody but people": {"  - {name: Founder, handle: founder, kind: human}\n", false},
		"one goes anywhere": {"  - {name: CEO, llm: zulu}\n  - {name: Painter, llm: zulu, placement: {labels: {gpu: \"yes\"}}}\n", false},
		"each is pinned": {"  - {name: CEO, llm: zulu, placement: {node: node-0}}\n  - {name: Painter, llm: zulu, placement: {labels: {gpu: \"yes\"}}}\n",
			true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := joiningFleet(t)
			f.epoch.current.Store(companyFor(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu: {model: claude-sonnet-5, auth: {mode: api-key, api_key: key}}
roles:
`+tc.roles))
			made, err := f.NodeJoins().Start(t.Context(), ada)
			if err != nil {
				t.Fatal(err)
			}
			if said := strings.Join(made.Warnings, " "); strings.Contains(said, "Every agent is pinned") != tc.says || len(made.Warnings) > 1 {
				t.Errorf("the warnings are %q; want it said that every agent is pinned: %t", made.Warnings, tc.says)
			}
		})
	}
}

// WHAT THE COMPANY READS FROM THIS MACHINE'S ENVIRONMENT ALONE IS NAMED WITH THE CODE, since a new machine has it nowhere. What the secret
// store holds every server finds there, and what neither holds no server has now.
//
// Mutations, each red: name what the store holds too; name what this machine hasn't got either; name none.
func TestWhatOnlyThisMachinesEnvironmentHasIsSaidWithACode(t *testing.T) {
	t.Parallel()
	f := joiningFleet(t)
	f.environ = config.MapSource{"ONLY_HERE": "a", "STORED_TOO": "b"}
	f.installSnapshot(fleetsecrets.Snapshot{Values: map[string]string{"STORED_TOO": "c", "STORED": "d"}})
	f.epoch.current.Store(companyFor(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
      auth: {mode: api-key, api_key: "${ONLY_HERE}"}
mcp_servers:
  - name: tracker
    command: tracker-mcp
    env: {A: "${STORED_TOO}", B: "${STORED}", C: "${NOWHERE}"}
    tools: {default: allow}
roles:
  - name: CEO
    llm: zulu
`))
	made, err := f.NodeJoins().Start(t.Context(), ada)
	if err != nil || len(made.Warnings) != 1 {
		t.Fatalf("with a variable of this machine's the warnings are %q, %v", made.Warnings, err)
	}
	said := made.Warnings[0]
	if !strings.Contains(said, `read "ONLY_HERE" from this server's own environment`) || strings.Contains(said, "STORED") ||
		strings.Contains(said, "NOWHERE") {
		t.Errorf("the warning is %q, want ONLY_HERE alone named", said)
	}
}
