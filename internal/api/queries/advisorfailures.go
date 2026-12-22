package queries

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/store"
)

// endingReads is how many turns are looked up at once: each is a row or two off
// its own index on every data node, and a bad week holds hundreds.
const endingReads = 8

// The two records a turn ends on: its own completion, and its run being lost.
var (
	turnEnded = types.AgentTurnCompleted{}.EventType()
	runLost   = types.ExecutorFailed{}.EventType()
)

// failedTurns is every turn in the window before now that ended its work failed,
// newest first, for a kind the Advisor raises ([advisor.RaisesFailure]). A turn
// whose messages went back to its seat's inbox ended nothing, and says so
// ([types.AgentTurnCompleted.WillRetry]): matched by its ids instead, work a
// later turn finished among newer mail would read as failed. THE NEWEST END
// DECIDES, whichever of the two it is, as it does for the turns list. Read with
// no ceiling, since a week with many failures is the one to say so about: what
// is held is a listing row a turn, never a payload.
func (s Sources) failedTurns(ctx context.Context, now time.Time) ([]advisor.FailedTurn, error) {
	failed, parked, since := true, false, now.Add(-advisor.Window)
	floor := s.FleetTime.StartsAgedAt()
	completed := s.streamOf(floor, since, now, turnEnded, &failed)
	// A SEGMENT ITS OWN TURN COMPLETES AGAIN ended nothing either.
	completed.q.Suspended = &parked
	streams := []*recordStream{completed, s.streamOf(floor, since, now, runLost, nil)}
	chart, seen := s.chartHandles(), map[string]bool{}
	var ended []store.EventRecord
	for {
		at, rec, err := takeNewest(ctx, streams)
		if err != nil {
			return nil, err
		}
		if at < 0 {
			break
		}
		turn, kind := rec.Tags["turn_id"], rec.Tags["error_kind"]
		if _, charted := chart[rec.AgentID]; !charted || turn == "" || seen[turn] {
			continue
		}
		seen[turn] = true
		if rec.Tags[store.WillRetryTagKey] == "" &&
			(rec.Type == runLost || outOfRounds(kind) || advisor.RaisesFailure(kind)) {
			ended = append(ended, rec)
		}
	}
	kinds := make([]string, len(ended))
	reads, rctx := errgroup.WithContext(ctx)
	reads.SetLimit(endingReads)
	for i, rec := range ended {
		reads.Go(func() (err error) {
			kinds[i], err = s.endedOn(rctx, rec)
			return err
		})
	}
	if err := reads.Wait(); err != nil {
		return nil, err
	}
	var out []advisor.FailedTurn
	for i, rec := range ended {
		if advisor.RaisesFailure(kinds[i]) {
			out = append(out, advisor.FailedTurn{Seat: chart[rec.AgentID].handle, Turn: rec.Tags["turn_id"],
				Kind: kinds[i], At: rec.Time.UTC()})
		}
	}
	return out, nil
}

// outOfRounds reports a turn a guard ended because its rounds ran out or stopped
// changing, which says nothing of why they did.
func outOfRounds(kind string) bool {
	return kind == string(types.GuardStall) || kind == string(types.GuardMaxIter)
}

// endedOn is the kind rec's turn ended on, looked up where rec does not name it:
// empty where its rounds ran out over a run that did not fail, whose work a
// reviewer read and sent back.
func (s Sources) endedOn(ctx context.Context, rec store.EventRecord) (string, error) {
	kind := rec.Tags["error_kind"]
	switch {
	case outOfRounds(kind):
		return s.lastRunFailed(ctx, rec.Tags["turn_id"])
	case kind == "" && rec.Type == runLost:
		return s.lostFor(ctx, rec.ID)
	}
	return kind, nil
}

// lastRunFailed is the kind turn's last run failed with, empty where it did not.
func (s Sources) lastRunFailed(ctx context.Context, turn string) (string, error) {
	listing, coverage, err := s.Events.List(ctx, store.ListQuery{TurnID: turn,
		Type: types.ExecutorCollected{}.EventType(), Limit: 1})
	switch {
	case err != nil:
		return "", fmt.Errorf("queries: read turn %s's last run: %w", turn, err)
	case !coverage.Complete:
		return "", fmt.Errorf("queries: not every node answered for turn %s's last run", turn)
	case len(listing.Rows) == 0:
		return "", nil
	}
	return listing.Rows[0].Tags["error_kind"], nil
}

// lostFor is why one run was lost, which its record's payload alone says.
func (s Sources) lostFor(ctx context.Context, id string) (string, error) {
	rec, _, err := s.Events.ByID(ctx, id)
	if err != nil {
		return "", fmt.Errorf("queries: read lost run %s: %w", id, err)
	}
	var lost types.ExecutorFailed
	if err := json.Unmarshal(rec.Payload, &lost); err != nil {
		return "", fmt.Errorf("queries: decode lost run %s: %w", id, err)
	}
	return lost.Reason, nil
}
