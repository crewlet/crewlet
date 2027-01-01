package org

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/cron"
	"github.com/crewlet/crewlet/internal/period"
)

// ScheduleTarget is who runs a UNIT schedule.
//
// The zero value fans out to each member, which is the default a schedule
// with no target means. There is deliberately no "specific role" target: a
// static role pin adds nothing over a role schedule, so to run recurring
// work as one person you define it on that person. Lead survives because it
// is DYNAMIC — it follows whoever leads the unit, inherited leads included,
// so the schedule does not change when leadership does.
type ScheduleTarget string

const (
	// TargetEach fans out one task per DIRECT agent member of the unit —
	// never descendants, never human seats. Each member runs its own turn
	// under its own idempotency key, so a slow or failing member never
	// blocks the others.
	TargetEach ScheduleTarget = "each"

	// TargetLead routes a single task to the unit's effective lead. The
	// lead carries the team roster in its prompt and owns the unit channel,
	// so gather-and-post rituals belong here.
	TargetLead ScheduleTarget = "lead"
)

// DefaultScheduleTimeout caps a single scheduled turn: its whole wall clock,
// its executor's run included (internal/agent/turn's Settings.Deadline).
//
// A ritual that is not stuck spends about a quarter of an hour: prefetch, box
// launch and setup ([DefaultSetupTimeoutSeconds] per command), five to ten
// harness rounds, and the reviewer. Half an hour is twice that, so a
// send-back still fits. Not more: a seat at its run cap (one by default)
// takes no other work, and a schedule's fires share one conversation, which
// runs one turn at a time, so a schedule firing more often than the cap sits
// it out with fires queued, unless it sets a timeout_seconds below its period.
// TestADefaultScheduleCapOutlastsTheTurnBeforeItsRun (internal/engine) holds
// the order. A judgment without production data.
const DefaultScheduleTimeout = 30 * time.Minute

// ScheduleNameMaxBytes bounds a schedule's name AS ITS CONVERSATION'S KEY
// SPELLS IT: escaped as a URL path segment is, a space, a slash and every byte
// of a non-ASCII letter written as three (internal/notify's
// ScheduleConversation). The executor log refuses a key past its bound
// (internal/executordomain's ConversationKeyMaxBytes, 512) rather than cut
// one, which would merge two conversations.
//
// FOUR HUNDRED BYTES: a key spends at most seventy-nine before the name. It
// admits any name of 133 bytes, any of up to 400 that escapes nothing, and so
// every Kubernetes object name (253 at most), which is why crewlet-operator's
// Schedule needs no bound of its own. TestTheLongestScheduleNameFitsTheLogsKey
// (internal/schedule) and TestAScheduleNameIsBoundedAsItsKeySpellsIt hold it.
const ScheduleNameMaxBytes = 400

// ScheduleTaskMaxBytes bounds a schedule's task: 32 KiB, as a task on the board has
// (worklet.MaxBody). Every fire carries it to its seat's mailbox, and one too large
// for that is refused there and sent again at every tick.
const ScheduleTaskMaxBytes = 32 << 10

// Schedule is recurring work a seat or a unit owns, fired on a cron
// expression.
//
// Schedules live in the org config — one source of truth, hot-reloadable —
// and the scheduler publishes an ordinary task into the resolved runner's
// inbox when one is due. Nothing about the agent runtime path differs from
// work that arrived any other way.
type Schedule struct {
	// Name identifies the schedule within its role or unit. It forms part
	// of the idempotency key, so renaming one lets a fire at the same
	// minute run once more; and part of the conversation every fire of it
	// is on its runner seat, so a renamed schedule's next fire starts a
	// session of its own rather than continuing the last fire's. At most
	// [ScheduleNameMaxBytes] once escaped as that conversation's key spells
	// it.
	Name string `yaml:"name" json:"name"`

	// Cron is a standard 5-field expression (minute hour dom month dow),
	// evaluated in Timezone. Vixie semantics: when both day-of-month and
	// day-of-week are restricted, a day matches if EITHER matches.
	//
	// This package checks the field count only. Full parsing belongs to the
	// cron evaluator that has to agree with itself about ranges and steps;
	// duplicating that grammar here would eventually reject something the
	// evaluator accepts.
	Cron string `yaml:"cron" json:"cron"`

	// Task is the prompt handed to the runner when the schedule fires. At most
	// [ScheduleTaskMaxBytes].
	Task string `yaml:"task" json:"task"`

	// Timezone is the IANA zone Cron is evaluated in. Empty is the
	// company's own clock, its top-level `timezone` — which is what a
	// company that works in one place wants, so this is for the schedule
	// that is somewhere else: the Tokyo team's standup at 09:30 Tokyo time.
	// It is this one schedule's wall clock, never a second company clock:
	// nothing else is cut on it.
	Timezone string `yaml:"timezone,omitempty" json:"timezone,omitempty"`

	// Target selects the runner of a UNIT schedule. Ignored on a role
	// schedule, where the runner is always that role.
	Target ScheduleTarget `yaml:"target,omitempty" json:"target,omitempty"`

	// Enabled defaults to true; set it false to keep a schedule in config
	// without firing it.
	Enabled Toggle `yaml:"enabled,omitempty" json:"enabled,omitzero"`

	// TimeoutSeconds is a hard wall-clock cap on one scheduled turn; 0
	// takes DefaultScheduleTimeout. Read it through [Schedule.Timeout].
	TimeoutSeconds int `yaml:"timeout_seconds,omitempty" json:"timeout_seconds,omitempty"`

	// Catchup defaults to true: of the fires nobody was up to send, the most
	// recent still goes out if it falls inside the catchup window, and the
	// older are recorded as missed: a company that was down for a day does
	// not want yesterday's standups. Off, the most recent is recorded too. A
	// fire late by no more than the scheduler takes to change nodes is sent
	// either way.
	Catchup Toggle `yaml:"catchup,omitempty" json:"catchup,omitzero"`
}

// IsEnabled reports whether this schedule fires, applying the true default.
func (s Schedule) IsEnabled() bool { return s.Enabled.Or(true) }

// CatchesUp reports whether a missed tick is fired on start, applying the
// true default.
func (s Schedule) CatchesUp() bool { return s.Catchup.Or(true) }

// TargetsLead reports whether a unit schedule routes to the unit lead
// rather than fanning out to its members.
func (s Schedule) TargetsLead() bool { return s.Target == TargetLead }

// Timeout is the wall-clock cap on one turn of this schedule.
func (s Schedule) Timeout() time.Duration {
	if s.TimeoutSeconds <= 0 {
		return DefaultScheduleTimeout
	}
	return time.Duration(s.TimeoutSeconds) * time.Second
}

// cronFields is the number of whitespace-separated fields in the supported
// cron grammar: minute, hour, day-of-month, month, day-of-week.
const cronFields = 5

// Validate reports the ways this schedule could not be evaluated. Every
// check is shape: whether it has a RUNNER is a question about the unit or
// seat that owns it, answered there.
func (s Schedule) Validate(owner string) error {
	return joinFieldErrors(s.faults(owner))
}

// faults is [Schedule.Validate] with each failure still attached to the field
// it is about, so the seat or unit owning the schedule can report where.
func (s Schedule) faults(owner string) []fieldError {
	var out []fieldError
	add := func(field string, err error) {
		out = append(out, fieldError{field: []any{field}, err: err})
	}
	name := strings.TrimSpace(s.Name)
	if name == "" {
		add("name", fmt.Errorf("%s: %w: name must not be empty", owner, ErrInvalidSchedule))
	}
	// THE NAME AS IT IS SPELLED IN THE KEY every fire is filed under — the
	// raw name, escaped as a path segment is — never as it reads, as a
	// query would escape it, or trimmed as name is above: a name of short
	// runes that each escape to several bytes, of spaces a query writes as
	// one byte each, or padded with spaces the key keeps would otherwise
	// pass here and overrun the executor log's bound. See
	// [ScheduleNameMaxBytes].
	if escaped := len(url.PathEscape(s.Name)); escaped > ScheduleNameMaxBytes {
		add("name", fmt.Errorf(
			"%s: schedule %q: %w: name is %d bytes as the key its fires are filed under spells it, "+
				"and the limit is %d: shorten it (escaped, a space or a slash takes three bytes, "+
				"and a letter outside ASCII six or more)",
			owner, name, ErrInvalidSchedule, escaped, ScheduleNameMaxBytes))
	}
	if strings.TrimSpace(s.Task) == "" {
		add("task", fmt.Errorf("%s: schedule %q: %w: task must not be empty", owner, name, ErrInvalidSchedule))
	}
	if len(s.Task) > ScheduleTaskMaxBytes {
		add("task", fmt.Errorf("%s: schedule %q: %w: task is %d bytes and the limit is %d: put what is long in a "+
			"page and name the page here", owner, name, ErrInvalidSchedule, len(s.Task), ScheduleTaskMaxBytes))
	}
	if len(strings.Fields(s.Cron)) != cronFields {
		add("cron", fmt.Errorf(
			"%s: schedule %q: %w: cron %q needs %d fields (minute hour day-of-month month day-of-week)",
			owner, name, ErrInvalidSchedule, s.Cron, cronFields))
	}
	if s.Timezone != "" {
		// THROUGH THE ONE READER the scheduler fires through, so a name
		// admitted here is a name a tick can load — and a host's own
		// clock (`Local`), which would fire this schedule at a different
		// instant on each node the duty moved to, is refused here too.
		if _, err := period.LoadZone(s.Timezone); err != nil {
			add("timezone", fmt.Errorf("%s: schedule %q: %w: timezone %w",
				owner, name, ErrInvalidSchedule, err))
		}
	}
	if s.TimeoutSeconds < 0 {
		add("timeout_seconds", fmt.Errorf(
			"%s: schedule %q: %w: timeout_seconds must be positive",
			owner, name, ErrInvalidSchedule))
	}
	switch s.Target {
	case "", TargetEach, TargetLead:
	default:
		add("target", fmt.Errorf(
			"%s: schedule %q: %w: target %q must be each or lead — to run recurring work as one specific seat, define the schedule on that seat",
			owner, name, ErrInvalidSchedule, s.Target))
	}
	return out
}

// cronGrammar is the cron grammar this schedule's expression breaks although
// it has the grammar's five fields — `61 * * * *`, `0 9 * * MON-FRY` — or nil.
//
// AN ADMISSION RULE, reported by [Organization.ValidateAdmission], where the
// field count [Schedule.Validate] checks is a runnable one. A schedule that
// never fires does not stop the rest of the company running — the scheduler
// reports `schedule_parse_failed` on every tick and fires the others — so an
// applied revision carrying one is warned about rather than refused, and a
// write that keeps it is refused, naming the field and what the parser found.
//
// Five fields only: an expression with any other count already breaks the
// runnable rule, and reporting it twice would say one mistake as two.
func (s Schedule) cronGrammar(owner string) error {
	if len(strings.Fields(s.Cron)) != cronFields {
		return nil
	}
	if err := cron.Validate(s.Cron); err != nil {
		return fmt.Errorf("%s: schedule %q: %w: %w", owner, strings.TrimSpace(s.Name),
			ErrInvalidSchedule, err)
	}
	return nil
}

// validateSchedules checks a role's or unit's schedules and their names,
// reporting each failure at the schedule and field it is about. Names must be
// unique within their owner because the name is half the idempotency key: two
// schedules sharing one would each suppress the other's fire at the same
// minute.
//
// ONE MESSAGE PER DUPLICATED NAME, naming every schedule that carries it, as
// every other duplicate rule here does. Blank names are not duplicates of each
// other ([Schedule.Validate] already reports them). It is reported at the
// owner's `schedules` list, since it concerns several elements at once.
func validateSchedules(owner string, schedules []Schedule) []fieldError {
	var out []fieldError
	positions := make([]int, len(schedules))
	for i, s := range schedules {
		for _, f := range s.faults(owner) {
			out = append(out, f.at("schedules", i))
		}
		positions[i] = i
	}
	groups := groupBy(positions, func(i int) string {
		if strings.TrimSpace(schedules[i].Name) == "" {
			return ""
		}
		return schedules[i].Name
	})
	for _, g := range groups {
		places := make([]string, len(g.members))
		for i, position := range g.members {
			places[i] = fmt.Sprintf("schedules[%d]", position)
		}
		out = append(out, fieldError{field: []any{"schedules"}, err: fmt.Errorf(
			"%s: %w: duplicate schedule name %q: %d schedules carry it (%s). The "+
				"name is half of each fire's idempotency key, so these would "+
				"suppress each other's fire at the same minute; give each its "+
				"own name",
			owner, ErrInvalidSchedule, g.key, len(g.members), strings.Join(places, ", "))})
	}
	return out
}
