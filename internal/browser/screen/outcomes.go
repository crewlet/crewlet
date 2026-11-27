package screen

import "slices"

// ViewOutcome is what a person is told of a seat's browser, as each is
// decided where it is known: by the hub on the seat's holder, of its relay.
type ViewOutcome string

// The outcomes.
const (
	// OutcomeReady is a browser whose box's relay the hub hears.
	OutcomeReady ViewOutcome = "ready"
	// OutcomeHelperSilent is a browser whose box's relay the hub has not
	// heard for [RelaySilent].
	OutcomeHelperSilent ViewOutcome = "helper_silent"
)

// ViewOutcomes is every outcome this build decides.
var ViewOutcomes = []ViewOutcome{OutcomeReady, OutcomeHelperSilent}

// Valid reports whether this build decides the outcome.
func (o ViewOutcome) Valid() bool { return slices.Contains(ViewOutcomes, o) }
