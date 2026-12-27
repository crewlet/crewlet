package assistant

import (
	"regexp"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// THE PLAN MISS SIGNAL (ADR-0184): an answer that drew a vendor page or
// prepared a change, and tells the person to verify it, wait or take another
// step, with no plan in its turn, is handed back once in the same review
// round as a missing link, and a miss that stays is recorded.

// planNote is the engine's sentence for a missing plan; the person never
// sees it.
var planNote = "This goal takes several steps: draw it as a plan with " + catalog.StartPlanTool +
	", or say in one sentence why it is a single step."

// stepAfter matches a sentence that leaves the person something after this
// step: to verify it, to wait, or a numbered second step. A fixed matcher,
// no model.
var stepAfter = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?im)` +
		// verify it
		`\b(verify|confirm (that|it|the)|make sure|double-check|check (that|whether|it|its|the|back)|` +
		`you('ll| will| should) see|look for)\b|` +
		// wait
		`\b(wait (for|until|a|on)|once (it|the|they|that|this)|after (it|the|that|this) (is|has|runs|finishes|completes|passes|lands|propagates)|` +
		`in (a few|\d+|one|two|three|24|48|72) (minutes?|hours?|days?)|come back|later today|tomorrow)\b|` +
		// a numbered second step
		`(^|\n)\s*(2[.)]|step 2)\s`)
})

// sequence matches a sentence's word that orders a step after another, and
// the word after it.
var sequence = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?i)(^|[.;:!?]\s+|,\s*)(then|next|after that|afterwards|finally),?\s+(\w+)`)
})

// moves are words that walk a page rather than take a step: "then click
// Settings" is the same step, which the link miss already reads.
var moves = map[string]bool{"click": true, "open": true, "go": true, "select": true, "press": true,
	"choose": true, "tap": true, "scroll": true, "expand": true, "pick": true}

// stepsAfter reports whether answer leaves the person a step after this one.
func stepsAfter(answer string) bool {
	if stepAfter().MatchString(answer) {
		return true
	}
	for _, m := range sequence().FindAllStringSubmatch(answer, -1) {
		if !moves[strings.ToLower(m[3])] {
			return true
		}
	}
	return false
}

// cardsOfStepLocked notes what card says of the segment's steps, under t.mu:
// a vendor page drawn, a change prepared, or a plan.
func (t *turn) cardsOfStepLocked(card wire.Card) {
	switch {
	case card.OpenOutside != nil:
		t.drewPage = true
	case card.Proposal != nil:
		t.prepared = true
	case card.Plan != nil:
		t.planned = true
	}
}

// planMissed reports whether the segment's answer leaves a multi-step goal
// without a plan: it drew a vendor page or prepared a change, the turn drew
// no plan, and the answer tells the person to verify, wait or do more.
func (t *turn) planMissed() bool {
	answer := t.answerText()
	t.mu.Lock()
	defer t.mu.Unlock()
	return (t.drewPage || t.prepared) && !t.planned && stepsAfter(answer)
}

// reviewAnswer is the loop's one review of the answer ([toolloop.Config.Review]):
// the engine's sentences asking for the missing links and the missing plan,
// together in one round, or "" for none.
func (t *turn) reviewAnswer(answer string) string {
	var notes []string
	if note := t.reviewBrowser(); note != "" {
		notes = append(notes, note)
	}
	if note := t.reviewOutside(answer); note != "" {
		notes = append(notes, note)
	}
	if t.planMissed() {
		notes = append(notes, planNote)
	}
	return strings.Join(notes, " ")
}

// planMissedAt is whether a completed segment's answer still left a
// multi-step goal without a plan, counted; false for any other end.
func (t *turn) planMissedAt(state wire.TurnState) bool {
	if state != wire.TurnCompleted || t.briefing() || !t.planMissed() {
		return false
	}
	t.svc.metrics.Add(metrics.AssistantPlanMissed, 1, nil)
	return true
}

// reviewBrowser is the note for an answer that leaves its browser step open
// (ADR-0186): a bound turn ends its step with browser_handoff, where the
// person acts, or browser_end, never by answering with the step still open.
// A site the person allowed outside a plan step (ADR-0187) has no step to
// record, and the turn's end ends its scope.
func (t *turn) reviewBrowser() string {
	t.mu.Lock()
	b := t.browser
	t.mu.Unlock()
	if !b.stepBound() {
		return ""
	}
	step := "“" + oneLine(b.Title) + "”"
	if b.Authored != "" {
		step = "at " + oneLine(b.Authored) // the title is somebody else's sentence
	}
	return "The browser step " + step + " is still open, and answering now ends " +
		"it with nothing done. If the page needs the person (a sign-in, a code), call " +
		catalog.BrowserHandoffTool + " now; if the step is done or cannot be done there, call " +
		catalog.BrowserEndTool + " with its outcome."
}
