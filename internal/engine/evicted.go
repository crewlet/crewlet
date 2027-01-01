package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
)

// AN EVICTED NODE'S POSITION IS NOT THE FLEET'S. The positions register keeps
// every node that ever ran (a readmission is judged by its row), and a node's
// published trim floors stay. Read as the fleet's, a node that re-anchored and
// was decommissioned before any peer adopted from it strands every peer: each
// sees a generation ahead, asks for a donor that no longer exists, and has even
// a forced reanchor refused. Eviction retires such a machine, so an evicted
// node's row and floor count toward neither the fleet's generation nor the
// reanchor guards, and a reanchor opens the generation after the one it held,
// abandoning its records ([statelog.ReanchorInputs.Abandoned]). Eviction is
// asked of the log first ([statelog.Standings]), as the peers it stranded
// stopped applying before it; the rows answer where the trim removed the
// record or they settled it, but never once a log built again answers alone.

// goneOn reports which of nodes this node goes on without on one domain's log
// ([statelog.Standings.Gone]): what every question about passing a peer, or about the
// generation or the rows it holds, asks. passing is as it takes it.
func (s *stateLog) goneOn(ctx context.Context, domain statelog.Domain, spec statelog.StreamSpec,
	log statelog.StandingLog, nodes []string, passing bool) (map[string]bool, error) {

	return s.goneOver(ctx, domain, spec, log, nodes, statelog.Register{Passing: passing}, 0)
}

// goneOver is [stateLog.goneOn] with what else by says of who asks, and with below as
// [statelog.Standings.Gone] takes it.
func (s *stateLog) goneOver(ctx context.Context, domain statelog.Domain, spec statelog.StreamSpec,
	log statelog.StandingLog, nodes []string, by statelog.Register, below uint64) (map[string]bool, error) {

	out := make(map[string]bool, len(nodes))
	if len(nodes) == 0 || !domain.ClaimsIdentity() {
		return out, nil // as [stateLog.evictedOn] has it
	}
	standings, err := s.standingsOf(ctx, domain, spec, log)
	if err != nil {
		return nil, err
	}
	by.Stands, by.Walks, by.Against = s.standsOn(domain), &s.goneWalks, &s.against
	for _, node := range nodes {
		if out[node], err = standings.Gone(ctx, node, by, below); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// standsOn reads where a node's row stands on domain's log: one key per question, since an
// eviction asks it on its way to the log and may not wait on a listing of the register.
func (s *stateLog) standsOn(domain statelog.Domain) statelog.PeerReader {
	return func(ctx context.Context, node string) (statelog.PeerStands, error) {
		row, err := s.rowOf(ctx, node)
		return standingIn(row, domain), err
	}
}

func (s *stateLog) rowOf(ctx context.Context, node string) (coord.NodePositions, error) {
	row, _, err := s.fleet.PositionsOf(ctx, node)
	if err != nil {
		return coord.NodePositions{}, fmt.Errorf("engine: read %s's row of the position register: %w", node, err)
	}
	return row, nil
}

// lastStandsOn is [stateLog.standsOn] for the record of a gate, with what else the row says ([statelog.PeerStands.Row]). Of a row
// that can't be read, it is what this node knows that row to have last said, marked as that ([statelog.PeerStands.SaidAt]),
// and an error where it knows of none on this log: after a restart it may know that of some logs alone. An eviction that
// named nothing would let this node past whatever the row says once it reads again.
func (s *stateLog) lastStandsOn(domain statelog.Domain) statelog.PeerReader {
	return func(ctx context.Context, node string) (statelog.PeerStands, error) {
		row, err := s.rowOf(ctx, node)
		at := standingIn(row, domain)
		if said, runs := row.Domains[domain.Name()]; runs {
			at.Row = &statelog.RowSaid{Stood: statelog.RowStood(said.Stood), Asks: said.Asks, LogDiverged: said.LogDiverged}
		}
		if errors.Is(err, coord.ErrPositionsUnreadable) {
			if last := s.lastSaid([]string{node}); len(last) > 0 {
				if _, runs := last[0].Domains[domain.Name()]; runs {
					at = standingIn(last[0], domain)
					at.SaidAt = last[0].At.UTC()
					return at, nil
				}
			}
		}
		return at, err
	}
}

// standingIn is where row has its node on domain's log, zero where it names no place there.
func standingIn(row coord.NodePositions, domain statelog.Domain) statelog.PeerStands {
	at, runs := row.Domains[domain.Name()]
	if !runs {
		return statelog.PeerStands{}
	}
	return statelog.PeerStands{StreamCreatedAt: at.StreamCreatedAt, Generation: at.Generation,
		Seq: at.Seq, StoredAt: at.CheckpointStoredAt, OpenerSeq: at.OpenerSeq,
		OpenerStoredAt: at.OpenerStoredAt}
}

// lastPlace is at, and where a node that can't say where its rows are had read to ([coord.DomainPosition.Unplaced]): a damaged
// database takes back neither the generation that they stood in nor what a peer refuses over it.
func lastPlace(at coord.DomainPosition) coord.DomainPosition {
	if !at.Unplaced {
		return at
	}
	return coord.DomainPosition{Generation: at.Stood.Generation, Seq: at.Stood.Seq, StreamCreatedAt: at.Stood.StreamCreatedAt,
		CheckpointStoredAt: at.Stood.StoredAt, Stood: at.Stood}
}

// evictedOn reports which of nodes are evicted from one domain's log, by its order alone:
// what a status shows, and what this node asks about itself.
//
// A READ THAT FAILS IS AN ERROR, never "nobody is evicted" (which strands a
// fleet on a dead peer's generation) nor "every one is" (which lets a live
// peer's generation be abandoned).
func (s *stateLog) evictedOn(ctx context.Context, domain statelog.Domain,
	spec statelog.StreamSpec, log statelog.StandingLog, nodes []string) (map[string]bool, error) {

	out := make(map[string]bool, len(nodes))
	if len(nodes) == 0 || !domain.ClaimsIdentity() {
		// ONLY AN IDENTITY-CLAIMING DOMAIN CARRIES EVICTIONS, and only its
		// fleet generation and reanchor guards count anybody.
		return out, nil
	}
	var rows []statelog.EvictionRow
	if lister, ok := domain.(evictionLister); ok {
		var err error
		if rows, err = lister.Evictions(ctx, s.estate().Reader()); err != nil {
			return nil, fmt.Errorf("engine: read the evictions on %s's rows: %w",
				domain.Name(), err)
		}
	}
	standings, err := s.standingsOf(ctx, domain, spec, log)
	if err != nil {
		return nil, err
	}
	for _, node := range nodes {
		onLog, found, err := standings.Evicted(ctx, node)
		if err != nil {
			return nil, err
		}
		if found {
			out[node] = onLog
			continue
		}
		for _, row := range rows {
			if row.NodeID == node {
				out[node] = !row.Back
			}
		}
	}
	return out, nil
}

// runningOf is domain's log as this node runs it, nil where it runs none.
func (e *Engine) runningOf(domain statelog.Domain) *runningLog {
	s, err := e.stateLogOf()
	if err != nil {
		return nil
	}
	return s.Domain(domain.Name())
}

// rebuiltOf is what running's log says of itself where it was built again under this node's
// rows ([statelog.Standings.Rebuilt]).
func (s *stateLog) rebuiltOf(ctx context.Context, running *runningLog) (statelog.Rebuilt, error) {
	standings, err := statelog.NewStandings(ctx, running.domain, running.spec, running.standing(), s.estate().Reader())
	if err != nil {
		return statelog.Rebuilt{}, err
	}
	return standings.Rebuilt(ctx, s.nodeID)
}

// gatedOn is the nodes that running's log still holds a gate of ([statelog.Standings.Gated]).
func (s *stateLog) gatedOn(ctx context.Context, running *runningLog) ([]string, error) {
	standings, err := statelog.NewStandings(ctx, running.domain, running.spec, running.standing(), s.estate().Reader())
	if err != nil {
		return nil, err
	}
	return standings.Gated(ctx)
}

// gonePeer is [stateLog.goneOn] of one node, as a reanchor asks it ([statelog.ReanchorDeps.PeerGone]) of a node it was let past
// already: whether that one came back meanwhile, which a row that can't be read doesn't say.
func (d *runningLog) gonePeer(s *stateLog) statelog.PeerGone {
	return func(ctx context.Context, node string, over uint32, below uint64) (bool, error) {
		out, err := s.goneOver(ctx, d.domain, d.spec, d.standing(), []string{node},
			statelog.Register{Passing: true, Over: over}, below)
		return out[node], err
	}
}

// evictionsOf is the evictions s's rows of the log hold, as a reanchor carries them onto one
// built again ([statelog.ReanchorDeps.Evictions]).
func (d *runningLog) evictionsOf(s *stateLog) func(context.Context) ([]statelog.EvictionRow, error) {
	return func(ctx context.Context) ([]statelog.EvictionRow, error) {
		lister, ok := d.domain.(evictionLister)
		if !ok {
			return nil, fmt.Errorf("engine: %s lists no evictions", d.domain.Name())
		}
		return lister.Evictions(ctx, s.estate().Reader())
	}
}

// readersOf is what every other node that counts on running's log says it reads there: each the
// register holds, by a row that can't be read too, or that is live, but for those evicted from it. Not the trim's counted set,
// which goes on counting an evicted node for its fence window.
func (e *Engine) readersOf(ctx context.Context, running *runningLog) (statelog.LogReaders, error) {
	name := running.domain.Name()
	held, err := e.backends.Coord.ListLive(ctx, coord.ClassNode)
	if err != nil {
		return nil, fmt.Errorf("engine: list the live nodes: %w", err)
	}
	rows, unread, err := readRegister(ctx, e.backends.Fleet)
	if err != nil {
		return nil, fmt.Errorf("engine: read the position register: %w", err)
	}
	c := e.core.Load()
	ids := map[string]bool{}
	for _, row := range withUnread(rows, unread) {
		if _, runs := row.Domains[name]; runs {
			ids[row.NodeID] = true
		}
	}
	for _, id := range dataNodesOf(held) {
		ids[id] = true
	}
	delete(ids, c.nodeID)
	out, err := c.log.goneOn(ctx, running.domain, running.spec, running.standing(), slices.Sorted(maps.Keys(ids)), true)
	if err != nil {
		return nil, err
	}
	var counted []statelog.NodePosition
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		if !out[id] {
			counted = append(counted, statelog.NodePosition{NodeID: id})
		}
	}
	says, err := e.saidReads(ctx, name, counted)
	if err != nil {
		return nil, fmt.Errorf("engine: read what each node reads on %s: %w", running.spec.Name, err)
	}
	return statelog.Readers(counted, says), nil
}

// fleetGenerations is the generation the FLEET is on for each domain ([stateLog.fleetGenerationOf]), for
// a node whose own rows, at above, cannot say or may have been left behind.
//
// THE LOGS AT ONCE: one that says how it stands and answers no read of a record would else hold back what
// is asked about every log after it, for as long as a lookup lasts.
func (s *stateLog) fleetGenerations(ctx context.Context, register registerRows,
	floors publishedFloors, logs map[string]*jetstream.DomainLog, stats statsOf,
	above map[string]uint32) map[string]fleetGeneration {

	domains := registeredDomains()
	read := make([]fleetGeneration, len(domains))
	var all sync.WaitGroup
	for i, domain := range domains {
		all.Go(func() {
			read[i] = s.fleetGenerationOf(ctx, domain, register, floors, logs[domain.Name()], stats, above[domain.Name()])
		})
	}
	all.Wait()
	of := make(map[string]fleetGeneration, len(domains))
	for i, domain := range domains {
		of[domain.Name()] = read[i]
	}
	return of
}

// fleetGeneration is the generation the fleet is on for one domain, zero for a company that never
// re-anchored, and given the highest an evicted node's row or floor stands at. err is why neither is known.
type fleetGeneration struct {
	newest, given uint32
	err           error

	// over is the nodes whose rows stand past this node's, no evicted one's, and said who shows newest
	// where only what a row said that can't be read now does.
	over []string
	said statelog.PeerSaid
}

// fleetGenerationOf is the MAXIMUM of every live node's published position and the trim's published
// floor, since a re-anchor moves the fleet one node at a time. log is nil where it is not open.
//
// ONLY WHAT STANDS ON THE LIVE STREAM counts past the caller's own generation (above), and stats,
// asked of such a log alone, says which stream that is ([statsSeen] for a caller that a log without
// a leader may not hold up): a row at 2 of a deleted log is past nothing on the next one. Evicted
// nodes' rows and floors are left out too (this file's top comment), and answered in given, which a
// passed verdict's remedy turns on ([statelog.Runner.RecheckPassed]). A node whose row can't be read
// counts by what it last said and by the generations it opened on the log ([stateLog.openedBy]). A DAMAGED
// FLOOR IS NO ERROR, or no node could start beside one: whoever opened a generation on the log counts instead.
func (s *stateLog) fleetGenerationOf(ctx context.Context, domain statelog.Domain, register registerRows,
	floors publishedFloors, log *jetstream.DomainLog, stats statsOf, above uint32) (of fleetGeneration) {

	name := domain.Name()
	floor, published, err := floors.row(name)
	damaged := errors.Is(err, coord.ErrFloorUnreadable)
	if err != nil && !damaged {
		return fleetGeneration{err: fmt.Errorf("engine: establish which generation %s is on: %w", name, err)}
	}
	var ahead []standsAt
	stands := func(node string, at coord.DomainPosition, by standsBy) {
		if at.Generation > above {
			ahead = append(ahead, standsAt{node, at, by})
		} else {
			of.newest = max(of.newest, at.Generation)
		}
	}
	for _, row := range register.read {
		if at, runs := row.Domains[name]; runs {
			if row.NodeID != s.nodeID { // whose damaged rows are no peer that went past them
				at = lastPlace(at)
			}
			stands(row.NodeID, at, byItsRow)
		}
	}
	for _, row := range register.last {
		if at, runs := row.Domains[name]; runs {
			stands(row.NodeID, at, byItsLastWord)
		}
	}
	if published {
		stands(floor.By, floorStands(floor), byRecord)
	}
	if len(ahead) == 0 && (len(register.unread) == 0 && !damaged || !domain.ClaimsIdentity()) {
		return of
	}
	if log == nil {
		return fleetGeneration{err: fmt.Errorf("engine: %s's log is not open, so whether "+
			"the nodes ahead of this one on it are evicted cannot be read", name)}
	}
	live, err := stats(ctx, name)
	if err != nil {
		return fleetGeneration{err: fmt.Errorf("engine: read which stream of %s the nodes ahead of "+
			"this one stand on: %w", name, err)}
	}
	// THROUGH THE DOMAIN'S VERIFIER, since the standing is decoded from a
	// record's body; derived from the keyring, not a running log, because the
	// join asks this before any log has started.
	verifier, err := s.verifierFor(domain)
	if err != nil {
		return fleetGeneration{err: err}
	}
	standing := statelog.StandingOf(log, verifier)
	opened, err := s.openedBy(ctx, domain, standing, live, above, register.unread, damaged)
	if err != nil {
		return fleetGeneration{err: err}
	}
	ahead = slices.DeleteFunc(append(ahead, opened...), func(a standsAt) bool {
		return !sameStream(a.at.StreamCreatedAt, live.CreatedAt)
	})
	var others []string
	for _, a := range ahead {
		if a.node != "" && a.node != s.nodeID {
			others = append(others, a.node)
		}
	}
	evicted, err := s.goneOn(ctx, domain, domain.Stream(), standing, others, false)
	if err != nil {
		return fleetGeneration{err: err}
	}
	for _, a := range ahead {
		if evicted[a.node] {
			of.given = max(of.given, a.at.Generation)
			continue
		}
		of.newest = max(of.newest, a.at.Generation)
		if a.by != byRecord && a.node != s.nodeID {
			of.over = append(of.over, a.node)
		}
	}
	// ONLY WHERE NOTHING THAT CAN BE READ SAYS IT TOO.
	says := func(a standsAt) bool { return !evicted[a.node] && a.at.Generation == of.newest }
	if i := slices.IndexFunc(ahead, says); i >= 0 && !slices.ContainsFunc(ahead, func(a standsAt) bool {
		return says(a) && a.by != byItsLastWord
	}) {
		of.said = register.said(ahead[i].node)
		if !s.against.Eviction(domain.Stream().Name, of.said.Peer).IsZero() {
			of.said.WentOn = of.newest
		}
	}
	return of
}

// standsAt is where a node's row, a floor it published or a generation it opened stands on a log.
type standsAt struct {
	node string
	at   coord.DomainPosition
	by   standsBy
}

// standsBy is what says so: a row that reads, what one that can't be read now said, or a record, on the log or of a floor.
type standsBy int

const (
	byItsRow standsBy = iota
	byItsLastWord
	byRecord
)

// floorStands is a published floor as the position of the node that wrote it: the
// generation its rows stood at, on the stream it was trimming.
func floorStands(floor coord.TrimFloor) coord.DomainPosition {
	return coord.DomainPosition{Generation: floor.Generation, StreamCreatedAt: floor.RemovedFrom}
}

// passedHolders is what holds the generation a passed verdict on running names, as one
// beat read the register ([stateLog.fleetGenerationOf]). A log that this beat didn't hear,
// unheard saying why, is not asked again.
func (s *stateLog) passedHolders(running *runningLog, fleet fleetGeneration, unheard error) statelog.GenerationHolders {
	return statelog.GenerationHolders{Fleet: fleet.newest, Evicted: fleet.given, Said: fleet.said, Runs: s.runs, Log: running.log,
		Openers: func(ctx context.Context, above uint32) (map[uint32]string, error) {
			if unheard != nil {
				return nil, unheard
			}
			enc, err := generationEncoder(running.domain)
			if err != nil {
				return nil, err
			}
			return statelog.GenerationOpeners(ctx, running.domain, running.spec, enc, running.standing(), above)
		}}
}

// openLogs is every log this node runs, keyed as the register keys them —
// what [stateLog.fleetGenerations] reads the evicted peers off.
func (s *stateLog) openLogs() map[string]*jetstream.DomainLog {
	running := s.running()
	logs := make(map[string]*jetstream.DomainLog, len(running))
	for _, r := range running {
		logs[r.domain.Name()] = r.log
	}
	return logs
}
