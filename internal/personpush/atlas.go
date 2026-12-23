package personpush

import (
	"slices"

	"github.com/crewlet/crewlet/internal/atlas"
)

// Drift is what a newer report in the atlas contradicts of the person's own
// word: a fact or a relation they set or confirmed. The atlas shows both and
// settles neither, so whoever said it is who can.
//
// UNDATED: the atlas dates it by the newest report, and the same report made
// again every day is one thing to settle.
func Drift(waits atlas.ReviewItem) Item {
	item := Item{Source: SourceAtlas, ID: waits.ID, Group: GroupNeedsYou,
		Title: waits.Entry.Name + ": a newer report differs from what you set",
		Text:  "A newer report says otherwise about a relation you set.",
		Open:  condition("atlas-drift-" + waits.ID)}
	if waits.Fact == nil {
		return item
	}
	item.Text = "You set " + quoted(waits.Fact.Value.Text) + ", and a newer report says otherwise."
	others := waits.Fact.Others
	if i := slices.IndexFunc(others, func(c atlas.Claimed) bool { return !c.Denied && c.Value.Text != "" }); i >= 0 {
		item.Text = "You set " + quoted(waits.Fact.Value.Text) + ". A newer report says " +
			quoted(others[i].Value.Text) + "."
	}
	return item
}

// quoted is a value as a sentence quotes it.
func quoted(value string) string { return `"` + value + `"` }
