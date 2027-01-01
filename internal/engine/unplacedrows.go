package engine

import (
	"context"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
)

// ROWS WHOSE CHECKPOINT CAN'T BE READ NEED A SNAPSHOT, and may be all that holds a record. So the join weighs them by the
// furthest record that anything names: the rows, which name each one they consumed, the node's own database, its row in
// the register and its own snapshot. NEVER BY THE ROWS' NAMES ALONE, which lie in the damaged file and may be cut short.

// placedRows is where this node's rows have one log, as a join judges them.
type placedRows struct {
	cp    statelog.Checkpoint
	found bool

	// unread is why no log is read on from these rows. cp is their checkpoint where that still reads
	// ([statelog.RowsPlace.Stands]), and else the furthest record, FOR JUDGING ALONE, since nothing
	// shows that the rows hold all below it.
	unread error

	// untold is why nothing tells how far these rows go either, so that nobody can say whether the log holds what they do.
	untold error
}

// rowsOf is where this node's rows have domain's log l. stats reads the log, and is asked only of a row that can't be read.
func (s *stateLog) rowsOf(ctx context.Context, domain statelog.Domain, l *jetstream.DomainLog,
	stats func(context.Context) (jetstream.LogStats, error)) (placedRows, error) {

	place, err := statelog.PlaceOf(ctx, s.estate().Reader(), domain)
	if err != nil {
		return placedRows{}, err
	}
	out := placedRows{cp: place.Checkpoint, found: place.Found, unread: place.Unread}
	if place.Unread == nil || place.Stands || !domain.ClaimsIdentity() {
		return out, nil // what only this node has of its usage is kept beside a snapshot, whatever the row says
	}
	if place.Unnamed != nil {
		out.untold = place.Unnamed
		return out, nil //nolint:nilerr // why the names can't be read is in the answer
	}
	if l == nil {
		return placedRows{}, fmt.Errorf("engine: the %s log was not provisioned before the join asked what it holds", domain.Name())
	}
	// BEFORE THE LOG'S END, as the rows are: a loop that goes on moves this node's word with each beat, and a record read
	// after that end would look like one the log lost.
	known := s.knownReads(domain)
	live, err := stats(ctx)
	if err != nil {
		return placedRows{}, err
	}
	beside, said := statelog.Furthest(live.CreatedAt, known...)
	if !place.Named {
		if _, unread, _ := statelog.UnreadWitness(known...); unread != nil {
			out.untold = unread
		}
		if said {
			out.untold = fmt.Errorf("they name no record, though this node had read up to %d", beside.Stood.Seq)
		}
		return out, nil
	}
	newest := place.Newest
	of := live.CreatedAt
	onLog, err := statelog.HoldsRecord(ctx, l, newest.Seq, newest.StoredAt)
	if err != nil {
		return placedRows{}, fmt.Errorf("engine: read whether %s holds the newest record that this node's rows name: %w", domain.Stream().Name, err)
	}
	if !onLog {
		// WHICH LOG THAT RECORD IS OF is in the damaged row too.
		if of = beside.Stood.StreamCreatedAt; !said {
			out.untold = fmt.Errorf("the log doesn't hold record %d, the newest they name, and nothing says that it is of this log", newest.Seq)
			return out, nil
		}
	}
	// As the node's own word, which nothing that was given up takes back: the rows still hold it.
	rows := statelog.KnownRead{By: statelog.WitnessNode, Stood: coord.StoodIn{
		StreamCreatedAt: of, Generation: newest.Generation, Seq: newest.Seq, StoredAt: newest.StoredAt}}
	at, _ := statelog.Furthest(live.CreatedAt, append([]statelog.KnownRead{rows}, known...)...)
	out.cp, out.found = placedAt(domain, at.Stood), true
	return out, nil
}

// standingsOf is who domain's log says is evicted beside this node's rows, and by its word alone where they can't say where
// they stand: a join has to weigh its peers then too.
func (s *stateLog) standingsOf(ctx context.Context, domain statelog.Domain, spec statelog.StreamSpec,
	on statelog.StandingLog) (*statelog.Standings, error) {

	db := s.estate().Reader()
	standings, err := statelog.NewStandings(ctx, domain, spec, on, db)
	if err == nil {
		return standings, nil
	}
	if place, placeErr := statelog.PlaceOf(ctx, db, domain); placeErr != nil || place.Unread == nil {
		return nil, err
	}
	return statelog.StandingsByLog(domain, spec, on, db), nil
}

// placedAt is the checkpoint of rows that end with the record at.
func placedAt(domain statelog.Domain, at coord.StoodIn) statelog.Checkpoint {
	return statelog.Checkpoint{
		At:      statelog.Position{Stream: domain.Stream().Name, Generation: at.Generation, Seq: at.Seq},
		KeyedTo: at.StreamCreatedAt, StoredAt: at.StoredAt, NewestAt: at.StoredAt,
	}
}

// untoldRows is what keeps these rows where nothing tells how far they go: records of the log that they may hold alone.
// Nil where an eviction of this node gives them up.
func (s *stateLog) untoldRows(ctx context.Context, domain statelog.Domain, l *jetstream.DomainLog) (*statelog.LostRows, error) {
	verifier, err := s.verifierFor(domain)
	if err != nil {
		return nil, err
	}
	out, err := s.evictedForGood(ctx, domain, domain.Stream(), statelog.StandingOf(l, verifier))
	if err != nil || out {
		return nil, err
	}
	return &statelog.LostRows{Stream: domain.Stream().Name, Untold: true}, nil
}

// placeToReanchor is where the rows have running's log, as the loop and the join read it ([statelog.PlaceOf]), and the
// refusal of a reanchor, or of a way back to this node's snapshot, where they have no place: both go by where they stand. A STORE THAT GAVE NO ANSWER IS
// ASKED AGAIN, and only a row that can't be read sends somebody for another database; neither is the broker's fault.
func (s *stateLog) placeToReanchor(ctx context.Context, running *runningLog) (statelog.Checkpoint, error) {
	stream := running.spec.Name
	place, err := statelog.PlaceOf(ctx, s.estate().Reader(), running.domain)
	if err != nil {
		return statelog.Checkpoint{}, &statelog.Telling{Say: fmt.Sprintf("what this node's rows have of %s couldn't be read, since its "+
			"database didn't answer. Nothing was changed. Run it again in a minute", stream),
			Err: fmt.Errorf("%w: %w", statelog.ErrReanchorRefused, err)}
	}
	if place.Unread != nil {
		return statelog.Checkpoint{}, &statelog.Telling{Say: fmt.Sprintf("this node's database can't say what its rows have of %s, and that "+
			"decides what can be done here. %s", stream, statelog.UnplacedWays),
			Err: fmt.Errorf("%w: %w: %w", statelog.ErrReanchorRefused, statelog.ErrNoPlace, place.Unread)}
	}
	return place.Checkpoint, nil
}

// reanchorable refuses a reanchor of on where it, or another log that claims identity, has no place, since every reanchor looks
// at where the others stand ([Engine.reanchoredElsewhere]). ASKED BEFORE ANY LOOP IS STOPPED for it.
func (s *stateLog) reanchorable(ctx context.Context, on *runningLog) error {
	for _, each := range s.running() {
		if each != on && (!each.domain.ClaimsIdentity() || !on.domain.ClaimsIdentity()) {
			continue
		}
		if _, err := s.placeToReanchor(ctx, each); err != nil {
			return err
		}
	}
	return nil
}

// keepsNoRows is whether one of domains that has no place claims identity, so that no such log can be re-anchored here.
func (s *stateLog) keepsNoRows(domains []string) bool {
	return slices.ContainsFunc(domains, func(name string) bool {
		running := s.Domain(name)
		return running != nil && running.domain.ClaimsIdentity()
	})
}

// asksUnplaced is [stateLog.asksFor] of rows whose checkpoint can't be read. WHO GAVE THEM UP BY A REANCHOR can't be told
// without it, so nobody did: the node asks a donor, or a person, once too often and never too seldom.
func (s *stateLog) asksUnplaced(ctx context.Context, domain statelog.Domain, l *jetstream.DomainLog, rows placedRows,
	fleet uint32) (*statelog.AskedRecord, error) {

	kept, err := s.untoldRows(ctx, domain, l)
	if err != nil || kept == nil {
		return nil, err // evicted, which gives these up as it does those that nothing can tell of
	}
	return s.askedOf(ctx, domain, l, statelog.ConsumedRecord{Generation: rows.cp.At.Generation, Seq: rows.cp.At.Seq,
		StoredAt: rows.cp.StoredAt}, fleet)
}

// askedOf is newest as a donor is asked for it over the reanchor to generation fleet.
func (s *stateLog) askedOf(ctx context.Context, domain statelog.Domain, l *jetstream.DomainLog, newest statelog.ConsumedRecord,
	fleet uint32) (*statelog.AskedRecord, error) {

	asked := statelog.AskedRecord{ConsumedRecord: newest}
	if newest.Generation == 0 {
		return &asked, nil
	}
	verifier, err := s.verifierFor(domain)
	if err != nil {
		return nil, err
	}
	enc, err := generationEncoder(domain)
	if err != nil {
		return nil, err
	}
	asked.Through, err = statelog.SaidThrough(ctx, domain, domain.Stream(), enc, statelog.StandingOf(l, verifier), fleet, newest.Generation)
	if err != nil {
		return nil, err
	}
	return &asked, nil
}
