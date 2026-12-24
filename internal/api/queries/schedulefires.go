package queries

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/schedule"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// firesPage is how many fires one read of the week takes, and so the most turns
// the tracker, the pages and the code host are asked about at once. A thousand,
// since each page is four questions, each a request between nodes where the estate
// is another's: measured over a week of 806,400 fires, 200 a page takes a fifth
// longer, 2,000 saves no more, and none holds more than 8 MiB.
const firesPage = 1000

// firesFor bounds the read of the week's fires, whose length is the company's to
// set: past it the source is unread, and the ones read after it still have their
// time. Ninety seconds, of the five minutes a reading has (duty.ObserveFor) and the
// half of it the other sources take at worst: the week [firesPage] was measured over
// takes 49 on the node that holds the data.
const firesFor = 90 * time.Second

// fireSettles is how long a fire's turn is given to finish before its fire is
// counted: a turn still running has not moved anything yet, so counting its
// fire as moving nothing would be false advice. Aged on the fleet's time from
// the send's stamp ([schedule.Run.FiredAt]), so no node counts it early.
const fireSettles = time.Hour

// The tracker's, the pages' and the code host's reads of which turns moved
// work there.
type (
	trackerMoves interface {
		TurnsMoved(ctx context.Context, q worklet.TurnsMovedQuery) (map[string]bool, error)
	}
	pageMoves interface {
		TurnsMovedPages(ctx context.Context, q doclet.TurnsMovedQuery) (map[string]bool, error)
	}
	codeMoves interface {
		TurnsMovedCode(ctx context.Context, q gitlet.TurnsMovedQuery) (map[string]bool, error)
	}
)

// movesOf is one half's read of which of a set of turns moved work there.
type movesOf func(ctx context.Context, turns []string) (map[string]bool, error)

// scheduleFires is how many fires each schedule had in the window before now, and
// how many of them moved work, counting those that settled and whose turn is
// known: read from what the turn wrote to the tracker, the pages and the code
// host, never from the turn's own account of itself. A company whose tracker is a
// vendor's is not judged: its fires are none. Settled is judged on the run's fleet
// reading ([advisor.FleetReading]), never on now.
//
// COUNTED A PAGE AT A TIME and no fire kept: what is held grows with the schedules,
// never with how often they ran. A week not counted whole within [firesFor] is an
// error, never a share of the part that was.
func (s Sources) scheduleFires(ctx context.Context, now time.Time) ([]advisor.ScheduleFire, error) {
	if s.Usage == nil {
		return nil, errors.New("queries: no usage half to read the schedules' fires from")
	}
	halves, judged, err := s.moveReads()
	if err != nil || !judged {
		return nil, err
	}
	ctx, cancel := context.WithTimeoutCause(ctx, firesFor,
		fmt.Errorf("the week's fires were not counted within %d seconds", int(firesFor/time.Second)))
	defer cancel()
	fleet, chart := advisor.FleetReading(s.FleetTime), s.chartHandles()
	type schedule struct{ seat, unit, name string }
	tallies := map[schedule]advisor.ScheduleFire{}
	err = s.weekOfFires(ctx, now, func(page []usage.ScheduleRun) error {
		var turns []string
		var of []schedule // the schedule of each turn
		for _, r := range page {
			if r.TurnID == "" || !r.FiredAt.Older(fleet, fireSettles) {
				continue
			}
			k := schedule{name: r.Name}
			switch types.ScheduleScope(r.ScopeType) {
			case types.ScheduleScopeRole:
				k.seat = chart[r.ScopeID].handle
			case types.ScheduleScopeUnit:
				k.unit = r.ScopeID
			}
			if k.seat == "" && k.unit == "" {
				continue // a seat the chart no longer holds
			}
			turns, of = append(turns, r.TurnID), append(of, k)
		}
		if len(turns) == 0 {
			return nil
		}
		moved := map[string]bool{}
		for _, read := range halves {
			some, rerr := read(ctx, turns)
			if rerr != nil {
				return rerr
			}
			maps.Copy(moved, some)
		}
		for i, k := range of {
			t := tallies[k]
			t.Seat, t.Unit, t.Name = k.seat, k.unit, k.name
			t.Runs++
			if moved[turns[i]] {
				t.Moved++
			}
			tallies[k] = t
		}
		return nil
	})
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("%w (%w)", context.Cause(ctx), err)
		}
		return nil, err
	}
	return slices.SortedFunc(maps.Values(tallies), func(a, b advisor.ScheduleFire) int {
		return cmp.Or(cmp.Compare(a.Seat, b.Seat), cmp.Compare(a.Unit, b.Unit), cmp.Compare(a.Name, b.Name))
	}), nil
}

// moveReads is the read of each half this company runs on the engine, and
// false when its tracker is a vendor's. A wiki or code host that is not the
// engine's has no rows to read; its writers are left out by the advisor.
func (s Sources) moveReads() ([]movesOf, bool, error) {
	var out []movesOf
	switch kept, err := keptHere(s.Work); {
	case err != nil:
		return nil, false, err
	case !kept:
		return nil, false, nil
	}
	tracker, ok := s.Work.(trackerMoves)
	if !ok {
		return nil, false, errors.New("queries: this node reads no tracker for what the fires' turns wrote")
	}
	out = append(out, func(ctx context.Context, turns []string) (map[string]bool, error) {
		return tracker.TurnsMoved(ctx, worklet.TurnsMovedQuery{Turns: turns, Level: statelog.ReadStale})
	})
	switch kept, err := keptHere(s.Pages); {
	case err != nil:
		return nil, false, err
	case kept:
		pages, served := s.Pages.(pageMoves)
		if !served {
			return nil, false, errors.New("queries: this node reads no pages for what the fires' turns wrote")
		}
		out = append(out, func(ctx context.Context, turns []string) (map[string]bool, error) {
			return pages.TurnsMovedPages(ctx, doclet.TurnsMovedQuery{Turns: turns, Level: statelog.ReadStale})
		})
	}
	if s.Code == nil {
		return out, true, nil
	}
	reads, err := s.Code.CodeReads()
	var notFound *NotFound
	switch {
	case errors.As(err, &notFound):
		return out, true, nil
	case err != nil:
		return nil, false, err
	}
	host, ok := reads.(codeMoves)
	if !ok {
		return nil, false, errors.New("queries: this node reads no code for what the fires' turns wrote")
	}
	out = append(out, func(ctx context.Context, turns []string) (map[string]bool, error) {
		return host.TurnsMovedCode(ctx, gitlet.TurnsMovedQuery{Turns: turns, Level: statelog.ReadStale})
	})
	return out, true, nil
}

// scheduleSkips is how many scheduled runs the dispatch ledger skipped in the
// window before now, by schedule and runner: while its seat was paused, or missed
// past the catch-up window. A fire skipped while the company was held
// (`skipped_held`) is neither: no seat was paused and nobody in the company can
// act on it, so the advisor never reads it.
func (s Sources) scheduleSkips(ctx context.Context, now time.Time) ([]advisor.ScheduleSkip, error) {
	if s.Usage == nil {
		return nil, errors.New("queries: no usage half to read the schedules' skipped runs from")
	}
	chart := s.chartHandles()
	var out []advisor.ScheduleSkip
	for _, outcome := range []schedule.Outcome{schedule.OutcomeSkippedPaused, schedule.OutcomeSkippedCatchup} {
		runs, err := s.Usage.ScheduleSkips(ctx, usage.ScheduleSkipsQuery{From: weekBefore(now), To: now, Outcome: string(outcome)})
		if err != nil {
			return nil, fmt.Errorf("queries: count the week's schedule runs %s: %w", outcome, err)
		}
		for _, r := range runs {
			skip := advisor.ScheduleSkip{Name: r.Name, Paused: outcome == schedule.OutcomeSkippedPaused, Runs: r.Count}
			if seat, ok := chart[r.Target]; ok {
				skip.Target = seat.handle
			}
			switch types.ScheduleScope(r.ScopeType) {
			case types.ScheduleScopeRole:
				seat, ok := chart[r.ScopeID]
				if !ok || seat.handle == "" {
					continue
				}
				skip.Seat = seat.handle
				if skip.Target == "" {
					skip.Target = seat.handle
				}
			case types.ScheduleScopeUnit:
				skip.Unit = r.ScopeID
			default:
				continue
			}
			out = append(out, skip)
		}
	}
	return out, nil
}

// weekBefore is where the window that ends now starts.
func weekBefore(now time.Time) time.Time {
	//fleettime:local a display window: which week of runs the advisor reads, never an age it judges
	return now.Add(-advisor.Window)
}

// weekOfFires hands take every fire sent in the window before now, newest first, a
// page at a time back to the window's start.
func (s Sources) weekOfFires(ctx context.Context, now time.Time, take func([]usage.ScheduleRun) error) error {
	since := weekBefore(now)
	q := usage.ScheduleRunsQuery{Outcome: string(schedule.OutcomeFired), Limit: firesPage}
	for {
		runs, more, err := s.Usage.ScheduleRuns(ctx, q)
		if err != nil {
			return fmt.Errorf("queries: read the week's fires: %w", err)
		}
		if len(runs) == 0 {
			return nil
		}
		last := runs[len(runs)-1]
		in := slices.DeleteFunc(runs, func(r usage.ScheduleRun) bool {
			at := r.FiredAt.Shown()
			return at.Before(since) || at.After(now)
		})
		if err := take(in); err != nil {
			return err
		}
		if !more || last.FiredAt.Shown().Before(since) {
			return nil
		}
		q.BeforeAt, q.BeforeKey = last.FiredAt.Shown(), last.Key()
	}
}
