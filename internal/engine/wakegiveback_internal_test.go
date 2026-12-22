package engine

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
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
	out, _, earlier := d.dropWorkedTelling(ctx, "swe", evs)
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
			if err := r.runs.ended(ctx, r.endingRow(t, tc.end, nil)); err != nil {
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
func (g goneRun) forgetCopy(ctx context.Context, _, trigger string) {
	g.runs.forgetCopy(ctx, "run-gone", trigger)
}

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
// message is answered by a delivery where its writer waits in the round that read
// it or a later one, the last or not, never by an earlier one or by one
// elsewhere.
//
// Mutations: mark every wake by the turn's Delivered alone, and a message a
// sent-back round answered runs again; count any round's answer, and one that
// arrived after the answer is lost.
func TestACompletedTurnGivesBackOnlyWhatItDidNotAnswer(t *testing.T) {
	t.Parallel()
	chat, tracker := turn.ToolReply("chatlet"), turn.ToolReply("work")
	at := func(round int, answers ...turn.Reply) turn.RoundAnswers {
		return turn.RoundAnswers{Round: round, Answers: answers}
	}
	for name, tc := range map[string]struct {
		answered []turn.RoundAnswers
		back     bool
	}{
		"answered in the round that read it, then sent back": {answered: []turn.RoundAnswers{at(2, chat)}},
		"answered in a later round":                          {answered: []turn.RoundAnswers{at(3, chat, tracker)}},
		"answered only before it was read":                   {answered: []turn.RoundAnswers{at(1, chat)}, back: true},
		"only somebody waiting elsewhere answered":           {answered: []turn.RoundAnswers{at(2, tracker)}, back: true},
		"nobody answered":                                    {back: true},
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
					run.Steer.Notes[i].Read = &read
				}
			}
			row := r.owedRow(t, `{"outcome":"completed"}`,
				sandbox.EndFacts{Answered: r.runs.answeredWakes(run, tc.answered)})
			if err := r.runs.ended(ctx, row); err != nil {
				t.Fatalf("ended: %v", err)
			}
			if kept, _ := r.keeps(ctx, r.dispatcher(), asked); (len(kept) == 1) != tc.back {
				t.Errorf("the message runs again: %v, want %v", len(kept) == 1, tc.back)
			}
		})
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
	fact := `{"turn":"run-0","outcome":"stopped","stopped_by":"pm"}`
	if err := r.ledger.Record(ctx, "swe", givenBackKey(again.ID.String()), fact, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	r.runs.claimingIn(marksFailing{r.ledger})
	r.e.routeSeat(ctx, "swe", r.subject, r.group, newRouteMemo())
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

// THE ENDING LISTS THE COPIES AFTER IT MARKS, whatever the marks answer: a drop
// that lands between the two is there to be listed, its copy kept before its
// mark, and one that lands after reads the ending's mark and keeps the delivery.
//
// Mutation: list the copies before the marks, and the first case is lost.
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
				r.runs.store = listedThen{PendingStore: r.store, before: drop}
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

// listedThen is a run store on which before happens just before the dropped
// deliveries are listed.
type listedThen struct {
	sandbox.PendingStore
	before func()
}

func (l listedThen) Dropped(ctx context.Context, turnID string) ([]sandbox.DroppedCopy, error) {
	l.before()
	return l.PendingStore.Dropped(ctx, turnID)
}

// A COPY NOBODY SEALED FOR THIS RUN AND MESSAGE IS NEVER PUBLISHED: unsealed,
// sealed for another run, or filed under another message's id.
//
// Mutation: drop openCopy's check of what the seal names, and the last two are
// published as the writer's words.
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
// Mutation: log any of the three instead of returning it, and the ending passes.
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
		"the marks are not read": {func(r *routerRig, _ *copiesFailing, _ string) {
			r.runs.claimingIn(marksFailing{r.ledger})
		}, "waits to read which unanswered messages"},
		"the copies are not read": {func(_ *routerRig, copies *copiesFailing, _ string) {
			copies.on.Store(true)
		}, "waits to read the deliveries dropped"},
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

// copiesFailing is a run store that keeps and lists no dropped delivery while on.
// Installed before the run reads anything, as a read's own write goes on behind
// it.
type copiesFailing struct {
	sandbox.PendingStore
	on atomic.Bool
}

func (c *copiesFailing) KeepDropped(ctx context.Context, turnID string, d sandbox.DroppedCopy) (bool, error) {
	if c.on.Load() {
		return false, errStoreDown
	}
	return c.PendingStore.KeepDropped(ctx, turnID, d)
}

func (c *copiesFailing) Dropped(ctx context.Context, turnID string) ([]sandbox.DroppedCopy, error) {
	if c.on.Load() {
		return nil, errStoreDown
	}
	return c.PendingStore.Dropped(ctx, turnID)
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
