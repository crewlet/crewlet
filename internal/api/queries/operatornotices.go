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
// the most severe first. Everybody's: they are written for every member.
type OperatorNotices struct {
	Notices []coord.OperatorNotice `json:"notices"`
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
	return OperatorNotices{Notices: open}, nil
}

// noticeRank orders severities from the least. One a later build wrote and
// this one cannot name ranks as a warning: drawn, never as the least.
func noticeRank(s coord.NoticeSeverity) int {
	if i := slices.Index(coord.NoticeSeverities, s); i >= 0 {
		return i
	}
	return slices.Index(coord.NoticeSeverities, coord.NoticeWarning)
}
