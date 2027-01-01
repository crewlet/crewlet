package engine

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// A PEER'S ROW THAT CAN'T BE READ KEEPS NO NODE FROM STARTING. The register holds a row of every node that ever ran, so
// a damaged one, or one a newer build wrote in another shape, would otherwise end each start of every other node.
//
// WHAT A START NEEDS OF THAT ROW THE LOG SAYS TOO: which generation its node opened. The opener's record is written before
// the row says so, and where the trim removed it, the published floor names that generation or a later one. A log that was
// put back below the record says nothing of it, and then this node serves until the row reads again.
//
// WHAT THE ROW ONCE SAID ISN'T TAKEN BACK BY ITS BECOMING UNREADABLE: a log refused over it stays so until it says otherwise, or
// its node is evicted. The node's own database keeps the row as it goes bad ([statelog.PeerShown]), so a start goes by what the
// process before it went by, and before that what a refusal rests on, for a row that goes bad while this node is down.
// A READMISSION OUTDATES WHAT THE ROW SAID BEFORE IT ([stateLog.goByReadmissions]): the node under that id may be another machine by then.
// WHAT IS KEPT REFUSES NOTHING BY ITSELF: it stands in for a row that is there and can't be read, never for any other.

// registerRows is the positions register as one start or one beat read it.
type registerRows struct {
	// read is the rows that decode.
	read []coord.NodePositions

	// unread is the nodes whose row doesn't, and last what each of those last said, where this node ever read it.
	unread []string
	last   []coord.NodePositions
}

// judged is the rows that this node judges its logs by.
func (r registerRows) judged() []coord.NodePositions { return slices.Concat(r.read, r.last) }

// registerNow is the register as whoever asks just now judges it: as a beat does ([stateLog.readRegister]), which alone remembers it.
func (s *stateLog) registerNow(ctx context.Context) (registerRows, error) {
	rows, unread, err := s.fleet.ReadablePositions(ctx)
	if err != nil {
		return registerRows{}, err
	}
	return s.asRegister(rows, s.stillCounted(ctx, unread)), nil
}

// hidden is the other nodes than self whose rows can't be read.
func (r registerRows) hidden(self string) []string {
	return slices.DeleteFunc(slices.Clone(r.unread), func(node string) bool { return node == self })
}

// asRegister is rows, read beside the rows of unread that can't be, with what each of those last said.
func (s *stateLog) asRegister(rows []coord.NodePositions, unread []string) registerRows {
	return registerRows{read: rows, unread: unread, last: s.lastSaid(unread)}
}

// idsOf is the node of each of rows.
func idsOf(rows []coord.NodePositions) []string {
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.NodeID
	}
	return ids
}

// readRegister is the positions register's rows, and of each that can't be read its node and when the store took it.
func readRegister(ctx context.Context, fleet coord.Fleet) (rows, unread []coord.NodePositions, err error) {
	nodes, err := fleet.NodeRecords(ctx, coord.NodeRecordsRead{Positions: true, Unread: true})
	return nodes.Positions, nodes.Unread, err
}

// withUnread is rows and one for each of unread, which counts as [mayHoldEveryLog] says and was last heard of as the store took it.
func withUnread(rows, unread []coord.NodePositions) []coord.NodePositions {
	beside := mayHoldEveryLog(idsOf(unread))
	for i := range beside {
		beside[i].StoredAt = unread[i].StoredAt
	}
	return slices.Concat(rows, beside)
}

// mayHoldEveryLog is a row for each of nodes, whose own can't be read, that names every log and no place in one: such a node may
// hold any of them, and counts on each that hasn't evicted it.
func mayHoldEveryLog(nodes []string) []coord.NodePositions {
	rows := make([]coord.NodePositions, len(nodes))
	for i, node := range nodes {
		rows[i] = coord.NodePositions{NodeID: node, Domains: map[string]coord.DomainPosition{}}
		for _, name := range registeredNames() {
			rows[i].Domains[name] = coord.DomainPosition{}
		}
	}
	return rows
}

// readRegister reads the register, and says of a peer's row that it can't be read, once until it can. AN ERROR IS A STORE
// THAT DOESN'T ANSWER, which says nothing of any row.
func (s *stateLog) readRegister(ctx context.Context) (registerRows, error) {
	rows, unread, err := s.fleet.ReadablePositions(ctx)
	if err != nil {
		return registerRows{}, err
	}
	unread = s.stillCounted(ctx, unread)
	s.rowsRead.Lock()
	defer s.rowsRead.Unlock()
	out, known := registerRows{read: rows, unread: unread}, make(map[string]coord.NodePositions, len(rows))
	for _, row := range rows {
		known[row.NodeID] = row
	}
	for _, node := range unread {
		if row, was := s.lastRow(node); was {
			known[node] = row
			out.last = append(out.last, row)
		}
	}
	was := s.unreadRows
	s.lastRows, s.unreadRows = known, unread
	for _, node := range unread {
		// Its own it writes over, and says so itself ([stateLog.readStood]).
		if node != s.nodeID && !slices.Contains(was, node) {
			by := "what that row last said and what the logs say of " + node
			if _, was := known[node]; !was {
				by = "what the logs say of " + node + " alone: it never read that row, so it can't tell when a log loses a record " +
					"that only " + node + " had read, an email that was answered among them"
			}
			log.WarnContext(ctx, "statelog_peer_row_unreadable", "node", s.nodeID, "peer", node,
				"detail", fmt.Sprintf("%s's row in the positions register can't be read. This node goes on without it, by %s. The row "+
					"reads again once %[1]s runs and writes it. If %[1]s runs already, it is a newer build than this node: upgrade "+
					"this one", node, by))
		}
	}
	for _, node := range was {
		if node != s.nodeID && !slices.Contains(unread, node) {
			log.InfoContext(ctx, "statelog_peer_row_readable", "node", s.nodeID, "peer", node,
				"detail", node+"'s row in the positions register can be read again, or is gone, or its node was removed")
		}
	}
	return out, nil
}

// stillCounted is unread without each node whose removal is over, WHICH ENDS ALL THAT IS KEPT OF ITS ROW. The row stays, since nothing but a
// restore of the register takes one out, but every log has let go of its node, and nobody is going to write it again. One that was written
// since is a node that runs ([coord.NodeRemoval.Gone]). WHILE A REMOVAL CAN'T BE READ each stays among them: this node goes on as it did
// beside that row. It costs one listing, and only beside such a row.
func (s *stateLog) stillCounted(ctx context.Context, unread []string) []string {
	if !slices.ContainsFunc(unread, func(node string) bool { return node != s.nodeID }) {
		return unread
	}
	records, err := s.fleet.NodeRecords(ctx, coord.NodeRecordsRead{Positions: true, Unread: true, Removals: true})
	if err != nil {
		return unread
	}
	over := map[string]bool{}
	for _, row := range records.Unread {
		over[row.NodeID] = row.NodeID != s.nodeID && slices.ContainsFunc(records.Removals, func(is coord.NodeRemoval) bool {
			return is.Node == row.NodeID && is.Gone(row.StoredAt)
		})
	}
	return slices.DeleteFunc(unread, func(node string) bool { return over[node] })
}

// lastRow is node's row as this node last read it, or else as far as it keeps it. Under rowsRead.
func (s *stateLog) lastRow(node string) (coord.NodePositions, bool) {
	if row, was := s.lastRows[node]; was {
		return row, true
	}
	return s.shownRow(node)
}

// lastSaid is [stateLog.lastRow] of each of unread that has one.
func (s *stateLog) lastSaid(unread []string) (out []coord.NodePositions) {
	s.rowsRead.Lock()
	defer s.rowsRead.Unlock()
	for _, node := range unread {
		if row, was := s.lastRow(node); was {
			out = append(out, row)
		}
	}
	return out
}

// readmissionWait is how long the logs have, all together, to say whether a node was readmitted. HALF A HEARTBEAT: one that answers
// nothing holds up what this node says of every other log, and a broker that is well answers within a second.
const readmissionWait = statelog.PositionHeartbeat / 2

// readmissionAsk is [stateLog.readmittedTo].
type readmissionAsk func(ctx context.Context, domain statelog.Domain, from *jetstream.DomainLog, node string,
	at coord.DomainPosition) (coord.DomainPosition, *statelog.Readmission, error)

// goByReadmissions is register with each row that can't be read standing where a readmission had its node, on each of logs where what
// this node knows of that row is from before the readmission ([statelog.Readmission.Outdates]), and has this node go by that from then on.
// The gate read the row a moment before it wrote the record, so this is what the row said then, of whichever machine has the id
// now. ALSO OF A ROW THAT THIS NODE KNOWS NOTHING OF: it never read that one, or forgot it over a restart, as one that refused
// nothing while its node was evicted. The record says for it how far the node had ever read, and that its log diverged. A log
// that doesn't answer changes nothing until it does, and keeps no other waiting: all are asked at once.
//
// ONLY BESIDE A ROW THAT CAN'T BE READ: two requests for each log that keeps evictions and each such node.
func (s *stateLog) goByReadmissions(ctx context.Context, logs map[string]*jetstream.DomainLog, register registerRows,
	ask readmissionAsk) registerRows {

	type answer struct {
		at   coord.DomainPosition
		back *statelog.Readmission
		err  error
	}
	domains, last := registeredDomains(), slices.Clone(register.last)
	for _, node := range register.unread {
		if !slices.ContainsFunc(last, func(row coord.NodePositions) bool { return row.NodeID == node }) {
			last = append(last, coord.NodePositions{NodeID: node}) // it says nothing, unless a log does
		}
	}
	answers := make([][]answer, len(domains))
	asking, cancel := context.WithTimeout(ctx, readmissionWait)
	defer cancel()
	var asked sync.WaitGroup
	for d, domain := range domains {
		from, held := logs[domain.Name()]
		answers[d] = make([]answer, len(last))
		if !held {
			continue
		}
		asked.Go(func() {
			for i, row := range last {
				if row.NodeID != s.nodeID {
					a := &answers[d][i]
					a.at, a.back, a.err = ask(asking, domain, from, row.NodeID, row.Domains[domain.Name()])
				}
			}
		})
	}
	asked.Wait()
	silent, why := map[string][]string{}, error(nil)
	for i, row := range last {
		moved := row
		if moved.Domains = maps.Clone(row.Domains); moved.Domains == nil {
			moved.Domains = map[string]coord.DomainPosition{}
		}
		var on []string
		for d, domain := range domains {
			name, a := domain.Name(), answers[d][i]
			if a.err != nil {
				silent[name], why = append(silent[name], row.NodeID), cmp.Or(why, a.err)
			} else if a.back != nil {
				s.against.Forget(domain.Stream().Name, row.NodeID)
				moved.Domains[name], moved.At, on = a.at, a.back.When, append(on, name)
			}
		}
		if len(on) == 0 {
			continue
		}
		last[i] = moved
		s.rowsRead.Lock()
		if s.lastRows[row.NodeID].At.Equal(row.At) { // or it was read anew while the logs were asked
			s.lastRows[row.NodeID] = moved
		}
		s.rowsRead.Unlock()
		log.InfoContext(ctx, "statelog_peer_row_outdated", "node", s.nodeID, "peer", row.NodeID, "domains", on,
			"detail", fmt.Sprintf("%s's row can't be read, and %[1]s was readmitted since this node last read it, if it ever did. This "+
				"node goes by where the readmission found %[1]s", row.NodeID))
	}
	asks := func(row coord.NodePositions) bool { return row.NodeID != s.nodeID }
	s.saysSilent(ctx, slices.ContainsFunc(last, asks), silent, why)
	register.last = slices.DeleteFunc(last, func(row coord.NodePositions) bool { return row.Domains == nil })
	return register
}

// saysSilent says which logs didn't answer who was readmitted, by whose row it was asked for, as that changes and not with every
// beat; and that all answer again, where there is still a row to ask them about.
func (s *stateLog) saysSilent(ctx context.Context, asked bool, silent map[string][]string, why error) {
	if ctx.Err() != nil {
		return // the asking was cut off, which says nothing of a log
	}
	for _, nodes := range silent {
		slices.Sort(nodes)
	}
	s.rowsRead.Lock()
	was := s.silentOn
	s.silentOn = silent
	s.rowsRead.Unlock()
	switch {
	case maps.EqualFunc(was, silent, slices.Equal):
	case len(silent) > 0:
		peers := map[string]bool{}
		for _, nodes := range silent {
			for _, node := range nodes {
				peers[node] = true
			}
		}
		log.WarnContext(ctx, "statelog_readmission_unread", "node", s.nodeID, "domains", slices.Sorted(maps.Keys(silent)),
			"peers", slices.Sorted(maps.Keys(peers)), "error", why.Error(),
			"detail", "these peers' rows can't be read, and whether they were readmitted since they last said something couldn't be "+
				"read off these logs. This node goes by what it knew of the rows before, and asks again with every heartbeat")
	case asked:
		log.InfoContext(ctx, "statelog_readmission_readable", "node", s.nodeID, "domains", slices.Sorted(maps.Keys(was)),
			"detail", "these logs answer again who was readmitted")
	}
}

// readmittedTo is where node stands on domain's log by a readmission that outdates at, and that readmission, nil where none does.
func (s *stateLog) readmittedTo(ctx context.Context, domain statelog.Domain, from *jetstream.DomainLog, node string,
	at coord.DomainPosition) (coord.DomainPosition, *statelog.Readmission, error) {

	verifier, err := s.verifierFor(domain)
	if err != nil {
		return at, nil, err
	}
	on := statelog.StandingOf(from, verifier)
	back, err := statelog.ReadmittedOn(ctx, domain, domain.Stream(), on, node)
	if err != nil || back == nil {
		return at, nil, err
	}
	now, outdated := back.Outdates(at)
	if !outdated {
		return at, nil, nil
	}
	out, err := s.evictedOn(ctx, domain, domain.Stream(), on, []string{node})
	if err != nil || out[node] {
		return at, nil, err // One that applies nowhere brought nobody back.
	}
	return now, back, nil
}

// said is who of the rows that can't be read said where it stands, and when.
func (r registerRows) said(node string) statelog.PeerSaid {
	if i := slices.IndexFunc(r.last, func(row coord.NodePositions) bool { return row.NodeID == node }); i >= 0 {
		return statelog.PeerSaid{Peer: node, At: r.last[i].At}
	}
	return statelog.PeerSaid{}
}

// peerOnLog is a peer on a log, by its stream.
type peerOnLog struct{ stream, peer string }

// readShown takes over what this node's own database keeps of its peers' rows, once, as it starts. The boot fails without it.
func (s *stateLog) readShown(ctx context.Context) error {
	kept, err := statelog.PeersShown(ctx, s.db)
	if err != nil {
		return err
	}
	s.rowsRead.Lock()
	defer s.rowsRead.Unlock()
	s.shown = make(map[peerOnLog]statelog.PeerShown, len(kept))
	for _, p := range kept {
		s.shown[peerOnLog{p.Stream, p.Peer}] = p
		s.against.Remember(p.Stream, p.Peer, p.Evicted)
	}
	return nil
}

// shownRow is node's row as far as this node's own database keeps it. Under rowsRead.
func (s *stateLog) shownRow(node string) (row coord.NodePositions, kept bool) {
	row = coord.NodePositions{NodeID: node, Domains: map[string]coord.DomainPosition{}}
	for _, domain := range registeredDomains() {
		if p, is := s.shown[peerOnLog{domain.Stream().Name, node}]; is {
			row.Domains[domain.Name()], kept = p.At, true
			if p.Said.After(row.At) {
				row.At = p.Said
			}
		}
	}
	return row, kept
}

// wentOn is what node's row showed, by domain, of each log on which it spoke against its eviction: the node had gone on.
func (s *stateLog) wentOn(node string) map[string]statelog.PeerShown {
	s.rowsRead.Lock()
	defer s.rowsRead.Unlock()
	row, _ := s.lastRow(node)
	out := map[string]statelog.PeerShown{}
	for _, domain := range registeredDomains() {
		name, stream := domain.Name(), domain.Stream().Name
		if at, runs := row.Domains[name]; runs && !s.against.Eviction(stream, node).IsZero() {
			out[name] = statelog.ShownBy(stream, node, at, row.At)
		}
	}
	return out
}

// keepUnread keeps the whole of what each row last said that can't be read now, once as it goes bad: every beat that finds it so
// tries, and writes nothing over the same.
func (s *stateLog) keepUnread(ctx context.Context, register registerRows) {
	s.rowsRead.Lock()
	defer s.rowsRead.Unlock()
	var fresh []statelog.PeerShown
	for _, row := range register.last {
		if row.NodeID == s.nodeID {
			continue // it knows its own by its own database
		}
		for _, domain := range registeredDomains() {
			at, runs := row.Domains[domain.Name()]
			if !runs {
				continue
			}
			p := s.shows(domain.Stream().Name, row, at)
			if was, kept := s.shown[peerOnLog{p.Stream, p.Peer}]; !kept || !was.Same(p) || p.Said.After(was.Said) {
				fresh = append(fresh, p)
			}
		}
	}
	s.keep(ctx, fresh)
}

// shows is what row's at, on stream, shows of its node, with the eviction that it spoke against. Under rowsRead.
func (s *stateLog) shows(stream string, row coord.NodePositions, at coord.DomainPosition) statelog.PeerShown {
	p := statelog.ShownBy(stream, row.NodeID, at, row.At)
	p.Evicted = s.against.Eviction(stream, row.NodeID)
	return p
}

// keepShown keeps what the rows of peers show of running's log, BEFORE THIS NODE REFUSES IT OVER THEM, and only where that
// isn't what it keeps already, whenever it was said. Never a condition: unwritten, the refusal stands all the same.
func (s *stateLog) keepShown(ctx context.Context, running *runningLog, register registerRows, peers []string) {
	name, stream := running.domain.Name(), running.spec.Name
	s.rowsRead.Lock()
	defer s.rowsRead.Unlock()
	var fresh []statelog.PeerShown
	for _, row := range register.judged() {
		if slices.Contains(peers, row.NodeID) {
			p := s.shows(stream, row, row.Domains[name])
			if was, kept := s.shown[peerOnLog{stream, row.NodeID}]; !kept || !was.Same(p) {
				fresh = append(fresh, p)
			}
		}
	}
	s.keep(ctx, fresh)
}

// keep writes fresh into this node's own database, and goes by it from then on. Under rowsRead.
func (s *stateLog) keep(ctx context.Context, fresh []statelog.PeerShown) {
	if len(fresh) == 0 {
		return
	}
	if err := statelog.KeepPeersShown(ctx, s.db, fresh); err != nil {
		s.shownUnwritten(ctx, fresh, err)
		return
	}
	if s.shown == nil {
		s.shown = map[peerOnLog]statelog.PeerShown{}
	}
	for _, p := range fresh {
		s.shown[peerOnLog{p.Stream, p.Peer}] = p
	}
}

// dropShown forgets what is kept of each peer that running's log is refused over no longer, standing being who it is, unless
// that peer's row is there and can't be read: that says nothing otherwise, so all that is kept of it stays ([stateLog.keepUnread]).
//
// NOT OF ONE WHOSE ROW IS GONE, which only a restore of the register does ([coord.PositionRegister]): a node's removal leaves its
// row. What the restored register holds counts then, and nobody judges by the row that it took out.
//
// WHICH EVICTION A ROW SPOKE AGAINST GOES WITH IT, and once a row that reads refuses nothing.
func (s *stateLog) dropShown(ctx context.Context, running *runningLog, register registerRows, standing []string) {
	s.rowsRead.Lock()
	defer s.rowsRead.Unlock()
	for _, row := range register.read {
		if !slices.Contains(standing, row.NodeID) {
			s.against.Forget(running.spec.Name, row.NodeID)
		}
	}
	var over []statelog.PeerShown
	for on, p := range s.shown {
		if on.stream == running.spec.Name && !slices.Contains(standing, on.peer) && !slices.Contains(register.unread, on.peer) {
			over = append(over, p)
		}
	}
	if len(over) == 0 {
		return
	}
	if err := statelog.ForgetPeersShown(ctx, s.db, over); err != nil {
		s.shownUnwritten(ctx, over, err)
		return
	}
	for _, p := range over {
		delete(s.shown, peerOnLog{p.Stream, p.Peer})
		s.against.Forget(p.Stream, p.Peer)
	}
}

// shownUnwritten says that what is kept of a peer's row, or that it ended, isn't in this node's own database.
func (s *stateLog) shownUnwritten(ctx context.Context, shown []statelog.PeerShown, err error) {
	if ctx.Err() == nil {
		peers := map[string]bool{}
		for _, p := range shown {
			peers[p.Peer] = true
		}
		log.WarnContext(ctx, "statelog_peer_shown_unwritten", "node", s.nodeID, "peers", slices.Sorted(maps.Keys(peers)), "error", err.Error(),
			"detail", "what these peers' rows show couldn't be written to this node's own database. What the node refuses "+
				"now isn't changed by that, but started again beside that row unreadable, it goes by what was written before. The "+
				"next heartbeat tries again")
	}
}

// openersRead is who opened a log's generations, by the log as it stood when that was read.
type openersRead struct {
	stood logStood
	by    map[uint32]string
}

// logStood is what of a log's state says that nothing was written to it or taken from it since.
type logStood struct {
	created, stored              time.Time
	first, last, messages, bytes uint64
}

func stoodAs(stats jetstream.LogStats) logStood {
	return logStood{stats.CreatedAt.UTC(), stats.LastStoredAt.UTC(), stats.FirstSeq, stats.LastSeq, stats.Messages, stats.Bytes}
}

// openedBy is where nodes stand on domain's log by the generations past above that they opened, for nodes whose row can't
// be read or can't say where their rows are, and where any node does with anyone, for a trim's row that can't be read. ASKED
// OF THE LOG FOR THOSE ALONE: a register where every row tells costs a start nothing here.
//
// AND AGAIN ONLY ONCE THE LOG CHANGED, by stats: such a row may stay unreadable for good, and each heartbeat goes by it, on
// every node.
func (s *stateLog) openedBy(ctx context.Context, domain statelog.Domain, on statelog.StandingLog, stats jetstream.LogStats, above uint32,
	nodes []string, anyone bool) ([]standsAt, error) {

	if len(nodes) == 0 && !anyone || !domain.ClaimsIdentity() {
		return nil, nil
	}
	s.rowsRead.Lock()
	read, was := s.openers[domain.Name()]
	s.rowsRead.Unlock()
	if stood := stoodAs(stats); !was || read.stood != stood {
		enc, err := generationEncoder(domain)
		if err != nil {
			return nil, err
		}
		by, err := statelog.GenerationOpeners(ctx, domain, domain.Stream(), enc, on, 0)
		if err != nil {
			why := "the trim's row for it is damaged"
			if len(nodes) > 0 {
				why = fmt.Sprintf("the positions register gives no place for %s", words.And(nodes))
			}
			return nil, fmt.Errorf("engine: read who opened the generations of %s, since %s: %w", domain.Name(), why, err)
		}
		read = openersRead{stood, by}
		s.rowsRead.Lock()
		if s.openers == nil {
			s.openers = map[string]openersRead{}
		}
		s.openers[domain.Name()] = read
		s.rowsRead.Unlock()
	}
	var out []standsAt
	for generation, writer := range read.by {
		if generation > above && (anyone || slices.Contains(nodes, writer)) {
			out = append(out, standsAt{writer, coord.DomainPosition{Generation: generation, StreamCreatedAt: stats.CreatedAt}, byRecord})
		}
	}
	return out, nil
}
