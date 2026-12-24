package api_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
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

// THE REMOVAL DIALOG WAITS PAST THE NODE'S OWN WAIT ON THE MEMBER CARRYING IT:
// a dialog that gave up first would report a removal the metadata group went
// on to commit as failed.
func TestTheDashboardWaitsPastABrokerRemoval(t *testing.T) {
	t.Parallel()
	body, err := clientsource.Scalar(clientsource.Tree(t), "BROKER_REMOVE_TIMEOUT_MS")
	if err != nil {
		t.Fatal(err)
	}
	ms, err := strconv.ParseInt(strings.ReplaceAll(body, "_", ""), 10, 64)
	if err != nil {
		t.Fatalf("BROKER_REMOVE_TIMEOUT_MS = %q is not a number: %v", body, err)
	}
	if wait := time.Duration(ms) * time.Millisecond; wait <= engine.BrokerRemoveWait() {
		t.Errorf("the dashboard waits %s for a removal the node waits %s on", wait,
			engine.BrokerRemoveWait())
	}
}

// AND THE SOCKET'S QUERY WAITS PAST WHAT A NODE MAY SPEND ON ITS ANSWER. The
// broker's panel asks the fleet_broker question, and the node spends up to
// [engine.BrokerReadWait] asking members for the metadata group; the Models
// page asks llm_models, and the node spends up to [engine.HarnessNamesWait] on
// a harness that has not named its models yet. A query that gave up first would
// draw either as a failed panel on exactly the node it exists to explain.
func TestTheDashboardWaitsPastEveryReadAQueryWaitsOn(t *testing.T) {
	t.Parallel()
	body, err := clientsource.Scalar(clientsource.Tree(t), "QUERY_TIMEOUT_MS")
	if err != nil {
		t.Fatal(err)
	}
	ms, err := strconv.ParseInt(strings.ReplaceAll(body, "_", ""), 10, 64)
	if err != nil {
		t.Fatalf("QUERY_TIMEOUT_MS = %q is not a number: %v", body, err)
	}
	wait := time.Duration(ms) * time.Millisecond
	for what, spends := range map[string]time.Duration{
		"the broker's group": engine.BrokerReadWait(),
		"a harness's names":  engine.HarnessNamesWait(),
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
