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
//
// BUT ONLY OVER WHAT IT WEIGHED. A node that was down can come back with rows past
// the furthest position the reanchor's writer knew of, and nobody decided about those
// records. It keeps them until somebody does.

// undecided is what this node's rows hold of each log that claims identity and
// the log lost, on a log no peer re-anchored past these rows, or one did without
// knowing of them. An unread log or estate is an error: unread is not "nothing is lost".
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
		if !found {
			continue
		}
		wg.Go(func() {
			lost[i], errs[i] = statelog.RowsTheLogLost(ctx, logs[name], s.db, created[name], ends[name], cp)
			if errs[i] == nil && lost[i] != nil && passedByAReanchor(domain, cp.At, found, fleet[name]) {
				lost[i], errs[i] = s.unweighed(ctx, domain, logs[name], cp.At, fleet[name])
			}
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

// unweighed is what the rows at `at` hold past the furthest position known to the
// reanchor that passed them, nil where that covers them all.
//
// AN EVICTION OF THIS NODE GIVES ITS ROWS UP, which is what evicting it means: one still
// in force, or one a readmission has followed since. And where the log holds no record
// of that reanchor any more nobody can say, so the node adopts. That takes a node the
// register no longer names, or a log built again since: one the register names keeps
// the trim below its rows.
func (s *stateLog) unweighed(ctx context.Context, domain statelog.Domain, log *jetstream.DomainLog,
	at statelog.Position, fleet uint32) (*statelog.LostRows, error) {

	verifier, err := s.verifierFor(domain)
	if err != nil {
		return nil, err
	}
	enc, err := generationEncoder(domain)
	if err != nil {
		return nil, err
	}
	standing, spec := statelog.StandingOf(log, verifier), domain.Stream()
	weighed, opened, found, err := statelog.WeighedFrom(ctx, domain, spec, enc, standing, at.Generation, fleet)
	if err != nil || !found || at.Seq <= weighed {
		return nil, err
	}
	evicted, err := s.evictedOn(ctx, domain, spec, standing, []string{s.nodeID})
	if err != nil || evicted[s.nodeID] {
		return nil, err
	}
	readmitted, err := statelog.StandingSince(ctx, domain, spec, standing, s.nodeID, opened)
	if err != nil || readmitted {
		return nil, err
	}
	return &statelog.LostRows{Stream: at.Stream, From: weighed + 1, To: at.Seq}, nil
}
