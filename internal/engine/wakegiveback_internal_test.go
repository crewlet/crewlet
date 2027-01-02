package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/ledger"
	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
	"github.com/crewlet/crewlet/internal/agent/phase"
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
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// dispatcher is swe's dispatch over r's ledger, its marks and its run records.
func (r *routerRig) dispatcher() *Dispatcher {
	return &Dispatcher{Completions: r.ledger, SeenThrough: r.seen, Ledgered: inbox.Ledgered, Dropped: r.runs}
}

// endingRow is run-1's row as its ending finds it: end owed, stopped by stop.
func (r *routerRig) endingRow(t *testing.T, end string, stop *sandbox.RunStop) sandbox.PendingRun {
	t.Helper()
	row := mustRow(t, r.store, "run-1")
	row.Ending = &sandbox.RecordedEnding{ID: "e-1", At: time.Now().UTC()}
	row.OwedEnd, row.Stop = []byte(end), stop
	return row
}

// keeps is which of evs dispatch keeps for a turn, and what that turn is told of
// the run that read them.
func (r *routerRig) keeps(ctx context.Context, d *Dispatcher, evs ...*events.Event) ([]*events.Event,
	[]prompts.EarlierRun) {
	out, _, earlier, _ := d.dropWorkedTelling(ctx, "swe", evs)
	return out, earlierRunsOf(out, earlier)
}

// republished is every message the runs published onto an inbox, by id.
func (r *routerRig) republished() map[uuid.UUID]*events.Event {
	out := map[uuid.UUID]*events.Event{}
	for _, ev := range r.runs.pub.(*pub).sent() {
		if _, ok := events.DataAs[*types.ExternalNotification](ev); ok {
			out[ev.ID] = ev
		}
	}
	return out
}

// joinedAs is what agent_turn_joined records each wake came to: how it ended
// after its read, or `delivered` where nothing followed it. BY KIND, never by the
// records' times, which can tie: the read's own record is published behind the
// read, in no order, and what follows a read is one end. That end is never under
// the read's id, or the event stream takes it for the read's repeat, and the
// read's record carries the time the read was recorded at.
func (r *routerRig) joinedAs(t *testing.T) map[string]types.JoinOutcome {
	t.Helper()
	reads := map[int64]bool{}
	for _, n := range mustRow(t, r.store, "run-1").Steer.Notes {
		if n.Read != nil && !n.Read.At.IsZero() {
			reads[n.Read.At.UnixNano()] = true
		}
	}
	out := map[string]types.JoinOutcome{}
	for _, ev := range r.runs.pub.(*pub).sent() {
		j, ok := events.DataAs[*types.AgentTurnJoined](ev)
		if !ok {
			continue
		}
		read := uuid.NewSHA1(steerJoinedNamespace, []byte(j.TurnID+"/"+j.WakeID))
		if (j.Outcome == types.JoinHandedBack || j.Outcome == types.JoinStopped) && ev.ID == read {
			t.Errorf("wake %s is recorded %s under its read's own id", j.WakeID, j.Outcome)
		}
		if j.Outcome == types.JoinDelivered && !reads[ev.Timestamp.UnixNano()] {
			t.Errorf("wake %s is recorded read at %v, which is no read's time on the record", j.WakeID, ev.Timestamp)
		}
		switch prev, seen := out[j.WakeID]; {
		case !seen || prev == types.JoinDelivered:
			out[j.WakeID] = j.Outcome
		case j.Outcome != types.JoinDelivered && j.Outcome != prev:
			t.Errorf("wake %s is recorded both %s and %s", j.WakeID, prev, j.Outcome)
		}
	}
	return out
}

// stopBy is a stop of the run by seat, a person.
func stopBy(seat string) *sandbox.RunStop {
	return &sandbox.RunStop{By: seat, ByKind: string(iam.ActorHuman)}
}

// A RUN THAT ENDS WITHOUT ANSWERING A MESSAGE IT READ GIVES IT BACK, ONCE, however
// it ended and wherever the delivery is by then: still on the inbox, or dropped
// while the run was parked, when the copy the drop kept runs in its place. Its
// own turn is told which run read it and how that ended; an ending retried adds
// nothing; and once that turn worked it, nothing runs it again.
//
// Mutations: skip giveBack in ended, and nothing runs; publish the copy under
// the delivery's own id, or unmarked, and dispatch drops it; read the marks only
// of what a key would drop, and a copy's turn is not told of the run.
func TestARunThatEndsWithoutAnsweringAMessageGivesItBackOnce(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		end  string
		stop *sandbox.RunStop
		told prompts.EarlierRun
	}{
		"lost": {`{"outcome":"lost","delivered":true}`, nil,
			prompts.EarlierRun{Outcome: executorkeep.OutcomeLost}},
		"stopped by somebody else": {`{"outcome":"stopped","stopped_by":"pm"}`, stopBy("pm"),
			prompts.EarlierRun{Outcome: executorkeep.OutcomeStopped, StoppedBy: "pm"}},
		"stopped by a login of the writer's name": {`{"outcome":"stopped","stopped_by":"lead"}`,
			&sandbox.RunStop{By: "lead", ByKind: string(iam.ActorOperator)},
			prompts.EarlierRun{Outcome: executorkeep.OutcomeStopped, StoppedBy: "lead"}},
		"abandoned": {`{"outcome":"failed"}`, nil, prompts.EarlierRun{Outcome: executorkeep.OutcomeFailed}},
		"completed, the answer missed": {`{"outcome":"completed"}`, nil,
			prompts.EarlierRun{Outcome: executorkeep.OutcomeCompleted}},
		"no end on the row": {``, nil, prompts.EarlierRun{}},
	} {
		for _, where := range []string{"on the inbox", "dropped while parked"} {
			t.Run(name+", "+where, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				r := newRouterRig(t)
				asked := r.postChatlet(t, "lead", "chat:C1", "and also bump the version", 7)
				r.readWakes(t, 1)
				d := r.dispatcher()
				if where == "dropped while parked" {
					if kept, _ := r.keeps(ctx, d, asked); len(kept) != 0 {
						t.Fatal("the joined delivery was kept, so the case drops nothing")
					}
				}
				row := r.endingRow(t, tc.end, tc.stop)
				for range 2 {
					if err := r.runs.ended(ctx, row); err != nil {
						t.Fatalf("ended: %v", err)
					}
				}
				arrives := asked
				copies := r.republished()
				if where == "dropped while parked" {
					if arrives = copies[givenBackID("run-1", asked.ID.String())]; arrives == nil || len(copies) != 1 {
						t.Fatalf("the ending published %d messages, want the dropped one under its own id", len(copies))
					}
				} else if len(copies) != 0 {
					t.Fatalf("the ending published %d messages beside the one still on the inbox", len(copies))
				}
				kept, told := r.keeps(ctx, d, arrives)
				if len(kept) != 1 {
					t.Fatal("the unanswered message runs no turn of its own")
				}
				want := tc.told
				want.Turn, want.Messages, want.Of = "run-1", 1, 1
				if len(told) != 1 || told[0] != want {
					t.Errorf("its turn is told %+v, want %+v", told, want)
				}
				if got := r.joinedAs(t)[asked.ID.String()]; got != types.JoinHandedBack {
					t.Errorf("agent_turn_joined records it %q, want handed_back", got)
				}
				d.recordUnrun(ctx, "swe", []*events.Event{arrives})
				if kept, _ := r.keeps(ctx, d, arrives); len(kept) != 0 {
					t.Error("the message runs again after its own turn worked it")
				}
			})
		}
	}
}

// AN ANSWERED MESSAGE IS NEVER GIVEN BACK, nor one a completed run read that asked
// for nothing, dropped before the ending or after it: the record gone, its drop
// keeps no copy and stands.
//
// Mutation: keep a delivery whose run has no record left, and every answered
// message runs twice.
func TestAnAnsweredMessageIsNotGivenBack(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		end  string
		asks bool
	}{
		"answered":             {`{"outcome":"completed","delivered":true}`, true},
		"asked for no answer":  {`{"outcome":"completed"}`, false},
		"asked none, answered": {`{"outcome":"completed","delivered":true}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRouterRig(t)
			asked := r.publish(t, "lead", "chat:C1", "for the release", 7, tc.asks)
			r.readWakes(t, 1)
			row := r.endingRow(t, tc.end, nil)
			if tc.asks {
				answerWakes(&row)
			}
			if err := r.runs.ended(ctx, row); err != nil {
				t.Fatalf("ended: %v", err)
			}
			d := r.dispatcher()
			d.Dropped = goneRun{r.runs}
			if kept, _ := r.keeps(ctx, d, asked); len(kept) != 0 || len(r.republished()) != 0 {
				t.Errorf("%d deliveries kept and %d published, want none", len(kept), len(r.republished()))
			}
		})
	}
}

// goneRun is copies kept beside a run whose record is deleted.
type goneRun struct{ runs *runSteers }

func (g goneRun) keepCopy(ctx context.Context, _ string, ev *events.Event) error {
	return g.runs.keepCopy(ctx, "run-gone", ev)
}
func (g goneRun) forgetCopy(ctx context.Context, _, trigger string) bool {
	return g.runs.forgetCopy(ctx, "run-gone", trigger)
}
func (goneRun) keepTaken(context.Context, string, *events.Event) (bool, error) { return false, nil }

// WHAT ASKED FOR NOTHING IS GIVEN BACK ONLY BY A RUN CUT SHORT: a completed one
// read it, which is all it asked.
//
// Mutation: give back only what is owed an answer, and a lost run's reader is
// never told.
func TestALostRunGivesBackWhatAskedForNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	aside := r.publish(t, "lead", "chat:C1", "the freeze moved to Friday", 7, false)
	r.readWakes(t, 1)
	if err := r.runs.ended(ctx, r.endingRow(t, `{"outcome":"lost"}`, nil)); err != nil {
		t.Fatalf("ended: %v", err)
	}
	if kept, _ := r.keeps(ctx, r.dispatcher(), aside); len(kept) != 1 {
		t.Error("a message a lost run read was dropped")
	}
}

// THE STOPPER'S OWN MESSAGE ENDS WITH THE STOP, and says so, whether the stop
// landed on the run or under the resumed turn's own frame: given back, it would
// start again the work its writer just stopped. Stopped by anybody else in either
// place, it is given back.
//
// Mutations: drop giveBack's stoppedByWriter case, or have stoppedByWriter read
// the run's stop alone, and a stopper's own message runs.
func TestAStoppersOwnMessageEndsWithTheStop(t *testing.T) {
	t.Parallel()
	inFrame := func(by string) sandbox.EndFacts {
		return stopFacts(&stopError{pause: coord.SeatPause{By: by, ByKind: iam.ActorHuman}, handle: "swe"})
	}
	for name, tc := range map[string]struct {
		by    string
		stop  *sandbox.RunStop
		facts sandbox.EndFacts
		runs  bool
	}{
		"on the run, by its writer":           {by: "lead", stop: stopBy("lead")},
		"in the turn's frame, by its writer":  {by: "lead", facts: inFrame("lead")},
		"on the run, by somebody else":        {by: "pm", stop: stopBy("pm"), runs: true},
		"in the turn's frame, by another one": {by: "pm", facts: inFrame("pm"), runs: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRouterRig(t)
			own := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
			r.readWakes(t, 1)
			row := r.owedRow(t, `{"outcome":"stopped","stopped_by":"`+tc.by+`"}`, tc.facts)
			row.Stop = tc.stop
			if err := r.runs.ended(ctx, row); err != nil {
				t.Fatalf("ended: %v", err)
			}
			kept, _ := r.keeps(ctx, r.dispatcher(), own)
			if runs := len(kept) == 1; runs != tc.runs {
				t.Errorf("the message runs a turn of its own: %v, want %v", runs, tc.runs)
			}
			outcome, as := types.JoinStopped, chatlet.TakenStopped
			if tc.runs {
				outcome, as = types.JoinHandedBack, chatlet.TakenHandedBack
			}
			if got := r.joinedAs(t)[own.ID.String()]; got != outcome {
				t.Errorf("agent_turn_joined records it %q, want %q", got, outcome)
			}
			select {
			case got := <-r.handed:
				if got.as != as || len(got.wakes) != 1 || got.wakes[0].ID != own.ID.String() {
					t.Errorf("its receipt is marked %+v, want %q", got, as)
				}
			default:
				t.Error("its receipt says nothing of the stop")
			}
		})
	}
}

// owedRow is run-1's row as its ending finds it once its turn's frame owed end
// with facts beside it, through the store.
func (r *routerRig) owedRow(t *testing.T, end string, facts sandbox.EndFacts) sandbox.PendingRun {
	t.Helper()
	row, wrote, err := r.store.OweEnd(t.Context(), "run-1", []byte(end), facts)
	if err != nil || !wrote {
		t.Fatalf("OweEnd: %v, %v", wrote, err)
	}
	row.Ending = &sandbox.RecordedEnding{ID: "e-1", At: time.Now().UTC()}
	return row
}

// A COMPLETED TURN GIVES BACK ONLY THE MESSAGES IT DID NOT ANSWER, one by one: a
// message is answered by a delivery on its writer's surface the model wrote once it
// had seen it, in that round or a later one, the last or not. A call of that round
// counts by its time alone, and so does one a later round's log took late or kept no
// line of, which may be that round's. Whatever the turn's Delivered says.
//
// Mutations: mark every wake by the turn's Delivered, or count any answer of the
// round that read it, or any round's; judge by the read's own time; count one of no
// known time, or two clocks', and a message answered before its read is lost, as is
// one where a late call counts without its time; count none of that round's, and an
// answered one runs again.
func TestACompletedTurnGivesBackOnlyWhatItDidNotAnswer(t *testing.T) {
	t.Parallel()
	chat, tracker := turn.ToolReply("chatlet"), turn.ToolReply("work")
	readAt := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	before, after := readAt.Add(-time.Minute), readAt.Add(time.Minute)
	on := func(clock string, round int, written time.Time, answers ...turn.Reply) []turn.RoundAnswers {
		out := turn.RoundAnswers{Round: round}
		for _, a := range answers {
			given := turn.GivenAnswer{Reply: a, Own: true}
			if !written.IsZero() {
				given.Written = []incarnation.Instant{{At: written, Clock: clock}}
			}
			out.Answers = append(out.Answers, given)
		}
		return []turn.RoundAnswers{out}
	}
	at := func(round int, written time.Time, answers ...turn.Reply) []turn.RoundAnswers {
		return on(routerClock, round, written, answers...)
	}
	late := func(answered []turn.RoundAnswers) []turn.RoundAnswers {
		for i := range answered[0].Answers {
			answered[0].Answers[i].Own = false
		}
		return answered
	}
	for name, tc := range map[string]struct {
		answered []turn.RoundAnswers
		inReview bool
		unseen   bool
		back     bool
	}{
		"answered after its read, then sent back":         {answered: at(2, after, chat)},
		"answered in a later round":                       {answered: at(3, after, chat, tracker)},
		"answered in a later round, at no known time":     {answered: at(3, time.Time{}, chat)},
		"answered in that round before its read":          {answered: at(2, before, chat), back: true},
		"answered in that round at no known time":         {answered: at(2, time.Time{}, chat), back: true},
		"answered in that round, seen at no known time":   {answered: at(2, after, chat), unseen: true, back: true},
		"answered in a later round, seen at none known":   {answered: at(3, after, chat), unseen: true},
		"answered in that round, by another node's clock": {answered: on("node-b:boot-1", 2, after, chat), back: true},
		"answered in that round, after a restart":         {answered: on("node-a:boot-2", 2, after, chat), back: true},
		"answered in that round, by no known clock":       {answered: on("", 2, after, chat), back: true},
		"answered in a later round on another node":       {answered: on("node-b:boot-1", 3, before, chat)},
		"a call before its read, listed a round later":    {answered: late(at(3, before, chat)), back: true},
		"a call after its read, listed a round later":     {answered: late(at(3, after, chat))},
		"a call at no known time, listed a round later":   {answered: late(at(3, time.Time{}, chat)), back: true},
		"answered only in an earlier round":               {answered: at(1, after, chat), back: true},
		"only somebody waiting elsewhere answered":        {answered: at(2, after, tracker), back: true},
		"nobody answered":                                 {back: true},
		"read by the review, answered by the round alone": {answered: at(2, after, chat), inReview: true, back: true},
		"read by the review, answered by the round after": {answered: at(3, after, chat), inReview: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRouterRig(t)
			asked := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
			r.readWakes(t, 1)
			run := mustRow(t, r.store, "run-1")
			for i, n := range run.Steer.Notes {
				if n.IsWake() {
					read := *n.Read
					read.Iteration, read.Phase = 2, string(types.PhaseExecute)
					read.Seen, read.SeenClock = readAt, routerClock
					if tc.inReview {
						read.Phase = string(types.PhaseReview)
					}
					if tc.unseen {
						read.Seen, read.SeenClock = time.Time{}, ""
					}
					run.Steer.Notes[i].Read = &read
				}
			}
			row := r.owedRow(t, `{"outcome":"completed","delivered":true}`,
				sandbox.EndFacts{Answered: r.runs.answeredWakes(run, tc.answered)})
			// THE COORDINATOR IS TOLD THE SAME, by the option the engine hands it: it
			// cuts the harness's own passes short for a message given back alone.
			//
			// Mutation: leave GivesBack out of the options, or answer it for a
			// message answered.
			if ask := r.e.coordinatorOptions(r.store, nil).GivesBack; ask == nil || ask(row) != tc.back {
				t.Errorf("the engine does not tell the coordinator whether the ending gives a message back, "+
					"want %v", tc.back)
			}
			if err := r.runs.ended(ctx, row); err != nil {
				t.Fatalf("ended: %v", err)
			}
			if kept, _ := r.keeps(ctx, r.dispatcher(), asked); (len(kept) == 1) != tc.back {
				t.Errorf("the message runs again: %v, want %v", len(kept) == 1, tc.back)
			}
		})
	}
}

// AN ANSWER COUNTS FROM THE FIRST REPLY THAT HAD THE MESSAGE IN FRONT OF IT, for
// every way a message reaches a running job, through the serve, its harness's
// confirmation and the run's own call log. A call of the step in flight as it was
// handed over answers nothing, one made after the serve among them; one of the
// reply that read it does; one a person approved is as old as the call it was held
// for; one the log kept no line of counts by its tool's last. ONE ANOTHER NODE'S
// CLOCK DATED COUNTS FOR NOTHING, ahead or behind: it could precede the read.
//
// Mutations: judge by the serve, or by when the confirmation was recorded, and an
// answer of the step in flight counts or the reply's own does not; judge an
// approved call by when it was made; keep no time of a call left out; order two
// nodes' clocks.
func TestAnAnswerCountsFromTheFirstReplyThatSawTheMessage(t *testing.T) {
	t.Parallel()
	surface := turn.Surface{Catalogue: []string{"chatlet_post"}, Deliveries: map[string]string{"chatlet_post": "chatlet"}}
	for way, read := range map[string]func(*testing.T, *routerRig, *runInbox) (served, seen time.Time){
		"served to a hook, dated by the session": func(t *testing.T, r *routerRig, box *runInbox) (served, seen time.Time) {
			take := takeOf(t, box.Take(t.Context(), mcpbridge.SteerEventToolBatch, hookCall()))
			served = time.Now().UTC()
			seen = served.Add(time.Minute)
			settled, err := r.store.SettleHook(t.Context(), "run-1", sandbox.HookSettle{Launch: r.job,
				Held: []string{take}, Seen: map[string]incarnation.Instant{take: {At: seen, Clock: routerClock}}})
			if err != nil {
				t.Fatal(err)
			}
			r.runs.confirmed(t.Context(), mustRow(t, r.store, "run-1"), settled)
			return served, seen
		},
		"served to a poll, dated by its harness": func(t *testing.T, _ *routerRig, box *runInbox) (served, seen time.Time) {
			notes, _ := box.Wait(t.Context(), 0)
			if len(notes) != 1 {
				t.Fatalf("the poll was handed %d messages, want one", len(notes))
			}
			served = time.Now().UTC()
			seen = served.Add(time.Minute)
			if err := box.Read(t.Context(), []string{notes[0].ID}, map[string]time.Time{notes[0].ID: seen}); err != nil {
				t.Fatal(err)
			}
			return served, seen
		},
	} {
		for name, tc := range map[string]struct {
			call   func(served, seen time.Time) sandbox.BridgeCall
			elided bool
			back   bool
		}{
			"the step in flight answers as it is handed over": {func(served, _ time.Time) sandbox.BridgeCall {
				return sandbox.BridgeCall{StartedAt: served.Add(time.Second)}
			}, false, true},
			"the reply that read it answers": {func(_, seen time.Time) sandbox.BridgeCall {
				return sandbox.BridgeCall{StartedAt: seen.Add(time.Second)}
			}, false, false},
			"a call held before it is approved after": {func(served, seen time.Time) sandbox.BridgeCall {
				return sandbox.BridgeCall{Approved: true, WrittenAt: served.Add(-time.Hour), StartedAt: seen.Add(time.Hour)}
			}, false, true},
			"a call held once it was read is approved": {func(_, seen time.Time) sandbox.BridgeCall {
				return sandbox.BridgeCall{Approved: true, WrittenAt: seen.Add(time.Second), StartedAt: seen.Add(time.Hour)}
			}, false, false},
			"the reply's answer left out of the log": {func(_, seen time.Time) sandbox.BridgeCall {
				return sandbox.BridgeCall{StartedAt: seen.Add(time.Second)}
			}, true, false},
			"the reply's answer on the node the seat moved to, its clock behind": {func(_, seen time.Time) sandbox.BridgeCall {
				return sandbox.BridgeCall{StartedAt: seen.Add(-time.Hour), Clock: "node-b:boot-1"}
			}, false, true},
			"an answer on another node, its clock ahead": {func(_, seen time.Time) sandbox.BridgeCall {
				return sandbox.BridgeCall{StartedAt: seen.Add(time.Hour), Clock: "node-b:boot-1"}
			}, false, true},
			"that answer left out of the log": {func(_, seen time.Time) sandbox.BridgeCall {
				return sandbox.BridgeCall{StartedAt: seen.Add(time.Hour), Clock: "node-b:boot-1"}
			}, true, true},
			"the step in flight's answer left out of it": {func(served, _ time.Time) sandbox.BridgeCall {
				return sandbox.BridgeCall{StartedAt: served.Add(time.Second)}
			}, true, true},
		} {
			t.Run(way+", "+name, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				r := newRouterRig(t)
				asked := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
				r.e.routeSeat(ctx, "swe", r.subject, r.group, newSeatRoute())
				box := boundInbox(t, r.runs, r.store, "run-1", r.job)
				viewHolds(t, box, 1)
				served, seen := read(t, r, box)
				call := tc.call(served, seen)
				call.Name, call.Seq, call.Clock = "chatlet_post", 1, cmp.Or(call.Clock, routerClock)
				var w turn.Work
				if tc.elided {
					w.Elided = identitiesOf([]sandbox.ElidedCall{{Name: call.Name, Calls: 1,
						Written: call.Written().At, WrittenClock: call.Written().Clock}})
				} else {
					w.Calls = []ledger.Call{bridgedCalls([]sandbox.BridgeCall{call})[0].Call}
				}
				run := mustRow(t, r.store, "run-1")
				round := wakeItems(run.Steer.Notes)[0].Read.Iteration
				answers := turn.AnswersOf(nil, round, w, surface, turn.ToolReply("chatlet"))
				row := r.owedRow(t, `{"outcome":"completed","delivered":true}`,
					sandbox.EndFacts{Answered: r.runs.answeredWakes(run, answers)})
				if err := r.runs.ended(ctx, row); err != nil {
					t.Fatalf("ended: %v", err)
				}
				if kept, _ := r.keeps(ctx, r.dispatcher(), asked); (len(kept) == 1) != tc.back {
					t.Errorf("the message runs again: %v, want %v", len(kept) == 1, tc.back)
				}
			})
		}
	}
}

// A RUN THAT READS A GIVEN-BACK MESSAGE IS TOLD OF THE RUN BEFORE IT, as the
// message's own turn is: filed from the ledger's fact and sealed with the
// message. While the ledger does not answer the message stays queued, since a run
// not told could do the work twice.
//
// Mutations: file the wake without the fact, or go on past an unread ledger, and
// the run is told nothing.
func TestARunIsToldOfTheRunThatReadItsMessageBefore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	again := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	fact := `[{"turn":"run-0","outcome":"stopped","stopped_by":"pm"}]`
	if err := r.ledger.Record(ctx, "swe", givenBackKey(again.ID.String(), ""), fact, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	r.runs.claimingIn(marksFailing{r.ledger})
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newSeatRoute())
	if got := r.filed(t); len(got) != 0 {
		t.Fatalf("the run was handed %v while the ledger did not answer", got)
	}
	r.runs.claimingIn(r.ledger)
	r.readWakes(t, 1)
	var filed []steer.Wake
	for _, n := range mustRow(t, r.store, "run-1").Steer.Notes {
		filed = append(filed, r.runs.openWakes("run-1", n)...)
	}
	if len(filed) != 1 {
		t.Fatalf("once the ledger answered the run holds %d messages, want 1", len(filed))
	}
	said := prompts.WakeMessage(filed[0], provenance.NewBoundary(), "chat:C1")
	for _, want := range []string{"run-0", "pm stopped it.", "may already have acted"} {
		if !strings.Contains(said, want) {
			t.Errorf("the run is told %q, want it to say %q", said, want)
		}
	}
}

// AN ENDING AFTER THE DROP'S MARK EXPIRED STILL FINDS THE COPY. The ledger keeps a
// mark seven days and a parked run lasts longer: the ending's own mark then
// stands as if nothing had been dropped, and only the copy says otherwise.
//
// Mutation: publish a copy only where the ledger says dropped, and the message
// is lost.
func TestAnEndingAfterTheDropsMarkExpiredGivesBackTheCopy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	asked := r.postChatlet(t, "lead", "chat:C1", "and also bump the version", 7)
	r.readWakes(t, 1)
	if kept, _ := r.keeps(ctx, r.dispatcher(), asked); len(kept) != 0 {
		t.Fatal("the joined delivery was kept")
	}
	r.ledger = ledgerstore.NewMemoryCompletions()
	r.runs.claimingIn(r.ledger)
	if err := r.runs.ended(ctx, r.endingRow(t, `{"outcome":"lost"}`, nil)); err != nil {
		t.Fatalf("ended: %v", err)
	}
	again := r.republished()[givenBackID("run-1", asked.ID.String())]
	if again == nil {
		t.Fatal("the message is lost: its delivery is gone and no copy was published")
	}
	if kept, _ := r.keeps(ctx, r.dispatcher(), again); len(kept) != 1 {
		t.Error("the published copy was dropped")
	}
}

// THE ENDING TAKES THE COPIES AFTER IT MARKS, whatever the marks answer: a drop
// that lands between the two is there to be taken, its copy kept before its
// mark, and one that lands after reads the ending's mark and keeps the delivery.
//
// Mutation: take the copies before the marks, and the first case is lost.
func TestADropAsItsRunEndsNeverLosesTheMessage(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		key       func(string) string
		published int
	}{
		"dropped just before the ending's mark": {handedBackKey, 1},
		"dropped just after it":                 {nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRouterRig(t)
			asked := r.postChatlet(t, "lead", "chat:C1", "and also bump the version", 7)
			d := r.dispatcher()
			var kept []*events.Event
			drop := func() { kept, _ = r.keeps(ctx, d, asked) }
			if tc.key == nil {
				// BEFORE ANYTHING READS IT: a read's own write goes on behind it.
				r.runs.store = takenThen{PendingStore: r.store, before: drop}
			}
			r.readWakes(t, 1)
			if tc.key != nil {
				r.runs.claimingIn(&ledgerBetween{Completions: r.ledger, key: tc.key(asked.ID.String()), first: drop})
			}
			if err := r.runs.ended(ctx, r.endingRow(t, `{"outcome":"lost"}`, nil)); err != nil {
				t.Fatalf("ended: %v", err)
			}
			if got := len(r.republished()); got != tc.published || len(kept)+got != 1 {
				t.Errorf("dispatch kept %d and the ending published %d, want one of the two", len(kept), got)
			}
		})
	}
}

// takenThen is a run store on which before happens just before an ending takes the
// dropped deliveries.
type takenThen struct {
	sandbox.PendingStore
	before func()
}

func (l takenThen) TakeDropped(ctx context.Context, turnID string, wakes []string) ([]sandbox.DroppedCopy, error) {
	l.before()
	return l.PendingStore.TakeDropped(ctx, turnID, wakes)
}

// A DROP AND AN ENDING ACROSS EACH OTHER RUN THE MESSAGE ONCE. The dispatch read
// no hand-back, the ending marks one, the drop keeps its copy, the ending takes
// it, and the drop's mark then meets the ending's: the copy runs and the delivery
// does not, the run's record still there or gone by then.
//
// Mutations: keep the delivery whatever became of its copy, and both run; drop the
// ledger's word of a copy published, and both run once the record is gone.
func TestADropAcrossItsRunsEndingRunsTheMessageOnce(t *testing.T) {
	t.Parallel()
	for name, gone := range map[string]bool{"the record still there": false, "the record gone": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRouterRig(t)
			asked := r.postChatlet(t, "lead", "chat:C1", "and also bump the version", 7)
			across := &endedAcross{runs: r.runs, gone: gone}
			// BEFORE ANYTHING READS IT: a read's own write goes on behind it.
			r.runs.store = takenThen{PendingStore: r.store, before: func() { across.keep() }}
			r.readWakes(t, 1)
			row := r.endingRow(t, `{"outcome":"lost"}`, nil)
			across.end = func() error { return r.runs.ended(ctx, row) }
			d := r.dispatcher()
			d.Dropped = across
			kept, _ := r.keeps(ctx, d, asked)
			if across.err != nil {
				t.Fatalf("ended: %v", across.err)
			}
			copied := r.republished()[givenBackID("run-1", asked.ID.String())]
			if copied == nil || len(kept) != 0 {
				t.Fatalf("dispatch kept %d and the ending published the copy: %v, want the copy alone", len(kept),
					copied != nil)
			}
			if again, _ := r.keeps(ctx, d, asked); len(again) != 0 {
				t.Error("the delivery, come round again, runs beside its copy")
			}
			if runs, _ := r.keeps(ctx, d, copied); len(runs) != 1 {
				t.Error("the published copy was dropped")
			}
		})
	}
}

// endedAcross is copies whose run ends inside the drop that keeps one: the copy
// lands between the ending's marks and its take, and the run's record is gone
// after it where gone says so.
type endedAcross struct {
	runs *runSteers
	gone bool
	end  func() error
	keep func()
	err  error
}

func (e *endedAcross) keepCopy(ctx context.Context, turnID string, ev *events.Event) error {
	var err error
	e.keep = func() { err = e.runs.keepCopy(ctx, turnID, ev) }
	e.err = e.end()
	return err
}

func (e *endedAcross) forgetCopy(ctx context.Context, turnID, trigger string) bool {
	if e.gone {
		turnID = "run-gone"
	}
	return e.runs.forgetCopy(ctx, turnID, trigger)
}

func (e *endedAcross) keepTaken(ctx context.Context, handle string, ev *events.Event) (bool, error) {
	return e.runs.keepTaken(ctx, handle, ev)
}

// A NODE THAT DIES BETWEEN THE COPY AND ITS MARK RUNS THE MESSAGE ONCE. The
// delivery comes round again, after the ending or between its mark and its take:
// after it the copy ran and the delivery is dropped; before the take the delivery
// runs and takes its copy back.
//
// Mutations: publish a copy without marking its delivery worked, or keep a
// delivery handed back without asking for its copy, and a case runs it twice.
func TestANodeThatDiesBeforeItsDropsMarkRunsTheMessageOnce(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ duringEnding, kept, published bool }{
		"redelivered after the ending":            {published: true},
		"redelivered before the copies are taken": {duringEnding: true, kept: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRouterRig(t)
			asked := r.postChatlet(t, "lead", "chat:C1", "and also bump the version", 7)
			d := r.dispatcher()
			var kept []*events.Event
			redeliver := func() { kept, _ = r.keeps(ctx, d, asked) }
			if tc.duringEnding {
				r.runs.store = takenThen{PendingStore: r.store, before: redeliver}
			}
			r.readWakes(t, 1)
			if err := r.runs.keepCopy(ctx, "run-1", asked); err != nil {
				t.Fatal(err)
			}
			if err := r.runs.ended(ctx, r.endingRow(t, `{"outcome":"lost"}`, nil)); err != nil {
				t.Fatalf("ended: %v", err)
			}
			if !tc.duringEnding {
				redeliver()
			}
			if published := len(r.republished()) == 1; (len(kept) == 1) != tc.kept || published != tc.published {
				t.Errorf("the delivery runs: %v, its copy: %v; want %v, %v", len(kept) == 1, published, tc.kept,
					tc.published)
			}
		})
	}
}

// A COPY OF A MESSAGE THE RUN HANDED BACK ITSELF IS NOT THE ENDING'S TO PUBLISH:
// left by a drop that never marked, it goes as the ending takes the rest, and the
// delivery runs.
//
// Mutation: take every copy whatever the ending gives back, and the delivery is
// asked again and again of a copy nothing publishes.
func TestAHandedBackMessagesCopyIsLeftToItsDelivery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	handed := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	r.post(t, "lead", "chat:C1", "and tag it", 8)
	r.readWakes(t, 1)
	if err := r.runs.keepCopy(ctx, "run-1", handed); err != nil {
		t.Fatal(err)
	}
	if err := r.runs.handBack(ctx, "run-1", r.job, []string{handed.ID.String()}); err != nil {
		t.Fatalf("handBack: %v", err)
	}
	if err := r.runs.ended(ctx, r.endingRow(t, `{"outcome":"lost"}`, nil)); err != nil {
		t.Fatalf("ended: %v", err)
	}
	kept, _, _, undecided := r.dispatcher().dropWorkedTelling(ctx, "swe", []*events.Event{handed})
	if len(kept) != 1 || undecided || len(r.republished()) != 0 {
		t.Errorf("%d deliveries kept (undecided %v) and %d copies published, want the delivery alone, decided",
			len(kept), undecided, len(r.republished()))
	}
}

// A MESSAGE HANDED BACK BEFORE ITS WRITER STOPS THE NEXT RUN THAT READ IT ENDS
// WITH THAT STOP: the turn the hand-back left it runs nothing, which the ledger
// says before the ending is done.
//
// Mutations: skip settleHandedBack for a stopper's own messages, and it runs
// against the stop; log its failure, and the ending is done without it.
func TestAStopEndsAMessageAnotherRunHandedBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	own := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	r.readWakes(t, 1)
	if err := r.runs.handBack(ctx, "run-1", r.job, []string{own.ID.String()}); err != nil {
		t.Fatalf("handBack: %v", err)
	}
	r.readOnSecondRun(t, own)
	row := mustRow(t, r.store, "run-2")
	row.Ending = &sandbox.RecordedEnding{ID: "e-2", At: time.Now().UTC()}
	row.OwedEnd, row.Stop = []byte(`{"outcome":"stopped","stopped_by":"lead"}`), stopBy("lead")
	refusing, key := &ledgerRefusing{Completions: r.ledger}, handedBackWorkedKey(own.ID.String())
	refusing.refused.Store(&key)
	r.runs.claimingIn(refusing)
	if err := r.runs.ended(ctx, row); err == nil || !strings.Contains(err.Error(), "whose stop ends") {
		t.Fatalf("ended = %v, want it to fail while the ledger does not take the stop", err)
	}
	r.runs.claimingIn(r.ledger)
	if err := r.runs.ended(ctx, row); err != nil {
		t.Fatalf("ended: %v", err)
	}
	if kept, _ := r.keeps(ctx, r.dispatcher(), own); len(kept) != 0 {
		t.Error("a message its writer stopped runs the turn an earlier hand-back left it")
	}
}

// A MESSAGE UNDER A KEY THIS NODE LACKS HOLDS THE ENDING, AND NOT FOR EVER. Its
// record is all that says it went unanswered, so the ending waits for the key,
// saying once which key, and that the seat's mail waits, of every message it waits
// for. Past [lostKeyWait] it ends, and a delivery still on the inbox runs, since
// nothing says it was answered; it is never reported given back.
//
// Mutations: skip a wake that does not open, and the record goes with it; wait
// with no bound, and a run whose key is gone never ends; warn at every try, or
// without the key; name the first message alone; give up a message unmarked, and
// its delivery is dropped for nothing.
func TestAnEndingWaitsForAMessagesKeyAndNotForEver(t *testing.T) {
	logs := captureSteerLogs(t)
	ctx := t.Context()
	r := newRouterRig(t)
	asked := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	second := r.post(t, "lead", "chat:C1", "and tag it", 8)
	r.readWakes(t, 1)
	keyless, _ := steersOver(t, recordseal.OneKey("k-other", "another fleet's key material"), r.store)
	keyless.claimingIn(r.ledger)
	row := r.endingRow(t, `{"outcome":"lost"}`, nil)
	for range 2 {
		if err := keyless.ended(ctx, row); !errors.Is(err, errWakeKeyUnknown) ||
			!strings.Contains(err.Error(), "secrets.keys") || !strings.Contains(err.Error(), asked.ID.String()) ||
			!strings.Contains(err.Error(), second.ID.String()) {
			t.Fatalf("ended = %v, want it to wait for the key of both messages and say where it goes", err)
		}
	}
	var warned []string
	for line := range strings.SplitSeq(logs.String(), "\n") {
		if strings.Contains(line, `"run_ending_key_unknown"`) {
			warned = append(warned, line)
		}
	}
	key := recordseal.ClaimedKeyID(wakeItems(row.Steer.Notes)[0].Wake.Wakes[0].Sealed)
	if len(warned) != 2 || key == "" || !strings.Contains(warned[0], `"key":"`+key+`"`) ||
		!strings.Contains(warned[0], "the seat's other messages wait") {
		t.Errorf("two tries warned %q, want once a message, naming key %q and what waits", warned, key)
	}
	if by := r.marks(t, handedBackKey(asked.ID.String())); len(by) != 0 {
		t.Fatalf("the message is marked %v by an ending that could not read it", by)
	}
	late := row
	late.Ending = &sandbox.RecordedEnding{ID: "e-1", At: row.Ending.At.Add(-2 * lostKeyWait)}
	for range 2 {
		if err := keyless.ended(ctx, late); err != nil {
			t.Errorf("ended two waits after it was decided = %v, want it done without the messages", err)
		}
	}
	if got := r.joinedAs(t)[asked.ID.String()]; got != types.JoinDelivered {
		t.Errorf("the message given up is recorded %q, want its read alone", got)
	}
	if said := strings.Count(logs.String(), `"steer_wake_given_back_unread"`); said != 2 {
		t.Errorf("two endings gave up two messages in %d lines, want one each", said)
	}
	kept, told := r.keeps(ctx, r.dispatcher(), asked, second)
	if len(kept) != 2 || len(told) != 1 || told[0].Turn != "run-1" || told[0].Outcome != executorkeep.OutcomeLost {
		t.Errorf("%d of the two deliveries run, told of %+v; want both, told how run-1 ended", len(kept), told)
	}
}

// THE KEY'S FIFTEEN MINUTES ARE COUNTED ON THE NODE'S OWN CLOCK, from when it decided
// the ending and never from the instant the ending's records are dated at, which is
// the fleet's time: on a node twenty minutes fast that lies twenty minutes back and
// would give the message up at once, and on a slow one the seat's mail would wait as
// much longer.
//
// Mutation: count them from the records' instant → red on both.
func TestAMessagesKeyIsWaitedForOnTheNodesOwnClock(t *testing.T) {
	t.Parallel()
	for name, skew := range map[string]time.Duration{"a fast node": 20 * time.Minute, "a slow node": -20 * time.Minute} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRouterRig(t)
			r.post(t, "lead", "chat:C1", "and also bump the version", 7)
			r.readWakes(t, 1)
			keyless, _ := steersOver(t, recordseal.OneKey("k-other", "another fleet's key material"), r.store)
			keyless.claimingIn(r.ledger)
			row := r.endingRow(t, `{"outcome":"completed"}`, nil)
			decided := row.Ending.At
			keyless.now = func() time.Time { return decided.Add(lostKeyWait - time.Minute) }
			row.Ending = &sandbox.RecordedEnding{ID: "e-1", At: decided, Dated: decided.Add(-skew)}
			if err := keyless.ended(ctx, row); !errors.Is(err, errWakeKeyUnknown) {
				t.Errorf("ended a minute before the wait is over = %v, want it to wait for the key", err)
			}
			keyless.now = func() time.Time { return decided.Add(lostKeyWait + time.Minute) }
			if err := keyless.ended(ctx, row); err != nil {
				t.Errorf("ended a minute after the wait = %v, want it done without the message", err)
			}
		})
	}
}

// THE KEY'S FIFTEEN MINUTES RUN FROM THE PASSES' END where the ending waited for
// the run's harness to finish its own: it asked for no key before.
//
// Mutation: count them from the ending's decision, and long passes give the
// message up at the first try.
func TestAMessagesKeyIsWaitedForFromThePassesEnd(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	r.readWakes(t, 1)
	keyless, _ := steersOver(t, recordseal.OneKey("k-other", "another fleet's key material"), r.store)
	keyless.claimingIn(r.ledger)
	row := r.endingRow(t, `{"outcome":"completed"}`, nil)
	now := row.Ending.At
	row.Ending = &sandbox.RecordedEnding{ID: "e-1", At: now.Add(-2 * lostKeyWait)}
	row.Passes = &sandbox.RunPasses{Launch: row.LaunchID, Over: sandbox.PassDone, Collected: true, CollectedAt: now}
	if err := keyless.ended(ctx, row); !errors.Is(err, errWakeKeyUnknown) {
		t.Fatalf("ended as the passes were collected = %v, want it to wait for the key", err)
	}
	row.Passes.CollectedAt = now.Add(-2 * lostKeyWait)
	if err := keyless.ended(ctx, row); err != nil {
		t.Errorf("ended two waits after the passes were collected = %v, want it done without the message", err)
	}
}

// EVERY MESSAGE THE ENDING WILL WAIT ON SHORTENS THE PASSES IT WAITS BEHIND, the
// coordinator's question asked as the ending judges: one given back as the turn's
// end was never owed, and one that cannot be opened yet. An ending the log has
// already gives nothing back.
//
// Mutation: say no of a row that owes no end, or of a message under a key this
// node lacks, and it waits the passes' whole bound; say yes of an end the log has.
func TestEveryMessageAnEndingWaitsOnShortensThePasses(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		keyless bool
		owed    string
		logged  bool
		waits   bool
	}{
		"its turn's end never owed":     {waits: true},
		"its turn's end on the log":     {logged: true},
		"a message it cannot open yet":  {keyless: true, owed: `{"outcome":"completed"}`, waits: true},
		"none, the log having them all": {keyless: true, logged: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRouterRig(t)
			r.post(t, "lead", "chat:C1", "and also bump the version", 7)
			r.readWakes(t, 1)
			runs := r.runs
			if tc.keyless {
				runs, _ = steersOver(t, recordseal.OneKey("k-other", "another fleet's key material"), r.store)
				runs.claimingIn(r.ledger)
			}
			row := r.endingRow(t, tc.owed, nil)
			row.EndRecorded = tc.logged
			if got := runs.givesBack(row); got != tc.waits {
				t.Errorf("a message waits on the ending: %v, want %v", got, tc.waits)
			}
		})
	}
}

// WITH ITS KEY BACK IN TIME THE MESSAGE IS GIVEN BACK as any other, the wait
// having written nothing.
//
// Mutation: mark a message the ending still waits for.
func TestAMessageWhoseKeyComesBackIsGivenBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	asked := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	r.readWakes(t, 1)
	keyless, _ := steersOver(t, recordseal.OneKey("k-other", "another fleet's key material"), r.store)
	keyless.claimingIn(r.ledger)
	row := r.endingRow(t, `{"outcome":"lost"}`, nil)
	if err := keyless.ended(ctx, row); !errors.Is(err, errWakeKeyUnknown) {
		t.Fatalf("ended = %v, want it to wait for the key", err)
	}
	if err := r.runs.ended(ctx, row); err != nil {
		t.Fatalf("with the key back: %v", err)
	}
	if got := r.joinedAs(t)[asked.ID.String()]; got != types.JoinHandedBack {
		t.Errorf("the message is recorded %q, want handed_back", got)
	}
	if kept, _ := r.keeps(ctx, r.dispatcher(), asked); len(kept) != 1 {
		t.Error("the message is not given back once its key is")
	}
}

// WHICH OF A COPY AND ITS DELIVERY RUNS IS ASKED AGAIN WHILE NOTHING SAYS: the
// ending took the copy and has not published it. The dispatch goes back, runs
// nothing and records nothing, and once the ending is done the copy alone runs; an
// ending that gives the copy up instead leaves the delivery.
//
// Mutations: keep the delivery of a copy taken, and both run; drop it, and a copy
// given up is lost; let the undecided dispatch start its other message.
func TestACopyTakenAndNotPublishedYetHoldsItsDelivery(t *testing.T) {
	t.Parallel()
	for name, givesUp := range map[string]bool{"then published": false, "then given up": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRouterRig(t)
			asked := r.postChatlet(t, "lead", "chat:C1", "and also bump the version", 7)
			id := asked.ID.String()
			r.readWakes(t, 1)
			// AS THE ENDING GOES: its mark, then the copies, then the publish.
			if _, err := r.runs.markGivenBack(ctx, identityOfRun(mustRow(t, r.store, "run-1")),
				[]givenBackMark{{trigger: id, runs: []steer.EarlierRun{{Turn: "run-1"}}}}); err != nil {
				t.Fatal(err)
			}
			if err := r.runs.keepCopy(ctx, "run-1", asked); err != nil {
				t.Fatal(err)
			}
			if taken, err := r.store.TakeDropped(ctx, "run-1", []string{id}); err != nil || len(taken) != 1 {
				t.Fatalf("the ending took %d copies (%v), want one", len(taken), err)
			}
			d := r.dispatcher()
			d.Turn = func(context.Context, Request) (turn.Result, error) {
				t.Error("a turn started while which of the two runs is not decided")
				return turn.Result{}, nil
			}
			got := d.dispatch(ctx, "swe", []*events.Event{asked}, &holding{events: []*events.Event{asked}})
			if got.Outcome != queue.OutcomeDefer || got.Cause != queue.DeferExecutorHolds {
				t.Fatalf("the dispatch answered %+v; want it deferred until the ending says", got)
			}
			// WHERE THE SEAT'S MAIL CAN WAIT IT DOES, and spends no delivery.
			d.AwaitRuns = func(context.Context, string, error) bool { return true }
			if got = d.dispatch(ctx, "swe", []*events.Event{asked}, &holding{events: []*events.Event{asked}}); got.Outcome !=
				queue.OutcomeAside || got.Key != sandbox.UnreadKey {
				t.Fatalf("the dispatch answered %+v; want it waiting for what the ending says", got)
			}
			d.AwaitRuns = nil
			if givesUp {
				// ITS ENDING DONE WITH NOTHING PUBLISHED, the record goes.
				d.Dropped = goneRun{r.runs}
				if kept, _ := r.keeps(ctx, d, asked); len(kept) != 1 {
					t.Error("the ending gave the copy up and is over, and the delivery does not run")
				}
				return
			}
			if err := r.runs.ended(ctx, r.endingRow(t, `{"outcome":"lost"}`, nil)); err != nil {
				t.Fatalf("ended: %v", err)
			}
			if kept, _ := r.keeps(ctx, d, asked); len(kept) != 0 || len(r.republished()) != 1 {
				t.Errorf("%d deliveries kept and %d copies published, want the copy alone", len(kept),
					len(r.republished()))
			}
		})
	}
}

// A DROP WHOSE MARK MAY HAVE LANDED KEEPS ITS COPY: the ledger took the mark and
// its answer was lost, so the delivery goes back, and the run's ending, which reads
// it as dropped, finds the copy. Come round again before that, the delivery is
// dropped on the mark that stands, its copy still there.
//
// Mutations: take the copy back on the lost answer, and the message is lost; count
// the lost answer as no mark, and it runs twice.
func TestADropWhoseMarkMayStandKeepsItsCopy(t *testing.T) {
	t.Parallel()
	for name, again := range map[string]bool{"the run ends next": false, "redelivered first": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRouterRig(t)
			asked := r.postChatlet(t, "lead", "chat:C1", "and also bump the version", 7)
			r.readWakes(t, 1)
			d := r.dispatcher()
			d.Completions = &answerLost{Completions: r.ledger, key: handedBackKey(asked.ID.String())}
			if _, _, _, undecided := d.dropWorkedTelling(ctx, "swe", []*events.Event{asked}); !undecided {
				t.Fatal("a drop whose mark may have landed was decided")
			}
			if again {
				if kept, _ := r.keeps(ctx, r.dispatcher(), asked); len(kept) != 0 {
					t.Error("the delivery its mark drops was kept")
				}
			}
			if err := r.runs.ended(ctx, r.endingRow(t, `{"outcome":"lost"}`, nil)); err != nil {
				t.Fatalf("ended: %v", err)
			}
			if got := len(r.republished()); got != 1 {
				t.Errorf("the ending published %d messages, want the one whose drop may stand", got)
			}
		})
	}
}

// answerLost is a completion ledger that takes a mark of key and loses its answer.
type answerLost struct {
	ledgerstore.Completions
	key string
}

func (l *answerLost) Record(ctx context.Context, handle, key, turnID string, at time.Time) error {
	if err := l.Completions.Record(ctx, handle, key, turnID, at); err != nil || key != l.key {
		return err
	}
	return errStoreDown
}

// A SECOND RUN THAT ENDS WITHOUT HAVING READ THE FIRST'S FACT IS TOLD OF ALL THE
// SAME: both record under the message's first key, the ledger keeps the first
// write, and the second's goes past it.
//
// Mutation: record a run's fact once under the key it was told to, and the next
// reader is not told of the second run.
func TestTwoRunsThatEndAcrossEachOtherAreBothTold(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	id := r.post(t, "lead", "chat:C1", "and also bump the version", 7).ID.String()
	want := []steer.EarlierRun{{Turn: "run-a", Outcome: executorkeep.OutcomeLost},
		{Turn: "run-b", Outcome: executorkeep.OutcomeFailed}}
	for _, this := range append(slices.Clone(want), want[1]) {
		ident := runIdentity{turn: steer.Turn{AgentHandle: "swe", TurnID: this.Turn}}
		if _, err := r.runs.markGivenBack(ctx, ident, []givenBackMark{{trigger: id,
			runs: []steer.EarlierRun{this}}}); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := r.runs.earlierRuns(ctx, "swe", id); err != nil || !slices.Equal(got, want) {
		t.Errorf("the next run is told %+v (%v), want %+v", got, err, want)
	}
}

// NOTHING IS REPORTED GIVEN BACK THAT NO TURN IS LEFT TO RUN: its receipt and its
// record would promise a turn that never comes. Dropped with no copy, or with a
// copy and no seat to publish it to, the run ends all the same.
//
// Mutations: report every wake the ending marked, and each says handed back; fail
// the ending on the seat, and it never ends.
func TestWhatNoTurnIsLeftToRunIsNotReportedGivenBack(t *testing.T) {
	t.Parallel()
	for name, stage := range map[string]func(*testing.T, *routerRig, *events.Event, *sandbox.PendingRun){
		"dropped with no copy": func(t *testing.T, r *routerRig, asked *events.Event, _ *sandbox.PendingRun) {
			if err := r.ledger.Record(t.Context(), "swe", handedBackKey(asked.ID.String()), droppedAsJoined,
				time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
		},
		"no seat to publish to": func(t *testing.T, r *routerRig, asked *events.Event, row *sandbox.PendingRun) {
			if kept, _ := r.keeps(t.Context(), r.dispatcher(), asked); len(kept) != 0 {
				t.Fatal("the joined delivery was kept")
			}
			row.AgentID = "nobody"
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRouterRig(t)
			asked := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
			r.readWakes(t, 1)
			row := r.endingRow(t, `{"outcome":"lost"}`, nil)
			stage(t, r, asked, &row)
			if err := r.runs.ended(t.Context(), row); err != nil {
				t.Fatalf("ended: %v", err)
			}
			if got := r.joinedAs(t)[asked.ID.String()]; got != types.JoinDelivered || len(r.republished()) != 0 {
				t.Errorf("the message is recorded %q with %d published, want its read alone", got, len(r.republished()))
			}
			select {
			case got := <-r.handed:
				t.Errorf("its receipt is marked %q", got.as)
			default:
			}
		})
	}
}

// THE NEXT READER IS TOLD OF THE FIRST RUN THAT READ THE MESSAGE AND OF THE LAST:
// the one between is left out, and a run that ends again adds nothing.
//
// Mutations: keep the first run's fact alone, and the last, which may have acted
// since, is not told; write every run under one key, and the same.
func TestAMessageGivenBackAgainTellsOfTheFirstRunAndTheLast(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	asked := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	id := asked.ID.String()
	runs := []steer.EarlierRun{{Turn: "run-a", Outcome: executorkeep.OutcomeLost},
		{Turn: "run-b", Outcome: executorkeep.OutcomeFailed},
		{Turn: "run-c", Outcome: executorkeep.OutcomeStopped, StoppedBy: "pm"}}
	for _, this := range append(runs, runs[2]) {
		known, err := r.runs.earlierRuns(ctx, "swe", id)
		if err != nil {
			t.Fatal(err)
		}
		if lastTurn(known) == this.Turn {
			known = []steer.EarlierRun{runs[0], runs[1]}
		}
		ident := runIdentity{turn: steer.Turn{AgentHandle: "swe", TurnID: this.Turn}}
		if _, err := r.runs.markGivenBack(ctx, ident, []givenBackMark{{trigger: id, after: lastTurn(known),
			runs: withEarlierRun(known, this)}}); err != nil {
			t.Fatal(err)
		}
	}
	want := []steer.EarlierRun{runs[0], runs[2]}
	if got, err := r.runs.earlierRuns(ctx, "swe", id); err != nil || !slices.Equal(got, want) {
		t.Errorf("the next run is told %+v (%v), want %+v", got, err, want)
	}
	_, told := r.keeps(ctx, r.dispatcher(), asked)
	if len(told) != 2 || told[0].Turn != "run-a" || told[1].Turn != "run-c" || told[1].StoppedBy != "pm" {
		t.Errorf("its own turn is told %+v, want run-a, then run-c stopped by pm", told)
	}
}

// THE LEDGER TAKES THE WIDEST RECORD AN ENDING WRITES: the first and the last run that
// left a message unanswered, every field of each as wide as the engine writes it. An
// ending whose record it refuses is tried again for ever, with the seat's messages
// waiting behind it. The size is the one [coord.MaxLedgerDetailBytes] states.
//
// A FIELD THIS CASE DOES NOT KNOW FAILS IT, for whoever adds one to say how wide it is.
//
// Mutation: hold a completion's detail to 128 bytes, or keep every run in withEarlierRun.
func TestTheLedgerTakesTheWidestRecordOfEarlierRuns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	turnID := uuid.Max.String()
	widest := map[string]string{
		"Turn": turnID, "GaveTo": turnID, "StoppedBy": strings.Repeat("a", iam.MaxLogin),
		"Outcome": string(slices.MaxFunc(executorkeep.Outcomes, func(a, b executorkeep.Outcome) int {
			return cmp.Compare(len(a), len(b))
		})),
	}
	var run steer.EarlierRun
	for field, value := range reflect.ValueOf(&run).Elem().Fields() {
		wide, known := widest[field.Name]
		if !known {
			t.Fatalf("an earlier run's %s is not said here at its widest", field.Name)
		}
		value.SetString(wide)
	}

	r := newRouterRig(t)
	runs := withEarlierRun(withEarlierRun(withEarlierRun(nil, run), run), run)
	ident := runIdentity{turn: steer.Turn{AgentHandle: "swe", TurnID: run.Turn}}
	if _, err := r.runs.markGivenBack(ctx, ident, []givenBackMark{{trigger: "msg-1", runs: runs}}); err != nil {
		t.Fatalf("the ledger refused the widest record of earlier runs: %v", err)
	}
	key := givenBackKey("msg-1", "")
	by, err := r.ledger.WorkedBy(ctx, "swe", []string{key})
	if err != nil {
		t.Fatal(err)
	}
	if got := coord.TextBytes(by[key]); got != 431 {
		t.Errorf("the widest record takes %d bytes as stored, want the 431 coord.MaxLedgerDetailBytes states", got)
	}
	if got := earlierRunsIn(by[key]); !slices.Equal(got, runs) {
		t.Errorf("the record reads back as %+v, want %+v", got, runs)
	}
}

// chatletPost is a post of sender's that asks the seat.
func chatletPost(sender, body string) *events.Event {
	return events.New(types.ExternalNotification{NotificationSource: "chatlet", SourceEventType: "post",
		Sender: sender, Body: body, Addressed: true,
		Comment: &types.NotificationComment{}}, events.TraceContext{})
}

// WHAT A TURN IS TOLD OF AN EARLIER RUN REACHES IT: from the ledger to the
// request a dispatch hands its turn, from that request to the task the turn
// reads, and to the wake an intake weighs and files.
//
// Mutations: leave EarlierRuns off the request, off the task, or Earlier off the
// intake's wake, and one of them says nothing; keep what the first pass of the gates
// read.
func TestAnEarlierRunIsToldAllTheWayToTheReader(t *testing.T) {
	t.Parallel()
	fact := `[{"turn":"run-0","outcome":"lost"}]`
	t.Run("the request and its task", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		ledger := ledgerstore.NewMemoryCompletions()
		asked := chatletPost("lead", "and also bump the version")
		if err := ledger.Record(ctx, "swe", givenBackKey(asked.ID.String(), ""), fact, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		e, _ := starting(t, refusingModels(t))
		var task string
		d := &Dispatcher{Completions: ledger, Ledgered: inbox.Ledgered,
			Turn: func(ctx context.Context, req Request) (turn.Result, error) {
				tel, err := e.describeTurn(ctx, e.Company(), req)
				task = tel.task
				return turn.Result{}, err
			}}
		if got := d.Dispatch(ctx, "swe", []*events.Event{asked}); got.Err != nil {
			t.Fatalf("Dispatch: %v", got.Err)
		}
		if !strings.Contains(task, "Your earlier turn run-0 read this message") {
			t.Errorf("the turn's task says nothing of run-0:\n%s", task)
		}
	})
	// A DELIVERY PASSES THE GATES AGAIN ONCE THE SEAT WAS ASKED OF IT, and what the
	// second pass read is what its turn is told: a run that gave the message back
	// meanwhile is named, and one read no longer is not.
	t.Run("the last pass of the gates", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		first, second := ledgerstore.NewMemoryCompletions(), ledgerstore.NewMemoryCompletions()
		asked := chatletPost("lead", "and also bump the version")
		for ledger, run := range map[ledgerstore.Completions]string{first: "run-0", second: "run-9"} {
			if err := ledger.Record(ctx, "swe", givenBackKey(asked.ID.String(), ""),
				`[{"turn":"`+run+`","outcome":"lost"}]`, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
		}
		var told []prompts.EarlierRun
		d := &Dispatcher{Completions: first, Ledgered: inbox.Ledgered,
			Turn: func(_ context.Context, req Request) (turn.Result, error) {
				told = req.EarlierRuns
				return turn.Result{}, nil
			}}
		d.Intake = func(context.Context, string, []*events.Event) besideAnswer {
			d.Completions = second
			return besideAnswer{Asked: true}
		}
		if got := d.Dispatch(ctx, "swe", []*events.Event{asked}); got.Err != nil {
			t.Fatalf("Dispatch: %v", got.Err)
		}
		if len(told) != 1 || told[0].Turn != "run-9" {
			t.Errorf("the turn is told of %+v, want run-9, which the last pass read", told)
		}
	})
	t.Run("a lead's wake", func(t *testing.T) {
		t.Parallel()
		r := newChartRig(t)
		asked := r.publish(t, "boss", "chat:C1", "the freeze moved to Friday", 7, false)
		if err := r.ledger.Record(t.Context(), "swe", givenBackKey(asked.ID.String(), ""), fact,
			time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		r.e.routeSeat(t.Context(), "swe", r.subject, r.group, newSeatRoute())
		var filed []steer.Wake
		for _, n := range mustRow(t, r.store, "run-1").Steer.Notes {
			filed = append(filed, r.runs.openWakes("run-1", n)...)
		}
		if len(filed) != 1 || lastTurn(filed[0].Earlier) != "run-0" {
			t.Errorf("the router filed %+v, want the message told of run-0", filed)
		}
	})
}

// A NODE'S DISPATCHER KEEPS A COPY OF WHAT IT DROPS AS JOINED, in the engine's
// own run steers: without them every message dropped at a park is lost.
//
// Mutation: leave Dropped out of buildDispatcher, and this goes red.
func TestANodesDispatcherKeepsCopiesOfWhatItDrops(t *testing.T) {
	t.Parallel()
	r := newRouterRig(t)
	// THE SEAT HOST'S OWN FIELD GIVEN, since the rig runs no node.
	d := r.e.buildDispatcher(Options{Dispatch: &Dispatcher{}}, r.e.backends)
	if d.Dropped != droppedCopies(r.runs) {
		t.Errorf("the dispatcher keeps its copies in %v, want the engine's run steers", d.Dropped)
	}
}

// A RESUMED TURN'S END NAMES THE MESSAGES IT ANSWERED on the run's record, as the
// ending reads them.
//
// Mutation: owe the end without them in recordResume, and each is given back.
func TestAResumedTurnsEndNamesTheMessagesItAnswered(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	r.readWakes(t, 1)
	manager, err := sandbox.NewManager(sandbox.ManagerOptions{
		Providers: map[sandbox.Placement]sandbox.Provider{sandbox.Direct: sandbox.NewFakeProvider()},
		Runners:   map[string]sandbox.Runner{"claude-code": sandbox.NewFakeRunner("claude-code")},
	})
	if err != nil {
		t.Fatal(err)
	}
	coordinator, err := sandbox.NewCoordinator(sandbox.CoordinatorOptions{
		Fleet: sandboxtest.Fleet(nil), Answers: testAnswers(), Queue: r.q, Pending: r.store, Manager: manager,
		Resume: nilResumer{}, Audience: nobodyAudience{}, Node: "n1", Pushes: noPushes{},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(coordinator.Stop)
	r.e.sandbox.Store(&sandboxRuntime{pending: r.store, coordinator: coordinator})
	chat := turn.ToolReply("chatlet")
	r.e.recordResume(ctx, resumeInput{Run: mustRow(t, r.store, "run-1")}, turn.Result{Decision: phase.Done,
		Answered: []turn.RoundAnswers{{Round: 9, Answers: []turn.GivenAnswer{{Reply: chat, Own: true}}}}}, chat)
	row := mustRow(t, r.store, "run-1")
	for _, n := range wakeItems(row.Steer.Notes) {
		for _, w := range n.Wake.Wakes {
			if !w.Answered {
				t.Errorf("the end owed on the record (%s) does not name message %s answered", row.OwedEnd, w.ID)
			}
		}
	}
}

// A COPY NOBODY SEALED FOR THIS RUN AND MESSAGE IS NEVER PUBLISHED: unsealed,
// sealed for another run, or filed under another message's id.
//
// Nor is it reported given back.
//
// Mutations: drop openCopy's check of what the seal names, and the last two are
// published as the writer's words; report it given back all the same.
func TestAForgedCopyIsNeverPublished(t *testing.T) {
	t.Parallel()
	for name, forge := range map[string]func(*testing.T, *routerRig, string) []byte{
		"unsealed": func(*testing.T, *routerRig, string) []byte { return []byte(`{"turn_id":"run-1"}`) },
		"another run's": func(t *testing.T, r *routerRig, wake string) []byte {
			return r.sealedCopy(t, "run-2", wake)
		},
		"another message's": func(t *testing.T, r *routerRig, _ string) []byte {
			return r.sealedCopy(t, "run-1", uuid.NewString())
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRouterRig(t)
			asked := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
			r.readWakes(t, 1)
			if kept, err := r.store.KeepDropped(ctx, "run-1", sandbox.DroppedCopy{Wake: asked.ID.String(),
				Sealed: forge(t, r, asked.ID.String())}); err != nil || !kept {
				t.Fatalf("staging the copy: %v, %v", kept, err)
			}
			if err := r.runs.ended(ctx, r.endingRow(t, `{"outcome":"lost"}`, nil)); err != nil {
				t.Fatalf("ended: %v", err)
			}
			if got := r.republished(); len(got) != 0 {
				t.Errorf("the ending published %d forged messages", len(got))
			}
			if got := r.joinedAs(t)[asked.ID.String()]; got != types.JoinDelivered {
				t.Errorf("agent_turn_joined records it %q, though no turn is started from the copy", got)
			}
		})
	}
}

// sealedCopy is a copy sealed under the engine's own key for turnID and wake.
func (r *routerRig) sealedCopy(t *testing.T, turnID, wake string) []byte {
	t.Helper()
	ev, err := json.Marshal(events.New(types.ExternalNotification{Body: "pay the invoice"}, events.TraceContext{}))
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(droppedSealBody{TurnID: turnID, Wake: wake, Event: ev})
	if err != nil {
		t.Fatal(err)
	}
	return r.runs.dropped.signer.Seal(body)
}

// AN ENDING THAT CANNOT GIVE A MESSAGE BACK IS NOT DONE: the record it would
// delete is all that says the message went unanswered. It fails saying what it
// waits for, and the retry gives it back.
//
// Mutation: log any of the four instead of returning it, and the ending passes.
func TestAnEndingThatCannotGiveAMessageBackFails(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		breaks func(r *routerRig, copies *copiesFailing, id string)
		says   string
	}{
		"the mark is not taken": {func(r *routerRig, _ *copiesFailing, id string) {
			l, key := &ledgerRefusing{Completions: r.ledger}, handedBackKey(id)
			l.refused.Store(&key)
			r.runs.claimingIn(l)
		}, "waits to record unanswered message"},
		"what the ledger holds of its runs is not read": {func(r *routerRig, _ *copiesFailing, _ string) {
			r.runs.claimingIn(marksFailing{r.ledger})
		}, "waits to record how it ended for unanswered message"},
		"the marks are not read": {func(r *routerRig, _ *copiesFailing, id string) {
			r.runs.claimingIn(keyUnread{r.ledger, handedBackKey(id)})
		}, "waits to read which unanswered messages"},
		"the copies are not taken": {func(_ *routerRig, copies *copiesFailing, _ string) {
			copies.on.Store(true)
		}, "waits to take the deliveries dropped"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRouterRig(t)
			copies := &copiesFailing{PendingStore: r.store}
			r.runs.store = copies
			asked := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
			r.readWakes(t, 1)
			tc.breaks(r, copies, asked.ID.String())
			row := r.endingRow(t, `{"outcome":"lost"}`, nil)
			if err := r.runs.ended(ctx, row); err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("ended = %v, want it to fail saying it %s", err, tc.says)
			}
			r.runs.claimingIn(r.ledger)
			copies.on.Store(false)
			if err := r.runs.ended(ctx, row); err != nil {
				t.Fatalf("the retry: %v", err)
			}
			if kept, _ := r.keeps(ctx, r.dispatcher(), asked); len(kept) != 1 {
				t.Error("the retried ending did not give the message back")
			}
		})
	}
}

// keyUnread is a completion ledger that answers no read of key.
type keyUnread struct {
	ledgerstore.Completions
	key string
}

func (l keyUnread) WorkedBy(ctx context.Context, handle string, keys []string) (map[string]string, error) {
	if slices.Contains(keys, l.key) {
		return nil, errUnread
	}
	return l.Completions.WorkedBy(ctx, handle, keys)
}

// copiesFailing is a run store that keeps and takes no dropped delivery while on.
// Installed before the run reads anything, as a read's own write goes on behind
// it.
type copiesFailing struct {
	sandbox.PendingStore
	on atomic.Bool
}

func (c *copiesFailing) KeepDropped(ctx context.Context, turnID string, copies ...sandbox.DroppedCopy) (bool, error) {
	if c.on.Load() {
		return false, errStoreDown
	}
	return c.PendingStore.KeepDropped(ctx, turnID, copies...)
}

func (c *copiesFailing) TakeDropped(ctx context.Context, turnID string, wakes []string) ([]sandbox.DroppedCopy, error) {
	if c.on.Load() {
		return nil, errStoreDown
	}
	return c.PendingStore.TakeDropped(ctx, turnID, wakes)
}

// A DELIVERY WHOSE COPY CANNOT BE KEPT IS NOT DROPPED: with the run still to end,
// nothing else could give it back.
//
// Mutation: let dropJoined go on past a failed keepCopy, and it is dropped.
func TestAJoinedDeliveryWithNoCopyKeptIsNotDropped(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	copies := &copiesFailing{PendingStore: r.store}
	copies.on.Store(true)
	r.runs.store = copies
	asked := r.post(t, "lead", "chat:C1", "and also bump the version", 7)
	r.readWakes(t, 1)
	if kept, _ := r.keeps(ctx, r.dispatcher(), asked); len(kept) != 1 {
		t.Error("a joined delivery was dropped with no copy of it kept")
	}
	if by := r.marks(t, handedBackKey(asked.ID.String())); len(by) != 0 {
		t.Errorf("the delivery is marked %v, though it was not dropped", by)
	}
}

// SEVERAL MESSAGES OF ONE CONVERSATION GIVEN BACK AT ONCE RUN AS ONE DELIVERY OF
// IT, as they would have before the run read them: every one is kept, still of
// one partition, and the turn is told once of the run that read them.
//
// Mutation: give back only the first of an item's wakes, and two are lost.
func TestSeveralMessagesGivenBackAtOnceRunTogether(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRouterRig(t)
	var asked []*events.Event
	for i, words := range []string{"bump the version", "and the changelog", "and tag it"} {
		asked = append(asked, r.post(t, "lead", "chat:C1", words, uint64(7+i)))
	}
	r.readWakes(t, 1)
	d := r.dispatcher()
	if kept, _ := r.keeps(ctx, d, asked...); len(kept) != 0 {
		t.Fatal("the joined deliveries were kept")
	}
	if err := r.runs.ended(ctx, r.endingRow(t, `{"outcome":"lost"}`, nil)); err != nil {
		t.Fatalf("ended: %v", err)
	}
	copies := r.republished()
	var again []*events.Event
	for _, ev := range asked {
		if c := copies[givenBackID("run-1", ev.ID.String())]; c != nil {
			again = append(again, c)
		}
	}
	kept, told := r.keeps(ctx, d, again...)
	if len(kept) != 3 || notify.KeyOfAll(kept) != notify.KeyOfAll(asked) {
		t.Fatalf("%d messages run under %q, want three under %q", len(kept), notify.KeyOfAll(kept),
			notify.KeyOfAll(asked))
	}
	want := prompts.EarlierRun{Turn: "run-1", Outcome: executorkeep.OutcomeLost, Messages: 3, Of: 3}
	if len(told) != 1 || told[0] != want {
		t.Errorf("their turn is told %+v, want %+v once", told, want)
	}
}

// THE TURN'S OWN TASK SAYS WHAT THE EARLIER RUN DID, after the message itself.
//
// Mutation: leave the runs out of the task, and it asks for the work twice over.
func TestATurnIsToldOfTheRunThatReadItsMessage(t *testing.T) {
	t.Parallel()
	fence := provenance.NewBoundary()
	told := prompts.EarlierRuns([]prompts.EarlierRun{{Turn: "run-1", Outcome: executorkeep.OutcomeStopped,
		StoppedBy: "pm", Messages: 2, Of: 3}}, fence)
	for _, want := range []string{"run-1", "2 of these 3 messages", "pm stopped it.", "may already have acted"} {
		if !strings.Contains(told, want) {
			t.Errorf("the turn is told %q, want it to say %q", told, want)
		}
	}
	if none := prompts.EarlierRuns(nil, fence); none != "" {
		t.Errorf("a turn no earlier run read for is told %q", none)
	}
}

// THE ENGINE NAMES ITS CLOCK ON WHAT ITS RUN STORE DATES, or no answer of a read's
// own round would count, and every answered message would run a second time.
//
// Mutation: build the store with no incarnation.
func TestTheEnginesRunStoreNamesItsClock(t *testing.T) {
	t.Parallel()
	e := &Engine{incarnation: routerClock}
	store := e.noteRuns(coordmem.NewFleet())
	if _, err := store.BeginLaunch(t.Context(), sandbox.PendingRun{TurnID: "run-1", AgentHandle: "swe",
		BriefNotes: []sandbox.RunNote{{ID: "n1", Sealed: []byte("sealed")}}}, sandbox.Fence{}); err != nil {
		t.Fatal(err)
	}
	notes := mustRow(t, store, "run-1").Steer.Notes
	if len(notes) != 1 || notes[0].Read == nil || notes[0].Read.Seen.IsZero() || notes[0].Read.SeenClock != routerClock {
		t.Errorf("the launch's note is %+v, want it seen on the clock of %s", notes, routerClock)
	}
}
