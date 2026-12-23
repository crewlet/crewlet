package sandbox

import "time"

// # A job is announced once, and again on a schedule
//
// A job its holder does not resume at once stays running on its row, and each
// poll finds it over again; announcing every time would write an event record
// per poll. As with the provider park notices (parknotice.go in the engine), a
// notice goes out once per change, here a new job ([PendingRun.LaunchID]): the
// events copy of a completion is published once per job. The seat still hears
// of a job it did not resume, since what made it wait may clear silently: the
// holder's own conditions re-fire it ([Coordinator.Readmit]), and the repeat
// is the backstop, on a doubling schedule from one poll interval to
// [reannounceCeilingPolls], to the seat's control topic alone.

// reannounceCeilingPolls is the most poll intervals a job its holder has not
// resumed waits between two announcements: twenty, five minutes at
// [DefaultPollInterval]. In polls, so a faster waiter keeps the same shape at
// its own scale. A condition that clears unsignalled resumes its job within
// five minutes, and [ResumeGiveUp] still sees several attempts. And inside the
// broker's delivery budget (internal/queue/jetstream's LeastTimeToDeadLetter),
// which TestAJobsNextAnnouncementIsOutBeforeItsLastCanDeadLetter holds, so a
// store's silence never leaves a completion whose only copy is its dead letter.
// See the package doc, "Collection failures".
const reannounceCeilingPolls = 20

// announced is one turn's last announced job and its schedule: its turn's
// answer, or, with over, its passes' end ([PendingRun.announcesOver]), each a
// fact of its own, so the end's first announcement is never taken for a repeat.
type announced struct {
	launch string
	over   bool
	// unreached is whether the job was given up with its box out of reach
	// ([types.ExecutorFinished.Unreached]) rather than seen over.
	unreached bool
	// holder is the lease the run was held under when it was announced.
	holder Fence
	at     time.Time
	// times is how often it went out, 0 where the first did not.
	times int
}

// announcing reports whether run's completion is due to be announced now, and
// whether this is its job's first announcement, recording it as made. The
// first is due at once; each one after it waits twice as long as the one
// before, from the waiter's interval to [reannounceCeilingPolls] of them. It is
// due at once again where it says what its seat's holder has not heard, on whose
// word that holder closes the job's tools: a job given up unreached is now seen
// over, or the run has a new holder, which may have opened them again. asGivenUp
// is unreached as the announcement says it: false for a job this waiter saw over,
// whose box going silent since says nothing of it.
func (w *Waiter) announcing(run PendingRun, unreached bool) (asGivenUp, first, due bool) {
	now := w.now()
	w.mu.Lock()
	defer w.mu.Unlock()
	last, seen := w.announced[run.TurnID]
	seen = seen && last.launch == run.LaunchID
	unreached = unreached && (!seen || last.unreached)
	over, holder := run.announcesOver(), Fence{Owner: run.Owner, Epoch: run.OwnerEpoch}
	if !seen || last.times == 0 || last.over != over {
		w.announced[run.TurnID] = announced{launch: run.LaunchID, over: over, unreached: unreached,
			holder: holder, at: now, times: 1}
		return unreached, true, true
	}
	ceiling := w.interval * reannounceCeilingPolls
	wait := w.interval << min(last.times-1, 16)
	if wait <= 0 || wait > ceiling {
		wait = ceiling
	}
	unheard := (last.unreached && !unreached) || last.holder != holder
	if !unheard && now.Sub(last.at) < wait {
		return unreached, false, false
	}
	last.unreached, last.holder = unreached, holder
	last.at, last.times = now, last.times+1
	w.announced[run.TurnID] = last
	return unreached, false, true
}

// unannounce takes back an announcement that did not go out, so the next poll
// makes it again. What the waiter saw of the job is kept: one seen over is over,
// whatever its box says by then.
func (w *Waiter) unannounce(turnID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if last, seen := w.announced[turnID]; seen {
		last.at, last.times = time.Time{}, last.times-1
		w.announced[turnID] = last
	}
}
