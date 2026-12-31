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

// THE PAGES SAY WHAT ONE FIRM MAY SEND WHILE THE MAIL DOMAIN IS YOUNG: what that begins with, each step, the day
// from which a company without a budget has its whole fifth, and the one from which a larger budget counts in full.
// Whoever writes a larger budget for one customer goes by these figures, and would look for a fault that isn't there.
// And how few addresses use up what all new writers have on its first day, by which an operator knows how far it reaches.
//
// Mutation: change what a young domain begins with, how often that rises or where it ends, a domain's part of
// the day, what its new writers have, what one outsider or all new writers have, or one of the figures on a
// page; or never end the slow start.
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
	// The budgets of a company that writes none. internal/config has the guide say them.
	const received, sent = 200, 1000
	whole, wholeFrom := firm(math.MaxInt32, received, sent), int64(-1)
	var steps []string
	days, before := int64(0), 0
	for ; ; days++ {
		ceiling, over := slowly(days)
		if over {
			break
		}
		if days > 1000 {
			t.Fatalf("after %d days on which it sent a mail domain is still young", days)
		}
		if ceiling != before {
			steps, before = append(steps, fmt.Sprint(firm(days, math.MaxInt32, math.MaxInt32))), ceiling
		}
		if wholeFrom < 0 && firm(days, received, sent) == whole {
			wholeFrom = days
		}
	}
	first, _ := slowly(0)
	last, words := len(steps)-1, map[int64]string{2: "two", 3: "three", 4: "four", 5: "five", 10: "ten"}
	every, young := words[days/int64(len(steps))], words[int64(firm(0, received, sent))]
	half := ShareNew.Of(int64(first)) // what all new writers have on the first day
	addresses, domains := words[partOf(half, 1, fromOutsider)], words[partOf(half, 1, fromUnknownDomain)]
	for page, says := range map[string][]string{
		"docs/concepts/email.md": {
			fmt.Sprintf("| %d emails a day from writers no agent has answered yet.", fromUnknownDomain),
			fmt.Sprintf("and never under %d |", fromUnknownDomain),
			fmt.Sprintf("| %d a day, and half as many more after every %s days on which it sent. After %d such days", first, every, days),
			fmt.Sprintf("The fifth begins at %s.", young),
			fmt.Sprintf("has sent on %d days", days),
			fmt.Sprintf(" %s and %s emails, the next after every %s days on which it sent", strings.Join(steps[:last], ", "), steps[last], every),
			fmt.Sprintf("sets no budget it is %d from %d such days on", whole, wholeFrom),
			fmt.Sprintf("that is %d emails, half of its %d, and %s addresses with %s emails each are enough: "+
				"at a mail service such as Gmail, or at %s domains", half, first, addresses, words[fromOutsider], domains),
		},
		"docs/guides/email.md": {
			fmt.Sprintf("begins with %d a day", first),
			fmt.Sprintf("and %s more from those no agent has answered yet", words[fromUnknownDomain]),
			fmt.Sprintf("is %d of %d, but begins at %s a day", whole, received, young),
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
