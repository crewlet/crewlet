package engine

import (
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// readWakes routes the swe seat's held inbox onto run-1's record, has a hook
// take every wake item there and the job's session show it taken, and confirms
// the read: what a step of the run reading them does. It answers the queued
// lines the read took down.
func (r *routerRig) readWakes(t *testing.T, items int) tookWakes {
	t.Helper()
	ctx := t.Context()
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newRouteMemo())
	settled := r.serveWakes(t, items)
	r.runs.confirmed(ctx, mustRow(t, r.store, "run-1"), settled)
	select {
	case got := <-r.handed:
		return got
	case <-ctx.Done():
		t.Fatal("no queued line was taken down for the read")
		return tookWakes{}
	}
}

// serveWakes has a hook take the items waiting on run-1's record and answers
// what the settle of the job's session that shows it records read, unconfirmed.
func (r *routerRig) serveWakes(t *testing.T, items int) []sandbox.RunNote {
	t.Helper()
	box := boundInbox(t, r.runs, r.store, "run-1", r.job)
	viewHolds(t, box, items)
	read := box.Take(t.Context(), mcpbridge.SteerEventToolBatch, hookCall())
	settled, err := r.store.SettleHook(t.Context(), "run-1",
		sandbox.HookSettle{Launch: r.job, Held: []string{takeOf(t, read)}})
	if err != nil {
		t.Fatal(err)
	}
	return settled
}

// fileWakeAs files on run-1's job a wake standing for ev, written by seat as
// relation and owing owes: what the router files for a writer it admits.
func (r *routerRig) fileWakeAs(t *testing.T, ev *events.Event, seat string, relation steer.Relation,
	owes turn.Reply) {
	t.Helper()
	w := steer.Wake{ID: ev.ID.String(), Triggers: []string{ev.ID.String()}, Keys: deliveryKeys(ev), By: seat,
		ByKind: iam.ActorHuman, Relation: relation, OwesAnswer: true, Owes: owes.String(),
		At: ev.Timestamp, Text: "and also this, please", Conversation: "chat:C1",
		Label: provenance.Label{Source: provenance.SourceChatThread, Trust: provenance.TrustColleague}}
	if err := r.runs.fileWake(t.Context(), "run-1", r.job, w); err != nil {
		t.Fatalf("filing %s's wake: %v", seat, err)
	}
}

// A MESSAGE HANDED BACK RUNS AS ITS WRITER'S OWN TURN. The run read the
// requester's follow-up (its read claimed the delivery) and handed it back:
// dispatch keeps the delivery, which runs as a turn of its own for whoever
// wrote it, its receipt says it waits for that turn, the ledger marks it
// handed back by the run's turn, and agent_turn_joined records it handed_back.
//
// Mutation: drop the hand-back case in dropWorked, and the delivery is dropped
// as joined.
func TestAMessageHandedBackRunsAsItsWritersOwnTurn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	followUp := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	r.readWakes(t, 1)
	if err := r.runs.handBack(ctx, "run-1", r.job, []string{followUp.ID.String()}); err != nil {
		t.Fatalf("handBack: %v", err)
	}
	select {
	case got := <-r.handed:
		if got.as != chatlet.TakenHandedBack || len(got.wakes) != 1 || got.wakes[0].ID != followUp.ID.String() {
			t.Errorf("the hand-back marked %+v, want the follow-up handed back", got)
		}
	case <-ctx.Done():
		t.Fatal("the hand-back marked no receipt")
	}
	key := handedBackKey(followUp.ID.String())
	if by := r.ledger.WorkedBy(ctx, "swe", []string{key})[key]; by != "run-1" {
		t.Errorf("the ledger marks the follow-up handed back by %q, want run-1", by)
	}
	d := &Dispatcher{Completions: r.ledger, Ledgered: inbox.Ledgered}
	surviving, _ := d.dropWorked(ctx, "swe", []*events.Event{followUp})
	if len(surviving) != 1 || surviving[0].ID != followUp.ID {
		t.Fatalf("after the hand-back %d deliveries run, want the follow-up as a turn of its own", len(surviving))
	}
	var handed *types.AgentTurnJoined
	for _, ev := range r.runs.pub.(*pub).sent() {
		if j, ok := events.DataAs[*types.AgentTurnJoined](ev); ok && j.Outcome == types.JoinHandedBack {
			handed = j
		}
	}
	if handed == nil || handed.WakeID != followUp.ID.String() {
		t.Errorf("agent_turn_joined records %+v, want the follow-up handed_back", handed)
	}
}

// A MESSAGE READ AND KEPT BINDS THE TURN'S DELIVERY CHECK, whoever wrote it. A
// colleague's wake that asks for an answer, read by a step, holds the resumed
// turn to answering it: the obligation is awaited, and a no_action is sent
// back.
//
// Mutation: skip a wake by anybody but the requester in turnReply, and the
// turn owes nothing.
func TestAMessageReadAndKeptBindsTheTurnsDeliveryCheck(t *testing.T) {
	t.Parallel()
	r := newRouterRig(t)
	colleague := r.publish(t, "ceo", "chat:C1", "can you also update the changelog?", 8, true)
	r.fileWakeAs(t, colleague, "ceo", steer.RelationColleague, turn.ToolReply("chatlet"))
	r.runs.confirmed(t.Context(), mustRow(t, r.store, "run-1"), r.serveWakes(t, 1))
	reply := parkedReply(t, r.runs, mustRow(t, r.store, "run-1"))
	if !reply.Awaited() || !reply.Equal(turn.ToolReply("chatlet")) {
		t.Fatalf("a turn whose run read a colleague's ask owes %v, want its answer on chatlet", reply)
	}
	if v := turn.Check(turn.Work{Outcome: turn.OutcomeNoAction}, nil, reply, turn.Surface{}); v.Correction == "" {
		t.Error("a no_action on a turn holding a colleague's ask is accepted")
	}
}

// EVERY WRITER A READ WAKE OWES AN ANSWER HOLDS THE TURN TO IT. Two writers each
// owed an answer on a surface of their own: answering one leaves the turn's
// delivery check unsatisfied, naming the other's surface, and answering both
// satisfies it.
//
// Mutation: keep only the stronger of two tool answers in turn.Reply.With, and
// one writer's answer goes unenforced.
func TestEveryWriterAReadWakeOwesAnAnswerHoldsTheTurn(t *testing.T) {
	t.Parallel()
	r := newRouterRig(t)
	lead := r.publish(t, "lead", "chat:C1", "post the result in the thread", 8, true)
	ceo := r.publish(t, "ceo", "chat:C1", "and note it on the ticket", 9, true)
	r.fileWakeAs(t, lead, "lead", steer.RelationRequester, turn.ToolReply("slack"))
	r.fileWakeAs(t, ceo, "ceo", steer.RelationColleague, turn.ToolReply("jira"))
	r.runs.confirmed(t.Context(), mustRow(t, r.store, "run-1"), r.serveWakes(t, 1))
	reply := parkedReply(t, r.runs, mustRow(t, r.store, "run-1"))
	s := turn.Surface{Deliveries: map[string]string{"slack_post": "slack", "jira_comment": "jira"}}
	posted := []ledger.Call{{Name: "slack_post"}}
	if turn.DeliveredTo(posted, s, reply) {
		t.Fatalf("a turn owing %v counts a post on slack alone as delivered", reply)
	}
	v := turn.Check(turn.Work{Outcome: turn.OutcomeDelivered, Calls: posted}, nil, reply, s)
	if !strings.Contains(v.Correction, "`jira`") {
		t.Errorf("the check of a turn that answered only on slack says %q, want the jira answer named", v.Correction)
	}
	both := append(posted, ledger.Call{Name: "jira_comment"})
	if !turn.DeliveredTo(both, s, reply) {
		t.Errorf("a turn owing %v and delivering on both is not delivered", reply)
	}
}

// A HANDED-BACK MESSAGE IS WORKED ONCE. Its own turn records it worked by a key
// of its own, so a redelivery after that turn runs nothing again.
//
// Mutation: never record handedBackWorkedKey, and the redelivery runs again.
func TestAHandedBackMessageIsWorkedOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	followUp := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	r.readWakes(t, 1)
	if err := r.runs.handBack(ctx, "run-1", r.job, []string{followUp.ID.String()}); err != nil {
		t.Fatalf("handBack: %v", err)
	}
	d := &Dispatcher{Completions: r.ledger, Ledgered: inbox.Ledgered}
	if surviving, _ := d.dropWorked(ctx, "swe", []*events.Event{followUp}); len(surviving) != 1 {
		t.Fatalf("the handed-back delivery does not run (%d)", len(surviving))
	}
	d.recordWorked(ctx, "swe", Request{Handle: "swe", Events: []*events.Event{followUp}}, turn.Result{})
	if surviving, skipped := d.dropWorked(ctx, "swe", []*events.Event{followUp}); len(surviving) != 0 ||
		skipped[followUp.ID] != skipWorked {
		t.Errorf("a redelivery of the handed-back message after its own turn runs (%d, cause %v)",
			len(surviving), skipped[followUp.ID])
	}
}

// A CLAIM AFTER A HAND-BACK DROPS NOTHING. A wake its job was served and handed
// back before its session showed the read: the read's claim lands after, and
// records no join, moves no conversation's mark and takes down no line, so the
// delivery still runs as its own turn.
//
// Mutation: have claim ignore HandedBack, and the join is recorded and the
// conversation read through.
func TestAClaimAfterAHandBackDropsNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	followUp := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newRouteMemo())
	box := boundInbox(t, r.runs, r.store, "run-1", r.job)
	viewHolds(t, box, 1)
	read := box.Take(ctx, mcpbridge.SteerEventToolBatch, hookCall())
	if err := r.runs.handBack(ctx, "run-1", r.job, []string{followUp.ID.String()}); err != nil {
		t.Fatalf("handBack of a served wake: %v", err)
	}
	<-r.handed
	settled, err := r.store.SettleHook(ctx, "run-1", sandbox.HookSettle{Launch: r.job, Held: []string{takeOf(t, read)}})
	if err != nil {
		t.Fatal(err)
	}
	r.runs.confirmed(ctx, mustRow(t, r.store, "run-1"), settled)
	if r.ledger.Worked(ctx, "swe", []string{joinedKey(followUp.ID.String())})[joinedKey(followUp.ID.String())] {
		t.Error("a claim after the hand-back recorded the wake joined")
	}
	if mark := r.seen.Mark(ctx, "swe", "chat:C1", "chat"); !mark.IsZero() {
		t.Errorf("a claim after the hand-back read the conversation through to %v", mark)
	}
	d := &Dispatcher{Completions: r.ledger, SeenThrough: r.seen, Ledgered: inbox.Ledgered}
	if surviving, _ := d.dropWorked(ctx, "swe", []*events.Event{followUp}); len(surviving) != 1 {
		t.Errorf("after a claim behind the hand-back %d deliveries run, want the follow-up", len(surviving))
	}
}

// A HANDED-BACK MESSAGE OWES THE RUN NOTHING. Read, then handed back: the
// resumed turn is not held to its answer, its conversation is not one the
// turn's end names, and a continued session is told it was handed back.
//
// Mutation: merge handed-back wakes in turnReply, and the turn owes the answer
// its own turn gives.
func TestAHandedBackMessageOwesTheRunNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRigFor(t, "lead", "chat:C0")
	followUp := r.post(t, "lead", "chat:C0", "and also bump the version", 7)
	r.readWakes(t, 1)
	if got := parkedReply(t, r.runs, mustRow(t, r.store, "run-1")); !got.Awaited() {
		t.Fatalf("before the hand-back the turn owes %v, want the follow-up's answer", got)
	}
	if err := r.runs.handBack(ctx, "run-1", r.job, []string{followUp.ID.String()}); err != nil {
		t.Fatalf("handBack: %v", err)
	}
	row := mustRow(t, r.store, "run-1")
	if got := parkedReply(t, r.runs, row); !got.Equal(turn.NoReply()) {
		t.Errorf("after the hand-back the turn owes %v, want nothing", got)
	}
	held := r.runs.carriedWakes(row)
	if len(held) != 1 || !held[0].Wake.HandedBack ||
		!strings.Contains(prompts.WakeMessage(held[0].Wake, provenance.Boundary("BBBBBBBBBBBBBBBB"), "chat:C0"),
			"This run handed it back") {
		t.Errorf("a continued session is carried %+v, want the follow-up told handed back", held)
	}
}

// HAND_BACK REFUSES A MESSAGE THE JOB WAS NEVER HANDED: one nothing served it,
// one an earlier job read (a park between let its delivery go), and any once
// the run's ending is decided. Nothing is marked.
//
// Mutation: drop the job check, the served check or the ending's refusal from
// the store's hand-back, and a case goes red.
func TestHandBackRefusesAMessageTheJobWasNeverHanded(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	read := r.post(t, "lead", "chat:C1", "use staging", 7)
	r.readWakes(t, 1)
	unread := r.post(t, "lead", "chat:C1", "and ping me", 8)
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newRouteMemo())
	var refused *sandbox.WakeRefused
	if err := r.runs.handBack(ctx, "run-1", r.job, []string{unread.ID.String()}); !errors.As(err, &refused) {
		t.Errorf("a hand-back of a wake nothing served = %v, want it refused", err)
	}
	opened, err := r.store.BeginLaunch(ctx, sandbox.PendingRun{TurnID: "run-1", AgentID: sweAgent,
		AgentHandle: "swe", Role: "SWE", Harness: "claude-code", Continues: true}, sandbox.Fence{})
	if err != nil {
		t.Fatalf("relaunch: %v", err)
	}
	if err := r.runs.handBack(ctx, "run-1", opened.LaunchID, []string{read.ID.String()}); !errors.As(err, &refused) {
		t.Errorf("a later job's hand-back of a wake an earlier one read = %v, want it refused", err)
	}
	// Decided and not yet finished: the record is still there, and refuses.
	if _, ok, err := r.store.DecideEnding(ctx, "run-1", sandbox.Decision{License: sandbox.License{
		WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}}); err != nil || !ok {
		t.Fatalf("DecideEnding = %v, %v", ok, err)
	}
	if err := r.runs.handBack(ctx, "run-1", opened.LaunchID, []string{read.ID.String()}); !errors.Is(err,
		sandbox.ErrWakeClosed) {
		t.Errorf("a hand-back once the ending is decided = %v, want ErrWakeClosed", err)
	}
	if r.ledger.Worked(ctx, "swe", []string{handedBackKey(read.ID.String())})[handedBackKey(read.ID.String())] {
		t.Error("a refused hand-back marked the delivery handed back")
	}
}

// sent is every event p published.
func (p *pub) sent() []*events.Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]*events.Event(nil), p.events...)
}
