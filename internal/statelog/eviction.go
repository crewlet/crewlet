package statelog

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
)

// EvictionFenceWindow is how long an evicted node stays COUNTED after its
// tombstone lands.
//
// Two-phase because dropping a node from the counted set lets the trim pass
// its position, after which its writes are records every applier drops, while
// it may still believe it holds everything. The window is how long the fleet
// waits for it to notice: FOUR HEARTBEATS, the engine's usual derivation for a
// cached coordination fact (a node three beats late is still healthy).
//
// A CONVENIENCE, not the safety property: a node three beats late reads its
// tombstone just as the trim may pass it. Safety is the applier's eviction
// gate, which drops its records by log order alone; a wider window adds none.
const EvictionFenceWindow = 4 * coord.ReconcileInterval

// Tombstone is an operator's eviction of a node from a log, as the counted set
// and the report read it.
type Tombstone struct {
	// NodeID is who was evicted.
	NodeID string

	// At is the broker's instant for the eviction record, floored to the
	// microsecond as the log stores it: judged on that log's clock alone.
	At time.Time

	// By is the operator who ran it, which is what a refusal names.
	By string

	// Generation is the domain's generation at the time. One from a
	// previous generation is UNKNOWN rather than old, as for every
	// position-bearing term.
	Generation uint32
}

// EvictionRow is one node's standing on ONE identity-claiming domain's log, as
// that domain's applied rows hold it, written by its own eviction record.
//
// Each domain answers for its own log: an eviction is keyed on a position in
// that log's sequence space and applied identically on every data node, which
// lets the applier's eviction gate hold without coordination. The trim stops
// counting a node on a log once its tombstone THERE is older than the fence
// window; read from another domain's table, the answer is about another number
// space and the node is counted for ever.
type EvictionRow struct {
	// NodeID is who was evicted.
	NodeID string

	// At is the broker's own instant for the eviction record (what the
	// fence window is measured from, identical on every node), and By the
	// operator who ran it.
	At time.Time
	By string

	// From is the COMPOSED position the eviction takes effect above, and
	// Readmitted the one a readmission takes effect at. A readmission is
	// an inverse commit rather than a delete, so a node that has been
	// taken back still has a row, and Back says so.
	From       uint64
	Readmitted uint64
	Back       bool
}

// Presence is a node the fleet says is there, reported position or not: a
// data node holding a live presence lease, which the eviction gate refuses to
// evict and every log's counted set counts.
//
// A LIVE DATA NODE COUNTS FOR EVERY LOG: every data node runs every domain,
// so one with no position for a log has not yet written its row, never
// declined the log.
type Presence struct {
	NodeID string
}

// CountedSet is who the trim counts on ONE LOG: the positions register's rows
// naming the log, UNION every live data node, MINUS any eviction tombstone
// past [EvictionFenceWindow] on that log's clock ([coord.LogReading.Passed]); an
// unread clock uncounts nobody.
//
// Register keys never expire, so an offline node pins the floor. A live data
// node with no row counts at ZERO until its row lands; only DATA nodes, since
// one without `data` applies no log. A booting node is not live until after
// its first row (package doc, "Who may write a log: every writer is counted,
// but for its own boot"); an adopter is kept by its own hold
// ([AdoptDeps.Hold]). A tombstone unpins only after the window: a node that
// has not noticed is still writing.
func CountedSet(log coord.LogReading, reported []NodePosition,
	live []Presence, tombs []Tombstone) []NodePosition {

	gone := map[string]bool{}
	for _, tomb := range tombs {
		if log.Passed(tomb.At, EvictionFenceWindow) {
			gone[tomb.NodeID] = true
		}
	}
	return CountedLess(reported, live, gone)
}

// CountedLess is [CountedSet] with the nodes to leave out given: the counted set of a
// log that carries no evictions, given [EvictedFromAll].
func CountedLess(reported []NodePosition, live []Presence, gone map[string]bool) []NodePosition {
	byID := make(map[string]NodePosition, len(reported)+len(live))
	for _, n := range reported {
		byID[n.NodeID] = n
	}
	for _, p := range live {
		if _, known := byID[p.NodeID]; !known {
			// At zero: it applies every log and nothing says where it
			// stands yet, so absent would let the trim pass what it has
			// still to apply.
			byID[p.NodeID] = NodePosition{NodeID: p.NodeID}
		}
	}
	for id := range gone {
		delete(byID, id)
	}
	out := make([]NodePosition, 0, len(byID))
	for _, n := range byID {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NodeID < out[j].NodeID })
	return out
}

// LogEvictions is one log's evictions as one node applied them, whether it could read
// them at all, and the log's clock, which ages them.
type LogEvictions struct {
	Tombstones []Tombstone
	Read       bool
	Clock      coord.LogReading
}

// EvictedFromAll is every node evicted from EVERY one of logs, past
// [EvictionFenceWindow] on each log's own clock. Given each log that carries evictions,
// it is whom the logs that carry none stop counting: a node one log still counts may
// come back with what only it holds, and one evicted everywhere would otherwise hold
// their trims for good. An unread log or clock says nothing of anybody.
func EvictedFromAll(logs []LogEvictions) map[string]bool {
	past := map[string]int{}
	for _, l := range logs {
		if !l.Read {
			return nil
		}
		seen := map[string]bool{}
		for _, tomb := range l.Tombstones {
			if l.Clock.Passed(tomb.At, EvictionFenceWindow) && !seen[tomb.NodeID] {
				seen[tomb.NodeID] = true
				past[tomb.NodeID]++
			}
		}
	}
	gone := map[string]bool{}
	for id, n := range past {
		if n == len(logs) {
			gone[id] = true
		}
	}
	return gone
}

// LogReaders is what each node of a log's counted set says it reads there: the
// names its record holds, or nil for a node that has not said.
type LogReaders map[string][]string

// Readers is what every node of a counted set says it reads on its log, off the
// log's own records: what a writer asks before it publishes a field an older
// build would drop, defer or stop on.
//
// Deliberately the trim's counted set: a live node with no row still applies
// the log, and an offline, unevicted node on an old build applies it on return
// and would stop on such a record, so it holds the writer back as it holds the
// trim, and an eviction releases both. A record of a node the log does not
// count says nothing about it.
func Readers(counted []NodePosition, said []coord.RecordReads) LogReaders {
	out := make(LogReaders, len(counted))
	for _, n := range counted {
		out[n.NodeID] = nil
	}
	for _, r := range said {
		if _, counts := out[r.NodeID]; counts {
			out[r.NodeID] = r.Fields
		}
	}
	return out
}

// Short is the first node, in node order, that has said what it reads and does
// not read every field of needs, with the ones it lacks: a definite no.
func (r LogReaders) Short(needs ...string) (node string, lacks []string, short bool) {
	for _, node := range slices.Sorted(maps.Keys(r)) {
		reads := r[node]
		if reads == nil {
			continue
		}
		for _, name := range needs {
			if !slices.Contains(reads, name) {
				lacks = append(lacks, name)
			}
		}
		if len(lacks) > 0 {
			return node, lacks, true
		}
	}
	return "", nil, false
}

// Unsaid is the first node, in node order, that has not said what it reads: an
// unknown, which holds a writer as [LogReaders.Short] does.
func (r LogReaders) Unsaid() (node string, unsaid bool) {
	for _, node := range slices.Sorted(maps.Keys(r)) {
		if r[node] == nil {
			return node, true
		}
	}
	return "", false
}

// Read reports whether every node has said it reads every field of needs. No
// node at all is not an answer.
func (r LogReaders) Read(needs ...string) bool {
	_, _, short := r.Short(needs...)
	_, unsaid := r.Unsaid()
	return len(r) > 0 && !short && !unsaid
}

// EvictionRefusal reports why an eviction was not permitted.
type EvictionRefusal struct {
	NodeID string
	Detail string
}

func (e *EvictionRefusal) Error() string { return "statelog: " + e.Tell() }

// Tell is the refusal as the operator who asked reads it ([Told]).
func (e *EvictionRefusal) Tell() string {
	if e.NodeID == "" {
		return e.Detail
	}
	return fmt.Sprintf("%s may not be evicted: %s", e.NodeID, e.Detail)
}

// NodeSeen is how the fleet still sees a node somebody would evict. Its zero
// value is a node nothing says is there.
type NodeSeen struct {
	// Live is that it holds a presence lease, so it takes work.
	Live bool

	// Away is what it does where it takes none and still runs or comes back
	// (the record of the nodes away), as a sentence says it of a node: "is
	// drained".
	Away string
}

// There reports whether the node still runs or comes back, as far as the fleet knows.
func (s NodeSeen) There() bool { return s.Live || s.Away != "" }

// PermitEviction decides whether a node may be evicted at all.
//
// A NODE THAT IS STILL THERE REFUSES unless forced: it pins nothing its own
// progress will not release, while an eviction drops its writes on every
// applier and takes its copy of each log out of service. The refusal stops a
// mistyped id taking a healthy machine out; force is for what the fleet cannot
// see (wedged but still renewing). The fleet's data rests on neither: the
// eviction gate and the node's own fence, read from its applied rows, hold.
//
// ASKED ONCE PER GESTURE, by the engine's node gate before any log is
// written: judged per log, it could answer two ways about one node.
func PermitEviction(nodeID string, seen NodeSeen, force bool) error {
	switch {
	case nodeID == "":
		return &EvictionRefusal{Detail: "no node was named"}
	case force || !seen.There():
		return nil
	}
	why := "it holds a live presence lease, so it's still reaching coordination and almost certainly running"
	if seen.Away != "" {
		why = "it " + seen.Away + ", and a node that is only away still runs or comes back"
	}
	return &EvictionRefusal{NodeID: nodeID, Detail: why + ". An eviction drops every record it " +
		"writes on every node and takes its copy of every log it is evicted from out of " +
		"service, which is the gesture for a node that isn't coming back"}
}

// Remedy is what the operator does about an eviction refusal: wait until the
// node is gone, or force the eviction. Worded in no surface's vocabulary
// ([GateAction]): each surface renders [GateForce] its own way.
func (e *EvictionRefusal) Remedy() GateRemedy {
	if e.NodeID == "" {
		return GateRemedy{Detail: "name the node to evict"}
	}
	return GateRemedy{
		Actions: []GateAction{GateWait, GateForce},
		Detail: fmt.Sprintf("stop %s if it still runs, and run the eviction again once the "+
			"retention report shows it stopped, or neither live nor away; or, if it won't "+
			"stop or isn't coming back, force the eviction", e.NodeID),
	}
}

// ReadmissionBound is one identity-claiming domain's bound, as the node asked
// to write a readmission reads it: the two witnesses the write fence takes the
// higher of (package doc, "THE FLOOR THEOREM"). Judged against either alone, a
// readmission would clear a node that fence refuses.
type ReadmissionBound struct {
	// Domain names the log, as the positions register keys it.
	Domain string

	// Generation is the generation the asking node runs this log at, and
	// the one Floor was read at: a published floor at a LOWER generation
	// names a dead number space and reads as zero, which First then
	// covers.
	Generation uint32

	// Floor is the fleet's published [coord.TrimFloor.Floor] and First the
	// log's own first surviving sequence.
	Floor uint64
	First uint64

	// StreamCreatedAt is the creation instant of the log's stream: a position counted on
	// one it had before names nothing here, at whatever generation.
	StreamCreatedAt time.Time
}

// Held is the higher of the two: every record below it may already be gone
// from the log, so a node has to have applied every record up to the one just
// before it — [Replayable]'s boundary.
func (b ReadmissionBound) Held() uint64 { return max(b.Floor, b.First) }

// ReadmissionRefusal reports why an evicted node may not be taken back yet. It
// carries every number the inequality turns on: how far behind the node is
// decides whether the operator waits for its applier or finds out why it has
// not adopted a snapshot.
type ReadmissionRefusal struct {
	// NodeID is who was refused and Domain the first log, in the register's
	// own order, that refused it.
	NodeID string
	Domain string

	// Published reports whether the node has a row in the positions
	// register at all. One that has never published is judged as holding
	// nothing — the reading [CountedSet] gives a node with a live lease and
	// no row — and the refusal says so rather than printing a zero that
	// reads as a position it reported.
	Published bool

	// Generation and Seq are the node's own last published position in
	// Domain, and ReportedAt the heartbeat that carried it. Zero when
	// Published is false.
	Generation uint32
	Seq        uint64
	ReportedAt time.Time

	// OtherStream is whether that position was counted on a stream the log had before
	// it was built again.
	OtherStream bool

	// Bound is the domain as the asking node read it.
	Bound ReadmissionBound
}

func (e *ReadmissionRefusal) Error() string { return "statelog: " + e.Tell() }

// Tell is the refusal as the operator who asked reads it ([Told]), every number
// it turns on included, since the inequality is the reason.
func (e *ReadmissionRefusal) Tell() string {
	gone := fmt.Sprintf("records below %d may already be gone from the %s log "+
		"(published floor %d, first surviving sequence %d)",
		e.Bound.Held(), e.Domain, e.Bound.Floor, e.Bound.First)
	// The heartbeat's instant, since the position is a heartbeat old at
	// best: a node that just adopted a snapshot is refused on its old row.
	reported := ""
	if !e.ReportedAt.IsZero() {
		reported = " (reported " + e.ReportedAt.UTC().Format(time.RFC3339) + ")"
	}
	switch {
	case !e.Published:
		return fmt.Sprintf("%s may not be readmitted: it has never "+
			"published a position, so as far as the fleet knows it holds "+
			"nothing, and %s", e.NodeID, gone)
	case e.OtherStream:
		return fmt.Sprintf("%s may not be readmitted: its last position "+
			"in %s%s is %d at generation %d of a stream that was deleted, and the log was "+
			"built again since, so nothing it holds can be compared with anything the log has",
			e.NodeID, e.Domain, reported, e.Seq, e.Generation)
	case e.Generation < e.Bound.Generation:
		return fmt.Sprintf("%s may not be readmitted: its last position "+
			"in %s%s is %d at generation %d and the log is at generation %d, a "+
			"sequence space that no longer exists, so nothing it holds can be "+
			"compared with anything the log still has",
			e.NodeID, e.Domain, reported, e.Seq, e.Generation, e.Bound.Generation)
	}
	return fmt.Sprintf("%s may not be readmitted: its last position in "+
		"%s%s is %d and %s. It has to catch up before the fleet counts it again",
		e.NodeID, e.Domain, reported, e.Seq, gone)
}

// Forceable is whether the operator can go past it: the node's rows are of a generation that the log left, or of the log
// that was deleted. ITS READMISSION IS THEN PART OF ITS REPAIR where it was evicted before the others went on: an evicted
// node re-anchors nothing, so what its rows alone hold could never go on. Nothing makes up for records that a trim took.
func (e *ReadmissionRefusal) Forceable() bool {
	return e.Published && (e.OtherStream || e.Generation < e.Bound.Generation)
}

// Remedy is what the operator does about it. A node below the floor repairs
// itself (replaying what the log holds, adopting a peer's snapshot where it
// does not), and a readmission follows that repair rather than standing in for
// it, so nothing forces that one.
func (e *ReadmissionRefusal) Remedy() GateRemedy {
	if e.Forceable() {
		return GateRemedy{
			Actions: []GateAction{GateWait, GateForce},
			Detail: fmt.Sprintf("start %[1]s if it isn't running, let it take the snapshot of a node that is at the "+
				"log's current generation, and readmit it then; that gives up what only its own rows hold. To keep that, "+
				"force the readmission, which changes no node's rows, and re-anchor the log on %[1]s: its answer names what "+
				"that gives up, if anything. Until %[1]s has done either, the log isn't trimmed", e.NodeID),
		}
	}
	return GateRemedy{
		Actions: []GateAction{GateWait},
		Detail: fmt.Sprintf("start %s if it isn't running: it catches up on its "+
			"own, replaying what the log still holds and adopting a peer's snapshot "+
			"where it doesn't (the retention report's snapshots say whether any "+
			"peer can donate one). Readmit it once it has applied every record up to "+
			"the one just before the higher of the floor and the first surviving "+
			"sequence this refusal names: its position on that log in the retention "+
			"report at that bound minus one or above, at the log's current "+
			"generation", e.NodeID),
	}
}

// ReanchorNotApplied is a readmission this node can't judge on one log: the
// node reports its position there at a later generation than this node runs
// the log at, so the fleet has re-anchored it and this node hasn't applied
// that yet. A position in a generation this node doesn't hold compares to
// nothing it has. It is a CONDITION ([ErrUnavailable]): it clears when this
// node applies the re-anchor, and a node that already has judges it now, so
// the remedy is to ask again or to ask another node.
type ReanchorNotApplied struct {
	Node   string
	Domain string
	// Reported is the generation the node's position is at, and Runs the
	// one this node runs the log at.
	Reported, Runs uint32
}

func (e *ReanchorNotApplied) Error() string {
	return fmt.Sprintf("statelog: %s reports its %s position at generation %d and "+
		"this node runs that log at generation %d: the fleet has re-anchored it "+
		"and this node hasn't applied that yet", e.Node, e.Domain, e.Reported, e.Runs)
}

// Unwrap is the condition it is: one a wait, or another node, clears.
func (e *ReanchorNotApplied) Unwrap() error { return ErrUnavailable }

// PermitReadmission decides whether an evicted node may be counted again. A readmission makes its position a term of the applied
// minimum, so a node the floor has passed is refused until it has replayed or adopted a snapshot: its position would drag the trim
// down, an offline one restoring the pin its eviction lifted. Guidance, not the fence, so stale inputs need no lock: its own fence
// (floor theorem clause (ii)), its readiness ([FloorReplaying], [FloorBelow]) and the trim already hold a node below the floor safe.
//
// Every bound is judged, in the register's order: one snapshot holds every log. A domain the node's row omits is skipped, a node
// with no row judged at zero ([CountedSet]'s rules). A row at a HIGHER generation than this node runs is a re-anchor not yet applied
// here: [ErrUnavailable], not a refusal.
//
// FORCE GOES PAST WHAT IS [ReadmissionRefusal.Forceable] and is answered with what it went past. A refusal that is, is told only
// where no other log refuses for good or can't be judged: it names a way that would be refused there.
func PermitReadmission(nodeID string, register []coord.NodePositions,
	bounds []ReadmissionBound, force bool) (past []*ReadmissionRefusal, err error) {

	if nodeID == "" {
		return nil, fmt.Errorf("statelog: a readmission names no node")
	}
	var row *coord.NodePositions
	for i := range register {
		if register[i].NodeID == nodeID {
			row = &register[i]
			break
		}
	}
	for _, b := range bounds {
		refusal := &ReadmissionRefusal{NodeID: nodeID, Domain: b.Domain, Bound: b}
		if row == nil {
			if !Replayable(0, b.Held()) {
				return nil, refusal
			}
			continue
		}
		at, runs := row.Domains[b.Domain]
		if !runs {
			continue
		}
		refusal.Published = true
		refusal.Generation, refusal.Seq, refusal.ReportedAt = at.Generation, at.Seq, row.At
		refusal.OtherStream = IdentityOf(at.StreamCreatedAt, b.StreamCreatedAt, true) == StreamRecreated
		switch {
		case refusal.Forceable():
			past = append(past, refusal)
		case at.Generation > b.Generation:
			return nil, &ReanchorNotApplied{Node: nodeID, Domain: b.Domain,
				Reported: at.Generation, Runs: b.Generation}
		case !Replayable(at.Seq, b.Held()):
			return nil, refusal
		}
	}
	if len(past) > 0 && !force {
		return nil, past[0]
	}
	return past, nil
}

// HoldsAll reports whether the node of row has everything of b's log: its rows have it, or it can still read the rest
// from the log. One of which neither is so needs a snapshot of another node's rows, which is only to be had while a
// node with everything runs.
//
// AS A READMISSION IS JUDGED ([PermitReadmission]), but that a node has nothing of a log that its row doesn't name, and
// that one whose rows are another history than the log's has no part of it to give, nor has one that had read more than
// its rows and the log hold: it serves nothing of the log until somebody answers it ([LostRead]). An error is a position
// that this node can't compare ([ReanchorNotApplied]).
func HoldsAll(row coord.NodePositions, b ReadmissionBound) (bool, error) {
	at, runs := row.Domains[b.Domain]
	if !runs || at.LogDiverged || mayAsk(at) {
		return !runs && Replayable(0, b.Held()), nil
	}
	_, err := PermitReadmission(row.NodeID, []coord.NodePositions{row}, []ReadmissionBound{b}, false)
	if _, lacks := errors.AsType[*ReadmissionRefusal](err); lacks {
		return false, nil
	}
	return err == nil, err
}

// mayAsk is whether the node of at asks what became of more that it had read of the log. One whose row doesn't say, as
// before the node has judged it, may ask where it had read further than its rows reach.
func mayAsk(at coord.DomainPosition) bool {
	if at.Asks != nil {
		return *at.Asks
	}
	stood, rows := at.Stood, at.Judged()
	return stood.Seq > 0 && (!SameRecord(stood.StreamCreatedAt, rows.StreamCreatedAt) || stood.Generation > rows.Generation ||
		stood.Generation == rows.Generation && stood.Seq > rows.Seq)
}

// GateStanding is a node gate's [Request.Standing]: whether the record a
// retried operation landed at the held position still decides the node's
// standing, per its [EvictionRow] in the same snapshot (found false if none).
//
// A ledger hit says a record landed, not that it is in force, so a retried
// eviction after a readmission must not answer "applied". An eviction stands
// while the row's eviction is this record and no readmission follows; a
// readmission while the row's readmission is this record and no eviction
// follows. Later is [ReasonSuperseded]; a row contradicting its ledger is an
// error. A retry whose applier lacks the first record is not judged here
// ([Snap.Held]): the broker refuses its append, so no second record. An op
// swept past [OpsRetention] falls to [Publisher.vouches] and answers `unknown`.
func GateStanding(opID, nodeID string, readmit bool, held Position,
	row EvictionRow, found bool) error {

	landed := uint64(held.Packed())
	superseded := func(what string, at uint64) error {
		return &Unavailable{
			Reason: ReasonSuperseded,
			Detail: fmt.Sprintf("operation %q's record for %s landed at %s and %s "+
				"at composed position %d has superseded it, so retrying it is not "+
				"a new gesture. Start one, under a fresh operation id, if %s "+
				"should change again", opID, nodeID, held, what, at, nodeID),
			Position: held,
			OpID:     opID,
		}
	}
	inconsistent := func(detail string) error {
		return fmt.Errorf("statelog: operation %q's record for %s landed at %s and "+
			"%s. The row and the ledger were written by the same apply, so this "+
			"estate is not one a retry can be judged against", opID, nodeID,
			held, detail)
	}
	if !readmit {
		switch {
		case !found:
			return inconsistent("no eviction row holds " + nodeID)
		case row.From > landed:
			return superseded("a later eviction", row.From)
		case row.From < landed:
			return inconsistent(fmt.Sprintf(
				"the node's eviction row is at the earlier composed position %d", row.From))
		case row.Back:
			return superseded("a readmission", row.Readmitted)
		}
		return nil
	}
	switch {
	case !found:
		// A readmission of a node this log never evicted changed no row,
		// and the node is counted, which is what it asked for.
		return nil
	case row.Back && row.Readmitted == landed:
		return nil
	case row.Readmitted > landed:
		return superseded("a later readmission", row.Readmitted)
	case row.From > landed:
		return superseded("a later eviction", row.From)
	}
	return inconsistent(fmt.Sprintf("the node's row is evicted at composed "+
		"position %d and readmitted at %d", row.From, row.Readmitted))
}
