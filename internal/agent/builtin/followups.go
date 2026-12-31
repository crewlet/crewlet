package builtin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/tools/argval"
	"github.com/crewlet/crewlet/internal/worklet"
)

// The tools an agent seat schedules, lists and cancels its own follow-ups
// with (ADR-0212): its note to its own later turn, fired by the scheduler on
// the conversation it was scheduled on. The seat is always the turn's, never
// an argument (ADR-0113).
const (
	ScheduleFollowUpTool = string(authz.ActionFollowUpSchedule)
	ListFollowUpsTool    = string(authz.ActionFollowUpsList)
)

// harnessScheduling is what schedule_followup tells a seat's model of its
// harness's own scheduling. Some harnesses offer theirs in a run
// (internal/sandbox/executor: Kimi Code's cron tools, Claude Code's refusals),
// and what it sets starts no turn: only the engine starts one.
const harnessScheduling = "Your harness's own scheduling, cron and loop tools start no turn of yours."

// FollowUpBook is a seat's follow-ups as its own tools keep them: the engine,
// which writes and reads the executor log through the estate router.
type FollowUpBook interface {
	FollowUpCanceller

	// SetFollowUp records n AS its seat, under the operation its call was
	// asked at, which every retry of the call shares. Refused as
	// executordomain's writer refuses, or with [ErrFollowUpsNotYet].
	SetFollowUp(ctx context.Context, asked time.Time, n executordomain.NewFollowUp) (
		executordomain.FollowUpResult, error)
}

// FollowUpDeps are a seat's follow-up tools' dependencies.
type FollowUpDeps struct {
	// Book is this node's engine. Nil omits the three tools.
	Book FollowUpBook

	// Zone is the company's clock, which a cron fires on unless the call
	// names a timezone and a date or relative word is read on (ADR-0018).
	// Nil is UTC.
	Zone func() *time.Location

	// Now is the clock a call is judged at. Nil is the wall clock.
	Now func() time.Time
}

func (d FollowUpDeps) serves() bool { return d.Book != nil }

func (d FollowUpDeps) zone() *time.Location {
	if d.Zone == nil {
		return time.UTC
	}
	if loc := d.Zone(); loc != nil {
		return loc
	}
	return time.UTC
}

func (d FollowUpDeps) now() time.Time {
	if d.Now == nil {
		return time.Now().UTC()
	}
	return d.Now().UTC()
}

// cancelDeps is cancel_followup on a seat's registry: the same tool a person
// cancels with, acting as the turn's seat on the turn's chart.
func (d FollowUpDeps) cancelDeps() FollowUpCancelDeps {
	if d.Book == nil {
		return FollowUpCancelDeps{}
	}
	return FollowUpCancelDeps{Canceller: d.Book, Actor: seatActorOf}
}

// seatActorOf is the turn's seat as the author of what it writes.
func seatActorOf(_ context.Context, turn *turnctx.Turn) (Actor, error) {
	seat, err := turn.RequireSeat()
	if err != nil {
		return Actor{}, err
	}
	return Actor{Handle: seat.Handle(), Kind: worklet.AuthorAgent}, nil
}

// followUpNamespace is the uuid namespace a follow-up's id derives under.
// Fixed: it is durable in every follow-up row.
var followUpNamespace = uuid.MustParse("8d4f2b61-7c3e-4a95-b0d8-2e6f1a9c3b57")

// --- schedule_followup ----------------------------------------------------- //

// scheduleFollowUp schedules a follow-up of the calling seat: one later turn,
// or a recurrence, on the conversation this turn is on.
type scheduleFollowUp struct {
	deps       FollowUpDeps
	requesters Requesters
	said       SaidSince
	past       EmailPast
}

var _ tools.SeatCallable = (*scheduleFollowUp)(nil)

func (t *scheduleFollowUp) Name() string { return ScheduleFollowUpTool }

func (t *scheduleFollowUp) Description() string {
	return fmt.Sprintf("Schedule a later turn of your own: at the time you set you are woken with `task`, "+
		"on this conversation and for whoever this turn works for. Give `at` or `after` for one turn, or "+
		"`cron` for a recurrence, at least %s apart. You hold at most %d pending. %s",
		config.DurationWords(executordomain.MinFollowUpInterval), executordomain.MaxPendingFollowUps,
		harnessScheduling)
}

func (t *scheduleFollowUp) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"task": map[string]any{
				"type": "string",
				"description": "What that turn should do, in full: it sees this and the conversation, " +
					"not this turn's plan.",
			},
			"at": map[string]any{
				"type": "string",
				"description": "Once, at an instant (2031-04-16T09:00:00Z), a date, or a relative word " +
					"or offset (tomorrow, +2d), on the company's clock.",
			},
			"after": map[string]any{
				"type":        "string",
				"description": "Once, after a wait: 45m, 2h, 1h30m or 3d.",
			},
			"cron": map[string]any{
				"type":        "string",
				"description": "Five fields: \"0 9 * * 1\" is 09:00 every Monday.",
			},
			"timezone": map[string]any{
				"type":        "string",
				"description": "With `cron`: an IANA zone, such as Europe/Berlin; the company's by default.",
			},
			"until": map[string]any{
				"type": "string",
				"description": fmt.Sprintf("With `cron`: when it ends, written as `at`; %d days from "+
					"now by default and at most.", int(executordomain.MaxFollowUpHorizon.Hours()/24)),
			},
		},
		"required": []any{"task"},
	}
}

func (t *scheduleFollowUp) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *scheduleFollowUp) CallForTurn(ctx context.Context, turn *turnctx.Turn,
	args map[string]any) (tools.Result, error) {

	const tool = ScheduleFollowUpTool
	seat, err := turn.RequireSeat()
	if err != nil {
		//nolint:nilerr // A tool failure is a RESULT the model reads, not a Go error.
		return notInATurn(tool), nil
	}
	if !t.deps.serves() {
		return refusedBy(tools.RefusalUnavailable, waitless(),
			tool+" is unavailable: this node was built without the executor log's writer."), nil
	}
	handle, now, loc := seat.Handle(), t.deps.now(), t.deps.zone()
	actor := turnIdentity(turn)
	id := uuid.NewSHA1(followUpNamespace, []byte(opIDFor(actor.asBegun(), tool, "followup", handle, args)))
	// WHOEVER THIS TURN WORKS FOR, from the call's bound ceiling, never from
	// the arguments: each fire works for them as the company holds them then,
	// within what this turn held for them (ADR-0109, ADR-0212).
	ceiling, err := ceilingOf(ctx, turn, handle, t.requesters)
	if err != nil {
		return refusedBy(tools.RefusalUnavailable, fmt.Errorf("%w: %w", ErrUndecidable, err),
			fmt.Sprintf("%s could not establish who this turn's work is for, which each fire works "+
				"for. Nothing was scheduled. Try again shortly.", tool)), nil
	}
	asked := turn.Asked
	if err = t.said.goOn(ctx, turn, &asked); err != nil {
		return nodeFailure(ctx, tool, err, "Could not read who asked for this", "Nothing was scheduled."), nil
	}
	n := executordomain.NewFollowUp{ID: id, Handle: handle, Turn: turn.RunID,
		ConversationKey: turn.ConversationKey, Task: argString(args, "task"),
		WorkingFor: followUpWorkingFor(ceiling), WorkItem: turn.WorkItem,
		Asked: carriedAsked(asked.Asked, argString(args, "task"))}
	var fires executordomain.FollowUpFires
	faults := readFollowUpTiming(args, now, loc, &n)
	if faults == nil {
		fires, faults = n.Check(now)
	} else if task := executordomain.FollowUpTaskFault(n.Task); task != nil {
		faults = errors.Join(task, faults)
	}
	if faults != nil {
		return refusedBy(tools.RefusalInvalid, faults, fmt.Sprintf("%s: %s. Change it and call "+
			"again. Nothing was scheduled.", tool, followUpFaults(faults))), nil
	}
	// A PERSON'S WORD TO THIS RUN GOES ALONG with one that fires once, as "Yes, but on Monday" asks. It was for
	// one email, and a recurrence goes on for weeks. In the outsider's own conversation it frees nobody, so none
	// goes along: work there writes to nobody else, whatever anybody writes to it ([sendEmail.whom]).
	if ceiling.WordsOf != "" && ceiling.WordsOf != turn.ConversationKey && n.Cron == "" {
		if n.Asked.Freed, err = t.said.free(ctx, turn, ceiling); err != nil {
			return nodeFailure(ctx, tool, err, "Could not read who asked for this", "Nothing was scheduled."), nil
		}
	}
	// ITS TASK MAY SAY WHAT AN EMAIL SAID, so it says what this run holds of them.
	if n.Emails, err = t.past.held(ctx, turn); err != nil {
		return refusedBy(tools.RefusalUnavailable, err, tool+": what this turn holds of your emails, which the "+
			"follow-up says too, could not be read just now. Nothing was scheduled. Try again shortly."), nil
	}
	done, err := t.deps.Book.SetFollowUp(ctx, actor.OperationSince(), n)
	switch {
	case errors.Is(err, executordomain.ErrFollowUpCap):
		// THE CAP COUNTS WHAT THE LIST LEAVES OUT ([listFollowUps]), said whether there is any or not.
		return refusedBy(tools.RefusalConflict, err, fmt.Sprintf("%s: %s. %s lists them, except one planned "+
			"out of an email that this turn may not see: that counts too, and is listed only in a turn that may "+
			"see the email. Nothing was scheduled.", tool, followUpFaults(err), ListFollowUpsTool)), nil
	case errors.Is(err, executordomain.ErrInvalid):
		return refusedBy(tools.RefusalInvalid, err, fmt.Sprintf("%s: %s. Change it and call again. "+
			"Nothing was scheduled.", tool, followUpFaults(err))), nil
	case errors.Is(err, ErrFollowUpsNotYet):
		return refusedBy(tools.RefusalUnavailable, waits(), fmt.Sprintf("%s: nothing was scheduled: %v. "+
			"Try again once every node is upgraded.", tool, err)), nil
	case err != nil:
		return nodeWriteFailure(ctx, tool, err, "Could not schedule the follow-up", "Whether it was "+
			"scheduled is unknown; "+ListFollowUpsTool+" says, and calling again with the same "+
			"arguments is safe."), nil
	case done.Outcome == statelog.OutcomeUnknown:
		return refusedBy(tools.RefusalUnavailable, waits(), fmt.Sprintf("%s: whether the follow-up "+
			"was scheduled is unknown. %s says; calling again with the same arguments is safe: it "+
			"schedules the same follow-up at most once.", tool, ListFollowUpsTool)), nil
	}
	// THE ROW AS RECORDED where the writer read it back (a retry's included),
	// else as checked: the same plan, at this call's instant.
	if done.FollowUp.ID == id {
		fires = executordomain.FollowUpFires{Next: done.FollowUp.Next, Until: done.FollowUp.Until}
	}
	return jsonResult(followUpScheduled{
		ID: id.String(), Outcome: done.Outcome, NextFire: fires.Next, Recurrence: recurrenceOf(n),
		Until: fires.Until, Conversation: notify.FollowUpConversation(handle, id.String(), n.ConversationKey),
		WorkingFor: n.WorkingFor,
	})
}

// followUpScheduled is a scheduling's answer: the follow-up's id, when it
// fires first, how it recurs, and the conversation each fire continues.
type followUpScheduled struct {
	ID           string            `json:"followup_id"`
	Outcome      statelog.Outcome  `json:"outcome"`
	NextFire     time.Time         `json:"next_fire"`
	Recurrence   string            `json:"recurrence"`
	Until        time.Time         `json:"until"`
	Conversation string            `json:"conversation"`
	WorkingFor   *types.WorkingFor `json:"working_for"`
}

// readFollowUpTiming reads a call's when into n, every fault at once: exactly
// one of `at`, `after` and `cron`; a timezone and an until a recurrence's
// alone. Its bounds are [executordomain.NewFollowUp.Check]'s.
func readFollowUpTiming(args map[string]any, now time.Time, loc *time.Location,
	n *executordomain.NewFollowUp) error {

	var faults []error
	fault := func(format string, a ...any) { faults = append(faults, fmt.Errorf(format, a...)) }
	at := strings.TrimSpace(argString(args, "at"))
	after := strings.TrimSpace(argString(args, "after"))
	n.Cron = strings.TrimSpace(argString(args, "cron"))
	zone := strings.TrimSpace(argString(args, "timezone"))
	until := strings.TrimSpace(argString(args, "until"))
	switch given := countSet(at, after, n.Cron); {
	case given == 0:
		fault("name when: `at` or `after` for one later turn, or `cron` for a recurrence")
	case given > 1:
		fault("name one of `at`, `after` and `cron`, and this names %d", given)
	}
	if n.Cron == "" {
		if zone != "" {
			fault("`timezone` is a recurrence's, given with `cron`")
		}
		if until != "" {
			fault("`until` ends a recurrence, given with `cron`; one later turn ends at its own time")
		}
	}
	if at != "" {
		anchor, err := period.Resolve(at, now, loc)
		if err != nil {
			fault("`at`: %s", worklet.Sentence(err))
		}
		n.At = anchor.At
	}
	if after != "" {
		wait, err := readAfter(after)
		if err != nil {
			fault("`after`: %v", err)
		}
		n.At = now.Add(wait)
	}
	if until != "" {
		anchor, err := period.Resolve(until, now, loc)
		if err != nil {
			fault("`until`: %s", worklet.Sentence(err))
		}
		n.Until = anchor.At
	}
	if n.Cron != "" {
		n.Timezone = zone
		if zone == "" {
			n.Timezone = zoneName(loc)
		}
	}
	return errors.Join(faults...)
}

// readAfter reads `after`: a Go duration (45m, 1h30m), or whole days (3d),
// since a wait of days is what a model writes and Go's durations stop at
// hours. A wait that is not ahead is refused here; its bounds are the
// writer's.
func readAfter(raw string) (time.Duration, error) {
	var wait time.Duration
	if days, ok := strings.CutSuffix(raw, "d"); ok {
		n, ok := argval.Whole(days)
		if !ok {
			return 0, fmt.Errorf("%q is not a wait: write 45m, 2h, 1h30m or 3d", clip(raw))
		}
		wait = time.Duration(n) * 24 * time.Hour
	} else {
		parsed, err := time.ParseDuration(raw)
		if err != nil {
			return 0, fmt.Errorf("%q is not a wait: write 45m, 2h, 1h30m or 3d", clip(raw))
		}
		wait = parsed
	}
	if wait <= 0 {
		return 0, fmt.Errorf("%q is no wait at all: a follow-up is ahead of now", clip(raw))
	}
	return wait, nil
}

// zoneName is the name a recurrence on loc is recorded under: "" for UTC,
// which executordomain reads as UTC, else the IANA name.
func zoneName(loc *time.Location) string {
	if loc == nil || loc == time.UTC || loc.String() == "UTC" {
		return ""
	}
	return loc.String()
}

// countSet is how many of the values are given.
func countSet(values ...string) int {
	n := 0
	for _, v := range values {
		if v != "" {
			n++
		}
	}
	return n
}

// recurrenceOf is how n recurs, as a model reads it: "once", or its cron and
// the zone it fires in.
func recurrenceOf(n executordomain.NewFollowUp) string {
	if n.Cron == "" {
		return executordomain.FollowUpOnceLabel
	}
	zone := n.Timezone
	if zone == "" {
		zone = "UTC"
	}
	return fmt.Sprintf("cron %q in %s", n.Cron, zone)
}

// followUpFaults is a refusal's faults as one clause, each without the
// sentinel it wraps. A fault is a LINE of the error's text, which a join
// writes one to a line and a writer across the estate router answers as is;
// never an unwrapped member, since `invalid: timezone: %w` unwraps as two and
// would lose the field it names.
func followUpFaults(err error) string {
	sentinels := []error{executordomain.ErrInvalid, executordomain.ErrFollowUpCap}
	var out []string
	for said := range strings.Lines(err.Error()) {
		said = strings.TrimSpace(said)
		for trimmed := true; trimmed; {
			trimmed = false
			for _, s := range sentinels {
				if rest, ok := strings.CutPrefix(said, s.Error()+": "); ok {
					said, trimmed = rest, true
				}
			}
		}
		if said != "" {
			out = append(out, said)
		}
	}
	return strings.Join(out, "; ")
}

// --- list_followups -------------------------------------------------------- //

// listFollowUps lists the calling seat's pending follow-ups.
//
// ONE THAT A TURN HOLDING EMAILS PLANNED is listed as that turn's session is ([listSessions]): its task may
// say what an email said, so to a turn that may not see that it is one the seat hasn't.
type listFollowUps struct {
	deps FollowUpDeps
	past EmailPast
}

var _ tools.SeatCallable = (*listFollowUps)(nil)

func (t *listFollowUps) Name() string { return ListFollowUpsTool }

func (t *listFollowUps) Description() string {
	return "List your pending follow-ups, soonest first: each one's task, next fire, recurrence and " +
		"conversation. Look before you schedule another."
}

func (t *listFollowUps) Parameters() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}

func (t *listFollowUps) Call(ctx context.Context, args map[string]any) (tools.Result, error) {
	return t.CallForTurn(ctx, nil, args)
}

func (t *listFollowUps) CallForTurn(ctx context.Context, turn *turnctx.Turn,
	_ map[string]any) (tools.Result, error) {

	seat := turn.Handle()
	if seat == "" {
		return refused(tools.RefusalForbidden, ListFollowUpsTool+" can only be called during a turn, on "+
			"behalf of a seat: it lists the calling seat's own follow-ups."), nil
	}
	if !t.deps.serves() {
		return refusedBy(tools.RefusalUnavailable, waitless(),
			ListFollowUpsTool+" is unavailable: this node was built without the executor log's reader."), nil
	}
	sight, refusal := t.past.sees(ctx, turn, ListFollowUpsTool)
	if refusal != nil {
		return *refusal, nil
	}
	pending, err := t.deps.Book.FollowUps(ctx, seat, seatRead)
	if err != nil {
		return nodeFailure(ctx, ListFollowUpsTool, err, "Could not read your follow-ups",
			"This does not mean you have none."), nil
	}
	answer := followUpsAnswer{FollowUps: make([]followUpRow, 0, len(pending)),
		Most: executordomain.MaxPendingFollowUps}
	pending = slices.DeleteFunc(pending, func(f executordomain.FollowUp) bool { return !sight.Shows(f.Turn, f.Emails) })
	var held executorkeep.EmailHeld
	for _, f := range pending {
		held = held.With(f.Emails)
	}
	if refusal = t.past.hold(ctx, turn, held, ListFollowUpsTool); refusal != nil {
		return *refusal, nil
	}
	read := newForeignRead(turn, seat)
	for i, f := range pending {
		row := followUpRowOf(f, turn.ConversationKey)
		answer.FollowUps = append(answer.FollowUps, row)
		// THE TASK IS A MODEL'S WORDS, which may carry what it read: fenced
		// as a kept session's are, authored by nobody this read can name.
		fenceSession(read, fieldPath{}.key("followups").index(i).key("task"), sessionLabel(""), row.Task)
	}
	return read.page(ctx, ListFollowUpsTool, answer, "Cancel the follow-ups you no longer need with "+
		CancelFollowUpTool+".")
}

// followUpsAnswer is a seat's pending follow-ups and the most it may hold.
type followUpsAnswer struct {
	FollowUps []followUpRow `json:"followups"`
	Most      int           `json:"most"`
}

// followUpRow is one pending follow-up as its seat reads it.
type followUpRow struct {
	ID   string `json:"followup_id"`
	Task string `json:"task" untrusted:"fence"`

	// NextFire is when it fires next. At is a one-shot's instant; Cron and
	// Timezone a recurrence's, which ends at Until.
	NextFire time.Time  `json:"next_fire"`
	At       *time.Time `json:"at,omitempty"`
	Cron     string     `json:"cron,omitempty"`
	Timezone string     `json:"timezone,omitempty"`
	Until    time.Time  `json:"until"`
	LastFire *time.Time `json:"last_fire,omitempty"`

	// ScheduledAt and Turn are when and by which turn it was scheduled;
	// Conversation is the one each fire continues, ThisConversation marks
	// the reading turn's own.
	ScheduledAt      time.Time         `json:"scheduled_at"`
	Turn             string            `json:"scheduled_by_turn"`
	Conversation     string            `json:"conversation"`
	ThisConversation bool              `json:"this_conversation,omitempty"`
	WorkingFor       *types.WorkingFor `json:"working_for"`
}

// followUpRowOf is f as its seat reads it, on the conversation key the
// reading turn serves.
func followUpRowOf(f executordomain.FollowUp, reading string) followUpRow {
	conversation := notify.FollowUpConversation(f.Handle, f.ID.String(), f.ConversationKey)
	row := followUpRow{ID: f.ID.String(), Task: f.Task, NextFire: f.Next, Cron: f.Cron,
		Timezone: f.Timezone, Until: f.Until, ScheduledAt: f.ScheduledAt, Turn: f.Turn,
		Conversation: conversation, ThisConversation: reading != "" && reading == conversation,
		WorkingFor: f.WorkingFor}
	if !f.At.IsZero() {
		at := f.At
		row.At = &at
	}
	if !f.LastFire.IsZero() {
		last := f.LastFire
		row.LastFire = &last
	}
	return row
}
