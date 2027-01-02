package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// Below a seat's cap its inbox flows while its runs work (ADR-0169). A delivery
// of a conversation one of them works, or about a run's work ([aboutRuns]), is
// routed as the held inbox's router routes it, under the same memo and lock
// ([seatRoute]), and then WAITS ASIDE on the inbox (queue.OutcomeAside) under
// the conversation or the run's key ([sandbox.RunKey]), until the run's next job
// opens or the run leaves and the coordinator readmits the key: it is then
// routed to that job, dropped as worked where the run read it, or run as its own
// turn. Where the runs, or what they work on, cannot be read, the seat's mail waits
// until they can ([sandbox.UnreadKey]). A delivery related to
// none starts a turn of its own beside them, with no model call, unless its
// seat decides for itself what it takes on (intake.go). At the cap the inbox is
// held, as before.

// besideAnswer is what a delivery below the seat's cap waits on: the key it waits
// aside under, the run it waits behind (empty for a served conversation whose run
// the listing did not name, and for the seat's own choice), the rule its count
// names, whether that conversation's run is parked waiting on another run
// (ADR-0176), which its writer is told, whether there is nothing to count or tell
// of it, as it only goes on waiting or waits on what a box says ([makerKey]), and
// whether what was read before it may have changed: a model was asked, which
// takes long enough, or the seat's mail was held as it was read. An answer naming
// no key starts a turn beside the seat's runs, unless Given: the seat gave the
// delivery to one of them, which the gates it passes again hand it to.
type besideAnswer struct {
	Key, Run string
	Rule     routeRule
	Waits    bool
	Again    bool
	Asked    bool
	Given    bool
	// Finishing is the job whose harness still runs its own passes, which Run
	// waits on and which keep the conversation busy; empty where none does.
	// TurnOver says Run's turn is over too: else they hold up its relaunch.
	// EndLeft says that Run waits for the record of its turn's end and for nothing else
	// ([sandbox.PendingRun.OnlyEndLeft]).
	Finishing string
	TurnOver  bool
	EndLeft   bool
	// BoxWaits says that it waits on a run whose turn is over and whose box is still to be
	// kept ([sandbox.PendingRun.KeepingBox]).
	BoxWaits bool
	// Unheard says that it is the wake of an email the inbox has no room aside for, and that
	// the book could not be told it is let go: it is deferred ([Engine.standingEmails]).
	Unheard bool
}

// waitBeside is the dispatcher's step past the answer offer: what [Dispatcher.Beside]
// answers of evs, carried out, and of one that waits on nothing, whether a model
// was asked first. A delivery waiting aside whose every wake a run read as it was
// routed is acknowledged as the ledger says.
func (d *Dispatcher) waitBeside(ctx context.Context, handle string, evs []*events.Event,
	held *holding) (result queue.Result, waits, asked bool) {

	at, result, unread := d.askBeside(ctx, handle, evs)
	if unread {
		return result, true, false
	}
	if at.Key == "" {
		return queue.Result{}, false, at.Asked
	}
	if surviving, skipped := d.dropWorked(ctx, handle, evs); len(surviving) == 0 {
		held.events = nil
		d.noteSkipped(ctx, handle, evs, surviving, skipped)
		return queue.Ack(), true, false
	}
	reason := "it waits for the seat's run it relates to"
	switch at.Key {
	case makerKey:
		reason = "the seat's boxes are asked which of them made its commit"
	case sandbox.UnreadKey:
		reason = unreadReason
	default:
		if sandbox.IsUnreadKey(at.Key) {
			reason = "the run it is for, parked in a meet, could not be carried on yet"
		}
	}
	return d.waitAside(ctx, handle, evs, at, reason), true, false
}

// askBeside is [Dispatcher.Beside]'s answer of evs, each wake handed to the runs it is
// for on the way, or how evs are deferred where the seat's runs could not be read.
func (d *Dispatcher) askBeside(ctx context.Context, handle string,
	evs []*events.Event) (at besideAnswer, result queue.Result, unread bool) {

	if d.Beside == nil {
		return besideAnswer{}, queue.Result{}, false
	}
	at, err := d.Beside(ctx, handle, evs)
	if err == nil {
		return at, queue.Result{}, false
	}
	log.WarnContext(ctx, "seat_wake_aside_unread", "seat", handle, "error", err.Error(),
		"detail", "the delivery is deferred rather than run beside a run that may be doing its work")
	return besideAnswer{}, queue.Defer(queue.DeferExecutorHolds, fmt.Sprintf("engine: %s: whether the seat's "+
		"runs work this delivery could not be read: %s", handle, err)), true
}

// waitAside sets evs aside on handle's inbox under at, for reason. PAST WHAT THE INBOX
// KEEPS ASIDE TOO: it then takes no new mail until enough of it has run
// ([queue.MaxAside]), and a run of the seat is handed what is about its work all the same,
// by the router ([Engine.followSeat]).
func (d *Dispatcher) waitAside(ctx context.Context, handle string, evs []*events.Event, at besideAnswer,
	reason string) queue.Result {

	if d.SetAside != nil {
		if err := d.SetAside(ctx, handle, at, evs); err != nil {
			log.WarnContext(ctx, "seat_wake_aside_unrecorded", "seat", handle, "turn_id", at.Run,
				"error", err.Error(), "detail", "the delivery is offered again: the run's "+
					"harness would otherwise keep it waiting to the end of its passes' own bound")
			return d.waitUnread(ctx, handle, evs, fmt.Errorf("engine: %s: the run's passes could "+
				"not be told that a message waits on them: %w", handle, err))
		}
	}
	return queue.Aside(at.Key, reason)
}

// unreadReason is why a delivery waits under [sandbox.UnreadKey].
const unreadReason = "what the seat's runs work on cannot be read yet"

// waitUnread has evs wait until handle's runs can be read, why saying what was not, for a
// gate of its own that the store's silence left undecided: deferred, each renewal of the seat
// would spend one of their deliveries. Deferred all the same where nothing would hand them back.
func (d *Dispatcher) waitUnread(ctx context.Context, handle string, evs []*events.Event, why error) queue.Result {
	if d.AwaitRuns == nil || !d.AwaitRuns(ctx, handle, why) {
		return queue.Defer(queue.DeferExecutorHolds, why.Error())
	}
	return d.waitAside(ctx, handle, evs, waitsUnread, unreadReason)
}

// waitsUnread is the answer of a delivery that waits for its seat's runs to be read. NOT TOLD
// to its writer: it is the node's own wait, most often of a second.
var waitsUnread = besideAnswer{Key: sandbox.UnreadKey, Again: true}

// awaitRuns is [Dispatcher.AwaitRuns], through the coordinator current when it is asked.
func (e *Engine) awaitRuns(ctx context.Context, handle string, why error) bool {
	rt := e.sandbox.Load()
	return rt != nil && rt.coordinator.AwaitRuns(ctx, handle, why)
}

// runsRead is [Dispatcher.RunsRead], through the same.
func (e *Engine) runsRead(ctx context.Context, handle string) {
	if rt := e.sandbox.Load(); rt != nil {
		rt.coordinator.RunsRead(ctx, handle)
	}
}

// beside is [Dispatcher.Beside]: [Engine.besideRuns], and where what it reads did not answer,
// the seat's mail waits until it does ([sandbox.Coordinator.AwaitRuns]). A delivery that
// arrives meanwhile waits too, and asks nothing.
//
// MAIL FOR A RUN PARKED IN A MEET THAT COULD NOT BE CARRIED ON WAITS WITH THE MEET'S MESSAGES,
// the inbox flowing ([uncarriedError]): held for that one record, all of the seat's mail would
// stop for as long as it is refused. The run's next job reads its mail in order all the same.
func (e *Engine) beside(ctx context.Context, handle string, evs []*events.Event) (besideAnswer, error) {
	rt := e.sandbox.Load()
	if rt == nil {
		return besideAnswer{}, nil
	}
	if rt.coordinator.AwaitsRuns(ctx, handle) {
		return waitsUnread, nil
	}
	at, err := e.besideRuns(ctx, rt, handle, evs)
	if u, ok := errors.AsType[*uncarriedError](err); ok && rt.coordinator.AwaitMeet(ctx, handle, u.meet,
		func(ctx context.Context) error { return e.meetAnswers(ctx, handle, u.meet) }, err) {
		return besideAnswer{Key: sandbox.UnreadMeetKey(u.meet), Again: true}, nil
	}
	if err != nil && rt.coordinator.AwaitRuns(ctx, handle, err) {
		return waitsUnread, nil
	}
	return at, err
}

// besideRuns is what evs wait on: below the cap, with a run of the seat holding
// it, whether evs wait on one of its runs, each wake routed to the run it
// relates to on the way ([Engine.routeWake]); the key a run names is checked
// still held last, since the listing may trail the coordinator and a run parked
// on a person holds none. An event whose commit a box has yet to speak for is
// asked about beside the inbox and waits aside for the answer ([Engine.askMakers]);
// what came with it is routed at once.
func (e *Engine) besideRuns(ctx context.Context, rt *sandboxRuntime, handle string,
	evs []*events.Event) (besideAnswer, error) {

	// A RUN PARKED ON ANOTHER RUN keeps its conversation busy too (ADR-0176),
	// and so does a finishing one (ADR-2865).
	if count := rt.coordinator.SeatCount(handle); count.Holding == 0 && count.Waiting == 0 {
		return besideAnswer{}, nil
	}
	conversation := conversationIdentityOf(evs)
	busy, err := rt.coordinator.ConversationBusy(ctx, handle, conversation)
	if err != nil {
		return besideAnswer{}, err
	}
	var listed []sandbox.PendingRun
	if e.runSteers != nil {
		if listed, err = e.runSteers.store.ListActiveForSeat(ctx, handle); err != nil {
			return besideAnswer{}, fmt.Errorf("engine: reading %s's runs: %w", handle, err)
		}
	}
	var at besideAnswer
	if busy {
		at = besideAnswer{Key: conversation, Run: runWorking(listed, conversation), Rule: ruleConversation,
			Waits: waitingIn(listed, conversation)}
		if run, finishing := rt.coordinator.FinishingOn(handle, conversation, listed); finishing {
			at.Run, at.Finishing = run.TurnID, run.LaunchID
			at.TurnOver, at.EndLeft = run.Status == sandbox.StatusFinishing, run.OnlyEndLeft()
		}
	}
	work := map[string]runWork{}
	var behind []sandbox.PendingRun
	// apart is the turns of behind whose runs it may not join, and waits for all the same.
	apart := map[string]bool{}
	if len(listed) > 0 {
		route := e.seatRoute(handle)
		var ok bool
		if work, ok = e.workOf(ctx, handle, listed); !ok {
			return besideAnswer{}, fmt.Errorf("engine: reading what %s's runs wrote", handle)
		}
		if err := e.addHandedOver(ctx, handle, listed, evs, work); err != nil {
			return besideAnswer{}, err
		}
		answered := true
		route.mu.Lock()
		route.memo.prune(listed)
		route.memo.addGiven(work)
		var asking []*events.Event
		asks := boxAsks{}
		for _, ev := range evs {
			if e.findMaker(handle, listed, ev, startedOne(listed, ev), false, route.memo, work, asks) {
				asking = append(asking, ev)
			}
		}
		for _, ev := range evs {
			if slices.Contains(asking, ev) {
				continue
			}
			about := e.relatedRuns(ctx, handle, listed, ev, work)
			if run, started := startedRun(listed, ev); started && (len(about) == 0 || about[0].rule != ruleHandedOver) {
				// ITS OWN RUN'S, whatever conversation that works: behind it, and no other.
				behind = append(behind, run)
				continue
			}
			if len(about) == 0 {
				continue
			}
			if tells(ev) || about[0].rule == ruleHandedOver {
				read, _, _ := e.routeWake(ctx, handle, listed, ev, nil, false, route.memo, work)
				answered = read && answered
			}
			for _, at := range about {
				// ONLY WORK STILL ON HOLDS MAIL FROM A TURN OF ITS OWN: never a
				// run whose turn is over, nor, for a lead's message about no
				// run's work, one that is parked or whose end waits only for its
				// session to be saved. NOT FROM THE END'S DECISION ON: what waits
				// is handed back as that wait begins, or as the run leaves, and a
				// later message of the conversation would go first.
				if at.run.Status != sandbox.StatusFinishing &&
					(at.rule != ruleLead || slices.Contains(sandbox.Holding, at.run.Status) &&
						!rt.coordinator.OnlySaves(at.run.TurnID)) {
					behind = append(behind, at.run)
					apart[at.run.TurnID] = at.rule == ruleOtherWhom
				}
			}
		}
		route.mu.Unlock()
		// HELD AS IT WAS READ: nothing was filed, so it is screened again, and
		// deferred, rather than set aside where the lift's read cannot find it.
		if e.mailHeld(handle) {
			return besideAnswer{Asked: true}, nil
		}
		if !answered {
			return besideAnswer{}, fmt.Errorf("engine: filing what is about %s's runs' work on them", handle)
		}
		if len(asks) > 0 {
			e.askMakers(ctx, handle, route, asks)
			return besideAnswer{Key: makerKey, Again: true}, nil
		}
	}
	// MAIL ENDS A WAIT IN A MEET, and waits aside for the job it carries on.
	if len(listed) > 0 {
		route := e.seatRoute(handle)
		route.mu.Lock()
		run, carried, err := e.mailCarriesOn(ctx, handle, listed, conversation, evs, work)
		route.mu.Unlock()
		if err != nil {
			return besideAnswer{}, fmt.Errorf("engine: carrying %s's run on with its mail: %w", handle, err)
		}
		if carried {
			rt.coordinator.MeetRead(ctx, handle, run.MeetWait.Meet)
			behind = append(behind, run)
		}
	}
	// UNDER THE KEY OF THE RUN IT IS FOR, though another keeps the conversation
	// busy: that one may wait for this very run, and would hand it back too late.
	worksOn := func(run sandbox.PendingRun) bool {
		return run.ConversationKey == conversation || slices.Contains(work[run.TurnID].served, conversation)
	}
	at.BoxWaits = at.Key != "" && onlyKeepsBox(listed, worksOn)
	if i := slices.IndexFunc(behind, worksOn); at.Key != "" && (len(behind) == 0 || i >= 0) {
		if i >= 0 && apart[behind[i].TurnID] {
			at.Rule = ruleOtherWhom
		}
		return at, nil
	}
	for _, run := range behind {
		key := sandbox.RunKey(run.TurnID)
		held, err := rt.coordinator.KeyBusy(ctx, handle, key)
		if err != nil {
			return besideAnswer{}, err
		}
		if held {
			rule := ruleRun
			if apart[run.TurnID] {
				rule = ruleOtherWhom
			}
			return besideAnswer{Key: key, Run: run.TurnID, Rule: rule, BoxWaits: run.KeepingBox()}, nil
		}
	}
	return at, nil
}

// relatedRuns is the runs of runs, every one the seat has listed, ev relates to
// ([aboutRuns]), or the one a run gave it to ([takerOf]), WHETHER OR NOT IT CAN JOIN
// THEM: an event its source does not state, about a run that takes no message now, or
// only about ones it may not join ([heldApart]), still never starts a second turn on
// work a run is on. work is what each run worked on, by turn ([Engine.workOf]).
func (e *Engine) relatedRuns(ctx context.Context, handle string, runs []sandbox.PendingRun,
	ev *events.Event, work map[string]runWork) []routed {

	if at, handed := takerOf(runs, ev, work); handed {
		return []routed{at}
	}
	o := e.originOf(handle, ev)
	if !relates(ev, o) {
		return nil
	}
	about := aboutRuns(runs, ev, o, false, work,
		func(run sandbox.PendingRun) bool { return e.writesAsLead(ctx, handle, run, o) })
	if len(about) > 0 {
		return about
	}
	return heldApart(runs, ev, o, work)
}

// waitingIn reports whether a run of runs parked on what the engine answers (a
// run it waits for, or its own calls) works
// conversation, its own: one that keeps it busy while it waits (ADR-0176).
// Never one parked in a meet: the mail carries it on ([Engine.mailCarriesOn]).
func waitingIn(runs []sandbox.PendingRun, conversation string) bool {
	return slices.ContainsFunc(runs, func(run sandbox.PendingRun) bool {
		return run.EngineAnswers() && run.MeetWait == nil && run.ConversationKey == conversation &&
			!slices.Contains(sandbox.Holding, run.Status)
	})
}

// onlyKeepsBox reports whether what holds up a conversation, of the runs of runs that work on
// it, is a box still to be kept: none of them is at work.
func onlyKeepsBox(runs []sandbox.PendingRun, worksOn func(sandbox.PendingRun) bool) bool {
	keeps := false
	for _, run := range runs {
		switch {
		case !worksOn(run):
		case run.KeepingBox():
			keeps = true
		case slices.Contains(sandbox.Holding, run.Status):
			return false
		}
	}
	return keeps
}

// runWorking is the turn of the run of runs whose own conversation is
// conversation, empty where none names it (a run that served it).
func runWorking(runs []sandbox.PendingRun, conversation string) string {
	for _, run := range runs {
		if run.ConversationKey == conversation {
			return run.TurnID
		}
	}
	return ""
}

// noteStarted is [Dispatcher.Started]: evs counted as starting a turn beside the
// seat's runs ([routeStarted]), rule naming what an intake let it start on.
func (e *Engine) noteStarted(ctx context.Context, handle string, evs []*events.Event, rule routeRule) {
	if rule == "" {
		return
	}
	e.metrics.Add(metrics.SeatWakesRouted, uint64(len(evs)),
		metrics.Attrs{"outcome": string(routeStarted), "rule": string(rule)})
	log.DebugContext(ctx, "seat_wake_started", "seat", handle, "wakes", len(evs),
		"detail", "related to none of the seat's running runs, it starts a turn of its own beside them")
}

// setAside is [Dispatcher.SetAside]: evs counted and said waiting aside under
// at, and each person among their writers told why, once ([Engine.tellAside]).
// Where they wait on a run that waits on its harness's passes, those are left
// [sandbox.PassesMailWait] more, first ([sandbox.PendingStore.HastenPasses]):
// an error is a store that did not take it. A seat's own choice is told over a
// reason told before, since it may choose again for another ([intakeDecision]).
func (e *Engine) setAside(ctx context.Context, handle string, at besideAnswer, evs []*events.Event) error {
	if at.Finishing != "" && e.runSteers != nil {
		hastened, err := e.runSteers.store.HastenPasses(ctx, at.Run, at.Finishing, sandbox.HasteForMail,
			sandbox.PassesMailWait)
		if err != nil {
			return err
		}
		if hastened {
			log.InfoContext(ctx, "executor_passes_hastened", "seat", handle, "turn_id", at.Run,
				"launch_id", at.Finishing, "within", sandbox.PassesMailWait.String(),
				"detail", "a message waits on the run, which waits on its harness's own passes; they "+
					"are cut then, unless they end sooner")
		}
	}
	if at.Key != sandbox.RoomKey {
		e.leaveRoomLine(handle, evs)
	}
	if at.Again {
		return nil
	}
	e.metrics.Add(metrics.SeatWakesRouted, uint64(len(evs)),
		metrics.Attrs{"outcome": string(routeWaited), "rule": string(at.Rule)})
	log.InfoContext(ctx, "seat_wake_aside", "seat", handle, "key", at.Key, "turn_id", at.Run,
		"wake_ids", wakeIDsOf(evs))
	why, news := runsAfterLine, e.waitsTold.first
	switch {
	case at.BoxWaits:
		// OVER A REASON TOLD BEFORE: that the seat works is no longer so.
		why, news = asideBoxLine, e.waitsTold.tell
	case at.EndLeft:
		why, news = asideEndLine, e.waitsTold.tell // OVER A REASON TOLD BEFORE, as a box's
	case at.TurnOver:
		why = asideFinishingLine
	case at.Waits:
		why = asideWaitLine
	case at.Rule == ruleOtherWhom:
		why = asideApartLine
	case at.Rule == ruleConversation:
		why = asideLine
	case at.Rule == ruleRun:
		why = asideRunLine
	case at.Rule == ruleRoom:
		why, news = asideRoomLine, e.waitsTold.tell
	case at.Rule == ruleQuota:
		why, news = asideQuotaLine, e.waitsTold.tell
	case at.Rule == ruleSealed:
		why, news = asideSealedLine, e.waitsTold.tell
	case at.Rule == ruleIntakeSaveUsage:
		why, news = savesUsageLine, e.waitsTold.tell
	case at.Key == sandbox.AnyRunKey:
		why, news = finishesFirstLine, e.waitsTold.tell
	}
	for _, ev := range evs {
		e.tellAside(ctx, handle, ev, why, news)
	}
	return nil
}

// asideLine and asideRunLine are why a wake of a conversation another run works, or
// about that run's work, waits, as its writer is told it beside the seat's name: THE
// RUN IS HANDED IT as it works, and only what the run leaves runs after it.
const (
	asideLine    = "is working on this conversation in another run; that run takes this in, or this runs after it"
	asideRunLine = "is working on this in another run; that run takes this in, or this runs after it"
)

// asideApartLine is why a wake about the work of a run that it may not join waits
// ([heldApart]), as its writer is told it: that run is never handed it.
const asideApartLine = "is working on this for somebody else; this runs after it"

// asideWaitLine is why a wake of a conversation whose run waits on another of
// the seat's runs waits (ADR-0176), as its writer is told it.
const asideWaitLine = "is waiting for its run here to finish the work it waits on; this runs after it"

// asideFinishingLine is why a wake of a conversation whose run has ended its
// turn, its harness still running its own passes after it in the box, waits
// (ADR-2865), as its writer is told it.
const asideFinishingLine = "has finished its turn here and its harness is still wrapping up after it; " +
	"this runs after it"

// asideEndLine is why a wake of a conversation whose last turn has nothing left but its end to record
// waits, as its writer is told it: for as long as the executor log takes none.
const asideEndLine = "has finished its last turn here and is still recording how it ended; this runs after that, " +
	"and a new conversation does not wait"

// asideBoxLine is why a wake of a conversation whose last turn is over, its box still to be
// kept, waits, as its writer is told it, and the way out: the node with the box may be starting
// again for long, and only this conversation needs the box.
const asideBoxLine = "has finished its last turn here and is waiting for the machine that holds its files; " +
	"this runs after that, and a new conversation does not wait"

// tellAside tells the person who wrote ev, waiting aside on handle's inbox, why
// it waits, on the conversation's queued line, where news of
// [Engine.tellWaiting]'s memory says it is news: once, and for a wake waiting on
// the run it relates to never over a reason the routing told first, which says
// more of the same wait.
func (e *Engine) tellAside(ctx context.Context, handle string, ev *events.Event, why string,
	news func(handle, wake, why string) bool) {
	if ev == nil {
		return
	}
	o := e.originOf(handle, ev)
	e.explainWait(ctx, handle, ev, ev.ID.String(), e.writesAsPerson(o, handle), why, news)
}
