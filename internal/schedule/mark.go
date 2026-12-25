package schedule

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/cron"
	"github.com/crewlet/crewlet/internal/org"
)

// How far the fleet's schedules are settled, under the package doc's "The mark".

const (
	// markBudget is how long a tick waits to move the mark, on top of
	// [claimBudget]: both of a tick's budgets, one history row past each and
	// this stay within [dutyTTLFloor]. A move cut short is made by the next tick.
	markBudget = 3 * time.Second

	// markRefresh is how old a mark that nothing moves may grow. A company with
	// a monthly schedule finds nothing to settle for weeks, and the store forgets
	// a mark after its week ([coord.FireRetention]); a day leaves six to miss.
	markRefresh = 24 * time.Hour
)

// Marks is where the mark is kept, satisfied by coord.FireMarks.
type Marks interface {
	// FireMark reads the mark, the zero one where there is none. An error is
	// UNKNOWN, and the tick judges nothing.
	FireMark(ctx context.Context) (coord.FireMark, error)

	// MoveFireMark writes the mark over the one at its revision, answering where
	// it landed, and false where another node moved it since.
	MoveFireMark(ctx context.Context, m coord.FireMark) (uint64, bool, error)
}

// judged is one schedule a tick judges, resolved from the company it read.
type judged struct {
	entry  Entry
	expr   cron.Expr
	loc    *time.Location
	jitter time.Duration
	// id is the schedule as declared ([scheduleID]).
	id string
}

// standing is where one schedule's judging stands.
type standing struct {
	// since is when it was first declared as it is, as far as this node knows: no
	// fire before it was ever its own.
	since time.Time
	// through is the due time its fires are judged up to.
	through time.Time
	// was is the schedule as an apply since the last tick found it, whose fires
	// from where it stood up to through are still to be judged.
	was *former
}

// former is a schedule an apply changed, and the due time it was judged up to.
type former struct {
	expr    cron.Expr
	loc     *time.Location
	through time.Time
}

// scheduleID is a schedule as declared: whose it is, its cron, the zone it is
// read in and the seats it wakes. A schedule that differs in any was never due
// at the other's times.
func scheduleID(e Entry, loc *time.Location, runners []string) string {
	h := sha256.New()
	for _, part := range slices.Concat([]string{string(e.Scope), e.ScopeID, e.Schedule.Name, e.Schedule.Cron,
		loc.String()}, slices.Sorted(slices.Values(runners))) {
		_ = binary.Write(h, binary.BigEndian, uint32(len(part))) // a hash's Write never fails
		h.Write([]byte(part))
	}
	return string(h.Sum(nil)[:coord.FireMarkIDBytes])
}

// judge resolves the schedules this tick judges. Every failure is one
// schedule's, logged: a tick that gave up on the first bad cron would let a typo
// stop a company's whole ritual calendar.
func (s *Scheduler) judge(ctx context.Context, company *org.Organization, clock *time.Location,
	entries []Entry) []judged {

	// The index, asked once: the chart's own lead walks every seat, for every
	// entry of every tick.
	leads := sync.OnceValue(company.Index)
	leadOf := func(u *org.Unit) *org.Role { return leads().EffectiveLead(u) }
	out := make([]judged, 0, len(entries))
	for _, e := range entries {
		sch := e.Schedule
		if !sch.IsEnabled() {
			continue
		}
		loc, err := ZoneOf(sch, clock)
		if err != nil {
			log.ErrorContext(ctx, "schedule_parse_failed", "schedule", sch.Name, "scope_type", e.Scope,
				"scope", e.ScopeName, "scope_id", e.ScopeID, "timezone", sch.Timezone, "error", err)
			continue
		}
		expr, err := cron.Parse(sch.Cron)
		if err != nil {
			log.ErrorContext(ctx, "schedule_parse_failed", "schedule", sch.Name, "scope_type", e.Scope,
				"scope", e.ScopeName, "scope_id", e.ScopeID, "cron", sch.Cron, "error", err)
			continue
		}
		out = append(out, judged{entry: e, expr: expr, loc: loc, jitter: s.jitterFor(e.ScopeID, sch.Name),
			id: scheduleID(e, loc, e.runners(leadOf))})
	}
	return out
}

// open makes every schedule's window start where its judging stands, reading the
// mark where this node does not hold it, and reports whether the tick may judge.
// activated is when the company it judges was activated.
//
// A SCHEDULE AN APPLY CHANGED IS JUDGED AS IT WAS UP TO THAT APPLY, for whoever it
// wakes now: any hire changes each schedule of its unit, and what came due since
// the last tick would be judged by neither. Several applies between two ticks
// count as one, made when the last was: no tick read the companies between.
func (s *Scheduler) open(ctx context.Context, schedules []judged, activated, at time.Time) bool {
	declared := make(map[string]bool, len(schedules))
	for _, j := range schedules {
		declared[j.id] = true
	}
	changed := make(map[FireMinute]judged)
	for _, j := range s.judged {
		if !declared[j.id] {
			changed[j.entry.fireKey("", "").FireMinute] = j
		}
	}
	if gap := at.Sub(s.lastTick); gap < 0 || gap > s.handover {
		// THIS NODE'S OWN MEMORY IS NOT ENOUGH: it held the duty for no tick yet,
		// or its clock stepped back, or it judged nothing for longer than a
		// handover takes, in which a peer may have held it.
		s.standings = nil
	}
	if s.standings == nil {
		mark, err := s.marks.FireMark(ctx)
		if err != nil {
			log.ErrorContext(ctx, "scheduler_mark_unread", "error", err,
				"detail", "how far the schedules are settled could not be read, so this tick judges none; "+
					"the next reads it again")
			return false
		}
		if at.Before(mark.Through) {
			log.WarnContext(ctx, "scheduler_clock_behind", "settled_through", mark.Through, "clock", at,
				"detail", "this node's clock is behind the time the schedules are settled through, so it "+
					"judges none until its clock passes it; check the node's time synchronisation")
			return false
		}
		if mark.Through.IsZero() && mark.Revision != 0 {
			log.WarnContext(ctx, "scheduler_mark_unreadable", "revision", mark.Revision,
				"detail", "what the coordination store holds of how far the schedules are settled cannot be read, "+
					"so the schedules start now: a fire missed before this is neither sent nor in the history")
		}
		s.dropPendingMisses()
		s.mark, s.standings = mark, s.taken(mark, schedules, changed, activated, at)
	}
	// ONLY WHAT IS DECLARED NOW keeps its place: a schedule switched off and on
	// again was not due in between.
	start := later(s.lastTick, activated)
	if !activated.IsZero() && !activated.Equal(s.seen) {
		start = activated // this node applied it late, and judged the old ones since
	}
	now := make(map[string]standing, len(schedules))
	for _, j := range schedules {
		stands, known := s.standings[j.id]
		if !known {
			stands = startingAt(start, j)
		}
		if old, edited := changed[j.entry.fireKey("", "").FireMinute]; edited {
			if stood, judged := s.standings[old.id]; judged {
				stands.was = &former{expr: old.expr, loc: old.loc, through: stood.through}
			}
		}
		now[j.id] = stands
	}
	s.standings, s.judged = now, schedules
	return true
}

// taken is where every schedule stands as this node takes them over, and each of
// the changed that the mark still names: nobody has judged that one since.
func (s *Scheduler) taken(mark coord.FireMark, schedules []judged, changed map[FireMinute]judged,
	activated, at time.Time) map[string]standing {

	out := make(map[string]standing, len(schedules))
	if mark.Through.IsZero() {
		// NO MARK, NO PAST but a handover's: a new company, or one whose mark was
		// dropped or has aged out, or the first holder that writes one. What came
		// due while the duty moved nobody missed, and the claims refuse what the
		// last holder sent of it.
		for _, j := range schedules {
			out[j.id] = startingAt(later(at.Add(-s.handover), activated), j)
		}
		return out
	}
	listed := map[string]bool{}
	for id := range slices.Chunk(mark.Schedules, coord.FireMarkIDBytes) {
		listed[string(id)] = true
	}
	if activated.IsZero() {
		activated = at
	}
	marked := func(j judged) standing {
		if s.armed.After(mark.Through) {
			return startingAt(s.armed, j)
		}
		return standing{since: mark.Through, through: mark.Through}
	}
	for _, j := range schedules {
		// ADDED OR EDITED SINCE, it is judged from the activation that made it so,
		// never at times it never had. The mark may stand past that activation, moved
		// by a node that had not read it yet, which is at most a handover behind.
		if listed[j.id] {
			out[j.id] = marked(j)
		} else {
			out[j.id] = startingAt(later(mark.Through.Add(-s.handover), activated), j)
		}
	}
	for _, j := range changed {
		if listed[j.id] {
			out[j.id] = marked(j)
		}
	}
	return out
}

// startingAt is a schedule judged from at on, by the instant each fire goes out.
func startingAt(at time.Time, j judged) standing {
	return standing{since: at, through: at.Add(-j.jitter)}
}

// moveMark writes how far the schedules are settled as this tick leaves them:
// up to the oldest fire that still waits, and never back.
func (s *Scheduler) moveMark(ctx context.Context, schedules []judged, at time.Time) {
	next := coord.FireMark{Through: at.Add(-s.jitter), Revision: s.mark.Revision}
	stop := func(f dueFire) { next.Through = earlier(next.Through, f.at.Add(-time.Second)) }
	for _, f := range s.waiting {
		stop(f)
	}
	for _, m := range s.missed {
		stop(m.head)
	}
	next.Through = later(next.Through, s.mark.Through)
	next.Schedules = s.listed(schedules, next.Through)
	moved := next.Through.Sub(s.mark.Through)
	switch {
	case s.mark.Through.IsZero(), moved >= markRefresh, !bytes.Equal(next.Schedules, s.mark.Schedules):
	case s.unmarked && moved > 0:
	default:
		return
	}
	asking, cancel := context.WithTimeout(ctx, markBudget)
	defer cancel()
	landed, ours, err := s.marks.MoveFireMark(asking, next)
	switch {
	case err != nil:
		// The next holder judges again from the older mark, and the claims refuse
		// it what was settled since.
		log.WarnContext(ctx, "scheduler_mark_not_moved", "error", err, "settled_through", next.Through,
			"detail", "how far the schedules are settled could not be written; the next tick writes it")
	case !ours:
		// ANOTHER NODE HOLDS THE DUTY, or held it since: this one starts again
		// from what that one settled.
		s.standings = nil
	default:
		next.Revision = landed
		s.mark, s.unmarked = next, len(s.waiting)+len(s.missed) > 0
	}
}

// listed is the schedules a mark at through stands for. Left out is one declared
// later than that, one past the most a mark names, and one that still owes a fire
// from before it, as an edit read once the mark had passed it can: the next holder
// judges each from an activation, never before it.
func (s *Scheduler) listed(schedules []judged, through time.Time) []byte {
	owes := map[FireMinute]bool{}
	owed := func(f dueFire) {
		if !f.at.After(through) {
			owes[f.entry.fireKey("", "").FireMinute] = true
		}
	}
	for _, f := range s.waiting {
		owed(f)
	}
	for _, m := range s.missed {
		owed(m.head)
	}
	return named(slices.DeleteFunc(slices.Clone(schedules), func(j judged) bool {
		return s.standings[j.id].since.After(through) || owes[j.entry.fireKey("", "").FireMinute]
	}))
}

// named is the schedules as a mark names them, by whose they are and their names,
// so one mark says the same on every node and the ones past the most it names are
// the last of that order.
func named(schedules []judged) []byte {
	slices.SortStableFunc(schedules, func(a, b judged) int {
		return cmp.Or(cmp.Compare(a.entry.Scope, b.entry.Scope), cmp.Compare(a.entry.ScopeID, b.entry.ScopeID),
			cmp.Compare(a.entry.Schedule.Name, b.entry.Schedule.Name))
	})
	var out []byte
	for _, j := range schedules[:min(len(schedules), coord.FireMarkSchedules)] {
		out = append(out, j.id...)
	}
	return out
}

func later(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}
