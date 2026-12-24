package host

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	"github.com/crewlet/crewlet/internal/statelog"
)

// EVERY COPY THIS NODE KNOWS IS DAMAGED, REPAIRED AT ONCE. The cache repairs a
// copy as its damage is met, and holds a repair that ended nothing off for up
// to a day (cache.DamagedCopies), though what stopped it may have ended minutes
// later. [Server.RepairDamaged] has each of those copies repaired as an operator
// does ([Server.StartVerify] with repair), which nothing holds off, so whoever
// knows that the cause has ended need not name one.
//
// ONE COPY AT A TIME: a repair reads a whole repository in one of the node's few
// maintenance places and may download every pack of it again, so a node whose
// disk failed would otherwise do nothing else for as long as its repairs ran.
// The ask waits for none of them: what they came to is what still stands
// damaged, which code_copy_damaged goes on saying.

// repairQueue is the copies [Server.RepairDamaged] has taken up and not ended.
type repairQueue struct {
	mu sync.Mutex
	// waiting is the ids still to come to, the first taken up first; held is
	// those and the one being repaired, and is empty where nothing runs.
	waiting []string
	held    map[string]bool
}

// take adds the copies of damaged that are not held already, and reports
// whether there was nothing to do before them: whether somebody has to begin.
func (r *repairQueue) take(damaged []cache.DamagedCopy) (begin bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	idle := len(r.held) == 0
	if r.held == nil {
		r.held = map[string]bool{}
	}
	for _, d := range damaged {
		if !r.held[d.Repo] {
			r.held[d.Repo] = true
			r.waiting = append(r.waiting, d.Repo)
		}
	}
	return idle && len(r.held) > 0
}

// next lets the copy just ended go ("" for none) and answers the one to come
// to, false once none is left.
func (r *repairQueue) next(ended string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.held, ended)
	if len(r.waiting) == 0 {
		return "", false
	}
	id := r.waiting[0]
	r.waiting = r.waiting[1:]
	return id, true
}

// holds reports whether repoID waits for its repair or is in it.
func (r *repairQueue) holds(repoID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.held[repoID]
}

// RepairDamaged takes up every copy this node knows is damaged and answers them
// at once, each with why it stood damaged until now, to be repaired from here on
// one after another in the background. None is an answer: nothing here is known
// to be damaged. ErrStopping once [Server.Stop] has begun, which also ends a
// repair under way.
func (s *Server) RepairDamaged() ([]cache.DamagedCopy, error) {
	if !s.countWork() {
		return nil, ErrStopping
	}
	defer s.inflight.Done()
	// READ ONCE, BEFORE ANY REPAIR BEGINS: one refused at once would be answered
	// as a copy nobody is repairing, for a reason this very ask gave it.
	damaged := s.o.Cache.DamagedCopies()
	for i := range damaged {
		damaged[i].Repairing = true
	}
	if s.repairs.take(damaged) {
		s.inflight.Add(1)
		go s.repairTaken()
	}
	return damaged, nil
}

// repairTaken repairs the copies taken up until none is left, on a goroutine of
// the host's lifetime, counted in the work Stop waits for.
func (s *Server) repairTaken() {
	defer s.inflight.Done()
	for id, more := s.repairs.next(""); more; id, more = s.repairs.next(id) {
		s.repairCopy(id)
	}
}

// repairCopy repairs this node's copy of repoID and returns once that has
// ended. A copy no longer damaged when its turn comes (git's next failure in it
// may have had it built again) is left alone. It joins a repair already
// running, and waits for a check that repairs nothing, and for one of the
// node's maintenance places. A copy that cannot be checked here stays damaged,
// for a reason the cache keeps.
func (s *Server) repairCopy(repoID string) {
	for s.life.Err() == nil {
		d, damaged := s.o.Cache.DamagedCopy(repoID)
		if !damaged {
			return
		}
		v, err := s.startVerify(gitlet.RepoRef{ID: d.Repo, Name: d.Name}, true, statelog.Position{})
		var other *VerifyRunningError
		switch {
		case err == nil:
			<-v.ended // the host's stop ends the check, and this with it
			return
		case errors.As(err, &other):
			<-other.Running.ended
		case errors.Is(err, gitproc.ErrBusy):
			again, stop := s.busyWait()
			select {
			case <-again:
			case <-s.life.Done():
			}
			stop()
		default:
			s.log.Warn("code_copy_repair_refused", "repo", d.Name, "why", string(d.Why), "error", err)
			return
		}
	}
}

// busyWait is when a repair refused for want of a maintenance place asks again:
// after BusyRetryAfter, as a client refused one is told to, or a case's
// repairAgain.
func (s *Server) busyWait() (<-chan time.Time, func()) {
	if s.repairAgain != nil {
		return s.repairAgain()
	}
	t := time.NewTimer(BusyRetryAfter)
	return t.C, func() { t.Stop() }
}

// damagedCopies is the cache's damaged copies, each being repaired where the
// cache builds it again, where an operator's repair of it runs, and where
// RepairDamaged holds it.
func (s *Server) damagedCopies() []cache.DamagedCopy {
	out := s.o.Cache.DamagedCopies()
	for i, d := range out {
		out[i].Repairing = d.Repairing || s.repairs.holds(d.Repo) || s.verifies.repairing(d.Repo)
	}
	return out
}

// copiesNamed is how many damaged copies an alarm names, the others counted:
// enough to see whether one repository or one cause is behind them, in a line.
const copiesNamed = 3

// AlarmReading fills the damaged copies' part of an alarm reading
// ([statelog.KindCodeCopyDamaged]).
func (s *Server) AlarmReading(out *statelog.Reading) {
	damaged := s.damagedCopies()
	out.CodeCopiesDamaged = len(damaged)
	out.CodeCopiesDamagedSaid = saidCopies(damaged)
}

// saidCopies names the first copiesNamed of damaged, each with why it was not
// repaired and whether it is being repaired now, and counts the rest.
func saidCopies(damaged []cache.DamagedCopy) string {
	var said []string
	for _, d := range damaged[:min(len(damaged), copiesNamed)] {
		words := d.Name + " (" + d.Why.Said()
		if d.Repairing {
			words += "; being repaired now"
		}
		said = append(said, words+")")
	}
	if more := len(damaged) - len(said); more > 0 {
		said = append(said, fmt.Sprintf("and %d more", more))
	}
	return strings.Join(said, ", ")
}
