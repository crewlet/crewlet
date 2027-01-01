package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// OwnSnapshotRequest is an operator's word that this node goes back to its own newest snapshot, which holds more of
// Stream than its rows and the log do. Confirm is the live stream's creation instant, as for a reanchor.
type OwnSnapshotRequest struct {
	Stream, Confirm string
	By              iam.Actor
}

// OwnSnapshot is what this node went back to.
type OwnSnapshot struct {
	TakenAt time.Time           `json:"taken_at"`
	Read    statelog.HeldRecord `json:"read"`

	// Decide is every log that waits for a reanchor afterwards: one that doesn't hold the last record the snapshot read
	// of it, or one that this node asks about.
	Decide []string `json:"decide,omitempty"`

	// Again is every log that this node had read further than the snapshot did, and reads again from there.
	Again []ReadAgain `json:"again,omitempty"`

	// Refused is why it can't be put back though it holds more, on a reanchor's status alone.
	Refused string `json:"refused,omitempty"`
}

// ReadAgain is the records of a log past After, up to To, which its log still holds.
type ReadAgain struct {
	Stream string `json:"stream"`
	After  uint64 `json:"after"`
	To     uint64 `json:"to"`
}

// AdoptOwnSnapshot installs this node's newest snapshot over the rows it has, whole, where it is asked what became
// of what it had read of req.Stream ([statelog.LostRead]). NOTHING IS GIVEN UP BY IT: what lies past the snapshot, and
// what others wrote since, is what the reanchor asks about that has to follow, now over rows that hold more.
func (e *Engine) AdoptOwnSnapshot(ctx context.Context, req OwnSnapshotRequest) (OwnSnapshot, error) {
	if req.By.Name == "" {
		return OwnSnapshot{}, refused("going back to a snapshot names who ran it")
	}
	running, err := e.runningStream(req.Stream)
	if err != nil {
		return OwnSnapshot{}, err
	}
	s := e.core.Load().log
	conn, ok := e.backends.Queue.(interface{ Conn() *nats.Conn })
	if !ok || conn.Conn() == nil {
		return OwnSnapshot{}, refused("this node's broker keeps nothing, so no snapshot of its rows can be gone back to")
	}
	s.recovering.Lock()
	defer s.recovering.Unlock()
	for _, each := range s.running() { // it replaces the rows of them all
		if err = each.unheld(); err != nil {
			return OwnSnapshot{}, err
		}
	}
	s.haltAppliers()
	replaced := false
	defer func() {
		//nolint:contextcheck // for as long as the state log runs, as at the boot, never as long as this command
		s.launchAppliers(s.run)
		if replaced {
			s.estateReplaced()
			s.publishPositions(context.WithoutCancel(ctx))
		}
	}()

	own, err := s.weighOwnSnapshot(ctx, running)
	if err != nil {
		return OwnSnapshot{}, err
	}
	if err = statelog.ConfirmsStream(req.Confirm, req.Stream, own.created[running.domain.Name()]); err != nil {
		return OwnSnapshot{}, err
	}
	taken := own.taken
	err = e.putsBack(ctx, s, conn.Conn(), own, func(ctx context.Context, logs map[string]statelog.OwnLog) (
		map[string]statelog.Placement, error) {
		return s.ownSnapshotFits(ctx, running, taken, logs)
	}, nil)
	if errors.Is(err, statelog.ErrEstateNotRestored) {
		replaced = true
		s.tellLost(err)
	}
	if err != nil {
		return OwnSnapshot{}, err
	}
	replaced = true
	after := context.WithoutCancel(ctx) // the rows are replaced, whoever still waits
	s.resetConsumers(after, func(name string) (time.Time, error) { return own.created[name], nil })
	s.forgetSkip()
	log.WarnContext(ctx, "statelog_own_snapshot_adopted", "node", s.nodeID, "stream", req.Stream,
		"taken_at", taken.TakenAt, "read", own.said.Read.String(), "by", req.By.Name, "operator", req.By.OperatorID, "decide", own.said.Decide,
		"detail", "this node's rows are those of its own snapshot again, on an operator's word, since that holds more than "+
			"they and the log did; each log that ends before them is followed once it is re-anchored")
	return own.said, nil
}

// putsBack installs own over the rows this node has, every applier halted, if not yet, by still ([statelog.AdoptDeps.Still]). An install that only its history row lacks is one
// ([statelog.ErrAdoptionUnrecorded]), and [statelog.ErrEstateNotRestored] one that left no database open.
//
// FITS IS ASKED ONCE MORE UNDER THE HOLD on what the snapshot needs: a trim that ran since it was weighed may have taken
// that, and none does from here on ([retention.heldSince]).
func (e *Engine) putsBack(ctx context.Context, s *stateLog, conn *nats.Conn, own weighedSnapshot,
	fits func(context.Context, map[string]statelog.OwnLog) (map[string]statelog.Placement, error), still func(context.Context) error) error {

	deps := e.adoptDeps(s, conn, statelog.OfferRequest{})
	if still != nil {
		deps.Still = func(ctx context.Context) (statelog.OfferRequest, error) { return statelog.OfferRequest{}, still(ctx) }
	}
	deps.Hold = func(ctx context.Context, at map[string]statelog.DomainPosition) (func(), error) {
		return s.pinTail(ctx, at, "this node is going back to its own snapshot")
	}
	deps.StillUsable = func(ctx context.Context, _ statelog.Manifest) (map[string]statelog.Placement, error) {
		logs, _, err := s.ownLogs(ctx)
		if err != nil {
			return nil, err
		}
		return fits(ctx, logs)
	}
	adopter, err := statelog.NewAdopter(deps)
	if err != nil {
		return err
	}
	adoption, err := adopter.AdoptOwn(ctx, own.taken, own.places, filepath.Join(s.snapshotDir, own.taken.Artifact))
	if adoption.Release != nil {
		s.holdUntilCounted(adoption.Release)
	}
	if errors.Is(err, statelog.ErrAdoptionUnrecorded) {
		return nil
	}
	return err
}

// goesBackAlone puts this node's newest snapshot back without anybody's word, where a join over need ended as found with
// none to take and no other data node runs: nobody else's is on its way, and until then the node lacks what its logs no
// longer hold. NOTHING IS LOST BY IT ([stateLog.losesNothing]), and nothing decided: each log that ends before the snapshot
// still waits for its reanchor. It answers what the join came to.
//
// WHERE ANOTHER ONE RUNS IT IS THE OPERATOR'S TO SAY ([Engine.AdoptOwnSnapshot]): rows that hold more than a log make the
// others refuse to write to it, and one of them can have a snapshot that the logs go on from. So that is asked again under
// the hold, as the fit is.
//
// EACH SNAPSHOT ONCE AT MOST, with nothing counted: it goes back only where that ends what at least one log asks for
// ([stateLog.helps]). Afterwards the rows stand where the snapshot does or past it, so what still asks then is something it
// doesn't help; and putting it back stops every other log meanwhile, by still, once the copy is ready and not before.
func (e *Engine) goesBackAlone(ctx context.Context, s *stateLog, found joinOutcome, need joinNeed, still func(context.Context) error) (joinOutcome, error) {
	conn, ok := e.backends.Queue.(interface{ Conn() *nats.Conn })
	taken, have := newestSnapshot(s.snapshotDir)
	if !ok || conn.Conn() == nil || !have {
		return found, nil
	}
	kept := func(why error) (joinOutcome, error) {
		log.WarnContext(ctx, "statelog_own_snapshot_not_put_back", "node", s.nodeID, "taken_at", taken.TakenAt, "reason", why.Error(),
			"detail", "no node offered a snapshot that this node could take, and its own one stays where it is")
		return found, nil
	}
	logs, created, err := s.ownLogs(ctx)
	if err != nil {
		return kept(err)
	}
	fits := func(ctx context.Context, logs map[string]statelog.OwnLog) (map[string]statelog.Placement, error) {
		from, unfit := statelog.OwnSnapshotFits(ctx, s.estate().Reader(), taken, logs)
		if why, told := statelog.Tell(unfit); told {
			return nil, &statelog.Telling{Say: why + ". `crewlet retention status` names what each log waits for. What neither its " +
				"log, this snapshot nor another node holds is only in a backup from before it was trimmed", Err: unfit}
		}
		if unfit == nil {
			unfit = s.helps(ctx, taken, from, need)
		}
		if unfit == nil {
			unfit = s.losesNothing(ctx, taken, s.waysOn(need))
		}
		if unfit != nil {
			return nil, unfit
		}
		return from, e.runsAlone(ctx, s.nodeID)
	}
	places, err := fits(ctx, logs)
	if err != nil {
		return kept(err)
	}
	own, err := s.weighedOn(ctx, taken, logs, created, places)
	if err != nil {
		return kept(err)
	}
	stands := func(ctx context.Context) (err error) {
		need, err = s.standsStill(ctx, s.openLogs(), still)
		return err
	}
	if err = e.putsBack(ctx, s, conn.Conn(), own, fits, stands); err != nil {
		if ended := found.afterOwn(err); ended != found || ctx.Err() != nil {
			return ended, fmt.Errorf("engine: put this node's own snapshot of %s back: %w", taken.TakenAt.UTC().Format(time.RFC3339), err)
		}
		return kept(err)
	}
	log.WarnContext(ctx, "statelog_own_snapshot_put_back", "node", s.nodeID, "taken_at", taken.TakenAt, "decide", own.said.Decide,
		"detail", "this node lacked records that its logs no longer hold, and no other data node runs that could have "+
			"them, so its rows are those of its own snapshot again; each log in `decide` ends before them or lost what this "+
			"node had read, and is followed once it is re-anchored: crewlet retention reanchor")
	return joinAdopted, nil
}

// helps refuses to go back to taken, whose rows go on from places, where every log that need asks a snapshot for would ask
// for one again from there on. By what the join and the beat ask, or a node goes back that asks at its next beat as before.
// What can't be read counts as no help.
func (s *stateLog) helps(ctx context.Context, taken statelog.Manifest, places map[string]statelog.Placement, need joinNeed) error {
	floors, _ := s.readFloors(ctx).unsaid()
	var still []words.Said
	var unread []error
	for _, name := range slices.Concat(need.behind, need.passed) {
		running, at := s.Domain(name), taken.Domains[name]
		if place, moved := places[name]; moved {
			at = place.Of(at)
		}
		why, err := s.asksFrom(ctx, running, at, need, floors)
		switch {
		case err != nil:
			unread = append(unread, fmt.Errorf("engine: read whether %s would go on from this node's snapshot: %w", running.spec.Name, err))
			why = "whether it would go on from the snapshot couldn't be read"
		case why == "":
			return nil
		}
		still = append(still, words.Said(running.spec.Name+": "+why))
	}
	return &statelog.Telling{Say: "it helps none of the logs that wait for a snapshot (" + words.And(still) + "). " +
		s.waysOn(need), Err: errors.Join(unread...)}
}

// waysOn is what ends the wait of each log that need asks a snapshot for, as a person does it. NO COMMAND ENDS A GAP
// ([statelog.StopHole]): what the log lost is in the rows of the node that applied it, once that one runs again. That node is
// named here, since the newest `statelog_records_lost` may say that no node's row has those records any more.
func (s *stateLog) waysOn(need joinNeed) string {
	var peers []string
	var others []words.Said
	lostTo := map[string][]words.Said{}
	for _, name := range slices.Concat(need.behind, need.passed) {
		running := s.Domain(name)
		if gap := need.gapOf(running); gap.through > 0 {
			if lostTo[gap.peer] == nil {
				peers = append(peers, gap.peer)
			}
			lostTo[gap.peer] = append(lostTo[gap.peer], words.Said(running.spec.Name))
			continue
		}
		others = append(others, words.Said(running.spec.Name))
	}
	var ways []string
	for _, peer := range peers {
		ways = append(ways, "For "+words.And(lostTo[peer])+", start "+peer+" again unless it runs: that node applied what the log "+
			"lost, and this node takes its snapshot once it has one")
	}
	if len(others) > 0 {
		ways = append(ways, "For "+words.And(others)+", `crewlet retention status` on this node names the way on")
	}
	return strings.Join(ways, ". ")
}

// asksFrom is why rows that stand at at on running's log would ask for a snapshot as this node's do, empty where they
// wouldn't, by the generation and the gap that the join asks for.
func (s *stateLog) asksFrom(ctx context.Context, running *runningLog, at statelog.DomainPosition, need joinNeed,
	floors publishedFloors) (string, error) {

	name := running.domain.Name()
	if generation := need.want.Generations[name]; at.Generation < generation {
		return fmt.Sprintf("it was re-anchored to generation %d, and the snapshot is of generation %d", generation, at.Generation), nil
	}
	if through := need.gapOf(running).through; through > 0 {
		next, err := gapAfter(ctx, running.log, at.Seq)
		if err != nil {
			return "", err
		}
		if through = max(through, next); at.Seq < through {
			return fmt.Sprintf("it lost records up to %d from its middle, and the snapshot ends at %d", through, at.Seq), nil
		}
	}
	stats, err := running.log.Stats(ctx)
	if err != nil {
		return "", err
	}
	gone, err := floors.removed(name, stats.CreatedAt, stats.LastSeq)
	if err != nil {
		return "", err
	}
	stood := logRows{at: at.Seq, consumed: at.CheckpointStoredAt, keyed: at.StreamCreatedAt, created: stats.CreatedAt}
	lacks := lacksRemoved(running.domain, stood, stats.FirstSeq, gone, time.Now())
	if !lacks && !running.domain.ClaimsIdentity() {
		// [runningLog.lacksSince] speaks of the rows as they are now, and the next beat would set it anew.
		from, err := s.restoredFrom(ctx, running, statelog.Checkpoint{
			At:      statelog.Position{Stream: at.Stream, Generation: at.Generation, Seq: at.Seq},
			KeyedTo: at.StreamCreatedAt, StoredAt: at.CheckpointStoredAt, NewestAt: at.NewestStoredAt,
		}, stats.CreatedAt)
		if err != nil && !errors.Is(err, statelog.ErrRemovedUnstated) {
			return "", err
		}
		lacks = from.lacks
	}
	if lacks {
		return fmt.Sprintf("it no longer holds records that the snapshot, which ends at %d, lacks too", at.Seq), nil
	}
	return "", nil
}

// losesNothing refuses to go back to taken where this node's rows hold records past it that their log lost from between
// two it holds, as a peer's snapshot is refused there ([stateLog.weighOnRows]): neither the log nor the snapshot brings
// them back. instead is what else can be done. IT RECOMMENDS NEITHER, since each gives something up.
func (s *stateLog) losesNothing(ctx context.Context, taken statelog.Manifest, instead string) error {
	var only []words.Said
	for _, running := range s.running() {
		at := taken.Domains[running.domain.Name()]
		lost, err := s.onlyInRows(ctx, running.domain, running.log, at)
		if err != nil {
			return fmt.Errorf("engine: read whether this node's rows alone still hold records that %s lost: %w", running.spec.Name, err)
		}
		if lost != nil {
			only = append(only, words.Said(fmt.Sprintf("%s, where the snapshot ends at %d", lost, at.Seq)))
		}
	}
	if len(only) == 0 {
		return nil
	}
	return &statelog.Telling{Say: "this node's rows hold the last copy that it knows of what a log lost: " + words.And(only) +
		". Going back would lose that for good, so the snapshot stays where it is. " + instead}
}

// afterOwn is what a join that ended as o came to where putting this node's own snapshot back failed with err: a fault of
// this node's own is one as it is over a peer's, and any other failure left the rows and the join's answer as they were.
func (o joinOutcome) afterOwn(err error) joinOutcome {
	switch {
	case errors.Is(err, statelog.ErrEstateNotRestored):
		return ""
	case errors.Is(err, statelog.ErrJoinerFault):
		return joinUnable
	}
	return o
}

// runsAlone refuses where another data node than self runs, listed now, or whether one does can't be told.
//
// NOT THE COUNTED SET: a node's row stays in the register until it is evicted, so one that was stopped for good would
// keep a node that nobody can help from its own snapshot for good.
func (e *Engine) runsAlone(ctx context.Context, self string) error {
	live, err := e.holdersOf().LiveData(ctx)
	if err != nil {
		return fmt.Errorf("whether another data node runs couldn't be read, so this node asks again: %w", err)
	}
	var others []string
	for _, node := range live {
		if node.NodeID != self {
			others = append(others, node.NodeID)
		}
	}
	if len(others) == 0 {
		return nil
	}
	return &statelog.Telling{Say: "another data node runs (" + words.And(others) + "), so whether to go back to it is an " +
		"operator's to say. Either wait until another node has a snapshot that the logs go on from, which this node then takes " +
		"by itself, or put its own one back with `crewlet retention adopt-snapshot`"}
}

// ownSnapshotFits is [statelog.OwnSnapshotFits], its refusal with the way on: a peer whose rows reach as far as the
// snapshot does, else the log as it is; and [stateLog.losesNothing].
func (s *stateLog) ownSnapshotFits(ctx context.Context, running *runningLog, taken statelog.Manifest,
	logs map[string]statelog.OwnLog) (map[string]statelog.Placement, error) {

	places, err := statelog.OwnSnapshotFits(ctx, s.estate().Reader(), taken, logs)
	if err == nil {
		if err = s.losesNothing(ctx, taken, fmt.Sprintf("A reanchor of %s from the rows as they are gives up what only the "+
			"snapshot holds of that log instead: `crewlet retention reanchor -stream %s` says what that is before it changes "+
			"anything", running.spec.Name, running.spec.Name)); err != nil {
			return nil, err
		}
		return places, nil
	}
	why, told := statelog.Tell(err)
	if !told {
		return nil, err
	}
	stream, name := running.spec.Name, running.domain.Name()
	on := fmt.Sprintf("Go on from the log: `crewlet retention reanchor -stream %s` names what is lost by that and gives it up "+
		"with -discard", stream)
	read := readBySnapshot(running.domain, taken.Domains[name]).Stood
	register, readErr := s.registerNow(ctx)
	var further []string
	for _, row := range register.judged() {
		if at := row.Domains[name]; row.NodeID != s.nodeID && at.Seq >= read.Seq &&
			statelog.SameRecord(at.StreamCreatedAt, read.StreamCreatedAt) {
			further = append(further, row.NodeID)
		}
	}
	switch {
	case readErr != nil:
		on = fmt.Sprintf("Whether another data node read as far couldn't be read (%v): look with `crewlet retention status`. "+
			"If none did: %s", readErr, on)
	case len(further) > 0:
		slices.Sort(further)
		on = fmt.Sprintf("Another data node has read %s as far: %s. Re-anchor the log there (`crewlet retention reanchor "+
			"-stream %s`), and this node takes that node's next snapshot. If that isn't possible: %s", stream, words.And(further), stream, on)
	case len(register.hidden(s.nodeID)) > 0:
		on = fmt.Sprintf("Whether another data node read as far can't be told: %s. If none did: %s",
			statelog.SayRowsUnread(register.hidden(s.nodeID)), on)
	}
	return nil, &statelog.Telling{Say: why + ". " + on, Err: err}
}

// OwnSnapshotStatus is what [Engine.AdoptOwnSnapshot] would go back to for stream, and when that log was created, which
// is what confirms it. Its refusal is the adoption's own ([statelog.Tell]).
func (e *Engine) OwnSnapshotStatus(ctx context.Context, stream string) (OwnSnapshot, time.Time, error) {
	running, err := e.runningStream(stream)
	if err != nil {
		return OwnSnapshot{}, time.Time{}, err
	}
	own, err := e.core.Load().log.weighOwnSnapshot(ctx, running)
	if err != nil {
		return OwnSnapshot{}, time.Time{}, err
	}
	return own.said, own.created[running.domain.Name()], nil
}

// weighedSnapshot is this node's newest snapshot, which every log can go back to.
type weighedSnapshot struct {
	taken   statelog.Manifest
	said    OwnSnapshot
	created map[string]time.Time
	places  map[string]statelog.Placement // where its rows go on from another place than its checkpoint
}

// weighOwnSnapshot is it, refused where the node isn't asked about running's log, the snapshot holds no more than what
// is there, or another log would lose by it.
func (s *stateLog) weighOwnSnapshot(ctx context.Context, running *runningLog) (weighedSnapshot, error) {
	stream := running.spec.Name
	if _, err := s.placeToReanchor(ctx, running); err != nil {
		return weighedSnapshot{}, err // nobody can say that the snapshot holds no more than such rows
	}
	taken, have := newestSnapshot(s.snapshotDir)
	if !have {
		return weighedSnapshot{}, refused("this node has no snapshot of its own that can be read, in %s. Go on from the log: "+
			"`crewlet retention reanchor -stream %s`", s.snapshotDir, stream)
	}
	more, err := s.snapshotReadsMore(ctx, running, taken)
	if err != nil {
		return weighedSnapshot{}, err
	}
	if more == nil {
		return weighedSnapshot{}, refused("this node's snapshot of %s holds nothing of %s that its rows and the log don't, so "+
			"there is nothing to go back for", taken.TakenAt.UTC().Format(time.RFC3339), stream)
	}
	logs, created, err := s.ownLogs(ctx)
	if err != nil {
		return weighedSnapshot{}, err
	}
	places, err := s.ownSnapshotFits(ctx, running, taken, logs)
	if err != nil {
		return weighedSnapshot{}, err
	}
	out, err := s.weighedOn(ctx, taken, logs, created, places)
	out.said.Read = *more
	return out, err
}

// weighedOn is taken, which fits logs from places on, with what each log does once it is put back.
func (s *stateLog) weighedOn(ctx context.Context, taken statelog.Manifest, logs map[string]statelog.OwnLog,
	created map[string]time.Time, places map[string]statelog.Placement) (weighedSnapshot, error) {

	var err error
	out := weighedSnapshot{taken: taken, created: created, places: places, said: OwnSnapshot{TakenAt: taken.TakenAt}}
	for _, one := range s.running() {
		name := one.domain.Name()
		to, now, on := taken.Domains[name], one.runner.Committed(), logs[name]
		if place, moved := places[name]; moved {
			to = place.Of(to)
		}
		// BY THE RECORD, never by the number: a log written on since the restore reaches past the snapshot with others.
		follows := to.Seq == 0 || statelog.SameRecord(to.StreamCreatedAt, on.Created) && to.Seq <= on.Last
		if follows && to.Seq >= on.First && to.Seq > 0 {
			if follows, err = statelog.HoldsRecord(ctx, one.log, to.Seq, to.CheckpointStoredAt); err != nil {
				return weighedSnapshot{}, fmt.Errorf("engine: read whether %s holds the snapshot's last record: %w", one.spec.Name, err)
			}
		}
		switch {
		case !follows || one.runner.LostRead() != nil: // that one goes on asking
			out.said.Decide = append(out.said.Decide, one.spec.Name)
		case to.Seq < now.Seq:
			out.said.Again = append(out.said.Again, ReadAgain{Stream: one.spec.Name, After: to.Seq, To: now.Seq})
		}
	}
	return out, nil
}

// offersSnapshot is what a reanchor's status says of this node's own snapshot: nil where that holds nothing more.
func (s *stateLog) offersSnapshot(ctx context.Context, running *runningLog) (*OwnSnapshot, error) {
	taken, have := newestSnapshot(s.snapshotDir)
	if !have {
		return nil, nil
	}
	more, err := s.snapshotReadsMore(ctx, running, taken)
	if err != nil || more == nil {
		return nil, err
	}
	own, err := s.weighOwnSnapshot(ctx, running)
	if err == nil {
		return &own.said, nil
	}
	why, told := statelog.Tell(err)
	if !told {
		return nil, err
	}
	return &OwnSnapshot{TakenAt: taken.TakenAt, Read: *more, Refused: why}, nil
}

// snapshotReadsMore is how far taken reads running's log, where that is further than this node's rows and the log do.
func (s *stateLog) snapshotReadsMore(ctx context.Context, running *runningLog, taken statelog.Manifest) (*statelog.HeldRecord, error) {
	at, named := taken.Domains[running.domain.Name()]
	asks := running.runner.LostRead()
	if !named || asks == nil {
		return nil, nil
	}
	known := readBySnapshot(running.domain, at)
	known.Asked = statelog.SameStood(known.Stood, coord.StoodIn{StreamCreatedAt: asks.Read.StreamCreatedAt,
		Generation: asks.Read.Generation, Seq: asks.Read.Seq, StoredAt: asks.Read.StoredAt})
	stats, err := running.log.Stats(ctx)
	if err != nil {
		return nil, fmt.Errorf("engine: read %s: %w", running.spec.Name, err)
	}
	lost, err := statelog.JudgeRead(ctx, s.estate().Reader(), running.log, running.spec.Name, stats.CreatedAt.UTC(),
		stats.FirstSeq, stats.LastSeq, known)
	if err != nil || lost == nil {
		return nil, err
	}
	return &lost.Read, nil
}

// ownLogs is every log this node runs, as its own snapshot is weighed against them, and when each was created. Each
// begins no lower than a trim has said that it will leave it.
func (s *stateLog) ownLogs(ctx context.Context) (map[string]statelog.OwnLog, map[string]time.Time, error) {
	logs, created := map[string]statelog.OwnLog{}, map[string]time.Time{}
	floors, _ := s.readFloors(ctx).unsaid()
	for _, running := range s.running() {
		stats, err := running.log.Stats(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("engine: read %s, which this node's snapshot goes back on too: %w", running.spec.Name, err)
		}
		name := running.domain.Name()
		created[name] = stats.CreatedAt.UTC()
		trimmed, err := floors.removed(name, stats.CreatedAt, stats.LastSeq)
		if err != nil {
			return nil, nil, &statelog.Telling{Say: fmt.Sprintf("what was trimmed from %s can't be read, so whether this node's "+
				"snapshot still follows it is unknown. This node's log says why", running.spec.Name), Err: err}
		}
		own := statelog.OwnLog{Log: running.log, Created: created[name], First: max(stats.FirstSeq, trimmed.Below), Last: stats.LastSeq,
			Asks: running.runner.LostRead() != nil, EachOwn: !running.domain.ClaimsIdentity()}
		if !own.EachOwn {
			own.Trim = trimmed
			own.Trim.LastAt, own.Trim.NewestAt = trimmed.NewestAt, time.Time{} // as [stateLog.removedOf] reads it
		}
		if own.EachOwn && !trimmed.Unstated {
			// A RECORD REPLACED BY A NEWER ONE OF ITS SUBJECT leaves such a log too, and costs these rows nothing.
			own.First = trimmed.Below
		}
		if own.EachOwn {
			logs[name] = own
			continue
		}
		rows, err := s.rowsOf(ctx, running.domain, running.log, func(context.Context) (jetstream.LogStats, error) { return stats, nil })
		if err != nil {
			return nil, nil, fmt.Errorf("engine: read where this node's rows have %s: %w", running.spec.Name, err)
		}
		if rows.unread != nil && rows.untold == nil {
			own.Rows = &rows.cp
		}
		// THE ROWS' OWN GENERATION COUNTS, whether or not a restore took its record: this is for the snapshot of these rows.
		open := statelog.ReadmissionBound{StreamCreatedAt: created[name]}
		if err := s.openGeneration(ctx, running, statelog.TrimSaid{First: math.MaxUint64}, &open); err != nil {
			return nil, nil, fmt.Errorf("engine: read which generation %s is in: %w", running.spec.Name, err)
		}
		own.Generation = open.Generation
		if lost := running.runner.LostRead(); lost != nil {
			own.Generation = max(own.Generation, lost.Read.Generation)
		}
		logs[name] = own
	}
	return logs, created, nil
}
