package toolloop

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/providers/llm"
)

// DaySpend is what a loop's charges counted in one budget day: the label of
// the day window its meter cut ([SpendOutcome.Day]), the tokens charged there
// and how many charges landed there. A record of the spend carries one per
// day charged, so usage counts each token in the day its budget counted it in
// (ADR-0020), a phase running across midnight included.
type DaySpend struct {
	Day     string
	Usage   llm.Usage
	Charges int
}

// MaxSpendDays bounds the days one record carries: one more than the most days
// the longest budget window covers (a month's 31), so every day a window still
// open can count stays exact, and the one more holds what [FoldDays] folds.
// Computed from the periods, so a longer period moves it. Each entry is about
// 230 bytes of a record's payload.
var MaxSpendDays = maxSpendDays()

func maxSpendDays() int {
	most := 0
	for _, p := range period.Periods {
		most = max(most, p.MostDays())
	}
	return most + 1
}

// addDay counts u, charged in day, into days, kept in label order: day labels
// sort in calendar order. A charge naming no day, from a loop with no meter
// (tests alone run one), is counted in none.
func addDay(days []DaySpend, day string, u llm.Usage) []DaySpend {
	return addCharges(days, DaySpend{Day: day, Usage: u, Charges: 1})
}

// mergeDays adds every day of from into into.
func mergeDays(into, from []DaySpend) []DaySpend {
	for _, d := range from {
		into = addCharges(into, d)
	}
	return into
}

func addCharges(days []DaySpend, add DaySpend) []DaySpend {
	if add.Day == "" {
		return days
	}
	i, found := slices.BinarySearchFunc(days, add.Day, func(d DaySpend, day string) int {
		return strings.Compare(d.Day, day)
	})
	if !found {
		days = slices.Insert(days, i, DaySpend{Day: add.Day})
	}
	days[i].Usage = plus(days[i].Usage, add.Usage)
	days[i].Charges += add.Charges
	return days
}

// plus is a and b summed, the estimate flag dropped: a day's figure is the
// charges' own.
func plus(a, b llm.Usage) llm.Usage {
	return llm.Usage{
		Input: a.Input + b.Input, Output: a.Output + b.Output,
		CacheRead: a.CacheRead + b.CacheRead, CacheWrite: a.CacheWrite + b.CacheWrite,
	}
}

// FoldDays bounds days, in label order, to [MaxSpendDays], and reports whether
// it folded. Past the bound the OLDEST days are folded into one entry on the
// newest of them: the newest stay exact, being the days a window still open
// counts, and the folded spend lands a day or more late in a day every window
// holding it has left. Folding into the newest day instead would charge an
// open window with spend from days it never held.
func FoldDays(days []DaySpend) ([]DaySpend, bool) {
	if len(days) <= MaxSpendDays {
		return days, false
	}
	cut := len(days) - MaxSpendDays + 1
	folded := DaySpend{Day: days[cut-1].Day}
	for _, d := range days[:cut] {
		folded.Usage = plus(folded.Usage, d.Usage)
		folded.Charges += d.Charges
	}
	return append([]DaySpend{folded}, days[cut:]...), true
}
