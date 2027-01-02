package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// THE RETENTION ANSWER, assembled on whichever node was asked, not just the duty
// holder. "Why is the log not shrinking" has two halves: fleet-wide state in
// coordination (positions, holds, backup points, the published floor), which any
// node reads, and THIS node's own applier lag, snapshot and disk, which no node
// can answer for a peer. So the report is assembled locally from both and says
// whose it is: [statelog.Report.NodeID] is on the document, since a pasted
// report without its author attributes per-node facts to a fleet. It runs no
// trim tick: the blocking term and its age are read from the published floor, a
// second derivation would be a second opinion, and `blocked_since` is a property
// of a series of ticks and cannot be re-derived.

// Report assembles this node's answer about the state log's retention.
func (r *retention) Report(ctx context.Context) statelog.Report {
	now := r.clock()
	// One reading of the fleet's time, which every log's backup is aged on.
	fleet := r.fleetTime.Pinned()
	in := statelog.ReportInputs{
		NodeID:      r.nodeID,
		At:          now,
		BackupOwner: r.backupOwner,
		Replica:     r.replica(),
		// THE WINDOW EVERY LOG MUST HOLD, which is the age term's own
		// input: the trim never removes a record younger than it, so a
		// ceiling that cannot hold it is one no working trim can save.
		ReplayWindow: r.cfg.MinAge(),
	}
	if r.brokerCopies != nil {
		in.Copies = r.brokerCopies()
	}

	// FLEET-WIDE, and every failure is reported as UNREADABLE rather than
	// as empty: an empty node block is a fleet with no nodes, which cannot
	// happen, and it is exactly the rendering somebody gets during the
	// outage they are running this command in.
	//
	// A ROW THAT CAN'T BE READ IS ONE NODE'S: it is named, and every other node shows as it is.
	rows, unread, err := readRegister(ctx, r.fleet)
	if err == nil {
		in.Register, in.Unread, in.RegisterReadable = rows, idsOf(unread), true
	}
	nodes := nodesRead{self: r.nodeID, rows: withUnread(in.Register, unread), rowsRead: in.RegisterReadable, evicted: logEvictions{},
		now: fleet, ttl: r.leaseTTL, startWithin: r.cfg.RejoinWindow()}
	if removals, err := removalsInOrder(ctx, r.fleet); err == nil {
		nodes.removals, nodes.removalsRead = removals, true
		in.Removals = make(map[string]coord.RemovalStep, len(removals))
		for _, removal := range removals {
			in.Removals[removal.Node] = removal.Step
		}
	}
	// WHERE EVERY NODE IS, READ ONCE and as an eviction is judged
	// ([Engine.whereAll]): the live data nodes are both who the node block
	// marks live and the half of every log's counted set that is not the
	// register ([statelog.ReportInputs.Live]), and a node that is only away
	// isn't one to evict. A listing for each question would cost every node's
	// every tick another round trip, and could disagree about a peer.
	if r.where != nil {
		at, err := r.where(ctx)
		in.Live, in.Away, in.PresenceReadable = at.liveData(), at.entries(), err == nil
		if err == nil {
			nodes.where = &at
		}
	}
	// AN UNREADABLE FLOOR IS NOT AN ABSENT ONE: a domain whose floor could
	// not be read reports its trim as unreadable rather than as a trim that
	// has concluded nothing, which is a different thing to go and look at —
	// and only that domain does, since each domain's floor is its own key.
	//
	// READ ONCE, for the rows below and for every domain's readiness: two
	// reads of the floors a round trip apart could disagree about the floor
	// a row prints and the floor its refusal was judged by.
	read := readFloorsOf(ctx, r.fleet, registeredNames())
	// NO ANSWER IS NO WORD OF "NONE": each log would be one that nobody ever backed up.
	backups, backupsErr := r.fleet.BackupPoints(ctx)
	// THE BACKUP POLICY IS AGED PER LOG, against the point each log's trim
	// counts — see [retention.newestCounted] and the `BackupAt` filled per
	// domain below.
	in.BackupMaxAge = r.cfg.BackupMaxAge()

	// perLog is each identity-claiming log's own tombstones, which the node
	// block folds into one answer per node below.
	var perLog [][]statelog.Tombstone
	// applyLag is how far behind the furthest behind of this node's logs is, from
	// the health each one's row reads and handed to the alarm reading below: two
	// reads a round trip apart could put one figure on the row and judge another.
	held := r.state.running()
	var applyLag time.Duration
	// asked holds what hasn't answered by the time the reading below is made.
	var asked statelog.Reading
	// EACH LOG'S CENSUS, read off the recorder once for every log, as the
	// reading's other windowed figures are ([retention.census]) — and sized,
	// for a log whose census counts readers of its own, by the ceiling the
	// stream read below finds its stream HOLDING.
	census := r.census(held)
	// WHAT EACH LOG'S WAKE FEED GAVE UP ON, read once for every feed on every
	// report — the beat's above all — so each entry's age and the time it
	// has left are now's, and an entry that vanished at its expiry is counted
	// as the wake it lost (feeddeadletters.go): one count of every feed's
	// entries from the broker, and a listing of a feed's only when that count
	// moved. A read that failed carries the last listing that answered.
	feedLetters := r.feedLetters.read(ctx, r.feedSources, now, &asked)
	// ONE LOOK FOR THE WHOLE REPORT, after the register's rows ([stateLog.publishPositions]).
	looks := looksAt(ctx, held, r.logClockOf)
	present, upTo, evicted := r.askedAgain(ctx, held, looks, r.state.asRegister(in.Register, in.Unread), read)
	for i, running := range held {
		name := running.domain.Name()
		d := statelog.DomainInputs{
			Domain:      name,
			Stream:      running.spec.Name,
			Generation:  running.runner.Committed().Generation,
			Replay:      running.spec.Replay,
			Reservation: statelog.ReservationOf(running.domain),
			CreatedAt:   running.runner.StreamCreatedAt(),
		}
		if stats := looks[i].stats; looks[i].err == nil {
			d.FirstSeq, d.LastSeq = stats.FirstSeq, stats.LastSeq
			d.Bytes, d.MaxBytes, d.OldestAge = stats.Bytes, stats.MaxBytes, stats.OldestAge
			d.StreamReadable = true
			d.LiveCreatedAt = stats.CreatedAt
			d.Rebuilt = statelog.IdentityOf(running.runner.KeyedTo(), stats.CreatedAt, true) == statelog.StreamRecreated
		}
		// THE TICK'S MEASUREMENT, read back rather than taken: see
		// [retention.measureRates] for why a report never searches a log.
		d.BytesPerDay = r.rateOf(name)
		d.FloorState = statelog.TrimFloorNoneAtGeneration
		d.TrimStuck = r.trims.stuck(name)
		floor, published, floorErr := read.row(name)
		if floorErr != nil {
			d.FloorState = statelog.TrimFloorUnreadable
		}
		if published && !ofAnotherStream(floor, d.CreatedAt) && (floor.Generation == d.Generation ||
			!running.domain.ClaimsIdentity() && floor.Generation > d.Generation) {
			// THE FLOOR AND THE CONCLUSION ARE TWO FIELDS OF THE ROW, and
			// the report carries both: filled from one they were always equal
			// and a blocked domain reported a floor of zero over an emptied log.
			//
			// ONLY A ROW AT THIS DOMAIN'S OWN GENERATION, as every reader of
			// the floor follows ([floorFor], [nextFloor]): another generation's
			// row concludes about another number space. After a reanchor the
			// published row is the OLD stream's, and printing its floor, terms
			// and `blocked_since` beside the adopted stream's sequences would
			// present them as bounds; the empty row says the trim has concluded
			// nothing yet. A row ABOVE it is for a node on that generation to
			// report, except on a log each node re-anchors for itself.
			d.TrimFloor = floor.Floor
			d.BlockedSince = floor.BlockedSince
			if !floor.UnpurgedSince.IsZero() {
				// TO THE LAST TICK, never to now: nothing was tried since.
				d.TrimStuck.Owed = floor.At.Sub(floor.UnpurgedSince)
				d.TrimStuck.Last, d.TrimStuck.By = floor.At, floor.By
				if floor.By != r.nodeID && d.TrimStuck.Idle <= statelog.TrimStuckAfter {
					// It runs, so why this node does not run it is no reason.
					d.TrimStuck.Why = fmt.Sprintf("node %s was refused, so its own alarm and log say why", floor.By)
				}
			}
			d.Decision = decisionOf(floor)
			d.FloorState = statelog.TrimFloorPublished
		}
		// THIS NODE'S OWN REFUSAL OF THE DOMAIN, from the readiness its
		// probe reads — so the not-ready state the guides send an operator
		// here to find is a line this report prints, naming the finding.
		health, healthErr := r.state.healthBy(ctx, running, looks[i], read)
		if healthErr != nil {
			// THE PROBE'S OWN ANSWER to a health nobody could read.
			d.NotReady = &statelog.DomainRefusal{
				Code:   string(statelog.UnreadRefusal(healthErr)),
				Detail: healthErr.Error(),
			}
		} else {
			d.NotReady = health.NotReady(now, d.Stream, !running.domain.ClaimsIdentity())
		}
		if said := running.runner.LostSaid(now); said != "" && d.NotReady != nil {
			// The alarm's words, so that the report names the way on as well.
			d.NotReady.Detail = said
		}
		d.WritesRefused = r.state.writesRefused(running)
		// THE EVICTIONS ARE NOT GATED ON A PUBLISHED FLOOR: they are applied
		// rows, and gating them on the duty having ticked would hide a
		// fleet's evictions while its duty has not run, exactly when
		// somebody is reading this.
		//
		// AN UNREAD LOG IS NAMED ON ITS OWN ROW: it contributes no
		// tombstone, so every node reads as not evicted there, the right
		// side for the COUNTED column and a guess for the EVICTED one.
		//
		// ITS TOMBSTONES ARE AGED ON ITS OWN CLOCK, as the trim ages them;
		// unread, no eviction there is effective ([statelog.DomainInputs.Clock]).
		if running.domain.ClaimsIdentity() {
			on := evicted[i]
			perLog = append(perLog, on.Tombstones)
			d.EvictionsUnreadable, d.EvictionsUntold = !on.Read, slices.Sorted(maps.Keys(on.Hides))
			d.Tombstones = on.Tombstones
			nodes.evicted.landed(name, on)
			d.Clock = looks[i].clock
		} else {
			d.CarriesNone = true
		}
		d.SnapshotSkip = r.skipFor(in.Register, running)
		// ONE CAUSE, ONE ALARM: a log another alarm names is left out of `apply_lag`,
		// a halted one, raised or held off, one that ends below this node's rows,
		// from its first reading, and one whose applier keeps failing. The worst of
		// the rest, because the reading describes one NODE: averaging would hide the
		// one log that is behind.
		refuses, judged := running.runner.Judged()
		if halt, halted := running.runner.Halted(now); halted {
			d.Stopped, judged = &halt, true
		} else if rewind, rewound := running.runner.Rewound(now); rewound {
			d.Rewound, judged = &rewind, rewind.Ahead
		}
		if failing, retrying := running.runner.Retrying(now); retrying && !judged {
			d.Stopped, judged = &failing, true
		}
		if !judged {
			applyLag = max(applyLag, applyLagOf(health,
				running.runner.Drain(), running.progress.frozenFor(now)))
			if healthErr != nil || !d.StreamReadable {
				asked.Misses(statelog.SourceLogStreams, false)
			}
		}
		r.remembered(&d, running, now)
		// THE HEARTBEAT'S OBSERVATION OF THIS LOG'S FLOOR, read back rather
		// than taken, because its age is an interval between observations —
		// one taken per poll would make it whatever the poll rate is.
		d.FloorUnknownFor, d.FloorUnknownCause = r.floors.unread(name, refuses == statelog.RefuseWrongStream)
		d.FeedDeadLetters = feedLetters[name]
		// AT THE CEILING THE STREAM READ ABOVE FOUND IT HOLDING: a log whose
		// census counts readers of its own and whose stream this pass could
		// not read is left uncounted rather than judged without them, where
		// a healthy git host's reads would read as the seats' over-reading.
		// The next pass that reads the stream judges it.
		if c, counted := census[name]; counted {
			if expected, sized := c.expectedAt(d.MaxBytes, d.StreamReadable, r.cfg.MinAge()); sized {
				d.LinearizableReads, d.LinearizableReadsExpected = c.reads, expected
			}
		}
		// THE SETTING OF THIS LOG'S CEILING, which its alarms name with the
		// command that changes it: each log is sized by its own.
		d.CeilingField = ceilingField(running.domain)
		// THE POINT THIS LOG'S TRIM COUNTS, under the operator's own
		// policy and for this log alone — not the newest of every owner,
		// and not the newest point whatever it covers. Under
		// `backup_floor: operator` the nodes' own nightly copies are fresh
		// while the trim waits on an acknowledgement, and each log is
		// acknowledged on its own: an alarm aging any one point stayed
		// green beside the logs that point left out.
		eachOwn := !running.domain.ClaimsIdentity()
		if newest, ok := r.newestCounted(backups, running.spec.Name, upTo[name], eachOwn); ok {
			d.BackupAt = newest.At.Shown()
			// AGED AS THE TRIM AGES IT, on the fleet's time: the alarm
			// never reads a copy younger than the term refuses it.
			//
			// ONE FROM BEFORE THE LOG WAS RE-ANCHORED HAS NO AGE: the trim refuses it
			// whatever its age, and a node the reanchor passed renews it for ever.
			if !eachOwn && newest.Streams[running.spec.Name].Generation < present[name] {
				d.BackupEarlier = true
			} else {
				d.BackupAge = statelog.Age(newest.At.Age(fleet))
			}
		}
		in.Domains = append(in.Domains, d)
	}
	in.Tombstones = fleetTombstones(perLog)

	in.Reading = r.reading(ctx, now, applyLag, asked.Unread, nodes)
	if backupsErr != nil {
		in.Reading.Misses(statelog.SourceBackups, false)
	}
	if slices.ContainsFunc(in.Domains, func(d statelog.DomainInputs) bool { return d.FloorState == statelog.TrimFloorUnreadable }) {
		in.Reading.Misses(statelog.SourceFloors, false)
	}
	if in.Replica.StoreUnmeasured != "" {
		in.Reading.Misses(statelog.SourceStoreFile, false)
	}
	r.unread.Date(&in.Reading)
	rep := statelog.NewReport(in)
	if r.alarms != nil {
		rep.Alarms = r.alarms.Hold(ctx, rep.Alarms, rep.Unjudged)
	}
	return rep
}

// LogGenerations is the generation each log that claims identity is at now, by stream, the
// highest there can be where this node can't tell. A log each data node re-anchors for
// itself is not among them: its generations are its nodes' own.
func (e *Engine) LogGenerations(ctx context.Context) map[string]uint32 {
	out := map[string]uint32{}
	for _, d := range registeredDomains() {
		if d.ClaimsIdentity() {
			out[d.Stream().Name] = statelog.MaxGeneration
		}
	}
	r := e.retention.Load()
	if r == nil || r.state == nil {
		return out
	}
	rows, unread, err := r.fleet.ReadablePositions(ctx)
	if err != nil {
		return out
	}
	held := r.state.running()
	_, upTo := r.presentGenerations(ctx, held, r.state.statsNow(), r.state.asRegister(rows, unread), readFloorsOf(ctx, r.fleet, registeredNames()))
	for _, running := range held {
		if running.domain.ClaimsIdentity() {
			out[running.spec.Name] = upTo[running.domain.Name()]
		}
	}
	return out
}

// askedAgain is what a report asks the logs after its look: which generation each is at ([retention.presentGenerations])
// and whom it evicted, both in held's order or by its domain.
//
// AT ONCE, and for as long as another look: a log that says how it stands can leave a read of its records unanswered,
// and the alarms and whoever asked for the report wait for this.
func (r *retention) askedAgain(ctx context.Context, held []*runningLog, looks []logLook, rows registerRows,
	floors publishedFloors) (present, upTo map[string]uint32, evicted []statelog.LogEvictions) {

	var both sync.WaitGroup
	both.Go(func() {
		asking, asked := context.WithTimeout(ctx, lookTerm)
		defer asked()
		present, upTo = r.presentGenerations(asking, held, statsSeen(held, looks), rows, floors)
	})
	logs := make([]heldLog, len(held))
	for i, running := range held {
		logs[i] = heldLog{domain: running.domain, running: running, unheard: looks[i].err}
	}
	evicted = evictionsOn(ctx, r.db, logs, nil)
	both.Wait()
	return present, upTo, evicted
}

// presentGenerations is the generation each log is at now: the fleet's, since a peer's
// reanchor can have passed this node, or this node's own where the fleet's is unread. upTo
// is the latest one a backup of it can be of: the same, and any where that is unread, since
// a copy skipped for a generation nobody could check would leave an older one standing.
func (r *retention) presentGenerations(ctx context.Context, held []*runningLog, stats statsOf,
	rows registerRows, floors publishedFloors) (present, upTo map[string]uint32) {

	own, unread := make(map[string]uint32, len(held)), map[string]bool{}
	for _, running := range held {
		// THE LAST ONE KNOWN where the rows can't say it, and then a later one can't be ruled out.
		at, _ := running.runner.ReachedOn()
		own[running.domain.Name()], unread[running.domain.Name()] = at.Generation, running.runner.Lost() != nil
	}
	if len(own) == 0 {
		return own, own
	}
	fleet := r.state.fleetGenerations(ctx, rows, floors, r.state.openLogs(), stats, own)
	present, upTo = make(map[string]uint32, len(own)), make(map[string]uint32, len(own))
	for name, generation := range own {
		present[name] = max(generation, fleet[name].newest)
		upTo[name] = present[name]
		if fleet[name].err != nil || unread[name] {
			upTo[name] = statelog.MaxGeneration
		}
	}
	return present, upTo
}

// remembered fills what this process's own memory holds of one log: its run of
// refused reads ([statelog.Reader.RefusedRun]), and the oldest record its applier
// retains and cannot decode, with how long it has been held, and the records it
// left out for what a reanchor gave up.
//
// THE RECORD'S MEASURED AGE, from the two facts the copy's judgement reads
// (what the applier holds NOW, the heartbeat's first sighting of it) through
// the one arithmetic both share ([statelog.DeferredSince.Age]), never the
// grace, which a rule past it would compare with itself. NOTHING HERE READS
// COORDINATION, so a blip neither clears an alarm nor hides one. EVERY log's,
// gating seats or not: each copy is judged alone ([stateLog.judgeCopy]).
func (r *retention) remembered(d *statelog.DomainInputs, running *runningLog,
	now time.Time) {

	if running.reader != nil {
		d.Refused = running.reader.RefusedRun(now)
	}

	d.LeftOut = running.runner.LeftOut()
	record, holding := running.runner.Deferred()
	if !holding {
		return
	}
	d.DeferredAge = running.progress.deferredSinceValue().Age(now)
	d.DeferredRecord = record.Told()
}

// fleetTombstones folds each identity-claiming log's own tombstones into the
// one answer per node the report's node block renders: a node is shown evicted
// only where EVERY such log holds its tombstone, as of the LATEST of them.
//
// The trim counts nodes per log, so a node evicted on one log and not yet on
// another is still counted, and pins, the other; shown from either alone it
// reads evicted while a log's applied term waits on it. The window runs from the
// LATEST tombstone (the node stops being counted only once the last has aged
// past it), taken WHOLE so the operator named made the eviction the fleet's. No
// identity-claiming domain at all is no tombstone.
func fleetTombstones(perLog [][]statelog.Tombstone) []statelog.Tombstone {
	if len(perLog) == 0 {
		return nil
	}
	latest := make(map[string]statelog.Tombstone, len(perLog[0]))
	held := make(map[string]int, len(perLog[0]))
	for _, tombs := range perLog {
		seen := make(map[string]bool, len(tombs))
		for _, t := range tombs {
			if seen[t.NodeID] {
				continue
			}
			seen[t.NodeID] = true
			held[t.NodeID]++
			if prev, ok := latest[t.NodeID]; !ok || t.At.After(prev.At) {
				latest[t.NodeID] = t
			}
		}
	}
	out := make([]statelog.Tombstone, 0, len(latest))
	for id, t := range latest {
		if held[id] == len(perLog) {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NodeID < out[j].NodeID })
	return out
}

// decisionOf turns a published floor back into the decision that wrote it.
//
// THE PUBLISHED ROW IS THE AUTHORITY, not a fresh evaluation: which term came
// lowest is one tick's conclusion, and a reader that recomputed it would give
// a second answer about the same event — the failure the alarm table is
// written against.
func decisionOf(floor coord.TrimFloor) statelog.TrimDecision {
	d := statelog.TrimDecision{To: floor.TrimTo, BlockedBy: statelog.TermName(floor.BlockedBy)}
	for _, t := range floor.Terms {
		term := statelog.Term{
			Name: statelog.TermName(t.Name), Seq: t.Seq,
			Known: t.Known, Absent: t.Absent, Detail: t.Detail,
		}
		if term.Name == d.BlockedBy {
			d.Detail = t.Detail
		}
		d.Terms = append(d.Terms, term)
	}
	return d
}

// skipFor is this node's own snapshot skip reason for one log — the estate's,
// since an artefact is a copy of the estate's file and covers every log — read
// back off the register it published rather than held in memory, so the
// answer is the same one every peer can see.
func (r *retention) skipFor(register []coord.NodePositions, running *runningLog) statelog.SkipReason {
	for _, row := range register {
		if row.NodeID != r.nodeID {
			continue
		}
		if _, runs := row.Domains[running.domain.Name()]; runs {
			return statelog.SkipReason(row.SnapshotSkip)
		}
	}
	return ""
}

// replica is what THIS node costs to replace.
func (r *retention) replica() statelog.ReplicaReport {
	out := statelog.ReplicaReport{
		RejoinWindowSeconds: r.cfg.RejoinWindow().Seconds(),
	}
	// THE REPLICATED ESTATE'S FILE, because replacing the node is adopting
	// it. Measured at its path whether or not it is open at this instant:
	// an adoption holding it closed is replacing it, and the file the node
	// would have to be given again is still the one at that name.
	if path := r.db.ReplicatedFile(); path != "" {
		size, err := fileBytes(path)
		if err != nil {
			out.StoreUnmeasured = err.Error()
			return out
		}
		out.StoreBytes = size
	}
	out.ProjectedJoinSeconds = statelog.ProjectJoinSeconds(out.StoreBytes)
	return out
}

// reading is this node's alarm inputs, MINUS the per-domain ones — the log's
// headroom, its ceiling against its window, a blocked trim and what it keeps,
// the age of the backup its trim counts, a record held past the deferral grace
// and an unreadable floor — which the report evaluates from the domain rows and
// [retention.Report]'s own per-domain inputs.
//
// A FIELD THIS NODE CANNOT MEASURE IS LEFT AT ITS ZERO VALUE, which every
// condition reads as "nothing to report" rather than as "at the floor" — see
// [statelog.Reading]. That is what lets a node with no recorder and no search
// backend evaluate the same table as one with both.
func (r *retention) reading(ctx context.Context, now time.Time,
	applyLag time.Duration, unread map[statelog.Source]statelog.Unread, nodes nodesRead) statelog.Reading {

	out := statelog.Reading{At: now, ApplyLag: applyLag, Unread: unread}
	// WHAT IS UP NOW, so an alarm that clears past its raise is judged against
	// the wider bound while it stands ([statelog.Reading.Up]).
	if r.alarms != nil {
		out.Up, _ = r.alarms.Standing()
	}
	// THE INBOUND GROUP'S UNHANDLED DELIVERIES, beside the feeds' dead
	// letters the domains' rows read (feeddeadletters.go): node-wide, since
	// the group is the fleet's one.
	out.InboundDeadLetters = r.feedLetters.readInbound(ctx, now, &out)
	if r.objects != nil {
		r.objects(now, &out)
	}
	if r.shortCopies != nil {
		r.shortCopies(now, &out)
	}
	if r.stoppedWrites != nil {
		r.stoppedWrites(&out)
	}
	if r.waiting != nil {
		r.waiting(now, &out)
	}
	if r.code != nil {
		r.code(ctx, now, &out)
	}
	if r.entries != nil {
		r.entries(ctx, now, &out)
	}
	if r.feeds != nil {
		r.feeds(now, &out)
	}
	if r.executors != nil {
		r.executors(ctx, now, &out)
	}
	r.refsReading(&out)
	// WHAT THIS NODE MEASURES OF ITSELF ALONE, read by the one implementation a
	// node without a state log reads too ([nodeMeasures]), over one window of
	// the recorder that [retention.observed] reads as well.
	measures := r.measures()
	window := measures.window()
	measures.read(ctx, &out, now, window)
	if r.issuer != nil {
		r.issuer(&out)
	}
	if r.keys != nil {
		r.keys(&out)
	}
	if r.emailDoor != nil {
		r.emailDoor(ctx, &out)
	}
	if r.email != nil {
		r.email(ctx, &out)
	}
	nodes.reading(now, &out)
	r.observed(&out, window)
	// HOW FAR THIS NODE'S CLOCK, AND THE BROKER MEMBER'S, STAND FROM THE
	// FLEET'S, as the position heartbeat last measured them — read back,
	// since the heartbeat is the loop that holds the register's instants and
	// decides how long a measure stands (clockskew.go).
	r.state.clockOf().skewReading(&out)
	return out
}

// measures is this node's own measures as [nodeMeasures] reads them.
func (r *retention) measures() nodeMeasures {
	return nodeMeasures{db: r.db, metrics: r.metrics, objectives: r.objectives, boxes: r.boxes,
		settings: r.settings, volumes: r.volumes}
}

// applyLagOf is how far behind one log is for the alarm table: by the request
// path's rule ([runningLog.Lag]), over the backlog health has just read at the
// applier's drain rate and how long its checkpoint has been frozen.
//
// NOT THAT PATH'S SAMPLE, which is a heartbeat old: taken at a boot before the
// first batch it divides the backlog by a rate nobody has measured, and would
// raise the alarm over a log drained seconds later. An unread backlog
// contributes nothing, and the frozen time still counts.
func applyLagOf(health statelog.Health, drain float64, frozen time.Duration) time.Duration {
	if health.Lag == nil {
		return frozen
	}
	return max(lagDurationOf(*health.Lag, 0, drain), frozen)
}

// observed fills the fields that come from this process's own recorder, read
// from window ([nodeMeasures.window]), but the pool's waits, which
// [nodeMeasures.read] fills.
//
// GUARDED ON THE RECORDER because a nil one is a legal deployment: an embedded
// engine and every test run without one, and every condition here reads a zero
// as "nothing to report". A nil window is a node with no recorder.
func (r *retention) observed(out *statelog.Reading, window []metrics.Snapshot) {
	if window == nil {
		return
	}
	// EVERY READING HERE IS WINDOWED, and none may come from
	// [metrics.Recorder.Read]'s cumulative series.
	//
	// The alarms below apply a threshold, and a threshold against a counter
	// that only grows LATCHES: `search_scoped` fires on a fraction being above
	// zero, so one scoped search after boot lights it for the life of the
	// process and it can never go out; `search_slow` and `barrier_slow` take a
	// maximum, so one slow observation ever is permanent. `crewlet retention
	// status` derives its exit code from these, so a cron watching it then
	// fires for ever too. That is what [metrics.Window] was written for, and
	// reading Read() here is what left it with no caller at all.

	// THE ANSWER COUNTERS FIRST, because `search_scoped` is a FRACTION of
	// them and a fraction needs its denominator before its numerator means
	// anything.
	var answers, scoped uint64
	for _, snapshot := range window {
		if snapshot.Name != metrics.TrackerSearchAnswers {
			continue
		}
		answers += snapshot.Total
		if snapshot.Attrs["coverage"] == "scoped" {
			scoped += snapshot.Total
		}
	}
	if answers > 0 {
		out.SearchScopedFraction = float64(scoped) / float64(answers)
	}

	// AND THE FLEET'S HISTORY READS, the same fraction over a different
	// counter: every question counts, because a partial turn and a partial
	// event page are the same missing node.
	var reads, partial uint64
	for _, snapshot := range window {
		if snapshot.Name != metrics.HistoryAnswers {
			continue
		}
		reads += snapshot.Total
		if snapshot.Attrs["coverage"] == historyPartial {
			partial += snapshot.Total
		}
	}
	if reads > 0 {
		out.HistoryPartialFraction = float64(partial) / float64(reads)
	}
	// AND THE BUDGET THOSE READS WAITED ON, which the alarm's sentence names.
	// Read off the fan-out's own constant rather than restated: statelog
	// cannot import the layer above it, so the reading is where the one
	// number crosses, and a second copy of it in the alarm text would drift
	// the day somebody re-tuned the fan-out.
	out.HistoryReadBudget = eventfan.FleetReadBudget

	for _, snapshot := range window {
		switch snapshot.Name {
		case metrics.StatelogBarrierDuration:
			out.BarrierP95 = max(out.BarrierP95, p95Duration(snapshot))
		case metrics.TrackerSearchScanDuration:
			// The worst `rung`, as the worst file is for the pool.
			out.SearchP95 = max(out.SearchP95, p95Duration(snapshot))
		case metrics.StatelogRecordsGated:
			out.RecordsGated += int(snapshot.Total)
		case metrics.StatelogRecordsMalformed:
			out.RecordsMalformed += int(snapshot.Total)
		case metrics.TrackerFeedUnreadable:
			out.FeedUnreadable += int(snapshot.Total)
		}
	}
}

// logCensus is one log's census half: the barrier records it received over
// the window, and the census it was sized for — its seats' and the engine's
// own terms, and the term of the readers its own sizing declares beside them
// ([clientBarriers]), nil for a log that declares none.
type logCensus struct {
	reads   int
	census  statelog.Census
	clients clientTerm
}

// expectedAt is the census the log was sized for at the byte ceiling its
// stream holds (read: whether the report's stream read found it), and false
// for a log whose census counts readers of its own on a pass that could not
// read that ceiling ([retention.census]). The ceiling is the one the broker
// enforces, never the Tier A figure this node would CREATE the stream with
// ([stateLog.specOf]), which an existing stream ignores: a raised
// `stream.code_log_max_bytes` would grow the census and silence the alarm, a
// change for the whole fleet would leave it stale, and unset it is each node's
// own disk-derived figure, so two nodes would judge one log apart.
func (c logCensus) expectedAt(holds uint64, read bool, minAge time.Duration) (int, bool) {
	census := c.census
	if c.clients != nil {
		if !read {
			return 0, false
		}
		census.Clients = c.clients(int64(holds), minAge)
	}
	return census.Expected(), true
}

// census is each log's census half, keyed by domain: the barrier records
// received over the window and the census it was sized for, evaluated PER LOG
// ([statelog.DomainInputs.LinearizableReads]). Nil without a recorder.
// The rate is the LOG'S, read where applied: every data node applies every
// record and one without `data` applies none, so this applier's count is the
// fleet's; summing the barriers THIS NODE appended is only its share. The census
// is declared, not configured (a settable one would silence the alarm instead of
// resizing): per domain ([registration.Reads]) scaled by seats, plus the engine's
// periodic reads and the log's declared readers ([statelog.Census],
// [clientBarriers]). WINDOWED like every [retention.observed] input: a count
// since start only grows, and a threshold against it latches.
func (r *retention) census(running []*runningLog) map[string]logCensus {
	if r.metrics == nil {
		return nil
	}
	received := map[string]int{}
	for _, snapshot := range r.metrics.ReadWindow() {
		if snapshot.Name == metrics.StatelogBarriersApplied {
			received[snapshot.Attrs["stream"]] += int(snapshot.Total)
		}
	}
	seats := 0
	if r.seats != nil {
		seats = r.seats()
	}
	background := func(string) int { return 0 }
	if r.background != nil {
		background = r.background
	}
	out := make(map[string]logCensus, len(running))
	for _, l := range running {
		reads, declared := readModel(l.domain)
		if !declared {
			// A LOG NO READ APPENDS TO has no census to drift from: its
			// domain has no read index, so nothing it receives is a
			// linearizable read.
			continue
		}
		name := l.domain.Name()
		out[name] = logCensus{
			reads: received[l.spec.Name],
			census: statelog.Census{
				Reads:      reads,
				Seats:      seats,
				Background: background(name),
			},
			clients: clientBarriers(name),
		}
	}
	return out
}

// p95Duration reads a histogram's 95th percentile back as the duration its
// unit says it is.
//
// THE PERCENTILE IS FIXED HERE rather than an argument, because every budget
// the reading is held to — the barrier's, the pool wait's and each scan path's
// — is stated at p95, and a percentile each caller spelled for itself is one a
// caller could spell differently from the budget it is compared with.
func p95Duration(s metrics.Snapshot) time.Duration {
	return time.Duration(s.Quantile(0.95) * float64(time.Millisecond))
}
