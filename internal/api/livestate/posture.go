package livestate

import (
	"cmp"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/worklet"
)

// THE SEATS' POSTURE, as an item's flow reads it (ADR-0162): which Worklet
// items each seat's turn and runs are on, the item a run of it waits on a
// person over, and why the seat cannot take a turn. The stop is [stopOf], the
// one ranking the seat's own state reads, so an item never says a seat is held
// for a reason its seat's row does not.
//
// LIVE ONLY ONCE EVERY RECORD IT READS HAS LANDED: the placement read, the
// pause record, the durable run record and a budget report. Before then a
// stopped seat would read as free, which is the answer `flow_live: false`
// exists to refuse. A provider park has no record to read, only its event,
// so a projection that started while a seat was parked learns it at the
// engine's next park or probe, as the seat's row does.

// stopCauses is each stop reason as an item's flow names it.
var stopCauses = map[StoppedReason]worklet.FlowCause{
	StoppedPaused:   worklet.FlowCausePaused,
	StoppedUnplaced: worklet.FlowCauseUnplaced,
	StoppedBudget:   worklet.FlowCauseBudget,
	StoppedProvider: worklet.FlowCauseLimit,
	StoppedEnding:   worklet.FlowCauseEnding,
}

// PostureSeat is one agent seat as [LiveState.Posture] reads it: the handle an
// item is assigned to, and the runs it holds at once (its
// sandbox.max_concurrent_runs), 0 for a seat no number limits.
type PostureSeat struct {
	Handle string
	Runs   int
}

// Posture answers the seats' posture now. seats names the company's agent
// seats by agent id: the flow keys a seat by the handle an item is assigned
// to, the projection by the id derived from it (ADR-0013). A seat with nothing
// to state is left out, which the flow reads as free.
func (s *LiveState) Posture(seats map[string]PostureSeat) worklet.Posture {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.placement == nil || !s.pausesRead || !s.runsRead || s.budget == nil {
		return worklet.Posture{}
	}
	out := worklet.Posture{Live: true, Seats: map[string]worklet.SeatPosture{}}
	for id, seat := range seats {
		if seat.Handle == "" {
			continue
		}
		if posture, ok := s.postureOf(id, seat.Runs); ok {
			out.Seats[seat.Handle] = posture
		}
	}
	return out
}

// postureOf is one seat's posture, holding runs runs at once, 0 for no number, and
// whether it states anything.
//
// Called under s.mu.
func (s *LiveState) postureOf(agentID string, runs int) (worklet.SeatPosture, bool) {
	agent := s.agents[agentID]
	var out worklet.SeatPosture
	if turnWorks(agent) {
		turns := workingTurns(agent)
		slices.SortFunc(turns, func(a, b *LiveTurn) int {
			return cmp.Or(newStamp(a.StartedAt).chronological(newStamp(b.StartedAt)),
				cmp.Compare(a.TurnID, b.TurnID))
		})
		for _, turn := range turns {
			if item := worklistItem(turn.WorkItem); item != "" {
				out.On = append(out.On, worklet.PostureItem{Item: item,
					Cause: worklet.FlowCauseTurn, Since: instant(turn.StartedAt)})
			}
		}
	}
	// EVERY RUN WAITING ON A PERSON, oldest first. It holds the seat's other
	// items only while the seat's runs fill its cap: a seat with a run's
	// slot free takes other work beside it, and one no number limits always has.
	// A RUN STILL TO BE CLOSED HOLDS ITS SLOT, and its item is worked on until it can't be.
	held, closing := s.runsHeldBy(agentID), s.endingsHeldBy(agentID)
	out.Full = runs > 0 && len(held)+len(closing) >= runs
	for _, run := range closing {
		if item := worklistItem(run.Entry.WorkItem); item != "" && !run.Ending.Stuck {
			out.On = append(out.On, worklet.PostureItem{Item: item,
				Cause: worklet.FlowCauseRun, Since: instant(run.Entry.StartedAt)})
		}
	}
	for _, run := range held {
		item := worklistItem(run.WorkItem)
		if item == "" {
			continue
		}
		switch run.Status {
		case ExecutorLaunching, ExecutorRunning, ExecutorAnswered:
			out.On = append(out.On, worklet.PostureItem{Item: item,
				Cause: worklet.FlowCauseRun, Since: instant(run.StartedAt)})
		case ExecutorAwaiting, ExecutorReseed:
			out.Parked = append(out.Parked, worklet.PostureItem{Item: item,
				Cause: worklet.FlowCauseParked, Since: instant(run.PausedAt)})
		}
	}
	if reason, stopped := s.stopOf(agentID, agent); stopped {
		out.Stop = stopCauses[reason]
		out.StopSince, out.StopUntil = s.stopBounds(reason, agent)
	}
	return out, len(out.On) > 0 || len(out.Parked) > 0 || out.Stop != ""
}

// stopBounds is when a stop began and when it lifts, where the projection
// knows: a pause from its instant and until a person resumes it, a model
// limit from its report until the vendor's reset, a budget until its last
// refusing window turns over. A seat no node holds says neither, nor does one
// whose last run can't be closed: the row says when that was decided, not since
// when it fails.
//
// Called under s.mu.
func (s *LiveState) stopBounds(reason StoppedReason, agent *agentLive) (since, until time.Time) {
	switch reason {
	case StoppedPaused:
		return instant(agent.paused.At), time.Time{}
	case StoppedProvider:
		limit := agent.providerLimit
		if limit.ResetsAt != nil {
			until = instant(*limit.ResetsAt)
		}
		return instant(limit.Since), until
	case StoppedBudget:
		var windows []WindowMeter
		if agent != nil && agent.budget != nil {
			windows = agent.budget.Windows
		}
		if s.budget != nil {
			windows = append(slices.Clone(windows), s.budget.Org.Windows...)
		}
		return time.Time{}, refusedUntil(windows, s.clock())
	}
	return time.Time{}, time.Time{}
}

// refusedUntil is when every window refusing now has turned over: the seat
// takes a turn again only once none refuses.
func refusedUntil(windows []WindowMeter, now time.Time) time.Time {
	var until time.Time
	for _, w := range windows {
		if !refusing([]WindowMeter{w}, now) {
			continue
		}
		if at := instant(w.ResetsAt); at.After(until) {
			until = at
		}
	}
	return until
}

// runsHeldBy is the seat's runs in flight, oldest first.
//
// Called under s.mu.
func (s *LiveState) runsHeldBy(agentID string) []ExecutorEntry {
	var out []ExecutorEntry
	for _, held := range s.executors {
		if held.entry.AgentID == agentID {
			out = append(out, held.entry)
		}
	}
	slices.SortFunc(out, func(a, b ExecutorEntry) int {
		return cmp.Or(newStamp(a.StartedAt).chronological(newStamp(b.StartedAt)),
			cmp.Compare(a.TurnID, b.TurnID))
	})
	return out
}

// endingsHeldBy is the seat's runs still to be closed, the oldest first.
//
// Called under s.mu.
func (s *LiveState) endingsHeldBy(agentID string) []ExecutorRecord {
	var out []ExecutorRecord
	for _, rec := range s.endings {
		if rec.Entry.AgentID == agentID {
			out = append(out, rec)
		}
	}
	slices.SortFunc(out, func(a, b ExecutorRecord) int {
		return cmp.Or(newStamp(a.Entry.StartedAt).chronological(newStamp(b.Entry.StartedAt)),
			cmp.Compare(a.Entry.TurnID, b.Entry.TurnID))
	})
	return out
}

// worklistItem is a Worklet item's id, empty for an item of another tracker
// or none: the flow is read over Worklet's own items.
func worklistItem(item *types.WorkItem) string {
	if item == nil || item.Backend != types.WorkWorklet {
		return ""
	}
	return item.ID
}

// instant is a wire instant, zero where it is absent or does not parse.
func instant(raw string) time.Time {
	at := newStamp(raw)
	if !at.valid {
		return time.Time{}
	}
	return at.t
}
