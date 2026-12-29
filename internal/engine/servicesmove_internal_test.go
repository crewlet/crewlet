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
// applies that at once, over a runtime a restart alone rebuilds (backendswitch.go).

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

// A NODE THAT WAITS FOR ITS RESTART STILL WAKES THE AGENTS. The fleet's nodes take the
// inbound deliveries from one group, so what a restarted node's Worklet, Doclet or Chatlet
// says comes to one that was built without them as often as not: a node with no parser for
// it acknowledged it, and nobody was woken.
//
// Mutation: register a service's parser only where the node was built with it.
func TestANodeBuiltBeforeAMoveWakesTheAgents(t *testing.T) {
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

			// The one that waits, built for the company as it was and handed it as it is.
			was := &Company{Org: o, Config: parseCompany(t, withoutOurs)}
			waits := &Engine{backends: &Backends{Queue: client()}}
			waits.notify.registry = partyRegistry(o, nil)
			waits.native.Store(ownRuntime(false, false))
			svc, err := waits.inboundService(was, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			waits.notify.service = svc
			waits.reconcileNative(t.Context(), was)
			waits.reconcileNative(t.Context(), &Company{Org: o, Config: parseCompany(t, withOurs())})
			if err := svc.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = svc.Stop(context.Background()) })

			// The restarted one, which has the agent and whose feed says what a person wrote.
			restarted := client()
			woken := make(chan *events.Event, 1)
			if err := restarted.Subscribe(t.Context(), topics.AgentInbox(swe), "swe",
				func(_ context.Context, ev *events.Event) queue.Result {
					woken <- ev
					return queue.Ack()
				}); err != nil {
				t.Fatal(err)
			}
			unparsed := make(chan struct{}, 1)
			if err := restarted.Subscribe(t.Context(), topics.Event(types.NotificationSkipped{}.EventType()), "skips",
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
			if err := restarted.Publish(t.Context(), topics.NotificationsInbound, said); err != nil {
				t.Fatal(err)
			}
			select {
			case <-woken:
			case <-unparsed:
				t.Fatal("the node that waits for its restart took the delivery and woke nobody")
			case <-t.Context().Done():
				t.Fatal("the delivery reached nobody")
			}
		})
	}
}

// workedWith is a tool of each service, by its field in the document.
var workedWith = map[string]string{
	"tracker": builtin.CreateWorkItemTool, "knowledge": builtin.WritePageTool, "chat": builtin.PostMessageTool,
}

// has is which of the three an agent of the node's current company works in: its tools, and
// for chat what its prompt names and what a decision of its may promise.
func has(t *testing.T, e *Engine) (services []string) {
	t.Helper()
	tools := e.ToolsFor("ceo")
	for service, name := range workedWith {
		if _, ok := tools.Lookup(name); ok {
			services = append(services, service)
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

// AN AGENT WORKS WHERE ITS COMPANY DOES AND ITS NODE CAN: in its tools, its prompt and what
// it may promise, from the apply on. Off a service, nobody reads what it would write there
// until a restart; on one that its node was built without, every promise would be refused.
//
// Mutation: hand out the tools of what the node holds alone, or of what the company uses
// alone, and a move one way or the other is red.
func TestAnAgentWorksWhereItsCompanyDoesAndItsNodeCan(t *testing.T) {
	t.Parallel()
	all := []string{"chat", "knowledge", "tracker"}
	t.Run("a node built with all three", func(t *testing.T) {
		t.Parallel()
		e, _ := aRunningNodeOf(t, withOurs())
		if got := has(t, e); !slices.Equal(got, all) {
			t.Fatalf("at the boot an agent works in %v, want all three", got)
		}
		if e.Knowledge() == nil {
			t.Fatal("at the boot a search of the knowledge base asks nothing")
		}
		applyOK(t, e, withoutOurs)
		if got := has(t, e); len(got) != 0 {
			t.Errorf("after the company moved off all three its agent works in %v", got)
		}
		if e.Knowledge() != nil {
			t.Error("after the company moved off Doclet a search of its knowledge base still asks Doclet")
		}
		if _, ok := OperatorChat(e); !ok {
			t.Error("what was said on Chatlet can't be read any more before the restart")
		}
		applyOK(t, e, strings.Replace(withoutOurs, "chat: {backend: none}", "chat: {backend: chatlet}", 1))
		if got := has(t, e); !slices.Equal(got, []string{"chat"}) {
			t.Errorf("back on Chatlet alone, an agent works in %v", got)
		}
	})
	t.Run("a node built with none", func(t *testing.T) {
		t.Parallel()
		e, _ := aRunningNodeOf(t, withoutOurs)
		applyOK(t, e, withOurs())
		if got := has(t, e); len(got) != 0 {
			t.Errorf("on a node that waits for its restart an agent works in %v", got)
		}
		if want := []string{"tracker", "knowledge", "chat"}; !slices.Equal(e.AwaitingRestart(e.Company().Config), want) {
			t.Errorf("the services that wait for a restart are %v, want %v", e.AwaitingRestart(e.Company().Config), want)
		}
	})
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
