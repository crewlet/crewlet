package engine

import (
	"context"
	"sync"
	"time"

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
// The other two logs keep nothing waiting: what is lost of them can be made again.
// A usage day is published again after an adoption (internal/usage, republish.go),
// while the node that counted it is up and its event log still holds it, and a vector
// can be computed again from its page.
//
// Every log at once, from the ends the join has just read: a boot waits for this.
func (s *stateLog) undecided(ctx context.Context, logs map[string]*jetstream.DomainLog,
	created map[string]time.Time, ends map[string]statelog.LogEnds, fleet map[string]uint32) ([]statelog.LostRows, error) {

	domains := registeredDomains()
	lost := make([]*statelog.LostRows, len(domains))
	errs := make([]error, len(domains))
	var wg sync.WaitGroup
	for i, domain := range domains {
		name := domain.Name()
		if !domain.ClaimsIdentity() {
			continue
		}
		cp, found, err := statelog.CheckpointOf(ctx, s.estate().Reader(), domain.Stream().Name)
		if err != nil {
			errs[i] = err
			break
		}
		if !found || passedByAReanchor(domain, cp.At, found, fleet[name]) {
			continue
		}
		wg.Go(func() {
			lost[i], errs[i] = statelog.RowsTheLogLost(ctx, logs[name], s.db, created[name], ends[name], cp)
		})
	}
	wg.Wait()
	var kept []statelog.LostRows
	for i := range domains {
		if errs[i] != nil {
			return nil, errs[i]
		}
		if lost[i] != nil {
			kept = append(kept, *lost[i])
		}
	}
	return kept, nil
}
