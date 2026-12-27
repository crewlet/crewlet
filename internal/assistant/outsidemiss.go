package assistant

import (
	"slices"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/outside"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/words"
)

// THE MISS SIGNAL (ADR-0061): an answer that sends the person to a vendor in
// words, with no link card or plan step of that vendor in its segment, is
// handed back once to add the page, and a miss that stays is recorded.

// linkedByLocked notes the vendors card links in this segment, under t.mu.
func (t *turn) linkedByLocked(card wire.Card) {
	if t.linked == nil {
		t.linked = map[string]bool{}
	}
	if o := card.OpenOutside; o != nil {
		t.linked[o.Integration] = true
	}
	if p := card.Plan; p != nil {
		for _, s := range p.Steps {
			if s.Outside != nil {
				t.linked[s.Outside.Integration] = true
			}
		}
	}
	for _, o := range []*wire.Outside{outsideOfTable(card.Table), outsideOfEntity(card.Entity)} {
		if o == nil {
			continue
		}
		for _, v := range t.svc.vendors() {
			if v.Allows(o.URL, nil) {
				t.linked[v.Kind] = true
			}
		}
	}
}

func outsideOfTable(c *wire.TableCard) *wire.Outside {
	if c == nil {
		return nil
	}
	return c.Outside
}

func outsideOfEntity(c *wire.EntityCard) *wire.Outside {
	if c == nil {
		return nil
	}
	return c.Outside
}

// unlinked are the vendors the segment's answer sends the person to in words
// with no link of theirs in the segment.
func (t *turn) unlinked() []string {
	answer := t.answerText()
	t.mu.Lock()
	defer t.mu.Unlock()
	vendors := t.svc.vendors()
	return slices.DeleteFunc(vendors.Mentions(answer), func(kind string) bool {
		named, _ := vendors.Vendor(kind)
		return slices.ContainsFunc(vendors, func(v outside.Vendor) bool { return t.linked[v.Kind] && v.Same(named) })
	})
}

// reviewOutside is the loop's review of the answer ([toolloop.Config.Review]):
// the engine's sentence asking for the missing links, or "" for none. The
// person never sees it.
func (t *turn) reviewOutside(string) string {
	missed := t.unlinked()
	if len(missed) == 0 {
		return ""
	}
	names, vendors := make([]words.Said, 0, len(missed)), t.svc.vendors()
	for _, kind := range missed {
		if v, ok := vendors.Vendor(kind); ok {
			names = append(names, words.Said(v.Home().Label[0]))
		}
	}
	return "Your answer sends the person to " + words.And(names) + " without a link. Add the page " +
		"with " + catalog.OpenOutsideTool + ", or say in one sentence that no link exists."
}

// outsideUnlinked is what a completed segment's answer still sent the person
// to in words, counted once per vendor; nil for any other end.
func (t *turn) outsideUnlinked(state wire.TurnState) []string {
	if state != wire.TurnCompleted || t.briefing() {
		return nil
	}
	missed := t.unlinked()
	for _, kind := range missed {
		t.svc.metrics.Add(metrics.AssistantOutsideUnlinked, 1, metrics.Attrs{"integration": kind})
	}
	return missed
}

// review is the loop's review of a segment's answer: none for a brief, whose
// answer is its card.
func (t *turn) review() func(string) string {
	if t.briefing() {
		return nil
	}
	return t.reviewAnswer
}
