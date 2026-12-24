package engine

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// readWakes routes the swe seat's held inbox onto run-1's record, has a hook
// take every wake item there and the job's session show it taken, and confirms
// the read: what a step of the run reading them does. It answers the queued
// lines the read took down.
func (r *routerRig) readWakes(t *testing.T, items int) tookWakes {
	t.Helper()
	ctx := t.Context()
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newSeatRoute())
	settled := r.serveWakes(t, items)
	r.runs.confirmed(ctx, mustRow(t, r.store, "run-1"), settled)
	select {
	case got := <-r.handed:
		r.awaitReads(t, got)
		return got
	case <-ctx.Done():
		t.Fatal("no queued line was taken down for the read")
		return tookWakes{}
	}
}

// awaitReads waits until the record of each of got's reads is published, which
// follows the read off its path ([runSteers.joined]), where the runs publish to a [pub].
func (r *routerRig) awaitReads(t *testing.T, got tookWakes) {
	t.Helper()
	out, watched := r.runs.pub.(*pub)
	if !watched {
		return
	}
	waitFor(t, "the reads' records", func() bool {
		recorded := map[string]bool{}
		for _, ev := range out.sent() {
			if j, ok := events.DataAs[*types.AgentTurnJoined](ev); ok {
				recorded[j.WakeID] = true
			}
		}
		return !slices.ContainsFunc(got.wakes, func(w steer.Wake) bool { return !recorded[w.ID] })
	})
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
	if by := r.marks(t, key)[key]; by != "run-1" {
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
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newSeatRoute())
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
	if mark, _ := r.seen.Mark(ctx, "swe", "chat:C1", "chat"); !mark.IsZero() {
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
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newSeatRoute())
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

// errStoreDown is what [handBackRefusing] and [ledgerRefusing] answer a write
// they refuse with.
var errStoreDown = errors.New("store down")

// handBackRefusing is a run store whose hand-back write never lands, as one
// lost after the ledger's mark: a failure or the node stopping between them.
type handBackRefusing struct{ sandbox.PendingStore }

func (handBackRefusing) HandBackWakes(context.Context, string, string, []string) ([]sandbox.RunNote, error) {
	return nil, errStoreDown
}

// ledgerRefusing is a completion ledger that refuses to record the key
// refused holds, once it holds one.
type ledgerRefusing struct {
	ledgerstore.Completions
	refused atomic.Pointer[string]
}

func (l *ledgerRefusing) Record(ctx context.Context, handle, key, turnID string, at time.Time) error {
	if k := l.refused.Load(); k != nil && *k == key {
		return errStoreDown
	}
	return l.Completions.Record(ctx, handle, key, turnID, at)
}

// A HAND-BACK LOST BETWEEN ITS TWO WRITES NEVER DROPS THE MESSAGE: the ledger is
// written first. The record's write lost after the ledger's (a failure, or the
// node stopping between them): the call fails, and once a park lets the inbox
// go its delivery runs as its writer's own turn, never dropped as joined; the
// run still owes it too, so it is answered twice at worst.
//
// Mutation: write the record before the ledger in handBack, and the delivery
// is dropped as joined.
func TestAHandBackLostBetweenItsWritesNeverDropsTheMessage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	r.runs.store = handBackRefusing{r.store}
	followUp := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	r.readWakes(t, 1)
	if err := r.runs.handBack(ctx, "run-1", r.job, []string{followUp.ID.String()}); !errors.Is(err, errStoreDown) {
		t.Fatalf("a hand-back whose record was not written = %v, want the store's failure", err)
	}
	d := &Dispatcher{Completions: r.ledger, Ledgered: inbox.Ledgered}
	surviving, skipped := d.dropWorked(ctx, "swe", []*events.Event{followUp})
	if len(surviving) != 1 {
		t.Fatalf("after a hand-back lost between its writes the delivery is dropped (%v)", skipped[followUp.ID])
	}
	if got := parkedReply(t, r.runs, mustRow(t, r.store, "run-1")); !got.Awaited() {
		t.Errorf("a run whose record says nothing handed back owes %v, want the follow-up's answer", got)
	}
}

// A HAND-BACK THE LEDGER DID NOT TAKE LEAVES THE MESSAGE THE RUN'S. The record
// is never marked, so the run still owes its answer and its delivery stays
// dropped as joined: one answer, the run's.
//
// Mutation: mark the record before the ledger, and the record says handed back
// with nothing to run the delivery.
func TestAHandBackTheLedgerDidNotTakeLeavesTheMessageTheRuns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	refusing := &ledgerRefusing{Completions: r.ledger}
	r.runs.claimingIn(refusing)
	followUp := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	r.readWakes(t, 1)
	key := handedBackKey(followUp.ID.String())
	refusing.refused.Store(&key)
	if err := r.runs.handBack(ctx, "run-1", r.job, []string{followUp.ID.String()}); !errors.Is(err, errStoreDown) {
		t.Fatalf("a hand-back the ledger refused = %v, want the ledger's failure", err)
	}
	row := mustRow(t, r.store, "run-1")
	if held := r.runs.carriedWakes(row); len(held) != 1 || held[0].Wake.HandedBack {
		t.Errorf("a hand-back the ledger refused marked the record: %+v", held)
	}
	if got := parkedReply(t, r.runs, row); !got.Awaited() {
		t.Errorf("a run whose hand-back failed owes %v, want the follow-up's answer", got)
	}
	d := &Dispatcher{Completions: r.ledger, Ledgered: inbox.Ledgered}
	if surviving, skipped := d.dropWorked(ctx, "swe", []*events.Event{followUp}); len(surviving) != 0 ||
		skipped[followUp.ID] != skipJoined {
		t.Errorf("the delivery of a message its run still owes runs (%d, cause %v)", len(surviving),
			skipped[followUp.ID])
	}
}

// refusedAsGone fails unless err refuses id alone as one whose delivery is gone,
// and run turnID still owes its answer.
func (r *routerRig) refusedAsGone(t *testing.T, err error, turnID, id string) {
	t.Helper()
	var refused *sandbox.WakeRefused
	if !errors.As(err, &refused) || len(refused.Wakes) != 1 || refused.Wakes[id] != sandbox.HandBackDeliveryGone {
		t.Errorf("the hand-back = %v, want %s refused as %s", err, id, sandbox.HandBackDeliveryGone)
	}
	if got := parkedReply(t, r.runs, mustRow(t, r.store, turnID)); !got.Awaited() {
		t.Errorf("%s, refused its hand-back, owes %v, want the message's answer", turnID, got)
	}
}

// A MESSAGE WHOSE DELIVERY WAS DROPPED IS NOT HANDED BACK. Below the seat's cap
// its inbox flows while the run works, so dispatch may drop a delivery the run
// joined before the run hands it back: no turn is left to run it, so the
// hand-back is refused and the run answers it.
//
// Mutation: drop dropJoined's record, and the hand-back lets go of a message
// nothing runs.
func TestAMessageAlreadyDroppedAsJoinedIsNotHandedBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	followUp := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	r.readWakes(t, 1)
	d := &Dispatcher{Completions: r.ledger, Ledgered: inbox.Ledgered}
	for range 2 {
		if surviving, skipped := d.dropWorked(ctx, "swe", []*events.Event{followUp}); len(surviving) != 0 ||
			skipped[followUp.ID] != skipJoined {
			t.Fatalf("a delivery its run read runs (%d, cause %v)", len(surviving), skipped[followUp.ID])
		}
		id := followUp.ID.String()
		r.refusedAsGone(t, r.runs.handBack(ctx, "run-1", r.job, []string{id}), "run-1", id)
	}
}

// A DROP REDELIVERED IS DROPPED ON ITS OWN MARK: a node that died between the
// mark and the ack leaves the delivery to come back, and it is dropped again
// with nothing more to write, by a ledger that would refuse the write.
//
// Mutation: drop dropJoined's early answer, and the redelivery runs.
func TestAJoinedDeliveryRedeliveredAfterItsMarkIsDroppedAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	followUp := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	r.readWakes(t, 1)
	refusing := &ledgerRefusing{Completions: r.ledger}
	d := &Dispatcher{Completions: refusing, Ledgered: inbox.Ledgered}
	if surviving, _ := d.dropWorked(ctx, "swe", []*events.Event{followUp}); len(surviving) != 0 {
		t.Fatal("a delivery its run read runs")
	}
	key := handedBackKey(followUp.ID.String())
	refusing.refused.Store(&key)
	if surviving, _ := d.dropWorked(ctx, "swe", []*events.Event{followUp}); len(surviving) != 0 {
		t.Error("a delivery already marked dropped runs when it comes back")
	}
}

// A WAKE OF SEVERAL DELIVERIES IS HANDED BACK WHOLE OR NOT AT ALL: with one of
// them dropped, the hand-back is refused with none marked, the call's other
// wakes among them, and the run still owes the answer.
//
// Mutation: drop handBack's deliveryGone before the marks, and the deliveries
// still on the inbox are marked.
func TestAHandBackWithOneDeliveryGoneMarksNone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	first := r.publish(t, "lead", "chat:C1", "bump the version", 7, true)
	second := r.publish(t, "lead", "chat:C1", "and tag it", 8, true)
	whole := r.publish(t, "lead", "chat:C1", "ping me after", 9, true)
	wakeOf := func(evs ...*events.Event) steer.Wake {
		w := steer.Wake{ID: evs[0].ID.String(), By: "lead", ByKind: iam.ActorHuman,
			Relation: steer.RelationRequester, OwesAnswer: true, Owes: turn.ToolReply("chatlet").String(),
			At: evs[0].Timestamp, Text: "bump the version", Conversation: "chat:C1",
			Label: provenance.Label{Source: provenance.SourceChatThread, Trust: provenance.TrustColleague}}
		for _, ev := range evs {
			w.Triggers, w.Keys = append(w.Triggers, ev.ID.String()), append(w.Keys, deliveryKeys(ev)...)
		}
		return w
	}
	burst, other := wakeOf(first, second), wakeOf(whole)
	for _, w := range []steer.Wake{burst, other} {
		if err := r.runs.fileWake(ctx, "run-1", r.job, w); err != nil {
			t.Fatalf("filing wake %s: %v", w.ID, err)
		}
	}
	r.serveWakes(t, 1)
	r.runs.claim(ctx, identityOfRun(mustRow(t, r.store, "run-1")), []steer.Wake{burst, other})
	d := &Dispatcher{Completions: r.ledger, Ledgered: inbox.Ledgered}
	if surviving, _ := d.dropWorked(ctx, "swe", []*events.Event{first}); len(surviving) != 0 {
		t.Fatal("a delivery its run read runs")
	}
	r.refusedAsGone(t, r.runs.handBack(ctx, "run-1", r.job, []string{burst.ID, other.ID}), "run-1", burst.ID)
	for _, ev := range []*events.Event{first, second, whole} {
		if key := handedBackKey(ev.ID.String()); wasHandedBack(r.marks(t, key), ev.ID.String()) {
			t.Errorf("the refused hand-back marked delivery %s", ev.ID)
		}
	}
}

// racingLedger is a completion ledger on which another writer records key, as
// first, just before the caller's own record of it: past its check.
type racingLedger struct {
	ledgerstore.Completions
	key, first string
}

func (l racingLedger) Record(ctx context.Context, handle, key, turnID string, at time.Time) error {
	if key == l.key {
		if err := l.Completions.Record(ctx, handle, key, l.first, at); err != nil {
			return err
		}
	}
	return l.Completions.Record(ctx, handle, key, turnID, at)
}

// A HAND-BACK AND A DROP AT ONCE NEVER BOTH STAND: the ledger's one key names
// whichever came first. A drop that lost keeps the delivery, which runs its own
// turn; a hand-back that lost is refused, its record unmarked.
//
// Mutation: answer true from dropJoined without the read-back, and the handed
// back delivery is dropped. Drop markHandedBack's second deliveryGone, and the
// hand-back lets go of a dropped one.
func TestAHandBackAndADropAtOnceNeverBothStand(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	followUp := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	id := followUp.ID.String()
	r.readWakes(t, 1)
	d := &Dispatcher{Ledgered: inbox.Ledgered,
		Completions: racingLedger{Completions: r.ledger, key: handedBackKey(id), first: "run-1"}}
	if surviving, _ := d.dropWorked(ctx, "swe", []*events.Event{followUp}); len(surviving) != 1 {
		t.Error("a delivery handed back as it was being dropped was dropped")
	}

	r = newRouterRig(t)
	followUp = r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	id = followUp.ID.String()
	r.runs.claimingIn(racingLedger{Completions: r.ledger, key: handedBackKey(id), first: droppedAsJoined})
	r.readWakes(t, 1)
	r.refusedAsGone(t, r.runs.handBack(ctx, "run-1", r.job, []string{id}), "run-1", id)
	if held := r.runs.carriedWakes(mustRow(t, r.store, "run-1")); len(held) != 1 || held[0].Wake.HandedBack {
		t.Errorf("the hand-back that lost marked the record: %+v", held)
	}
}

// A MARK THE LEDGER WOULD NOT TAKE DROPS NOTHING: with no record that the
// delivery was dropped, a later hand-back could not tell, so it runs instead.
//
// Mutation: answer true from dropJoined on a failed record, and it is dropped.
func TestAJoinedDeliveryTheLedgerCannotMarkDroppedIsKept(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	followUp := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	r.readWakes(t, 1)
	refusing := &ledgerRefusing{Completions: r.ledger}
	key := handedBackKey(followUp.ID.String())
	refusing.refused.Store(&key)
	d := &Dispatcher{Completions: refusing, Ledgered: inbox.Ledgered}
	if surviving, _ := d.dropWorked(ctx, "swe", []*events.Event{followUp}); len(surviving) != 1 {
		t.Error("a joined delivery was dropped with no record of it")
	}
}

// ledgerUnread is a completion ledger that takes every record and shows none.
type ledgerUnread struct{ ledgerstore.Completions }

func (ledgerUnread) WorkedBy(context.Context, string, []string) (map[string]string, error) {
	return nil, nil
}

// marks is what the swe seat's ledger records under keys.
func (r *routerRig) marks(t *testing.T, keys ...string) map[string]string {
	t.Helper()
	by, err := r.ledger.WorkedBy(t.Context(), "swe", keys)
	if err != nil {
		t.Fatal(err)
	}
	return by
}

// errUnread is a mark the coordination store could not read.
var errUnread = errors.New("the store did not answer")

// marksFailing is a completion ledger that says which deliveries are worked and
// fails to read who worked them.
type marksFailing struct{ ledgerstore.Completions }

func (marksFailing) WorkedBy(context.Context, string, []string) (map[string]string, error) {
	return nil, errUnread
}

// seenFailing is a store of seen-through marks that answers none.
type seenFailing struct{ coord.SeenMarks }

func (seenFailing) SeenThrough(context.Context, string, string) (string, uint64, error) {
	return "", 0, errUnread
}

// A DELIVERY WHOSE MARKS CANNOT BE READ IS KEPT. The ledger says it is worked and
// not by whom: one its run handed back has no other turn, and one its run joined
// may be handed back yet, which a drop with no record of itself would let
// through. Each runs, a second time at worst.
//
// Mutation: read the marks as none on the error, and both are dropped.
func TestADeliveryWhoseMarksCannotBeReadIsKept(t *testing.T) {
	t.Parallel()
	for name, handedBack := range map[string]bool{"joined": false, "handed back": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRouterRig(t)
			followUp := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
			id := followUp.ID.String()
			r.readWakes(t, 1)
			if handedBack {
				if err := r.runs.handBack(ctx, "run-1", r.job, []string{id}); err != nil {
					t.Fatalf("handBack: %v", err)
				}
			}
			d := &Dispatcher{Completions: marksFailing{r.ledger}, Ledgered: inbox.Ledgered}
			if surviving, skipped := d.dropWorked(ctx, "swe", []*events.Event{followUp}); len(surviving) != 1 ||
				len(skipped) != 0 {
				t.Errorf("a delivery whose marks could not be read: %d run, skipped %v, want it run", len(surviving),
					skipped)
			}
			if _, marked := r.marks(t, handedBackKey(id))[handedBackKey(id)]; marked != handedBack {
				t.Errorf("a delivery kept is marked = %v, want %v", marked, handedBack)
			}
		})
	}
}

// A HAND-BACK THAT CANNOT TELL WHETHER A DELIVERY IS GONE MARKS NOTHING, whether
// the ledger or its conversation's mark went unread: the call fails and the run
// still owes the message.
//
// Mutation: take either unread answer for none, and the hand-back is taken.
func TestAHandBackThatCannotReadWhatDropsADeliveryMarksNothing(t *testing.T) {
	t.Parallel()
	for name, unread := range map[string]func(*routerRig){
		"the ledger":            func(r *routerRig) { r.runs.claimingIn(marksFailing{r.ledger}) },
		"its conversation read": func(r *routerRig) { r.runs.seeingThrough(ledgerstore.NewSeenThrough(seenFailing{})) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRouterRig(t)
			aside := r.serveAside(t, r.stateMove(t))
			unread(r)
			if err := r.runs.handBack(ctx, "run-1", r.job, []string{aside.ID}); !errors.Is(err, errUnread) {
				t.Errorf("a hand-back that could not read what drops the delivery = %v, want %v", err, errUnread)
			}
			if len(r.marks(t, handedBackKey(aside.ID))) != 0 {
				t.Error("it marked the delivery handed back")
			}
			if held := r.runs.carriedWakes(mustRow(t, r.store, "run-1")); len(held) != 1 || held[0].Wake.HandedBack {
				t.Errorf("it marked the record: %+v", held)
			}
		})
	}
}

// serveAside files ev on run-1's job as a wake that asks nothing and serves it,
// its read unconfirmed: no claim of it is on the ledger.
func (r *routerRig) serveAside(t *testing.T, ev *events.Event) steer.Wake {
	t.Helper()
	w := asideOf(ev)
	if err := r.runs.fileWake(t.Context(), "run-1", r.job, w); err != nil {
		t.Fatalf("filing wake %s: %v", w.ID, err)
	}
	r.serveWakes(t, 1)
	return w
}

// asideOf is ev as a wake of its requester's that asks nothing.
func asideOf(ev *events.Event) steer.Wake {
	seen := ""
	if byPosition(ev) {
		seen = notify.TriggerOf(ev)
	}
	return steer.Wake{ID: ev.ID.String(), Triggers: []string{ev.ID.String()}, Keys: deliveryKeys(ev), By: "lead",
		ByKind: iam.ActorHuman, Relation: steer.RelationRequester, At: ev.Timestamp, Text: "for your information",
		Conversation: "chat:C1", Partition: "chat:C1", Seen: seen,
		Label: provenance.Label{Source: provenance.SourceChatThread, Trust: provenance.TrustColleague}}
}

// unjoinedDrops is every way dispatch drops a delivery no run's read joined, each
// with a wake it drops: its item's state read past it by a completed turn of a
// later message, its own key recorded by its own turn or by the run it answered,
// its chat message answered in its thread by a later turn, or only shown there.
var unjoinedDrops = map[string]struct {
	wake func(*routerRig, *testing.T) *events.Event
	drop func(*testing.T, *routerRig, *events.Event)
}{
	"its conversation read past it": {(*routerRig).stateMove, func(t *testing.T, r *routerRig, _ *events.Event) {
		later := r.publish(t, "lead", "chat:C1", "and one more thing", 8, false)
		(&Dispatcher{SeenThrough: r.seen}).advanceSeen(t.Context(), "swe", []*events.Event{later})
	}},
	"worked by its own turn":        {(*routerRig).asideInChat, dropsByKey(0, "")},
	"taken as another run's answer": {(*routerRig).asideInChat, dropsByKey(0, "run-2")},
	"answered in its thread":        {(*routerRig).asideInChat, dropsByKey(1, "")},
	"shown in its thread":           {(*routerRig).asideInChat, dropsByKey(2, "")},
}

// dropsByKey records, by turn, the which-th of a chat message's three keys: its
// delivery's, its identity on its backend and that a turn was shown it.
func dropsByKey(which int, by string) func(*testing.T, *routerRig, *events.Event) {
	return func(t *testing.T, r *routerRig, ev *events.Event) {
		t.Helper()
		keys := deliveryKeys(ev)
		if len(keys) != 3 {
			t.Fatalf("the message has keys %v, want its delivery's, its identity and that it was shown", keys)
		}
		if err := r.ledger.Record(t.Context(), "swe", keys[which], by, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
}

// stateMove publishes a move of a task's status by lead at 7, which asks the swe
// seat for nothing and any later turn on the task is shown.
func (r *routerRig) stateMove(t *testing.T) *events.Event {
	t.Helper()
	return r.stateMoveAt(t, 7)
}

func (r *routerRig) stateMoveAt(t *testing.T, seq uint64) *events.Event {
	t.Helper()
	ev := events.New(types.ExternalNotification{NotificationSource: worklet.Source, SourceEventType: "status",
		Sender: "lead", Metadata: map[string]string{worklet.MetaHeaderShows: "true"},
		Writer: &types.NotificationWriter{Kind: iam.ActorHuman, Seat: "lead"}}, events.TraceContext{})
	ev.Payload = map[string]any{notify.ConversationField: "chat:C1", notify.PartitionField: "chat:C1",
		notify.TriggerField: statelog.Position{Stream: "chat", Generation: 1, Seq: seq}.String()}
	if err := r.q.Publish(t.Context(), r.subject, ev); err != nil {
		t.Fatal(err)
	}
	if !byPosition(ev) {
		t.Fatal("no later turn stands for it, so no mark drops it")
	}
	return ev
}

// asideInChat posts a message in a chat thread that asks the swe seat nothing.
func (r *routerRig) asideInChat(t *testing.T) *events.Event {
	t.Helper()
	ev := r.postChatlet(t, "lead", "chat:C1", "for your information", 7)
	n, ok := events.DataAs[*types.ExternalNotification](ev)
	if !ok {
		t.Fatal("the post is no notification")
	}
	n.Addressed, n.Owes, n.Metadata[notify.ThreadField] = false, "", "msg-0"
	if obliges(ev) {
		t.Fatal("the message asks the seat for something")
	}
	return ev
}

// NO DROP FOLLOWS A HAND-BACK, WHICHEVER KEY WOULD DROP THE DELIVERY. Handed back
// while served and never shown read, it has no key of its own on the ledger; the
// tool said it runs as a turn of its own, so it does, once.
//
// Mutation: read the marks only of deliveries whose own key is worked, and the
// first two are dropped.
func TestNoDropFollowsAHandBackWhicheverKeyWouldDropIt(t *testing.T) {
	t.Parallel()
	for name, by := range unjoinedDrops {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRouterRig(t)
			ev := by.wake(r, t)
			aside := r.serveAside(t, ev)
			if err := r.runs.handBack(ctx, "run-1", r.job, []string{aside.ID}); err != nil {
				t.Fatalf("handBack: %v", err)
			}
			by.drop(t, r, ev)
			d := &Dispatcher{Completions: r.ledger, SeenThrough: r.seen, Ledgered: inbox.Ledgered}
			if surviving, skipped := d.dropWorked(ctx, "swe", []*events.Event{ev}); len(surviving) != 1 {
				t.Fatalf("the handed-back message was dropped (%v)", skipped)
			}
			d.recordUnrun(ctx, "swe", []*events.Event{ev})
			if surviving, _ := d.dropWorked(ctx, "swe", []*events.Event{ev}); len(surviving) != 0 {
				t.Error("the handed-back message runs again after its own turn")
			}
		})
	}
}

// NO HAND-BACK FOLLOWS A DROP, WHICHEVER KEY DROPPED THE DELIVERY, though such a
// drop records nothing: the key that caused it stands, and the hand-back reads
// it. Dropped before the call, or between the call's check and its mark; or the
// key alone lands there and the delivery is still to come, which then runs.
//
// Mutation: ask deliveryGone of joined deliveries alone, and every case is
// taken; ask it the second time before the marks, and every one whose key lands
// between is.
func TestNoHandBackFollowsADropWhicheverKeyDroppedIt(t *testing.T) {
	t.Parallel()
	for name, by := range unjoinedDrops {
		for _, when := range []string{"dropped before", "dropped meanwhile", "due to be dropped meanwhile"} {
			t.Run(name+", "+when, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				r := newRouterRig(t)
				ev := by.wake(r, t)
				aside := r.serveAside(t, ev)
				d := &Dispatcher{Completions: r.ledger, SeenThrough: r.seen, Ledgered: inbox.Ledgered}
				toCome := when == "due to be dropped meanwhile"
				dropIt := func() {
					by.drop(t, r, ev)
					if toCome {
						return
					}
					if surviving, _ := d.dropWorked(ctx, "swe", []*events.Event{ev}); len(surviving) != 0 {
						t.Fatal("dispatch kept the delivery, so the case drops nothing")
					}
				}
				if when != "dropped before" {
					r.runs.claimingIn(&ledgerBetween{Completions: r.ledger, key: handedBackKey(aside.ID), first: dropIt})
				} else {
					dropIt()
				}
				err := r.runs.handBack(ctx, "run-1", r.job, []string{aside.ID})
				var refused *sandbox.WakeRefused
				if !errors.As(err, &refused) || refused.Wakes[aside.ID] != sandbox.HandBackDeliveryGone {
					t.Errorf("handing back a message dispatch dropped = %v, want it refused", err)
				}
				if held := r.runs.carriedWakes(mustRow(t, r.store, "run-1")); len(held) != 1 ||
					held[0].Wake.HandedBack {
					t.Errorf("the refused hand-back marked the record: %+v", held)
				}
				if surviving, _ := d.dropWorked(ctx, "swe", []*events.Event{ev}); toCome && len(surviving) != 1 {
					t.Error("the delivery, marked handed back before it came, was dropped")
				}
			})
		}
	}
}

// A CLAIM DOES NOT HIDE AN EARLIER DROP: the run's read is confirmed only after
// dispatch dropped the delivery, so its join lands beside the key that dropped
// it, which another turn wrote.
//
// Mutation: look at the keys of unjoined deliveries alone, and every case but
// one its own turn worked is taken: that one guards the rule.
func TestAClaimAfterADropDoesNotLetTheMessageBeHandedBack(t *testing.T) {
	t.Parallel()
	for name, by := range unjoinedDrops {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRouterRig(t)
			ev := by.wake(r, t)
			aside := r.serveAside(t, ev)
			by.drop(t, r, ev)
			d := &Dispatcher{Completions: r.ledger, SeenThrough: r.seen, Ledgered: inbox.Ledgered}
			if surviving, _ := d.dropWorked(ctx, "swe", []*events.Event{ev}); len(surviving) != 0 {
				t.Fatal("dispatch kept the delivery, so the case drops nothing")
			}
			r.runs.claim(ctx, identityOfRun(mustRow(t, r.store, "run-1")), []steer.Wake{aside})
			if by := r.marks(t, joinedKey(aside.ID))[joinedKey(aside.ID)]; by != "run-1" {
				t.Fatalf("the claim recorded the join by %q, want run-1", by)
			}
			err := r.runs.handBack(ctx, "run-1", r.job, []string{aside.ID})
			var refused *sandbox.WakeRefused
			if !errors.As(err, &refused) || refused.Wakes[aside.ID] != sandbox.HandBackDeliveryGone {
				t.Errorf("handing back a message dropped before its claim = %v, want it refused", err)
			}
		})
	}
}

// A HAND-BACK MARKED AS DISPATCH DECIDES KEEPS THE DELIVERY: the mark lands right
// after dispatch read the key that would drop it, and dispatch reads the marks
// only then.
//
// Mutation: have dropWorked read the marks before the keys, and every case is
// dropped.
func TestAHandBackMarkedAsDispatchDecidesKeepsTheDelivery(t *testing.T) {
	t.Parallel()
	for name, by := range unjoinedDrops {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRouterRig(t)
			ev := by.wake(r, t)
			r.serveAside(t, ev)
			by.drop(t, r, ev)
			mark := func() {
				if err := r.ledger.Record(ctx, "swe", handedBackKey(ev.ID.String()), "run-1", time.Now().UTC()); err != nil {
					t.Fatal(err)
				}
			}
			// THE LAST KEY READ is the ledger's, or the conversation's mark
			// where the ledger drops nothing.
			byLedger := len(r.ledger.Worked(ctx, "swe", deliveryKeys(ev))) > 0
			ledger, seen := &workedThen{Completions: r.ledger}, &seenThen{SeenMarks: coordmem.NewFleet()}
			d := &Dispatcher{Completions: ledger, SeenThrough: ledgerstore.NewSeenThrough(seen), Ledgered: inbox.Ledgered}
			if byLedger {
				ledger.then = mark
			} else {
				at, conversation := seenAt(ev)
				if err := d.SeenThrough.Advance(ctx, "swe", conversation, at); err != nil {
					t.Fatal(err)
				}
				seen.then = mark
			}
			if surviving, skipped := d.dropWorked(ctx, "swe", []*events.Event{ev}); len(surviving) != 1 {
				t.Errorf("a delivery handed back as dispatch decided was dropped (%v)", skipped)
			}
			if len(r.marks(t, handedBackKey(ev.ID.String()))) != 1 {
				t.Error("the mark never landed, so the case forces nothing")
			}
		})
	}
}

// workedThen is a completion ledger on which then happens right after it is
// asked which deliveries are worked.
type workedThen struct {
	ledgerstore.Completions
	then func()
}

func (l *workedThen) Worked(ctx context.Context, handle string, keys []string) map[string]bool {
	worked := l.Completions.Worked(ctx, handle, keys)
	if l.then != nil {
		l.then()
	}
	return worked
}

// seenThen is a store of seen-through marks on which then happens right after a
// mark is read.
type seenThen struct {
	coord.SeenMarks
	then func()
}

func (s *seenThen) SeenThrough(ctx context.Context, scope, conversation string) (string, uint64, error) {
	mark, revision, err := s.SeenMarks.SeenThrough(ctx, scope, conversation)
	if s.then != nil {
		s.then()
	}
	return mark, revision, err
}

// ledgerBetween is a completion ledger on which first happens just before key is
// recorded.
type ledgerBetween struct {
	ledgerstore.Completions
	key   string
	first func()
}

func (l *ledgerBetween) Record(ctx context.Context, handle, key, turnID string, at time.Time) error {
	if key == l.key && l.first != nil {
		first := l.first
		l.first = nil
		first()
	}
	return l.Completions.Record(ctx, handle, key, turnID, at)
}

// A HAND-BACK THE LEDGER DOES NOT SHOW LETS GO OF NOTHING: taken and not read
// back, the mark may name a drop, so the call fails and the run still owes the
// answer.
//
// Mutation: drop markHandedBack's check that its marks show, and the record is
// marked.
func TestAHandBackTheLedgerDoesNotShowMarksNoRecord(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	followUp := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	r.readWakes(t, 1)
	r.runs.claimingIn(ledgerUnread{r.ledger})
	var refused *sandbox.WakeRefused
	err := r.runs.handBack(ctx, "run-1", r.job, []string{followUp.ID.String()})
	if err == nil || errors.As(err, &refused) {
		t.Fatalf("a hand-back the ledger does not show = %v, want it failed", err)
	}
	if held := r.runs.carriedWakes(mustRow(t, r.store, "run-1")); len(held) != 1 || held[0].Wake.HandedBack {
		t.Errorf("a hand-back the ledger does not show marked the record: %+v", held)
	}
}

// A MESSAGE WHOSE OWN TURN ALREADY RAN IS NOT HANDED BACK, however that turn
// ended: abandoned, nobody was answered, and no delivery is left. Handed back by
// run-1 and run, or run as an unread wake before run-2's read of it.
//
// Mutation: drop either settled check from deliveryGone, and its case is taken.
func TestAMessageWhoseOwnTurnRanIsNotHandedBack(t *testing.T) {
	t.Parallel()
	for name, handedFirst := range map[string]bool{"handed back first": true, "never read before": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRouterRig(t)
			followUp := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
			id := followUp.ID.String()
			if handedFirst {
				r.readWakes(t, 1)
				if err := r.runs.handBack(ctx, "run-1", r.job, []string{id}); err != nil {
					t.Fatalf("run-1's hand-back: %v", err)
				}
			}
			d := &Dispatcher{Completions: r.ledger, Ledgered: inbox.Ledgered}
			d.recordUnrun(ctx, "swe", []*events.Event{followUp})
			second := r.readOnSecondRun(t, followUp)
			r.refusedAsGone(t, r.runs.handBack(ctx, "run-2", second, []string{id}), "run-2", id)
		})
	}
}

// A MESSAGE TAKEN OVER IS SETTLED BY THE TURN'S END, NEVER BY THE READ. Run-1
// handed it back and run-2 read it after. Run-2 completing with its answers
// delivered, the writer's own turn runs nothing; ended any other way, that turn
// still runs. A lost or stopped end's `delivered` is what the run was launched
// owing, true of one that owed nobody, and says nothing of this message.
//
// Mutation: record the message worked as run-2 reads it, or answer true from
// answeredBy, and every case but the answered one goes red; ask Delivered, which
// an answer from before the read makes true, and its surface's is. Drop takenOver
// from ended, and the answered one is.
func TestAMessageTakenOverIsWorkedOnlyOnceAnswered(t *testing.T) {
	t.Parallel()
	e, _ := loggingEngine(t)
	end := e.lostTurnEnding(t.Context(), sandbox.PendingRun{AgentHandle: "swe", Reply: turn.NoReply().String()},
		sandbox.RunCalls{})
	if end.Outcome != executorkeep.OutcomeLost || !end.Delivered {
		t.Fatalf("a lost run that owed nobody ended %+v, want it lost with nothing undelivered", end)
	}
	owedNobody, err := json.Marshal(end)
	if err != nil {
		t.Fatal(err)
	}
	const answered = "answered"
	for name, tc := range map[string]struct {
		end  string
		runs int
	}{
		answered:                    {`{"outcome":"completed"}`, 0},
		"its surface answered":      {`{"outcome":"completed","delivered":true}`, 1},
		"answered, then broke":      {`{"outcome":"failed","delivered":true}`, 1},
		"lost, its own answered":    {`{"outcome":"lost","delivered":true}`, 1},
		"stopped, its own answered": {`{"outcome":"stopped","delivered":true}`, 1},
		"lost, owing nobody":        {string(owedNobody), 1},
		"lost before answering":     {`{"outcome":"lost"}`, 1},
		"stopped":                   {`{"outcome":"stopped"}`, 1},
		"abandoned":                 {`{"outcome":"failed"}`, 1},
		"answer missed":             {`{"outcome":"completed"}`, 1},
		"answer unknown":            {`{"outcome":"completed","delivery_unknown":true}`, 1},
		"no end on the row":         {``, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRouterRig(t)
			followUp := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
			r.readWakes(t, 1)
			if err := r.runs.handBack(ctx, "run-1", r.job, []string{followUp.ID.String()}); err != nil {
				t.Fatalf("handBack: %v", err)
			}
			r.readOnSecondRun(t, followUp)
			d := &Dispatcher{Completions: r.ledger, Ledgered: inbox.Ledgered}
			if surviving, _ := d.dropWorked(ctx, "swe", []*events.Event{followUp}); len(surviving) != 1 {
				t.Fatal("run-2 only read the message, and its writer's own turn already runs nothing")
			}
			row := mustRow(t, r.store, "run-2")
			row.Ending = &sandbox.RecordedEnding{ID: "e-2", At: time.Now().UTC()}
			row.OwedEnd = []byte(tc.end)
			if name == answered {
				answerWakes(&row)
			}
			if err := r.runs.ended(ctx, row); err != nil {
				t.Fatalf("ended: %v", err)
			}
			if surviving, _ := d.dropWorked(ctx, "swe", []*events.Event{followUp}); len(surviving) != tc.runs {
				t.Errorf("run-2's turn ended %s and %d deliveries of the message run, want %d", tc.end,
					len(surviving), tc.runs)
			}
		})
	}
}

// A WAKE THAT OWES NO ANSWER IS TAKEN OVER BY A TURN THAT COMPLETED, its own
// answer delivered or not.
//
// Mutation: ask Delivered of it too, and the turn that missed its own answer
// takes nothing over.
func TestAWakeOwingNothingIsAnsweredByATurnThatCompleted(t *testing.T) {
	t.Parallel()
	for outcome, want := range map[executorkeep.Outcome]bool{executorkeep.OutcomeCompleted: true,
		executorkeep.OutcomeFailed: false, executorkeep.OutcomeStopped: false, executorkeep.OutcomeLost: false} {
		for _, delivered := range []bool{true, false} {
			if got := answeredBy(executorkeep.Ending{Outcome: outcome, Delivered: delivered}, steer.Wake{}); got != want {
				t.Errorf("a turn that ended %s (delivered %v) answered a wake that owes nothing = %v, want %v", outcome,
					delivered, got, want)
			}
		}
	}
}

// A RUN'S END REPORTS NOTHING OF A WAKE IT HANDED BACK. Served, never shown
// read, then handed back: the run's ending publishes no unconfirmed outcome
// for it and claims nothing, so its delivery still runs as its own turn.
//
// Mutation: drop endWakes' HandedBack skip, and the wake is published
// unconfirmed beside handed_back.
func TestARunsEndReportsNothingOfAWakeItHandedBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	followUp := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newSeatRoute())
	box := boundInbox(t, r.runs, r.store, "run-1", r.job)
	viewHolds(t, box, 1)
	box.Take(ctx, mcpbridge.SteerEventToolBatch, hookCall())
	if err := r.runs.handBack(ctx, "run-1", r.job, []string{followUp.ID.String()}); err != nil {
		t.Fatalf("handBack of a served wake: %v", err)
	}
	<-r.handed
	row := mustRow(t, r.store, "run-1")
	if err := r.runs.endWakes(ctx, row, wakeItems(row.Steer.Notes), time.Now().UTC()); err != nil {
		t.Fatalf("endWakes: %v", err)
	}
	for _, ev := range r.runs.pub.(*pub).sent() {
		if j, ok := events.DataAs[*types.AgentTurnJoined](ev); ok && j.WakeID == followUp.ID.String() &&
			j.Outcome != types.JoinHandedBack {
			t.Errorf("the run's end published the handed-back wake %s", j.Outcome)
		}
	}
	d := &Dispatcher{Completions: r.ledger, Ledgered: inbox.Ledgered}
	if surviving, _ := d.dropWorked(ctx, "swe", []*events.Event{followUp}); len(surviving) != 1 {
		t.Error("after the run's end the handed-back delivery does not run")
	}
}

// answerWakes marks every wake of row answered, as its turn's end does.
func answerWakes(row *sandbox.PendingRun) {
	for _, n := range wakeItems(row.Steer.Notes) {
		for i := range n.Wake.Wakes {
			n.Wake.Wakes[i].Answered = true
		}
	}
}

// readOnSecondRun files followUp on a second live run of the swe seat, has that
// run read and claim it, and answers its job.
func (r *routerRig) readOnSecondRun(t *testing.T, followUp *events.Event) string {
	t.Helper()
	ctx := t.Context()
	opened, err := r.store.BeginLaunch(ctx, sandbox.PendingRun{
		TurnID: "run-2", AgentID: sweAgent, AgentHandle: "swe", Role: "SWE", Harness: "claude-code",
		TraceID: "tr-2", CreatedAt: time.Now().UTC(), Requester: "lead", ConversationKey: "chat:C1",
		Steer: sandbox.RunSteer{Seat: r.runs.anchor("run-2", sweAgent, "swe")},
	}, sandbox.Fence{})
	if err != nil {
		t.Fatalf("BeginLaunch run-2: %v", err)
	}
	id := followUp.ID.String()
	w := steer.Wake{ID: id, Triggers: []string{id}, By: "lead", ByKind: iam.ActorHuman,
		Relation: steer.RelationRequester, OwesAnswer: true, Owes: turn.ToolReply("chatlet").String(),
		At: followUp.Timestamp, Text: "and also bump the version", Conversation: "chat:C1",
		Label: provenance.Label{Source: provenance.SourceChatThread, Trust: provenance.TrustColleague}}
	if err := r.runs.fileWake(ctx, "run-2", opened.LaunchID, w); err != nil {
		t.Fatalf("filing the wake on run-2: %v", err)
	}
	box := boundInbox(t, r.runs, r.store, "run-2", opened.LaunchID)
	viewHolds(t, box, 1)
	read := box.Take(ctx, mcpbridge.SteerEventToolBatch, hookCall())
	settled, err := r.store.SettleHook(ctx, "run-2",
		sandbox.HookSettle{Launch: opened.LaunchID, Held: []string{takeOf(t, read)}})
	if err != nil {
		t.Fatal(err)
	}
	r.runs.confirmed(ctx, mustRow(t, r.store, "run-2"), settled)
	return opened.LaunchID
}

// A MESSAGE ONE RUN HANDS BACK GOES TO THE OTHER IT IS ABOUT, by the runs' records, which
// a restart does not forget: both wrote in its conversation, the older was handed it
// first, and the seat's next read hands it to the second, never to the first again.
//
// Mutation: read a run that gave a message back as one that keeps it, or, with this
// node's memory gone, file it there again, and the second is never handed it.
func TestAMessageOneRunHandsBackGoesToTheOtherItIsAbout(t *testing.T) {
	t.Parallel()
	for name, restarts := range map[string]bool{"in one process": false, "after a restart": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, coordinator := besideRigCapped(t, 3)
			chartRigFor(t, r)
			anotherRun(t, r, coordinator, "run-2", "lead", "chat:C2")
			r.wroteIn(t, "run-1", "chat:C9")
			r.wroteIn(t, "run-2", "chat:C9")
			evs := []*events.Event{r.post(t, "ceo", "chat:C9", "and mind the EU region", 7)}
			id := evs[0].ID.String()
			if _, err := r.e.beside(ctx, "swe", evs); err != nil || r.heldBy(t, "run-1") != 1 || r.heldBy(t, "run-2") != 0 {
				t.Fatalf("the runs hold %d and %d messages (%v), want it on the older alone", r.heldBy(t, "run-1"),
					r.heldBy(t, "run-2"), err)
			}
			readBy(t, r, "run-1")
			if err := r.runs.handBack(ctx, "run-1", r.job, []string{id}); err != nil {
				t.Fatalf("handBack: %v", err)
			}
			if restarts {
				r.e.wakeRouters.routes = nil
			}
			if _, err := r.e.beside(ctx, "swe", evs); err != nil {
				t.Fatalf("beside: %v", err)
			}
			if _, holds := handed(t, r, "run-2"); !slices.Equal(holds, []string{id}) || r.heldBy(t, "run-1") != 1 {
				t.Errorf("run-2 holds %v and run-1 %d messages, want what run-1 handed back on run-2 too", holds,
					r.heldBy(t, "run-1"))
			}
		})
	}
}

// A MESSAGE HANDED BACK BY ONE RUN MAY BE HANDED BACK BY ANOTHER, whichever
// claimed it first: its delivery runs its own turn once, whatever run-2's end
// says, and neither run owes its answer. Run-1's hand-back made again changes
// nothing.
//
// Mutation: drop takenOver's HandedBack skip, and run-2's end settles a message
// it let go.
func TestAMessageHandedBackMayBeHandedBackByAnotherRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	followUp := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	r.readWakes(t, 1)
	id := followUp.ID.String()
	if err := r.runs.handBack(ctx, "run-1", r.job, []string{id}); err != nil {
		t.Fatalf("run-1's hand-back: %v", err)
	}
	second := r.readOnSecondRun(t, followUp)
	if err := r.runs.handBack(ctx, "run-2", second, []string{id}); err != nil {
		t.Fatalf("run-2's hand-back of a message run-1 handed back: %v", err)
	}
	if err := r.runs.handBack(ctx, "run-1", r.job, []string{id}); err != nil {
		t.Errorf("run-1's hand-back made again = %v, want it taken as the first was", err)
	}
	row := mustRow(t, r.store, "run-2")
	if got := parkedReply(t, r.runs, row); got.Awaited() {
		t.Errorf("run-2 handed the message back and still owes %v", got)
	}
	row.Ending = &sandbox.RecordedEnding{ID: "e-2", At: time.Now().UTC()}
	row.OwedEnd = []byte(`{"outcome":"completed","delivered":true}`)
	if err := r.runs.ended(ctx, row); err != nil {
		t.Fatalf("ended: %v", err)
	}
	d := &Dispatcher{Completions: r.ledger, Ledgered: inbox.Ledgered}
	if surviving, _ := d.dropWorked(ctx, "swe", []*events.Event{followUp}); len(surviving) != 1 {
		t.Error("two runs handed the message back and its writer's own turn runs nothing")
	}
}

// A MEET'S MESSAGE IS NEVER HANDED BACK: its meet settled its delivery as the
// run took it (docs/concepts/event-system.md, "A meet's message reaches a
// run"), so no turn of its own would run it, and a hand-back would leave the
// meet unanswered. Refused, the ledger and the record unmarked.
//
// Mutation: drop the meet case in handBack, and the hand-back is taken.
func TestAMeetsMessageIsNeverHandedBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	said := r.publish(t, "lead", "chat:C1", "which region?", 8, true)
	w := steer.Wake{ID: said.ID.String(), Triggers: []string{said.ID.String()}, Keys: deliveryKeys(said),
		By: "lead", ByKind: iam.ActorHuman, Relation: steer.RelationColleague, OwesAnswer: true,
		Owes: turn.MeetReply().String(), At: said.Timestamp, Text: "which region?", Meet: "meet-1", Seq: 3,
		Label: provenance.Label{Source: provenance.SourceChatThread, Trust: provenance.TrustColleague}}
	if err := r.runs.fileWake(ctx, "run-1", r.job, w); err != nil {
		t.Fatalf("filing the meet's message: %v", err)
	}
	r.serveWakes(t, 1)
	var refused *sandbox.WakeRefused
	if err := r.runs.handBack(ctx, "run-1", r.job, []string{w.ID}); !errors.As(err, &refused) ||
		refused.Wakes[w.ID] != sandbox.HandBackInAMeet {
		t.Fatalf("a hand-back of a meet's message = %v, want it refused as %s", err, sandbox.HandBackInAMeet)
	}
	if r.ledger.Worked(ctx, "swe", []string{handedBackKey(w.ID)})[handedBackKey(w.ID)] {
		t.Error("a refused hand-back of a meet's message marked its delivery handed back")
	}
	for _, n := range wakeItems(mustRow(t, r.store, "run-1").Steer.Notes) {
		for _, sealed := range n.Wake.Wakes {
			if sealed.HandedBack != nil {
				t.Errorf("a refused hand-back of a meet's message marked wake %s on the record", sealed.ID)
			}
		}
	}
}

// A WAKE THIS NODE CANNOT OPEN IS NEVER HANDED BACK: the ledger cannot be
// marked for a delivery it cannot read, and a record marked without it would
// let a park drop the message as joined. The call fails, nothing marked.
//
// Mutation: drop the count check in handBack, and the record is marked.
func TestAHandBackOfAWakeThisNodeCannotOpenRecordsNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	followUp := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	r.readWakes(t, 1)
	stranger, _ := steersOver(t, recordseal.OneKey("k9", "another fleet's key material"), r.store)
	stranger.claimingIn(r.ledger)
	err := stranger.handBack(ctx, "run-1", r.job, []string{followUp.ID.String()})
	var refused *sandbox.WakeRefused
	if err == nil || errors.As(err, &refused) || errors.Is(err, sandbox.ErrWakeClosed) {
		t.Fatalf("a hand-back of a wake this node cannot open = %v, want it failed", err)
	}
	if r.ledger.Worked(ctx, "swe", []string{handedBackKey(followUp.ID.String())})[handedBackKey(followUp.ID.String())] {
		t.Error("the failed hand-back marked the delivery handed back")
	}
	for _, n := range wakeItems(mustRow(t, r.store, "run-1").Steer.Notes) {
		for _, sealed := range n.Wake.Wakes {
			if sealed.HandedBack != nil {
				t.Errorf("the failed hand-back marked wake %s on the record", sealed.ID)
			}
		}
	}
}
