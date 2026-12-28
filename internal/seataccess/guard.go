package seataccess

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/config"
)

// THE DEFENCE IN DEPTH under the document's rules.
//
// The rules refuse a seat variable that a company block or another seat names,
// but a stored document from before the rule, or one an operator wrote around
// the dashboard, still reaches the pass, and the pass is the one about to WRITE.
// So every sync refuses to seal into a name anything but the seat itself
// references, and nothing forgets one. The test is "named anywhere but in this
// seat's own role entry": the engine derives a seat's sealed names and binds
// them to its tools itself (D4), so only the seat's own entry may, while a stored
// document still carries a retired credential field the migration has not rewritten.

// SharedRefusal is why nothing of handle's at cat's kind is sealed while something
// outside the seat's own role entry references one of its sealed names, nil where
// nothing does.
func SharedRefusal(cat Catalog, handle string, refs config.VariableReferences) *Refusal {
	var shared []string
	for _, name := range SinkNames(cat, handle) {
		if refs.OutsideSeat(name, handle) > 0 {
			shared = append(shared, name)
		}
	}
	if len(shared) == 0 {
		return nil
	}
	slices.Sort(shared)
	names := strings.Join(shared, ", ")
	return &Refusal{
		Said: names + " is named elsewhere in the company document, so a credential sealed there " +
			"would be read by something other than this agent",
		Remedy: "Remove every reference to " + names + " from the company document; the engine " +
			"binds the agent's own credential itself",
	}
}

// Forgettable is names less every one that something outside handle's own
// role entry references: what a teardown or an off may clear from the sealed
// store without taking a company credential, or another seat's, with it.
//
// A name it holds back stays sealed and is the operator's to replace; the
// sync's finding for the shared name says so.
func Forgettable(names []string, handle string, refs config.VariableReferences) []string {
	var out []string
	for _, name := range names {
		if refs.OutsideSeat(name, handle) == 0 {
			out = append(out, name)
		}
	}
	return out
}
