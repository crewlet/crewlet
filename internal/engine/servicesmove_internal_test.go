package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/worklet"
)

// A company that moves its tracker, knowledge base or chat to or from the engine's own
// does so with the apply, on a node that runs.

// withoutOurs is a company with none of the three.
const withoutOurs = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
roles:
  - name: CEO
    handle: ceo
    llm: zulu
    manages: [founder]
  - name: Founder
    handle: founder
    kind: human
tracker: {backend: none}
knowledge: {backend: none}
chat: {backend: none}
`

// withOurs is it with all three.
func withOurs() string {
	return strings.NewReplacer("tracker: {backend: none}", "tracker: {backend: worklet}",
		"knowledge: {backend: none}", "knowledge: {backend: doclet}",
		"chat: {backend: none}", "chat: {backend: chatlet}").Replace(withoutOurs)
}

// A NODE THAT HAS YET TO APPLY A MOVE STILL WAKES THE AGENTS. The fleet's nodes take the
// inbound deliveries from one group, so what Worklet, Doclet or Chatlet says on a node that
// has applied it comes to one that has not as often as not: a node with no parser for it
// would acknowledge it, and nobody would be woken.
//
// Mutation: register a service's parser only where the node's company uses it.
func TestANodeYetToApplyAMoveWakesTheAgents(t *testing.T) {
	t.Parallel()
	o := firstPartyChart(t)
	swe, _ := o.AgentIDFor(o.AgentSeatByHandle("swe"))
	for source, wake := range map[string]func(*testing.T, string) *events.Event{
		worklet.Source: trackerCommentWake, doclet.Source: pageCommentWake, chatlet.Source: chatMessageWake,
	} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			broker := memory.NewBroker()
			client := func() queue.EventQueue {
				q := broker.Client()
				if err := q.Start(t.Context()); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = q.Stop(context.Background()) })
				return q
			}

			// The one that is behind.
			was := &Company{Org: o, Config: parseCompany(t, withoutOurs)}
			behind := &Engine{backends: &Backends{Queue: client()}}
			behind.notify.registry = partyRegistry(o, nil)
			behind.native.Store(ownRuntime(config.CodeNone))
			svc, err := behind.inboundService(was, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			behind.notify.service = svc
			behind.reconcileNative(t.Context(), was)
			if err := svc.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = svc.Stop(context.Background()) })

			// The one that has applied it, which has the agent and whose feed says what a person wrote.
			ahead := client()
			woken := make(chan *events.Event, 1)
			if err := ahead.Subscribe(t.Context(), topics.AgentInbox(swe), "swe",
				func(_ context.Context, ev *events.Event) queue.Result {
					woken <- ev
					return queue.Ack()
				}); err != nil {
				t.Fatal(err)
			}
			unparsed := make(chan struct{}, 1)
			if err := ahead.Subscribe(t.Context(), topics.Event(types.NotificationSkipped{}.EventType()), "skips",
				func(_ context.Context, ev *events.Event) queue.Result {
					if skip, ok := events.DataAs[*types.NotificationSkipped](ev); ok && skip.Reason == string(notify.ReasonUnparsed) {
						unparsed <- struct{}{}
					}
					return queue.Ack()
				}); err != nil {
				t.Fatal(err)
			}
			said := wake(t, "ada")
			delivery, _ := events.DataAs[*types.RawWebhook](said)
			delivery.FirstParty = true
			if err := ahead.Publish(t.Context(), topics.NotificationsInbound, said); err != nil {
				t.Fatal(err)
			}
			select {
			case <-woken:
			case <-unparsed:
				t.Fatal("the node that is behind took the delivery and woke nobody")
			case <-t.Context().Done():
				t.Fatal("the delivery reached nobody")
			}
		})
	}
}

// workedWith is a tool that writes and one that searches in each service, by its field in
// the document.
var workedWith = map[string][]string{
	"tracker":   {builtin.CreateWorkItemTool, worklet.SearchWorkItemsTool},
	"knowledge": {builtin.WritePageTool, builtin.SearchKnowledgeTool},
	"chat":      {builtin.PostMessageTool, builtin.SearchMessagesTool},
}

// has is which of the three an agent of the node's current company works in: its tools, and
// for chat what its prompt names and what a decision of its may promise.
func has(t *testing.T, e *Engine) (services []string) {
	t.Helper()
	tools := e.ToolsFor("ceo")
	for service, names := range workedWith {
		held := 0
		for _, name := range names {
			if _, ok := tools.Lookup(name); ok {
				held++
			}
		}
		if held > 0 {
			services = append(services, service)
		}
		if held > 0 && held < len(names) {
			t.Errorf("of %v an agent has %d", names, held)
		}
	}
	slices.Sort(services)
	chats := slices.Contains(services, "chat")
	epoch := *e.Company()
	if named := strings.Contains(leadPrompt(t, &epoch), "@founder"); named != chats {
		t.Errorf("the prompt names people by their handle on Chatlet: %t, and the agent can write there: %t", named, chats)
	}
	if on := (liveChannels{engine: e}).ChatOf("ceo"); (on == chatlet.Source) != chats {
		t.Errorf("a decision may promise a post on %q, and the agent can write on Chatlet: %t", on, chats)
	}
	return services
}

// EVERYBODY WORKS WHERE THE COMPANY DOES, FROM THE APPLY ON: an agent in its tools, its
// prompt and what it may promise, and people in what they read and write. Whatever the
// node was started for: turning a service on or off waits for nothing.
//
// Mutation: ask what the company used when the node started, and each move is red.
func TestEverybodyWorksWhereTheCompanyDoes(t *testing.T) {
	t.Parallel()
	all := []string{"chat", "knowledge", "tracker"}
	chatAlone := strings.Replace(withoutOurs, "chat: {backend: none}", "chat: {backend: chatlet}", 1)
	for name, start := range map[string]string{"started with all three": withOurs(), "started with none": withoutOurs} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := aRunningNodeOf(t, start)
			for i, step := range []struct {
				company string
				want    []string
			}{{start, map[bool][]string{true: all}[start != withoutOurs]}, {withoutOurs, nil}, {withOurs(), all},
				{chatAlone, []string{"chat"}}} {
				if i > 0 {
					applyOK(t, e, step.company)
				}
				if got := has(t, e); !slices.Equal(got, step.want) {
					t.Errorf("step %d: an agent works in %v, want %v", i, got, step.want)
				}
				if got := peopleHave(e); !slices.Equal(got, step.want) {
					t.Errorf("step %d: people work in %v, want %v", i, got, step.want)
				}
				if got := e.Knowledge() != nil; got != slices.Contains(step.want, "knowledge") {
					t.Errorf("step %d: a search of the knowledge base asks Doclet: %t", i, got)
				}
				if waits := e.AwaitingRestart(e.Company().Config); len(waits) != 0 {
					t.Errorf("step %d: %v waits for a restart", i, waits)
				}
			}
		})
	}
}

// peopleHave is which of the three the operator's surfaces read and write on this node.
func peopleHave(e *Engine) (services []string) {
	_, reads := OperatorChat(e)
	if _, writes := OperatorChatWriter(e); reads && writes {
		services = append(services, "chat")
	}
	_, reads = OperatorPages(e)
	if _, writes := OperatorPageWriter(e); reads && writes {
		services = append(services, "knowledge")
	}
	if _, writes := OperatorWorkWriter(e); OperatorNative(e).Tracker && writes {
		services = append(services, "tracker")
	}
	return services
}

// A KEY NAMES A TASK OF THE TRACKER THAT THE COMPANY USES. One that moved to another tracker
// and kept Gitlet may have two items under one key, and a change that names it means the new
// one: Worklet's would be recorded on the change, and closed by its merge.
//
// Mutation: give the code tools the tracker that the node holds, or that of the company
// before the apply, and the key still names the old task.
func TestAChangeNamesNoTaskOfATrackerThatTheCompanyLeft(t *testing.T) {
	t.Parallel()
	const hosted = "code: {backend: gitlet}\n"
	e := newSandboxNode(t, parseCompany(t, withOurs()+hosted))
	servesCodeReads(t, e)
	at := time.Now().UTC()
	project := fmt.Sprintf("K%05d", seededProjects.Add(1))
	mustApply(t, e, "the project", func() (worklet.WriteResult, error) {
		return writesProject(t, e, statelog.NewOpID(at, "project"), project)
	})
	id := project + "-t"
	mustApply(t, e, "the task", func() (worklet.WriteResult, error) {
		return e.native.Load().writer.CreateTask(t.Context(), statelog.NewOpID(at, "create"), worklet.Task{
			V: worklet.DocumentVersion, ID: id, Project: project, Type: "task", Title: "Ship it",
			Assignee: "ceo", Status: worklet.StatusTodo, StatusGroup: worklet.GroupNotStarted,
			Priority: worklet.PriorityNormal, CreatedAt: at, UpdatedAt: at}, nil)
	})
	task, err := e.native.Load().trackerReader.Task(t.Context(), id, worklet.DetailWants{},
		statelog.Freshness{Level: statelog.DefaultReadLevel(statelog.SurfaceSeat)})
	if err != nil {
		t.Fatal(err)
	}
	lists := func() tools.Result {
		t.Helper()
		entry, ok := e.ToolsFor("ceo").Lookup(builtin.CodeListChangesTool)
		if !ok {
			t.Fatal("an agent of a company that hosts its code on Gitlet can't list its changes")
		}
		c := e.Company()
		res, err := entry.Tool.(tools.SeatCallable).CallForTurn(t.Context(), &turnctx.Turn{
			RunID: statelog.NewOpID(time.Now(), ""), Seat: c.Org.AgentSeatByHandle("ceo"), Org: c.Org,
			Lookups: turnctx.NewLookups(), Holds: turnctx.NewHolds(nil)}, map[string]any{"work": task.Task.Key})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	for _, step := range []struct {
		company string
		on      bool
	}{{"", true}, {withoutOurs + hosted, false}, {withOurs() + hosted, true}} {
		if step.company != "" {
			applyOK(t, e, step.company)
		}
		if res := lists(); res.Failed == step.on || !step.on && !strings.Contains(res.Output, "`<backend>:<id>`") {
			t.Errorf("on Worklet: %t, and %s names a task of Worklet's: %+v", step.on, task.Task.Key, res)
		}
		if deps := CodeToolDeps(e); (deps.Tasks != nil) != step.on || (deps.Closer != nil) != step.on {
			t.Errorf("on Worklet: %t, and a merge can close a task of Worklet's: %t", step.on, deps.Closer != nil)
		}
	}
}
