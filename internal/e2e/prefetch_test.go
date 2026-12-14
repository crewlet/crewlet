package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/learning"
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

// The turn-start prefetch, end to end: a memory this seat wrote reaches the
// prompt of the turn it bears on.
//
// The claim being tested is NOT "the block rendered" — the prefetch suite
// covers that against fakes. It is that a real node, with a real store,
// resolves the seat, reads its diary, runs the filter on the seat's own
// auxiliary model and puts the result in front of the executor. Every one of
// those is a wire that was not connected before.

// remember writes a memory as this seat's own, the way the persist decider
// does after a turn.
func remember(t *testing.T, n *node, content string) {
	t.Helper()
	seat, ok := n.engine.Registry().ByHandle("ceo")
	if !ok {
		t.Fatal("no CEO seat")
	}
	diary := learning.NewDiary(n.engine.Backends().Store)
	err := diary.Write(t.Context(), learning.DiaryEntry{
		ID: "mem-" + content[:4], AgentID: seat.AgentID.String(),
		Kind: learning.DiaryLong, Content: content,
		Source: "test", CreatedAt: fleettime.New(nil, nil).Started(),
	})
	if err != nil {
		t.Fatalf("write memory: %v", err)
	}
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

func TestASeatsOwnMemoryReachesTheExecutorsPrompt(t *testing.T) {
	t.Parallel()
	n := start(t)
	waitForSeat(t, n, "ceo")
	remember(t, n, "always use semantic commit messages on this repository")

	n.wake(t, "ceo", "How did the week go?")
	waitForTurn(t, n)

	system := executorPrompt(t, n)
	if !strings.Contains(system, "## Personal memory") {
		t.Fatalf("the executor prompt has no memory section:\n%s", tail(system))
	}
	// The scripted model answers every auxiliary call with the same
	// canned response, so what reaches the prompt is whichever memory the
	// filter's answer selected — the point is that the seat's OWN store
	// was read and the result was rendered, not which one it picked.
	if !strings.Contains(system, "semantic commit") &&
		!strings.Contains(system, "no stored memories surfaced") {
		t.Fatalf("neither the memory nor the empty hint rendered:\n%s", tail(system))
	}
}

// A FRESH SEAT gets no memory section at all — not an empty one. A heading
// with nothing under it tells the executor it has a memory it cannot read.
func TestAFreshSeatGetsNoMemorySection(t *testing.T) {
	t.Parallel()
	n := start(t)
	waitForSeat(t, n, "ceo")

	n.wake(t, "ceo", "How did the week go?")
	waitForTurn(t, n)

	if system := executorPrompt(t, n); strings.Contains(system, "## Personal memory") {
		t.Fatalf("a seat with nothing stored got a memory section:\n%s", tail(system))
	}
}

// tail is the last of a long prompt, for a failure message that is readable.
func tail(s string) string {
	if len(s) <= 1200 {
		return s
	}
	return "…" + s[len(s)-1200:]
}

// ── the recon path, end to end ──

// wikiInstance is a fake Confluence serving the one read a knowledge search
// makes: the CQL content search.
type wikiInstance struct {
	url string

	mu      sync.Mutex
	queries []string
}

func fakeWiki(t *testing.T) *wikiInstance {
	t.Helper()
	w := &wikiInstance{}
	server := httptest.NewServer(http.HandlerFunc(
		func(rw http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/content/search") {
				// THE CQL, not the plain query: what this asserts is
				// that the aux model's text reached the instance, and it
				// arrives wrapped in the scope clause BuildCQL adds.
				w.mu.Lock()
				w.queries = append(w.queries, r.URL.Query().Get("cql"))
				w.mu.Unlock()
				fmt.Fprint(rw, `{"results":[{"id":"page-1","title":"Staging runbook",`+
					`"space":{"key":"ENG"},`+
					`"body":{"storage":{"value":"how the proxy is wired"}}}]}`)
				return
			}
			fmt.Fprint(rw, `{"results":[]}`)
		}))
	t.Cleanup(server.Close)
	w.url = server.URL
	return w
}

func (w *wikiInstance) searched() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.queries...)
}

// wikiCompany enables Confluence WITH a read credential and a read SCOPE.
//
// Both are needed: a seat searching on the shared org credential may not
// search unscoped, because an unscoped search on a shared credential shows
// one seat pages its own account could never read. The scope is what makes
// the search permitted at all.
func wikiCompany(url string) func(string) string {
	return func(doc string) string {
		return strings.Replace(doc, "roles:\n", `integrations:
  confluence:
    url: `+url+`
    token: confluence-org-token
    webhook_secret: ${CREWLET_TEST_CONFLUENCE_SECRET}
knowledge:
  scope: [ENG]
roles:
`, 1)
	}
}

// wakeWithPointer publishes a trigger that only NAMES what changed, which is
// what the thin-trigger gate exists for — from the founder, by the Slack id the
// company document gives her seat, so the turn is worked for somebody the
// company knows (a vendor's sender it cannot place is a stranger, for whom an
// agent uses no app: ADR-0109).
func wakeWithPointer(t *testing.T, n *node, handle string) {
	t.Helper()
	body := "PR !42 got a comment"
	ev := events.New(types.ExternalNotification{
		NotificationSource: "slack", SourceEventType: "message",
		Sender: "Jane Doe", Subject: "Add the rate limiter",
		Body: body, SalientBody: &body,
		Metadata: map[string]string{
			notify.ActorField:       "U0FOUNDER",
			notify.ChannelKindField: string(types.ChannelDM),
		},
		// THE FLAG the parser sets, and the only thing that tells the
		// engine this body is a reference rather than the context.
		ContextRequiresRecon: true,
	}, events.TraceContext{})
	if err := n.engine.Backends().Queue.Publish(t.Context(),
		seatInbox(t, n, handle), ev); err != nil {
		t.Fatalf("wake %s: %v", handle, err)
	}
}

// THE WHOLE RECON PATH: a pointer trigger gates the turn-start search off,
// and the executor recovers it by ASKING — with a query it writes once it
// knows what the task actually needs.
//
// Neither half is observable without a knowledge backend, which is why this
// test stands one up: with no searcher the gate and the recovery both render
// nothing and a broken wire looks exactly like a working one.
func TestAPointerTriggerDefersTheKnowledgeSearchToTheExecutor(t *testing.T) {
	t.Parallel()
	wiki := fakeWiki(t)
	n := startWith(t, wikiCompany(wiki.url))
	waitForSeat(t, n, "ceo")
	// THE POINTER IS THE FOUNDER'S, employed: the search the executor
	// recovers is Doclet's, which an agent uses only for somebody who uses it
	// (ADR-0109).
	employFounder(t, n)

	n.model.searchOnExecute("staging login redirect proxy")
	wakeWithPointer(t, n, "ceo")
	waitForTurn(t, n)

	// THE PROMPT says to look again rather than carrying pages found by
	// searching "PR !42 got a comment".
	system := executorPrompt(t, n)
	if !strings.Contains(system, "no team documents surfaced at turn start") {
		t.Fatalf("the gated prompt does not say to search later:\n%s", tail(system))
	}
	// And the executor holds the tool that does the looking, or the
	// instruction points at nothing. OFFERED, not named in the system prompt:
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
	// would only dilute the one good query this turn has.
	searched := wiki.searched()
	if len(searched) == 0 {
		t.Fatal("no knowledge search ran at all")
	}
	// The executor's own search is recorded as a read, in the phase that
	// asked, with the query it wrote.
	read := knowledgeReadVia(t, n, types.ReadViaSearch)
	if read.Phase != types.PhaseExecute || read.Query != "staging login redirect proxy" ||
		len(read.Pages) != 1 || read.Pages[0].ID != "page-1" {
		t.Errorf("search read = %+v; want page-1 found by the executor's own query", read)
	}
	for _, query := range searched {
		if strings.Contains(query, "PR !42") {
			t.Fatalf("the search ran on the pointer: %q", query)
		}
	}
}

// A SUBSTANTIVE TRIGGER searches once at turn start and the executor does not
// ask again: the prefetch already ran against a real trigger, and searching
// anyway would spend a model call and a search to produce the block the agent
// has already read.
func TestASubstantiveTriggerSearchesOnceAtTurnStart(t *testing.T) {
	t.Parallel()
	wiki := fakeWiki(t)
	n := startWith(t, wikiCompany(wiki.url))
	waitForSeat(t, n, "ceo")

	n.wake(t, "ceo", "the staging login redirect keeps looping, can you look")
	waitForTurn(t, n)

	if system := executorPrompt(t, n); !strings.Contains(system, "Staging runbook") {
		t.Fatalf("the executor did not receive the knowledge block:\n%s", tail(system))
	}
	if got := len(wiki.searched()); got != 1 {
		t.Fatalf("a substantive trigger ran %d searches, want exactly one", got)
	}

	// AND THE PAGE IT WAS GIVEN IS RECORDED AS READ, against the page and
	// the backend its id is an address in — the half of "which pages does
	// this company's staff read" that no tool call ever shows, because the
	// engine searched on the seat's behalf.
	read := knowledgeReadVia(t, n, types.ReadViaPrefetch)
	if read.Backend != "confluence" || read.AgentHandle != "ceo" || read.Phase != "" ||
		len(read.Pages) != 1 || read.Pages[0].ID != "page-1" || read.Pages[0].Rank != 1 ||
		read.Query == "" {
		t.Errorf("prefetch read = %+v; want page-1 at rank 1 on confluence, with its query and no phase", read)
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
			full, err := n.engine.Backends().Store.Events().ByID(t.Context(), row.ID, time.Now())
			if err != nil {
				return false
			}
			var ev events.Event
			if err := json.Unmarshal(full.Payload, &ev); err != nil {
				t.Fatalf("decode stored knowledge_read: %v", err)
			}
			if read, ok := events.DataAs[*types.KnowledgeRead](&ev); ok && read.Via == via {
				found = read
				return true
			}
		}
		return false
	})
	return found
}
