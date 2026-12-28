package growth

import (
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/period"
)

// The bounds of a report tool's answer.
const (
	// ReportDefaultRows is a report's rows when the call names no limit.
	ReportDefaultRows = 200
	// ReportMaxRows is the most rows one answer carries: 2,000 rows of about
	// ten short columns stays under a tool result's bound, and a model reasons
	// over a few thousand rows at most. Larger questions aggregate.
	ReportMaxRows = 2000
)

// Range is a named date range a report call may give instead of dates.
type Range string

// The named ranges, each cut in the account's own zone.
const (
	RangeYesterday   Range = "yesterday"
	RangeLast7Days   Range = "last_7_days"
	RangeLast28Days  Range = "last_28_days"
	RangeMonthToDate Range = "month_to_date"
)

// Ranges is every named range.
func Ranges() []Range {
	return []Range{RangeYesterday, RangeLast7Days, RangeLast28Days, RangeMonthToDate}
}

// Valid reports whether r is a named range.
func (r Range) Valid() bool { return slices.Contains(Ranges(), r) }

// Days are a report's first and last day, inclusive, as dates in zone.
type Days struct {
	Start, End string
	Zone       *time.Location
}

// Resolve is r's days at now in zone: an account's day is its own zone's,
// never the company's clock or the host's. Yesterday and the trailing ranges
// end yesterday, the last complete day; month_to_date ends today.
func (r Range) Resolve(now time.Time, zone *time.Location) (Days, error) {
	if zone == nil {
		return Days{}, fmt.Errorf("growth: a range is cut in the account's zone, and none was given")
	}
	today := period.At(period.Day, now, zone)
	yesterday := today.Shift(-1)
	label := func(w period.Window) string { return w.Start.Format(time.DateOnly) }
	switch r {
	case RangeYesterday:
		return Days{Start: label(yesterday), End: label(yesterday), Zone: zone}, nil
	case RangeLast7Days:
		return Days{Start: label(today.Shift(-7)), End: label(yesterday), Zone: zone}, nil
	case RangeLast28Days:
		return Days{Start: label(today.Shift(-28)), End: label(yesterday), Zone: zone}, nil
	case RangeMonthToDate:
		return Days{Start: label(period.At(period.Month, now, zone)), End: label(today), Zone: zone}, nil
	}
	return Days{}, fmt.Errorf("growth: %q is not a named range", r)
}

// EmptyReason says why a report has no rows, so an empty answer is never
// read as zero.
type EmptyReason string

// EmptyNoData is a report with nothing in its days; a vendor's own reason is
// passed as written.
const EmptyNoData EmptyReason = "no_data_in_range"

// RowLimit is the rows a call asked for, held to [ReportMaxRows], and
// [ReportDefaultRows] for none.
func RowLimit(asked int) int {
	switch {
	case asked <= 0:
		return ReportDefaultRows
	case asked > ReportMaxRows:
		return ReportMaxRows
	}
	return asked
}
