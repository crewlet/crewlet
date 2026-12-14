package queries

import (
	"context"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/store"
)

// maxAnswerPages bounds the week of Ask Crewlet turn records read: listing
// rows with no payload, 50 pages of 200, ten thousand answers a week.
const maxAnswerPages = 50

// outsideUnlinked is every Ask Crewlet answer in the window before now that
// still sent a person to a vendor in words, once per integration it named,
// read off the turn records' tag.
func (s Sources) outsideUnlinked(ctx context.Context, now time.Time) ([]advisor.OutsideUnlinked, error) {
	stream := s.streamOf(s.FleetTime.StartsAgedAt(), now.Add(-advisor.Window), now,
		types.AssistantTurnCompleted{}.EventType(), nil)
	stream.maxPages = maxAnswerPages
	var out []advisor.OutsideUnlinked
	for {
		rec, ok, err := stream.next(ctx)
		if err != nil {
			return nil, err
		}
		if !ok {
			return out, nil
		}
		for _, kind := range strings.Split(strings.Trim(rec.Tags[store.OutsideUnlinkedTagKey], ","), ",") {
			if kind != "" {
				out = append(out, advisor.OutsideUnlinked{Integration: kind})
			}
		}
	}
}
