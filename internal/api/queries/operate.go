package queries

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/tokens"
	"github.com/crewlet/crewlet/internal/usage"
)

// The operate surface's reads (internal/api's operate.go): answers this package
// already gives, narrowed to what runs the company and never what is in it.
// Exported for that surface alone, which asks as no principal.

// OperateFleet is the fleet answer ([Sources.fleet]) whole: nodes, the seats
// each holds by handle, and the revision each runs. No content.
func (s Sources) OperateFleet(ctx context.Context) (any, error) {
	return s.fleet(ctx, Params{})
}

// IntegrationState is one integration tool's state as the operate surface
// answers it: the roll-up's key, state and label, never the surface's ids,
// addresses or the vendor's own words.
type IntegrationState struct {
	Key   string                `json:"key"`
	State integration.ToolState `json:"state"`
	Label string                `json:"label"`
}

// IntegrationStates is every integration tool's roll-up, from the one answer
// the dashboard's integrations screen reads ([Sources.integrations]).
func (s Sources) IntegrationStates(ctx context.Context) ([]IntegrationState, error) {
	answer, err := s.integrations(ctx, Params{})
	if err != nil {
		return nil, err
	}
	body, _ := answer.(map[string]any)
	rollups, _ := body["tools"].([]integration.ToolRollup)
	out := make([]IntegrationState, 0, len(rollups))
	for _, r := range rollups {
		out = append(out, IntegrationState{Key: r.Key, State: r.State, Label: r.Label})
	}
	return out, nil
}

// UsageDay is one company day's model usage, every seat and person summed.
type UsageDay struct {
	Day string `json:"day"`
	tokens.Bucket
}

// CompanyUsage is the company's model usage per company day over a window.
type CompanyUsage struct {
	Since string     `json:"since"`
	Until string     `json:"until"`
	Days  []UsageDay `json:"days"`
}

// DailyUsage is the company's usage per day over the window `days` or `since`
// and `until` name ([Sources.spendWindowOf]'s rules, `seat` aside): one row per
// day that has any, oldest first. It names no seat.
func (s Sources) DailyUsage(ctx context.Context, query url.Values) (CompanyUsage, error) {
	if s.Usage == nil {
		return CompanyUsage{}, fmt.Errorf("%w: this node reads no usage domain", ErrUnavailable)
	}
	window := url.Values{}
	for _, key := range []string{"days", "since", "until"} {
		if query.Has(key) {
			window.Set(key, query.Get(key))
		}
	}
	w, err := s.spendWindowOf(FromQuery(window))
	if err != nil {
		return CompanyUsage{}, err
	}
	spent, _, err := s.spendCells(ctx, w)
	if err != nil {
		return CompanyUsage{}, err
	}
	byDay := map[string]*tokens.Bucket{}
	for _, c := range spent {
		b, ok := byDay[c.Day]
		if !ok {
			b = &tokens.Bucket{}
			byDay[c.Day] = b
		}
		b.Merge(c.Bucket)
	}
	out := CompanyUsage{Since: w.Range.First.Label, Until: w.Range.Last.Label,
		Days: make([]UsageDay, 0, len(byDay))}
	for day, b := range byDay {
		out.Days = append(out.Days, UsageDay{Day: day, Bucket: *b})
	}
	slices.SortFunc(out.Days, func(a, b UsageDay) int { return cmp.Compare(a.Day, b.Day) })
	return out, nil
}

// UsageTotals is every node-day's meters the replicated estate holds, summed
// (internal/usage's [usage.MeterTotals]) and the usage log position the copy
// that summed them had applied.
func (s Sources) UsageTotals(ctx context.Context) (usage.Totals, error) {
	if s.Usage == nil {
		return usage.Totals{}, fmt.Errorf("%w: this node reads no usage domain", ErrUnavailable)
	}
	m, err := s.Usage.MeterTotals(ctx)
	if err != nil {
		return usage.Totals{}, usageErr(err)
	}
	return m, nil
}

// NextScheduleFire is the soonest instant any of the company's schedules fires
// next ([Sources.ConfiguredSchedules]), and false when none will: no company,
// no schedule, or none enabled.
func (s Sources) NextScheduleFire() (time.Time, bool) {
	var next time.Time
	for _, row := range s.ConfiguredSchedules() {
		if row.NextRun.IsZero() {
			continue
		}
		if next.IsZero() || row.NextRun.Before(next) {
			next = row.NextRun
		}
	}
	return next, !next.IsZero()
}
