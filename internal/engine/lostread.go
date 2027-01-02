package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// readKnown takes over what this node knows of how far it read its logs, as it starts: by its row in the register,
// by its own database, and whether either database says anything at all. BY THE BOOT ALONE, which fails without it: a beat
// writes its row whatever that database answers.
func (s *stateLog) readKnown(ctx context.Context) error {
	s.publishing.Lock()
	defer s.publishing.Unlock()
	if err := s.readStood(ctx); err != nil {
		return err
	}
	readTo, err := statelog.ReadTo(ctx, s.db)
	if err != nil {
		return err
	}
	for _, domain := range registeredDomains() {
		own, name := readTo[domain.Stream().Name], domain.Name()
		stood, _ := s.stoodIn(name)
		if statelog.ReadGivenUp(own.GivenUp, stood) {
			stood = own.Stood // the row is from before that
		}
		if at := own.Stood; at.Seq > 0 {
			// The row lies in the broker, which may have come back older than this database.
			stood = statelog.StoodSince(stood, at, at.StreamCreatedAt)
		}
		s.setStoodIn(name, stood)
	}
	s.knowing.Lock()
	s.readTo = readTo
	s.knowing.Unlock()
	return s.keptRead(ctx)
}

// stoodIn is what this node's next row says of the log named domain, and whether its last one was read.
func (s *stateLog) stoodIn(domain string) (at coord.StoodIn, read bool) {
	s.knowing.Lock()
	defer s.knowing.Unlock()
	return s.stood[domain], s.stood != nil
}

// setStoodIn is [stateLog.stoodIn] from now on, and nothing before this node's last row was read.
func (s *stateLog) setStoodIn(domain string, at coord.StoodIn) {
	s.knowing.Lock()
	defer s.knowing.Unlock()
	if s.stood != nil {
		s.stood[domain] = at
	}
}

// ownRead is what this node's own database says of how far it read stream, as this process last read or wrote it.
func (s *stateLog) ownRead(stream string) statelog.KnownRead {
	s.knowing.Lock()
	defer s.knowing.Unlock()
	return s.readTo[stream]
}

// setOwnRead is [stateLog.ownRead] from now on, once the database says it.
func (s *stateLog) setOwnRead(stream string, known statelog.KnownRead) {
	s.knowing.Lock()
	defer s.knowing.Unlock()
	if s.readTo == nil {
		s.readTo = map[string]statelog.KnownRead{}
	}
	s.readTo[stream] = known
}

// knownReads is every witness's word on how far this node had read domain's log ([statelog.JudgeRead]).
func (s *stateLog) knownReads(domain statelog.Domain) []statelog.KnownRead {
	name, stream := domain.Name(), domain.Stream().Name
	s.knowing.Lock()
	own, before, unread, kept := s.readTo[stream], s.stoodBefore[name], s.stoodUnread, s.readKept
	s.knowing.Unlock()
	own.By = statelog.WitnessNode
	if kept {
		unread = nil
	}
	known := []statelog.KnownRead{own, {By: statelog.WitnessRegister, Stood: before, Unread: unread}}
	for _, snapshot := range snapshotReads(s.snapshotDir, domain) {
		if snapshot.Unread == nil || !kept {
			known = append(known, snapshot)
		}
	}
	return known
}

// keptRead settles [stateLog.readKept], from which on a manifest or a row of this node's own that can't be read opens no
// question: a log that has neither rows nor a word beside others that have one is a log that this node never read, as in a
// company that writes no pages. Only where both databases are empty can that be all that is left.
func (s *stateLog) keptRead(ctx context.Context) error {
	rows := false
	for _, domain := range registeredDomains() {
		place, err := statelog.PlaceOf(ctx, s.estate().Reader(), domain)
		if err != nil {
			return err
		}
		// A row that can't be read is still one that this node wrote.
		rows = rows || place.Unread != nil || place.Checkpoint.At.Seq > 0
	}
	s.keepsRead(rows)
	return nil
}

// keepsRead sets [stateLog.readKept] where rows says so, or this node's own database as this process last read or wrote it:
// what it says that this node had read of any log, or gave up.
//
// EACH BEAT ASKS IT BEFORE IT JUDGES A LOG, and by that database alone. It judges all of them at once, so set by one of them
// it would answer another by which came first.
func (s *stateLog) keepsRead(rows bool) {
	s.knowing.Lock()
	defer s.knowing.Unlock()
	s.readKept = s.readKept || rows
	for _, own := range s.readTo {
		s.readKept = s.readKept || own.Stood.Seq > 0 || own.GivenUp.Seq > 0
	}
}

// furthestRead is how far this node had read domain's log, created at live, by row, which is what its row in the
// register says now, and every other witness.
func (s *stateLog) furthestRead(domain statelog.Domain, row coord.StoodIn, live time.Time) statelog.KnownRead {
	own := statelog.KnownRead{By: statelog.WitnessRegister, Stood: row}
	if !domain.ClaimsIdentity() {
		return own
	}
	at, _ := statelog.Furthest(live, append(s.knownReads(domain), own)...)
	return at
}

// snapshotReads is what the manifests in dir say of how far this node read domain's log: the newest one's word, and
// apart from it that one couldn't be read, since that can be newer. An artefact with no manifest is an unfinished one.
func snapshotReads(dir string, domain statelog.Domain) []statelog.KnownRead {
	files, err := statelog.SnapshotFiles(dir)
	if err != nil {
		return []statelog.KnownRead{{By: statelog.WitnessSnapshot, Unread: err}}
	}
	var out []statelog.KnownRead
	for _, file := range files {
		if !strings.HasSuffix(file, ".json") {
			continue
		}
		if _, err := statelog.ReadManifest(file); err != nil {
			out = append(out, statelog.KnownRead{By: statelog.WitnessSnapshot, Unread: err})
		}
	}
	newest, have := newestSnapshot(dir)
	if at, named := newest.Domains[domain.Name()]; have && named {
		out = append(out, readBySnapshot(domain, at))
	}
	return out
}

// readBySnapshot is what a manifest says of domain's log, which it has at at: up to the newest record its rows hold, as
// [statelog.StoodIn] says it of the live ones, and NOTHING WHERE THEY HOLD NONE, however far reads' barriers moved the
// checkpoint. Only on a log each node re-anchors for itself, whose rows name none, is that how far they read.
func readBySnapshot(domain statelog.Domain, at statelog.DomainPosition) statelog.KnownRead {
	stood := coord.StoodIn{StreamCreatedAt: at.StreamCreatedAt, Generation: at.Generation, Seq: at.Seq, StoredAt: at.CheckpointStoredAt}
	switch {
	case !domain.ClaimsIdentity():
	case at.Holds.Seq == 0 || at.Holds.Generation != at.Generation:
		stood = coord.StoodIn{}
	default:
		stood.Seq, stood.StoredAt = at.Holds.Seq, at.Holds.StoredAt
	}
	return statelog.KnownRead{By: statelog.WitnessSnapshot, Stood: stood}
}

// judgeRead asks whether this node had read more of runner's log than its rows and the log now hold, and tells the
// runner, which refuses every read and write of it while it did ([statelog.Runner.ObserveRead]). BEFORE THE LOG SERVES
// ANYTHING, and again by each beat while it holds: the log can come back whole.
//
// Not of a log each node re-anchors for itself, whose rows were never the whole of it.
func (s *stateLog) judgeRead(ctx context.Context, domain statelog.Domain, runner *statelog.Runner,
	on *jetstream.DomainLog, known []statelog.KnownRead) error {

	return s.judgeReadBy(ctx, domain, runner, runner.Stance(), on, known)
}

// judgeReadBy is [stateLog.judgeRead] by stance, where the runner stood as its rows were held to the log: nothing is taken from
// rows that moved since ([statelog.ErrRowsMoved]).
func (s *stateLog) judgeReadBy(ctx context.Context, domain statelog.Domain, runner *statelog.Runner, stance statelog.Stance,
	on *jetstream.DomainLog, known []statelog.KnownRead) error {

	if !domain.ClaimsIdentity() {
		return nil
	}
	name, stream := domain.Name(), domain.Stream().Name
	stats, err := on.Stats(ctx)
	if err != nil {
		return fmt.Errorf("engine: read where %s ends to compare it with what this node had read: %w", stream, err)
	}
	lost, err := statelog.JudgeRead(ctx, s.estate().Reader(), on, stream, stats.CreatedAt.UTC(), stats.FirstSeq,
		stats.LastSeq, known...)
	if err == nil && lost != nil {
		// A TRIM MAY HAVE TAKEN THE RECORD IN BETWEEN, which is not lost by that, and a question that is open stays.
		if stats, err = on.Stats(ctx); err == nil {
			lost, err = statelog.JudgeRead(ctx, s.estate().Reader(), on, stream, stats.CreatedAt.UTC(), stats.FirstSeq,
				stats.LastSeq, known...)
		}
	}
	if err != nil {
		return err
	}
	if lost != nil {
		gone, stands, evictErr := s.gaveUpByEviction(ctx, domain, on, lost)
		if evictErr != nil {
			return evictErr
		}
		if stands {
			lost.Evicted = s.nodeID
		}
		if gone {
			return s.goesOnWithout(ctx, domain, runner, &lost.Read, "this node was evicted after it had read that, which "+
				"gives its rows up, so it asks nothing and serves the log as its rows have it now")
		}
	}
	if own := s.ownRead(stream); lost == nil && own.Unread != nil && own.UnreadOn.IsZero() {
		// WHAT A START THAT HEARD NO LEADER ASKED ([stateLog.asksUnheard]), and one that hears it doesn't: nobody wrote to
		// the log, or a peer's rows came first.
		if err = s.writesOwnRead(ctx, stream, statelog.KnownRead{By: statelog.WitnessNode, GivenUp: own.GivenUp}); err != nil {
			return err
		}
	}
	had := runner.LostRead()
	if had != nil && lost != nil && lost.Read == had.Read {
		lost.By = had.By // since it asked, its own database says it too
	}
	if lost != nil && s.fleet != nil {
		// ONLY FOR THE QUESTION'S WORDS: unread, it says nothing of them, and the next beat asks again.
		if served, readErr := s.servedElsewhere(ctx, domain, runner, on, stats); readErr == nil {
			lost.ServedBy = served
		}
	}
	if lost != nil && (had == nil || had.Unread != lost.Unread || lost.Unread != "" && had.By != lost.By) {
		// THE NODE REMEMBERS THAT IT ASKED, whichever witness spoke: a snapshot can be removed.
		if err = s.remembersAsking(ctx, name, stream, stats.CreatedAt.UTC(), lost); err != nil {
			return err
		}
	}
	switch established, cleared, observeErr := runner.ObserveRead(stance, lost); {
	case observeErr != nil:
		return observeErr
	case established:
		log.ErrorContext(ctx, "statelog_read_before", "node", s.nodeID, "domain", name, "stream", stream,
			"witness", string(lost.By), "read", lost.Read.String(), "last_seq", stats.LastSeq, "unread", lost.Unread,
			"detail", "this node had read further than its rows and the log now reach, so its database was replaced and "+
				"the log came back from an older copy; it refuses every read and every write of this log, each naming "+
				"`wrong_stream`, and takes no snapshot, until the replaced database is put back or the log is re-anchored "+
				"(crewlet retention reanchor)")
	case cleared:
		log.InfoContext(ctx, "statelog_read_before_cleared", "node", s.nodeID, "domain", name, "stream", stream,
			"last_seq", stats.LastSeq, "detail", "this node's rows or the log hold again what this node had read, so it "+
				"answers from this log again")
	}
	return nil
}

// asksUnheard writes down that this node asks what it had read of domain's log, whose rows end at at, where a start that
// heard no leader finds a witness it can't read. NOW, though [stateLog.judgeRead] waits for a leader: the first beat writes
// over this node's row, and once the rows of another log are judged, no such witness opens a question any more
// ([stateLog.keepsRead]). The first leader judges it anew ([statelog.KnownRead.UnreadOn]).
func (s *stateLog) asksUnheard(ctx context.Context, domain statelog.Domain, at statelog.Position) error {
	if !domain.ClaimsIdentity() || at.Seq > 0 {
		return nil
	}
	by, unread, asks := statelog.UnreadWitness(s.knownReads(domain)...)
	if unread == nil || asks {
		return nil
	}
	return s.remembersAsking(ctx, domain.Name(), domain.Stream().Name, time.Time{}, &statelog.LostRead{By: by, Unread: unread.Error()})
}

// servedElsewhere is which other nodes that count serve domain's log, on, as it is in the generation runner's rows are at
// ([statelog.ServedBy]).
func (s *stateLog) servedElsewhere(ctx context.Context, domain statelog.Domain, runner *statelog.Runner,
	on *jetstream.DomainLog, stats jetstream.LogStats) ([]string, error) {

	rows, _, err := s.fleet.ReadablePositions(ctx) // who serves it now, no other row says
	if err != nil {
		return nil, err
	}
	runs, err := s.runNow(ctx)
	if err != nil {
		return nil, err
	}
	peers := slices.DeleteFunc(standingPeers(rows, domain.Name(), s.nodeID, stats.CreatedAt.UTC(), runs, nil, nil),
		func(peer statelog.PeerStanding) bool {
			gone, readErr := runner.Evicted(ctx, peer.Node)
			err = errors.Join(err, readErr)
			return gone
		})
	if err != nil {
		return nil, err
	}
	return statelog.ServedBy(ctx, on, statelog.LogEnds{First: stats.FirstSeq, Last: stats.LastSeq}, runner.Stance().At, peers)
}

// remembersAsking writes what lost says in this node's own database, before the question is open: on is when the log was
// created that a leader held it against, zero for none.
func (s *stateLog) remembersAsking(ctx context.Context, domain, stream string, on time.Time, lost *statelog.LostRead) error {
	own := statelog.KnownRead{By: statelog.WitnessNode, GivenUp: s.ownRead(stream).GivenUp}
	if lost.Unread != "" {
		own.Unread, own.UnreadOf, own.UnreadOn = errors.New(lost.Unread), lost.By, on
	} else {
		own.Asked, own.Stood = true, coord.StoodIn{StreamCreatedAt: lost.Read.StreamCreatedAt, Generation: lost.Read.Generation,
			Seq: lost.Read.Seq, StoredAt: lost.Read.StoredAt}
	}
	if err := statelog.WriteReadTo(ctx, s.db, map[string]statelog.KnownRead{stream: own}); err != nil {
		return err
	}
	if own.Asked {
		s.setStoodIn(domain, own.Stood)
	}
	s.setOwnRead(stream, own)
	return nil
}

// gaveUpByEviction is whether somebody evicted this node from domain's log, on, after it had read what lost names: that
// gives its rows up, and so what they had read. ALSO ONCE IT IS READMITTED, since it comes
// back with another node's rows, and whether those or only the log hold either record yet.
//
// BY THE BROKER'S INSTANTS, which grow along one log ([statelog.LostRead.GivenUpBy]). So an eviction that is here and
// later than a record that isn't was written after the log lost that. What the node read after an eviction nobody gave up.
// NOT [statelog.Standings.EvictedForGood]: these rows never held that record, so their order says nothing of it.
// stands is whether one is in force, given up by it or not: the node then has no other way than another eviction.
func (s *stateLog) gaveUpByEviction(ctx context.Context, domain statelog.Domain, on *jetstream.DomainLog,
	lost *statelog.LostRead) (gave, stands bool, err error) {

	lister, lists := domain.(evictionLister)
	if !lists {
		return false, false, nil
	}
	verifier, err := s.verifierFor(domain)
	if err != nil {
		return false, false, err
	}
	standings, err := statelog.NewStandings(ctx, domain, domain.Stream(), statelog.StandingOf(on, verifier), s.estate().Reader())
	if err != nil {
		return false, false, err
	}
	stands, said, err := standings.Evicted(ctx, s.nodeID)
	if err != nil {
		return false, false, err
	}
	at, err := standings.LastEvictedAt(ctx, s.nodeID)
	if err != nil {
		return false, false, err
	}
	rows, err := lister.Evictions(ctx, s.estate().Reader())
	if err != nil {
		return false, false, err
	}
	for _, row := range rows {
		if row.NodeID != s.nodeID {
			continue
		}
		if row.At.After(at) {
			at = row.At
		}
		stands = said && stands || !said && !row.Back
	}
	return lost.GivenUpBy(at), stands, nil
}

// readPast is what node had read of each log that the log doesn't hold, by its row in the register: what an eviction of
// it gives up. Nothing of a log whose trim passed the record, which nobody lost. report is when the node wrote that row,
// zero where the register has none. OF A ROW THAT CAN'T BE READ it is what that row last said, where this node knows it,
// beside the error: the node may have read more since.
func (s *stateLog) readPast(ctx context.Context, node string) (past map[string]statelog.HeldRecord, report time.Time, err error) {
	if s.fleet == nil {
		return nil, time.Time{}, nil
	}
	row, found, unread := s.fleet.PositionsOf(ctx, node)
	if unread != nil {
		unread = fmt.Errorf("engine: read %s's row of the positions register: %w", node, unread)
		last := s.lastSaid([]string{node})
		if !errors.Is(unread, coord.ErrPositionsUnreadable) || len(last) == 0 {
			return nil, time.Time{}, unread
		}
		row, found = last[0], true
	}
	if !found {
		return nil, time.Time{}, nil
	}
	past = map[string]statelog.HeldRecord{}
	for _, running := range s.running() {
		name := running.domain.Name()
		read, left, err := readPastOf(ctx, running, row.Domains[name])
		if err != nil {
			return nil, time.Time{}, err
		}
		if left == readNamed {
			past[name] = read
		}
	}
	return past, row.At.UTC(), unread
}

// readLeft is what a node's row says of more that it had read of a log than that holds.
type readLeft int

const (
	readNothing readLeft = iota
	readNamed            // up to which record
	// readUnnamed is that the node asks, and its row names no record that is missing: nobody can say how far it had read,
	// or a trim has passed the record since.
	readUnnamed
)

// readPastOf is what the node that stands at at had read of running's log and the log doesn't hold, and whether there is
// any. NOTHING THAT A REANCHOR DECIDED ALREADY, as nobody is asked of it then ([statelog.DecidedRead]): by where this node
// knows the log to go on, since one with rows from before the reanchor looks at itself too as it goes.
func readPastOf(ctx context.Context, running *runningLog, at coord.DomainPosition) (statelog.HeldRecord, readLeft, error) {
	stood, unnamed := at.Stood, readNothing
	if at.Asks != nil && *at.Asks {
		unnamed = readUnnamed
	}
	if !running.domain.ClaimsIdentity() || stood.Seq == 0 {
		return statelog.HeldRecord{}, unnamed, nil
	}
	stats, err := running.log.Stats(ctx)
	if err != nil {
		return statelog.HeldRecord{}, readNothing, fmt.Errorf("engine: read where %s ends: %w", running.spec.Name, err)
	}
	live := stats.CreatedAt.UTC()
	if statelog.DecidedRead(stood, running.runner.KeyedTo(), running.runner.GoesOnIn(), live) {
		return statelog.HeldRecord{}, readNothing, nil
	}
	if sameStream(stood.StreamCreatedAt, live) {
		held, err := statelog.HoldsRecord(ctx, running.log, stood.Seq, stood.StoredAt)
		if err != nil || held || stood.Seq < stats.FirstSeq {
			return statelog.HeldRecord{}, unnamed, err
		}
	}
	return statelog.HeldRecord{StreamCreatedAt: stood.StreamCreatedAt, Generation: stood.Generation, Seq: stood.Seq,
		StoredAt: stood.StoredAt}, readNamed, nil
}

// readMore is what a node had read that the logs don't hold, so that it may be nowhere but with that node.
type readMore struct {
	logs   []words.Said // each log, and up to which record of it
	asks   []words.Said // each log that the node asks about, where its row names no such record
	unread error        // why that of one of them can't be told, nil where it can
}

// ReadMore is that of each node called one of ids, by what rows say. WHAT AN EVICTION GAVE UP IS NOT AMONG IT: whoever made
// that was told, and the node goes on without it. So evicted holds those that stand ([Engine.standingEvictions]). Every log is
// asked at once, as [stateLog.Holders] does.
func (s *stateLog) ReadMore(ctx context.Context, rows []coord.NodePositions, evicted logEvictions, ids []string) map[string]readMore {
	running, out := s.running(), map[string]readMore{}
	for _, row := range rows {
		if !slices.Contains(ids, row.NodeID) {
			continue
		}
		logs, unnamed, unread := make([]words.Said, len(running)), make([]words.Said, len(running)), make([]error, len(running))
		var asks sync.WaitGroup
		for i, on := range running {
			name := on.domain.Name()
			if evicted[name][row.NodeID] {
				continue
			}
			asks.Go(func() {
				read, left, err := readPastOf(ctx, on, row.Domains[name])
				switch unread[i] = err; {
				case err != nil:
				case left == readNamed:
					read.StoredAt = time.Time{} // Of no use to whoever reads that.
					logs[i] = words.Said(on.spec.Name + " up to " + read.String())
				case left == readUnnamed:
					unnamed[i] = words.Said(on.spec.Name)
				}
			})
		}
		asks.Wait()
		none := func(log words.Said) bool { return log == "" }
		out[row.NodeID] = readMore{logs: slices.DeleteFunc(logs, none), asks: slices.DeleteFunc(unnamed, none), unread: cmp.Or(unread...)}
	}
	return out
}

// clause says it of the node, naming at most shown logs, "" where there is nothing to say.
func (r readMore) clause(shown int) string {
	var named, asks string
	if len(r.logs) > 0 {
		named = "it had read " + words.AndMore(r.logs, shown) + ", which " + oneOf(len(r.logs), "the log doesn't", "those logs don't") + " hold"
	}
	if len(r.asks) > 0 {
		asks = "it asks what becomes of what it had read of " + words.AndMore(r.asks, shown)
	}
	switch {
	case named != "" && asks != "":
		return named + ", and " + asks
	case named+asks != "":
		return named + asks
	case r.unread != nil:
		return "whether it had read more of a log than that holds can't be told: " + removalSays(r.unread)
	}
	return ""
}

// takesReadBack ends the question of what this node had read of running's log, in the generation that is open, once an
// operator gave gone up, nil where nobody could say what it is.
func (s *stateLog) takesReadBack(ctx context.Context, running *runningLog, gone *statelog.HeldRecord) error {
	s.publishing.Lock()
	defer s.publishing.Unlock()
	return s.goesOnWithout(ctx, running.domain, running.runner, gone, "another node serves this log as it is, so what this "+
		"node had read and neither its rows nor the log hold is given up, and it serves the log again in the generation "+
		"that was open")
}

// goesOnWithout sets this node's word on domain's log to what its rows hold: gone is given up, and why says by what. ITS
// OWN DATABASE FIRST, since nothing on the log says so: a node that dies before that asks again, and after it no witness
// does ([statelog.KnownRead.GivenUp]).
func (s *stateLog) goesOnWithout(ctx context.Context, domain statelog.Domain, runner *statelog.Runner,
	gone *statelog.HeldRecord, why string) error {

	name, stream := domain.Name(), domain.Stream().Name
	now, err := statelog.StoodIn(ctx, s.estate().Reader(), domain)
	if err != nil {
		return fmt.Errorf("engine: read how far this node's rows of %s reach: %w. Nothing changed; re-run the reanchor", stream, err)
	}
	own := statelog.KnownRead{By: statelog.WitnessNode, Stood: now, GivenUp: s.ownRead(stream).GivenUp}
	if gone != nil {
		own.GivenUp = coord.StoodIn{StreamCreatedAt: gone.StreamCreatedAt, Generation: gone.Generation, Seq: gone.Seq,
			StoredAt: gone.StoredAt}
	}
	if err = s.writesOwnRead(ctx, stream, own); err != nil {
		return fmt.Errorf("%w. Nothing changed; re-run the reanchor", err)
	}
	s.setStoodIn(name, now)
	runner.GivesUpRead()
	read := "unknown"
	if gone != nil {
		read = gone.String()
	}
	log.WarnContext(ctx, "statelog_read_given_up", "node", s.nodeID, "domain", name, "stream", stream, "read", read,
		"seq", now.Seq, "generation", runner.Stance().At.Generation, "detail", why)
	return nil
}

// writesOwnRead makes own, which asks nothing, what this node's own database says of stream.
func (s *stateLog) writesOwnRead(ctx context.Context, stream string, own statelog.KnownRead) error {
	var err error
	if own.Stood.Seq == 0 && own.GivenUp.Seq == 0 {
		err = statelog.ForgetUnread(ctx, s.db, stream)
	} else {
		err = statelog.WriteReadTo(ctx, s.db, map[string]statelog.KnownRead{stream: own})
	}
	if err == nil {
		s.setOwnRead(stream, own)
	}
	return err
}

// replacesRows marks every log's rows as maybe another node's from here on ([runningLog.unjudged]), and answers what takes
// that back where none were replaced: only its own marks, not those of an adoption that is still to be judged.
func (s *stateLog) replacesRows() (takeBack func()) {
	var marked []*runningLog
	for _, running := range s.running() {
		if !running.unjudged.Swap(true) {
			marked = append(marked, running)
		}
	}
	return func() {
		for _, running := range marked {
			running.unjudged.Store(false)
		}
	}
}

// asksForABeat has the heartbeat judge the rows that a swap put in place, not up to [statelog.PositionHeartbeat] later:
// until then an old question refuses every call. ONCE THE SWAP HAS LET GO OF [stateLog.recovering], so the caller defers
// it before it takes that: a beat that meets the swap leaves the rows as they are, and nothing would follow it.
func (s *stateLog) asksForABeat(swapped *bool) {
	if *swapped {
		s.nudgeHeartbeat()
	}
}

// decidedRead takes back that this node asks what it had read of stream, once a reanchor asked about it.
func (s *stateLog) decidedRead(ctx context.Context, stream string) error {
	s.publishing.Lock()
	defer s.publishing.Unlock()
	switch own := s.ownRead(stream); {
	case own.Unread != nil:
		if err := statelog.ForgetUnread(ctx, s.db, stream); err != nil {
			return err
		}
		s.setOwnRead(stream, statelog.KnownRead{})
	case own.Asked:
		own.Asked = false
		if err := statelog.WriteReadTo(ctx, s.db, map[string]statelog.KnownRead{stream: own}); err != nil {
			return err
		}
		s.setOwnRead(stream, own)
	}
	return nil
}

// judgesReadAgain is [stateLog.judgeRead] on a beat, where the question is open, and once rows were adopted: what was given
// up with the old ones is settled then, and what nobody gave up is asked. What can't be judged is left to the next beat.
//
// BY THE BEAT ALONE, never by what replaced the rows: that would wait for a beat under way, as long as the coordination
// store takes for each of its reads, with every applier stopped. So the swap asks for a beat once it is over
// ([stateLog.asksForABeat]). UNTIL ONE HAS JUDGED THEM the node's row says no word of a question, and a question that was
// open stands and refuses: ended with the old rows, it would let a write through that the new ones have to ask about as
// well. Where none was open, the node reads and writes on the donor's rows as the donor does.
//
// BY stance, WHERE THE ROWS STOOD AS THE BEAT HELD THEM TO THE LOG: those that a swap put in place since can hold all that was
// read and end past the log, or on another history of it. So they aren't judged in this beat, and another one is asked for.
func (s *stateLog) judgesReadAgain(ctx context.Context, running *runningLog, stance statelog.Stance) {
	adopted := running.unjudged.Load()
	if _, read := s.stoodIn(running.domain.Name()); !read || !adopted && running.runner.LostRead() == nil {
		return
	}
	if adopted {
		// NEVER WAITING FOR THE RECOVERY that may be replacing the rows right now, or waits to, AND SHARED, since a beat
		// judges all of its logs at once: held by one of them alone, the others would wait for the next beat.
		if !s.estateOpen() || !s.recovering.TryRLock() {
			return
		}
		defer s.recovering.RUnlock()
	}
	err := s.judgeReadBy(ctx, running.domain, running.runner, stance, running.log, s.knownReads(running.domain))
	switch {
	case errors.Is(err, statelog.ErrRowsMoved):
		// AT ONCE, not at the next tick: a loop reads its checkpoint as it starts, which is when a beat asked for by a swap comes.
		s.nudgeHeartbeat()
	case err == nil && adopted:
		// ONLY WHAT THIS HELD [stateLog.recovering] FOR: without it a swap can begin meanwhile, and its mark is for the new rows.
		running.unjudged.Store(false)
	case err != nil && ctx.Err() == nil:
		log.WarnContext(ctx, "statelog_read_before_unjudged", "node", s.nodeID, "domain", running.domain.Name(),
			"error", err.Error(), "detail", "whether this node's rows and the log hold what it had read couldn't be read, so "+
				"nothing changes for this log; the next beat asks again")
	}
}

// readsNow is how far this node has read running's log by its rows, and whether that is its own word: not while it asks
// about more, nor of rows a swap put in place that no beat has judged ([runningLog.unjudged]). The donor's newest record can
// be stored later than what this node had read, so written over that it would end the question before anybody asked it.
//
// WHOEVER WRITES IT DOWN asks here, the beat and the stop. The mark is read after the rows too, since a swap can begin while
// they are read: it marks them before it replaces any. Nor is it judged by then: only a beat does that, under the
// [stateLog.publishing] that the one reading here holds, and the heartbeat has ended where the stop reads.
func (s *stateLog) readsNow(ctx context.Context, running *runningLog) (now coord.StoodIn, own bool, err error) {
	if running.unjudged.Load() || running.runner.LostRead() != nil {
		return coord.StoodIn{}, false, nil
	}
	now, err = statelog.StoodIn(ctx, s.estate().Reader(), running.domain)
	return now, err == nil && !running.unjudged.Load(), err
}

// remembersReads writes in this node's own database that it read each stream up to read's word, where that moved or the
// node asked about it until now. ONE TRANSACTION, since a beat may have to wait for the file as long as each takes.
func (s *stateLog) remembersReads(ctx context.Context, read map[string]coord.StoodIn) error {
	moved := map[string]statelog.KnownRead{}
	for stream, at := range read {
		if own := s.ownRead(stream); at.Seq > 0 && (own.Asked || !statelog.SameStood(at, own.Stood)) {
			moved[stream] = statelog.KnownRead{By: statelog.WitnessNode, Stood: at, GivenUp: own.GivenUp}
		}
	}
	if len(moved) == 0 {
		return nil
	}
	if err := statelog.WriteReadTo(ctx, s.db, moved); err != nil {
		return err
	}
	for stream, known := range moved {
		s.setOwnRead(stream, known)
	}
	return nil
}

// stopReadBudget is how long a stop may take to write what its last beat hadn't. A free file takes it in milliseconds,
// and one that is held is worth no more of the grace a stop has: what is lost then is what a crash loses.
const stopReadBudget = 2 * time.Second

// remembersLast writes how far this node read each log since its last beat, once its appliers have ended. Of rows that
// nobody has judged yet its last word stands, and the next start holds them to that before it serves.
func (s *stateLog) remembersLast(ctx context.Context) {
	if s.db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, stopReadBudget)
	defer cancel()
	read := map[string]coord.StoodIn{}
	for _, running := range s.running() {
		now, own, err := s.readsNow(ctx, running)
		if err != nil || !own {
			continue // what is written already stands
		}
		stream := running.spec.Name
		read[stream] = statelog.StoodSince(s.ownRead(stream).Stood, now, now.StreamCreatedAt)
	}
	if err := s.remembersReads(ctx, read); err != nil {
		log.WarnContext(ctx, "statelog_read_to_unwritten", "node", s.nodeID, "error", err.Error(),
			"detail", "what this node read of its logs since its last heartbeat isn't in its own database, so a start on an "+
				"older broker and an empty replicated database compares with that heartbeat")
	}
}
