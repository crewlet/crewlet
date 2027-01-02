package statelog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/store"
)

// Standings reads nodes' standing on one log beside this node's own rows of it, for one
// question: the rows are read once, when it is made.
//
// THE ROWS ANSWER FOR A GATE THEY SETTLED: the last one on a node's subject can apply
// nowhere, so where they read past it, or a reanchor of theirs voids it, found is false. One
// they have not read counts where its writer stood as it wrote it, in the log's order.
//
// ON A LOG BUILT AGAIN the rows know nothing, and the gates are read in the log's order
// ([gateReader.fold]). Once a generation record stands on it, or on any other past what the
// rows read, THAT LOG ALONE SAYS WHO IS EVICTED ([Standings.folded]).
type Standings struct {
	gates gateReader
	gated bool

	// cp and reanchors are the rows' own, on the stream the log is now where rebuilt is
	// false; held is false where there are none.
	cp        Checkpoint
	reanchors reanchorRows
	held      bool
	rebuilt   bool

	// unplaced is that the rows can't say where they stand ([StandingsByLog]).
	unplaced bool

	// fold is the log's gates in its order, nil until they are read. over is whether they are
	// taken over the rows ([Standings.folded]), and asked whether that is known.
	fold  *foldedGates
	over  bool
	asked bool

	// db and tables read which records these rows consumed ([Standings.settled]).
	db     ReadEstate
	tables tables

	// rows lists the evictions these rows hold.
	rows func(ctx context.Context) ([]EvictionRow, error)

	// holds is [RowsHold] of these rows.
	holds func(ctx context.Context, at GivenUp) (Held, error)
}

// evictionLister is a domain that lists the evictions its rows hold, as each that keeps an
// eviction gate does.
type evictionLister interface {
	Evictions(ctx context.Context, db store.ReplicatedReader) ([]EvictionRow, error)
}

// NewStandings reads what db's rows know of domain d's log, the one spec names and log
// reads. db is zero for a reader with no rows of it, which takes the log's word.
func NewStandings(ctx context.Context, d Domain, spec StreamSpec, log StandingLog,
	db store.ReplicatedReader) (*Standings, error) {

	s := standingsOver(d, spec, log, db)
	if !s.gated || db.IsZero() {
		return s, nil
	}
	var err error
	if s.cp, s.reanchors, s.held, err = reanchoredCheckpoint(ctx, db, spec.Name); err != nil || !s.held {
		return s, err
	}
	created, _, _, err := log.Span(ctx)
	if err != nil {
		return nil, fmt.Errorf("statelog: read which stream %s is: %w", spec.Name, err)
	}
	s.rebuilt = IdentityOf(s.cp.KeyedTo, created, true) == StreamRecreated
	s.db, s.tables = db, tables{stream: spec.Name}
	s.holds = func(ctx context.Context, at GivenUp) (Held, error) { return RowsHold(ctx, d, spec, db, at) }
	return s, nil
}

// StandingsByLog is [NewStandings] over rows that can't say where they stand ([RowsPlace.Unread]): BY THE LOG'S WORD, in
// its order, as where there are no rows. An eviction that they alone hold counts for nobody, since nothing says that it is
// of this log: whoever asks counts a node too many at worst. A readmission that they hold still ends one.
func StandingsByLog(d Domain, spec StreamSpec, log StandingLog, db store.ReplicatedReader) *Standings {
	s := standingsOver(d, spec, log, db)
	s.unplaced = true
	return s
}

// standingsOver is d's gates on log, and the evictions that db's rows hold, with nothing read yet.
func standingsOver(d Domain, spec StreamSpec, log StandingLog, db store.ReplicatedReader) *Standings {
	s := &Standings{}
	if s.gates, s.gated = gateReaderOf(d, spec, log); !s.gated || db.IsZero() {
		return s
	}
	s.rows = func(ctx context.Context) ([]EvictionRow, error) {
		lister, lists := d.(evictionLister)
		if !lists {
			return nil, fmt.Errorf("statelog: %s keeps an eviction gate and lists no evictions", d.Name())
		}
		return lister.Evictions(ctx, db)
	}
	return s
}

// Evicted is node's standing on the log: true for an eviction and false for a readmission,
// or for a node that a log which answers alone says nothing of. found is false where the rows
// answer instead: the log holds no word of node, or one the rows settled, or the domain keeps
// no eviction gate.
func (s *Standings) Evicted(ctx context.Context, node string) (evicted, found bool, err error) {
	if s.gated && s.gates.evicting(node) {
		return true, true, nil
	}
	word, found, err := s.word(ctx, node)
	return word.evicts, found, err
}

// evictedAfter is whether the eviction of node that is in force was written once the log had lost what r was opened over. BY WHERE IT
// STANDS ON THIS LOG, never by the clock: a restored log goes on at the first record that those rows lacked, or with gates they never
// read, which the reanchor of r names ([CarriedEviction.Unread]), and one built again holds nothing older. WRONG WHERE A LONGER COPY WAS RESTORED
// AFTER A SHORTER ONE: an eviction from before the loss then stands past what was read on the shorter. FALSE WHERE THE LOG DOESN'T
// SHOW THAT, as of one it lost too, which a generation record brought along.
//
// NOT WHAT [Standings.stoodPast] ASKS, which is whether the node held its own newest record by then: one evicted while the log still had r
// gave its rows up with it there, and nobody decided to do without r. So its own rows may go without a question where r is still asked about.
func (s *Standings) evictedAfter(ctx context.Context, node string, r ReanchoredRows) (bool, error) {
	if s.gated && s.gates.evicting(node) {
		return true, nil
	}
	word, found, err := s.word(ctx, node)
	if err != nil {
		return false, err
	}
	if !found {
		if word, err = s.rowsWord(ctx, node); err != nil {
			return false, err
		}
	}
	if !word.evicts || word.listed || word.carried {
		return false, nil
	}
	created, _, _, err := s.gates.log.Span(ctx)
	if err != nil {
		return false, fmt.Errorf("statelog: read which stream %s is: %w", s.gates.stream, err)
	}
	switch {
	case !SameRecord(created, r.Held.StreamCreatedAt), r.Lacked > 0 && word.seq >= r.Lacked, r.Lacked == 0 && r.Seq > 0 && word.seq > r.Seq:
		return true, nil
	}
	return s.unreadBy(ctx, node, r)
}

// keepsOut is [foldedGates.keepsOut], false where a gate that nobody can read hides it.
func (s *Standings) keepsOut(ctx context.Context, node string, gen uint32) (bool, error) {
	if s.gated && s.gates.evicting(node) {
		return true, nil
	}
	gates, err := s.about(ctx, node)
	if hidden := (UnreadGates)(nil); errors.As(err, &hidden) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return gates.keepsOut(node, gen), nil
}

// unreadBy is whether the reanchor of r says that its rows never read the eviction of node. r.Held is THOSE VERY ROWS' last record, so
// it was lost before that was written. Of a record that others read there meanwhile it says nothing. A later eviction of node stands
// past that reanchor's record, and [Standings.evictedAfter] knows it by its place.
func (s *Standings) unreadBy(ctx context.Context, node string, r ReanchoredRows) (bool, error) {
	gates, err := s.known(ctx)
	if err != nil {
		return false, err
	}
	for _, e := range gates.events {
		if !e.opens || e.gen != r.Opened || r.Seq > 0 && e.seq != r.Seq {
			continue
		}
		for _, c := range e.decided.Gates.Evicted {
			if c.Unread && c.Node == node {
				return true, nil
			}
		}
	}
	return false, nil
}

// rowsWord is the eviction of node that these rows hold, as the log's own record, zero where the log no longer holds that one.
func (s *Standings) rowsWord(ctx context.Context, node string) (standingRecord, error) {
	if s.rows == nil {
		return standingRecord{}, nil
	}
	rows, err := s.rows(ctx)
	if err != nil {
		return standingRecord{}, err
	}
	for _, row := range rows {
		if row.NodeID != node || row.Back {
			continue
		}
		from := Unpack(s.gates.stream, int64(row.From))
		there, onLogErr := HoldsRecord(ctx, s.gates.log, from.Seq, row.At)
		if onLogErr != nil || !there {
			return standingRecord{}, onLogErr
		}
		return standingRecord{node: node, by: row.By, seq: from.Seq, at: row.At, gen: from.Generation, evicts: true}, nil
	}
	return standingRecord{}, nil
}

// EvictedAt is the broker's instant of the eviction of node that is the log's last word on
// it, on the deleted log for one a generation record carries, and zero where that is none or
// a readmission.
func (s *Standings) EvictedAt(ctx context.Context, node string) (time.Time, error) {
	word, found, err := s.word(ctx, node)
	if err != nil || !found || !word.evicts {
		return time.Time{}, err
	}
	return word.at, nil
}

// LastEvictedAt is [Standings.EvictedAt] ALSO WHERE THE LOG'S LAST WORD IS A READMISSION: of the last eviction of node that
// applied, as rows that read both remember it. ONE THAT THE LOG'S ORDER CAN'T PLACE, or whose writer was out by then, is none:
// it never reaches those rows. Zero where these rows answer: they hold it themselves. BEHIND A READMISSION it is zero as well over a
// gate record that can't be read, whoever that is about: it may have put the eviction's writer out.
func (s *Standings) LastEvictedAt(ctx context.Context, node string) (time.Time, error) {
	word, found, err := s.word(ctx, node)
	switch {
	case err != nil || !found:
		return time.Time{}, err
	case word.evicts:
		return word.at, nil
	}
	gates, err := s.known(ctx) // read by now, as the log answers
	if err != nil || len(gates.unread) > 0 {
		return time.Time{}, err
	}
	for _, gate := range slices.Backward(gates.appliedByNode()[node]) {
		if gate.evicts {
			return gate.at, nil
		}
	}
	return time.Time{}, nil
}

// InForce is the evictions in force on the log, where rows are what this node's hold: rows
// themselves but where [Standings.word] takes the log's word over them, as of a gate they have yet to read. unread is
// what hides where a node stands: it is in none of them, and counts.
func (s *Standings) InForce(ctx context.Context, rows []EvictionRow) (in []EvictionRow, unread UnreadGates, err error) {
	if !s.gated {
		return rows, nil, nil
	}
	gates, err := s.folded(ctx)
	if err == nil && gates == nil {
		gates, err = s.known(ctx)
	}
	if err != nil {
		return nil, nil, err
	}
	held, nodes := map[string]EvictionRow{}, map[string]bool{}
	for _, row := range rows {
		held[row.NodeID], nodes[row.NodeID] = row, true
	}
	for _, e := range gates.events {
		if !e.opens {
			nodes[e.node] = true
		}
	}
	for _, word := range gates.standing {
		nodes[word.node] = true
	}
	for node := range gates.hides {
		nodes[node] = true
	}
	for _, node := range slices.Sorted(maps.Keys(nodes)) {
		if hide := gates.hides[node]; len(hide) > 0 {
			unread = append(unread, hide...)
			continue
		}
		word, found, err := s.word(ctx, node)
		row, has := held[node]
		switch {
		case err != nil:
			return nil, nil, err
		case found && word.evicts:
			in = append(in, EvictionRow{NodeID: node, At: word.at, By: word.by,
				From: uint64(Position{Stream: s.gates.stream, Generation: word.gen, Seq: word.seq}.Packed())})
		case !found && has:
			in = append(in, row)
		}
	}
	return in, unread.inOrder(), nil
}

// Rebuilt is what a log says of the generations opened on it and of the gates it
// can no longer place.
type Rebuilt struct {
	// Dropped is the generations whose record applies nowhere, its writer evicted at it.
	Dropped []uint32

	// Trimmed is whether the log lost its beginning since, and Unplaced the nodes whose last
	// eviction on a log without it releases nobody. Lasting is those among them whose eviction is
	// stamped generation 0, which no reanchor makes void: one made here applies it.
	Trimmed           bool
	Unplaced, Lasting []string

	// Out is who evicted the node asked about, and where, in words, "" where it counts: left behind these
	// rows it can then evict nobody ([Publisher.gateStands], [Publisher.standsOnRebuilt]).
	Out string
}

// Rebuilt says of a log that was not built again under these rows only what is Dropped and Unplaced, and whether node is
// Out by the gates that going on past every later generation can't make void: on one that was, by all that count
// there, since these rows' evictions are judged with those ([Publisher.standsOnRebuilt]). ROWS WITHOUT A CHECKPOINT are
// at generation 0: an empty database stops before it has one where the log begins with a generation record.
func (s *Standings) Rebuilt(ctx context.Context, node string) (Rebuilt, error) {
	if !s.gated {
		return Rebuilt{}, nil
	}
	if s.held && !s.rebuilt {
		if unread, err := s.unreadOpener(ctx); err != nil || !unread {
			return Rebuilt{}, err
		}
	}
	gates, err := s.about(ctx, node)
	if err != nil {
		return Rebuilt{}, err
	}
	if !s.rebuilt {
		return Rebuilt{Dropped: slices.Sorted(maps.Keys(gates.dropped)), Unplaced: slices.Sorted(maps.Keys(gates.unplaced)),
			Out: s.out(gates.left(s.cp.At.Generation, math.MaxUint64), node)}, nil // 0 without a checkpoint
	}
	out := Rebuilt{Dropped: slices.Sorted(maps.Keys(gates.dropped)), Trimmed: !gates.whole,
		Unplaced: slices.Sorted(maps.Keys(gates.unplaced)), Out: s.out(gates.gateView, node)}
	for _, node := range out.Unplaced {
		if gates.unplaced[node].gen == 0 {
			out.Lasting = append(out.Lasting, node)
		}
	}
	return out, nil
}

// Gated is the nodes of which the log still holds an eviction or a readmission, whatever became of it.
func (s *Standings) Gated(ctx context.Context) ([]string, error) {
	if !s.gated {
		return nil, nil
	}
	gates, err := s.known(ctx)
	if err != nil {
		return nil, err
	}
	var nodes []string
	for subject := range gates.last {
		nodes = append(nodes, s.gates.nodeOf(subject))
	}
	slices.Sort(nodes)
	return nodes, nil
}

// out is what view says of node's eviction, "" where it has none in force.
func (s *Standings) out(view gateView, node string) string {
	self := view.standing[s.gates.subject(node)]
	if !self.evicts {
		return ""
	}
	return self.saidOf(s.gates.stream)
}

// folded is the gates of a log built again, or of one that holds a generation record these
// rows have not read, and nil on any other. THAT RECORD OVERRULES THEM: it carries the
// evictions of a deleted log ([DecidedGates.Evicted]) and makes gates void, and the rows of a
// node left behind, or of the one that wrote it and has yet to apply it, know of neither.
func (s *Standings) folded(ctx context.Context) (*foldedGates, error) {
	if !s.gated || !s.held {
		return nil, nil
	}
	if !s.asked {
		over := s.rebuilt
		if !over {
			unread, err := s.unreadOpener(ctx)
			if err != nil {
				return nil, err
			}
			if unread {
				gates, err := s.known(ctx)
				if err != nil {
					return nil, err
				}
				read, err := s.settled(ctx, gates.opener)
				if err != nil {
					return nil, err
				}
				over = gates.opened >= s.cp.At.Generation && !read
			}
		}
		s.over, s.asked = over, true
	}
	if !s.over {
		return nil, nil
	}
	return s.known(ctx)
}

// about is [Standings.known] for a question about node: an error where one they can't read hides where it stands.
func (s *Standings) about(ctx context.Context, node string) (*foldedGates, error) {
	gates, err := s.known(ctx)
	if err == nil && len(gates.hides[node]) > 0 {
		return nil, gates.hides[node].inOrder()
	}
	return gates, err
}

// known is the log's gates in its order, read once. Whom those it can't read hide is in its hides.
func (s *Standings) known(ctx context.Context) (*foldedGates, error) {
	if s.fold == nil {
		var seed seedGates
		if s.held && !s.rebuilt {
			seed = s.seeds
		}
		fold, err := s.gates.foldRead(ctx, seed)
		if err != nil {
			return nil, err
		}
		s.fold = &fold
	}
	return s.fold, nil
}

// unreadOpener is whether the log holds a generation record the rows have not settled.
func (s *Standings) unreadOpener(ctx context.Context) (bool, error) {
	opener, keeps := s.gates.probe.Generations().GenerationSubject(1)
	if !keeps {
		return false, nil
	}
	filter := wireSubject(s.gates.prefix, Subject{Kind: opener.Kind, ID: ">"})
	for from := uint64(1); ; {
		seq, found, err := s.gates.log.Next(ctx, filter, from)
		if err != nil || !found {
			if err != nil {
				err = fmt.Errorf("statelog: read %s's next generation record from %d: %w", s.gates.stream, from, err)
			}
			return false, err
		}
		event, _, held, err := s.gates.event(ctx, seq, true)
		if err != nil {
			return false, err
		}
		if held {
			if read, err := s.settled(ctx, event.standingRecord); err != nil || !read {
				return err == nil, err
			}
		}
		from = seq + 1
	}
}

// seeds is the evictions these rows hold off records below first, which the log has trimmed,
// and whether the rows read every one of those: a node the trim went past can't say who stood.
func (s *Standings) seeds(ctx context.Context, first uint64) ([]standingRecord, bool, error) {
	if first <= 1 {
		return nil, true, nil
	}
	rows, err := s.rows(ctx)
	var out []standingRecord
	for _, row := range rows {
		from, back := Unpack(s.gates.stream, int64(row.From)), Unpack(s.gates.stream, int64(row.Readmitted))
		if from.Seq < first && (!row.Back || back.Seq >= first) {
			out = append(out, standingRecord{node: row.NodeID, by: row.By, seq: from.Seq, at: row.At,
				gen: from.Generation, evicts: true})
		}
	}
	return out, s.cp.At.Seq+1 >= first, err
}

// word is the gate record that says where node stands.
func (s *Standings) word(ctx context.Context, node string) (standingRecord, bool, error) {
	if !s.gated {
		return standingRecord{}, false, nil
	}
	gates, err := s.folded(ctx)
	if err == nil && gates != nil {
		gates, err = s.about(ctx, node)
	}
	if err != nil {
		return standingRecord{}, false, err
	}
	if s.rebuilt && gates != nil {
		word, found := gates.standing[s.gates.subject(node)]
		return word, found || gates.alone(), nil
	}
	if !s.held {
		// NO ROWS YET: the log's own order says it, what a reanchor carried onto it included.
		if gates, err = s.about(ctx, node); err != nil {
			return standingRecord{}, false, err
		}
		if word, said := gates.standing[s.gates.subject(node)]; said || gates.whole {
			return word, said, nil
		}
	}
	last, found, err := s.gates.last(ctx, node)
	if err != nil {
		return standingRecord{}, false, err
	}
	unread := false
	if found {
		read, readErr := s.settled(ctx, last)
		if readErr != nil {
			return standingRecord{}, false, readErr
		}
		unread = !read
	}
	switch {
	case unread:
		if !s.held {
			return last, true, nil
		}
		if gates != nil {
			subject := s.gates.subject(node)
			if gates.opened > s.cp.At.Generation {
				// NOT ONE THESE ROWS READ: the peers' reanchor ended that, and asking for a new
				// eviction counts a node too many at worst.
				left := gates.leftWord(s.cp.At.Generation, subject)
				if read, readErr := s.settled(ctx, left); readErr != nil || !read {
					return left, true, readErr
				}
			}
			return gates.standing[subject], true, nil
		}
		if gates, err = s.about(ctx, node); err != nil {
			return standingRecord{}, false, err
		}
		word, said := gates.standing[s.gates.subject(node)]
		if !said {
			return word, false, nil
		}
		read, err := s.settled(ctx, word)
		return word, !read, err
	case gates != nil:
		return gates.standing[s.gates.subject(node)], true, nil
	}
	return standingRecord{}, false, nil
}

// settled is whether the rows know what became of gate: they read it ([Standings.hasRead]), or a
// reanchor of theirs makes it void whenever they come to it.
func (s *Standings) settled(ctx context.Context, gate standingRecord) (bool, error) {
	if !s.held {
		return false, nil
	}
	if _, void := s.reanchors.voids(gate.gen, gate.seq, true); void {
		return true, nil
	}
	return s.hasRead(ctx, gate)
}

// hasRead is whether the rows consumed that very record, or a reanchor of theirs took it over.
//
// THE RECORD ITSELF, by its position and the broker's instant, since a log restored from an
// older copy gives the positions these rows consumed to others. NEVER BY WHICH INSTANT IS
// LATER: the restored broker's clock can be behind. The rows name every gate they read for good.
func (s *Standings) hasRead(ctx context.Context, gate standingRecord) (bool, error) {
	if !s.held || gate.seq > s.cp.At.Seq {
		return false, nil
	}
	if s.reanchors.tookOver(gate.seq, gate.at) {
		return true, nil
	}
	var read bool
	err := s.db.Read(ctx, func(tx *sql.Tx) (err error) {
		read, err = s.tables.consumedRecord(ctx, tx, s.cp.At.Generation, gate.seq, gate.at)
		return err
	})
	return read, err
}
