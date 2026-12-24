package engine

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/workkey"
)

// What changes while a seat decides whether it takes work on (intake.go), and
// what the seat decided once its work comes back.

// WORK A SEAT TAKES ON STILL MEETS WHAT CAME WHILE IT DECIDED, up to
// [decisionTimeout]: a person's pause, one that stops the running work and the
// decision with it, and a hold on the company each keep it from starting,
// whatever the seat decided. It waits unrun and nothing of it is lost: once they
// are lifted it starts, once, and the seat is not asked of it again.
//
// Mutation: start it on what the gates answered before the seat was asked, and
// a turn runs on a paused seat.
func TestWorkASeatTakesOnMeetsWhatCameWhileItDecided(t *testing.T) {
	t.Parallel()
	pause := func(stop bool) func(context.Context, *Engine) {
		return func(ctx context.Context, e *Engine) { foldPause(ctx, e, stop) }
	}
	for name, tc := range map[string]struct {
		run         llmtest.Run
		comes, ends func(context.Context, *Engine)
	}{
		"a person's pause": {run: intakeRun(intakeNow), comes: pause(false), ends: foldResume},
		"a pause that stops the decision too": {run: llmtest.Run{Responses: []llmtest.Response{{}},
			Err: errors.New("the seat was stopped")}, comes: pause(true), ends: foldResume},
		"a hold on the company": {run: intakeRun(intakeNow),
			comes: func(ctx context.Context, e *Engine) { e.adoptCompanyHold(ctx, billingHold()) },
			ends:  func(ctx context.Context, e *Engine) { e.adoptCompanyHold(ctx, nil) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			var r *routerRig
			tc.run.Responses[0].Writing = func() { tc.comes(ctx, r.e) }
			r, _, ran := intakeRigWith(t, screensHolds(t), tc.run)
			ev := r.post(t, "ceo", "chat:C2", "what is the build status", 7)
			if got := ran(); len(got) != 0 {
				t.Fatalf("turns ran on %v, want none on a seat that may start none", got)
			}
			tc.ends(ctx, r.e)
			if got := ran(); len(got) != 1 || !slices.Equal(got[0], []string{ev.ID.String()}) {
				t.Fatalf("once it was lifted turns ran on %v, want the message, once", got)
			}
			if asked := len(r.model.Seen()); asked != 1 {
				t.Errorf("the seat was asked %d times of work it had let start, want once", asked)
			}
		})
	}
}

// foldPause is a person's pause of swe's seat reaching e, its running work
// stopped with it where stop; foldResume is them resuming it.
func foldPause(ctx context.Context, e *Engine, stop bool) {
	seat := seatOf("swe")
	e.applySeatPause(ctx, coord.SeatPauseUpdate{Seat: seat, Pause: &coord.SeatPause{Seat: seat, By: "jane",
		ByKind: iam.ActorHuman, StopRunning: stop, At: time.Now()}})
}

func foldResume(ctx context.Context, e *Engine) {
	e.applySeatPause(ctx, coord.SeatPauseUpdate{Seat: seatOf("swe")})
}

// screensHolds has a dispatcher screen swe's inbox by a person's pause and the
// company's hold, and park what may not start, as the node holding the seat does.
func screensHolds(t *testing.T) func(*routerRig, *Dispatcher) {
	return func(r *routerRig, d *Dispatcher) {
		t.Helper()
		takeInbox(t, r.e, r.q, seatOf("swe"))
		d.Park, d.Pause = r.e.park, r.e.holdInbox
		d.Conditions = func(handle string) inbox.Conditions {
			paused, _ := r.e.pauseOfHandle(handle)
			hold, _ := r.e.companyHeld()
			return inbox.Conditions{Owned: true, TurnEngineReady: true, AdmitsTriggers: true,
				Paused: paused, Held: hold != nil}
		}
	}
}

// WORK A SEAT LET START IS NOT WEIGHED AGAIN, WHATEVER HANDS IT BACK. Its launch
// refused, it comes back to a seat whose runs may be others by now: weighed anew
// each time, it could be put off beside one run after another and never start.
// Nothing is kept of it once it is gone.
//
// Mutation: forget what a seat weighed as its turn starts, or record only what it
// put off, and the work is put to the seat again and waits.
func TestWorkASeatLetStartIsNotWeighedAgain(t *testing.T) {
	t.Parallel()
	for name, decisions := range map[string][]intakeDecision{
		"let start by the seat":                         {intakeNow},
		"let start as the run it waited on had stopped": {intakeFinishFirst, intakeNow},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var answers []llmtest.Run
			for _, decided := range decisions {
				answers = append(answers, intakeRun(decided))
			}
			tries := 0
			r, coordinator, ran := intakeRigWith(t, func(_ *routerRig, d *Dispatcher) {
				start := d.Turn
				d.Turn = func(ctx context.Context, req Request) (turn.Result, error) {
					res, err := start(ctx, req)
					if tries++; tries == 1 {
						return turn.Result{}, errors.New("the launch was refused")
					}
					return res, err
				}
			}, append(answers, intakeRun(intakeFinishFirst))...)
			anotherRunCame := func() { anotherRun(t, r, coordinator, "run-2", "boss", "chat:C5") }
			waits := decisions[0] != intakeNow
			if !waits {
				anotherRunCame()
			}
			ev := r.post(t, "ceo", "chat:C2", "what is the build status", 7)
			if waits {
				anotherRunCame()
				runLeaves(t, r, coordinator)
			}
			want := []string{ev.ID.String()}
			if got := ran(); len(got) != 2 || !slices.Equal(got[0], want) || !slices.Equal(got[1], want) {
				t.Fatalf("turns ran on %v, want the message again after its launch was refused", got)
			}
			if asked := len(r.model.Seen()); asked != len(decisions) {
				t.Errorf("the seat was asked %d times, want %d, none since it let the work start", asked, len(decisions))
			}
			if kept := len(r.e.intakes.seats["swe"].waits); kept != 0 {
				t.Errorf("%d messages are still kept of a seat whose every message is gone", kept)
			}
		})
	}
}

// A MESSAGE A RUN HANDS BACK WAITS NO LONGER THAN THE RUNS IT CAME TO: beside those
// the seat is asked about it again, and its writer told anew why it waits; with
// none left it is not put off again, whatever began since. Weighed as new, it could be
// put off, taken and handed back time after time, and wait for good.
//
// Mutation: forget a message as a run takes it, and the seat puts it off beside a
// run it did not come to; let it start, and it runs beside the run the seat chose
// to finish first, unasked.
func TestAMessageARunHandsBackWaitsNoLongerThanTheRunsItCameTo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		stop    []string
		decides intakeDecision
		offered []string
	}{
		{[]string{"run-1"}, intakeNow, []string{"now", "run_1"}},
		{[]string{"run-2", "run-1"}, intakeFinishFirst, []string{"now", "finish_first", "save_usage", "run_1"}},
	} {
		stop := tc.stop
		t.Run(strings.Join(stop, " then "), func(t *testing.T) {
			t.Parallel()
			r, coordinator, ran := intakeRig(t, intakeRun(intakeFinishFirst), intakeRun(tc.decides))
			ev := r.post(t, "ceo", "chat:C2", "what is the build status", 7)
			anotherRun(t, r, coordinator, "run-2", "boss", "chat:C5")
			for _, as := range []chatlet.Taken{chatlet.TakenJoined, chatlet.TakenHandedBack} {
				r.e.tookOver(t.Context(), "swe", tookWakes{turn: "run-2", as: as,
					wakes: []steer.Wake{{ID: ev.ID.String(), Triggers: []string{ev.ID.String()}}}})
			}
			for _, turn := range stop {
				parks(t, r, coordinator, turn)
				if got, told := ran(), toldOf(r, ev); turn != "run-1" && (len(got) != 0 || told != finishesFirstLine) {
					t.Errorf("handed back beside run-1 it ran in %v, its writer told %q, want it put off and told so",
						got, told)
				}
			}
			if got := ran(); len(got) != 1 || !slices.Equal(got[0], []string{ev.ID.String()}) {
				t.Errorf("turns ran on %v, want the message once run-1 has stopped", got)
			}
			if offered := answersOffered(r); len(offered) != 2 || !slices.Equal(offered[1], tc.offered) {
				t.Errorf("the seat was offered %q, want two decisions: as it came, and %q as it was handed back", offered,
					tc.offered)
			}
		})
	}
}

// A MESSAGE A RUN HANDED BACK KEEPS ITS PLACE AHEAD OF ITS WRITER'S NEXT ONE, from
// the hand-back on: its inbox gives it out only once that run has left, and until
// then the next one waits with it. They are weighed, and run, as one delivery.
//
// Mutation: have it wait only from when it is weighed again, and the next one is
// weighed alone and may run ahead of it.
func TestAMessageARunHandedBackKeepsItsPlaceAheadOfTheNextOne(t *testing.T) {
	t.Parallel()
	r, coordinator, ran := intakeRig(t, intakeRun(intakeFinishFirst), intakeRun(intakeFinishFirst))
	first := r.post(t, "ceo", "chat:C2", "what is the build status", 7)
	for _, as := range []chatlet.Taken{chatlet.TakenJoined, chatlet.TakenHandedBack} {
		r.e.tookOver(t.Context(), "swe", tookWakes{turn: "run-1", as: as,
			wakes: []steer.Wake{{ID: first.ID.String(), Triggers: []string{first.ID.String()}}}})
	}
	next := r.post(t, "ceo", "chat:C2", "it blocks the launch", 8)
	if asked := decisionsAsked(r); len(asked) != 2 || !strings.Contains(asked[1], "what is the build status") ||
		!strings.Contains(asked[1], "it blocks the launch") {
		t.Fatalf("the seat was asked %q, want a second decision over both messages", asked)
	}
	runLeaves(t, r, coordinator)
	if got := ran(); len(got) != 1 || !slices.Equal(got[0], []string{first.ID.String(), next.ID.String()}) {
		t.Errorf("turns ran on %v, want one on both messages, in their order", got)
	}
}

// watchedPublish is a publisher that has something happen before each publish.
type watchedPublish struct {
	queue.Publisher
	before func(ev *events.Event)
}

func (w watchedPublish) Publish(ctx context.Context, topic string, ev *events.Event) error {
	w.before(ev)
	return w.Publisher.Publish(ctx, topic, ev)
}

// A MESSAGE ITS RUN'S ENDING GIVES BACK AS A COPY WAITS AS THE MESSAGE DID, though
// its delivery was dropped while the run was parked: ahead of its writer's next one,
// from before the copy is on the inbox, and no longer than the runs it came to. One
// the ending does not give back holds nothing.
//
// Mutations: forget a run's message as its delivery goes, or keep nothing for its
// copy, and the copy is weighed as new; say so only after the publish, and the next
// one may be weighed first; let the stopped one wait, or keep it past the ending,
// and the next one waits for a message nobody runs.
func TestACopyARunsEndingPublishesWaitsAsItsMessageDid(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		end    string
		stop   *sandbox.RunStop
		copied bool
	}{
		"lost":                    {`{"outcome":"lost"}`, nil, true},
		"stopped by its writer":   {`{"outcome":"stopped","stopped_by":"lead"}`, stopBy("lead"), false},
		"stopped by someone else": {`{"outcome":"stopped","stopped_by":"pm"}`, stopBy("pm"), true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newRouterRig(t)
			memo, beside := &r.e.intakes, []string{"run-2"}
			r.runs.weighedIn(memo)
			asked := r.postChatlet(t, "lead", "chat:C1", "and also bump the version", 7)
			id, copied := asked.ID.String(), givenBackID("run-1", asked.ID.String()).String()
			memo.next("swe", []string{id}, "chat:C1", beside)
			memo.wait("swe", []string{id}, "chat:C1", beside)
			// NO RECEIPT IS WRITTEN: the rig keeps no chat.
			tookOver := func(took tookWakes) {
				for i := range took.wakes {
					took.wakes[i].Message = ""
				}
				r.e.tookOver(ctx, "swe", took)
			}
			tookOver(r.readWakes(t, 1))
			// AS THE ENGINE HAS IT: told of each hand-back while the run ends.
			r.runs.telling(func(_ context.Context, _ string, took tookWakes) { tookOver(took) })
			if kept, _ := r.keeps(ctx, r.dispatcher(), asked); len(kept) != 0 {
				t.Fatal("the joined delivery was kept, so the case drops nothing")
			}
			r.e.deliveryGone(ctx, "swe", []*events.Event{asked})
			out := r.runs.pub
			r.runs.pub = watchedPublish{Publisher: out, before: func(ev *events.Event) {
				if ev.ID.String() != copied {
					return
				}
				if step := memo.next("swe", []string{"next"}, "chat:C1", beside); step != intakeRegroup {
					t.Errorf("as the copy is published its writer's next message met step %d, want waiting for it", step)
				}
				memo.forget("swe", []string{"next"})
			}}
			row := r.endingRow(t, tc.end, tc.stop)
			for range 2 {
				if err := r.runs.ended(ctx, row); err != nil {
					t.Fatalf("ended: %v", err)
				}
			}
			if !tc.copied {
				if step := memo.next("swe", []string{"next"}, "chat:C1", beside); step != intakeAsk {
					t.Errorf("behind a message its writer's stop ended the next one met step %d, want asked", step)
				}
				if got := len(memo.seats["swe"].waits); got != 1 {
					t.Errorf("the seat keeps %d messages, want the next one alone", got)
				}
				return
			}
			if step := memo.next("swe", []string{copied}, "chat:C1", beside); step != intakeAsk {
				t.Errorf("beside the run its message came to the copy met step %d, want asked", step)
			}
			if step := memo.next("swe", []string{copied}, "chat:C1", []string{"run-3"}); step != intakeDue {
				t.Errorf("past the run its message came to the copy met step %d, want started unasked", step)
			}
			if got := len(memo.seats["swe"].waits); got != 1 {
				t.Errorf("the seat keeps %d messages, want the copy alone", got)
			}
		})
	}
}

// WHAT A SEAT WEIGHED OF A MESSAGE ITS RUN TOOK IS FORGOTTEN AS THAT RUN ENDS,
// whatever else the run's record holds: a person's steer note that was read
// leaves nothing to report.
//
// Mutation: have the ending told only of a run with a note to report, or a wake,
// and each such message is kept until the seat is let go.
func TestARunsEndingForgetsEveryMessageItTook(t *testing.T) {
	t.Parallel()
	for name, note := range map[string]bool{
		"nothing beside it":      false,
		"a steer note beside it": true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			c := newSteerCase(t, nil)
			memo := &c.e.intakes
			c.e.runSteers.weighedIn(memo)
			parkOnARun(t, c.e, c.rig, "run-1")
			memo.next("swe", []string{"w1"}, "chat:C1", []string{"run-1"})
			memo.wait("swe", []string{"w1"}, "chat:C1", []string{"run-1"})
			if note {
				c.file(t, "run-1", "w1", "use the staging database")
				store := c.e.sandbox.Load().pending
				row := mustRow(t, store, "run-1")
				if took, err := store.TakeNotes(ctx, "run-1", sandbox.NoteTake{IDs: []string{"w1"}, Launch: row.LaunchID,
					Statuses: sandbox.ItemStatuses, Read: sandbox.NoteRead{Phase: "execute", Boundary: "tool_batch",
						Launch: row.LaunchID}}); err != nil || len(took) != 1 {
					t.Fatalf("the run read %d notes (%v), want the one filed", len(took), err)
				}
			}
			c.e.tookOver(ctx, "swe", tookWakes{turn: "run-1", as: chatlet.TakenJoined,
				wakes: []steer.Wake{{ID: "w1", Triggers: []string{"w1"}}}})
			memo.forget("swe", []string{"w1"})
			kept := func() int {
				memo.mu.Lock()
				defer memo.mu.Unlock()
				return len(memo.seats["swe"].waits)
			}
			if kept() != 1 {
				t.Fatal("what the run took was forgotten as its delivery went, so the case asserts nothing")
			}
			pause := janeStops()
			c.e.applySeatPause(ctx, coord.SeatPauseUpdate{Seat: pause.Seat, Pause: &pause})
			stopFinished(t, c.e, "run-1")
			if got := kept(); got != 0 {
				t.Errorf("the seat still keeps %d messages the ended run took, want none", got)
			}
		})
	}
}

// A MESSAGE A GATE DROPPED HOLDS NONE OF ITS CONVERSATION BACK. What another turn
// answered while it waited is dropped from its delivery as that is handed back:
// its writer is told nothing of a wait from then on, not from when the rest has
// run, and the seat is asked of their next message alone.
//
// Mutation: let go of a message only as its whole delivery is acknowledged, and
// the next one waits behind it unasked.
func TestAMessageAGateDroppedHoldsNoneOfItsConversationBack(t *testing.T) {
	t.Parallel()
	r, _, ran := intakeRig(t, intakeRun(intakeFinishFirst), intakeRun(intakeFinishFirst))
	first := r.post(t, "ceo", "chat:C2", "what is the build status", 7)
	if told := toldOf(r, first); told != finishesFirstLine {
		t.Fatalf("the writer was told %q, want why the message waits", told)
	}
	workedElsewhere(t, r, first)
	next := r.post(t, "ceo", "chat:C2", "it blocks the launch", 8)
	if asked := decisionsAsked(r); len(asked) != 2 || !strings.Contains(asked[1], "it blocks the launch") ||
		strings.Contains(asked[1], "what is the build status") {
		t.Fatalf("the seat was asked %q, want a second decision over the newer message alone", asked)
	}
	if got, was, is := ran(), toldOf(r, first), toldOf(r, next); len(got) != 0 || was != "" || is != finishesFirstLine {
		t.Errorf("turns ran on %v; the answered message is told %q and the newer %q, want nothing and why it waits",
			got, was, is)
	}
}

// workedElsewhere records ev in r's ledger as worked by another turn of swe's.
func workedElsewhere(t *testing.T, r *routerRig, ev *events.Event) {
	t.Helper()
	if err := r.ledger.Record(t.Context(), "swe", workkey.Derive([]string{ev.ID.String()}), "run-1",
		time.Now()); err != nil {
		t.Fatalf("Record: %v", err)
	}
}

// seatRunsRead is a run store that has something happen each time a seat's runs
// are read, before it answers.
type seatRunsRead struct {
	sandbox.PendingStore
	meanwhile func()
}

func (s seatRunsRead) ListActiveForSeat(ctx context.Context, handle string) ([]sandbox.PendingRun, error) {
	s.meanwhile()
	return s.PendingStore.ListActiveForSeat(ctx, handle)
}

// A REVISION PUBLISHED AS A SEAT IS ABOUT TO BE ASKED ENDS ITS CHOICE OF THIS WORK
// TOO. The seat is read, then its runs, and a revision between the two finds
// nothing waiting to hand back; so the work is recorded as waiting before the
// setting is read again, and starts. So does a removed seat's, whom no chain is
// left to ask: whether it runs is then the gates' to say.
//
// Mutation: read the setting only before the seat is asked, and the work waits by
// a choice its seat no longer has.
func TestARevisionPublishedAsASeatIsAskedEndsItsChoice(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		roles []*org.Role
		asked int
	}{
		"the seat is moved to fixed": {roles: []*org.Role{{Name: "SWE",
			Sandbox: &org.RoleSandbox{Concurrency: org.ConcurrencyFixed}}}, asked: 1},
		"the seat is removed": {roles: []*org.Role{{Name: "Lead", Kind: org.KindHuman}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, _, _ := intakeRig(t, intakeRun(intakeFinishFirst))
			next := &Company{Org: &org.Organization{Name: "Acme", Roles: tc.roles}, Models: r.e.Company().Models}
			r.e.runSteers.store = seatRunsRead{PendingStore: r.store, meanwhile: func() {
				r.e.epoch.current.Store(next)
				r.e.releaseIntakes(ctx)
			}}
			if at := r.e.intake(ctx, "swe", []*events.Event{personsMessage("chat:C2")}); at.Key != "" {
				t.Fatalf("the work waits as %+v, by a choice nobody has", at)
			}
			if asked := len(r.model.Seen()); asked != tc.asked {
				t.Errorf("the seat was asked %d times, want %d", asked, tc.asked)
			}
		})
	}
}

// AN INBOX IS HELD FOR A FULL LIST ONLY WHILE THE LIST IS FULL. Past what an inbox
// keeps aside it is held until a hand-back makes room, and one that comes from
// the seat makes it as a run's leaving does: mail regrouped is counted as it
// stands then, and a revision that ends the choice starts everything.
//
// Mutation: count the room once as the handler begins, and the inbox is held with
// room to spare; hand back past the coordinator, and the hold outlives the list
// it was taken for, so nothing starts.
func TestAnInboxIsHeldForAFullListOnlyWhileItIsFull(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	decisions := make([]llmtest.Run, maxIntakeAsks)
	for i := range decisions {
		decisions[i] = intakeRun(intakeFinishFirst)
	}
	r, _, ran := intakeRig(t, decisions...)
	held := func() bool {
		return slices.Contains(r.q.PauseHolds(r.subject, r.group), string(inbox.HoldSandbox))
	}
	var seq uint64
	ask := func(conversation string) *events.Event {
		seq++
		return r.post(t, "ceo", conversation, "question "+strconv.FormatUint(seq, 10), seq)
	}
	var due []string
	for i := range queue.MaxAside {
		ev := ask("chat:W" + strconv.Itoa(i))
		if i%2 == 1 {
			workedElsewhere(t, r, ev)
			continue
		}
		due = append(due, ev.ID.String())
	}
	if got := ran(); len(got) != 0 || held() {
		t.Fatalf("%d turns ran and the inbox is held %v, want a full list and an open inbox", len(got), held())
	}

	due = append(due, ask("chat:W0").ID.String())
	if held() {
		t.Fatal("the inbox is held for a full list that a hand-back had just half emptied")
	}

	for i := 0; !held(); i++ {
		if i > queue.MaxAside {
			t.Fatal("the inbox took more aside than it keeps")
		}
		due = append(due, ask("chat:X"+strconv.Itoa(i)).ID.String())
	}
	if len(due) != queue.MaxAside+1 {
		t.Fatalf("the inbox was held after %d messages, want one past the %d it keeps aside", len(due), queue.MaxAside)
	}
	setConcurrency(r, org.ConcurrencyFixed)
	r.e.releaseIntakes(ctx)
	// The deferral stopped the attachment, which the seat's next renew resumes.
	if _, err := r.q.Unquiesce(ctx, r.subject, r.group); err != nil {
		t.Fatalf("Unquiesce: %v", err)
	}
	var got []string
	for _, wakes := range ran() {
		got = append(got, wakes...)
	}
	slices.Sort(got)
	slices.Sort(due)
	if held() || !slices.Equal(got, due) {
		t.Fatalf("held %v, turns ran on %d messages; want an open inbox and every one of the %d that waited",
			held(), len(got), len(due))
	}
}
