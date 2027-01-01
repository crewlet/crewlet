package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/crewlet/crewlet/internal/accessreview"
	"github.com/crewlet/crewlet/internal/agent/ledger/ledgerstore"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/atlaswake"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/worklet"
)

// inboxPub is a broker on which what a run's ending gives back lands on swe's inbox, as
// its agent's topic delivers there; anything else is recorded, as by a [pub].
type inboxPub struct {
	*pub
	r *routerRig

	mu     sync.Mutex
	copies []*events.Event
	// refuse, where set, is asked before each copy lands, with how many have.
	refuse func(landed int) error
}

func (p *inboxPub) Publish(ctx context.Context, topic string, ev *events.Event) error {
	if topic != topics.AgentInbox(uuid.MustParse(sweAgent)) {
		return p.pub.Publish(ctx, topic, ev)
	}
	if p.refuse != nil {
		if err := p.refuse(len(p.landed())); err != nil {
			return err
		}
	}
	p.mu.Lock()
	p.copies = append(p.copies, ev)
	p.mu.Unlock()
	return p.r.q.Publish(ctx, p.r.subject, ev)
}

// landed is each copy an ending published, in order.
func (p *inboxPub) landed() []*events.Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.copies)
}

// gaveRig is run-1 at work for lead in chat:C1, on a node whose dispatcher reads swe's
// inbox under a cap of runs and whose runs' endings publish there.
type gaveRig struct {
	*routerRig
	out *inboxPub
	// ran is the messages of each turn the inbox started.
	ran func() [][]string

	mu sync.Mutex
	// told is, by message, each run the turn it started was told of, and joined each
	// message dropped as another run's.
	told   map[string][]prompts.EarlierRun
	joined map[string]string
}

func newGaveRig(t *testing.T, limit int, with ...func(*routerRig, *sandbox.CoordinatorOptions)) *gaveRig {
	t.Helper()
	r := newChartRig(t)
	g := &gaveRig{routerRig: r, out: &inboxPub{pub: r.runs.pub.(*pub), r: r},
		told: map[string][]prompts.EarlierRun{}, joined: map[string]string{}}
	r.runs.pub = g.out
	// AS [New] WIRES THEM.
	r.runs.telling(r.e.tookOver)
	r.runs.giving(r.e.gaveOver)
	r.runs.weighedIn(&r.e.intakes)
	g.attaches(t)
	// THE CAP AFTER THE SUBSCRIPTION, which the hold run-1 may take is on.
	besideRigOf(t, r, limit, with...)
	return g
}

// attaches has swe's dispatcher read its inbox, and g.ran tell the turns it starts.
func (g *gaveRig) attaches(t *testing.T) {
	t.Helper()
	g.ran = subscribeBeside(t, g.routerRig, func(r *routerRig, d *Dispatcher) {
		d.Dropped, d.SeenThrough, d.Observe = r.runs, r.seen, g.observe
		run := d.Turn
		d.Turn = func(ctx context.Context, req Request) (turn.Result, error) {
			g.mu.Lock()
			defer g.mu.Unlock()
			for _, id := range wakeIDsOf(req.Events) {
				g.told[id] = req.EarlierRuns
			}
			return run(ctx, req)
		}
	})
}

// takes has node, an incarnation, take swe's seat at epoch: a coordinator whose endings
// give back as the engine's do, and whose retries a case fires, recovers its runs.
func (g *gaveRig) takes(t *testing.T, node string, epoch int64, retries *capturedRetries) {
	t.Helper()
	coordinator := coordinatorOn(t, g.routerRig, 4, func(r *routerRig, opts *sandbox.CoordinatorOptions) {
		opts.SteersEnded, opts.After = r.runs.ended, retries.after
	})
	at, err := g.q.Attachment(t.Context(), g.subject, g.group)
	if err != nil {
		t.Fatal(err)
	}
	if err := coordinator.RecoverSeat(t.Context(), "swe", node, epoch, at, nil); err != nil {
		t.Fatalf("%s recovering the seat: %v", node, err)
	}
}

func (g *gaveRig) observe(_ context.Context, ev *events.Event) {
	skip, ok := events.DataAs[*types.TurnTriggerSkipped](ev)
	if !ok || skip.Disposition != types.DispositionJoined {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.joined[skip.TriggerID] = skip.Reason
}

// starts puts a run of swe's to work as id's, asked for by requester in conversation
// with evs, as the turn that parked it leaves them: worked, a copy of each kept.
func (g *gaveRig) starts(t *testing.T, id, requester, conversation string, evs ...*events.Event) {
	t.Helper()
	g.startRunOn(t, id, "", func(run *sandbox.PendingRun) {
		run.WorkItem, run.Requester, run.ConversationKey, run.WakeIDs = nil, requester, conversation, wakeIDsOf(evs)
	})
	req := Request{Handle: "swe", RunID: id, Events: evs}
	g.e.keepRunStart(t.Context(), req)
	g.dispatcher().recordWorked(t.Context(), "swe", req, turn.Result{Suspended: true})
	g.recount(t, id)
}

// twoAsks is two messages of ceo's in chat:C2, WHOM NOTHING TIES TO ANOTHER RUN, as the
// seat's lead would be to its only one. The first is a reply in a thread there.
func twoAsks(t *testing.T) []*events.Event {
	t.Helper()
	return []*events.Event{replyIn(t, "msg-1", "fix the export", 7), messageIn("ceo", "chat:C2", "and its docs", 8, true)}
}

// replyIn is ceo's message id in a thread of chat:C2, whose chat key a run that reads it
// records.
func replyIn(t *testing.T, id, words string, seq uint64) *events.Event {
	t.Helper()
	ev := chatletIn("ceo", "chat:C2", words, seq)
	n, ok := events.DataAs[*types.ExternalNotification](ev)
	if !ok {
		t.Fatal("the message is no notification")
	}
	n.Metadata[notify.ThreadField], n.Metadata[notify.MessageIDField] = "msg-0", id
	if len(deliveryKeys(ev)) < 2 {
		t.Fatal("the message has no chat key, so a run's read of it hides it from no other")
	}
	return ev
}

// gaveTo is the end owed for a turn whose run gave its work to to.
func gaveTo(to string) string {
	return `{"outcome":"completed","decision":"handed_over","handed_to":"` + to + `"}`
}

// routes has swe's router read the inbox once, as it does while the seat is at its cap.
func (g *gaveRig) routes(t *testing.T) {
	t.Helper()
	g.e.routeSeat(t.Context(), "swe", g.subject, g.group, g.e.seatRoute("swe"))
}

// owes decides the ending of id's run, whose turn owes end and answered answered.
func (g *gaveRig) owes(t *testing.T, id, end string, answered ...string) sandbox.PendingRun {
	t.Helper()
	ctx := t.Context()
	if _, wrote, err := g.store.OweEnd(ctx, id, []byte(end), sandbox.EndFacts{Answered: answered}); err != nil ||
		!wrote {
		t.Fatalf("OweEnd of %s = %v, %v", id, wrote, err)
	}
	run, ok, err := g.store.DecideEnding(ctx, id, sandbox.Decision{License: sandbox.License{
		WhileIn: sandbox.Active, Launch: sandbox.EveryLaunch}})
	if err != nil || !ok {
		t.Fatalf("DecideEnding of %s = %v, %v", id, ok, err)
	}
	return run
}

// goes takes run's record away and has the seat's runs counted without it.
func (g *gaveRig) goes(t *testing.T, run sandbox.PendingRun) {
	t.Helper()
	ctx := t.Context()
	if _, err := g.store.ClearEnd(ctx, run.TurnID, run.OwedEnd); err != nil {
		t.Fatalf("ClearEnd of %s: %v", run.TurnID, err)
	}
	if _, gone, err := g.store.Finish(ctx, run.TurnID, run.Ending.ID); err != nil || !gone {
		t.Fatalf("Finish of %s = %v, %v", run.TurnID, gone, err)
	}
	g.recount(t, run.TurnID)
}

// ends ends id's run as the coordinator does, its turn owing end and having answered
// answered, with the router reading at each point it may.
func (g *gaveRig) ends(t *testing.T, id, end string, answered ...string) {
	t.Helper()
	run := g.owes(t, id, end, answered...)
	if err := g.runs.ended(t.Context(), run); err != nil {
		t.Fatalf("ending %s: %v", id, err)
	}
	g.routes(t)
	g.goes(t, run)
	g.routes(t)
}

// remembers reports whether swe's seat holds conversation given to turn's run.
func (g *gaveRig) remembers(turn, conversation string) bool {
	route := g.e.seatRoute("swe")
	route.mu.Lock()
	defer route.mu.Unlock()
	return route.memo.gave(turn, []string{conversation})
}

// moves has a node that remembers nothing of swe's runs hold the seat from here on.
func (g *gaveRig) moves() {
	g.runs.giving(nil)
	routers := &g.e.wakeRouters
	routers.mu.Lock()
	defer routers.mu.Unlock()
	routers.routes = nil
}

// ranOnce fails unless the inbox started turns on each of want, once each, every one
// told of told.
func (g *gaveRig) ranOnce(t *testing.T, when string, told []prompts.EarlierRun, want ...string) {
	t.Helper()
	got := slices.Sorted(slices.Values(slices.Concat(g.ran()...)))
	if !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Fatalf("%s, turns ran on %v, want one on each of %v", when, got, want)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, id := range want {
		runs := slices.Clone(g.told[id])
		for i := range runs {
			runs[i].Messages, runs[i].Of = 0, 0
		}
		if !slices.Equal(runs, told) {
			t.Errorf("%s, message %s's turn was told of %+v, want %+v", when, id, runs, told)
		}
	}
}

// givenTo fails unless to's run holds each of evs and nothing else, each said to be
// another run's work with by the runs that had it before.
func (g *gaveRig) givenTo(t *testing.T, to string, by []steer.EarlierRun, evs ...*events.Event) {
	t.Helper()
	var held []string
	for _, w := range g.wakesOn(t, to) {
		held = append(held, w.ID)
		if !w.HandedOver || !slices.Equal(w.Earlier, by) {
			t.Errorf("%s was put %q as another run's work %v, had by %+v before, want %+v", to, w.Text, w.HandedOver,
				w.Earlier, by)
		}
	}
	if want := slices.Sorted(slices.Values(wakeIDsOf(evs))); !slices.Equal(slices.Sorted(slices.Values(held)), want) {
		t.Fatalf("%s holds %v, want %v", to, held, want)
	}
}

// WHAT A RUN GIVES AWAY IS THE NAMED RUN'S, whole and once: each message that started
// it, and the one it read and did not answer, are put to that run as another run's work,
// and what is written next in their conversation goes to it too. No turn starts on any,
// with room beside the two runs or none, nor on a node that took the seat over since; and
// no record says that what started the giver had joined it.
//
// Mutations: read no mark of the gift, in the dispatcher or the router; tie a message by
// what it is about; take one for worked, or for decided, since the giver read it; leave
// out what started the giver, or its copies unmarked as standing for their deliveries;
// leave given work out of the conversations a run serves.
func TestWhatARunGivesAwayIsTheNamedRunsWholeAndOnce(t *testing.T) {
	t.Parallel()
	for name, limit := range map[string]int{"room beside them": 3, "full until it leaves": 2, "full without it": 1} {
		for _, moved := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, the seat moved %v", name, moved), func(t *testing.T) {
				t.Parallel()
				g := newGaveRig(t, limit)
				start := twoAsks(t)
				g.starts(t, "giver", "ceo", "chat:C2", start...)
				late := g.post(t, "ceo", "chat:C2", "by Friday, please", 9)
				g.routes(t)
				readBy(t, g.routerRig, "giver")
				// READ, so the router finds it worked, for every run of the seat.
				g.routes(t)
				if moved {
					g.moves()
				}
				g.ends(t, "giver", gaveTo("run-1"))

				copies := g.out.landed()
				if len(copies) != len(start) {
					t.Fatalf("the giver's ending published %d copies, want one of each message that started it",
						len(copies))
				}
				if !moved && !g.remembers("run-1", "chat:C2") {
					t.Error("the seat is not told whose the conversation is now")
				}
				// ONE DELIVERED AGAIN meanwhile, which its copy stands for.
				if err := g.q.Publish(t.Context(), g.subject, start[1]); err != nil {
					t.Fatal(err)
				}
				g.routes(t)
				given := append(slices.Clone(copies), late)
				g.givenTo(t, "run-1", []steer.EarlierRun{{Turn: "giver", Outcome: executorkeep.OutcomeCompleted,
					GaveTo: "run-1"}}, given...)
				next := g.post(t, "ceo", "chat:C2", "and its tests, please", 10)
				g.routes(t)
				if held := g.idsOn(t, "run-1"); !slices.Contains(held, next.ID.String()) {
					t.Errorf("what is written next goes to no run: run-1 holds %v", held)
				}
				g.ranOnce(t, "given to a run at work", nil)

				readBy(t, g.routerRig, "run-1")
				given = append(given, next)
				g.ends(t, "run-1", `{"outcome":"completed"}`, wakeIDsOf(given)...)
				g.ranOnce(t, "answered by the run they were given to", nil)
				if again, _ := g.keeps(t.Context(), g.dispatcher(), append(given, start...)...); len(again) != 0 {
					t.Errorf("delivered again, %v run", wakeIDsOf(again))
				}
				for _, ev := range g.out.sent() {
					if j, ok := events.DataAs[*types.AgentTurnJoined](ev); ok && slices.Contains(wakeIDsOf(start), j.WakeID) {
						t.Errorf("what started the giver is recorded as having joined it, %s", j.Outcome)
					}
				}
			})
		}
	}
}

// A GIFT THE LEDGER DOES NOT ANSWER FOR DECIDES NOTHING: no turn starts on the message, which
// waits for the coordinator's next look, and the router, which never reads what waits aside on
// its node, hands it to none meanwhile. Once the ledger answers, that look has it handed to the
// run named, and it is WORKED ONCE.
//
// Mutations, each red: pass over any of the marks that cannot be read, and the message is taken
// for one nobody gave away; take what comes back for new.
func TestAGiftThatCannotBeReadIsReadAgain(t *testing.T) {
	t.Parallel()
	for name, unread := range map[string]func(id string) string{
		"whether a run gave it":     func(id string) string { return givenBackKey(id, "") },
		"whether one gave it since": func(id string) string { return givenBackKey(id, "giver") },
		"whether it has run":        handedBackWorkedKey,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, alarms := t.Context(), &looks{}
			g := newGaveRig(t, 2, func(_ *routerRig, o *sandbox.CoordinatorOptions) { o.After = alarms.after })
			waits := func() bool { return g.e.sandbox.Load().coordinator.AwaitsRuns(ctx, "swe") }
			g.starts(t, "giver", "ceo", "chat:C2", twoAsks(t)...)
			run := g.owes(t, "giver", gaveTo("run-1"))
			if err := g.runs.ended(ctx, run); err != nil {
				t.Fatal(err)
			}
			given := g.out.landed()
			g.runs.claimingIn(keyUnread{g.ledger, unread(given[0].ID.String())})
			g.goes(t, run)
			undecided := func(when string) {
				t.Helper()
				g.routes(t)
				if held := g.idsOn(t, "run-1"); len(held) != 0 {
					t.Errorf("%s, run-1 was handed %v", when, held)
				}
				g.ranOnce(t, when, nil)
				if !waits() {
					t.Fatalf("%s, they wait for no look", when)
				}
			}
			undecided("nobody knowing whose they are")
			g.runs.claimingIn(g.ledger)
			undecided("the ledger back and nobody having looked")

			alarms.fire(t)
			g.givenTo(t, "run-1", []steer.EarlierRun{{Turn: "giver", Outcome: executorkeep.OutcomeCompleted,
				GaveTo: "run-1"}}, given...)
			if waits() {
				t.Error("they were handed over and still wait for a look")
			}
			readBy(t, g.routerRig, "run-1")
			g.ends(t, "run-1", `{"outcome":"completed"}`, wakeIDsOf(given)...)
			g.ranOnce(t, "answered by run-1", nil)
		})
	}
}

// GIVEN WORK THE RUN NAMED DOES NOT ANSWER IS NOT LOST, AND NOT DONE TWICE: it runs a
// turn of its own, once, told which run gave it to which and how each that read it
// ended. So it is where that run ends without answering, is lost, hands it back, never
// reads it, can be told no more, or was over before it came.
//
// Mutations: settle a message for good as it is given, or as the run named reads it,
// and it is lost; keep it tied to a run that handed it back or has left, and it is lost
// or waits for ever; leave the gift out of the facts, or what a run in between did, and
// the turn is told less than happened.
func TestGivenWorkItsRunDoesNotAnswerRunsATurnOfItsOwn(t *testing.T) {
	t.Parallel()
	const completed = `{"outcome":"completed"}`
	gave := prompts.EarlierRun{Turn: "giver", Outcome: executorkeep.OutcomeCompleted, GaveTo: "run-1"}
	nothing := func(*testing.T, *gaveRig) {}
	reads := func(then func(t *testing.T, g *gaveRig)) func(*testing.T, *gaveRig) {
		return func(t *testing.T, g *gaveRig) {
			readBy(t, g.routerRig, "run-1")
			then(t, g)
		}
	}
	for name, tc := range map[string]struct {
		before, after func(*testing.T, *gaveRig)
		// free is that the messages wait for the run no longer once after is done.
		free bool
		end  string
		told []prompts.EarlierRun
	}{
		"it ends without answering": {after: reads(nothing), end: completed,
			told: []prompts.EarlierRun{gave, {Turn: "run-1", Outcome: executorkeep.OutcomeCompleted}}},
		"it is lost": {after: reads(nothing), end: `{"outcome":"lost"}`,
			told: []prompts.EarlierRun{gave, {Turn: "run-1", Outcome: executorkeep.OutcomeLost}}},
		"it hands them back": {after: reads(func(t *testing.T, g *gaveRig) {
			if err := g.runs.handBack(t.Context(), "run-1", g.job, g.idsOn(t, "run-1")); err != nil {
				t.Fatalf("handing them back: %v", err)
			}
		}), free: true, end: completed, told: []prompts.EarlierRun{gave}},
		"it never reads them": {after: nothing, end: completed, told: []prompts.EarlierRun{gave}},
		"it can be told no more": {before: func(t *testing.T, g *gaveRig) { fillOthers(t, g.routerRig) },
			after: nothing, end: completed, told: []prompts.EarlierRun{gave}},
		"it is over before they come": {before: func(t *testing.T, g *gaveRig) { g.ends(t, "run-1", completed) },
			told: []prompts.EarlierRun{gave}},
	} {
		for _, limit := range []int{3, 1} {
			t.Run(fmt.Sprintf("%s, a cap of %d", name, limit), func(t *testing.T) {
				t.Parallel()
				g := newGaveRig(t, limit)
				g.starts(t, "giver", "ceo", "chat:C2", twoAsks(t)...)
				late := g.post(t, "ceo", "chat:C2", "by Friday, please", 9)
				g.routes(t)
				readBy(t, g.routerRig, "giver")
				if tc.before != nil {
					tc.before(t, g)
				}
				g.ends(t, "giver", gaveTo("run-1"))
				want := append(wakeIDsOf(g.out.landed()), late.ID.String())
				if tc.after != nil {
					g.ranOnce(t, "given to a run still there", nil)
					tc.after(t, g)
					if tc.free && limit > 1 {
						g.ranOnce(t, "with the run at work still", tc.told, want...)
					}
					g.ends(t, "run-1", tc.end)
				}
				g.ranOnce(t, "once the run has left", tc.told, want...)
			})
		}
	}
}

// A RUN MAY HAND BACK WHAT ITS GIVER HAD READ, though the message's chat key is the
// giver's: the giver waited for a person, so the inbox dropped the delivery for it, and
// what run-1 was given is a copy, which nobody but run-1 read.
//
// Mutation: refuse a hand-back for the marks of the run that gave the message, and run-1
// can let go of none of them.
func TestARunMayHandBackWhatItsGiverHadRead(t *testing.T) {
	t.Parallel()
	g := newGaveRig(t, 3)
	g.starts(t, "giver", "ceo", "chat:C2", twoAsks(t)...)
	if err := g.q.Publish(t.Context(), g.subject, replyIn(t, "msg-2", "by Friday, please", 9)); err != nil {
		t.Fatal(err)
	}
	readBy(t, g.routerRig, "giver")
	g.park(t, "giver", sandboxtest.Question("which region?", sandbox.AskToRequester), "boss")
	g.recount(t, "giver")
	g.ends(t, "giver", gaveTo("run-1"))
	given := wakeIDsOf(g.out.landed())
	if len(given) != 3 {
		t.Fatalf("copies of %v were given, want one of each of the giver's three messages", given)
	}
	readBy(t, g.routerRig, "run-1")
	if err := g.runs.handBack(t.Context(), "run-1", g.job, given); err != nil {
		t.Fatalf("handing them back: %v", err)
	}
	g.ranOnce(t, "handed back", []prompts.EarlierRun{
		{Turn: "giver", Outcome: executorkeep.OutcomeCompleted, GaveTo: "run-1"}}, given...)
}

// A MESSAGE A RUN READ IS THAT RUN'S WHILE IT WAITS FOR A PERSON, though it holds no
// slot of its seat meanwhile, so nothing keeps the delivery aside for it: another run
// gave it the work, or handed the message back before it read it. What it never read, or
// handed back, is nobody's, and starts a turn. As it ends without answering, what it read
// runs.
//
// Mutations: start a turn on a delivery handed back whoever read it since, and the work
// is done beside the run that waits; drop it with no copy kept beside that run, and
// nobody is left to answer it; keep for the run what it only holds, and what it handed
// back waits for a person's answer to something else.
func TestAMessageARunReadStaysItsOwnWhileItWaitsForAPerson(t *testing.T) {
	t.Parallel()
	gave := prompts.EarlierRun{Turn: "giver", Outcome: executorkeep.OutcomeCompleted, GaveTo: "run-1"}
	lost := prompts.EarlierRun{Turn: "run-1", Outcome: executorkeep.OutcomeLost}
	for name, tc := range map[string]struct {
		// comes has the giver's messages come to run-1, and answers which.
		comes func(t *testing.T, g *gaveRig) []string
		// read is that run-1 read them, and back that it handed them back then.
		read, back bool
		told       []prompts.EarlierRun
		limits     []int
	}{
		"given with the work, and read": {comes: givesAll, read: true, limits: []int{3, 1},
			told: []prompts.EarlierRun{gave, lost}},
		"given with the work, unread": {comes: givesAll, limits: []int{3, 1}, told: []prompts.EarlierRun{gave}},
		"given with the work, read and handed back": {comes: givesAll, read: true, back: true, limits: []int{3, 1},
			told: []prompts.EarlierRun{gave}},
		// BELOW THE CAP ALONE: at it, a message handed back waits for a slot before any run.
		"handed back by another run": {comes: backFromAnother, read: true, limits: []int{3},
			told: []prompts.EarlierRun{lost}},
	} {
		for _, limit := range tc.limits {
			t.Run(fmt.Sprintf("%s, a cap of %d", name, limit), func(t *testing.T) {
				t.Parallel()
				g := newGaveRig(t, limit)
				ids := tc.comes(t, g)
				if got := g.idsOn(t, "run-1"); !slices.Equal(slices.Sorted(slices.Values(got)),
					slices.Sorted(slices.Values(ids))) {
					t.Fatalf("run-1 holds %v, want %v", got, ids)
				}
				if tc.read {
					readBy(t, g.routerRig, "run-1")
				}
				if tc.back {
					if err := g.runs.handBack(t.Context(), "run-1", g.job, ids); err != nil {
						t.Fatalf("handing them back: %v", err)
					}
				}
				g.park(t, "run-1", sandboxtest.Question("which region?", sandbox.AskToRequester), "boss")
				g.recount(t, "run-1")
				if !tc.read || tc.back {
					g.ranOnce(t, "left by the run that waits", tc.told, ids...)
					return
				}
				g.ranOnce(t, "read by the run that waits", nil)
				g.mu.Lock()
				for _, id := range ids {
					if !strings.Contains(g.joined[id], "waits for a person's answer") {
						t.Errorf("message %s is recorded dropped for %q, want the run that waits named", id, g.joined[id])
					}
				}
				g.mu.Unlock()
				g.ends(t, "run-1", `{"outcome":"lost"}`)
				var want []string
				for _, id := range ids {
					want = append(want, givenBackID("run-1", id).String())
				}
				g.ranOnce(t, "once it was lost", tc.told, want...)
			})
		}
	}
}

// uncopied is a run that waits for a person, beside which no copy can be kept.
type uncopied struct {
	goneRun
	err error
}

func (u uncopied) keepTaken(context.Context, string, *events.Event) (bool, error) {
	return false, u.err
}

// THE MESSAGE OF A RUN THAT WAITS IS NOT DROPPED WITH NO COPY KEPT, or nobody would be
// left to answer it: where that run's record has no room it runs a turn of its own, and
// where the store does not answer its delivery goes back, to be asked again.
//
// Mutation: drop it all the same, or run it while nobody can say.
func TestAWaitingRunsMessageIsNotDroppedWithNoCopyKept(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err       error
		undecided bool
	}{
		"no room beside its record": {err: sandbox.ErrDroppedFull},
		"the store does not answer": {err: errStoreDown, undecided: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newGaveRig(t, 1)
			ids := givesAll(t, g)
			readBy(t, g.routerRig, "run-1")
			g.park(t, "run-1", sandboxtest.Question("which region?", sandbox.AskToRequester), "boss")
			d := g.dispatcher()
			d.Dropped = uncopied{goneRun{g.runs}, tc.err}
			kept, _, _, undecided := d.dropWorkedTelling(t.Context(), "swe", g.out.landed())
			if !slices.Equal(wakeIDsOf(kept), ids) || undecided != tc.undecided {
				t.Errorf("%v are kept, undecided %v, want %v, undecided %v", wakeIDsOf(kept), undecided, ids, tc.undecided)
			}
		})
	}
}

// givesAll has a run of swe's give the work that started it to run-1.
func givesAll(t *testing.T, g *gaveRig) []string {
	t.Helper()
	g.starts(t, "giver", "ceo", "chat:C2", twoAsks(t)...)
	g.ends(t, "giver", gaveTo("run-1"))
	return wakeIDsOf(g.out.landed())
}

// backFromAnother has a run of swe's hand back a message and end, so it comes to run-1,
// which wrote in its conversation once.
func backFromAnother(t *testing.T, g *gaveRig) []string {
	t.Helper()
	g.wroteIn(t, "run-1", "chat:C2")
	g.starts(t, "giver", "ceo", "chat:C2", twoAsks(t)...)
	late := g.post(t, "ceo", "chat:C2", "by Friday, please", 9)
	readBy(t, g.routerRig, "giver")
	row := mustRow(t, g.store, "giver")
	if err := g.runs.handBack(t.Context(), "giver", row.LaunchID, []string{late.ID.String()}); err != nil {
		t.Fatalf("handing it back: %v", err)
	}
	g.ends(t, "giver", `{"outcome":"completed"}`)
	return []string{late.ID.String()}
}

// followUpDue is a follow-up of swe's that came due, to do task.
func followUpDue(task string) *events.Event {
	return events.New(types.TaskAssigned{Agent: "a1", RoleName: "SWE", FollowUp: &types.FollowUpFire{
		ID: uuid.NewString(), Seat: "swe", Turn: "turn-0", Task: task,
		WorkingFor: &types.WorkingFor{Kind: types.WorkingForNobody}}}, events.TraceContext{})
}

// WHATEVER STARTED A RUN REACHES THE ONE IT IS GIVEN TO, said by the engine where its
// source says nothing of what happened: with what the engine asks of it, or the words its
// writer put, fenced, never one for the other. It is that run's alone, the end of a task
// among them, which every run on the task is told of otherwise.
//
// Mutations: hand over only what its source tells of, and a pickup, a schedule's fire
// and a bare notice are tied to a run that is never told; leave the brief out, and the
// run hears that something came and not what; make a writer's words the brief, and they
// lose their fence; offer it to the runs it is about, and run-3 is told too.
func TestWhateverStartedARunReachesTheRunItIsGivenTo(t *testing.T) {
	t.Parallel()
	before := itemTask("t-1", worklet.StatusInProgress)
	before.Reporter = "swe"
	for name, tc := range map[string]struct {
		start func(t *testing.T, g *gaveRig) *events.Event
		// did is the engine's sentence on it and about what it names there, asks what the
		// engine asks with it, says the words its writer put, and by whom it is.
		did, about, asks, says string
		by                     steer.Relation
	}{
		"a work item it was handed": {start: func(*testing.T, *gaveRig) *events.Event {
			return events.New(types.WorkPickup{Agent: "a1", RoleName: "SWE", Item: "t-9", Key: "ENG-9", Status: "todo",
				Why: types.PickupQueue, Ready: 1}, events.TraceContext{})
		}, did: "a work item that is ready for it", asks: "ENG-9", by: steer.RelationEngine},
		"a schedule's fire": {start: func(*testing.T, *gaveRig) *events.Event {
			return events.New(types.TaskAssigned{Agent: "a1", RoleName: "SWE", Schedule: "standup",
				Description: "Post the standup."}, events.TraceContext{})
		}, did: "A schedule of this seat came due", asks: "Post the standup.", by: steer.RelationEngine},
		"a follow-up it set": {start: func(*testing.T, *gaveRig) *events.Event { return followUpDue("Read the alerts.") },
			did: "A follow-up this seat set for itself came due", asks: "you scheduled this for yourself", says: "Read the alerts.",
			by: steer.RelationEngine},
		"a notice nobody wrote words on": {start: func(*testing.T, *gaveRig) *events.Event {
			return events.New(types.ExternalNotification{NotificationSource: atlaswake.Source, SourceEventType: "update",
				Subject: "The company's map", SubjectIsLabel: true, SalientBody: new(""),
				Body: "Settle which page is right."}, events.TraceContext{})
		}, did: "A notification reached this seat", asks: "Settle which page is right."},
		"a notice with words and a subject": {start: func(*testing.T, *gaveRig) *events.Event {
			return events.New(types.ExternalNotification{NotificationSource: atlaswake.Source, SourceEventType: "update",
				Subject: "Release 4", SalientBody: new("The date moved."), Body: "Somebody wrote: The date moved."},
				events.TraceContext{})
		}, did: "A notification reached this seat", about: "Release 4", says: "The date moved."},
		"the end of a task it filed": {start: func(t *testing.T, g *gaveRig) *events.Event {
			notice, over := taskAfter(endings["finished"], before)
			g.e.wakeTasks = over
			ev := trackerNotice(t, g.e.notify.registry, "op", "t-1", "ceo", worklet.AuthorHuman, notice, 40, "swe")
			// BEFORE run-1 BEGAN, which an end is no news to otherwise.
			ev.Timestamp = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			return ev
		}},
		"a message that asks nothing": {start: func(*testing.T, *gaveRig) *events.Event {
			return messageIn("ceo", "chat:C2", "for your information", 7, false)
		}, says: "for your information", by: steer.RelationColleague},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newGaveRig(t, 4)
			g.startRunOn(t, "run-3", "t-1")
			g.recount(t, "run-3")
			g.starts(t, "giver", "ceo", "chat:C2", tc.start(t, g))
			if err := g.e.takeOverCheck("swe", "giver")(t.Context(), "run-1"); err != nil {
				t.Fatalf("the run is refused: %v", err)
			}
			g.ends(t, "giver", gaveTo("run-1"))
			g.givenTo(t, "run-1", []steer.EarlierRun{{Turn: "giver", Outcome: executorkeep.OutcomeCompleted,
				GaveTo: "run-1"}}, g.out.landed()...)
			if held := g.heldBy(t, "run-3"); held != 0 {
				t.Errorf("the other run on the task was handed %d of them, want none", held)
			}
			g.ranOnce(t, "given to a run at work", nil)
			w := g.wakesOn(t, "run-1")[0]
			did, about := "", ""
			if w.Happened != nil {
				did = w.Happened.Did
				for _, f := range w.Happened.Facts {
					about += f.Value
				}
			}
			if !strings.Contains(did, tc.did) || tc.did != "" && about != tc.about {
				t.Errorf("the run is told %q of %q, want %q of %q", did, about, tc.did, tc.about)
			}
			if !strings.Contains(w.Brief, tc.asks) || tc.asks == "" && w.Brief != "" ||
				!strings.Contains(w.Text, tc.says) {
				t.Errorf("the engine asks %q with the words %q, want %q with %q", w.Brief, w.Text, tc.asks, tc.says)
			}
			if tc.by != "" && w.Relation != tc.by {
				t.Errorf("the run is told it is %q's, want %q's", w.Relation, tc.by)
			}
		})
	}
}

// unheldCopies is a run store that answers no read of the copies beside a record.
type unheldCopies struct{ sandbox.PendingStore }

func (unheldCopies) HeldDropped(context.Context, string) ([]sandbox.DroppedCopy, error) {
	return nil, errStoreDown
}

// A RUN HANDS ITS WORK ONLY TO A RUN THAT CAN TAKE IT, and is told why another cannot
// and which can, for it to judge from: the seat's runs at work, one parked in a meet or
// until this very run leaves among them, and never itself, one that waits for a person,
// one whose turn is over or one of another seat. What only its own turn can answer, or
// that a run at work could be handed cut short, stays with it.
//
// Mutations: take any run listed for one that can, or leave out one the engine carries
// on by itself; name no run that can; hand over a start no copy was kept of, one no run
// can be told of, or one longer than a run is told, and the run is let end with nobody
// left who knows what it was asked.
func TestARunIsToldWhyAnotherCannotTakeItsWork(t *testing.T) {
	t.Parallel()
	message := func(*testing.T, *gaveRig) *events.Event { return messageIn("ceo", "chat:C2", "fix it", 7, true) }
	none := func(*testing.T, *gaveRig) {}
	long := strings.Repeat("the wording of the page, ", steer.MaxWakeRunes/10)
	past := strings.Repeat("the wording of the page, ", sandbox.MaxWakeItemBytes/25)
	for name, tc := range map[string]struct {
		// start is what started the run, nothing where nil.
		start func(*testing.T, *gaveRig) *events.Event
		set   func(*testing.T, *gaveRig)
		to    string
		// why is what the refusal says, none for a run that takes it.
		why []string
	}{
		"a run at work": {start: message, set: none, to: "run-1"},
		"a run whose job ended and is collected": {start: message, to: "run-1",
			set: func(t *testing.T, g *gaveRig) { g.collects(t, "run-1") }},
		"a run that waits in a meet": {start: message, to: "run-1",
			set: func(t *testing.T, g *gaveRig) { g.putIn(t, "run-1", runWaitsInMeet, "") }},
		"a run that waits for this one": {start: message, to: "run-1",
			set: func(t *testing.T, g *gaveRig) { g.putIn(t, "run-1", runAwaitsRun, "giver") }},
		"itself": {start: message, set: none, to: "giver",
			why: []string{"it is this run", "that can: run-1"}},
		"no run of the seat": {start: message, set: none, to: "run-9",
			why: []string{"not a run of your seat at work now", "that can: run-1"}},
		"a run that waits for a person": {start: message, to: "run-1", set: func(t *testing.T, g *gaveRig) {
			g.park(t, "run-1", sandboxtest.Question("which region?", sandbox.AskToRequester), "boss")
		}, why: []string{"it waits for a person's answer", "no other run of your seat can. It stays with this run"}},
		"a run whose turn is over": {start: message, to: "run-1", set: func(t *testing.T, g *gaveRig) {
			g.owes(t, "run-1", `{"outcome":"completed"}`)
		}, why: []string{"not a run of your seat at work now", "no other run of your seat can"}},
		"its own turn over": {start: message, to: "run-1", set: func(t *testing.T, g *gaveRig) {
			run := g.owes(t, "giver", `{"outcome":"lost"}`)
			g.goes(t, run)
		}, why: []string{"this run is over"}},
		"a question about the seat's own access": {start: func(*testing.T, *gaveRig) *events.Event {
			return events.New(types.ExternalNotification{NotificationSource: accessreview.Source,
				SourceEventType: accessreview.EventType, Body: "Is this still needed?"}, events.TraceContext{})
		}, set: none, to: "run-1", why: []string{"cannot be passed to another run"}},
		"a colleague's call into a meet": {start: func(*testing.T, *gaveRig) *events.Event {
			return events.New(types.MeetStart{Message: types.MeetMessage{MeetID: uuid.New(), Seq: 1}}, events.TraceContext{})
		}, set: none, to: "run-1", why: []string{"cannot be passed to another run"}},
		"a run no message started": {set: none, to: "run-1", why: []string{"cannot be passed to another run"}},
		"a start no copy was kept of": {start: message, to: "run-1", set: func(t *testing.T, g *gaveRig) {
			// TAKEN BY NO NAME, which removes every copy.
			if _, err := g.store.TakeDropped(t.Context(), "giver", nil); err != nil {
				t.Fatal(err)
			}
		}, why: []string{"cannot be passed to another run"}},
		"a schedule's words too long for a run at work": {start: func(*testing.T, *gaveRig) *events.Event {
			return events.New(types.TaskAssigned{Agent: "a1", RoleName: "SWE", Schedule: "standup", Description: past},
				events.TraceContext{})
		}, set: none, to: "run-1", why: []string{"longer than a run at work can be handed"}},
		// CUT, as nothing else keeps the words the seat set it with.
		"a follow-up's task longer than a run is told": {start: func(*testing.T, *gaveRig) *events.Event {
			return followUpDue(long)
		}, set: none, to: "run-1", why: []string{"longer than a run at work can be handed"}},
		// ITS CHANNEL KEEPS THE REST, which the run is told how to read.
		"a message longer than a run is told": {start: func(*testing.T, *gaveRig) *events.Event {
			return messageIn("ceo", "chat:C2", long, 7, true)
		}, set: none, to: "run-1"},
		"a start no record could keep": {start: func(*testing.T, *gaveRig) *events.Event {
			return messageIn("ceo", "chat:C2", strings.Repeat("a", maxStartBytes), 7, true)
		}, set: none, to: "run-1", why: []string{"cannot be passed to another run"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newGaveRig(t, 3)
			var started []*events.Event
			if tc.start != nil {
				started = append(started, tc.start(t, g))
			}
			g.starts(t, "giver", "ceo", "chat:C2", started...)
			tc.set(t, g)
			err := g.e.takeOverCheck("swe", "giver")(t.Context(), tc.to)
			if (err != nil) != (len(tc.why) > 0) {
				t.Fatalf("handing its work to %s = %v, want a refusal: %v", tc.to, err, len(tc.why) > 0)
			}
			for _, why := range tc.why {
				if !strings.Contains(err.Error(), why) {
					t.Errorf("the run is told %q, want it told %q", err, why)
				}
			}
		})
	}
	t.Run("no answer from the store", func(t *testing.T) {
		t.Parallel()
		g := newGaveRig(t, 3)
		g.starts(t, "giver", "ceo", "chat:C2", message(t, g))
		for what, store := range map[string]sandbox.PendingStore{
			"the seat's runs": unlistedRuns{g.store}, "what started the run": unheldCopies{g.store},
		} {
			g.runs.store = store
			if err := g.e.takeOverCheck("swe", "giver")(t.Context(), "run-1"); err == nil ||
				!strings.Contains(err.Error(), "submit it again") {
				t.Errorf("%s could not be read, told as %v, want the run asked to submit again", what, err)
			}
		}
	})
	t.Run("an engine that hands its runs nothing", func(t *testing.T) {
		t.Parallel()
		if check := (&Engine{}).takeOverCheck("swe", "giver"); check != nil {
			t.Error("a run is offered a hand-over nothing would carry out")
		}
	})
}

// WORK GIVEN WHILE ITS SEAT IS PAUSED WAITS FOR THE LIFT, as what is written then does,
// and its writer is told it does, though the run that gave it had read it.
//
// Mutation: hand it to the run named while the seat is paused; or take what the giver
// read for worked, and its writer is told of no wait.
func TestWorkGivenWhileItsSeatIsPausedWaitsForTheLift(t *testing.T) {
	t.Parallel()
	g := newGaveRig(t, 1)
	g.starts(t, "giver", "ceo", "chat:C2", twoAsks(t)...)
	late := g.post(t, "ceo", "chat:C2", "by Friday, please", 9)
	g.routes(t)
	readBy(t, g.routerRig, "giver")
	foldPause(t.Context(), g.e, false)
	g.ends(t, "giver", gaveTo("run-1"))
	if held := g.idsOn(t, "run-1"); len(held) != 0 {
		t.Fatalf("a paused seat's run was handed %v, want nothing until the lift", held)
	}
	if why := toldOf(g.routerRig, late); why != heldLine {
		t.Errorf("the message's writer is told %q, want that it waits for the lift", why)
	}
	foldResume(t.Context(), g.e)
	g.routes(t)
	g.givenTo(t, "run-1", []steer.EarlierRun{{Turn: "giver", Outcome: executorkeep.OutcomeCompleted,
		GaveTo: "run-1"}}, append(g.out.landed(), late)...)
	g.ranOnce(t, "given across a pause", nil)
}

// WORK GIVEN ON IS THE LAST RUN'S IT WAS GIVEN TO, whether the run that gives it on read
// it or was started on it: that run is told where it began and who gave it.
//
// Mutations: tie a message to the first run it was given to, and it runs a turn beside
// the run that has it; leave out what the ledger says of a start, and the last run is not
// told where it began; leave a message to the run that gives it on for as long as its
// record stands, and it waits aside for the last one, which is never told of it.
func TestWorkGivenOnIsTheLastRunsItWasGivenTo(t *testing.T) {
	t.Parallel()
	gave := prompts.EarlierRun{Turn: "giver", Outcome: executorkeep.OutcomeCompleted, GaveTo: "run-1"}
	for name, tc := range map[string]struct {
		// by is the run that gives it on, and ran what its turns were told of it before.
		by  string
		ran []prompts.EarlierRun
	}{
		"by the run that read it":           {by: "run-1"},
		"by the run a turn on it had begun": {by: "next", ran: []prompts.EarlierRun{gave}},
	} {
		// WITH ROOM FOR ALL OF THEM, or, where no turn is to run, full.
		for _, limit := range []int{4, 1} {
			if limit == 1 && tc.by != "run-1" {
				continue
			}
			t.Run(fmt.Sprintf("%s, a cap of %d", name, limit), func(t *testing.T) {
				t.Parallel()
				g := newGaveRig(t, limit)
				g.starts(t, "run-3", "boss", "chat:C3", messageIn("boss", "chat:C3", "move the logo", 6, true))
				g.starts(t, "giver", "ceo", "chat:C2", twoAsks(t)...)
				if tc.by != "run-1" {
					g.ends(t, "run-1", `{"outcome":"completed"}`)
				}
				g.ends(t, "giver", gaveTo("run-1"))
				first := g.out.landed()
				var ran []string
				given := first
				if tc.by == "run-1" {
					readBy(t, g.routerRig, "run-1")
				} else {
					ran = wakeIDsOf(first)
					g.starts(t, tc.by, "ceo", "chat:C2", first...)
				}
				g.ends(t, tc.by, gaveTo("run-3"))
				if tc.by != "run-1" {
					given = g.out.landed()[len(first):]
				}
				g.givenTo(t, "run-3", []steer.EarlierRun{
					{Turn: "giver", Outcome: executorkeep.OutcomeCompleted, GaveTo: "run-1"},
					{Turn: tc.by, Outcome: executorkeep.OutcomeCompleted, GaveTo: "run-3"}}, given...)
				g.ranOnce(t, "given on", tc.ran, ran...)
			})
		}
	}
}

// A CHECK A RUN GAVE ANOTHER ASKS NO BOX whose commit it failed on: it is the run's it was
// given to, which is handed it at once.
//
// Mutation: ask the boxes all the same, and it waits for their answers.
func TestAGivenCheckAsksNoBox(t *testing.T) {
	t.Parallel()
	g := newGaveRig(t, 4)
	none := saysMade()
	_, boxes := g.inBoxes(t, 4, map[string]boxSays{"run-1": none, "run-3": none})
	g.recount(t, "run-1")
	g.starts(t, "run-3", "boss", "chat:C3", messageIn("boss", "chat:C3", "move the logo", 6, true))
	g.starts(t, "giver", "ceo", "chat:C2",
		failedOn("4a6357db00000000000000000000000000000000", "github:run:9"))
	g.ends(t, "giver", gaveTo("run-1"))
	g.e.wakeRouters.asking.Wait()
	g.givenTo(t, "run-1", []steer.EarlierRun{{Turn: "giver", Outcome: executorkeep.OutcomeCompleted,
		GaveTo: "run-1"}}, g.out.landed()...)
	if asked := len(boxes["run-1"].Execs()) + len(boxes["run-3"].Execs()); asked != 0 {
		t.Errorf("the seat's boxes were asked %d times whose the check is", asked)
	}
}

// AN ENDING THAT FAILS HALFWAY GIVES THE WORK ONCE. Tried again, it publishes what the
// broker had not taken under the same ids, and tells of the run that gave it once.
//
// Mutations: publish a copy under an id of its own each time, and the run named is put
// one message twice; tell the retried ending of its own mark, and the giver is named
// twice.
func TestAnEndingTriedAgainGivesItsWorkOnce(t *testing.T) {
	t.Parallel()
	g := newGaveRig(t, 3)
	// ONE LANDS, ONE IS REFUSED, and one is not tried until the ending is again.
	start := append(twoAsks(t), messageIn("ceo", "chat:C2", "and its tests", 9, true))
	g.starts(t, "giver", "ceo", "chat:C2", start...)
	down := errors.New("the broker does not answer")
	g.out.refuse = func(landed int) error {
		if landed == 1 {
			return down
		}
		return nil
	}
	run := g.owes(t, "giver", gaveTo("run-1"))
	if err := g.runs.ended(t.Context(), run); !errors.Is(err, down) {
		t.Fatalf("an ending whose broker refused a copy = %v, want it to fail and be tried again", err)
	}
	g.out.refuse = nil
	if err := g.runs.ended(t.Context(), run); err != nil {
		t.Fatalf("the ending tried again: %v", err)
	}
	g.goes(t, run)
	var want []*events.Event
	for _, ev := range g.out.landed() {
		if !slices.ContainsFunc(want, func(seen *events.Event) bool { return seen.ID == ev.ID }) {
			want = append(want, ev)
		}
	}
	if len(want) != len(start) {
		t.Fatalf("the two attempts published %d messages, want the %d that started the run", len(want), len(start))
	}
	g.givenTo(t, "run-1", []steer.EarlierRun{{Turn: "giver", Outcome: executorkeep.OutcomeCompleted,
		GaveTo: "run-1"}}, want...)
	g.ranOnce(t, "given by an ending tried twice", nil)
}

// narrowLedger is a ledger that, until widened, refuses a detail past the 128 bytes an
// older build's held, as [coord.CheckLedgerDetail] refuses one past its bound.
type narrowLedger struct {
	ledgerstore.Completions
	wide atomic.Bool
}

func (n *narrowLedger) Record(ctx context.Context, handle, key, turnID string, at time.Time) error {
	if size := coord.TextBytes(turnID); size > 128 && !n.wide.Load() {
		return fmt.Errorf("%w: a detail of %d bytes", coord.ErrValueTooLarge, size)
	}
	return n.Completions.Record(ctx, handle, key, turnID, at)
}

// AN ENDING THE LEDGER REFUSED FINISHES ONCE IT TAKES THE RECORD, though the run it
// gave its work to is over by then: by the retry of the node that kept it, or by the
// recovery pass of the seat's next holder. Until then the seat takes no message; after,
// what started the giver runs as a turn of its own, once, told who had it, and so does
// what waited.
//
// Mutations: hold a completion's detail to 128 bytes, and neither attempt finishes; give
// the work to a run that is gone, and what started the giver never runs.
func TestAnEndingTheLedgerRefusedFinishesOnceItTakesTheRecord(t *testing.T) {
	t.Parallel()
	for name, again := range map[string]func(*testing.T, *gaveRig, *capturedRetries){
		"by the retry of the node that kept it": func(_ *testing.T, _ *gaveRig, retries *capturedRetries) {
			retries.fire()
		},
		"by the seat's next holder": func(t *testing.T, g *gaveRig, _ *capturedRetries) {
			g.e.sandbox.Load().coordinator.Stop()
			if _, err := g.q.Detach(t.Context(), g.subject, g.group); err != nil {
				t.Fatal(err)
			}
			g.moves()
			g.takes(t, "node-b:boot-1", 2, &capturedRetries{})
			g.attaches(t)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			g, retries := newGaveRig(t, 4), &capturedRetries{}
			ledger := &narrowLedger{Completions: g.ledger}
			g.runs.claimingIn(ledger)
			// AS THE ENGINE NAMES THEM, whose width is the case's subject.
			giver, taker := uuid.Must(uuid.NewV7()).String(), uuid.Must(uuid.NewV7()).String()
			start := messageIn("ceo", "chat:C2", "fix the export", 7, true)
			g.starts(t, taker, "ceo", "chat:C3", messageIn("ceo", "chat:C3", "fix the import", 6, true))
			g.starts(t, giver, "ceo", "chat:C2", start)
			g.owes(t, giver, gaveTo(taker))

			// REFUSED: the ending is kept, and the seat's messages wait behind it.
			g.takes(t, "node-a:boot-1", 1, retries)
			waited := g.publish(t, "ceo", "chat:C4", "what is the build status", 8, true)
			retries.fire()
			if _, found, err := g.store.Get(ctx, giver); err != nil || !found {
				t.Fatalf("premise: the giver's run is found %v (%v), want its ending kept", found, err)
			}
			if got := g.ran(); len(got) != 0 {
				t.Fatalf("premise: turns ran on %v while the ending was kept, want the seat's messages waiting", got)
			}

			// THE RUN IT GAVE ITS WORK TO ENDS MEANWHILE.
			g.goes(t, g.owes(t, taker, `{"outcome":"completed"}`))

			ledger.wide.Store(true)
			again(t, g, retries)
			if _, found, err := g.store.Get(ctx, giver); err != nil || found {
				t.Fatalf("the giver's run is found %v (%v) once the ledger takes its record, want it over", found, err)
			}
			landed := g.out.landed()
			if len(landed) != 1 || landed[0].ID != givenBackID(giver, start.ID.String()) {
				t.Fatalf("the ending published %v, want what started the giver once", wakeIDsOf(landed))
			}
			given := landed[0].ID.String()
			want := slices.Sorted(slices.Values([]string{waited.ID.String(), given}))
			eventually(t, "a turn on what waited and one on what started the giver", func() bool {
				return slices.Equal(slices.Sorted(slices.Values(slices.Concat(g.ran()...))), want)
			})
			g.mu.Lock()
			defer g.mu.Unlock()
			had := []prompts.EarlierRun{{Turn: giver, Outcome: executorkeep.OutcomeCompleted, GaveTo: taker,
				Messages: 1, Of: 1}}
			if told := g.told[given]; !slices.Equal(told, had) {
				t.Errorf("the turn on what started the giver was told of %+v, want %+v", told, had)
			}
		})
	}
}

// WORK NO COPY WAS KEPT OF IS SAID TO BE LOST, once, naming the message: nothing else
// knows that it went unanswered. The rest is given all the same.
//
// Mutation: take a start with no copy for a delivery still on the inbox, as a message
// the run read may be, and it is reported given back to nobody.
//
// NOT PARALLEL: it captures the process's log.
func TestWorkNoCopyWasKeptOfIsSaidToBeLost(t *testing.T) {
	logs := captureSteerLogs(t)
	g := newGaveRig(t, 3)
	start := twoAsks(t)
	g.starts(t, "giver", "ceo", "chat:C2", start...)
	// THE OTHER'S COPY STAYS, as taking them for an ending leaves those it names.
	if kept, err := g.store.TakeDropped(t.Context(), "giver", []string{start[1].ID.String()}); err != nil ||
		len(kept) != 1 {
		t.Fatalf("leaving one copy = %d, %v", len(kept), err)
	}
	g.ends(t, "giver", gaveTo("run-1"))
	g.givenTo(t, "run-1", []steer.EarlierRun{{Turn: "giver", Outcome: executorkeep.OutcomeCompleted,
		GaveTo: "run-1"}}, g.out.landed()...)
	if landed := g.out.landed(); len(landed) != 1 || landed[0].ID != givenBackID("giver", start[1].ID.String()) {
		t.Errorf("the ending published %v, want the message it has a copy of", wakeIDsOf(landed))
	}
	said := 0
	for line := range strings.Lines(logs.String()) {
		if strings.Contains(line, `"steer_wake_not_given_back"`) && strings.Contains(line, start[0].ID.String()) {
			said++
		}
	}
	if said != 1 {
		t.Errorf("the message with no copy is said lost %d times, want once", said)
	}
}

// AN ENDING THAT GIVES ITS WORK AWAY HAS MESSAGES TO GIVE BACK though no step read one,
// so it waits for no pass over what the run learned (ADR-2865); and an answer it gave to
// a message is its own, while one it read that asked nothing goes with the rest.
//
// Mutations: ask only for messages read, and the run named waits for the passes; give a
// message that asked nothing away only where it went unanswered, and the run named never
// hears it.
func TestAnEndingThatGivesItsWorkAwayGivesBackWhatItReadToo(t *testing.T) {
	t.Parallel()
	g := newGaveRig(t, 3)
	g.starts(t, "giver", "ceo", "chat:C2", twoAsks(t)...)
	row := mustRow(t, g.store, "giver")
	row.OwedEnd = []byte(gaveTo("run-1"))
	if !g.runs.givesBack(row) {
		t.Error("the ending of a run that gives its work away has nothing to give back")
	}
	row.OwedEnd = []byte(`{"outcome":"completed","decision":"done"}`)
	if g.runs.givesBack(row) {
		t.Error("the ending of a run that did its work gives back what started it")
	}
	answered := g.post(t, "ceo", "chat:C2", "which branch is it on?", 9)
	told := g.publish(t, "ceo", "chat:C2", "the freeze moved to Friday", 10, false)
	readBy(t, g.routerRig, "giver")
	g.ends(t, "giver", gaveTo("run-1"), answered.ID.String())
	g.givenTo(t, "run-1", []steer.EarlierRun{{Turn: "giver", Outcome: executorkeep.OutcomeCompleted,
		GaveTo: "run-1"}}, append(g.out.landed(), told)...)
	g.ranOnce(t, "given but for what it answered", nil)
	eventually(t, "the answered message to leave the inbox", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		_, ok := g.joined[answered.ID.String()]
		return ok
	})
}

// A RUN THAT NAMES ANOTHER FOR ITS WORK ENDS ITS TURN THERE, through the whole turn: no
// review, and what started it is published for its seat as given to the run named, which
// the turn's own record names. Told that the first it named cannot take the work, it
// names another without a job of its own for that.
//
// Mutations: build the turn with no check of the run named; keep no copy of what
// started it as it parks; send it to review; or leave the run named out of the end owed
// on its record or out of what is said of the turn.
func TestARunThatNamesAnotherForItsWorkEndsItsTurnThere(t *testing.T) {
	t.Parallel()
	model := &reviewWatch{}
	e, _ := indicatingWith(t, notify.StatusAlways, model)
	steerable(t, e)
	e.runSteers.claimingIn(ledgerstore.NewMemoryCompletions()).giving(e.gaveOver)
	client := httpxtest.Pool(t)
	var refused string
	rig := rigRuns(t, e, func(ctx context.Context, req sandbox.RunRequest) sandbox.Result {
		session, err := mcp.NewClient(&mcp.Implementation{Name: "coding-agent", Version: "1"}, nil).
			Connect(ctx, &mcp.StreamableClientTransport{Endpoint: req.MCPServers[config.ToolServerName].URL,
				HTTPClient: client}, nil)
		if err != nil {
			return sandbox.Result{Error: "connecting to the bridge: " + err.Error()}
		}
		defer func() { _ = session.Close() }()
		names := func(to string) (string, bool) {
			return callBridged(ctx, session, llmtest.Call{Name: runner.SubmitWorkTool,
				Args: `{"outcome":"handed_over","handed_to":"` + to + `","summary":"it is on the same export"}`})
		}
		refused, _ = names("run-9")
		if said, failed := names("swe/run-2"); failed {
			return sandbox.Result{Error: said}
		}
		return sandbox.Result{Success: true, Text: "handed over"}
	})
	(&routerRig{store: e.runSteers.store.(*sandbox.CoordStore), runs: e.runSteers}).startRunOn(t, "run-2", "t-9")
	trigger := chatTrigger("D0ANA")
	runToItsEnd(t, e, rig, Request{Handle: "swe", WorkKey: "wk-1", WorkSince: time.Now().UTC(), RunID: "run-1",
		Events: []*events.Event{trigger}})

	if !strings.Contains(refused, "run-9 cannot take this work over") || !strings.Contains(refused, "run-2") {
		t.Errorf("the run that named no run of its seat was told %q, want why and which can", refused)
	}
	if got := model.reviewed(); len(got) != 0 {
		t.Errorf("the turn was sent to review %d times, want none for work another run owes", len(got))
	}
	copied, published := givenBackID("run-1", trigger.ID.String()), 0
	var ended []types.TurnCompleted
	for _, ev := range e.backends.Queue.(*memory.Queue).History() {
		if ev.ID == copied {
			published++
		}
		// AS IT ENDED, not as it parked at its launch.
		if done, ok := events.DataAs[*types.TurnCompleted](ev); ok && !done.Suspended {
			ended = append(ended, *done)
		}
	}
	if published != 1 {
		t.Errorf("the message that started the run was published %d times for its seat, want once", published)
	}
	if len(ended) != 1 || ended[0].HandedTo != "run-2" || ended[0].ReviewOutcome != string(phase.HandedOver) {
		t.Errorf("the turn is recorded ended as %+v, want it handed over to run-2", ended)
	}
	by, err := e.runSteers.earlierRuns(t.Context(), "swe", copied.String())
	if want := []steer.EarlierRun{{Turn: "run-1", Outcome: executorkeep.OutcomeCompleted, GaveTo: "run-2"}}; err != nil ||
		!slices.Equal(by, want) {
		t.Errorf("the message is recorded as had by %+v (%v), want %+v", by, err, want)
	}
}

// A TURN CARRIED ON CAN GIVE ITS WORK AWAY as its first job could, asked of by that turn's
// own name.
//
// Mutation: build it with no check of the run named, or with another run's.
func TestATurnCarriedOnCanGiveItsWorkAway(t *testing.T) {
	t.Parallel()
	e, _ := indicatingWith(t, notify.StatusAlways, &reviewWatch{})
	steerable(t, e)
	(&routerRig{store: e.runSteers.store.(*sandbox.CoordStore), runs: e.runSteers}).startRunOn(t, "run-2", "t-9",
		func(run *sandbox.PendingRun) { run.Reply = "none" })
	company, row := e.Company(), mustRow(t, e.runSteers.store, "run-2")
	input, _, err := e.parkedTurnRunner(t.Context(), company, resumeInput{Company: company, Run: row,
		Turn: resumedTurn(row, company.Org.AgentSeatByHandle("swe"), company.Org, turnctx.NewHolds(nil))}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if input.HandOver == nil {
		t.Fatal("a turn carried on is offered no hand-over")
	}
	if err := input.HandOver(t.Context(), "run-2"); err == nil || !strings.Contains(err.Error(), "it is this run") {
		t.Errorf("handing its work to itself = %v, want it told that is this run", err)
	}
}

// AN ENGINE'S RUNS TELL ITS SEATS WHAT THEY GIVE ANOTHER ([Engine.gaveOver]), as they
// tell it what they took: the conversation is that run's, and what its job had been
// decided against is decided once more, never what its record took or refused.
//
// Mutations: leave giving out of New, and at a seat's cap a message the router had
// decided against waits for a slot, though the run it was given to is at work; note the
// gift again for each attempt of the ending; forget what the record answered, or go on
// deciding again, and the router reads the same mail for ever.
func TestAnEnginesRunsTellItsSeatsWhatTheyGive(t *testing.T) {
	t.Parallel()
	e := baseEngine(t, testBootstrap(t))
	if e.runSteers.gaveOver == nil {
		t.Fatal("the engine's runs give work to a run its seat is never told of")
	}
	// TWICE, as an ending tried again tells it.
	for range 2 {
		e.runSteers.gaveOver("swe", "run-2", []string{"chat:C2"})
	}
	memo, runs := e.seatRoute("swe").memo, []sandbox.PendingRun{{TurnID: "run-2", LaunchID: "job-2"}}
	if got := memo.given["chat:C2"]; !slices.Equal(got, []string{"run-2"}) {
		t.Errorf("the conversation is remembered given to %v, want to run-2 once", got)
	}
	memo.file("job-2", "taken")
	memo.refuse("job-2", "refused")
	for _, decidedAgain := range []bool{true, false} {
		memo.mark("job-2", "left")
		memo.prune(runs)
		if got := memo.done("job-2", "left"); got == decidedAgain {
			t.Errorf("a message left on the inbox stands decided %v, want it decided again %v", got, decidedAgain)
		}
		if !memo.done("job-2", "taken") || !memo.done("job-2", "refused") {
			t.Error("what the run's record took or refused is decided again")
		}
	}
}
