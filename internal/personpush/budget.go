package personpush

import (
	"cmp"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
)

// Stopped is a token limit that stops work and that the person told of it can
// raise: one agent seat's own, or the company's.
type Stopped struct {
	// Handle and Name are the seat's, both empty for the company's limit,
	// which stops every agent.
	Handle, Name string

	// Windows are the limit's calendar windows.
	Windows []types.BudgetWindow
}

// Budget is a spent limit as its person is told it; false for one that is not
// turning work away. A LIMIT TELLS ONCE IT HAS STOPPED SOMETHING, so a seat
// with nothing to do rings nobody's phone by ending its day at its limit.
//
// UNDATED: a window keeps when it last turned work away, not when it first did.
func Budget(s Stopped) (Item, bool) {
	// THE WINDOW WAITED ON LONGEST, where several are spent: naming an earlier
	// one would say work starts again when it does not.
	var spent *types.BudgetWindow
	for i := range s.Windows {
		w := &s.Windows[i]
		if w.State != types.BudgetRefusing || w.RefusedAt == "" || w.Limit == nil {
			continue
		}
		// The windows come shortest first, so the longer of two that end
		// together is the later.
		if spent == nil || !endOf(w).Before(endOf(spent)) {
			spent = w
		}
	}
	if spent == nil {
		return Item{}, false
	}
	item := Item{
		Source: SourceBudgets, ID: "company", Group: GroupNeedsYou, Mark: int64(*spent.Limit),
		Title: "Every agent has stopped",
		Text: "The company's token limit for " + thisPeriod(spent.Period) + " is spent. Work starts again when the " +
			spent.Period + " ends, or when you raise the limit.",
		Open: addressOf(conditionAddress, "org-budget"),
	}
	if s.Handle != "" {
		item.ID = "seat/" + s.Handle
		item.Title = cmp.Or(s.Name, s.Handle) + " has stopped"
		item.Text = "Its token limit for " + thisPeriod(spent.Period) + " is spent. It starts again when the " +
			spent.Period + " ends, or when you raise the limit."
		item.Open = addressOf(seatAddress, s.Handle)
	}
	// ANOTHER WINDOW IS ANOTHER STOP, and a limit raised and spent again a
	// higher mark on the same one.
	item.ID += "/" + spent.Window
	return item, true
}

// endOf is when a window's allowance comes back.
func endOf(w *types.BudgetWindow) time.Time {
	at, err := time.Parse(time.RFC3339, w.ResetsAt)
	if err != nil {
		return time.Time{}
	}
	return at
}

// thisPeriod is a window's span as a sentence says it.
func thisPeriod(period string) string {
	if period == "day" {
		return "today"
	}
	return "this " + period
}
