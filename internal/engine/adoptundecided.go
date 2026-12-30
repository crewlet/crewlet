package engine

import (
	"context"
	"fmt"
	"slices"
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

// AND ON EACH LOG THAT LOST A RECORD FROM INSIDE IT, whether the copy is past the last one
// these rows applied ([stateLog.lostInside]): there a position does tell.

// undecided adds to need what of this node's rows a peer's snapshot might lose, on the logs
// that claim identity: kept is what a log lost and no peer re-anchored past, which only an
// operator can give up; lost what one lost from inside it, which the copy has to cover; and
// want.Holding the newest record on each log a peer did pass, for the donors to answer for.
// An unread log or estate is an error: unread is not "nothing is lost".
//
// The usage log keeps nothing waiting: the days only these rows hold are kept beside them
// before the snapshot replaces them, and put back on the log (internal/usage, owed.go).
//
// From the stats just read, every log at once ([askEveryLog]). Kept is what those that
// answered in time say, enough to keep the node out; unread names the others.
func (s *stateLog) undecided(ctx context.Context, need *joinNeed, logs map[string]*jetstream.DomainLog,
	stats map[string]jetstream.LogStats, fleet map[string]fleetGeneration) error {

	domains := slices.DeleteFunc(registeredDomains(), func(d statelog.Domain) bool { return !d.ClaimsIdentity() })
	lost, inside := make([]*statelog.LostRows, len(domains)), make([]*statelog.LostRows, len(domains))
	asks := make([]*statelog.AskedRecord, len(domains))
	unanswered, err := askEveryLog(ctx, domains, func(ctx context.Context, i int, domain statelog.Domain) (bool, error) {
		name := domain.Name()
		cp, found, askErr := statelog.CheckpointOf(ctx, s.estate().Reader(), domain.Stream().Name)
		if askErr != nil || !found {
			return false, askErr
		}
		untold, askErr := s.emailRowsUntold(ctx, domain, logs[name], stats[name], cp)
		if askErr != nil || untold != nil {
			lost[i], need.untold = untold, untold // of one log, so of one ask alone
			return untold != nil, askErr
		}
		if passedByAReanchor(domain, cp.At, found, fleet[name].newest) {
			asks[i], askErr = s.asksFor(ctx, domain, logs[name], cp, fleet[name].newest)
			return false, askErr
		}
		if lost[i], askErr = s.lostRows(ctx, domain, logs[name], stats[name], cp); askErr != nil || lost[i] != nil {
			return lost[i] != nil, askErr
		}
		inside[i], askErr = s.lostInside(ctx, domain, logs[name], cp.At, cp.KeyedTo, stats[name], 0)
		return false, askErr
	})
	if err != nil {
		return err
	}
	for _, domain := range unanswered {
		need.unread = append(need.unread, domain.Stream().Name)
	}
	for i, domain := range domains {
		name := domain.Name()
		if lost[i] != nil {
			need.kept = append(need.kept, *lost[i])
		}
		if asks[i] != nil {
			need.want.Holding[name] = *asks[i]
		}
		if inside[i] != nil {
			need.lost[name] = *inside[i]
			need.want.Lost[name] = inside[i].To
			need.want.Need[name] = max(need.want.Need[name], inside[i].To)
		}
	}
	return nil
}

// logLateAfter is how long a log may take to answer before this node says which it waits
// for: a broker that is well answers all of them within a second, and a boot that says
// nothing for the whole of [statelog.WeighBudget] looks hung.
const logLateAfter = 5 * time.Second

// askEveryLog runs ask for each domain at once, all inside [statelog.WeighBudget], and
// answers with every log that failed, in their order. An ask that settles the question by
// itself needs no other: those still out get until [logLateAfter], and nothing is refused
// over them or one that failed, which unanswered names.
//
// ONE BUDGET FOR ALL, whatever one of them reads: a boot waits for this, and a log is asked
// one thing after another, a record more for each generation above the rows'. An answer that
// late is an error, as every unread log is.
func askEveryLog(ctx context.Context, domains []statelog.Domain,
	ask func(ctx context.Context, i int, domain statelog.Domain) (settles bool, err error)) (unanswered []statelog.Domain, err error) {

	asking, cancel := context.WithTimeout(ctx, statelog.WeighBudget)
	defer cancel()
	type answer struct {
		i       int
		settles bool
		err     error
	}
	answers := make(chan answer, len(domains))
	for i, domain := range domains {
		go func() {
			settles, err := ask(asking, i, domain)
			answers <- answer{i: i, settles: settles, err: err}
		}()
	}
	errs, out := make([]error, len(domains)), slices.Clone(domains)
	timer := time.NewTimer(logLateAfter)
	defer timer.Stop()
	late, settled := false, false
	for range len(domains) {
		var a answer
		select {
		case a = <-answers:
		case <-timer.C:
			late = true
			log.WarnContext(ctx, "statelog_logs_unanswered", "domains", namesOf(out), "waited", logLateAfter,
				"detail", "this node needs a peer's snapshot, and first asks each log whether its own rows hold "+
					"records that log lost. These logs haven't answered. It waits for them up to "+
					statelog.WeighBudget.String()+" in all, or no longer where another log has said that they do")
			if settled {
				cancel()
			}
			a = <-answers
		}
		errs[a.i], settled = a.err, settled || a.settles
		out = slices.DeleteFunc(out, func(d statelog.Domain) bool { return d.Name() == domains[a.i].Name() })
		if late && settled {
			cancel()
		}
	}
	if settled {
		for i, err := range errs {
			if err != nil {
				unanswered = append(unanswered, domains[i])
			}
		}
		return unanswered, nil
	}
	var failed error
	for i, err := range errs {
		switch {
		case err == nil:
		case failed == nil:
			failed = fmt.Errorf("%s: %w", domains[i].Name(), err)
		default:
			failed = fmt.Errorf("%w; %s: %w", failed, domains[i].Name(), err)
		}
	}
	if failed != nil {
		return nil, fmt.Errorf("engine: ask each log whether this node's rows hold what it lost: %w", failed)
	}
	return nil, nil
}

// namesOf is the domains' names, in their order.
func namesOf(domains []statelog.Domain) []string {
	out := make([]string, len(domains))
	for i, d := range domains {
		out[i] = d.Name()
	}
	return out
}

// lostRows is what the rows at cp hold that log lost, nil where there is none or an
// eviction of this node gives them up, the only decision there is on a log no peer had
// anything to re-anchor on.
func (s *stateLog) lostRows(ctx context.Context, domain statelog.Domain, log *jetstream.DomainLog,
	stats jetstream.LogStats, cp statelog.Checkpoint) (*statelog.LostRows, error) {

	lost, err := statelog.RowsTheLogLost(ctx, log, s.db, stats.CreatedAt,
		statelog.LogEnds{First: stats.FirstSeq, Last: stats.LastSeq}, cp, s.trimWord(domain))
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
	cp statelog.Checkpoint, fleet uint32) (*statelog.AskedRecord, error) {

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
	writers, err := statelog.DecidedBy(ctx, domain, spec, enc, standing, s.nodeID, cp, newest)
	if err != nil {
		return nil, err
	}
	// A record of a node since evicted decides nothing: its generation is abandoned.
	evicted, err := s.goneOn(ctx, domain, spec, standing, writers, false)
	if err != nil {
		return nil, err
	}
	for _, writer := range writers {
		if !evicted[writer] {
			return nil, nil
		}
	}
	asked := statelog.AskedRecord{ConsumedRecord: newest}
	if newest.Generation > 0 {
		if asked.Through, err = statelog.SaidThrough(ctx, domain, spec, enc, standing, fleet, newest.Generation); err != nil {
			return nil, err
		}
	}
	return &asked, nil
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
	standings, err := statelog.NewStandings(ctx, domain, spec, standing, s.estate().Reader())
	if err != nil {
		return false, err
	}
	at, err := standings.EvictedAt(ctx, s.nodeID)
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

// notHeld is the records asked about on the logs named, as an operator reads them. A log
// can't be asked about both ways: a peer passed these rows on it, or none did.
func (n joinNeed) notHeld(names []string) []statelog.LostRows {
	out := make([]statelog.LostRows, 0, len(names))
	for _, domain := range registeredDomains() {
		if asked, ok := n.want.Holding[domain.Name()]; ok && slices.Contains(names, domain.Name()) {
			out = append(out, statelog.LostRows{Stream: domain.Stream().Name, To: asked.Seq})
		}
		if lost, ok := n.lost[domain.Name()]; ok && slices.Contains(names, domain.Name()) {
			out = append(out, lost)
		}
	}
	return out
}

// toDecide is what of kept an operator has to give up, or say that it goes on.
func (n joinNeed) toDecide() []statelog.LostRows {
	return slices.DeleteFunc(slices.Clone(n.kept), func(l statelog.LostRows) bool { return n.untold != nil && l == *n.untold })
}

// sayUndecided logs what keeps this node from adopting: which records, and why they do.
func (s *stateLog) sayUndecided(ctx context.Context, need joinNeed, why string) {
	if need.untold != nil {
		log.WarnContext(ctx, "statelog_adoption_awaits_email_stop",
			"node", s.nodeID, "domains", slices.Concat(need.behind, need.passed), "kept", need.untold.String(),
			"detail", "this node needs a peer's snapshot, and its rows are what shows that the log of the agents' emails lost these "+
				"records. It keeps them until email is stopped for it (`email_stopped`), which its heartbeats do, and then asks again. "+
				"Nobody has to do anything for that")
	}
	kept := need.toDecide()
	if len(kept) == 0 {
		return
	}
	log.ErrorContext(ctx, "statelog_adoption_undecided",
		"node", s.nodeID, "domains", slices.Concat(need.behind, need.passed), "kept", statelog.LostRowsSaid(kept),
		"unread", need.unread,
		"detail", "this node needs a peer's snapshot, which replaces its whole database, and its rows hold "+
			"these records. "+why+statelog.UnreadSaid(need.unread)+". Decide whose rows go on. To keep the peer's, stop this node. Then "+
			statelog.EvictOrMoveAside+". "+statelog.AsksOnce+". To keep this node's, stop the peer, evict it, and re-anchor the logs here")
}
