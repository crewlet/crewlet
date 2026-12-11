package queries

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/coord"
)

// OperatorNotices is `operator_notices`: the notices whatever runs the engine
// set on the company's limits record (coord.OperatorNotice) that are open now,
// the most severe first, and the features it withholds, so a screen offering
// one says so before it is used. Everybody's: they are written for every
// member.
type OperatorNotices struct {
	Notices  []coord.OperatorNotice `json:"notices"`
	Withheld []WithheldFeature      `json:"withheld"`
}

// WithheldFeature is one feature the record withholds, with the plan page to
// ask for it on (`want` set to it), absent where none is set (ADR-0209).
type WithheldFeature struct {
	Feature  coord.Feature `json:"feature"`
	PlanPage string        `json:"plan_page,omitempty"`
}

// operatorNotices answers `operator_notices`. A record that cannot be read is
// unavailable, never an empty list, which would read as every notice closed.
func (s Sources) operatorNotices(ctx context.Context, _ Params) (any, error) {
	limits, _, err := s.OperatorLimits.OperatorLimits(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: the operator limits: %w", ErrUnavailable, err)
	}
	now := s.clock()
	open := []coord.OperatorNotice{}
	for _, n := range limits.Notices {
		if n.OpenAt(now) {
			open = append(open, n)
		}
	}
	slices.SortStableFunc(open, func(a, b coord.OperatorNotice) int {
		return cmp.Compare(noticeRank(b.Severity), noticeRank(a.Severity))
	})
	withheld := make([]WithheldFeature, 0, len(limits.Withheld))
	for _, f := range limits.Withheld {
		withheld = append(withheld, WithheldFeature{Feature: f, PlanPage: coord.PlanLink(limits.PlanPage, f)})
	}
	return OperatorNotices{Notices: open, Withheld: withheld}, nil
}

// noticeRank orders severities from the least. One a later build wrote and
// this one cannot name ranks as a warning: drawn, never as the least.
func noticeRank(s coord.NoticeSeverity) int {
	if i := slices.Index(coord.NoticeSeverities, s); i >= 0 {
		return i
	}
	return slices.Index(coord.NoticeSeverities, coord.NoticeWarning)
}
