package book

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// hasSent is a book in which the mail domain has sent on so many days before today, and no more.
type hasSent struct {
	View
	days int64
}

func (v hasSent) Counts(scope, name string) ([]Count, error) {
	if v.days == 0 || name != CounterDays {
		return nil, nil
	}
	return []Count{{Scope: scope, Counter: name, Period: period.Day, Label: "2026-12-06", Used: v.days}}, nil
}

// THE PAGES SAY WHAT ONE FIRM MAY SEND WHILE THE MAIL DOMAIN IS YOUNG: each step, the day from which a company
// without a budget has its whole fifth, and the one from which a larger budget counts in full. Whoever writes
// a larger budget for one customer goes by these figures, and would look for a fault that isn't there.
//
// Mutation: change what a young domain begins with, how often that rises or where it ends, a domain's part of
// the day, or one of the figures on a page.
func TestThePagesSayWhatOneFirmMaySend(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.December, 7, 9, 0, 0, 0, time.UTC)
	// firm is what the outsiders of one domain have together under these budgets for a day.
	firm := func(days int64, received, sent int) int {
		n := &numbers{v: hasSent{days: days}, l: Limits{Now: now, Domain: "agents.example.com", Received: aDay(received), Sent: aDay(sent)}}
		for i, p := range period.Periods {
			n.l.Windows[i] = period.At(p, now, time.UTC)
		}
		most, capped, err := n.fromDomain()
		if err != nil || !capped {
			t.Fatalf("after %d days one firm has a limit (%t): %v", days, capped, err)
		}
		return most
	}
	first, _ := slowly(0)
	every := int64(1) // so many days on which it sent make the next step
	for next, _ := slowly(every); next == first; next, _ = slowly(every) {
		every++
	}
	// The budgets of a company that writes none (internal/config).
	const received, sent = 200, 1000
	whole, days, wholeFrom, steps := firm(math.MaxInt32, received, sent), int64(0), int64(-1), []string{}
	for ; ; days++ {
		if _, over := slowly(days); over {
			break
		}
		if days%every == 0 {
			steps = append(steps, fmt.Sprint(firm(days, math.MaxInt32, math.MaxInt32)))
		}
		if wholeFrom < 0 && firm(days, received, sent) == whole {
			wholeFrom = days
		}
	}
	last, spoken := len(steps)-1, map[int64]string{2: "two", 3: "three", 4: "four"}[every]
	for page, says := range map[string][]string{
		"docs/concepts/email.md": {
			fmt.Sprintf("| %d a day, and half as many more after every %s days on which it sent. After %d such days", first, spoken, days),
			fmt.Sprintf("has sent on %d days", days),
			fmt.Sprintf(" %s and %s emails, the next after every %s days on which it sent", strings.Join(steps[:last], ", "), steps[last], spoken),
			fmt.Sprintf("sets no budget it is %d from %d such days on", whole, wholeFrom),
		},
		"docs/guides/email.md": {
			fmt.Sprintf("is %d of %d", whole, received),
			fmt.Sprintf("After %d days on which your agents sent something it is the whole %d", wholeFrom, whole),
			fmt.Sprintf("in full after %d such days", days),
		},
	} {
		body, err := os.ReadFile(filepath.Join(sourcetree.Root(t), filepath.FromSlash(page)))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range says {
			if !strings.Contains(string(body), want) {
				t.Errorf("%s doesn't say %q", page, want)
			}
		}
	}
}
