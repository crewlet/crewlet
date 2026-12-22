package engine

import (
	"context"

	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A SNAPSHOT IS ADOPTED WHOLE, SO IT NEVER REPLACES WHAT NOBODY GAVE UP.
//
// A broker restored from an older copy rewinds every log, and the nodes can be
// ahead of it on different ones. The first reanchor passes every other node on
// THAT log and sends it to adopt; adopting would also drop what its rows hold of a
// second log that lost it, which no one has weighed and no floor or generation
// shows. So a join first asks what this node's rows hold that a log lost, and
// asks no peer while there is any. A reanchor of that log elsewhere is the
// decision: this node is then passed there too, and adopts.

// undecided is what this node's rows hold of each log that claims identity and
// the log lost, on a log no peer re-anchored past these rows. An unread log or
// estate is an error: unread is not "nothing is lost".
//
// The other two logs keep nothing waiting, since what is lost of them comes back:
// a missing vector is computed again, and a usage day is published again after an
// adoption ([usage.Publisher.RowsReplaced]).
func (s *stateLog) undecided(ctx context.Context, logs map[string]*jetstream.DomainLog,
	want statelog.OfferRequest, fleet map[string]uint32) ([]statelog.LostRows, error) {

	var kept []statelog.LostRows
	for _, domain := range registeredDomains() {
		name := domain.Name()
		if !domain.ClaimsIdentity() {
			continue
		}
		cp, found, err := statelog.CheckpointOf(ctx, s.estate().Reader(), domain.Stream().Name)
		if err != nil {
			return nil, err
		}
		if !found || passedByAReanchor(domain, cp.At, found, fleet[name]) {
			continue
		}
		lost, err := statelog.RowsTheLogLost(ctx, logs[name], s.db, want.StreamCreatedAt[name], cp)
		if err != nil {
			return nil, err
		}
		if lost != nil {
			kept = append(kept, *lost)
		}
	}
	return kept, nil
}
