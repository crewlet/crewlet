package engine

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/accessreview"
	"github.com/crewlet/crewlet/internal/agent/inbox"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// A busy seat's router (ADR-3065): while one of a seat's executor runs holds
// it, the node holding the seat reads the seat's held inbox without consuming
// it ([queue.EventQueue.Backlog]) and hands the run, as a wake item, every
// comment on the run's work, whoever wrote it, and a message a lead of the seat
// put to it wherever it was written ([routeOf]). No model is asked: the item states
// who wrote it ([Engine.stamped]), and the run's agent decides what to do with
// it. A wake the run reads is claimed and its delivery dropped after the run;
// one it never reads runs as a turn of its own. The package doc's "A busy
// seat's wake router".

// routeBackstop is how long a router waits for a nudge before it reads the
// held inbox again. A letter's own nudge comes within seconds
// ([queue.EventQueue.Hear]), so this is for a seat that can't hear; each read asks
// both lanes of the inbox and fetches all that they hold over again, up to
// [routeReadLimit], so the figure is that cost per busy seat: two minutes keeps a
// seat's runs of an hour to thirty reads.
const routeBackstop = 2 * time.Minute

// routeMeetBackstop is [routeBackstop] while a listed run is in a meet and one
// holds the seat: a joined run between its own steps is read again within this,
// so a missed nudge costs a meet's wait call at most a twenty-fourth of its four
// minutes. Six reads a minute per busy seat, bounded by the meet's life; a value
// to measure again from `meet_closed` durations.
const routeMeetBackstop = 10 * time.Second

// A read that failed is made again after routeRetryBase, then after twice as long each
// time, up to the backstop: a router is nudged for a letter once, so one whose read a
// broken link took would wait out the backstop. Five seconds is as often as the node
// asks a mailbox's leader for what it didn't hear of, and routeRetryJitter spreads the
// routers of a node whose link broke under all their reads at once.
const (
	routeRetryBase   = 5 * time.Second
	routeRetryJitter = 0.2
)

// routeRetryIn is how long a router waits after its failing-th failed read in a row,
// never longer than backstop.
func routeRetryIn(failing int, backstop time.Duration) time.Duration {
	return min(backstop, backoff.Jitter(backoff.Doubling(failing, routeRetryBase, backstop), routeRetryJitter))
}

// routeReadLimit is the most mail one read of a held inbox takes. A job holds at
// most [sandbox.MaxJobWakes] wake items beside its meets', and a follow-up deeper
// than 64 messages behind a run is on a seat so far behind that it waits its turn;
// 64 keeps its decode to a few MB, and a read, one question to the stream's
// leader after the other, to some 30 ms between members close together
// (measured); between distant ones it takes a round trip a message. For a run in
// a meet what lies deeper is read too, as much at a time ([Engine.readFurther]).
const routeReadLimit = 64

// routeReadsAtOnce is how many held inboxes this node's routers read at a time. A
// node whose link was down has all of them read at once ([queue.EventQueue.Hear]):
// four requests a seat where nothing waits and one more for each letter, one after
// the other. Where an answer takes forty milliseconds, two hundred busy seats' reads,
// sixteen at a time, take some two seconds with nothing waiting and eight with ten
// letters in each inbox (measured). A node that comes back doesn't ask for all of it
// at once.
const routeReadsAtOnce = 16

// routeOutcome is what a router decided for one wake and job, the
// [metrics.SeatWakesRouted] counter's `outcome`.
type routeOutcome string

const (
	// routeJoined: the wake was filed on the run's record for its job.
	routeJoined routeOutcome = "joined"
	// routeRefused: the run's record took no more ([sandbox.ErrWakeClosed],
	// [sandbox.ErrWakesSpent], [sandbox.ErrWakeTooLarge]).
	routeRefused routeOutcome = "refused"
	// routeLeftQueued: the rule matched nothing ([routeOf]), or the seat's
	// mail is held ([Engine.mailHeld]).
	routeLeftQueued routeOutcome = "left_queued"
	// routeStarted: below the cap, related to no running run, it starts a turn
	// of its own beside them ([Engine.intake]).
	routeStarted routeOutcome = "started"
	// routeWaited: below the cap, it was set aside to wait for the run it
	// relates to, or by its seat's own choice, whatever else was counted of it
	// ([Engine.setAside]).
	routeWaited routeOutcome = "waited"
)

// routeOutcomes is the closed set.
var routeOutcomes = []routeOutcome{routeJoined, routeRefused, routeLeftQueued, routeStarted, routeWaited}

// Valid reports whether o is one of [routeOutcomes].
func (o routeOutcome) Valid() bool { return slices.Contains(routeOutcomes, o) }

// routeRule is what decided a wake, the counter's `rule`: the part of the rule
// it matched, or what kept it from the run.
type routeRule string

const (
	// ruleConversation: written in the conversation the run works in.
	ruleConversation routeRule = "conversation"
	// ruleWorkItem: about the work item the run was charged to.
	ruleWorkItem routeRule = "work_item"
	// ruleRead: written in another conversation, which the run read a message of.
	ruleRead routeRule = "read"
	// ruleWrote: about a record the run's calls created or wrote ([wroteAbout]).
	ruleWrote routeRule = "wrote"
	// ruleCommit: a check that failed on a commit the run's box made
	// ([Engine.findMaker]).
	ruleCommit routeRule = "commit"
	// ruleLead: put to the seat by a lead of it, about none of its runs' work
	// ([leadRun]).
	ruleLead routeRule = "lead"
	// ruleHandedOver: what another run of the seat was asked, or a message it was to
	// answer, which it gave the run as it ended ([takerOf]). That run's alone,
	// whatever else it is about.
	ruleHandedOver routeRule = "handed_over"
	// ruleNone: it matched none, or is not a wake a run takes.
	ruleNone routeRule = "none"
	// ruleRun: set aside behind the run it relates to by the rule, its own
	// conversation free ([Engine.beside]).
	ruleRun routeRule = "run"
	// ALL THAT KEEPS A WAKE ABOUT A RUN'S WORK FROM IT: the seat's mail is held
	// ([Engine.mailHeld]), or the run's record took no more, by why
	// ([refusalRule]).
	rulePaused   routeRule = "paused"
	ruleClosed   routeRule = "record_closed"
	ruleSpent    routeRule = "wakes_spent"
	ruleTooLarge routeRule = "wake_too_large"
	// ruleOtherWhom: or one of the two works for an outsider the other does not
	// ([mayJoinFor]), so it waits for the run ([heldApart]).
	ruleOtherWhom routeRule = "other_whom"
	// What a seat deciding its own intake did with new work ([Engine.intake]):
	// its decisions ([intakeDecision.rule]), none it could make, a wait that ended
	// with the runs it waited on, and one made without asking again
	// ([maxIntakeAsks]). ruleIntakeSameWork is of a run too: written in a
	// conversation its seat gave it ([Engine.giveTo]).
	ruleIntakeNow         routeRule = "intake_now"
	ruleIntakeFinishFirst routeRule = "intake_finish_first"
	ruleIntakeSaveUsage   routeRule = "intake_save_usage"
	ruleIntakeSameWork    routeRule = "intake_same_work"
	ruleIntakeFailed      routeRule = "intake_failed"
	ruleIntakeDue         routeRule = "intake_due"
	ruleIntakeSpent       routeRule = "intake_spent"
	// The run of its turn has no room yet ([Engine.takeRoom]): on the node, or in the
	// quota of its boxes' namespace.
	ruleRoom  routeRule = "room"
	ruleQuota routeRule = "quota"
	// The box its conversation left, sealed to move, could not be restored yet
	// ([Engine.waitForSealed]).
	ruleSealed routeRule = "sealed"
	// It is an email's, and email is off or who wrote can't be told ([Engine.standingEmails]).
	ruleEmail routeRule = "email"
)

// routeRules is the closed set.
var routeRules = []routeRule{ruleConversation, ruleWorkItem, ruleRead, ruleWrote, ruleCommit, ruleLead,
	ruleHandedOver, ruleNone,
	ruleRun, rulePaused, ruleClosed, ruleSpent, ruleTooLarge, ruleOtherWhom,
	ruleIntakeNow, ruleIntakeFinishFirst, ruleIntakeSaveUsage, ruleIntakeSameWork, ruleIntakeFailed, ruleIntakeDue,
	ruleIntakeSpent,
	ruleRoom, ruleQuota, ruleSealed, ruleEmail}

// Valid reports whether r is one of [routeRules].
func (r routeRule) Valid() bool { return slices.Contains(routeRules, r) }

// refusalRule is why a run's record took no more, by the error it answered
// ([runSteers.fileWake]); false for any other error, a store that did not answer.
func refusalRule(err error) (routeRule, bool) {
	switch {
	case errors.Is(err, sandbox.ErrWakeClosed):
		return ruleClosed, true
	case errors.Is(err, sandbox.ErrWakesSpent):
		return ruleSpent, true
	case errors.Is(err, sandbox.ErrWakeTooLarge):
		return ruleTooLarge, true
	}
	return "", false
}

// Why a wake stays on the inbox ([routeOf]), as seat_wake_left_queued says it.
const (
	stayKind      = "kind"       // not a ledgered type, or one answered on its own channel
	stayUnsaid    = "unsaid"     // no comment, and its source states nothing of what happened
	stayBurst     = "burst"      // several messages merged, where a wake states one writer
	stayScheduled = "scheduled"  // a schedule's fire, its own instance
	stayWorked    = "worked"     // the completion ledger records it worked
	stayStarted   = "started"    // it started a run of the seat's, which has it ([startedRun])
	stayOtherWork = "other_work" // about no run's work, nor a lead's message to the seat
	stayOtherWhom = "other_whom" // about the work of a run it may not join ([mayJoinFor])
	stayNoWords   = "no_words"   // carries none of its writer's words to hand over
	stayHeld      = "mail_held"  // the seat, or its company, is paused
	stayMoot      = "moot"       // a state notice whose item asks nothing of the seat any more
)

// wakeOrigin is who one wake is from and what it is about, composed with the
// functions dispatch composes a turn's requester with ([requesterOf],
// [credentialRequesterOf], [workingForIn]) over the one wake; sender is the
// speaker [requesterOf] reads, as the registry resolved them ([speakerOf]).
type wakeOrigin struct {
	requester, login string
	// self is a record whose actor is the seat itself, and engine one the
	// engine wrote as no actor ([recordActor]).
	self, engine bool
	// ownRun is a meet's message another run of the seat itself wrote.
	ownRun       bool
	sender       types.CanonicalIdentity
	workingFor   *types.WorkingFor
	conversation string
	item         *types.WorkItem
	// room is the chat room it was written in, as its conversation's
	// identity begins ([roomOf]), "" for a wake that is no chat message.
	room string
	// commit is the one a failed check ran on, "" for anything else.
	commit string
}

// originOf is ev's [wakeOrigin] as seat handle's turn would read it, but for A VENDOR'S NOTICE THAT NAMES
// NOBODY: that is nobody's to a run, as any account is that the company doesn't know. That it can't be told whose
// words it holds is for the turn it starts ([types.ExternalNotification.SentFor]), and a run that is handed it
// is told that nobody of the company wrote it.
func (e *Engine) originOf(handle string, ev *events.Event) wakeOrigin {
	evs := []*events.Event{ev}
	interactions := e.interactionsOf(evs, handle)
	login, _ := credentialRequesterOf(evs, evs, interactions, handle)
	item, _ := workItemOfEvent(ev)
	sender := speakerOf(interactions, handle)
	self, engine := recordActor(e.Registry(), handle, ev)
	commit := ""
	if what := happeningOf(ev); what != nil {
		commit = what.Commit
	}
	whom := workingForIn(evs, handle)
	if namesNobody(ev) {
		whom = nil
	}
	return wakeOrigin{
		commit:       commit,
		requester:    requesterIdentity(e.Company(), requesterOf(evs, interactions, handle)),
		login:        login,
		self:         self,
		engine:       engine,
		ownRun:       fromOwnRun(handle, ev),
		sender:       sender,
		workingFor:   whom,
		conversation: notify.ConversationIdentityOf(ev),
		item:         item,
		room:         roomOf(ev),
	}
}

// recordActor reports, of ev woken for seat handle, whether its actor is that seat
// (a first-party writer's seat, or a vendor actor the registry resolves to it:
// [notify.SelfAction]), as its own action's outcome is, and whether the engine
// wrote it as no actor ([iam.ActorSystem]), as it writes a meet's message naming no
// seat, and hands a seat its next item or a schedule's fire, whoever that is for. AN
// EMAIL IS NEITHER: no actor of the company wrote it, and its words are the sender's.
func recordActor(registry *notify.Registry, handle string, ev *events.Event) (self, engine bool) {
	if ev.Type == types.WorkPickupType || ev.Type == (types.TaskAssigned{}).EventType() {
		return false, true
	}
	if msg, ok := events.DataAs[*types.MeetMessage](ev); ok && msg != nil {
		return false, msg.From == ""
	}
	n, ok := events.DataAs[*types.ExternalNotification](ev)
	if !ok || n == nil {
		return false, false
	}
	if w := n.Writer; w != nil {
		switch w.Kind {
		case iam.ActorSystem:
			return false, n.NotificationSource != types.EmailSource
		case iam.ActorAgent, iam.ActorHuman:
			return strings.TrimSpace(w.Seat) == handle, false
		}
		return false, false
	}
	return notify.SelfAction(registry, n.NotificationSource, notify.ActorOf(n.Metadata),
		notify.Party{Handle: handle}), false
}

// fromOwnRun reports whether ev is a meet's message another run of handle's
// seat wrote ([types.MeetMessage.FromRunOf]).
func fromOwnRun(handle string, ev *events.Event) bool {
	msg, ok := events.DataAs[*types.MeetMessage](ev)
	return ok && msg != nil && msg.FromRunOf(handle)
}

// roomOf is the chat room ev was written in, namespaced by its transport as
// every conversation identity in it is ([notify.Namespaced]): a direct
// conversation's whole identity, a thread's prefix. "" for no chat message.
func roomOf(ev *events.Event) string {
	n, ok := events.DataAs[*types.ExternalNotification](ev)
	if !ok || n == nil {
		return ""
	}
	return notify.Namespaced(n.Metadata[notify.TransportField], n.Metadata[notify.ChannelField])
}

// routed is one run a wake is for, and the rule that says so.
type routed struct {
	run  sandbox.PendingRun
	rule routeRule
}

// runWork is what one run worked on beside its conversation and its item: the
// records its calls created or wrote ([wroteAbout]), the conversations it read a
// message of ([runSteers.served]), which its turn works as its own, the commits an
// event named that its box made ([Engine.findMaker]), the conversations its
// seat gave it, and those it handed a message of back ([runSteers.given]), the
// events another run of the seat gave it as it ended, and returned, those a run of the
// seat gave back at all ([Engine.addHandedOver]).
type runWork struct {
	wrote           []types.WrittenRecord
	served          []string
	made            []string
	given, gaveBack []string
	handed          []string
	returned        []string
}

// routeOf is the runs of runs wake ev, from o, is for, in their order, or why
// it is for none. EVERY COMMENT ABOUT A RUN'S WORK IS FOR IT, WHOEVER WROTE IT, AND
// EVERY EVENT ITS SOURCE STATES (ADR-3065, [comments], [happened]). What a source
// says nothing of runs as its own turn: the run would be handed words and not
// told what happened. runs is EVERY RUN THE SEAT HAS LISTED, one that
// takes no message now among them, so a comment about that one's work is never
// read as being about none ([aboutRuns]). worked says the completion ledger
// records one of ev's keys worked, and capped that the seat is at its cap. An
// outsider's joins none but their own, and theirs none but them ([mayJoinFor]).
//
// WHAT A RUN GAVE ANOTHER IS THAT RUN'S BEFORE ANY OF IT, whatever it is
// ([takerOf]), and never worked: the keys recorded are those of the run that gave it.
func routeOf(runs []sandbox.PendingRun, ev *events.Event, o wakeOrigin, worked, capped bool,
	work map[string]runWork, lead func(sandbox.PendingRun) bool) ([]routed, string) {

	if at, handed := takerOf(runs, ev, work); handed {
		return []routed{at}, ""
	}
	switch {
	case !relates(ev, o):
		if notify.Scheduled(o.conversation) {
			return nil, stayScheduled
		}
		return nil, stayKind
	// ONE WAKE, ONE WRITER: a wake's header states one writer and their
	// relation ([Engine.stamped]), so a merged burst of several is never
	// filed as one. The inbox holds single deliveries (the dispatcher's merge
	// is its turn's alone); this keeps the header true if one ever is not.
	case burst(ev):
		return nil, stayBurst
	case worked:
		return nil, stayWorked
	case !tells(ev):
		return nil, stayUnsaid
	}
	if out := aboutRuns(runs, ev, o, capped, work, lead); len(out) > 0 {
		return out, ""
	}
	if len(heldApart(runs, ev, o, work)) > 0 {
		return nil, stayOtherWhom
	}
	return nil, stayOtherWork
}

// takerOf is the run of runs that another run of the seat gave ev to as it ended
// ([runWork.handed]), and whether there is one.
func takerOf(runs []sandbox.PendingRun, ev *events.Event, work map[string]runWork) (routed, bool) {
	id := ev.ID.String()
	for _, run := range runs {
		if slices.Contains(work[run.TurnID].handed, id) {
			return routed{run, ruleHandedOver}, true
		}
	}
	return routed{}, false
}

// relates reports whether ev can be about a run's work at all. A TYPE THE LEDGER
// DOES NOT KEY would be claimed and run again; one answered on a channel of its
// own is answered only by its own turn; and a fire is an instance of its
// schedule with its own cap, never a follow-up of the fire running (the answer
// match refuses it too).
func relates(ev *events.Event, o wakeOrigin) bool {
	return inbox.Ledgered(ev.Type) && !slices.Contains(ownChannel, ev.Type) && !notify.Scheduled(o.conversation)
}

// comments reports whether ev's source declares it a comment its actor just
// wrote ([types.ExternalNotification.Comment]).
func comments(ev *events.Event) bool {
	n, ok := events.DataAs[*types.ExternalNotification](ev)
	return ok && n != nil && n.Comment != nil
}

// tells reports whether a run handed ev learns all of what happened from it.
func tells(ev *events.Event) bool { return comments(ev) || happened(ev) }

// happened reports whether ev's source states what happened
// ([types.ExternalNotification.Happened]).
func happened(ev *events.Event) bool { return happeningOf(ev) != nil }

// happeningOf is what ev's source states happened, nil where it states nothing.
func happeningOf(ev *events.Event) *types.NotificationEvent {
	if n, ok := events.DataAs[*types.ExternalNotification](ev); ok && n != nil {
		return n.Happened
	}
	return nil
}

// aboutRuns is the runs of runs that ev, from o, may join ([joins]), whose work it is
// about ([aboutRun]) and which are closest to it ([routed.farther]), in their order:
// WHOSE CONVERSATION IT IS COMES BEFORE WHICH RUN IS OLDER, or a reply written to one
// run would go to another that once wrote there. For a comment about none, it is the
// one a lead's message to the seat is for ([addressesSeat], [leadRun], lead asked of
// that run). NEVER ONE A RUN GAVE BACK: that rule takes a run for the one its writer
// meant, and the run they meant has had it. Matched again, it would join every later
// run in turn.
func aboutRuns(runs []sandbox.PendingRun, ev *events.Event, o wakeOrigin, capped bool,
	work map[string]runWork, lead func(sandbox.PendingRun) bool) []routed {

	var out []routed
	for _, run := range runs {
		at := routed{run, aboutRun(run, o, work[run.TurnID])}
		switch {
		case at.rule == ruleNone || !joins(ev, o, run) ||
			len(out) > 0 && at.farther(capped) > out[0].farther(capped):
			continue
		case len(out) > 0 && at.farther(capped) < out[0].farther(capped):
			out = nil
		}
		out = append(out, at)
	}
	if tellsOwnEnd(ev) {
		return withItemsRuns(out, runs, o)
	}
	if len(out) > 0 || !comments(ev) || !addressesSeat(ev) {
		return out
	}
	if run, ok := leadRun(runs, o); ok && joins(ev, o, run) &&
		!slices.Contains(work[run.TurnID].returned, ev.ID.String()) && lead(run) {
		return []routed{{run, ruleLead}}
	}
	return nil
}

// withItemsRuns is out, and every other run of runs that works on o's item: the end
// of a task is for each run whose task it is, however far, since each should stop.
func withItemsRuns(out []routed, runs []sandbox.PendingRun, o wakeOrigin) []routed {
	for _, run := range runs {
		if sameItem(run.WorkItem, o.item) && !slices.ContainsFunc(out, func(at routed) bool {
			return at.run.TurnID == run.TurnID
		}) {
			out = append(out, routed{run, ruleWorkItem})
		}
	}
	return out
}

// farther is how far at's run is from what it is related to, on a seat at its cap
// or below it: FIRST A RUN THAT CAN TAKE THE MESSAGE NOW, then the closer of two
// ([routeRule.farther]), and a run left to a person last ([leftToPerson]), whose
// question may stay open for days. A run that waits for another goes on only as
// that one leaves, and that may be the very run the message should stop. Any other
// parked run is carried on at once below the cap, in a meet by the mail itself
// ([Engine.mailCarriesOn]) and on its own calls by their return, and at the cap
// only once a slot is free. The answer to a question never gets here
// ([Engine.forParked]).
func (at routed) farther(capped bool) int {
	switch {
	case leftToPerson(at.run):
		return 2*len(routeRules) + at.rule.farther()
	case waitsForRun(at.run) || capped && parkedRun(at.run):
		return len(routeRules) + at.rule.farther()
	}
	return at.rule.farther()
}

// waitsForRun reports whether run waits for another run, FROM ITS ASK ON: its job
// parks within minutes, and what is kept for it until then would be handed over
// only as that other run leaves. One being carried on already waits no more. A
// run's own calls are no such wait: it takes its mail once they have returned.
func waitsForRun(run sandbox.PendingRun) bool {
	return run.WaitsFor != nil && (run.WaitOver == nil || parkedRun(run))
}

// leftToPerson reports whether run works on nothing because of a question to a
// person: it waits for the answer, or has it and waits for its seat to be free,
// which is as long as the seat's other runs work. A run the engine carries on by
// itself, and one being collected, is not.
func leftToPerson(run sandbox.PendingRun) bool {
	return run.WaitsOnPerson() || run.Status == sandbox.StatusAnswered && !run.EngineAnswers()
}

// farther is how far a run is from what r relates it to: its own conversation,
// then a commit its box made, then its item, then what it only read or wrote in,
// and what its seat judged part of its work last, which nothing matched.
func (r routeRule) farther() int {
	switch r {
	case ruleConversation:
		return 0
	case ruleCommit:
		return 1
	case ruleWorkItem:
		return 2
	case ruleIntakeSameWork:
		return 4
	}
	return 3
}

// aboutRun is the closest part of the rule by which o is about run's work, or
// [ruleNone]: its own conversation, a commit its box made, its item, one it read
// a message of or a record it wrote, or a conversation its seat gave it.
func aboutRun(run sandbox.PendingRun, o wakeOrigin, work runWork) routeRule {
	switch {
	case o.conversation != "" && o.conversation == run.ConversationKey:
		return ruleConversation
	case o.commit != "" && slices.Contains(work.made, o.commit):
		return ruleCommit
	case sameItem(run.WorkItem, o.item):
		return ruleWorkItem
	case o.conversation != "" && slices.Contains(work.served, o.conversation):
		return ruleRead
	case wroteAbout(work.wrote, o):
		return ruleWrote
	case o.conversation != "" && slices.Contains(work.given, o.conversation):
		return ruleIntakeSameWork
	}
	return ruleNone
}

// leadRun is the run of runs, every one the seat has listed, a lead's message
// about none of them joins: the one whose conversation is in the chat room it
// was written in, else the only one there is. NEVER A GUESS AMONG SEVERAL: which
// of them the lead meant is then not known, and the message runs as a turn of
// its own. A run whose end is decided reads nothing more, so it is that only one
// where no other is there; but it keeps its ROOM's, or a later message there would
// go before one that waits for it.
func leadRun(runs []sandbox.PendingRun, o wakeOrigin) (sandbox.PendingRun, bool) {
	var here, on []sandbox.PendingRun
	for _, run := range runs {
		if run.Ending == nil {
			on = append(on, run)
		}
		if o.room != "" && (run.ConversationKey == o.room || strings.HasPrefix(run.ConversationKey, o.room+":")) {
			here = append(here, run)
		}
	}
	if len(on) > 0 {
		runs = on
	}
	switch {
	case len(here) == 1:
		return here[0], true
	case len(here) == 0 && len(runs) == 1:
		return runs[0], true
	}
	return sandbox.PendingRun{}, false
}

// addressesSeat reports whether ev is a message put to the seat: a mention, a
// direct message or a question, or an answer owed elsewhere ([obliges]). Never
// a task handed to it with no words, which asks for a turn of its own.
func addressesSeat(ev *events.Event) bool {
	n, ok := events.DataAs[*types.ExternalNotification](ev)
	return ok && n != nil && obliges(ev)
}

// sameItem reports whether a and b name one work item, neither empty.
func sameItem(a, b *types.WorkItem) bool {
	return a != nil && b != nil && a.ID != "" && a.Backend == b.Backend && a.ID == b.ID
}

// burst reports whether ev is a merged notification of several messages
// ([types.ExternalNotification.Messages]).
func burst(ev *events.Event) bool {
	n, ok := events.DataAs[*types.ExternalNotification](ev)
	return ok && n != nil && len(n.Messages) > 0
}

// wroteAbout reports whether o is about a record in wrote, what a run's calls
// created or wrote ([sandbox.BridgeLog.Wrote]): its work item by ref, or its
// conversation, the identity a write records ([types.WrittenRecord]). AN EXACT
// COMPARE, never a likeness the wake's own words could sway (ADR-3065).
func wroteAbout(wrote []types.WrittenRecord, o wakeOrigin) bool {
	var item, conversation types.WrittenRecord
	if o.item != nil {
		item = types.ItemWritten(*o.item)
	}
	if notify.Derived(o.conversation) {
		conversation = types.ConversationWritten(o.conversation)
	}
	return (item.Valid() && slices.Contains(wrote, item)) ||
		(conversation.Valid() && slices.Contains(wrote, conversation))
}

// ownChannel is the wake types answered on a channel of their own ([routeOf]): a
// delegated review, and a meet's start and messages, which are decided before
// routing ([Engine.routeMeet]), never by it.
var ownChannel = []string{types.DelegatedReviewType, types.MeetStartType, types.MeetMessageType}

// as is whom o writes as toward seat's runs ([types.ActingAs]), by identity
// alone, with no directory read.
func (o wakeOrigin) as(seat string) types.ActsAs {
	return types.ActingAs(seat, o.requester, o.login, nil, o.workingFor)
}

// runAs is whom run works for ([types.ActingAs]), read as a wake is: a
// credential by its login, its writes' apps left to the ceiling.
func runAs(run sandbox.PendingRun) types.ActsAs {
	return types.ActingAs(run.AgentHandle, run.Requester, run.RequesterLogin, nil, run.WorkingFor)
}

// ofCompany reports an identity of the company: a seat or a credential, never an
// outsider, nobody or a stranger.
func ofCompany(as types.ActsAs) bool {
	return as.Kind == types.ActsAsSeat || as.Kind == types.ActsAsCredential
}

// somebody reports an identity a run can work for by name: one of the company
// ([ofCompany]), or an outsider by their email thread; never nobody or a stranger.
func somebody(as types.ActsAs) bool { return ofCompany(as) || as.Kind == types.ActsAsOutsider }

// wakeRelation is o's relation to run ([steer.Relation]) by identity alone, the
// first that holds: another run of its seat ([wakeOrigin.ownRun]), WHOMEVER IT
// WROTE FOR, which the wake says beside it ([steer.Wake.WritesFor]); its
// requester ([isRequester]); a lead of the seat by the chart, lead asked only
// then ([Engine.writesAsLead]); outside the company ([wakeOrigin.outside]); else
// a colleague. A write for the requester under another pin ([pinApart]) is its
// writer's as they are, whom it carried left out. NEVER BY A NAME its payload
// carries: a writer is whom the registry resolved them to.
func wakeRelation(run sandbox.PendingRun, o wakeOrigin, lead func(wakeOrigin) bool) steer.Relation {

	if pinApart(run, o) {
		o.workingFor = nil
	}
	switch {
	case o.self:
		return steer.RelationSelf
	case o.engine:
		return steer.RelationEngine
	case o.ownRun:
		return steer.RelationOwnRun
	case isRequester(run, o):
		return steer.RelationRequester
	case lead(o):
		return steer.RelationLead
	case o.outside(run.AgentHandle):
		return steer.RelationOutside
	}
	return steer.RelationColleague
}

// outside reports whether o's writer holds no seat, person or credential of
// the company: no record of its own nor the engine's and no run of the seat's,
// writing as nobody, its actor resolved to no seat, handle or login. BY THE ACTOR
// ALONE: the words' label is their author's ([notify.SalientLabel]), who may be
// a colleague quoted by an account the company does not hold, and it fences the
// words, never this. Nor by whom the words are for: a colleague who speaks in a
// meet for a stranger is a colleague.
func (o wakeOrigin) outside(seat string) bool {
	return !o.self && !o.engine && !o.ownRun && !ofCompany(o.as(seat)) && o.requester == "" && o.login == "" &&
		o.sender.Handle == "" && o.sender.Login == ""
}

// stamped is w as filed for run: its writer's relation to the run
// ([wakeRelation]), whether it was written for the run's requester under
// another pin ([pinApart]), and whom the run works for ([runPrincipal]).
// PROVENANCE, NOT ROUTING: whether a wake joins is [routeOf]'s; this states who
// wrote it, by identity, and nothing in the wake's own words changes it.
func (e *Engine) stamped(w steer.Wake, run sandbox.PendingRun, o wakeOrigin,
	lead func(wakeOrigin) bool) steer.Wake {

	w.Relation = wakeRelation(run, o, lead)
	w.OtherPin = pinApart(run, o)
	w.RunsFor = runPrincipal(e.liveParties(), run)
	return w
}

// runPrincipal is whom run works for as a wake's header names them
// ([runAs]): a run a stranger's turn launched is the stranger's
// ([sandbox.PendingRun.CeilingKind]), whatever it acts as, since its
// ceiling holds no app; never the seat's own work nor a credential's apps.
func runPrincipal(parties notify.Parties, run sandbox.PendingRun) steer.Principal {
	if run.CeilingKind == authz.CeilingStranger {
		return steer.Principal{Kind: types.ActsAsStranger}
	}
	return principalOf(parties, runAs(run))
}

// principalOf is as named as a wake's header names them: a seat by the
// chart's label ([notify.Party.Label]), never a name a payload carried, and a
// credential by its login; each by its identity too ([steer.Principal.ID]), as
// an outsider is by theirs alone.
func principalOf(parties notify.Parties, as types.ActsAs) steer.Principal {
	p := steer.Principal{Kind: as.Kind}
	switch as.Kind {
	case types.ActsAsSeat:
		p.ID, p.Name = as.Seat, as.Seat
		if parties == nil {
			break
		}
		if party, ok := parties.ByHandle(as.Seat); ok && party.Label() != "" {
			p.Name = party.Label()
		}
	case types.ActsAsCredential:
		p.ID, p.Name = as.Login, as.Login
	case types.ActsAsOutsider:
		p.ID = as.Login
	}
	return p
}

// wakeFor is ev as the run's record holds it ([steer.Wake]): its id and keys
// ([deliveryKeys]), its writer as o names them, where it was written (its
// thread's stamped key and its record's position, which a hand-back holds to its
// conversation's mark), the obligation a turn of its own would carry
// ([ReplyFor]), and its words and label as the turn's own ask would read them
// ([turnAskFor]), beside its item's title and the part of it the words were
// written on. False for a wake carrying none of its writer's words. By
// names who wrote the words, with whom they carried beside it: provenance,
// which decides nothing; every authority fact reads whom it writes as
// ([wakeOrigin.as]). What it is to one run is [Engine.stamped]'s.
func (e *Engine) wakeFor(handle string, ev *events.Event, o wakeOrigin) (steer.Wake, bool) {
	return e.composeWake(handle, ev, o, happeningOf(ev), "")
}

// handedWake is [Engine.wakeFor] of ev, which a run of handle's seat gave another
// ([ruleHandedOver]): WHATEVER IT IS, since no turn of its own is to run. The engine
// says here what no source stated ([types.ExternalNotification.Happened]), with the
// words a turn on it would open on ([steer.Wake.Brief]). False for an access review,
// which asks about the work its own turn is shown ([accessreview.Work.Section]), and
// for a wake no turn could be told of.
func (e *Engine) handedWake(handle string, ev *events.Event, o wakeOrigin) (steer.Wake, bool) {
	if tells(ev) {
		return e.wakeFor(handle, ev, o)
	}
	if n, ok := events.DataAs[*types.ExternalNotification](ev); ok && n != nil {
		if n.NotificationSource == accessreview.Source {
			return steer.Wake{}, false
		}
		subject := types.NotificationFact{Label: "Subject", Value: n.Subject}
		if n.SubjectIsLabel {
			subject.Value = ""
		}
		// WHAT NOBODY'S WORDS CAME WITH, its source asks itself, whole.
		brief := ""
		if strings.TrimSpace(salientBody(n)) == "" {
			brief = strings.TrimSpace(n.Body)
		}
		return e.composeWake(handle, ev, o, notify.Happening("A notification reached this seat.", subject), brief)
	}
	quoted, ok := ev.Data.(quotedBriefer)
	if !ok {
		return steer.Wake{}, false
	}
	lead, _, _ := quoted.Quoted()
	return e.composeWake(handle, ev, o, &types.NotificationEvent{Did: handedDid(ev)}, strings.TrimSpace(lead))
}

// handedDid is the engine's sentence on ev, work of the seat's no message brought.
func handedDid(ev *events.Event) string {
	task, ok := events.DataAs[*types.TaskAssigned](ev)
	switch {
	case !ok || task == nil:
		return "The engine handed this seat a work item that is ready for it."
	case task.FollowUp != nil:
		return "A follow-up this seat set for itself came due."
	case task.Schedule != "":
		return "A schedule of this seat came due."
	}
	return "This seat was assigned a task."
}

// composeWake is [Engine.wakeFor] of ev as an event that what tells of, nil for a
// message, with brief, what the engine asks with it.
func (e *Engine) composeWake(handle string, ev *events.Event, o wakeOrigin, what *types.NotificationEvent,
	brief string) (steer.Wake, bool) {

	parties := e.liveParties()
	ask := turnAskFor(e.notifyPrompts(), parties, handle, []*events.Event{ev})
	label, text := ask.Label(), ask.Text()
	switch {
	case what != nil:
		// ITS SUBJECT IS A FACT IT STATES, so only the words it carries are fenced.
		if text = ""; label == nil {
			label = new(provenance.Label)
		} else {
			text = ask[0].Text
		}
	case label == nil:
		return steer.Wake{}, false
	}
	by, kind := o.requester, iam.ActorAgent
	switch {
	case o.login != "":
		by, kind = o.login, iam.ActorOperator
	case o.ownRun:
		// ITS HANDLE NAMES IT TOO, the key the run that called the meet speaks by:
		// the chart's name is the reader's own.
		by = handle
	case o.requester == "":
		// NO SEAT OR CREDENTIAL WROTE IT, so no actor kind is its: an
		// outside writer is no agent, and its relation says who it is.
		kind = ""
	case e.seatIsHuman(o.requester):
		kind = iam.ActorHuman
	}
	name, platform, account := by, "", ""
	switch {
	case o.outside(handle):
		name, platform, account = o.sender.DisplayName, o.sender.Platform, o.sender.ExternalID
	case o.login == "" && o.requester != "":
		name = principalOf(parties, types.ActsAs{Kind: types.ActsAsSeat, Seat: o.requester}).Name
	}
	var writesFor steer.Principal
	if o.workingFor != nil {
		writesFor = principalOf(parties, types.ActingAs(handle, "", "", nil, o.workingFor))
	}
	// WHAT ITS TURN IS HELD TO, THE RUN IS TOLD: a state notice obliges no turn
	// past its item's own (ADR-0162), and a run that read "a task was assigned to
	// you" and did nothing leaves it to a turn of its own. The notice of its own
	// task's end asks for nothing: stopping is the whole answer.
	owes, asks := "", obliges(ev)
	if reply := ReplyFor([]*events.Event{ev}); reply.Awaited() && !tellsOwnEnd(ev) {
		owes = reply.String()
	}
	seen := ""
	if byPosition(ev) && !tellsOwnEnd(ev) {
		seen = notify.TriggerOf(ev)
	}
	// WHAT IT WAS WRITTEN ON IS NOT ITS WRITER'S WORDS, so neither the item's title
	// nor the place joins the text its fence holds. An event states both itself.
	title, on, unplaced := "", "", false
	if n, ok := events.DataAs[*types.ExternalNotification](ev); ok && n != nil && what == nil {
		title, text = ask[0].Lead, ask[0].Text
		if n.Comment != nil {
			on, unplaced = n.Comment.On, n.Comment.Unplaced
		}
	}
	message := ""
	if r, ok := receiptOf(ev); ok {
		message = r.String()
	}
	return steer.Wake{
		ID: ev.ID.String(), Triggers: []string{ev.ID.String()}, Keys: deliveryKeys(ev),
		By: by, ByKind: kind, WorkingFor: notify.WorkingForKey(o.workingFor), Name: nameCut(name),
		Platform: platform, Account: nameCut(account), WritesFor: writesFor,
		Conversation: o.conversation, Partition: notify.KeyOfAll([]*events.Event{ev}), Label: *label,
		OwesAnswer: asks || owes != "", At: ev.Timestamp, Owes: owes, Seen: seen,
		Title: nameCut(title), On: provenance.Shortened(on, provenance.MaxPlaceRunes), Unplaced: unplaced,
		Text: text, Message: message, Happened: what, Brief: brief,
		Emails: executorkeep.EmailOf(o.conversation).With(emailsBrought([]*events.Event{ev})),
	}, true
}

// nameCut is a writer's name or account, or a title, as a wake files it, at most
// [steer.MaxNameRunes] characters: what its header shows, and no more of the
// item's bytes for a name its writer chose.
func nameCut(name string) string { return provenance.Shortened(name, steer.MaxNameRunes) }

// seatIsHuman reports whether the live chart holds handle as a person's seat.
func (e *Engine) seatIsHuman(handle string) bool {
	company := e.Company()
	if handle == "" || company == nil || company.Org == nil {
		return false
	}
	role := company.Org.Role(handle)
	return role != nil && role.IsHuman()
}

// seatRouters is this node's routers, one per busy seat it holds: running is
// each seat's live one, and last the end of each seat's newest, which a router
// started after it waits for, so no two read one seat at once.
type seatRouters struct {
	mu      sync.Mutex
	running map[string]*seatRouter
	last    map[string]<-chan struct{}
	routes  map[string]*seatRoute
	stopped bool
	// asked is each seat's question of its boxes now out, and asking every one's
	// goroutine ([Engine.askMakers]).
	asked  map[string]*boxQuestion
	asking sync.WaitGroup
	// marks is the receipts being written off a read's path ([Engine.tookOver]),
	// waited out as the routers stop.
	marks sync.WaitGroup
	// reads holds a place for each read of an inbox now under way ([seatRoute.lockToRead]).
	reads chan struct{}
}

// readsAtOnce is the places for [routeReadsAtOnce] reads, made by the first who asks.
func (s *seatRouters) readsAtOnce() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reads == nil {
		s.reads = make(chan struct{}, routeReadsAtOnce)
	}
	return s.reads
}

// seatRoute is what a seat's router and its screen of a flowing inbox
// ([Engine.beside]) decide its wakes under: one at a time, each decision once
// per job, so a wake both read is never filed twice.
type seatRoute struct {
	mu   sync.Mutex
	memo *routeMemo
}

func newSeatRoute() *seatRoute { return &seatRoute{memo: newRouteMemo()} }

// lockToRead takes r's lock and one of places, for a read of the seat's inbox, and
// false where ctx ended first. IT WAITS FOR EITHER HOLDING NEITHER: whoever has the
// lock keeps a dispatch of the seat waiting, which a node with every seat to read would
// make as long as all the reads before it, and whoever has a place keeps another seat's
// read waiting, which a dispatch deciding its own mail here would.
func (r *seatRoute) lockToRead(ctx context.Context, places chan struct{}) bool {
	for {
		select {
		case places <- struct{}{}:
		case <-ctx.Done():
			return false
		}
		if r.mu.TryLock() {
			return true
		}
		<-places
		r.mu.Lock()
		select {
		case places <- struct{}{}:
			return true
		default:
			r.mu.Unlock()
		}
	}
}

// seatRoute is handle's, made on first use and let go once no run holds it.
func (e *Engine) seatRoute(handle string) *seatRoute {
	routers := &e.wakeRouters
	routers.mu.Lock()
	defer routers.mu.Unlock()
	if routers.routes == nil {
		routers.routes = map[string]*seatRoute{}
	}
	r := routers.routes[handle]
	if r == nil {
		r = newSeatRoute()
		routers.routes[handle] = r
	}
	return r
}

// seatRouter is one seat's router: its stop, its end, and its nudge, which
// coalesces into one read.
type seatRouter struct {
	cancel context.CancelFunc
	done   chan struct{}
	nudge  chan struct{}
}

// poke asks the router for a read, never blocking.
func (r *seatRouter) poke() {
	select {
	case r.nudge <- struct{}{}:
	default:
	}
}

// seatRunsMoved follows a seat's runs on this node ([sandbox.CoordinatorOptions.Busy]):
// a router while one holds the seat or waits in a meet, none otherwise. READ, NEVER
// PASSED, so calls landing out of order end on the seat's state.
func (e *Engine) seatRunsMoved(handle string) {
	busy := false
	if rt := e.sandbox.Load(); rt != nil {
		held, _ := rt.coordinator.SeatRuns(handle)
		busy = held || rt.coordinator.WaitsInMeet(handle)
	}
	e.followSeat(handle, busy)
}

// followSeat starts handle's router where busy and none runs, and stops the
// one running where not; a router started while the last is still ending waits
// for it, so no two read one seat at once.
func (e *Engine) followSeat(handle string, busy bool) {
	routers := &e.wakeRouters
	routers.mu.Lock()
	defer routers.mu.Unlock()
	r, running := routers.running[handle]
	if !busy {
		delete(routers.routes, handle)
		if out := routers.asked[handle]; out != nil {
			out.stop()
		}
	}
	switch {
	case !busy && running:
		r.cancel()
		delete(routers.running, handle)
	// NO ROUTER WITHOUT A WAY TO READ AND FILE: an engine with no queue or
	// run steers has no inbox to read or record to file on.
	case busy && !running && !routers.stopped && e.backends != nil && e.backends.Queue != nil &&
		e.runSteers != nil:
		ctx, cancel := context.WithCancel(context.Background())
		next := &seatRouter{cancel: cancel, done: make(chan struct{}), nudge: make(chan struct{}, 1)}
		if routers.running == nil {
			routers.running, routers.last = map[string]*seatRouter{}, map[string]<-chan struct{}{}
		}
		prev := routers.last[handle]
		routers.running[handle], routers.last[handle] = next, next.done
		go e.runRouter(ctx, handle, next, prev)
	}
}

// nudgeRouter asks handle's router, where it has one, for a read
// ([Dispatcher.Idle]): mail it skipped while a dispatch ran is read now.
func (e *Engine) nudgeRouter(handle string) {
	e.wakeRouters.mu.Lock()
	r := e.wakeRouters.running[handle]
	e.wakeRouters.mu.Unlock()
	if r != nil {
		r.poke()
	}
}

// nudgeRouters asks every router of this node for a read: what held its seat's
// mail was lifted, or first read ([Engine.mailHeld]).
func (e *Engine) nudgeRouters() {
	e.wakeRouters.mu.Lock()
	defer e.wakeRouters.mu.Unlock()
	for _, r := range e.wakeRouters.running {
		r.poke()
	}
}

// mailHeld reports whether handle's mail waits on its inbox whatever it is
// about (#2897): a person paused the seat, the whole company is held, or this
// node has not read which yet. The run it is on works on with what it was given,
// and the lift nudges the router ([Engine.nudgeRouters]).
func (e *Engine) mailHeld(handle string) bool {
	paused, known := e.pauseOfHandle(handle)
	hold, holdKnown := e.companyHeld()
	return paused || !known || hold != nil || !holdKnown
}

// stopRouters stops every router and waits for each to end; none starts
// after.
func (e *Engine) stopRouters() {
	routers := &e.wakeRouters
	routers.mu.Lock()
	routers.stopped = true
	for _, r := range routers.running {
		r.cancel()
	}
	for _, out := range routers.asked {
		out.stop()
	}
	routers.running, routers.routes = nil, nil
	ends := slices.Collect(maps.Values(routers.last))
	routers.mu.Unlock()
	for _, end := range ends {
		<-end
	}
	routers.asking.Wait()
	routers.marks.Wait()
}

// routerHearBudget bounds a router's withdrawal from its nudges, made as it ends
// on a context of its own.
const routerHearBudget = 5 * time.Second

// runRouter is r's goroutine, until ctx ends: once prev (the seat's router
// before it) has ended, it reads the seat's held inbox at once, then on every
// nudge (a publish to the inbox or its lane, a dispatch of the seat ending)
// and at least every [routeBackstop] ([routeMeetBackstop] while the last read
// listed a run in a meet beside one that holds the seat), sooner after one that
// failed ([routeRetryIn]), one read at a time.
func (e *Engine) runRouter(ctx context.Context, handle string, r *seatRouter, prev <-chan struct{}) {
	defer close(r.done)
	defer r.cancel()
	if prev != nil {
		select {
		case <-prev:
		case <-ctx.Done():
			return
		}
	}
	subject, group, err := seatHold{engine: e}.inboxOf(handle)
	if err != nil {
		log.DebugContext(ctx, "seat_router_not_started", "seat", handle, "error", err.Error())
		return
	}
	q := e.backends.Queue
	if unsub, err := q.Hear(ctx, subject, r.poke); err != nil {
		log.WarnContext(ctx, "seat_router_unnudged", "seat", handle, "subject", subject,
			"error", err.Error(), "detail", "the router reads the seat's inbox at its backstop alone")
	} else {
		defer func() {
			stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), routerHearBudget)
			defer cancel()
			_ = unsub(stop)
		}()
	}
	route := e.seatRoute(handle)
	wait, failing := routeBackstop, 0
	backstop := time.NewTimer(wait)
	defer backstop.Stop()
	var read routeRead
	for {
		// A PASS OVER A LONG INBOX IS ONE READ TO THE BACKSTOP: what a page of it left
		// undecided is tried again as soon as if it had been the last.
		last := read
		if last.further {
			read = e.routeFurther(ctx, handle, subject, group, route)
		} else {
			read = e.routeSeat(ctx, handle, subject, group, route)
		}
		read.failed = read.failed || last.further && last.failed
		if read.next > 0 {
			wait = read.next // an unread listing keeps what the last read decided
		}
		if read.failed {
			if !last.failed || !last.further {
				failing++
			}
			backstop.Reset(routeRetryIn(failing, wait))
		} else {
			if !read.further {
				failing = 0 // A whole pass answered, not its first page alone.
			}
			backstop.Reset(wait)
		}
		if read.further && ctx.Err() == nil {
			continue // Its place among the node's reads is taken anew: a long inbox holds up no other.
		}
		select {
		case <-ctx.Done():
			return
		case <-r.nudge:
			failing = 0 // what it is nudged for has waited for no read yet
		case <-backstop.C:
		}
	}
}

// routeRead is what one read of a seat's held inbox came to.
type routeRead struct {
	// next is how long the router waits for a nudge before the next read
	// ([routeBackstopFor]), zero where the seat's runs were not listed.
	next time.Duration
	// failed is that something didn't answer, so mail it holds may be undecided: the
	// seat's runs, its inbox, what a run worked on, a meet's record, or the record of
	// the run a wake, an answer or a meet's message is for.
	failed bool
	// further is that the inbox goes on past what was read, and a run in a meet may have
	// something there ([Engine.readFurther]): the next read is of that, at once.
	further bool
}

// routeSeat reads handle's held inbox (subject, group) under route's lock, one of
// [routeReadsAtOnce] such reads of this node at most, and has the seat's boxes asked
// what the read left open, waiting for no answer ([Engine.askMakers]). Nothing is read
// before its place is there, so what the inbox holds is weighed against the runs of now.
func (e *Engine) routeSeat(ctx context.Context, handle, subject, group string, route *seatRoute) routeRead {
	return e.routePage(ctx, handle, subject, group, route, false)
}

// routeFurther is [Engine.routeSeat] for the next of what lies past the oldest letters
// ([Engine.readFurther]).
func (e *Engine) routeFurther(ctx context.Context, handle, subject, group string, route *seatRoute) routeRead {
	return e.routePage(ctx, handle, subject, group, route, true)
}

// routePage is [Engine.routeSeat], or where further [Engine.routeFurther].
func (e *Engine) routePage(ctx context.Context, handle, subject, group string, route *seatRoute,
	further bool) routeRead {

	places := e.wakeRouters.readsAtOnce()
	if !route.lockToRead(ctx, places) {
		return routeRead{}
	}
	leave := sync.OnceFunc(func() { <-places })
	read, asks := e.readSeat(ctx, handle, subject, group, route.memo, further, leave)
	leave()
	route.mu.Unlock()
	if len(asks) > 0 {
		e.askMakers(ctx, handle, route, asks)
	}
	return read
}

// readSeat is one read of handle's held inbox (subject, group): every wake
// [routeOf] gives a run holding the seat is filed for its job, each decided
// once per job (memo keeps which, by job and wake id), but an event that waits
// on what the seat's boxes are still to be asked, which it returns.
// NOTHING WHILE A DISPATCH OF THE SEAT RUNS here: the turn that launched the
// run may not have recorded its own triggers worked yet ([Dispatcher.Idle]
// nudges after). NOR WITHOUT EACH RUN'S WRITTEN SET ([Engine.workOf]): a
// wake is decided once per job, so one decided without it is never weighed
// with it. It calls inboxRead once it has read the inbox: what is left to decide is
// no read another seat's should wait for. further is a read of what lies past the
// oldest letters alone ([Engine.readFurther]).
func (e *Engine) readSeat(ctx context.Context, handle, subject, group string, memo *routeMemo,
	further bool, inboxRead func()) (routeRead, boxAsks) {

	if e.dispatch != nil && e.dispatch.Running(handle) {
		return routeRead{}, nil
	}
	memo.waiting = e.waitingMeets(handle)
	listed, err := e.runSteers.store.ListActiveForSeat(ctx, handle)
	if err != nil {
		log.DebugContext(ctx, "seat_router_runs_unread", "seat", handle, "error", err.Error())
		return routeRead{failed: true}, nil
	}
	read := routeRead{next: routeBackstopFor(listed)}
	if further {
		read.further, read.failed = e.readFurther(ctx, handle, subject, group, memo, listed, inboxRead)
		return read, nil
	}
	asks, full, ok := e.routeRuns(ctx, handle, subject, group, memo, listed, inboxRead)
	read.failed, read.further = !ok, full && slices.ContainsFunc(listed, inAMeet)
	return read, asks
}

// inAMeet reports whether run is in a meet, at work or parked. NOT ONE WHOSE END IS DECIDED, though its
// record names its meets until it goes: it reads nothing there any more.
func inAMeet(run sandbox.PendingRun) bool {
	return run.Ending == nil && (len(run.Meets) > 0 || waitsInMeet(run))
}

// furtherRead is how far past a full inbox's oldest letters a router has decided what its
// seat's runs in meets have there ([Engine.readFurther]).
type furtherRead struct {
	// runs is the runs in meets, and whether their jobs have room, that it was decided for.
	runs string
	// place is where the next pass begins, and on where this one reads next: further, once it has
	// gone past a page with a letter that couldn't be decided.
	place, on queue.MailPlace
	// since is when a pass last began at the front, and more that this one is not at the end yet.
	since time.Time
	more  bool
	// left is what the pages of this pass left undecided, as [routeMemo.waiting] has it.
	left []string
}

// readFurther reads the next [routeReadLimit] letters from the place kept for it, for the runs of
// listed in a meet alone: its messages, and mail for one parked there. That run may be what all
// mail aside waits for, so nothing else would bring them nearer. A letter that couldn't be decided
// ends no pass, or one damaged for good would hide what lies behind it, but the place stays before
// its page. A letter handed back after its page was read lies behind the place, and nobody fetches
// it, so FROM THE FRONT AGAIN every [routeBackstop], but never in the middle of a pass, which might
// then not end; and at once where the runs in meets or the room for their jobs changed, or where a
// meet's messages were handed back, or a later one would be read before them.
// further is that there is more, failed that something didn't answer, on a page before it too.
func (e *Engine) readFurther(ctx context.Context, handle, subject, group string, memo *routeMemo,
	listed []sandbox.PendingRun, inboxRead func()) (further, failed bool) {

	beside := e.startsBeside(handle)
	runs := strconv.FormatBool(beside)
	for _, run := range listed {
		if inAMeet(run) {
			runs += " " + run.LaunchID + "/" + run.Status
		}
	}
	held := func() bool {
		v, ok := meetHeld(e.conditionsFor(nil)(handle))
		return e.mailHeld(handle) || ok && v.act == meetUndecided
	}
	at := &memo.further
	passing := at.more
	at.more = false
	if !slices.ContainsFunc(listed, inAMeet) || held() {
		inboxRead()
		return false, false
	}
	if now := e.now(); memo.meetsBack.Swap(false) || at.runs != runs || !passing && now.Sub(at.since) >= routeBackstop {
		*at, passing = furtherRead{runs: runs, since: now}, false
	}
	if !passing {
		at.on, at.left = at.place, nil
	}
	// BEHIND WHAT THE PAGES BEFORE THIS ONE LEFT UNDECIDED, the oldest letters' among them.
	memo.waiting = slices.Concat(memo.waiting, memo.oldest, at.left)
	before := len(memo.waiting)
	mail, next, err := e.backends.Queue.BacklogFrom(ctx, subject, group, at.on, routeReadLimit)
	inboxRead()
	undecoded, read := memo.undecoded(ctx, handle, err)
	if !read {
		return false, true
	}
	_, ok := e.routeForMeets(ctx, handle, listed, mail, memo)
	at.left = append(at.left, memo.waiting[before:]...)
	if held() {
		return false, !ok
	}
	if ok && at.place == at.on {
		at.place = next
	}
	at.on, at.more = next, len(mail)+undecoded == routeReadLimit
	// Not this page's word alone: what cuts a pass short forgets what its pages came to.
	return at.more, !ok || at.place != at.on
}

// routeForMeets decides what of mail is for the runs of listed in a meet: its messages, and below
// the seat's cap what carries on one parked there. rest is the mail but the meets' messages.
func (e *Engine) routeForMeets(ctx context.Context, handle string, listed []sandbox.PendingRun,
	mail []*events.Event, memo *routeMemo) (rest []*events.Event, ok bool) {

	// A MEET'S MESSAGE IS DECIDED HERE whatever runs take wakes, on the whole
	// listing: it never waits on the held inbox (meetroute.go).
	rest, ok = e.routeMeets(ctx, handle, listed, mail, memo)
	if slices.ContainsFunc(listed, waitsInMeet) && e.startsBeside(handle) {
		ok = e.carryParked(ctx, handle, listed, rest, memo) && ok
	}
	return rest, ok
}

// holdsSeat reports whether any of runs holds its seat ([sandbox.Holding]).
func holdsSeat(runs []sandbox.PendingRun) bool {
	return slices.ContainsFunc(runs, func(run sandbox.PendingRun) bool {
		return slices.Contains(sandbox.Holding, run.Status)
	})
}

// routeBackstopFor is [routeMeetBackstop] where a run holds the seat and any of runs,
// parked rows included, is in a meet, else [routeBackstop]: no wait call of a run that is
// parked there is counting its minutes. Nor is one of a run whose end is decided ([inAMeet]).
func routeBackstopFor(runs []sandbox.PendingRun) time.Duration {
	if holdsSeat(runs) && slices.ContainsFunc(runs, func(run sandbox.PendingRun) bool {
		return run.Ending == nil && len(run.Meets) > 0
	}) {
		return routeMeetBackstop
	}
	return routeBackstop
}

// routeRuns is [Engine.readSeat]'s read of the inbox for listed, the seat's
// active listing; full where it holds as much as one read takes, and ok false where it
// failed ([routeRead]).
//
// WHERE NO RUN HOLDS THE SEAT, ITS INBOX IS THE DISPATCHER'S, and what carries on a run
// parked in a meet is all that is decided here ([Engine.carryParked], and in routeMeets):
// the inbox takes no new mail while more waits aside than it keeps ([queue.MaxAside]), and
// what waits may be waiting for that very run.
func (e *Engine) routeRuns(ctx context.Context, handle, subject, group string, memo *routeMemo,
	listed []sandbox.PendingRun, inboxRead func()) (asks boxAsks, full, ok bool) {

	memo.prune(listed)
	held := holdsSeat(listed)
	if !held && !slices.ContainsFunc(listed, waitsInMeet) {
		inboxRead()
		return nil, false, true
	}
	mail, err := e.backends.Queue.Backlog(ctx, subject, group, routeReadLimit)
	inboxRead()
	undecoded, read := memo.undecoded(ctx, handle, err)
	if !read {
		return nil, false, false
	}
	full = len(mail)+undecoded == routeReadLimit
	before := len(memo.waiting)
	mail, ok = e.routeForMeets(ctx, handle, listed, mail, memo)
	memo.oldest = slices.Clone(memo.waiting[before:])
	if !held {
		return nil, full, ok
	}
	mail = slices.DeleteFunc(mail, func(ev *events.Event) bool {
		return ev == nil || !slices.ContainsFunc(listed, func(run sandbox.PendingRun) bool {
			return run.LaunchID != "" && !memo.done(run.LaunchID, ev.ID.String())
		})
	})
	if len(mail) == 0 {
		return nil, full, ok
	}
	work, read := e.workOf(ctx, handle, listed)
	if !read {
		return nil, full, false
	}
	if err := e.addHandedOver(ctx, handle, listed, mail, work); err != nil {
		log.DebugContext(ctx, "seat_router_given_back_unread", "seat", handle, "error", err.Error())
		return nil, full, false
	}
	memo.addGiven(work)
	worked := e.workedOf(ctx, handle, mail)
	// BELOW ITS CAP THE SEAT'S DISPATCHER READS THE SAME INBOX, so both rank the
	// seat's runs alike, whichever reads a wake first.
	capped := !e.startsBeside(handle)
	asks = boxAsks{}
	for _, ev := range mail {
		if e.findMaker(handle, listed, ev, startedOne(listed, ev) || workedOn(ev, worked), capped, memo, work, asks) {
			continue
		}
		answered, parked, owed := e.routeWake(ctx, handle, listed, ev, worked, capped, memo, work)
		ok = ok && answered && !owed
		if parked && capped {
			// AT THE CAP what a parked run is to get waits for a slot too, hours
			// perhaps: its writer is told, as for any other mail. Below it the
			// dispatcher sets the wake aside for the run, and says so.
			e.tellWaiting(ctx, handle, ev, ev.ID.String(), e.writesAsPerson(e.originOf(handle, ev), handle))
		}
	}
	return asks, full, ok
}

// carryParked carries the seat's runs parked in a meet on with what of mail, the seat's
// inbox as read, is for them ([Engine.mailCarriesOn]), below the seat's cap: at it, none
// would get a slot. The mail stays on the inbox for the job that opens, or the dispatcher.
// Not mail that a run at work holds already, was worked, or answers another run's question;
// nor while the seat's mail is held. It answers false where a record did not.
func (e *Engine) carryParked(ctx context.Context, handle string, listed []sandbox.PendingRun,
	mail []*events.Event, memo *routeMemo) bool {

	if len(mail) == 0 || e.mailHeld(handle) {
		return true
	}
	worked := e.workedOf(ctx, handle, mail)
	mail = slices.DeleteFunc(slices.Clone(mail), func(ev *events.Event) bool {
		return ev == nil || workedOn(ev, worked) || startedOne(listed, ev) ||
			e.forParked(ctx, handle, listed, ev) ||
			slices.ContainsFunc(listed, func(run sandbox.PendingRun) bool {
				return !waitsInMeet(run) && memo.keeps(run, ev.ID.String())
			})
	})
	if len(mail) == 0 {
		return true
	}
	work, read := e.workOf(ctx, handle, listed)
	if !read {
		return false
	}
	if err := e.addHandedOver(ctx, handle, listed, mail, work); err != nil {
		log.DebugContext(ctx, "seat_router_given_back_unread", "seat", handle, "error", err.Error())
		return false
	}
	memo.addGiven(work)
	answered := true
	for _, ev := range mail {
		evs := []*events.Event{ev}
		_, _, err := e.mailCarriesOn(ctx, handle, listed, conversationIdentityOf(evs), evs, work)
		answered = answered && err == nil
	}
	return answered
}

// workedOn reports whether worked, the completion ledger's answer, has a key of
// ev's.
func workedOn(ev *events.Event, worked map[string]bool) bool {
	return slices.ContainsFunc(deliveryKeys(ev), func(key string) bool { return worked[key] })
}

// workOf is what each of runs worked on beside its conversation and its item, by
// turn: its turn's log ([sandbox.PendingStore.TurnLog], [sandbox.BridgeLog.Wrote])
// and what its record says it read and was given; false where a log could not be
// read, which leaves the read undecided for the next.
func (e *Engine) workOf(ctx context.Context, handle string, runs []sandbox.PendingRun) (map[string]runWork, bool) {
	work := make(map[string]runWork, len(runs))
	for _, run := range runs {
		turnLog, err := e.runSteers.store.TurnLog(ctx, run)
		if err != nil {
			log.DebugContext(ctx, "seat_router_log_unread", "seat", handle, "turn_id", run.TurnID,
				"error", err.Error())
			return nil, false
		}
		on := runWork{wrote: turnLog.Wrote, served: e.runSteers.served(ctx, run)}
		on.given, on.gaveBack = e.runSteers.given(run)
		work[run.TurnID] = on
	}
	return work, true
}

// workedOf is which of mail's keys the completion ledger records worked, in
// one read; nil where there is no ledger or it could not be read (it fails
// open, as the dispatcher's read does).
func (e *Engine) workedOf(ctx context.Context, handle string, mail []*events.Event) map[string]bool {
	if e.runSteers.completions == nil {
		return nil
	}
	var keys []string
	for _, ev := range mail {
		keys = append(keys, deliveryKeys(ev)...)
	}
	if len(keys) == 0 {
		return nil
	}
	return e.runSteers.completions.Worked(ctx, handle, keys)
}

// answeredHeld offers ev, a delivery of the seat's held inbox, as the answer to
// the question a run of the seat asked and put while held (ADR-0213), before
// any routing: filed as a wake, the run would read the reply while its question
// stayed open. Recorded, the delivery is the run's, recorded worked under its
// turn so it runs no turn of its own once the seat is free. Taken too, and owed,
// where the record could not be read or written: the reply is the question's still,
// so it is filed on no run and the next read offers it again, as often as
// [sandbox.MaxAnswerAttempts] lets one be. One the run may not take is left to
// routing.
func (e *Engine) answeredHeld(ctx context.Context, handle string, runs []sandbox.PendingRun,
	ev *events.Event) (taken, owed bool) {

	var held []sandbox.PendingRun
	for _, run := range runs {
		if run.AwaitsHeldAnswer(run.LaunchID) {
			held = append(held, run)
		}
	}
	rt := e.sandbox.Load()
	if len(held) == 0 || rt == nil || e.runSteers.completions == nil {
		return false, false
	}
	evs := []*events.Event{ev}
	conv := sandbox.ConversationRef{Identity: conversationIdentityOf(evs), Partition: partitionKeyOf(evs)}
	if !notify.Derived(conv.Identity) {
		return false, false
	}
	reply := replyOf(e.notifyPrompts(), e.liveParties(), handle, conv, evs)
	run, ok, err := reply.Best(ctx, held, e.Audience())
	if err != nil {
		log.WarnContext(ctx, "seat_held_answer_undecided", "seat", handle, "turn_id", run.TurnID,
			"error", err.Error(), "detail", "whom the question a held run asked is for could not be told, so "+
				"neither could whether this delivery answers it; the next read of the seat's inbox offers it again")
		return true, true
	}
	if !ok {
		return false, false
	}
	disposition, err := rt.coordinator.AnswerHeldReply(ctx, handle, reply)
	if disposition != sandbox.AnswerConsumed {
		if err != nil {
			log.WarnContext(ctx, "seat_held_answer_unrecorded", "seat", handle, "turn_id", run.TurnID,
				"disposition", disposition.String(), "error", err.Error(), "detail", "the reply to the "+
					"question a held run asked was not recorded; deferred, the next read of the seat's "+
					"inbox offers it again")
		}
		owed = disposition == sandbox.AnswerDeferred
		return owed, owed
	}
	at := e.runSteers.now().UTC()
	for _, key := range deliveryKeys(ev) {
		if err := e.runSteers.completions.Record(ctx, handle, key, run.TurnID, at); err != nil {
			log.WarnContext(ctx, "seat_held_answer_unclaimed", "seat", handle, "turn_id", run.TurnID,
				"error", err.Error(), "detail", "the answer was recorded and its delivery was not "+
					"recorded worked: once the seat is free it is spent as the answer it is")
			break
		}
	}
	return true, false
}

// forParked reports whether ev is the answer to the question one of runs is parked
// on, by the rule that matches one ([sandbox.Reply.Best]): no other run is handed
// it, however it relates to it, and the parked run gets it once the seat is free.
// One it can't tell of is left like an answer, to be decided then.
func (e *Engine) forParked(ctx context.Context, handle string, runs []sandbox.PendingRun, ev *events.Event) bool {
	parked := slices.DeleteFunc(slices.Clone(runs), func(run sandbox.PendingRun) bool {
		return !run.WaitsOn(run.LaunchID)
	})
	evs := []*events.Event{ev}
	conv := sandbox.ConversationRef{Identity: conversationIdentityOf(evs), Partition: partitionKeyOf(evs)}
	if len(parked) == 0 || !notify.Derived(conv.Identity) {
		return false
	}
	_, answers, err := replyOf(e.notifyPrompts(), e.liveParties(), handle, conv, evs).Best(ctx, parked, e.Audience())
	return answers || err != nil
}

// routeWake files ev on the first of the runs it is for ([routeOf]) whose record
// takes it, or leaves it on the inbox, and records each decision for its job in
// memo; runs is every run the seat has listed, capped whether they fill its cap,
// and work what each worked on, by turn. A run it is for that takes no message
// now decides nothing: its next job is asked again, and where the conversation is
// that run's own, no other is asked meanwhile. While the seat's mail is held nothing is filed or decided: the
// next read after the lift is. answered is false where the ledger or the run's
// record did not answer, so the caller must see ev read again; parked says ev is
// left for a run that holds no slot of the seat ([parkedRun]); owed that it answers a
// held run's question whose record did not take it, so the next read offers it again.
func (e *Engine) routeWake(ctx context.Context, handle string, runs []sandbox.PendingRun, ev *events.Event,
	worked map[string]bool, capped bool, memo *routeMemo, work map[string]runWork) (answered, parked, owed bool) {

	held := e.mailHeld(handle)
	started := startedOne(runs, ev)
	if !held && !started {
		if taken, owed := e.answeredHeld(ctx, handle, runs, ev); taken {
			return true, false, owed
		}
	}
	id := ev.ID.String()
	o := e.originOf(handle, ev)
	_, handed := takerOf(runs, ev, work)
	compose, isWorked := e.wakeFor, workedOn(ev, worked) && !handed
	if handed {
		compose = e.handedWake
	}
	to, why := routeOf(runs, ev, o, isWorked, capped, work,
		func(run sandbox.PendingRun) bool { return e.writesAsLead(ctx, handle, run, o) })
	if started && !handed {
		to, why = nil, stayStarted
	}
	var wake steer.Wake
	if len(to) > 0 {
		var ok bool
		if wake, ok = compose(handle, ev, o); !ok {
			to, why = nil, stayNoWords
		}
	}
	if held {
		if len(to) > 0 && memo.hold(to[0].run.LaunchID, id) {
			e.noteRouted(ctx, handle, to[0].run, id, routeLeftQueued, rulePaused, stayHeld, nil)
		}
		e.tellHeld(ctx, handle, ev, !isWorked && !started && e.writesAsPerson(o, handle))
		return true, false, false
	}
	if len(to) == 0 {
		e.leaveQueued(ctx, handle, runs, ev, o, why, capped, memo)
		return true, false, false
	}
	if tellsOwnEnd(ev) && !handed {
		return e.tellEnd(ctx, handle, runs, to, ev, wake, o, capped, memo), false, false
	}
	// ONE MESSAGE, ONE RUN, by the runs' own records, which a restart or a
	// move of the seat does not forget, and memo for one filed since they were
	// read. A run being collected holds what it read before the ledger says so.
	// One a run handed back is no run's, and another it is for may be given it. ONE A
	// RUN GAVE ANOTHER AS IT ENDED IS THAT ONE'S while the giver's record stands: passed
	// over now, it would wait aside for the run it is for, which nobody would tell of it.
	if !handed && slices.ContainsFunc(runs, func(run sandbox.PendingRun) bool { return memo.keeps(run, id) }) {
		return true, false, false
	}
	if e.forParked(ctx, handle, runs, ev) {
		return true, true, false
	}
	if to[0].rule == ruleConversation && slices.ContainsFunc(to, func(at routed) bool { return !takesNow(at.run) }) {
		return true, parkedRun(to[0].run), false
	}
	refused, waits := false, false
	for _, at := range to {
		run := at.run
		switch {
		case run.HoldsWake(id):
			continue // It handed the message back, or has what another run gave it.
		case !takesNow(run):
			waits = true
			continue
		case memo.answered(run.LaunchID, id):
			continue
		case e.moot(ctx, handle, ev):
			// LEFT TO DISPATCH, which drops it: a run told now of an item handed on
			// since would act on one that is not the seat's.
			e.leaveQueued(ctx, handle, runs, ev, o, stayMoot, capped, memo)
			return true, false, false
		}
		joined, answered := e.joinRun(ctx, handle, at, id, wake, o, memo)
		if !answered || joined {
			return answered, false, false
		}
		refused = true
	}
	if refused && !waits {
		e.explainWait(ctx, handle, ev, id, e.writesAsPerson(o, handle), takesNoMoreLine, e.waitsTold.tell)
	}
	return true, waits && !refused && parkedRun(to[0].run), false
}

// tellEnd files ev, the notice that a task is over for the seat, on EVERY run of to that
// takes a message now and holds it not yet: it wants no answer, so no two runs give one,
// and each works on what is over. NONE IS WAITED FOR: a run that takes none now is told as
// it is carried on ([Engine.taskLeftFor]). Nor is one told whose work began with the end or
// after it ([takenUpAt]), as that reads it: it took the task up as it was then; nor the run
// whose turn made it ([endedIn]). It answers false where a record did not.
func (e *Engine) tellEnd(ctx context.Context, handle string, runs []sandbox.PendingRun, to []routed,
	ev *events.Event, wake steer.Wake, o wakeOrigin, capped bool, memo *routeMemo) (answered bool) {

	id := ev.ID.String()
	to = slices.DeleteFunc(slices.Clone(to), func(at routed) bool {
		return !takesNow(at.run) || at.run.TurnID == endedIn(ev) || at.run.HoldsWake(id) ||
			memo.answered(at.run.LaunchID, id) ||
			!ev.Timestamp.IsZero() && !ev.Timestamp.After(takenUpAt(at.run))
	})
	if len(to) == 0 {
		return true
	}
	if e.endTakenBack(ctx, handle, ev) {
		e.leaveQueued(ctx, handle, runs, ev, o, stayMoot, capped, memo)
		return true
	}
	answered = true
	for _, at := range to {
		_, ok := e.joinRun(ctx, handle, at, id, wake, o, memo)
		answered = answered && ok
	}
	return answered
}

// parkedRun reports whether run is parked, on a person, another run or a meet, or
// answered and not yet carried on. One being collected, or wrapping up after its
// turn, is back or gone within minutes.
func parkedRun(run sandbox.PendingRun) bool {
	return slices.Contains(sandbox.Awaiting, run.Status) || run.Status == sandbox.StatusAnswered
}

// takesNow reports whether run's record takes a message for its job now.
func takesNow(run sandbox.PendingRun) bool { return run.LaunchID != "" && run.TakesItems() }

// joinRun files wake id, from o, on at's run for its job, marked in memo where the
// record took or refused it: joined says it took it, and answered is false where
// the ledger or the record did not answer, which decides nothing.
func (e *Engine) joinRun(ctx context.Context, handle string, at routed, id string, wake steer.Wake,
	o wakeOrigin, memo *routeMemo) (joined, answered bool) {

	run := at.run
	var err error
	if wake.Earlier, err = e.runSteers.earlierRuns(ctx, handle, id); err != nil {
		log.WarnContext(ctx, "seat_wake_not_filed", "seat", handle, "turn_id", run.TurnID, "wake_id", id,
			"error", err.Error(), "detail", "the completion ledger could not be read for an earlier run "+
				"of the message; the next read files the wake again")
		return false, false
	}
	wake = e.stamped(wake, run, o, func(as wakeOrigin) bool { return e.writesAsLead(ctx, handle, run, as) })
	wake.Given, wake.HandedOver = at.rule == ruleIntakeSameWork, at.rule == ruleHandedOver
	err = e.runSteers.fileWake(ctx, run.TurnID, run.LaunchID, wake)
	rule, refused := refusalRule(err)
	switch {
	case err == nil:
		memo.file(run.LaunchID, id)
		e.noteRouted(ctx, handle, run, id, routeJoined, at.rule, "", nil)
		return true, true
	case refused:
		// NEVER AGAIN FOR THIS JOB: the record said no.
		memo.refuse(run.LaunchID, id)
		e.noteRouted(ctx, handle, run, id, routeRefused, rule, string(rule), err)
		return false, true
	}
	// THE STORE DID NOT ANSWER: undecided, so the next read asks again.
	log.WarnContext(ctx, "seat_wake_not_filed", "seat", handle, "turn_id", run.TurnID,
		"wake_id", id, "error", err.Error(),
		"detail", "the run's record could not be reached; the next read files the wake again")
	return false, false
}

// leaveQueued decides ev, from o, for a turn of its own for every job of runs
// that had not, counted and said once for them all as why, and, at the seat's
// cap, its writer told it runs after the running work ([Engine.tellWaiting]); one
// worked already, in work or moot runs nothing. BELOW THE CAP THE DISPATCHER DECIDES
// whether it waits at all, and tells.
func (e *Engine) leaveQueued(ctx context.Context, handle string, runs []sandbox.PendingRun, ev *events.Event,
	o wakeOrigin, why string, capped bool, memo *routeMemo) {

	id, news := ev.ID.String(), false
	for _, run := range runs {
		if run.LaunchID != "" && !memo.done(run.LaunchID, id) {
			memo.mark(run.LaunchID, id)
			news = true
		}
	}
	if !news {
		return
	}
	rule := ruleNone
	if why == stayOtherWhom {
		rule = ruleOtherWhom
	}
	e.noteRouted(ctx, handle, sandbox.PendingRun{}, id, routeLeftQueued, rule, why, nil)
	if capped && why != stayWorked && why != stayStarted && why != stayMoot {
		e.tellWaiting(ctx, handle, ev, id, e.writesAsPerson(o, handle))
	}
}

// noteRouted counts and says one decision of a router
// ([metrics.SeatWakesRouted]), as steer_note_filed says a note's filing.
func (e *Engine) noteRouted(ctx context.Context, handle string, run sandbox.PendingRun, wakeID string,
	outcome routeOutcome, rule routeRule, why string, err error) {

	e.metrics.Add(metrics.SeatWakesRouted, 1, metrics.Attrs{"outcome": string(outcome), "rule": string(rule)})
	switch outcome {
	case routeJoined:
		log.InfoContext(ctx, "seat_wake_joined", "seat", handle, "turn_id", run.TurnID, "job", run.LaunchID,
			"wake_id", wakeID, "rule", string(rule))
	case routeRefused:
		log.InfoContext(ctx, "seat_wake_left_queued", "seat", handle, "turn_id", run.TurnID,
			"job", run.LaunchID, "wake_id", wakeID, "rule", string(rule), "reason", why, "error", err.Error(),
			"detail", "the run's record took no more for this job; another run about the same work takes "+
				"the wake, or this one's next job, else it runs as a turn of its own")
	default:
		log.DebugContext(ctx, "seat_wake_left_queued", "seat", handle, "wake_id", wakeID, "reason", why)
	}
}

// writesAsLead reports whether o writes as a lead of seat handle for run: the
// chart's answer ([ChartAuthority.Leads]), as `steer_turn` decides it, for
// whom o writes as ([wakeOrigin.as]) where that is a seat and o carries no
// login. A chart that cannot tell, a writer that is nobody or a stranger, and
// a write for the run's requester under another pin ([pinApart]) is no.
func (e *Engine) writesAsLead(ctx context.Context, handle string, run sandbox.PendingRun, o wakeOrigin) bool {
	writes := o.as(handle)
	if o.login != "" || writes.Kind != types.ActsAsSeat || pinApart(run, o) {
		return false
	}
	return e.leadsSeat(ctx, writes.Seat, handle)
}

// leadsSeat reports whether the seat lead leads handle's on the chart; false
// where that cannot be read.
func (e *Engine) leadsSeat(ctx context.Context, lead, handle string) bool {
	leads, err := ChartAuthorityOf(e).Leads(ctx, lead, handle)
	return err == nil && leads
}

// writesAsPerson reports whether o writes as a person toward seat's runs,
// read from whom it writes as ([wakeOrigin.as]): a human seat writing for
// nobody else, carrying no login.
func (e *Engine) writesAsPerson(o wakeOrigin, seat string) bool {
	writes := o.as(seat)
	return o.login == "" && o.workingFor == nil && writes.Kind == types.ActsAsSeat && e.seatIsHuman(writes.Seat)
}

// isRequester reports whether o writes as run's requester, both read in one
// order ([types.ActingAs]), under the run's pin ([pinApart]); never where
// either is nobody or a stranger.
func isRequester(run sandbox.PendingRun, o wakeOrigin) bool {
	writes := o.as(run.AgentHandle)
	return somebody(writes) && writes.Same(runAs(run)) && !pinApart(run, o)
}

// pinApart reports whether o is a write for the seat run works for under
// another pin than the run's ([types.SamePin]), whatever login either carried.
// ONE PIN, ONE REQUESTER (ADR-0109): it is another writer's, never the
// requester's nor a lead's. A person's own message carries no carrier, and at
// most what they hold now, so it is never apart.
func pinApart(run sandbox.PendingRun, o wakeOrigin) bool {
	writes, runs := o.as(run.AgentHandle), runAs(run)
	return o.workingFor != nil && writes.Kind == types.ActsAsSeat && runs.Kind == types.ActsAsSeat &&
		writes.Seat == runs.Seat && !types.SamePin(writes.Within, runs.Within)
}

// routeMemo is what a router remembers across reads, by job: the wakes decided
// for it, those of them its record took, those it refused, and those a held inbox
// kept from it, counted once ([Engine.mailHeld]).
type routeMemo struct {
	decided, filed, refused, held map[string]map[string]bool
	// boxes is what each run's box said of a commit a wake names, by commit and
	// turn ([Engine.askMakers]).
	boxes map[string]map[string]boxAnswer
	// given is the turns of the runs the seat gave a conversation to, by
	// conversation, the one that has it last ([routeMemo.give]).
	given map[string][]string
	// again is the turns of the runs another run gave its work to, whose jobs decide
	// every message once more ([Engine.gaveOver]).
	again map[string]bool
	// further is how far past the inbox's oldest letters was read ([Engine.readFurther]).
	further furtherRead
	// waiting is what later messages wait behind in the read under way: the meets whose messages
	// waited aside as it began, one handed back since being missing from what it read, and what was
	// left undecided before ([Engine.routeMeets]). oldest is what the last read of the oldest
	// letters left so.
	waiting, oldest []string
	// meetsBack is that a meet's messages were handed back since the last pass over the inbox
	// began ([seatHold.Readmit]): they may lie behind its place ([furtherRead]).
	meetsBack atomic.Bool
	// garbled is the last letter logged as one that doesn't decode, by mailbox.
	garbled map[string]uint64
}

func newRouteMemo() *routeMemo {
	return &routeMemo{decided: map[string]map[string]bool{}, filed: map[string]map[string]bool{},
		refused: map[string]map[string]bool{}, held: map[string]map[string]bool{},
		boxes: map[string]map[string]boxAnswer{}, given: map[string][]string{}, again: map[string]bool{},
		garbled: map[string]uint64{}}
}

// undecoded is how many letters a read of the inbox that answered err came to that don't decode,
// and ok false where it read nothing. THE INBOX TAKES SUCH A LETTER OUT AS IT FETCHES IT, which it
// does not while more waits aside than it keeps, so what lies behind is read past it. NOT TRIED
// AGAIN: this build reads the same bytes each time, so there is nothing in it to decide. m's router
// logs each once: a mailbox is read in its order, so one further on is new.
func (m *routeMemo) undecoded(ctx context.Context, handle string, err error) (n int, ok bool) {
	if err == nil {
		return 0, true
	}
	var garbled *queue.UndecodedError
	if !errors.As(err, &garbled) {
		log.DebugContext(ctx, "seat_router_inbox_unread", "seat", handle, "error", err.Error())
		return 0, false
	}
	for _, l := range garbled.Letters {
		if l.Place <= m.garbled[l.Subject] {
			continue
		}
		m.garbled[l.Subject] = l.Place
		log.WarnContext(ctx, "seat_mail_undecoded", "seat", handle, "subject", l.Subject, "sequence", l.Place,
			"error", l.Err.Error(), "detail", "a message on the seat's inbox holds no event this build can read; "+
				"what lies behind it is read, and the inbox drops it once it takes new mail")
	}
	return len(garbled.Letters), true
}

// done reports whether wake id is decided for job, which the router reads by to
// look at no message twice.
func (m *routeMemo) done(job, id string) bool { return m.decided[job][id] }

// answered reports whether job's record took or refused wake id. NEVER BY
// [routeMemo.done]: a message about none of the seat's runs is decided for every one
// of their jobs, and is a run's once that run reads or is given its conversation.
func (m *routeMemo) answered(job, id string) bool { return m.filed[job][id] || m.refused[job][id] }

// holds reports whether run was handed the wake named id: by its record, or by
// a filing since that was read.
func (m *routeMemo) holds(run sandbox.PendingRun, id string) bool {
	return run.HoldsWake(id) || m.filed[run.LaunchID][id]
}

// keeps is [routeMemo.holds] of a run that did not hand the wake back, as its
// record says.
func (m *routeMemo) keeps(run sandbox.PendingRun, id string) bool {
	return run.KeepsWake(id) || m.filed[run.LaunchID][id] && !run.HoldsWake(id)
}

func (m *routeMemo) mark(job, id string) { note(m.decided, job, id) }

// file marks wake id decided for job, and taken by its record.
func (m *routeMemo) file(job, id string) {
	m.mark(job, id)
	note(m.filed, job, id)
}

// refuse marks wake id decided for job, and refused by its record.
func (m *routeMemo) refuse(job, id string) {
	m.mark(job, id)
	note(m.refused, job, id)
}

// give records that the seat gave conversation to turn's run ([Engine.giveTo],
// [Engine.gaveOver]), and to no other from now on. FROM THE GIFT ON, not from the
// run's first read: the conversation's next message goes to it too, never to a run
// of its own.
func (m *routeMemo) give(conversation, turn string) {
	if at := m.given[conversation]; len(at) == 0 || at[len(at)-1] != turn {
		m.given[conversation] = append(at, turn)
	}
}

// gave reports whether the seat ever gave turn's run one of conversations.
func (m *routeMemo) gave(turn string, conversations []string) bool {
	return slices.ContainsFunc(conversations, func(c string) bool { return slices.Contains(m.given[c], turn) })
}

// addGiven adds to work, the seat's runs by turn as their records say, each
// conversation the seat gave one, less any it handed a message of back since.
func (m *routeMemo) addGiven(work map[string]runWork) {
	for conversation, turns := range m.given {
		turn := turns[len(turns)-1]
		if on, ok := work[turn]; ok && !slices.Contains(on.given, conversation) &&
			!slices.Contains(on.gaveBack, conversation) {
			on.given = append(on.given, conversation)
			work[turn] = on
		}
	}
}

// hold reports whether wake id is news as kept from job, and remembers it.
func (m *routeMemo) hold(job, id string) bool { return note(m.held, job, id) }

// note adds id to job's set of by, and reports whether it was not in it.
func note(by map[string]map[string]bool, job, id string) bool {
	if by[job] == nil {
		by[job] = map[string]bool{}
	}
	news := !by[job][id]
	by[job][id] = true
	return news
}

// prune forgets every job runs no longer holds, and what one that is to decide again
// left on the inbox: never what its record took or refused.
func (m *routeMemo) prune(runs []sandbox.PendingRun) {
	for _, run := range runs {
		if m.again[run.TurnID] {
			maps.DeleteFunc(m.decided[run.LaunchID], func(id string, _ bool) bool {
				return !m.answered(run.LaunchID, id)
			})
		}
	}
	clear(m.again)
	gone := func(job string, _ map[string]bool) bool {
		return !slices.ContainsFunc(runs, func(run sandbox.PendingRun) bool { return run.LaunchID == job })
	}
	maps.DeleteFunc(m.decided, gone)
	maps.DeleteFunc(m.filed, gone)
	maps.DeleteFunc(m.refused, gone)
	maps.DeleteFunc(m.held, gone)
	left := func(turn string) bool {
		return !slices.ContainsFunc(runs, func(run sandbox.PendingRun) bool { return run.TurnID == turn })
	}
	maps.DeleteFunc(m.boxes, func(_ string, said map[string]boxAnswer) bool {
		maps.DeleteFunc(said, func(turn string, _ boxAnswer) bool { return left(turn) })
		return len(said) == 0
	})
	for conversation, turns := range m.given {
		if m.given[conversation] = slices.DeleteFunc(turns, left); len(m.given[conversation]) == 0 {
			delete(m.given, conversation)
		}
	}
}
