package executor

import "github.com/crewlet/crewlet/internal/events/types"

// subagentLedger is which of a run's sub-agents its main agent has heard from,
// off the records its harness writes ([types.SubagentGap]): a decoder says each
// one's start and end, and each request and reply of the main agent's, and
// embeds it, so the run's collection takes its gap ([subagentGapper]).
//
// A SUB-AGENT IS HEARD ONCE THE MAIN AGENT REPLIES TO A REQUEST MADE AFTER ITS
// END, whatever the end: an answer, a failure, a step limit of its own. One the
// main agent stopped itself is owed no answer ([subagentDismissed]). One still working as the run ended was cut, and one
// that ended with no such reply answered nobody; a reply already on its way as
// it ended is to a request that held nothing of it.
type subagentLedger struct {
	open peakMap[string, subagentState]
	// cut is whether one was stopped from outside, its answer never to come
	// whatever the main agent replied since, and unheard whether one's end was kept
	// from the main agent.
	cut, unheard bool
}

// subagentState is how far an unheard sub-agent came: ended, stopped at work
// where it was; told, the main agent having made a request since; handed, its
// answer put to the main agent; and asked, the main agent having made a request
// since that.
type subagentState struct{ ended, stopped, told, handed, asked bool }

// subagentStarted says the sub-agent id works, again where it ended before.
func (l *subagentLedger) subagentStarted(id string) {
	if id != "" {
		l.open.put(id, subagentState{})
	}
}

// subagentEnds says a working sub-agent came to an end, stopped where it was
// stopped rather than done. One never started, or heard already, is no end:
// a harness says one end on several lines.
func (l *subagentLedger) subagentEnds(id string, stopped bool) {
	if state, ok := l.open.get(id); ok && !state.ended {
		l.open.put(id, subagentState{ended: true, stopped: stopped})
	}
}

// subagentAtWork reports whether the sub-agent id works.
func (l *subagentLedger) subagentAtWork(id string) bool {
	state, ok := l.open.get(id)
	return ok && !state.ended
}

// subagentDismissed says the main agent stopped the sub-agent id itself: it
// waits for nothing of it, so the run's end right after leaves no gap.
func (l *subagentLedger) subagentDismissed(id string) {
	l.subagentEnds(id, true)
	l.open.take(id)
}

// subagentCut says an unheard sub-agent was stopped from outside the run.
func (l *subagentLedger) subagentCut(id string) {
	if _, ok := l.open.take(id); ok {
		l.cut = true
	}
}

// subagentUnheard says the sub-agent id ended and its main agent is never told.
func (l *subagentLedger) subagentUnheard(id string) {
	l.open.take(id)
	l.unheard = true
}

// subagentHanded says the main agent was handed the end of the sub-agent id, for
// a harness whose records tell it from the end ([mainAsksHanded]).
func (l *subagentLedger) subagentHanded(id string) {
	if state, ok := l.open.get(id); ok && state.ended {
		state.handed = true
		l.open.put(id, state)
	}
}

// subagentHandedOn says a sub-agent's own sub-agent id ended, stopped where it was
// stopped: its answer is its parent's to hear, and a parent that never did is
// itself owed or cut.
func (l *subagentLedger) subagentHandedOn(id string, stopped bool) {
	if l.subagentEnds(id, stopped); !stopped {
		l.open.take(id)
	}
}

// mainAsks says the main agent made a request: it holds every end so far.
func (l *subagentLedger) mainAsks() {
	for id, state := range l.open.m {
		if state.ended {
			state.handed = true
			l.open.put(id, state)
		}
	}
	l.mainAsksHanded()
}

// mainAsksHanded says the main agent made a request: it holds every end handed
// so far, and no other, as a harness that keeps a busy main agent's answers
// back makes requests without them.
func (l *subagentLedger) mainAsksHanded() {
	for id, state := range l.open.m {
		if state.ended {
			state.told, state.asked = true, state.handed
			l.open.put(id, state)
		}
	}
}

// mainFinished says the main agent ended its turn by itself: one it was told had
// ended is owed nothing more, its answer read or left unread by choice.
func (l *subagentLedger) mainFinished() {
	for id, state := range l.open.m {
		if state.told {
			l.open.take(id)
		}
	}
}

// mainReplied says the main agent replied to its latest request.
func (l *subagentLedger) mainReplied() {
	for id, state := range l.open.m {
		if state.asked {
			l.open.take(id)
		}
	}
}

// mainAnswered is both, for a harness whose records show a reply alone.
func (l *subagentLedger) mainAnswered() {
	l.mainAsks()
	l.mainReplied()
}

// subagentGap implements [subagentGapper].
func (l *subagentLedger) subagentGap() types.SubagentGap {
	if l.cut || l.unheard || l.open.len() > 0 {
		return types.SubagentCut
	}
	return ""
}

// subagentWorked implements [subagentWorker]. NOT ONE THE MAIN AGENT STOPPED
// ITSELF, or went on from: it cost the run no answer.
func (l *subagentLedger) subagentWorked() bool {
	for _, state := range l.open.m {
		if !state.ended || state.stopped {
			return true
		}
	}
	return l.cut
}

// subagentGapper is a decoder that knows which of its run's sub-agents the main
// agent never heard from ([subagentLedger]).
type subagentGapper interface {
	// subagentGap is the run's [sandbox.Result.SubagentGap].
	subagentGap() types.SubagentGap
}

// subagentWorker is a decoder that knows whether one of its run's sub-agents was
// cut at work. THAT ALONE LEAVES NO SPEND OUT: one ended inside a tool had every
// request answered, so the run is short by it only where a request was out too,
// as its harness says of any ([lostSignsOf]).
type subagentWorker interface{ subagentWorked() bool }

// subagentsOnRecord is a decoder that learns whether its run's sub-agents were
// heard from the harness's records, not its stream, and whether this run may
// have had one: a record that was not read then leaves that unknown.
type subagentsOnRecord interface{ subagentsOnRecord() bool }
