package engine

import (
	"slices"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// mayJoinFor reports whether work for wake may join a run that works for run, THE ONE
// RULE every way for work into a running run asks: a message about its work ([joins]),
// another run's start it is given ([Engine.takeOverCheck]), new work its seat judges part
// of it ([Engine.takersOf]), and both ways round a meet of two runs ([mayMeet]). Not a
// person's note to the run ([runSteers.File]), whom the chart or the company lets steer the
// seat: it is about the work the run is on, whosever that is, and no work of theirs.
//
// EVERYBODY ELSE'S JOINS EVERYBODY ELSE'S (ADR-3065): a message's header says who wrote
// it. AN OUTSIDER WHO WROTE AN EMAIL JOINS ONLY A RUN FOR THE SAME OUTSIDER, and nobody
// else's work joins theirs: a run works for one, to its end, so their words in a
// colleague's run would be done in the colleague's name, and a colleague's work in their run in
// theirs. WORK THAT CAME WITH THEIR WORDS brings them to no run without ([types.WorkingFor.BringsWordsTo]).
func mayJoinFor(wake, run types.WorkingFor) bool {
	if wake.Kind != types.WorkingForOutsider && run.Kind != types.WorkingForOutsider {
		return !wake.BringsWordsTo(&run)
	}
	// ONE THAT NAMES NO THREAD joins nothing: it is nobody's in particular.
	return wake.IsOutsiders() && wake.Kind == run.Kind && wake.Login == run.Login
}

// mayMeet reports whether a run that works for a and one that works for b may talk in a meet: each says
// what its own work came with, so each has to be let into the other ([mayJoinFor]). Asked one way, a run
// without an outsider's words would call one that has them and hear them as its own work's.
func mayMeet(a, b types.WorkingFor) bool { return mayJoinFor(a, b) && mayJoinFor(b, a) }

// apartLine is why one run of a seat may not take what another works on, as the run that
// asks is told it: true of either of the two, whichever works for the outsider or came with their words.
const apartLine = "one of the two works for " + types.OutsiderSaid + ", or came with their words, and such work is " +
	"shared only with a run that has the same"

// runsFor is whom run works for, as [mayJoinFor] reads it.
func runsFor(run sandbox.PendingRun) types.WorkingFor { return whomOf(sandbox.CarrierOf(run)) }

// whomOf is whom w names, nobody for nil.
func whomOf(w *types.WorkingFor) types.WorkingFor {
	if w == nil {
		return types.WorkingFor{Kind: types.WorkingForNobody}
	}
	return *w
}

// joins reports whether ev, from o and about run's work, may join run ([mayJoinFor]).
//
// WHAT IS NOBODY'S WORK JOINS WHOEVER'S RUN IT IS ABOUT: the outcome of the seat's own
// act and the engine's own record, each carrying nobody, and the notice that the run's
// task is over ([tellsOwnEnd]), which asks for nothing and starts no turn. Kept from an
// outsider's run, a check that failed on its push would start the seat's own turn on it: AT
// A VENDOR'S TOO, whoever's words the seat's runs have as it fails
// ([types.ExternalNotification.SentFor]), since no word of theirs is in it. Any other that
// says whose words it came with is somebody's, and asks as any does.
func joins(ev *events.Event, o wakeOrigin, run sandbox.PendingRun) bool {
	return tellsOwnEnd(ev) || (o.self || o.engine) && (o.workingFor == nil || vendors(ev)) ||
		mayJoinFor(whomOf(o.workingFor), runsFor(run))
}

// vendors reports whether ev is a vendor's notice, no writer of the engine's behind it.
func vendors(ev *events.Event) bool {
	n, ok := events.DataAs[*types.ExternalNotification](ev)
	return ok && n != nil && n.Writer == nil
}

// namesNobody reports whether ev is a vendor's notice that names nobody who caused it ([notify.CausedBy]). A failed
// check by nobody is one, and still belongs to the run that made the commit.
func namesNobody(ev *events.Event) bool {
	if !vendors(ev) {
		return false
	}
	n, _ := events.DataAs[*types.ExternalNotification](ev)
	return notify.CausedBy(n.Sender, n.Metadata) == ""
}

// mayJoin reports whether every one of evs, mail of handle's seat, may join run ([joins]).
func (e *Engine) mayJoin(handle string, run sandbox.PendingRun, evs ...*events.Event) bool {
	return !slices.ContainsFunc(evs, func(ev *events.Event) bool {
		return !joins(ev, e.originOf(handle, ev), run)
	})
}

// heldApart is the runs of runs at work on what ev, from o, is about and which it may not
// join ([joins]): in its conversation or answering there, on its item, or on a commit it
// speaks of. It waits for them, since a second turn on that work would collide with the
// first, and then runs as a turn of its own.
//
// NEVER FOR ONE THAT ONLY WROTE THERE, beside which it starts a turn as anything else does:
// one line of news in somebody's own conversation with the seat would keep all they write
// there waiting for as long as that run goes on. One that read a message there works it,
// and no other run of the seat may ([sandbox.ErrConversationBusy]).
func heldApart(runs []sandbox.PendingRun, ev *events.Event, o wakeOrigin, work map[string]runWork) []routed {
	var out []routed
	for _, run := range runs {
		switch aboutRun(run, o, work[run.TurnID]) {
		case ruleConversation, ruleRead, ruleCommit, ruleWorkItem:
			if !joins(ev, o, run) {
				out = append(out, routed{run, ruleOtherWhom})
			}
		}
	}
	return out
}
