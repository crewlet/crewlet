package engine

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A SNAPSHOT IS ADOPTED WHOLE, SO IT NEVER REPLACES WHAT NOBODY GAVE UP.
//
// A broker restored from an older copy rewinds every log, and the nodes can be
// ahead of it on different ones. A reanchor passes every other node on THAT log and
// sends it to adopt, which also replaces what its rows hold of a second log that
// lost it. So a join first asks what this node's rows hold that a log lost, and asks
// no peer while there is any: a reanchor of that log elsewhere is the decision.
//
// AND ON EACH LOG A PEER PASSED THEM ON, WHETHER THE PEER HOLDS WHAT THEY DO. A node
// that was down can come back with records its peers never had, and no position, nor
// what the log holds now, tells that. So the donor is asked by record
// ([statelog.OfferRequest.Holding]), unless an operator gave these rows up.

// undecided is what of this node's rows a peer's snapshot might lose, on the logs that
// claim identity: kept is what a log lost and no peer re-anchored past, which only an
// operator can give up, and holding the newest record on each log a peer did pass, for the
// donors to answer for. An unread log or estate is an error: unread is not "nothing is lost".
//
// The other two logs keep nothing waiting: what is lost of them can be made again.
// A usage day is published again after an adoption (internal/usage, republish.go),
// while the node that counted it is up and its event log still holds it, and a vector
// can be computed again from its page.
//
// Every log at once, from the ends the join has just read: a boot waits for this.
func (s *stateLog) undecided(ctx context.Context, logs map[string]*jetstream.DomainLog,
	created map[string]time.Time, ends map[string]statelog.LogEnds,
	fleet map[string]uint32) (kept []statelog.LostRows, holding map[string]statelog.ConsumedRecord, err error) {

	domains := registeredDomains()
	lost := make([]*statelog.LostRows, len(domains))
	asks := make([]*statelog.ConsumedRecord, len(domains))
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
			if passedByAReanchor(domain, cp.At, found, fleet[name]) {
				asks[i], errs[i] = s.asksFor(ctx, domain, logs[name], cp, fleet[name])
				return
			}
			lost[i], errs[i] = s.lostRows(ctx, domain, logs[name], created[name], ends[name], cp)
		})
	}
	wg.Wait()
	holding = map[string]statelog.ConsumedRecord{}
	for i, domain := range domains {
		if errs[i] != nil {
			return nil, nil, errs[i]
		}
		if lost[i] != nil {
			kept = append(kept, *lost[i])
		}
		if asks[i] != nil {
			holding[domain.Name()] = *asks[i]
		}
	}
	return kept, holding, nil
}

// lostRows is what the rows at cp hold that log lost, nil where there is none or an
// eviction of this node gives them up, the only decision there is on a log no peer had
// anything to re-anchor on.
func (s *stateLog) lostRows(ctx context.Context, domain statelog.Domain, log *jetstream.DomainLog,
	created time.Time, ends statelog.LogEnds, cp statelog.Checkpoint) (*statelog.LostRows, error) {

	lost, err := statelog.RowsTheLogLost(ctx, log, s.db, created, ends, cp)
	if err != nil || lost == nil {
		return nil, err
	}
	verifier, err := s.verifierFor(domain)
	if err != nil {
		return nil, err
	}
	out, err := s.evictedForGood(ctx, domain, domain.Stream(), statelog.StandingOf(log, verifier))
	if err != nil || out {
		return nil, err
	}
	return lost, nil
}

// asksFor is the newest record of the rows at cp, which a donor has to hold before this node
// adopts over the reanchor to generation fleet, nil where there is none or an operator
// decided about them: by a reanchor ([statelog.DecidedBy]), or by evicting this node.
func (s *stateLog) asksFor(ctx context.Context, domain statelog.Domain, log *jetstream.DomainLog,
	cp statelog.Checkpoint, fleet uint32) (*statelog.ConsumedRecord, error) {

	newest, found, err := statelog.NewestConsumed(ctx, s.estate().Reader(), domain)
	if err != nil || !found {
		return nil, err
	}
	verifier, err := s.verifierFor(domain)
	if err != nil {
		return nil, err
	}
	enc, err := generationEncoder(domain)
	if err != nil {
		return nil, err
	}
	standing, spec := statelog.StandingOf(log, verifier), domain.Stream()
	out, err := s.evictedForGood(ctx, domain, spec, standing)
	if err != nil || out {
		return nil, err
	}
	writers, err := statelog.DecidedBy(ctx, domain, spec, enc, standing, s.nodeID, cp, newest, fleet)
	if err != nil {
		return nil, err
	}
	// A record of a node since evicted decides nothing: its generation is abandoned.
	evicted, err := s.evictedOn(ctx, domain, spec, standing, writers)
	if err != nil {
		return nil, err
	}
	for _, writer := range writers {
		if !evicted[writer] {
			return nil, nil
		}
	}
	return &newest, nil
}

// evictedForGood is whether an eviction of this node is in force, which gives its rows up.
//
// NOT ONE THESE ROWS HOLD THE READMISSION OF: a restore can take the readmission off the
// log and leave the eviction, and what was written since is what the restore lost.
func (s *stateLog) evictedForGood(ctx context.Context, domain statelog.Domain, spec statelog.StreamSpec,
	standing statelog.StandingLog) (bool, error) {

	evicted, err := s.evictedOn(ctx, domain, spec, standing, []string{s.nodeID})
	if err != nil || !evicted[s.nodeID] {
		return false, err
	}
	at, err := statelog.EvictionInForce(ctx, domain, spec, standing, s.nodeID)
	if err != nil || at.IsZero() {
		// The rows alone know of it, and of no readmission.
		return err == nil, err
	}
	lister, lists := domain.(evictionLister)
	if !lists {
		return true, nil
	}
	rows, err := lister.Evictions(ctx, s.estate().Reader())
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		// The row keeps microseconds, so the same eviction is a little older there.
		if row.NodeID == s.nodeID && row.Back && (at.Before(row.At) || statelog.SameRecord(at, row.At)) {
			return false, nil
		}
	}
	return true, nil
}

// notHeld is the records asked about on the logs named, as an operator reads them.
func (n joinNeed) notHeld(names []string) []statelog.LostRows {
	out := make([]statelog.LostRows, 0, len(names))
	for _, domain := range registeredDomains() {
		if asked, ok := n.want.Holding[domain.Name()]; ok && slices.Contains(names, domain.Name()) {
			out = append(out, statelog.LostRows{Stream: domain.Stream().Name, To: asked.Seq})
		}
	}
	return out
}

// sayUndecided logs what keeps this node from adopting: which records, and why they do.
func (s *stateLog) sayUndecided(ctx context.Context, need joinNeed, why string) {
	log.ErrorContext(ctx, "statelog_adoption_undecided",
		"node", s.nodeID, "domains", slices.Concat(need.behind, need.passed), "kept", statelog.LostRowsSaid(need.kept),
		"detail", "this node needs a peer's snapshot, which replaces its whole database, and its rows hold "+
			"these records. "+why+". Decide whose rows go on. To keep the peer's, stop this node. Then evict "+
			"it, start it, wait until it has taken the snapshot, and readmit it; or "+statelog.MoveAside+" and "+
			"start it. To keep this node's, stop the peer, evict it, and re-anchor the logs here")
}
