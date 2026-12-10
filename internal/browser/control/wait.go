package control

import (
	"context"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
)

// Outcome is what a wait for a hand-back came to ([Job.Wait]).
type Outcome string

// The outcomes of a wait.
const (
	// OutcomeEnded is one or more of the job's ends of a person's control the
	// model was not told of through a wait, each in [Ends.Ends].
	OutcomeEnded Outcome = "ended"
	// OutcomeStillHeld is a person holding the browser still at the bound.
	OutcomeStillHeld Outcome = "still_held"
	// OutcomeNotTaken is nobody holding the browser at the bound, or nobody
	// able to take it at all.
	OutcomeNotTaken Outcome = "not_taken"
	// OutcomeUnavailable is a wait that could not tell: the lease unread at
	// the bound, or the job's control closed under it.
	OutcomeUnavailable Outcome = "unavailable"
)

// Ends is a wait's answer, as the model reads it: what it came to, every end
// it tells, oldest first, never nil, and what to do next, in the engine's
// words.
type Ends struct {
	Outcome Outcome `json:"outcome"`
	Ends    []End   `json:"ends"`
	Next    string  `json:"next"`
}

// End is one end of a person's control as a wait tells it: who held the
// browser, by their seat's handle, a name as a view's holder is, from when to
// when on the store's clock, how it ended, what they said and their note
// where their hand-back through this job ended it, and the tabs opened and
// closed while they held it as the box reported them, nil where no report
// came within [HoldReportWait].
type End struct {
	By      string                  `json:"by" untrusted:"name"`
	From    time.Time               `json:"from"`
	To      time.Time               `json:"to"`
	EndedBy coord.BrowserControlEnd `json:"ended_by"`
	Result  browser.HandBackResult  `json:"result,omitempty"`
	Note    string                  `json:"note,omitempty" untrusted:"fence"`
	Tabs    *Tabs                   `json:"tabs"`
}

// Tabs is what a box reported of the tabs a hold saw opened and closed, at
// most browser.MaxReportTabs each way, More counting the rest.
type Tabs struct {
	Opened []Tab `json:"opened"`
	Closed []Tab `json:"closed"`
	More   int64 `json:"more"`
}

// Tab is a reported tab as a wait tells it: its title and origin, each the
// page's words.
type Tab struct {
	Title  string `json:"title" untrusted:"name"`
	Origin string `json:"origin" untrusted:"name"`
}

// Unavailable is a wait's answer where nothing can tell whether a person
// holds the browser: no opening of the job's on the node asked, or none yet.
func Unavailable() Ends { return Ends{Outcome: OutcomeUnavailable, Ends: []End{}, Next: unknownWords} }

// Untakable is a wait's answer where nobody can take the browser: a job whose
// node follows no control or whose box cannot hold ([Job.Wait]), or whose hub
// never serves, which its caller answers without asking it.
func Untakable() Ends { return Ends{Outcome: OutcomeNotTaken, Ends: []End{}, Next: untakableWords} }

// untoldEnd is an end of a person's control the job told its box of that no
// wait has answered: its trace as the job knows it, the person's note among
// it, and whether its box's report is in or [HoldReportWait] passed.
type untoldEnd struct {
	held  Held
	ready bool
}

// Wait waits, within ctx, for a person's control of the job's browser to end
// (the package doc's "A run waits for a hand-back"): every end the job queued
// that no wait told is answered at once, once each is ready, its box's report
// in or HoldReportWait passed; otherwise the live hold's end or the next
// hold's, if one comes and ends within bound, else still_held, not_taken, or
// unavailable while the lease is unread. Past bound it answers the ends ready
// before the first that is not, so it answers within HoldReportWait of bound.
// told is queued for each end answered, before the answer. A nil job, its node
// following no control, answers [Untakable] at once, as does a job whose box
// cannot hold, the newest check-in saying its supervisor answers and none
// naming the hold among what it plays, which a take finds alike, once no end
// is untold.
func (j *Job) Wait(ctx context.Context, bound time.Duration) (Ends, error) {
	if j == nil {
		return Untakable(), nil
	}
	due := time.NewTimer(bound)
	defer due.Stop()
	passed := false
	for {
		j.mu.Lock()
		before := j.saidLocked()
		answer, done := j.waitLocked(passed)
		moved := j.waits
		wake := j.movedLocked(before)
		j.mu.Unlock()
		if wake != nil {
			wake()
		}
		if done {
			return answer, nil
		}
		select {
		case <-moved:
		case <-due.C:
			passed = true
		case <-ctx.Done():
			return Ends{}, ctx.Err()
		}
	}
}

// waitLocked is a wait's answer now, its bound passed or not, and whether it
// is one: the untold ends a wait answers now ([Job.answerableLocked]), with
// told queued for each; else [Untakable] where the box cannot hold
// ([Job.untakableLocked]) and no end is untold; else, once the bound passed
// with none untold, what the last read says. Under mu.
func (j *Job) waitLocked(passed bool) (Ends, bool) {
	if n := j.answerableLocked(passed); n > 0 {
		ends := make([]End, 0, n)
		for _, u := range j.untold[:n] {
			ends = append(ends, endOf(u.held))
			j.commands.told(u.held.Tenure.Epoch)
		}
		j.untold = slices.Delete(j.untold, 0, n)
		next := browser.SnapshotWords
		if j.read && !j.unread && j.live != nil {
			next = refusalWords(j.boundary, j.live.Holder.Seat, j.live.TakenAt)
		}
		return Ends{Outcome: OutcomeEnded, Ends: ends, Next: next}, true
	}
	switch {
	case j.closed:
		return Unavailable(), true
	case j.untakableLocked() && len(j.untold) == 0:
		return Untakable(), true
	case !passed || len(j.untold) > 0:
		return Ends{}, false
	case !j.read || j.unread:
		return Unavailable(), true
	case j.live != nil:
		return Ends{Outcome: OutcomeStillHeld, Ends: []End{},
			Next: refusalWords(j.boundary, j.live.Holder.Seat, j.live.TakenAt)}, true
	}
	return Ends{Outcome: OutcomeNotTaken, Ends: []End{}, Next: notTakenWords}, true
}

// answerableLocked is how many of the untold ends, oldest first, a wait
// answers now: all of them once each is ready, or the job closed; past the
// wait's bound, those before the first not yet ready, which is ready within
// HoldReportWait of its end, so holds that keep ending under a wait never keep
// it past that. Under mu.
func (j *Job) answerableLocked(passed bool) int {
	first := slices.IndexFunc(j.untold, func(u untoldEnd) bool { return !u.ready })
	switch {
	case first < 0 || j.closed:
		return len(j.untold)
	case passed:
		return first
	}
	return 0
}

// untakableLocked is whether the job's box cannot hold, so nobody can take
// its browser: the newest check-in says the box's supervisor answers, and no
// check-in named the hold among what it plays, a launch's helper never
// changing; a take finds it so too (internal/api/browserapi's 409
// control_unavailable naming the box). A relay's own check-in, its
// supervisor absent, says neither. Under mu.
func (j *Job) untakableLocked() bool {
	return j.answering && !slices.Contains(j.plays, browser.PlayHold)
}

// untoldLocked keeps h, a tenure whose end the job queued words for, untold
// until a wait answers it, the newest coord.MaxBrowserControlEnds kept, as
// the box keeps them. Under mu.
func (j *Job) untoldLocked(h Held) {
	j.untold = append(j.untold, untoldEnd{held: h})
	if over := len(j.untold) - coord.MaxBrowserControlEnds; over > 0 {
		j.untold = slices.Delete(j.untold, 0, over)
	}
	j.movedWaitsLocked()
}

// reportedLocked has the untold end of h's tenure, if any, answer a wait with
// h's report, nil for none: its trace is being published. Under mu.
func (j *Job) reportedLocked(h Held) {
	for i := range j.untold {
		if u := &j.untold[i]; u.held.Tenure.Epoch == h.Tenure.Epoch {
			u.held.Report, u.ready = h.Report, true
			j.movedWaitsLocked()
		}
	}
}

// movedWaitsLocked wakes every wait to look again. Under mu.
func (j *Job) movedWaitsLocked() {
	close(j.waits)
	j.waits = make(chan struct{})
}

// endOf is h's end as a wait tells it.
func endOf(h Held) End {
	t := h.Tenure
	e := End{By: t.Holder.Seat, From: t.TakenAt.UTC(), To: t.EndedAt.UTC(), EndedBy: t.EndedBy, Result: h.Result,
		Note: h.Note}
	if r := h.Report; r != nil {
		e.Tabs = &Tabs{Opened: tabsOf(r.TabsOpened), Closed: tabsOf(r.TabsClosed), More: r.More}
	}
	return e
}

// tabsOf is reported tabs as a wait tells them, never nil.
func tabsOf(reported []browser.ReportedTab) []Tab {
	tabs := make([]Tab, 0, len(reported))
	for _, t := range reported {
		tabs = append(tabs, Tab{Title: t.Title, Origin: t.Origin})
	}
	return tabs
}
