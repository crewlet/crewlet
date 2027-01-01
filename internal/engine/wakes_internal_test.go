package engine

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/schedule"
)

// wakesCompany is a company of two seats, one with a schedule that is never due
// here; wakesCompanyPlusCFO adds a third.
const wakesCompany = `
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
    schedules:
      - name: standup
        cron: "0 0 29 2 *"
        task: "Post the standup thread"
  - name: Dev
    handle: dev
    llm: zulu
`

var wakesCompanyPlusCFO = wakesCompany + `  - name: CFO
    handle: cfo
    llm: zulu
`

// mailboxRefuser is the engine's queue on a broker that makes no mailbox of one topic, or
// makes it and lets nobody read it.
//
// The concrete backend is embedded, not the contract: a boot asks the broker
// for what the contract does not carry (a state log's conditional append),
// which a wrapper over the interface would fail the boot on.
type mailboxRefuser struct {
	*jetstream.Queue
	mu           sync.Mutex
	made, reader string
}

// refuses has q refuse topic's mailbox from here on, and no other's.
func (q *mailboxRefuser) refuses(topic string) { q.refusing(topic, topic) }

// refusesReader has q make every mailbox from here on, and refuse whoever reads topic's.
func (q *mailboxRefuser) refusesReader(topic string) { q.refusing("", topic) }

func (q *mailboxRefuser) refusing(made, reader string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.made, q.reader = made, reader
}

// refused is the broker's answer about topic's mailbox, which it is asked to make or to
// have read.
func (q *mailboxRefuser) refused(topic string, making bool) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if making && topic == q.made || !making && topic == q.reader {
		return errors.New("the broker did not answer")
	}
	return nil
}

func (q *mailboxRefuser) EnsureSubscription(ctx context.Context, topic, group string) (bool, error) {
	if err := q.refused(topic, true); err != nil {
		return false, err
	}
	return q.Queue.EnsureSubscription(ctx, topic, group)
}

func (q *mailboxRefuser) Subscribe(ctx context.Context, topic, group string, h queue.Handler) error {
	if err := q.refused(topic, false); err != nil {
		return err
	}
	return q.Queue.Subscribe(ctx, topic, group, h)
}

// refusingBackends opens a node's backends on a fresh broker with the queue
// behind a mailboxRefuser.
func refusingBackends(t *testing.T) (*config.Bootstrap, *Backends, *mailboxRefuser) {
	t.Helper()
	b := testBootstrap(t)
	b.Store.Path = filepath.Join(t.TempDir(), "crewlet.db")
	brokertest.StoreIn(&b.Stream, filepath.Join(brokertest.TempDir(t), "stream"))
	SeedStore(t, &b)
	back, err := OpenBackends(t.Context(), &b, nil)
	if err != nil {
		t.Fatalf("OpenBackends: %v", err)
	}
	t.Cleanup(func() { back.Close(context.Background()) })
	real, ok := back.Queue.(*jetstream.Queue)
	if !ok {
		t.Fatalf("the stream is %T, not the JetStream backend this case needs", back.Queue)
	}
	refuser := &mailboxRefuser{Queue: real}
	borrowed := *back
	borrowed.Queue = refuser
	return &b, &borrowed, refuser
}

func parseWakesCompany(t *testing.T, doc string) *config.Company {
	t.Helper()
	cfg, err := config.ParseCompany([]byte(doc))
	if err != nil {
		t.Fatalf("parse the company: %v", err)
	}
	return cfg
}

// inboxTasks is the task of each letter that waits in seat's inbox, once the seat
// has a mailbox to read it by.
func inboxTasks(t *testing.T, e *Engine, seat uuid.UUID) []string {
	t.Helper()
	letters, err := e.backends.Queue.Backlog(t.Context(), topics.AgentInbox(seat), topics.AgentInboxGroup(seat), 10)
	if err != nil {
		t.Fatalf("read the inbox: %v", err)
	}
	var tasks []string
	for _, ev := range letters {
		if task, ok := events.DataAs[*types.TaskAssigned](ev); ok {
			tasks = append(tasks, task.Description)
		}
	}
	slices.Sort(tasks)
	return tasks
}

// A WAKE TO A SEAT WITHOUT A MAILBOX IS SENT, and read once the seat has one, which the
// node's next pass sees to: a fire a person asks for, a park's requeue, and a wake to a
// seat before the revision that adds it is served. No second send brings it.
//
// Mutation: confirm the seat's mailbox before a wake is sent, and the run answers
// not_ready and the park fails.
func TestAWakeToASeatWithoutAMailboxIsReadOnceItHasOne(t *testing.T) {
	t.Parallel()
	cfg := parseWakesCompany(t, wakesCompany)
	b, back, broker := refusingBackends(t)
	company, err := NewCompany(parseWakesCompany(t, wakesCompanyPlusCFO))
	if err != nil {
		t.Fatalf("NewCompany: %v", err)
	}
	ids := map[string]uuid.UUID{}
	for _, seat := range company.Seats() {
		ids[seat.Handle] = seat.ID
	}
	broker.refuses(topics.AgentInbox(ids["ceo"]))
	e, err := New(t.Context(), Options{Bootstrap: b, Company: cfg, Backends: back})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { e.Stop(context.Background()) })
	for _, handle := range []string{"ceo", "cfo"} {
		if subs, err := back.Queue.ListSubscriptions(t.Context(), topics.AgentInbox(ids[handle])); err != nil || len(subs) != 0 {
			t.Fatalf("premise: %s's mailboxes are %v, %v, want none", handle, subs, err)
		}
	}

	standup, ok := schedule.Find(e.Company().Org, types.ScheduleScopeRole, "ceo", "standup")
	if !ok {
		t.Fatal("premise: the schedule is there")
	}
	runs, err := e.RunScheduleNow(t.Context(), schedule.ManualAsk{Company: e.Company().Org, Entry: standup,
		Ask: "op-1", RequestedBy: "dev"})
	if err != nil || len(runs) != 1 || runs[0].Status != schedule.ManualFired {
		t.Fatalf("RunScheduleNow = %+v, %v, want the run sent", runs, err)
	}
	task := func(text string) *events.Event {
		return events.New(types.TaskAssigned{Description: text}, events.TraceContext{})
	}
	if err := e.park(t.Context(), "ceo", []*events.Event{task("parked")}); err != nil {
		t.Fatalf("park: %v", err)
	}
	if err := back.Queue.Publish(t.Context(), topics.AgentInbox(ids["cfo"]), task("early")); err != nil {
		t.Fatalf("publish to the seat the next revision adds: %v", err)
	}

	broker.refuses("")
	if _, _, err := e.Apply(t.Context(), parseWakesCompany(t, wakesCompanyPlusCFO), time.Now()); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got, want := inboxTasks(t, e, ids["ceo"]), []string{"Post the standup thread", "parked"}; !slices.Equal(got, want) {
		t.Errorf("ceo's inbox holds %q, want %q", got, want)
	}
	if got, want := inboxTasks(t, e, ids["cfo"]), []string{"early"}; !slices.Equal(got, want) {
		t.Errorf("cfo's inbox holds %q, want %q", got, want)
	}
}

// A NODE THAT CANNOT MAKE THE INBOUND EDGE'S MAILBOX DOES NOT BOOT: one that cannot
// hold its inbound mail routes nothing while looking healthy.
//
// Mutation: say the router's refusal and go on, and the node boots.
func TestANodeThatCannotHoldItsInboundMailDoesNotBoot(t *testing.T) {
	t.Parallel()
	b, back, broker := refusingBackends(t)
	broker.refuses(topics.NotificationsInbound)

	_, err := New(t.Context(), Options{Bootstrap: b, Company: parseWakesCompany(t, wakesCompany), Backends: back})
	if err == nil {
		t.Fatal("a node whose broker refused the inbound edge's mailbox booted anyway")
	}
	if !strings.Contains(err.Error(), "subscribe inbound") {
		t.Fatalf("the boot failed for another reason (%v); this case needs the refusal of "+
			"the inbound edge's mailbox to be what stops it", err)
	}
}
