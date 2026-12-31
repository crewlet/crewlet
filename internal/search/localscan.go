package search

import (
	"context"
	"fmt"
	"slices"
)

// NodeScanner answers a bucket range out of the tables this process holds.
//
// It is what every participant in a fan-out runs — this node's own assignment
// and a peer's alike — so a slice computed locally and a slice that arrived
// over the broker are the same function of the same corpus. A second
// implementation for the local case would be a second ranking to keep in step
// with the first.
type NodeScanner struct {
	Index *Indexer

	// Copies is this node's verdict on the copies a scan reads — ADR-0079 —
	// or nil for a process that judges none (a single test node), which
	// scans every copy it holds.
	Copies Copies
}

// Copies is whether this node's copies of what a scan reads are in service,
// declared here by the scanner that asks.
//
// A COPY OUT OF SERVICE IS WRONG RATHER THAN BEHIND — its applier halted, its
// rows below the log — and its index is over rows that stopped being the
// fleet's. A participant scanning it answered its range from them and the
// coordinator merged the answer under complete coverage, which is the quietly
// short answer this fan-out exists to make visible.
type Copies interface {
	// Serves reports whether this node's copy of the rows src is indexed
	// from is in service.
	Serves(ctx context.Context, src Source) bool
}

// Scan ranks one bucket range.
//
// IT IS WHAT MAKES A RANGE COVERED, so whatever keeps it from reading the range
// whole is said: a copy out of service is [Slice.OutOfService] and an index
// short of its first lap [Slice.Building], each counted MISSING, never a thin
// answer merged under complete coverage. An ERROR is this node's own database
// failing, the store under the caller's feet.
func (n NodeScanner) Scan(ctx context.Context, q FanQuery, shards Assignment) (Slice, error) {
	if n.Index == nil {
		return Slice{}, fmt.Errorf("search: scan a bucket range with no index")
	}
	// A COPY OUT OF SERVICE COVERS NOTHING, and it is asked FIRST: an index
	// that is still building finishes on its own, while a copy that is wrong
	// does not, so it is the truer reason a range went unscanned. PER
	// SOURCE, for the reason building is — a query naming only the corpus
	// whose copy serves is answered normally.
	if !n.serves(ctx, q) {
		return Slice{Shards: shards, OutOfService: true}, nil
	}
	// BEFORE THE SCAN, because a scan over an index that has not finished
	// its first lap answers almost nothing and is indistinguishable from a
	// range with almost nothing in it. The whole corpus is on this node —
	// what is missing is this node's OWN index over it — so the honest
	// answer is that this range was not covered, which the coordinator
	// counts as missing rather than merging as complete. See
	// [Slice.Building].
	//
	// PER SOURCE, so a query naming only the corpus that IS built is
	// answered normally.
	if !n.Index.ReadyFor(q.Sources...) {
		return Slice{Shards: shards, Building: true}, nil
	}
	hits, err := n.Index.Search(ctx, LexicalQuery{
		Text:       q.Text,
		Containers: q.Containers,
		Sources:    q.Sources,
		// THE WHOLE DEPTH, because this list is an input to a merge rather
		// than an answer: the global top-N is contained in the union of the
		// per-slice top-N only if each slice returns N of them. See
		// [MergeByScore].
		Limit:  SliceDepth,
		Shards: shards,
	})
	if err != nil {
		return Slice{}, err
	}
	// AND ONCE MORE: a file put in place meanwhile may not say where its rows stand.
	if !n.serves(ctx, q) {
		return Slice{Shards: shards, OutOfService: true}, nil
	}
	return Slice{Shards: shards, Hits: hits}, nil
}

// serves reports whether every copy that q reads is in service.
func (n NodeScanner) serves(ctx context.Context, q FanQuery) bool {
	return n.Copies == nil || !slices.ContainsFunc(n.Index.covered(q.Sources...), func(src Source) bool {
		return !n.Copies.Serves(ctx, src)
	})
}
