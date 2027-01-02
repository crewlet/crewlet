package engine

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/reach"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

const aGiB = 1 << 30

// fitToGrow is a company with 2 GiB and ten agents on node-a, and two servers that are fit to keep them beside it.
func fitToGrow() *growSight {
	server := func(node, address string, broker placement.BrokerKind, others ...string) growServer {
		s := growServer{node: node, runs: true, broker: broker,
			says: growSays{Addresses: []string{address, "172.17.0.1"}, Build: "v0.2.0", Free: 100 * aGiB, StartsAgain: true}}
		for i := 0; i < len(others); i += 2 {
			s.found.Found = append(s.found.Found, reach.Answer{Node: others[i], At: []string{others[i+1]}})
		}
		return s
	}
	return &growSight{port: 6222, kind: placement.BrokerMember, bytes: 2 * aGiB, agents: 10, servers: []growServer{
		server("node-a", "10.0.0.1", placement.BrokerMember, "node-b", "10.0.0.2", "node-c", "10.0.0.3"),
		server("node-b", "10.0.0.2", placement.BrokerLeaf, "node-a", "10.0.0.1", "node-c", "10.0.0.3"),
		server("node-c", "10.0.0.3", placement.BrokerLeaf, "node-a", "10.0.0.1", "node-b", "10.0.0.2"),
	}}
}

// WHAT A GROWTH COMES TO IS SAID BEFORE ANYTHING IS DONE: where each of the three is reached, how much moves, and for how long the
// company stands still.
//
// Mutations: leave the agents or the data out of the time; say an address that only the server itself knows; say nothing of the agents where
// only the two that go first run any.
func TestWhatAGrowthComesTo(t *testing.T) {
	said := fitToGrow().judged()
	if !said.Ready || len(said.Whys) != 0 {
		t.Fatalf("three servers that are fit for it: ready %v, whys %q", said.Ready, said.Whys)
	}
	want := []coord.FleetGrowthServer{{Node: "node-a", Address: "10.0.0.1"}, {Node: "node-b", Address: "10.0.0.2"}, {Node: "node-c", Address: "10.0.0.3"}}
	if !slices.Equal(said.Servers, want) {
		t.Errorf("the servers are %+v, want %+v", said.Servers, want)
	}
	if want := growStill + 2*growPerGB + 10*growPerAgent; said.Bytes != 2*aGiB || said.StillSeconds != int(want/time.Second) {
		t.Errorf("%d bytes and %d seconds, want %d and %v", said.Bytes, said.StillSeconds, 2*aGiB, want)
	}
	if !slices.ContainsFunc(said.Warnings, func(w string) bool { return strings.Contains(w, "stands still for about 4 minutes") }) {
		t.Errorf("the warnings don't say for how long the company stands still: %q", said.Warnings)
	}
	idle := func(said FleetGrowthSaid) bool {
		return slices.ContainsFunc(said.Warnings, func(w string) bool { return strings.HasPrefix(w, "No agent runs on node-a") })
	}
	alone := fitToGrow()
	alone.lone = true
	if idle(said) || !idle(alone.judged()) {
		t.Errorf("that no agent works while the two get ready is said as %q, and where node-a runs agents as %q", alone.judged().Warnings, said.Warnings)
	}
}

// WHAT SPEAKS AGAINST A GROWTH IS SAID SO THAT SOMEBODY CAN PUT IT RIGHT, and none of it is found out only once the company stands still.
//
// Mutations: each of the cases is a check that is left out.
func TestWhatSpeaksAgainstAGrowth(t *testing.T) {
	for name, c := range map[string]struct {
		make func(is *growSight)
		want string
	}{
		"a NATS server of their own": {func(is *growSight) { is.kind = placement.BrokerClient }, "on a NATS server of your own"},
		"a server without the data":  {func(is *growSight) { is.kind = placement.BrokerLeaf }, "node-a only runs agents: ask the server that keeps"},
		"several servers already":    {func(is *growSight) { is.cluster = true }, "on several servers already"},
		"a removal":                  {func(is *growSight) { is.leaving = []string{"node-d"} }, "node-d is being removed"},
		"one that doesn't run":       {func(is *growSight) { is.servers[1].runs = false }, "node-b isn't running."},
		"one that takes no work":     {func(is *growSight) { is.servers[1].away = true }, "node-b takes no work now"},
		"this one drains":            {func(is *growSight) { is.servers[0].away = true }, "node-a takes no work now"},
		"one with data":              {func(is *growSight) { is.servers[2].broker = placement.BrokerMember }, "node-c is no server that only runs agents."},
		"one of an unknown kind":     {func(is *growSight) { is.servers[2].broker = placement.BrokerUnknown }, "node-c is no server that only runs agents."},
		"one without an answer":      {func(is *growSight) { is.servers[1].unread = errors.New("nobody there") }, "node-b gave no answer: nobody there."},
		"another release":            {func(is *growSight) { is.servers[1].says.Build = "v0.1.9" }, "node-b runs release v0.1.9, and node-a runs v0.2.0"},
		"nothing that starts it":     {func(is *growSight) { is.servers[0].says.StartsAgain = false }, "Nothing starts node-a again"},
		"a file that somebody has":   {func(is *growSight) { is.servers[1].fixed = "Ansible writes the file" }, "The settings of node-b can't be changed: Ansible writes"},
		"one that has no place":      {func(is *growSight) { is.servers[2].found.Unfit = "it keeps its data in memory" }, "node-c can't keep the company's data: it keeps its data in memory."},
		"a full disk":                {func(is *growSight) { is.servers[1].says.Free = 2 * aGiB }, "node-b has 2 GiB free on its disk, and needs 2.2 GiB."},
		"no room for the backup":     {func(is *growSight) { is.servers[0].says.Free = 4 * aGiB }, "node-a has 4 GiB free on its disk, and needs 4.4 GiB."},
		"a port that is taken":       {func(is *growSight) { is.servers[2].found = growSays{Taken: "in use"} }, "Something else on node-c has port 6222."},
		"a try that broke":           {func(is *growSight) { is.servers[2].untried = errors.New("cut off") }, "Whether node-c reaches the others isn't known: cut off."},
		"a closed port": {func(is *growSight) { is.servers[1].found.Found[1] = reach.Answer{Node: "node-c", Why: "i/o timeout"} },
			"node-b doesn't reach node-c at port 6222: i/o timeout."},
		"no address for both": {func(is *growSight) {
			is.servers[2].says.Addresses = []string{"10.0.0.3", "203.0.113.3"}
			is.servers[1].found.Found[1].At = []string{"203.0.113.3"}
		}, "No single address of node-c is reached by both others"},
	} {
		t.Run(name, func(t *testing.T) {
			is := fitToGrow()
			c.make(is)
			said := is.judged()
			if said.Ready || len(said.Whys) == 0 || !strings.Contains(said.Whys[0], c.want) {
				t.Errorf("ready %v, whys %q, want %q first", said.Ready, said.Whys, c.want)
			}
		})
	}
}

// A PORT THAT IS SHUT IS SAID ONCE, with what to do: whoever finds the port of one server taken is not told that nobody reaches it too.
//
// Mutations: say of each who doesn't reach it beside that the port is taken; leave out what opens it.
func TestWhatOpensAPort(t *testing.T) {
	is := fitToGrow()
	is.servers[2].found = growSays{Taken: "in use"}
	for i, at := range []int{1, 1} {
		is.servers[i].found.Found[at] = reach.Answer{Node: "node-c", Why: "connection refused"}
	}
	if said := is.judged(); len(said.Whys) != 1 {
		t.Errorf("a port that is taken is said as %q, want once", said.Whys)
	}

	is = fitToGrow()
	is.servers[0].found.Found[1] = reach.Answer{Node: "node-c", Why: "i/o timeout"}
	said := is.judged()
	if last := said.Whys[len(said.Whys)-1]; len(said.Whys) != 2 || !strings.Contains(last, "TCP port 6222") {
		t.Errorf("a shut port is said as %q, want who and then what to do", said.Whys)
	}
	if said.Servers[2].Address != "" || said.Servers[1].Address != "10.0.0.2" {
		t.Errorf("the servers are %+v, want no address for the one that isn't reached alone", said.Servers)
	}
}

// A GROWTH NAMES TWO OTHER SERVERS, a port there is and addresses another machine could dial, or nobody is asked anything.
//
// Mutations: each case is a check that is left out.
func TestWhatAGrowthIsAskedFor(t *testing.T) {
	two := []string{"node-c", "node-b"}
	for name, ask := range map[string]FleetGrowthAsk{
		"nobody":              {},
		"one":                 {With: []string{"node-b"}},
		"three":               {With: []string{"node-b", "node-c", "node-d"}},
		"one twice":           {With: []string{"node-b", "node-b"}},
		"itself":              {With: []string{"node-a", "node-b"}},
		"no such port":        {With: two, Port: 70000},
		"a stranger's":        {With: two, Addresses: map[string]string{"node-z": "10.0.0.9"}},
		"an address and port": {With: two, Addresses: map[string]string{"node-b": "10.0.0.2:6222"}},
		"a URL":               {With: two, Addresses: map[string]string{"node-b": "nats://10.0.0.2"}},
		"the machine itself":  {With: two, Addresses: map[string]string{"node-b": "localhost"}},
		"its own loopback":    {With: two, Addresses: map[string]string{"node-b": "127.0.0.1"}},
	} {
		if _, err := ask.checked("node-a"); !errors.Is(err, ErrInvalidFleetGrowing) {
			t.Errorf("%s: %v, want ErrInvalidFleetGrowing", name, err)
		}
	}
	got, err := FleetGrowthAsk{With: two, Addresses: map[string]string{"node-a": "a.internal", "node-b": "fd00::2"}}.checked("node-a")
	if err != nil || got.Port != DefaultRoutePort || !slices.Equal(got.With, []string{"node-b", "node-c"}) {
		t.Errorf("checked = %+v (%v)", got, err)
	}
}

// WHAT A SERVER IS TO A GROWTH IT SAYS ITSELF, and one whose engine is down says so: what stands in for it has nothing to hand over.
//
// Mutations: take the question for an order; lose what is asked on its way; answer for an engine that is down.
func TestWhatAServerSaysOfAGrowth(t *testing.T) {
	t.Parallel()
	want := growAsked{Port: 6222, Others: []reach.Server{{Node: "node-b", Addresses: []string{"10.0.0.2"}}}}
	says := growSays{Addresses: []string{"10.0.0.1"}, Build: "v0.2.0", Free: 1, StartsAgain: true}
	var asked growAsked
	looks := nodeLooks{growth: func(_ context.Context, q growAsked) (growSays, error) { asked = q; return says, nil }}
	reply, isQuestion, err := looks.answer(t.Context(), nodeRequest{Op: nodeSaysFleetGrowth, Growth: &want})
	if err != nil || !isQuestion || reply.Growth == nil || !reflect.DeepEqual(*reply.Growth, says) || !reflect.DeepEqual(asked, want) {
		t.Errorf("asked %+v, it answered %+v (%v)", asked, reply, err)
	}

	synctest.Test(t, func(t *testing.T) {
		f := newToldFleet()
		b := f.started(t, "node-b", nil)
		into(f).stopped(t, "stand-in").Start(t.Context())
		synctest.Wait()
		for node, want := range map[string]error{"node-a": ErrNoEngine, "node-z": ErrNodeNotRunning} {
			if got, err := b.FleetGrowing().says(t.Context(), node, growAsked{}); !errors.Is(err, want) {
				t.Errorf("%s says %+v (%v), want %v", node, got, err, want)
			}
		}
	})
}
