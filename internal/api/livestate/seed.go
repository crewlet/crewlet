package livestate

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/tokens"
)

// History is what a projection is seeded with when its process starts.
//
// Without it every surface built from the projection starts EMPTY in every
// process, so a restart or a node joining a fleet shows a company that has
// apparently done nothing, beside a store that says otherwise.
//
// EVERY HALF IS THE FLEET'S, read from every live data node's event store
// (internal/eventfan): each holds only what that node published and the custody
// batches it keeps, so a seed from this node alone describes a third of a
// three-node fleet. Which nodes answered is [History.Coverage], reported
// rather than hidden.
type History struct {
	// Events are persisted feed rows, in any order.
	Events []FeedRow

	// Spend is the per-phase spend records inside [LiveSpendWindow], in any
	// order. Past [SpendRecordLimit] only the newest are kept.
	Spend []tokens.Record

	// Turns are each seat's newest turns, in any order: what a seat's last
	// turn is seeded from, and every turn it left PARKED on a detached
	// executor, each still its turn after the restart.
	Turns []store.Turn

	// Coverage is which nodes the reads above were answered by. Its
	// Complete is false when any read failed, since what that read would
	// have said is then missing whoever answered the others.
	Coverage eventfan.Coverage
}

// Seed folds stored history into the projection and reports what moved.
//
// SAFE AGAINST THE LIVE STREAM IN EITHER ORDER, which is what lets the caller
// subscribe FIRST and read the store second, so no event published between
// the two is lost. An event that arrives both ways is recognised by its id and
// listed and counted once, whichever way reached the projection first, and
// history lands behind the live rows it predates rather than after them. A
// turn the stream already moved is left as the stream left it.
func (s *LiveState) Seed(h History) Change {
	s.mu.Lock()
	defer s.mu.Unlock()
	var change Change
	change.Events = s.seedFeed(h.Events)
	change.Tokens = s.seedSpend(h.Spend)
	for _, id := range s.seedTurns(h.Turns, false) {
		change.agentMoved(id)
	}
	coverage := h.Coverage
	coverage.Nodes = slices.Clone(coverage.Nodes)
	s.seededFrom = &coverage
	return change
}

// SeededFrom is which nodes the startup seed read, and false before a seed
// ran. It is what says, beside screens that start from history, whether that
// history is the whole fleet's or is missing a node that did not answer.
func (s *LiveState) SeededFrom() (eventfan.Coverage, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seededFrom == nil {
		return eventfan.Coverage{}, false
	}
	c := *s.seededFrom
	c.Nodes = slices.Clone(c.Nodes)
	return c, true
}

// seedTurns sets each seat's last turn and parked turn from its stored turns,
// returning the agent ids of the seats it moved.
//
// BY THE TURN'S AGENT ID, the row's only seat identity: two seats may share
// the role name it ran under.
//
// A SEED FILLS ONLY WHAT NO LIVE EVENT SET since the last feed gap (package
// doc's ORDERING): a parked turn the stream has not moved or seen end; the
// removal of a turn the store says ended; a last turn, from a turn whose end
// the stream never showed, read before any it did (the list may lag).
//
// endsFinal is a reconcile's ([LiveState.ReconcileTurns]): an end the list
// reads takes its turn off the seat even where a live event moved it.
func (s *LiveState) seedTurns(turns []store.Turn, endsFinal bool) []string {
	bySeat := map[string][]store.Turn{}
	for _, t := range turns {
		if t.AgentID != "" && t.TurnID != "" {
			bySeat[t.AgentID] = append(bySeat[t.AgentID], t)
		}
	}
	var moved []string
	for _, id := range slices.Sorted(maps.Keys(bySeat)) {
		list := bySeat[id]
		slices.SortFunc(list, func(a, b store.Turn) int {
			return cmp.Or(b.StartedAt.Compare(a.StartedAt), cmp.Compare(b.TurnID, a.TurnID))
		})
		agent := s.ensureAgent(id)
		before := agent.overlay()
		for _, t := range list {
			if s.endedTurns.has(t.TurnID) || agent.lastTurn != nil && t.TurnID == agent.lastTurn.TurnID {
				break
			}
			if !t.Complete {
				continue
			}
			outcome := OutcomeCompleted
			switch {
			case t.Stopped:
				outcome = OutcomeStopped
			case t.Failed:
				outcome = OutcomeFailed
			}
			if !agent.lastTurnLive {
				agent.lastTurn = &LastTurn{TurnID: t.TurnID,
					EndedAt: t.EndedAt.UTC().Format(time.RFC3339Nano), Outcome: outcome}
			}
			break
		}
		// EVERY TURN IT LEFT PARKED, since a seat may hold several at once
		// (sandbox.max_concurrent_runs). A turn with no completion at all
		// is running or died mid-flight, and from the store those look
		// identical — so it is not claimed as either.
		for _, t := range list {
			held := agent.turns[t.TurnID]
			switch {
			case endsFinal && t.Complete && held != nil:
				s.endedTurns.put(t.TurnID)
				s.endHeldTurn(agent, t.TurnID)
				continue
			case held != nil && held.live, s.endedTurns.has(t.TurnID):
				continue
			case t.Complete:
				if held != nil {
					s.endHeldTurn(agent, t.TurnID)
				}
				continue
			case !t.Parked:
				continue
			}
			if agent.turns == nil {
				agent.turns = map[string]*heldTurn{}
			}
			agent.turns[t.TurnID] = &heldTurn{turn: &LiveTurn{
				TurnID:    t.TurnID,
				WorkItem:  cloneItem(t.WorkItem),
				StartedAt: t.StartedAt.UTC().Format(time.RFC3339Nano),
				Stage:     StageParked,
				failed:    t.Failed,
			}}
		}
		if !sameTurnOverlay(before, agent.overlay()) {
			moved = append(moved, id)
		}
	}
	return moved
}

// endHeldTurn takes a turn the store says ended off its seat, with its call and
// the phase it set, as the stream's end would ([LiveState.endTurn]).
func (s *LiveState) endHeldTurn(agent *agentLive, turnID string) {
	delete(agent.turns, turnID)
	s.endTurn(agent, turnID)
}

// ReconcileTurns lands a read of the turn record on the projection, every
// [ReconcileInterval] (internal/observe's TurnReconciler), by the seed's rules
// with one more: AN END IS FINAL. Nothing of a turn follows its end, so an end
// the record holds takes the turn off its seat whatever the stream last said,
// and the turn is remembered as ended. Nothing a read holds puts a turn back on
// a seat, lifts an end, or replaces a last turn the stream set since the gap.
func (s *LiveState) ReconcileTurns(turns []store.Turn) (change Change) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.seedTurns(turns, true) {
		change.agentMoved(id)
	}
	return change
}

// seedFeed merges stored rows into the feed ring, reporting whether any landed.
//
// Through the same id index the live path lists by, which is what makes the
// overlap safe in BOTH orders: a row the stream delivered first is skipped
// here, and an envelope that arrives after its row was seeded is skipped by
// [LiveState.recordEvent].
func (s *LiveState) seedFeed(rows []FeedRow) bool {
	added := false
	for _, row := range rows {
		if !s.admitFeedID(row.ID) {
			continue
		}
		s.feed = append(s.feed, row)
		added = true
	}
	if !added {
		return false
	}
	// The ring is chronological and a snapshot reads it newest-first, so
	// history that arrived after the live rows is put back behind them.
	// Stable, so rows sharing an instant keep the order they arrived in.
	slices.SortStableFunc(s.feed, func(a, b FeedRow) int {
		return newStamp(a.Timestamp).chronological(newStamp(b.Timestamp))
	})
	s.trimFeed()
	return true
}

// seedSpend adds stored spend records to the live window, reporting whether
// any counted.
func (s *LiveState) seedSpend(records []tokens.Record) bool {
	if len(records) == 0 {
		return false
	}
	// Aged against the CLOCK, as every arrival is: the window a seed has to
	// respect is the one ending now. A stored record stamped ahead of it is
	// aged from now, its arrival here, as one off the stream would be
	// ([ageingStamp]).
	now := s.clock()
	moved := s.expireSpend(now)
	cutoff := now.Add(-LiveSpendWindow)

	entries := make([]spendEntry, 0, len(records))
	for _, r := range records {
		entries = append(entries, spendEntry{at: ageingStamp(r.Timestamp, now), Record: r})
	}
	// OLDEST FIRST — the order the window is held in — so only the newest
	// records the window can hold are worth an id: the count cap below would
	// drop the rest from the front anyway. The seed's own read already stops
	// at the cap; this holds for any other caller.
	slices.SortStableFunc(entries, func(a, b spendEntry) int { return a.at.chronological(b.at) })
	if len(entries) > SpendRecordLimit {
		entries = entries[len(entries)-SpendRecordLimit:]
	}

	counted := false
	for _, entry := range entries {
		// A RECORD WITH NO ID IS DROPPED rather than counted. Unlike a feed
		// row, a spend record is SUMMED, and the dedupe has nothing to hold
		// this one by — so a second seed would add it again and the rollup
		// would grow on every one. A rollup slightly short is better than a
		// rollup that climbs on its own.
		if entry.EventID == "" {
			continue
		}
		if entry.at.valid && entry.at.t.Before(cutoff) {
			continue
		}
		if _, held := s.spendIDs[entry.EventID]; held || s.spendRetired.has(entry.EventID, now) {
			continue
		}
		s.spendIDs[entry.EventID] = struct{}{}
		if entry.at.valid {
			s.spend = append(s.spend, entry)
		} else {
			s.undatedSpend = append(s.undatedSpend, entry)
		}
		counted = true
	}
	if !counted {
		return moved
	}
	// The window's order, restored across the live records already held
	// and the history appended behind them. Stable, so a stored record
	// sharing an instant with a live one lands behind it, and one sort of
	// the merged window rather than an insert per record, since history is
	// mostly OLDER than everything the stream has delivered.
	slices.SortStableFunc(s.spend, func(a, b spendEntry) int { return a.at.t.Compare(b.at.t) })
	s.capSpend()
	return true
}
