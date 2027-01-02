package api_test

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/nodejoin"
	"github.com/crewlet/crewlet/internal/seat/placement"
)

// The broker panel's lists the dashboard keeps its own copy of, held against
// the engine's — see internal/clientsource for why a copy exists at all and why
// this side checks it.

// EVERY BROKER KIND A ROW CAN CARRY HAS A RENDERING, AND EVERY RENDERING A KIND —
// `unknown` among them, which is what the engine renders a row that did not
// say as, and the one reading the panel marks.
func TestTheDashboardKnowsEveryBrokerKind(t *testing.T) {
	t.Parallel()
	want := []string{placement.BrokerUnknown.String()}
	for _, kind := range placement.BrokerKinds() {
		want = append(want, kind.String())
	}
	holdStrings(t, clientsource.Tree(t), "BROKER_KINDS", want, "broker kind")
}

// AND EVERY DISAGREEMENT THE ENGINE NAMES. A kind the panel does not know is
// shown by its bare name, which tells an operator nothing about which of the
// two records is wrong; the other direction is a branch nothing reaches.
func TestTheDashboardKnowsEveryBrokerFinding(t *testing.T) {
	t.Parallel()
	var want []string
	for _, kind := range engine.BrokerFindingKinds() {
		want = append(want, string(kind))
	}
	holdStrings(t, clientsource.Tree(t), "BROKER_FINDING_KINDS", want,
		"broker finding")
}

// AND WHY A NODE TAKES NO WORK, AND HOW FAR IT HAS GOT.
func TestTheDashboardKnowsWhatANodeAwayIsDoing(t *testing.T) {
	t.Parallel()
	var reasons, states []string
	for _, r := range coord.AwayReasons {
		reasons = append(reasons, string(r))
	}
	for _, s := range coord.AwayStates {
		states = append(states, string(s))
	}
	holdStrings(t, clientsource.Tree(t), "AWAY_REASONS", reasons, "reason a node is away")
	holdStrings(t, clientsource.Tree(t), "AWAY_STATES", states, "state of a node that is away")
}

// AND EVERYTHING ONE CAN BE TOLD: an order this list lacks has no button, and one it has
// alone is one the engine refuses.
func TestTheDashboardKnowsWhatANodeCanBeTold(t *testing.T) {
	t.Parallel()
	var ops []string
	for _, op := range engine.NodeOps {
		ops = append(ops, string(op))
	}
	holdStrings(t, clientsource.Tree(t), "NODE_OPS", ops, "order to a node")
}

// THE ORDER'S DIALOG WAITS PAST THE NODE'S OWN BOUND ON IT: one that gave up first would
// say nobody answered for an order the node was about to follow.
func TestTheDashboardWaitsPastAnOrderToANode(t *testing.T) {
	t.Parallel()
	wait := clientMillis(t, clientsource.Tree(t), "NODE_ORDER_TIMEOUT_MS")
	if wait <= engine.NodeOrderWait() {
		t.Errorf("the dashboard waits %s for an order the node spends up to %s on", wait,
			engine.NodeOrderWait())
	}
}

// AND WHAT IT SAYS OF A NODE THAT SOMEBODY REMOVED: a step that this list lacks has no words, a loss that it lacks can't
// be offered, and one of either that it has alone is never said.
func TestTheDashboardKnowsHowFarANodesRemovalIs(t *testing.T) {
	t.Parallel()
	var steps []string
	for _, s := range coord.RemovalSteps {
		steps = append(steps, string(s))
	}
	holdStrings(t, clientsource.Tree(t), "REMOVAL_STEPS", steps, "step of a node's removal")
	var losses []string
	for _, l := range coord.RemovalLosses {
		losses = append(losses, string(l))
	}
	holdStrings(t, clientsource.Tree(t), "REMOVAL_LOSSES", losses, "loss that a node's removal can go past")
	heldBothWays(t, "NodeRemoval", reflect.TypeFor[engine.NodeRemovalView](), 15)
	heldBothWays(t, "NodeRemovalSaid", reflect.TypeFor[engine.NodeRemovalSaid](), 5)
}

// AND ITS DIALOG WAITS PAST WHAT A REQUEST ABOUT THAT MAY TAKE, as an order's does.
func TestTheDashboardWaitsPastANodesRemoval(t *testing.T) {
	t.Parallel()
	wait := clientMillis(t, clientsource.Tree(t), "NODE_REMOVAL_TIMEOUT_MS")
	if wait <= engine.NodeRemovalWait() {
		t.Errorf("the dashboard waits %s for a removal the node spends up to %s on", wait, engine.NodeRemovalWait())
	}
}

// AND WHAT IT SAYS OF A SERVER THAT JOINS: a step that this list lacks has no words, and one it has alone is never said.
func TestTheDashboardKnowsHowFarAServerThatJoinsIs(t *testing.T) {
	t.Parallel()
	var steps []string
	for _, s := range nodejoin.Steps {
		steps = append(steps, string(s))
	}
	holdStrings(t, clientsource.Tree(t), "JOIN_STEPS", steps, "step of a server that joins")
	heldBothWays(t, "JoinMachine", reflect.TypeFor[nodejoin.Machine](), 6)
	heldBothWays(t, "NodeJoin", reflect.TypeFor[engine.NodeJoinView](), 12)
	heldBothWays(t, "NodeJoinStarted", reflect.TypeFor[engine.NodeJoinStarted](), 5)
}

// AND WHAT IT SAYS OF THE COMPANY'S DATA ON ITS WAY ONTO THREE: a step that this list lacks has no words, and one it has alone is never said.
// Its dialog waits past what a look may take, in which three servers try each other.
func TestTheDashboardKnowsHowFarTheCompanysGrowthIs(t *testing.T) {
	t.Parallel()
	var steps []string
	for _, s := range coord.FleetGrowthSteps {
		steps = append(steps, string(s))
	}
	holdStrings(t, clientsource.Tree(t), "FLEET_GROWTH_STEPS", steps, "step of the company's growth")
	heldBothWays(t, "FleetGrowthServer", reflect.TypeFor[coord.FleetGrowthServer](), 2)
	heldBothWays(t, "FleetGrowth", reflect.TypeFor[engine.FleetGrowthView](), 13)
	heldBothWays(t, "FleetGrowthSaid", reflect.TypeFor[engine.FleetGrowthSaid](), 7)
	heldBothWays(t, "FleetGrowthStarted", reflect.TypeFor[engine.FleetGrowthStarted](), 4)
	if wait := clientMillis(t, clientsource.Tree(t), "FLEET_GROWTH_TIMEOUT_MS"); wait <= engine.FleetGrowthLookWait() {
		t.Errorf("the dashboard waits %s for a look the node spends up to %s on", wait, engine.FleetGrowthLookWait())
	}
}

// clientMillis is a wait the dashboard's source names in milliseconds. The tree is the
// caller's, as [holdStrings]' is.
func clientMillis(t *testing.T, tree *clientsource.Source, name string) time.Duration {
	t.Helper()
	body, err := clientsource.Scalar(tree, name)
	if err != nil {
		t.Fatal(err)
	}
	ms, err := strconv.ParseInt(strings.ReplaceAll(body, "_", ""), 10, 64)
	if err != nil {
		t.Fatalf("%s = %q is not a number: %v", name, body, err)
	}
	return time.Duration(ms) * time.Millisecond
}

// THE REMOVAL DIALOG WAITS PAST THE NODE'S OWN WAIT ON THE MEMBER CARRYING IT:
// a dialog that gave up first would report a removal the metadata group went
// on to commit as failed.
func TestTheDashboardWaitsPastABrokerRemoval(t *testing.T) {
	t.Parallel()
	wait := clientMillis(t, clientsource.Tree(t), "BROKER_REMOVE_TIMEOUT_MS")
	if wait <= engine.BrokerRemoveWait() {
		t.Errorf("the dashboard waits %s for a removal the node waits %s on", wait,
			engine.BrokerRemoveWait())
	}
}

// AND THE SOCKET'S QUERY WAITS PAST WHAT A NODE MAY SPEND ON ITS ANSWER. The
// broker's panel asks the fleet_broker question, and the node spends up to
// [engine.BrokerReadWait] asking members for the metadata group; the Models
// page asks llm_models, and the node spends up to [engine.HarnessNamesWait] on
// a harness that has not named its models yet; and a question about the
// company's email is ended by the node after [queries.EmailAnsweredWithin],
// which says what it waited for. A query that gave up first would draw any of
// them as a failed panel on exactly the node it exists to explain.
func TestTheDashboardWaitsPastEveryReadAQueryWaitsOn(t *testing.T) {
	t.Parallel()
	wait := clientMillis(t, clientsource.Tree(t), "QUERY_TIMEOUT_MS")
	for what, spends := range map[string]time.Duration{
		"the broker's group":  engine.BrokerReadWait(),
		"a harness's names":   engine.HarnessNamesWait(),
		"the company's email": queries.EmailAnsweredWithin,
	} {
		if wait <= spends {
			t.Errorf("the dashboard waits %s for a query the node may spend %s reading %s for",
				wait, spends, what)
		}
	}
}

// holdStrings compares the list the dashboard's source tree declares as name
// with the engine's, both ways.
//
// THE TREE IS THE CALLER'S, so every gate that holds a list through this reads
// the dashboard's source in its own file — which is what
// internal/clientsource's contract gate checks of the test a row credits.
func holdStrings(t *testing.T, tree *clientsource.Source, name string, want []string, what string) {
	t.Helper()
	body, err := clientsource.Literal(tree, name)
	if err != nil {
		t.Fatal(err)
	}
	client := clientsource.Strings(body)
	if len(client) == 0 {
		t.Fatalf("the dashboard declares no %s at all, so this gate certifies nothing", what)
	}
	for _, v := range want {
		if !slices.Contains(client, v) {
			t.Errorf("the engine sends the %s %q and the dashboard's list (%v) does not "+
				"name it", what, v, client)
		}
	}
	for _, v := range client {
		if !slices.Contains(want, v) {
			t.Errorf("the dashboard names the %s %q, which the engine never sends (it "+
				"sends %v)", what, v, want)
		}
	}
}
