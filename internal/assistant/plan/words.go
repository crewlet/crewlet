package plan

import (
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/provenance"
)

// WHOSE WORDS A PLAN IS IN. A step a module's file words ([wire.PlanStep.Authored])
// and a check it words ([wire.PlanCheck.Authored]) reach a model as their author's:
// fenced where the plan is told, and called by the step's number in every sentence of
// the engine's, which would otherwise say them in its own voice. A label or a name
// stays in the sentence: the format holds it to a few words.

// authoredTrust is the trust a module's words are fenced at. An administrator agreed
// to install its file, and nobody of the company wrote it.
const authoredTrust = provenance.TrustExternal

// Authored is text of an installed module's file as a model reads it.
func Authored(b provenance.Boundary, text string) string {
	return provenance.Fence(b, provenance.SourceModuleFile, authoredTrust, nil, strings.TrimSpace(text))
}

// Called is what a sentence of the engine's calls the step id of card: its title in
// quotes, or its number and place where a module's file words it.
func Called(card wire.PlanCard, id string) string {
	i := slices.IndexFunc(card.Steps, func(s wire.PlanStep) bool { return s.ID == id })
	switch {
	case i < 0:
		return strconv.Quote(id)
	case card.Steps[i].Authored:
		return "step " + strconv.Itoa(i+1) + " (" + card.Steps[i].Where + ")"
	}
	return "“" + strings.Join(strings.Fields(card.Steps[i].Title), " ") + "”"
}

// Quoted is [Called] for a refusal, which quotes a title as Go does.
func Quoted(card wire.PlanCard, s wire.PlanStep) string {
	if s.Authored {
		return Called(card, s.ID)
	}
	return strconv.Quote(s.Title)
}

// stepAt is [Called] for a sentence that says where the step is taken too.
func stepAt(card wire.PlanCard, s wire.PlanStep) string {
	if s.Authored {
		return Called(card, s.ID)
	}
	return "step “" + s.Title + "” (" + s.Where + ")"
}
