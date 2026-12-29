package engine

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/config"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/tools"
)

// A TURN REPORTS THE WAITING MESSAGES ITS THREAD BLOCK SHOWED IT, through the
// real [Engine.runTurn]. Only runTurn fills [turn.Result.WorkedThrough], which
// the dispatcher records (see workedthrough.go), so a dispatcher test setting
// it by hand passes with that line gone. In a chat thread the seat replied,
// then Ana asked M1, then M2 (the trigger): M2's turn is shown M1 waiting and
// reports only it, not the trigger, the root or anything up to the seat's
// reply.
func TestRunTurnReportsTheWaitingMessagesItsThreadShowedIt(t *testing.T) {
	t.Parallel()
	e := threadedEngine(t,
		ask.ChatMessage{ID: "1.0", By: "u-ana", Text: "the api test is flaking"},
		ask.ChatMessage{ID: "1.05", By: "u-swe", Text: "looking at it now"},
		ask.ChatMessage{ID: "1.1", By: "u-ana", Text: "it loops on /login"},
		ask.ChatMessage{ID: "1.2", By: "u-ana", Text: "and on /logout"},
	)
	delivery := loungeMessage("1.2", "u-ana", "and on /logout")
	delivery["thread"] = "1.0"
	trigger := loungeEvent(delivery)

	// PAST THE DEPTH GUARD, so the turn ends before any model call — after
	// the prefetch that read the thread, which is the half under test.
	res, err := e.runTurn(t.Context(), Request{
		Handle: "swe", WorkKey: "wk-thread", Depth: 3, WorkSince: time.Now().UTC(),
		Events: []*events.Event{trigger},
	})
	if err != nil {
		t.Fatalf("runTurn: %v", err)
	}
	want := []string{chatMessageKey(lounge, "C0ENG", "1.1")}
	if !slices.Equal(res.WorkedThrough, want) {
		t.Fatalf("the turn reported %v as worked through, want only M1 (%v): the dispatch "+
			"records exactly this, and a retried M1 is dropped on it", res.WorkedThrough, want)
	}
	// AND EVERY OTHER MESSAGE OF ANOTHER'S THE BLOCK HELD: M1's own key drops it.
	var shown []string
	for _, id := range []string{"1.0", "1.2"} {
		shown = append(shown, chatShownKey(lounge, "C0ENG", id, ""))
	}
	if !slices.Equal(res.ShownThrough, shown) {
		t.Errorf("the turn reported %v as shown, want every message but the seat's own and the answered one (%v)", res.ShownThrough, shown)
	}
}

// threadedEngine is an engine whose one seat is on the made-up chat, which
// answers every thread read with the given messages, oldest first — and whose
// company refuses every turn at its depth guard, so runTurn runs its prefetch
// and its bookkeeping without a model call (see [indicating]).
func threadedEngine(t *testing.T, thread ...ask.ChatMessage) *Engine {
	t.Helper()
	seat := &org.Role{Name: "SWE", DeclaredHandle: "swe", LLM: org.ProviderKeys{"only"}}
	organization := &org.Organization{Name: "Acme", Roles: []*org.Role{seat}}
	models, err := phase.NewRegistry([]phase.Entry{{Key: "only", Provider: refusingProvider{}}})
	if err != nil {
		t.Fatalf("phase.NewRegistry: %v", err)
	}
	q := memory.New()
	if err := q.Start(t.Context()); err != nil {
		t.Fatalf("queue.Start: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.Background()) })
	// A SESSION HOST, as every `crewlet run` engine has: the runner refuses
	// to be built without one, and the turn would stop there rather than at
	// the depth guard this case relies on.
	e := withSessions(t, &Engine{backends: &Backends{Queue: q, Fleet: coordmem.NewFleet()}})
	e.epoch.current.Store(&Company{
		Org: organization, Models: models, Tools: tools.NewRegistry(),
		Config: &config.Company{Name: "Acme", TurnEngine: config.TurnEngine{
			MaxIterations: 1, DelegationDepthLimit: 1,
		}},
	})
	e.notify.registry = notify.NewRegistry(organization, nil)
	e.notify.chats = []*connection.Chat{loungeChat(t, httpxtest.InProcess(t, http.NotFoundHandler()), saidInThread(thread...))}
	return e
}
