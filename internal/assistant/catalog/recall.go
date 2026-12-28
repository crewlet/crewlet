package catalog

import (
	"fmt"
	"sync"
)

// ReadConversationTool pages back through the turn's own conversation.
const ReadConversationTool = "read_conversation"

// recallCallsPerTurn bounds a segment's pages of its conversation: five, a
// hundred messages at the page size the turn reads, which reach the start of
// any conversation a person keeps going for a working day while a model
// cannot spend its rounds rereading one.
const recallCallsPerTurn = 5

// RecallTool is read_conversation: offered on every question beside the
// catalogue, never in [Tools], and never on a plan step's run in the browser,
// whose earlier runs' words are never handed back (ADR-0186). It names no
// conversation: the turn reads its own, as its owner, through the engine's
// own record and never the human-only route that lists a conversation.
func RecallTool() Tool {
	t, err := recallTool()
	if err != nil {
		panic(err)
	}
	return t
}

var recallTool = sync.OnceValues(func() (Tool, error) {
	t := Tool{
		Name: ReadConversationTool, Kind: KindRecall, Tier: TierRead,
		Phrase: "read earlier messages of this conversation", PerTurn: recallCallsPerTurn,
		Description: "Read this conversation's earlier messages, which the history above leaves " +
			"out, oldest first and numbered. An earlier answer of yours is only what was seen " +
			"and said then: the ledger beside the question outweighs it.",
		schema: object(nil, map[string]*schema{
			"before": positive("Read the messages before this number; those just before the ones "+
				"shown where left out.", recallMaxMessage),
		}),
		Label: func(a map[string]any) string {
			if n, ok := Args(a).Int("before"); ok {
				return fmt.Sprintf("Reading this conversation's messages before message %d", n)
			}
			return "Reading this conversation's earlier messages"
		},
	}
	t.Parameters = t.schema.JSON()
	return t, t.validate()
})

// recallMaxMessage bounds before: past any conversation's message count.
const recallMaxMessage = 1 << 20
