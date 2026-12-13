package engine

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/crewlet/crewlet/internal/coord"
)

// FEATURES WHATEVER RUNS THE ENGINE WITHHOLDS, CARRIED OUT BY EVERY NODE
// (ADR-0209). Each node reads them off the limits record's watch, the one its
// hold rides (companyhold.go), and every use of one refuses on this copy: a
// delegate deciding a request ([delegatedRules]), a config write taking one up,
// an audit read. Who has to agree on it: the whole company, through the record.

// errWithheldUnread reports a use asked about before the record's first
// complete answer: a wait clears it, as an unread hold does.
var errWithheldUnread = fmt.Errorf("%w: this node has not yet read which features "+
	"the company's plan withholds", coord.ErrUnavailable)

// withheldFeatures is this node's watched copy of what the company withholds.
type withheldFeatures struct {
	mu sync.Mutex
	// known is whether a complete answer has ever arrived; held is that
	// answer.
	known bool
	held  coord.Withholding
}

// adoptWithholding folds the record's withheld features into this node's copy.
func (e *Engine) adoptWithholding(ctx context.Context, w coord.Withholding) {
	e.withheld.mu.Lock()
	was, first := e.withheld.held, !e.withheld.known
	e.withheld.held, e.withheld.known = w, true
	e.withheld.mu.Unlock()
	if first || !slices.Equal(was.Features, w.Features) {
		log.InfoContext(ctx, "company_features_withheld", "withheld", featureNames(w.Features),
			"was", featureNames(was.Features), "plan_page", w.PlanPage != "")
	}
}

// Withheld is the refusal of a use of f on this node: nil where the company is
// not withheld f, a [*coord.FeatureWithheldError] linking to its plan page
// where it is, and an error wrapping [coord.ErrUnavailable] before this node
// has read the record. A node with no coordination store watches no record,
// and so withholds nothing.
func (e *Engine) Withheld(f coord.Feature) error {
	if e.backends == nil || e.backends.Fleet == nil {
		return nil
	}
	e.withheld.mu.Lock()
	defer e.withheld.mu.Unlock()
	if !e.withheld.known {
		return errWithheldUnread
	}
	return e.withheld.held.Refuse(f)
}

// featureNames is features as a log line says them.
func featureNames(features []coord.Feature) []string {
	out := make([]string, 0, len(features))
	for _, f := range features {
		out = append(out, string(f))
	}
	return out
}

// WithheldFeatures is [Engine.Withheld] for the surfaces that refuse a use.
func WithheldFeatures(e *Engine) func(coord.Feature) error { return e.Withheld }
