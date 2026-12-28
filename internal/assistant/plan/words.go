package plan

import (
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/provenance"
)

// WHOSE WORDS A PLAN IS IN. What a module's file has done at a step
// ([wire.PlanStep.Says]) and a check it words ([wire.PlanCheck.Authored]) reach a
// model as their author's, fenced where the plan is told. A step's title is the
// engine's, with the module's name in it: a sentence of the engine's says that, and
// never the author's in its own voice.

// authoredTrust is the trust a module's words are fenced at. An administrator agreed
// to install its file, and nobody of the company wrote it.
const authoredTrust = provenance.TrustExternal

// Authored is text of an installed module's file as a model reads it.
func Authored(b provenance.Boundary, text string) string {
	return provenance.Fence(b, provenance.SourceModuleFile, authoredTrust, nil, strings.TrimSpace(text))
}

// Listed is what a module's file has done at a step, each sentence on a line of its
// own, as a model reads it.
func Listed(b provenance.Boundary, says []string) string {
	var out strings.Builder
	for i, s := range says {
		out.WriteString(strconv.Itoa(i+1) + ". " + strings.Join(strings.Fields(s), " ") + "\n")
	}
	return Authored(b, out.String())
}
