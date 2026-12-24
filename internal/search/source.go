package search

import "slices"

// Source is which corpus an indexed document came from.
//
// A NAMED STRING TYPE with a Valid method, so a value this build does not know,
// off the wire from a newer one, is a value rather than a panic.
type Source string

const (
	// SourcePage is a knowledge-base page.
	SourcePage Source = "page"

	// SourceTask is a work item in Worklet.
	SourceTask Source = "task"
)

// Sources is every source this build indexes together. Chat is none of them:
// it has an index of its own ([ChatIndexer], ADR-0071), so a room's chatter
// never moves the statistics a page or a work item is ranked by.
var Sources = []Source{SourcePage, SourceTask}

// Valid reports whether s is a source this build knows.
func (s Source) Valid() bool { return slices.Contains(Sources, s) }
