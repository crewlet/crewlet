package e2e

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/store"
)

// waitForSeat blocks until this node owns the seat: publishing before the
// claim is safe (the queue is durable) but makes a later failure read as a
// lost message rather than a slow claim.
func waitForSeat(t *testing.T, n *node, handle string) {
	t.Helper()
	waitFor(t, "the seat to be claimed", func() bool {
		return slices.Contains(n.engine.Node().Host().Held(), handle)
	})
}

// waitForTurn blocks until the seat's executor has run, which is the only
// phase these tests assert about.
func waitForTurn(t *testing.T, n *node) {
	t.Helper()
	waitFor(t, "the executor to run", func() bool {
		return slices.Contains(n.model.seen(), "execute")
	})
}

// executorPrompt is the system prompt of the call that did the work.
func executorPrompt(t *testing.T, n *node) string {
	t.Helper()
	phases, systems := n.model.seen(), n.model.systemPrompts()
	for i, phase := range phases {
		if phase == "execute" && i < len(systems) {
			return systems[i]
		}
	}
	t.Fatalf("no executor call was made; phases = %v", phases)
	return ""
}

// executorOffered is the tools the request that did the work was offered: the
// ones its harness listed from the seat's tool server, which is where a tool the
// seat holds is defined, rather than any list in its system prompt.
func executorOffered(t *testing.T, n *node) []string {
	t.Helper()
	n.model.mu.Lock()
	defer n.model.mu.Unlock()
	for i, phase := range n.model.calls {
		if phase == "execute" && i < len(n.model.offered) {
			return strings.Split(n.model.offered[i], "+")
		}
	}
	t.Fatalf("no executor call was made; phases = %v", n.model.calls)
	return nil
}

// tail is the last of a long prompt, for a failure message that is readable.
func tail(s string) string {
	if len(s) <= 1200 {
		return s
	}
	return "…" + s[len(s)-1200:]
}

// ── the recon path, end to end ──

// stagingRunbook publishes a page in the company's Doclet that the executor's own
// query finds, and answers its id once a search on n does.
func stagingRunbook(t *testing.T, n *node) string {
	t.Helper()
	waitFor(t, "the native backends to hydrate", hydrated(t, n.engine))
	written, err := n.engine.PagesStore().Create(t.Context(), pageOperator(), doclet.NewPage{
		Container: "ENG", Title: "Staging runbook",
		Body: "The staging login goes through a redirect, which the proxy answers.",
	})
	if err != nil {
		t.Fatalf("publish the runbook: %v", err)
	}
	company := n.engine.Company()
	waitFor(t, "the runbook to be found", func() bool {
		got := n.engine.Knowledge().Search(t.Context(), knowledge.Query{Text: executorsQuery,
			Seat: company.Org.Role("ceo"), Org: company.Org})
		return slices.ContainsFunc(got.Hits, func(h knowledge.Hit) bool { return h.Title == "Staging runbook" })
	})
	return written.Page.ID
}

// executorsQuery is what the scripted executor searches the knowledge base for.
const executorsQuery = "staging login redirect proxy"

// searchesOf are the queries of every search of the knowledge base n's store holds.
func searchesOf(t *testing.T, n *node) []string {
	t.Helper()
	rows, err := n.engine.Backends().Store.Events().List(t.Context(),
		store.ListQuery{FloorAt: time.Now(), Type: "knowledge_read", Limit: 50})
	if err != nil {
		t.Fatalf("list the knowledge reads: %v", err)
	}
	var out []string
	for _, row := range rows {
		if read := storedKnowledgeRead(t, n, row.ID); read != nil && read.Via == types.ReadViaSearch {
			out = append(out, read.Query)
		}
	}
	return out
}

// wakeWithPointer publishes a trigger that only NAMES what changed, from the
// founder, as the company's own chat names her, so the turn is worked for
// somebody the company knows (a vendor's sender it cannot place is a stranger,
// for whom an agent uses no app: ADR-0109).
func wakeWithPointer(t *testing.T, n *node, handle string) {
	t.Helper()
	body := "PR !42 got a comment"
	ev := events.New(types.ExternalNotification{
		NotificationSource: chatlet.Source, SourceEventType: "message",
		Sender: "Jane Doe", Writer: byFounder(), Subject: "Add the rate limiter",
		Body: body, SalientBody: &body,
		Metadata: map[string]string{
			notify.ActorField:       janeSeat,
			notify.ChannelKindField: string(types.ChannelDM),
		},
	}, events.TraceContext{})
	if err := n.engine.Backends().Queue.Publish(t.Context(),
		seatInbox(t, n, handle), ev); err != nil {
		t.Fatalf("wake %s: %v", handle, err)
	}
}

// THE EXECUTOR SEARCHES THE KNOWLEDGE BASE ITSELF, with a query it writes once
// it knows what the task actually needs: the turn start searches nothing, and
// on a pointer trigger the pointer would be the worst query there is.
//
// Not observable without a page to find, which is why this test publishes one:
// over an empty knowledge base a broken wire looks exactly like a working one.
func TestTheExecutorSearchesTheKnowledgeBaseItself(t *testing.T) {
	t.Parallel()
	n := start(t)
	waitForSeat(t, n, "ceo")
	runbook := stagingRunbook(t, n)
	// THE POINTER IS THE FOUNDER'S, employed: the search the executor
	// recovers is Doclet's, which an agent uses only for somebody who uses it
	// (ADR-0109).
	employFounder(t, n)

	n.model.searchOnExecute(executorsQuery)
	wakeWithPointer(t, n, "ceo")
	waitForTurn(t, n)

	// The executor holds the tool that does the looking. OFFERED, not named
	// in the system prompt:
	// a held tool's whole definition reaches the model with every request,
	// and the system prompt lists only the tools a seat could still discover.
	if offered := executorOffered(t, n); !slices.Contains(offered, "search_knowledge") {
		t.Fatalf("the executor was not offered the search tool; it was offered %v", offered)
	}

	// THE TOOL RESULT carries what the search found, spliced back into the
	// same conversation.
	waitFor(t, "the search result to reach the executor", func() bool {
		for _, m := range n.model.toolResults() {
			if strings.Contains(m, "Staging runbook") {
				return true
			}
		}
		return false
	})

	// And the search really did run on the executor's OWN query rather than
	// on the pointer: the original task is boilerplate on a thin trigger and
	// would only dilute the one good query this turn has. It is recorded as a
	// read, in the phase that asked, with the query it wrote.
	read := knowledgeReadVia(t, n, types.ReadViaSearch)
	if read.Phase != types.PhaseExecute || read.Query != executorsQuery ||
		!slices.ContainsFunc(read.Pages, func(p types.KnowledgeReadPage) bool { return p.ID == runbook }) {
		t.Errorf("search read = %+v; want page %s found by the executor's own query", read, runbook)
	}
	if got := searchesOf(t, n); !slices.Equal(got, []string{executorsQuery}) {
		t.Fatalf("the knowledge base was searched for %q, want the executor's own query alone", got)
	}
}

// A TURN START SEARCHES NO KNOWLEDGE, however substantive its trigger: the
// pages a turn needs are the executor's to search for, and a search made on
// the trigger's words would put pages in front of it nobody chose.
func TestATurnStartSearchesNoKnowledge(t *testing.T) {
	t.Parallel()
	n := start(t)
	waitForSeat(t, n, "ceo")
	stagingRunbook(t, n)

	n.wake(t, "ceo", "the staging login redirect keeps looping, can you look")
	waitForTurn(t, n)

	if system := executorPrompt(t, n); strings.Contains(system, "Staging runbook") {
		t.Fatalf("the executor was handed a page nobody searched for:\n%s", tail(system))
	}
	if got := searchesOf(t, n); len(got) != 0 {
		t.Fatalf("the turn start searched the knowledge base: %q", got)
	}
}

// knowledgeReadVia waits for the stored knowledge_read that came in one way,
// and decodes it.
func knowledgeReadVia(t *testing.T, n *node, via types.KnowledgeReadVia) *types.KnowledgeRead {
	t.Helper()
	var found *types.KnowledgeRead
	waitFor(t, "a knowledge_read via "+string(via)+" to be stored", func() bool {
		rows, err := n.engine.Backends().Store.Events().List(t.Context(),
			store.ListQuery{FloorAt: time.Now(), Type: "knowledge_read", Limit: 50})
		if err != nil {
			return false
		}
		for _, row := range rows {
			if read := storedKnowledgeRead(t, n, row.ID); read != nil && read.Via == via {
				found = read
				return true
			}
		}
		return false
	})
	return found
}

// storedKnowledgeRead decodes one stored knowledge_read, or answers nil where the
// store does not have it to give.
func storedKnowledgeRead(t *testing.T, n *node, id string) *types.KnowledgeRead {
	t.Helper()
	full, err := n.engine.Backends().Store.Events().ByID(t.Context(), id, time.Now())
	if err != nil {
		return nil
	}
	var ev events.Event
	if err := json.Unmarshal(full.Payload, &ev); err != nil {
		t.Fatalf("decode stored knowledge_read: %v", err)
	}
	read, _ := events.DataAs[*types.KnowledgeRead](&ev)
	return read
}
