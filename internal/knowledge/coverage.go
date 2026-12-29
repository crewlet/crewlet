package knowledge

import "slices"

// Coverage is which part of the fleet an answer was assembled from.
//
// THE SHAPE EVERY FLEET ANSWER CARRIES (`nodes`, `complete`) plus the one figure
// a bucket-divided search has and a history read does not: how many of the
// corpus's buckets went unscanned. Every data node holds the whole corpus, so a
// node that did not answer costs a slice of RELEVANCE, and unsaid that reads as
// a short corpus.
//
// ONE TYPE for the knowledge search and the tracker's item search, which are one
// fan-out underneath. A backend that is one live service (a connection's wiki) reports no
// nodes, and complete when the call succeeded.
type Coverage struct {
	// Nodes is every participant the search was divided across, sorted by
	// id. Never nil on the wire.
	Nodes []NodeCoverage `json:"nodes"`

	// Complete is true only when every bucket was scanned.
	Complete bool `json:"complete"`

	// BucketsMissing is how many of the corpus's buckets no answer
	// covered. Zero when complete.
	BucketsMissing int `json:"buckets_missing"`
}

// NodeCoverage is one participant's part in an answer.
type NodeCoverage struct {
	ID       string `json:"id"`
	Answered bool   `json:"answered"`

	// Error says why a participant did not cover its range, in words an
	// operator can act on. Empty when it answered.
	Error string `json:"error"`
}

// Searched reports whether any of the corpus was searched at all. Where none
// was, an empty answer says nothing about what the company has written, and a
// reader says "could not be searched", never "nothing matched": told the
// second, a seat writes a duplicate of a page that exists.
func (c Coverage) Searched() bool {
	return c.Complete || slices.ContainsFunc(c.Nodes, func(n NodeCoverage) bool { return n.Answered })
}
