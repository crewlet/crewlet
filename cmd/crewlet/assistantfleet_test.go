package main

import (
	"context"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/live"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// A SERVED NODE'S ASSISTANT COUNTS ITS GUARDS INTO THE NODE'S GAUGE: serving
// the API mounts the assistant, whose fleet half (engine.AssistantFleet) is
// built and started only here, building the replay guard and then the stop
// guard, each bound to the ids_held gauge of the node's own recorder. Nothing
// else builds them, so a binding left out would pass every other test and
// panic `crewlet serve` on every node with a broker.
//
// Mutation: drop AssistantFleet's Held: the serve panics, red; bind it to
// another meter: neither channel's series is there, red.
func TestAServedNodesAssistantCountsItsGuardsIntoItsGauge(t *testing.T) {
	t.Parallel()
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	e := testEngineWith(t, engine.Options{Metrics: rec})
	surface, err := serveNode(t, bootstrapFor(t, reservePort(t)), e)
	if err != nil {
		t.Fatalf("serveNode: %v", err)
	}
	if surface == nil {
		t.Fatal("no HTTP surface")
	}
	t.Cleanup(func() { surface.stop(context.Background(), logging.Get("test")) })
	if surface.assistant == nil || surface.assistant.fleet == nil {
		t.Fatal("the node mounted no assistant fleet half, so this case reaches no guard of it")
	}
	counted := map[string]bool{}
	for _, s := range rec.Read() {
		if s.Name == metrics.SignedaskIDsHeld {
			counted[s.Attrs["channel"]] = true
		}
	}
	for _, channel := range []string{live.ReplayChannel, live.StopChannel} {
		if !counted[channel] {
			t.Errorf("the node's gauge counts no ids of %s (it counts %v)", channel, counted)
		}
	}
}

// A DRAINING NODE STOPS ITS TURNS UNTIL THE LAST HAS ENDED: shutdown drains
// the engine, which gives presence up, and only then closes the assistant
// (httpSurface.stop), whose fleet answers peers' stops and holds the runner
// lease. The fleet withdraws only once the service's Close has returned, so
// a stop arriving while a turn still runs is answered and carried out.
//
// Mutation: close the fleet first in closeInOrder, red.
func TestTheAssistantsFleetWithdrawsOnlyOnceItsTurnsHaveEnded(t *testing.T) {
	t.Parallel()
	var turnsEnded bool
	turns := closeFunc(func(context.Context) error { turnsEnded = true; return nil })
	var closes, early int
	fleet := closeFunc(func(context.Context) error {
		closes++
		if !turnsEnded {
			early++
		}
		return nil
	})
	closeInOrder(t.Context(), turns, fleet, logging.Get("assistant"))
	if closes == 0 || early != 0 {
		t.Fatalf("the fleet withdrew %d times, %d of them before the turns had ended; want it "+
			"withdrawn only after them", closes, early)
	}
	closeInOrder(t.Context(), turns, nil, logging.Get("assistant"))
}

// closeFunc is a Close the case records.
type closeFunc func(context.Context) error

func (f closeFunc) Close(ctx context.Context) error { return f(ctx) }
