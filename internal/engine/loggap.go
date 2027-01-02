package engine

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A RECORD GONE FROM INSIDE A LOG IS ONE NO REPLAY BRINGS. A trim takes a log's oldest
// records; a damaged file of the broker's, or a purge by subject, takes one from between
// two it keeps, and an applier that needs it waits there: for good once the records above
// fill its buffer ([statelog.StopHole]), and in silence on a log too quiet to. So the
// heartbeat asks the log what follows a checkpoint that stands still, and a node whose
// peer applied what is gone adopts that peer's snapshot, as one below the floor does.
//
// A CHECKPOINT PAST THE GAP IS PROOF ITS ROWS HOLD WHAT IS GONE. A strict applier commits
// contiguous sequences alone, so none steps over a gap within a generation; a snapshot
// carries its donor's checkpoint with its rows; and what does step, a reanchor, opens
// another generation, whose peers are not asked here.

// AND WHAT THESE ROWS APPLIED BEFORE IT WENT IS PERHAPS NOWHERE ELSE. An adoption replaces
// the rows of every log, so no node takes a copy that stops before a record its own rows
// hold and the log lost: it asks for one past them all, and holds it to that again before
// the transfer and before the install. With no such copy it keeps its rows and says which.

// logGap is the records a log lost right after this node's checkpoint: from the first to
// through, the last before the next one it holds. peer is a node that applied them all,
// "" for none. The zero value is no gap.
type logGap struct {
	from, through uint64
	peer          string
}

// observeGap keeps [runningLog.gapNow], whether a peer's snapshot brings what the log
// lost after this node's checkpoint, and says a gap as it is found. at and stats are one
// beat's, at read first. Unread, what was found stays.
//
// ONLY ONCE THE CHECKPOINT STOOD OVER A WHOLE BEAT, so a busy log is asked nothing. A log
// that holds nothing above is no gap yet: the next record written shows it, and until
// then a leader just replaced answers the same.
func (s *stateLog) observeGap(ctx context.Context, running *runningLog, stance statelog.Stance,
	stats jetstream.LogStats, rows []coord.NodePositions) (bool, error) {

	at := stance.At
	gap, by := logGap{}, []string(nil)
	if running.spec.Replay == statelog.ReplayStrict && at.Seq < stats.LastSeq &&
		at.Seq+1 >= stats.FirstSeq && running.progress.stood(at.Seq) &&
		sameStream(stance.KeyedTo, stats.CreatedAt) && !running.runner.Diverged() {

		through, err := gapAfter(ctx, running.log, at.Seq)
		if err != nil {
			return running.gapNow().through > at.Seq, err
		}
		if through > 0 {
			gap = logGap{from: at.Seq + 1, through: through}
			if by, err = s.appliedThrough(ctx, running, stance, gap.through, rows); err != nil {
				return running.gapNow().through > at.Seq, err
			}
			if len(by) > 0 {
				gap.peer = by[0]
			}
		}
	}
	if gap != running.gap {
		running.gap = gap
		sayGap(ctx, running, gap)
	}
	running.runner.ObserveGap(statelog.LogGap{From: gap.from, Through: gap.through, By: by})
	if gap.peer == "" {
		running.brought.Store(nil)
		return false, nil
	}
	running.brought.Store(&gap)
	return true, nil
}

// gapNow is the records this log lost right after this node's checkpoint, where a peer
// applied them, so only its snapshot brings them; zero otherwise ([stateLog.observeGap]).
func (d *runningLog) gapNow() logGap {
	if gap := d.brought.Load(); gap != nil {
		return *gap
	}
	return logGap{}
}

// gapsNow is [runningLog.gapNow] of each log that has one now.
func (s *stateLog) gapsNow() map[string]logGap {
	gaps := map[string]logGap{}
	for _, running := range s.running() {
		if gap := running.gapNow(); gap.through > 0 {
			gaps[running.domain.Name()] = gap
		}
	}
	return gaps
}

// gapOf is the gap that n goes by on running's log: as it is now, or as the ask began
// where a beat has forgotten it since.
func (n joinNeed) gapOf(running *runningLog) logGap {
	began, now := n.gaps[running.domain.Name()], running.gapNow()
	if now.through >= began.through {
		return now
	}
	return began
}

// gapAfter is the last of the records l lost right after seq, zero for none: where it
// holds the next one, or nothing above.
func gapAfter(ctx context.Context, l *jetstream.DomainLog, seq uint64) (uint64, error) {
	next, held, err := l.FirstFrom(ctx, seq+1)
	if err != nil || !held || next == seq+1 {
		return 0, err
	}
	return next - 1, nil
}

// weighOnGap refuses a snapshot whose rows stop at a gap of the log too: this node would
// stand there again. Asked before the transfer and after it, since the log may lose more
// meanwhile, and only for a node that adopts because of one: any other is still better
// off at the gap than below the log's floor.
func weighOnGap(ctx context.Context, name string, l *jetstream.DomainLog, seq uint64) logWeighed {
	through, err := gapAfter(ctx, l, seq)
	switch {
	case err != nil:
		return logWeighed{unread: err}
	case through > 0:
		return logWeighed{refused: fmt.Errorf("%s's log lost the records from %d through %d, and the "+
			"artefact's rows stop at %d, so adopting it would leave this node waiting for them still",
			name, seq+1, through, seq)}
	}
	return logWeighed{}
}

// lostInside is what rows hold past above that l lost from between two records it holds; nil for none, and where an
// eviction of this node gives them up. stats is a reading of l just made.
func (s *stateLog) lostInside(ctx context.Context, domain statelog.Domain, l *jetstream.DomainLog,
	rows placedRows, stats jetstream.LogStats, above uint64) (*statelog.LostRows, error) {

	spec, at := domain.Stream(), rows.cp.At
	if spec.Replay != statelog.ReplayStrict || at.Seq <= above || !sameStream(stats.CreatedAt, rows.cp.KeyedTo) {
		return nil, nil
	}
	run, err := l.LostIn(ctx, stats, above+1, at.Seq)
	if err != nil || run.Last == 0 {
		return nil, err
	}
	// AT THE CHECKPOINT'S GENERATION, though they may have read it at an earlier one: it then passes for later than an eviction
	// made in between, and the node asks once too often.
	return s.unlessEvicted(ctx, domain, l, rows, func(statelog.ConsumedRecord) statelog.Position {
		return statelog.Position{Generation: at.Generation, Seq: run.Last}
	}, &statelog.LostRows{Stream: spec.Name, From: run.First, To: run.Last, Count: run.Count})
}

// weighOnRows refuses a copy that stops before a record this node's rows applied and the
// log lost. Every joiner's, since the log may lose one after the ask; and only against rows
// of the copy's own generation, a passed node's being answered for by record
// ([statelog.OfferRequest.Holding]).
func (s *stateLog) weighOnRows(ctx context.Context, domain statelog.Domain, l *jetstream.DomainLog,
	artefact statelog.DomainPosition) logWeighed {

	lost, err := s.onlyInRows(ctx, domain, l, artefact)
	switch {
	case err != nil:
		return logWeighed{unread: err}
	case lost != nil:
		return logWeighed{refused: fmt.Errorf("the log lost %s, which this node's rows hold and the "+
			"artefact's, at %d, do not, so adopting it could lose the last copy", lost, artefact.Seq)}
	}
	return logWeighed{}
}

// onlyInRows is what this node's rows applied of l past where artefact stops, and the log lost since; nil for none.
func (s *stateLog) onlyInRows(ctx context.Context, domain statelog.Domain, l *jetstream.DomainLog,
	artefact statelog.DomainPosition) (*statelog.LostRows, error) {

	rows, err := s.rowsOf(ctx, domain, l, l.Stats)
	if err != nil {
		return nil, err
	}
	if rows.untold != nil {
		return s.untoldRows(ctx, domain, l, rows)
	}
	at := rows.cp.At
	if !rows.found || at.Generation != artefact.Generation || at.Seq <= artefact.Seq {
		return nil, nil
	}
	stats, err := l.Stats(ctx)
	if err != nil {
		return nil, err
	}
	return s.lostInside(ctx, domain, l, rows, stats, artefact.Seq)
}

// appliedThrough is the peers whose rows applied running's log through seq: on this node's
// stream and generation, since a sequence of another names another record, and not evicted,
// since an evicted node donates nothing.
func (s *stateLog) appliedThrough(ctx context.Context, running *runningLog, stance statelog.Stance,
	seq uint64, rows []coord.NodePositions) ([]string, error) {

	var peers []string
	for _, row := range rows {
		pos, runs := row.Domains[running.domain.Name()]
		if runs && row.NodeID != s.nodeID && pos.Seq >= seq && pos.Generation == stance.At.Generation &&
			sameStream(pos.StreamCreatedAt, stance.KeyedTo) && !pos.LogDiverged {
			peers = append(peers, row.NodeID)
		}
	}
	// A STABLE ORDER, so the peer a line names does not flip between beats.
	slices.Sort(peers)
	evicted, err := s.evictedOn(ctx, running.domain, running.spec, running.standing(), peers)
	if err != nil {
		return nil, fmt.Errorf("engine: read which nodes are evicted from %s: %w", running.domain.Name(), err)
	}
	return slices.DeleteFunc(peers, func(peer string) bool { return evicted[peer] }), nil
}

// sayGap says a gap as it is found, or as a peer that applied it appears or goes. One that
// ended says nothing: the adoption that ended it does.
func sayGap(ctx context.Context, running *runningLog, gap logGap) {
	if gap == (logGap{}) {
		return
	}
	const leader = ". The log's leader answers for it: a follower of the broker's may still hold them"
	detail := "no node's row says it applied these records, so no snapshot brings them, and this " +
		"node's rows for this log stand here; a peer that comes back having applied them ends it. " + statelog.KeepAtBadRecord
	if gap.peer != "" {
		detail = "the peer applied these records before the log lost them, so this node adopts a " +
			"snapshot that holds them; a peer whose newest one is older takes another"
	}
	log.WarnContext(ctx, "statelog_records_lost",
		"domain", running.domain.Name(), "stream", running.spec.Name,
		"from", gap.from, "through", gap.through, "applied_by", gap.peer, "detail", detail+leader)
}

// snapshotWants is what peers asked this node's next snapshot to cover, by log.
type snapshotWants map[string]statelog.Position

// snapshotAskedFor takes a peer's ask that this node's newest snapshot is too old for: the
// loop takes another now, where this node's rows cover ALL the ask names, since a snapshot
// is adopted whole ([statelog.DonorDeps.Short]). Otherwise the next would be refused too.
func (s *stateLog) snapshotAskedFor(req statelog.OfferRequest) {
	wants := snapshotWants{}
	for name, need := range req.Need {
		running := s.Domain(name)
		if running == nil {
			return
		}
		at := running.runner.Committed()
		gen, named := req.Generations[name]
		if at.Seq < need || named && gen != at.Generation {
			return
		}
		wants[name] = statelog.Position{Stream: at.Stream, Generation: at.Generation, Seq: need}
	}
	s.wants.Store(&wants)
	s.nudgeSnapshot()
}

// wantsNewer reports whether a peer asked for more than m covers
// ([statelog.SnapshotDeps.Asked]).
func (s *stateLog) wantsNewer(m statelog.Manifest) bool {
	wants := s.wants.Load()
	if wants == nil {
		return false
	}
	for name, want := range *wants {
		if have := m.Domains[name]; have.Generation == want.Generation && have.Seq < want.Seq {
			return true
		}
	}
	return false
}

// copyJudgeBudget is the longest a donor holds an ask's answer to judge its snapshot. TWO
// SECONDS: well inside [statelog.OfferWindow], which the joiner spends on every donor together.
const copyJudgeBudget = 2 * time.Second

// leftByItsLog names the logs that no longer go on from this node's own snapshot m: restored
// from before it or built again, a log ends below it or holds another record there. Every log is
// asked at once, and ONE THAT DOESN'T ANSWER IN TIME ISN'T NAMED, or a slow broker would make a
// healthy donor look like none: the joiner holds m against its logs itself ([weighOnLog]).
func (s *stateLog) leftByItsLog(ctx context.Context, m statelog.Manifest) []string {
	ctx, cancel := context.WithTimeout(ctx, copyJudgeBudget)
	defer cancel()
	logs := s.openLogs()
	var mu sync.Mutex
	var left []string
	var wg sync.WaitGroup
	for _, domain := range registeredDomains() {
		at, named := m.Domains[domain.Name()]
		l := logs[domain.Name()]
		if !named || l == nil || !domain.ClaimsIdentity() {
			continue
		}
		wg.Go(func() {
			standing := statelog.CopyFollows
			stats, err := l.Stats(ctx)
			if err == nil {
				standing, err = statelog.StandingOfCopy(ctx, l, at,
					statelog.LogEnds{First: stats.FirstSeq, Last: stats.LastSeq}, s.removedOf(domain))
			}
			if err != nil {
				return
			}
			if s.left.news(domain.Name(), m, standing) {
				log.WarnContext(ctx, "statelog_snapshot_left_by_its_log", "node", s.nodeID, "domain", domain.Name(),
					"taken_at", m.TakenAt, "snapshot_seq", at.Seq, "log_ends_at", stats.LastSeq, "standing", string(standing),
					"detail", "the log no longer goes on from this node's newest snapshot, as after a restore from an "+
						"older copy or where it was deleted and built again, so it isn't offered to any node, and a "+
						"new one is taken as soon as this node's rows can be copied")
			}
			if standing != statelog.CopyFollows {
				mu.Lock()
				defer mu.Unlock()
				left = append(left, domain.Name())
			}
		})
	}
	wg.Wait()
	slices.Sort(left)
	return left
}

// leftLogs is what was last said of each log that a snapshot was held against: every ask for the
// snapshot asks the logs again, and the same answer is one line.
type leftLogs struct {
	mu   sync.Mutex
	said map[string]string
}

// news reports whether nothing has said yet that m stands so on domain's log. A snapshot the log
// goes on from is none, and has what is said next be new again.
func (l *leftLogs) news(domain string, m statelog.Manifest, standing statelog.CopyStanding) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if standing == statelog.CopyFollows {
		delete(l.said, domain)
		return false
	}
	now := m.Artifact + " " + string(standing)
	if l.said[domain] == now {
		return false
	}
	if l.said == nil {
		l.said = map[string]string{}
	}
	l.said[domain] = now
	return true
}
