package engine

import (
	"encoding/json"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/prefetch"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	keptbytes "github.com/crewlet/crewlet/internal/kept"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/queue"
)

// A TURN TAKES WHAT ITS STATE CAN HOLD, and the rest of its conversation's mail waits
// for the next one. A turn parks with what woke it on its run's record, which has room
// for so much (sandbox.ExecuteStateBytes): one past it was launched and then ended with
// nothing done, and its messages were taken for worked. So the queue asks before it
// makes a turn of several ([queue.TurnHolds]), and a single message was held to the same
// share as it was sent ([notify.MaxWakeText]).

// wakesHeldBy is what a turn of handle's holds of its conversation's mail.
//
// WEIGHED BY THE CODE THAT WRITES IT, never by the letters' own sizes: a text that comes
// again is there once, and one short line takes more in a prompt than on the wire. What
// makes no single wake is a turn of its first event alone ([inbox.Degraded]), so it is
// held as it comes.
func (e *Engine) wakesHeldBy(handle string) queue.TurnHolds {
	return func(evs []*events.Event) bool {
		merged, ok := mergePartition(e.notifyPrompts(), evs)
		return !ok || e.wakeWeight(handle, merged) <= notify.MaxWakeText
	}
}

// wakeWeight is what the state of a turn of handle's takes for wake, as JSON writes it:
// the prompt, what was said to it by whom, and who asked for what.
func (e *Engine) wakeWeight(handle string, wake *events.Event) int {
	evs := []*events.Event{wake}
	said := saidOnce(e.interactionsOf(evs, handle))
	work := &turnctx.Turn{Requester: requesterOf(evs, said, handle)}
	if company := e.Company(); company != nil && company.Org != nil {
		work.Org, work.Seat = company.Org, company.Org.AgentSeatByHandle(handle)
	}
	asked := builtin.AskedOf(work, wokeBy(evs, e.notifyPrompts(), e.liveParties(), work), prefetch.Heard{}, nil)
	return keptbytes.Len(DescribeTrigger(evs, provenance.NewBoundary())) + encoded(said) + encoded(asked)
}

// encoded is what v takes as JSON: nothing where it has no encoding, which the park says.
func encoded(v any) int {
	wire, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return len(wire)
}

// saidAgain is what an interaction says in place of a text that a later one has whole.
const saidAgain = "(the same as a later message)"

// saidOnce is said with each text in it once, in the last message that has it, as the
// digest its turn reads shows it. An app sends a ticket's whole text again with every
// change of it, so twenty changes would be twenty of them. WHO SAID IT AND WHEN STAYS, so
// a text that two people sent names both.
func saidOnce(said []types.InboundInteraction) []types.InboundInteraction {
	later := map[string]bool{}
	for i := len(said) - 1; i >= 0; i-- {
		text := strings.TrimSpace(said[i].Body)
		if len(text) <= len(saidAgain) {
			continue
		}
		if later[text] {
			said[i].Body = saidAgain
		}
		later[text] = true
	}
	return said
}
