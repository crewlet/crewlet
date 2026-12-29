package queries

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/delegated"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// weekOf lists every row of eventType in the window before now, newest first, a page at a time.
// A fleet that did not answer whole, or a week past the bound, is an error: the source is then
// unread, never read in part as though whole.
func (s Sources) weekOf(ctx context.Context, now time.Time, eventType string, failed *bool) ([]store.EventRecord, error) {
	return s.spanOf(ctx, now.Add(-advisor.Window), now, eventType, failed)
}

// spanOf is every record of eventType in [since, until], newest first, read a
// page at a time; past the bound, or a node that did not answer, is an error.
// A read that need not hold the records folds them instead ([Sources.eachOf]).
func (s Sources) spanOf(ctx context.Context, since, until time.Time, eventType string,
	failed *bool) ([]store.EventRecord, error) {
	stream := s.streamOf(s.FleetTime.StartsAgedAt(), since, until, eventType, failed)
	stream.maxPages = maxFailedRunPages
	var rows []store.EventRecord
	for {
		rec, ok, err := stream.next(ctx)
		switch {
		case err != nil:
			return nil, err
		case !ok:
			return rows, nil
		}
		rows = append(rows, rec)
	}
}

// endedRuns is every executor run in the window that ended for memory or on its round cap, by
// agent handle, off the listing's `error_kind` tag, `tokens` and `calls`. A box's memory ceiling
// is in the run's payload alone, so it is read once per seat, off its newest such run.
func (s Sources) endedRuns(ctx context.Context, now time.Time) ([]advisor.EndedRun, error) {
	failed := true
	rows, err := s.weekOf(ctx, now, types.ExecutorCollected{}.EventType(), &failed)
	if err != nil {
		return nil, err
	}
	chart := s.chartHandles()
	ceilings := map[string]int64{}
	var out []advisor.EndedRun
	for _, rec := range rows {
		kind := rec.Tags["error_kind"]
		seat, charted := chart[rec.AgentID]
		if !charted || (kind != types.ExecutorErrorOutOfMemory && !advisor.EndedOnCap(kind)) {
			continue
		}
		run := advisor.EndedRun{Seat: seat.handle, Kind: kind, Turn: rec.Tags["turn_id"],
			Tokens: int64(rec.Tokens), Rounds: int64(rec.Calls)}
		if kind == types.ExecutorErrorOutOfMemory {
			ceiling, read := ceilings[seat.handle]
			if !read {
				if ceiling, err = s.memoryCeiling(ctx, rec.ID); err != nil {
					return nil, err
				}
				ceilings[seat.handle] = ceiling
			}
			run.MemoryBytes = ceiling
		}
		out = append(out, run)
	}
	return out, nil
}

// memoryCeiling is the box's memory ceiling one run's record names.
func (s Sources) memoryCeiling(ctx context.Context, id string) (int64, error) {
	rec, _, err := s.Events.ByID(ctx, id)
	if err != nil {
		return 0, fmt.Errorf("queries: read run %s: %w", id, err)
	}
	var run types.ExecutorCollected
	if err := json.Unmarshal(rec.Payload, &run); err != nil {
		return 0, fmt.Errorf("queries: decode run %s: %w", id, err)
	}
	return run.MemoryBytes, nil
}

// budgetStops is every turn in the window a token budget refused, by seat handle, oldest first.
// When its window resets is in the record's payload alone, so it is read once per stop: a
// refusal inside a window already read is that stop's.
func (s Sources) budgetStops(ctx context.Context, now time.Time) ([]advisor.BudgetStop, error) {
	return s.budgetStopsIn(ctx, now.Add(-advisor.Window), now)
}

// budgetStopsIn is [Sources.budgetStops] over [since, until].
func (s Sources) budgetStopsIn(ctx context.Context, since, until time.Time) ([]advisor.BudgetStop, error) {
	rows, err := s.spanOf(ctx, since, until, types.BudgetExhausted{}.EventType(), nil)
	if err != nil {
		return nil, err
	}
	slices.Reverse(rows)
	chart := s.chartHandles()
	covered := map[string]advisor.BudgetStop{}
	var out []advisor.BudgetStop
	for _, rec := range rows {
		seat, charted := chart[rec.AgentID]
		if !charted {
			continue
		}
		stop := advisor.BudgetStop{Seat: seat.handle, Turn: rec.Tags["turn_id"], At: rec.Time}
		if last, ok := covered[seat.handle]; ok && rec.Time.Before(last.Resets) {
			stop.Company, stop.Period, stop.Ceiling, stop.Resets = last.Company, last.Period, last.Ceiling, last.Resets
			out = append(out, stop)
			continue
		}
		full, _, err := s.Events.ByID(ctx, rec.ID)
		if err != nil {
			return nil, fmt.Errorf("queries: read budget refusal %s: %w", rec.ID, err)
		}
		var refused types.BudgetExhausted
		if err := json.Unmarshal(full.Payload, &refused); err != nil {
			return nil, fmt.Errorf("queries: decode budget refusal %s: %w", rec.ID, err)
		}
		stop.Company = refused.BudgetType == types.BudgetScopeOrg
		stop.Period, stop.Ceiling = refused.Period, int64(refused.MaxTokens)
		if resets, perr := time.Parse(time.RFC3339, refused.ResetsAt); perr == nil {
			//fleettime:local a window's end as the refusal named it, shown on a stall
			stop.Resets = resets
		}
		covered[seat.handle] = stop
		out = append(out, stop)
	}
	return out, nil
}

// uncheckedMerges is every merge request in the window before now a delegate
// allowed and the engine put to people because the target branch requires no
// check, read off the access log's verdicts, each request once.
func (s Sources) uncheckedMerges(ctx context.Context, now time.Time) ([]advisor.UncheckedMerge, error) {
	if s.Delegated == nil {
		return nil, nil
	}
	q := accessdomain.VerdictQuery{Kind: delegated.KindPRMerge, Verdict: delegated.Escalate,
		Since: now.Add(-advisor.Window).UTC(), Until: now.UTC(), Limit: accessdomain.MaxPageSize}
	seen := map[string]bool{}
	var out []advisor.UncheckedMerge
	for page := 0; ; page++ {
		if page == maxFailedRunPages {
			return nil, fmt.Errorf("queries: the week holds more than %d merge verdicts",
				accessdomain.MaxPageSize*maxFailedRunPages)
		}
		verdicts, err := s.Delegated.Verdicts(ctx, q, statelog.Freshness{Level: statelog.ReadStale})
		if err != nil {
			return nil, fmt.Errorf("queries: read the week's merge verdicts: %w", err)
		}
		for _, v := range verdicts.Rows {
			if seen[v.Request] || !slices.Contains(v.Overruled, delegated.UnmetNoChecks) {
				continue
			}
			seen[v.Request] = true
			// A SUBJECT THIS NODE'S KEYRING NO LONGER OPENS names no repository.
			subject, _, _, err := s.Delegated.OpenVerdict(v)
			if err != nil {
				continue
			}
			if merge, ok := s.mergeOf(subject); ok {
				merge.Request = v.Request
				out = append(out, merge)
			}
		}
		if verdicts.Next == "" {
			return out, nil
		}
		q.Cursor = verdicts.Next
	}
}

// mergeOf is the merge that a verdict's subject names (builtin.RequestSubject): of a Gitlet
// change by its reference (web!42), or of one by its address at a code host of the company's.
// False for any other, a host that is no longer connected among them, since nobody can be
// led to the repository there.
func (s Sources) mergeOf(subject string) (advisor.UncheckedMerge, bool) {
	rest, ok := strings.CutPrefix(subject, "merge ")
	if !ok {
		return advisor.UncheckedMerge{}, false
	}
	said, _, _ := strings.Cut(rest, " at ")
	if said = strings.TrimSpace(said); strings.Contains(said, "://") {
		if s.CodeChanges == nil {
			return advisor.UncheckedMerge{}, false
		}
		c, ok := s.CodeChanges.Change(said)
		return advisor.UncheckedMerge{Change: c.Address, Repo: c.Path, Host: c.Host, Page: c.RepositoryPage}, ok
	}
	name, _, found := strings.Cut(said, "!")
	return advisor.UncheckedMerge{Change: said, Repo: name}, found && name != ""
}

// waitingWakes is each agent seat's wakes queued now, by handle, where its
// holder reported them.
func (s Sources) waitingWakes() map[string]int {
	if s.State == nil {
		return nil
	}
	out := map[string]int{}
	for id, seat := range s.chartHandles() {
		if overlay := s.State.AgentOverlay(id); overlay != nil && overlay.Waiting != nil {
			out[seat.handle] = overlay.Waiting.Priority + overlay.Waiting.Background
		}
	}
	return out
}
