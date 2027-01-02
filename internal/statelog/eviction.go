package statelog

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/words"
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

	// Hides is why nobody can tell where a node stands there, by node. SUCH A NODE HAS NO TOMBSTONE, and that says nothing of it:
	// it counts on, and whoever asks whether it is back has no answer yet.
	Hides map[string]Hides

	// Hidden is that for every node, and then Read is false.
	Hidden Hides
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

	// Openings is the generations the asking node's rows stand after ([Openings]): whether a node a generation back
	// stands in one of this log's history or in one that it left.
	Openings []Opening

	// Lost is whether a later generation than Generation is one that a restore took from the log ([ReadmissionBound.StandsAt]).
	Lost bool

	// Asks is the asking node. Counting is the generation of each node that isn't evicted, this one's too, and Hidden the
	// ones whose row can't be read ([ReadmissionBound.Counts]).
	Asks     string
	Counting map[string]uint32
	Hidden   []string

	// at is the generation of the asking node's rows, and openers who opened each one that applies.
	at      uint32
	openers map[uint32]OpenedBy
}

// TrimSaid is what the trim's row says of a log that begins at First, asked with it.
type TrimSaid struct {
	First      uint64
	Told       bool // there is a row, about this stream
	Generation uint32
}

// StandsAt sets the generation that stands open on b's log, for a node whose rows are at generation at of it, 0 for those of a
// deleted one: that, or a later one that openers, all that the log holds, has the record of, but for the dropped, which apply
// nowhere. AND WHETHER A LATER ONE THAT A NODE REPORTS IS LOST: the log holds no record of it and no trim took one, since the
// trimmer would have stood there or further. That node's row has to be read BEFORE the log, or it can report a reanchor written in
// between. So with at itself, whose own record a restore may have taken: the others go by what the log holds.
func (b *ReadmissionBound) StandsAt(at uint32, openers map[uint32]OpenedBy, dropped []uint32, trim TrimSaid) {
	told := trim.Told || trim.First <= 1
	b.at, b.openers = at, map[uint32]OpenedBy{}
	if _, held := openers[at]; !held && at > 0 && told && trim.Generation < at {
		at = trim.Generation // the last that somebody is known to have stood in
	}
	for gen := range openers {
		if !slices.Contains(dropped, gen) {
			at, b.openers[gen] = max(at, gen), openers[gen]
		}
	}
	b.Generation = at
	b.Lost = told && trim.Generation <= at && !slices.ContainsFunc(dropped, func(gen uint32) bool { return gen > at })
}

// Counts has b say who counts on its log and in which generation, as asks knows it: by its own rows, by who opened each generation
// and by the register. A row may be a heartbeat old and nothing but a restore takes one away: who went on in that beat, or is in
// neither the restored register nor a record that a trim left, isn't known. ONLY WHERE THE LOG WENT PAST A GENERATION, or lost one
// that somebody reports, does anybody's readmission turn on it, so evicted, which says who of nodes is, is asked there alone.
// After [ReadmissionBound.StandsAt] and b.Openings.
func (b *ReadmissionBound) Counts(asks string, register []coord.NodePositions, unread []string,
	evicted func(nodes []string) (map[string]bool, error)) error {

	reports := func(row coord.NodePositions) (at uint32, runs bool) {
		on, runs := row.Domains[b.Domain]
		on = on.LastPlace()
		return on.Generation, runs && IdentityOf(on.StreamCreatedAt, b.StreamCreatedAt, true) != StreamRecreated
	}
	ahead := func(row coord.NodePositions) bool { at, runs := reports(row); return runs && at > b.Generation }
	if !slices.ContainsFunc(b.Openings, func(o Opening) bool { return o.Generation > o.From+1 }) &&
		(!b.Lost || !slices.ContainsFunc(register, ahead)) {
		return nil
	}
	stands := map[string]uint32{asks: b.at}
	for gen, by := range b.openers {
		stands[by.Node] = max(stands[by.Node], gen)
	}
	for _, row := range register {
		if at, runs := reports(row); runs {
			stands[row.NodeID] = max(stands[row.NodeID], at)
		}
	}
	out, err := evicted(slices.Concat(slices.Sorted(maps.Keys(stands)), unread))
	if err != nil {
		return err
	}
	maps.DeleteFunc(stands, func(node string, _ uint32) bool { return out[node] })
	b.Asks, b.Counting = asks, stands
	b.Hidden = slices.DeleteFunc(slices.Clone(unread), func(node string) bool { return out[node] })
	return nil
}

// stoodAt is what b's openings say of generation gen: that a later one was opened over rows that never stood in it
// (left), or nothing, where they don't reach that far back (known).
func (b ReadmissionBound) stoodAt(gen uint32) (left, known bool) {
	for _, o := range b.Openings {
		if gen > o.From && gen < o.Generation {
			return true, true
		}
		known = known || !o.Left && (gen == o.From || gen == o.Generation)
	}
	return false, known
}

// openedLast is the newest generation of b's log that node opened, of those that apply, and false where it opened none.
func (b ReadmissionBound) openedLast(node string) (gen uint32, by OpenedBy, opened bool) {
	for at, from := range b.openers {
		if from.Node == node && (!opened || at > gen) {
			gen, by, opened = at, from, true
		}
	}
	return gen, by, opened
}

// wentPast is whether a node that was seen in generation seen of the log built at live went there after what its row says: generation
// at of the log built at on, and that it had read to stood. IT STANDS AT THE FURTHER OF BOTH, for a reanchor ([openedLines.caughtUp])
// and a readmission alike: a row can be from before, out of a restored register or of a node that died right after the record. ONE THAT
// SAYS IT HAD READ THAT FAR ISN'T, whatever rows it has now: its database was put back since, and it holds no more than it says. Within
// one generation by when that was stored, never before its record at opened: a restore lets a number be given out again ([StoodSince]).
func wentPast(on time.Time, at uint32, stood coord.StoodIn, live time.Time, seen uint32, opened time.Time) bool {
	if SameRecord(stood.StreamCreatedAt, live) && (stood.Generation > seen ||
		stood.Generation == seen && !AppliedInstant(stood.StoredAt).Before(AppliedInstant(opened))) {
		return false
	}
	return IdentityOf(on, live, true) == StreamRecreated || at < seen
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
	// NodeID is who was refused and Domain the log that refused it: the first in
	// the register's own order, or, where the flag goes past, the one that costs most.
	NodeID string
	Domain string

	// Published reports whether anything says where the node stands: its row in
	// the positions register, or a generation it opened on the log. One of which
	// nothing does is judged as holding nothing (the reading [CountedSet] gives
	// a node with a live lease and no row), and the refusal says so rather than
	// printing a zero that reads as a position it reported.
	Published bool

	// Unplaced is that the node's own row says that it can't tell how far its rows have the log
	// ([coord.DomainPosition.Unplaced]). NO FLAG GOES PAST THAT: its numbers would be made up, and no log is
	// re-anchored on such rows.
	Unplaced bool

	// Generation and Seq are the node's last known position in Domain, and
	// ReportedAt the heartbeat that carried it. OpenedAt is set instead where it
	// opened that generation after what its row says, or has none: the position is
	// then that record's, stored at this. All zero when Published is false.
	Generation uint32
	Seq        uint64
	ReportedAt time.Time
	OpenedAt   time.Time

	// OtherStream is whether that position was counted on a stream the log had before
	// it was built again.
	OtherStream bool

	// Bound is the domain as the asking node read it.
	Bound ReadmissionBound

	// Also is the other logs that the flag goes past with this one, the dearest first:
	// what it costs on each is said before anybody passes it.
	Also []*ReadmissionRefusal
}

func (e *ReadmissionRefusal) Error() string { return "statelog: " + e.Tell() }

// Tell is the refusal as the operator who asked reads it ([Told]), every number
// it turns on included, since the inequality is the reason.
func (e *ReadmissionRefusal) Tell() string {
	return e.NodeID + " may not be readmitted: " + e.whyAll()
}

// whyAll is what refuses it on every log, EACH REASON ONCE: after a restore of the whole broker it is the same on all of them. A log
// that shares the reason of a dearer one is named beside that, with where the node stands on it.
func (e *ReadmissionRefusal) whyAll() string {
	type reason struct {
		first *ReadmissionRefusal
		same  []words.Said
	}
	var reasons []*reason
	for _, on := range append([]*ReadmissionRefusal{e}, e.Also...) {
		i := slices.IndexFunc(reasons, func(r *reason) bool { return r.first.kind() == on.kind() })
		if i < 0 {
			reasons = append(reasons, &reason{first: on})
			continue
		}
		at := fmt.Sprintf("%s (%d at generation %d, the log is at %d)", on.Domain, on.Seq, on.Generation, on.Bound.Generation)
		reasons[i].same = append(reasons[i].same, words.Said(at))
	}
	says := make([]string, len(reasons))
	for i, r := range reasons {
		if says[i] = r.first.why(); len(r.same) > 0 {
			says[i] += ". The same holds for " + words.And(r.same)
		}
	}
	return strings.Join(says, ". Also, ")
}

// kind is what two logs share that refuse the node for the same reason, apart from the numbers.
func (e *ReadmissionRefusal) kind() string {
	switch {
	case e.passed():
		return "passed, " + e.further()
	case e.Lost() && e.Left():
		return "lost, " + e.further()
	case e.Lost():
		return "lost"
	case e.OtherStream:
		return "deleted"
	case e.back():
		return "back"
	}
	return e.Domain // below a floor, whose numbers are the reason
}

// why is what refuses it on this log alone.
func (e *ReadmissionRefusal) why() string {
	gone := fmt.Sprintf("records below %d may already be gone from the %s log "+
		"(published floor %d, first surviving sequence %d)",
		e.Bound.Held(), e.Domain, e.Bound.Floor, e.Bound.First)
	// The heartbeat's instant, since the position is a heartbeat old at
	// best: a node that just adopted a snapshot is refused on its old row.
	reported := ""
	if !e.ReportedAt.IsZero() {
		reported = " (reported " + e.ReportedAt.UTC().Format(time.RFC3339) + ")"
	}
	if !e.OpenedAt.IsZero() {
		reported = fmt.Sprintf(" (by the record it opened generation %d with, stored %s; no row of it says that it had read that far)",
			e.Generation, e.OpenedAt.UTC().Format(time.RFC3339))
	}
	switch {
	case e.Unplaced:
		return fmt.Sprintf("it can't say itself%s how far its rows have the %s log, as its database is damaged there",
			reported, e.Domain)
	case !e.Published:
		return "the register has no position of it, so as far as the fleet knows it holds nothing, and " + gone
	case e.passed():
		return fmt.Sprintf("its last position in %s%s is %d at generation %d, and the log went on without that one: it is at "+
			"generation %d, opened over rows that never stood in %d, and %s",
			e.Domain, reported, e.Seq, e.Generation, e.Bound.Generation, e.Generation, e.further())
	case e.Lost():
		further := ""
		if e.Left() {
			further = ". And " + e.further()
		}
		return fmt.Sprintf("its last position in %s%s is %d at generation %d, which the log lost by a restore: it holds no record "+
			"of that generation, and is at generation %d%s", e.Domain, reported, e.Seq, e.Generation, e.Bound.Generation, further)
	case e.OtherStream:
		return fmt.Sprintf("its last position in %s%s is %d at generation %d of a stream that was deleted, and the log was "+
			"built again since, so nothing it holds can be compared with anything the log has",
			e.Domain, reported, e.Seq, e.Generation)
	case e.Generation < e.Bound.Generation:
		return fmt.Sprintf("its last position in %s%s is %d at generation %d and the log is at generation %d, a "+
			"sequence space that no longer exists, so nothing it holds can be "+
			"compared with anything the log still has",
			e.Domain, reported, e.Seq, e.Generation, e.Bound.Generation)
	}
	return fmt.Sprintf("its last position in %s%s is %d and %s. It has to catch up before the fleet counts it again",
		e.Domain, reported, e.Seq, gone)
}

// Forceable is whether the operator can go past it: the node's rows are of a generation that the log left, or of the log
// that was deleted. ITS READMISSION IS THEN PART OF ITS REPAIR where it was evicted before the others went on: an evicted
// node re-anchors nothing, so what its rows alone hold could never go on. Nothing makes up for records that a trim took.
func (e *ReadmissionRefusal) Forceable() bool {
	return (e.back() || e.Lost()) && !e.Left()
}

// price ranks what forcing it costs: records that others wrote for good, then every node stopped on the log until this one has
// gone on, then a log that isn't trimmed until then.
func (e *ReadmissionRefusal) price() int {
	switch {
	case e.Alone():
		return 2
	case e.Lost():
		return 1
	}
	return 0
}

// AlsoOver is the names of the other logs that the flag goes past, in the order they're told.
func (e *ReadmissionRefusal) AlsoOver() []string {
	var logs []string
	for _, on := range e.Also {
		logs = append(logs, on.Domain)
	}
	return logs
}

// over is the refusal over domain's log, nil where the flag has nothing to go past there.
func (e *ReadmissionRefusal) over(domain string) *ReadmissionRefusal {
	for _, on := range append([]*ReadmissionRefusal{e}, e.Also...) {
		if on.Domain == domain {
			return on
		}
	}
	return nil
}

// Lost is whether the node stands in a generation that a restore took from the log. ITS READMISSION COMES BEFORE ANY OTHER
// REANCHOR THERE: after that one the log has left its generation ([ReadmissionRefusal.Left]).
func (e *ReadmissionRefusal) Lost() bool {
	return e.Published && !e.Unplaced && !e.OtherStream && e.Generation > e.Bound.Generation && e.Bound.Lost
}

// back is whether the node's rows are of a generation that the log left, or of the log that was deleted.
func (e *ReadmissionRefusal) back() bool {
	return e.Published && !e.Unplaced && (e.OtherStream || e.Generation < e.Bound.Generation)
}

// passed is whether the log went on over rows that never stood in the node's generation, as a restore that took its record leaves
// it. The generation that this node would open over its rows makes void every one that those didn't go through.
func (e *ReadmissionRefusal) passed() bool {
	left, _ := e.Bound.stoodAt(e.Generation)
	return e.back() && left
}

// Left is whether the log went on without the node's generation, or lost it, and a node that counts may stand further on, running
// or not. NO FLAG GOES PAST THAT ONE: what it wrote would be void, and the readmission with it where that node writes it. To
// evict it is how somebody says that it's gone for good.
func (e *ReadmissionRefusal) Left() bool {
	return (e.passed() || e.Lost()) && len(e.later())+len(e.Bound.Hidden) > 0
}

// Alone is whether the log went on without the node's generation and no node that counts is known to stand further on: one that
// stopped can have gone there after it last reported.
func (e *ReadmissionRefusal) Alone() bool { return e.passed() && !e.Left() }

// later is the nodes that count in a later generation than this one's rows, or on the log built again since.
func (e *ReadmissionRefusal) later() (nodes []string) {
	for node, at := range e.Bound.Counting {
		if node != e.NodeID && (at > e.Generation || e.OtherStream && at > 0) {
			nodes = append(nodes, node)
		}
	}
	slices.Sort(nodes)
	return nodes
}

// Untold is whether that can't be told: the asking node's rows say nothing of a generation that old.
func (e *ReadmissionRefusal) Untold() bool {
	_, known := e.Bound.stoodAt(e.Generation)
	return e.back() && !known
}

// Remedy is what the operator does about it. A node below the floor repairs
// itself (replaying what the log holds, adopting a peer's snapshot where it
// does not), and a readmission follows that repair rather than standing in for
// it, so nothing forces that one.
func (e *ReadmissionRefusal) Remedy() GateRemedy {
	if e.Unplaced {
		return GateRemedy{
			Actions: []GateAction{GateWait},
			Detail: fmt.Sprintf("start %[1]s if it isn't running: it takes another data node's snapshot by itself, evicted or "+
				"not, and can be readmitted after that. Where its line `statelog_adoption_undecided` says that it takes none, "+
				"decide there what that asks. Where `statelog_join_unable` says that it can't, fix what that names. Or stop %[1]s, %[2]s, "+
				"keep both, and start it, which gives up the usage days that only its rows hold. %[3]s", e.NodeID, MoveAside, AsksOnce),
		}
	}
	if e.Left() {
		orElse := ""
		if evict, gives := e.GoneFirst(); evict != "" {
			orElse = fmt.Sprintf(". %s and ask here again. %s", evict, gives)
		}
		return GateRemedy{
			Actions: []GateAction{GateWait},
			Detail:  fmt.Sprintf("a readmission doesn't take %s back with the rows it has. %s%s", e.NodeID, e.without(), orElse),
		}
	}
	if e.Forceable() {
		return GateRemedy{Actions: []GateAction{GateWait, GateForce}, Detail: e.forced() + e.untold("", firstWay) + e.alsoCosts(false)}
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

// forced is the two ways on where the flag goes past this log, and what it costs there. THE LOG IS NAMED where it isn't the
// only one ([ReadmissionRefusal.alsoCosts]).
func (e *ReadmissionRefusal) forced() string {
	on := e.named()
	switch {
	case e.Alone():
		return fmt.Sprintf("to go on from %[1]s's rows, force the readmission and re-anchor %[3]s on %[1]s. THAT GIVES UP FOR GOOD what "+
			"was written in the generations after %[2]d: no node that counts is known to hold it. The re-anchor names the flags it takes. If one "+
			"that was evicted still has it and is to go on instead, start that one and readmit it, not %[1]s", e.NodeID, e.Generation, on)
	case e.Lost():
		return fmt.Sprintf("to go on without what only %[1]s's rows hold, set them aside. %[2]s. To keep those rows instead, force the readmission and "+
			"re-anchor %[3]s on %[1]s. THAT HAS A PRICE. This node and every other that follows it stop on it and take no "+
			"work until %[1]s has gone on. Whatever was written on it since the restore is given up: %[1]s asks about it, "+
			"names it, and goes on only with `-discard`. The others take its snapshot then. If %[1]s doesn't come back, evict it "+
			"again and re-anchor %[3]s here. Don't do that before the readmission: none takes %[1]s back with its rows then, while this node counts",
			e.NodeID, setAside(e.NodeID), on)
	}
	return fmt.Sprintf("start %[1]s if it isn't running, let it take the snapshot of a node that is at the "+
		"log's current generation, and readmit it then; that gives up what only its own rows hold. To keep that, "+
		"force the readmission, which changes no node's rows, and re-anchor %[2]s on %[1]s: its answer names what "+
		"that gives up, if anything. Until %[1]s has done either, %[2]s isn't trimmed", e.NodeID, on)
}

// named is the log in a sentence: by its name where it isn't the only one.
func (e *ReadmissionRefusal) named() string {
	if len(e.Also) > 0 {
		return "the " + e.Domain + " log"
	}
	return "the log"
}

// Forced is what the readmission went past, for an operator who passed the flag: what that costs and what comes next. WHO FORCES AT
// ONCE NEVER SAW THE REFUSAL, and is past its advice to force.
func (e *ReadmissionRefusal) Forced() string {
	on := e.named()
	var says string
	switch {
	case e.Alone():
		says = fmt.Sprintf("Re-anchor %[3]s on %[1]s next, to go on from its rows. THAT GIVES UP FOR GOOD what was written in the generations "+
			"after %[2]d: no node that counts is known to hold it. The re-anchor names the flags it takes", e.NodeID, e.Generation, on)
	case e.Lost():
		says = fmt.Sprintf("Re-anchor %[2]s on %[1]s next. Until then this node and every other that follows it stop on it and take no work. "+
			"Whatever was written on it since the restore is given up: %[1]s asks about it, names it, and goes on only with `-discard`. The "+
			"others take its snapshot then. If %[1]s doesn't come back, evict it again and re-anchor %[2]s here", e.NodeID, on)
	default:
		says = fmt.Sprintf("Re-anchor %[2]s on %[1]s next, to keep what only its own rows hold: its answer names what that gives up, if "+
			"anything. Until then %[2]s isn't trimmed", e.NodeID, on)
	}
	return fmt.Sprintf("The force flag went past this: %s. %s%s%s", e.whyAll(), says, e.untold("", leftOver), e.alsoCosts(true))
}

// firstWay and leftOver are what is left where the log had gone on without the node's generation, before a readmission and after it.
const (
	firstWay = ", and only the first way is left"
	leftOver = ". Let it take the snapshot of a node that is at the log's current generation then, and readmit it again"
)

// untold is the sentence for a generation of which this node's rows don't say whether the log went on without it, "" where they do,
// with what is left if it did.
func (e *ReadmissionRefusal) untold(of, left string) string {
	if !e.Untold() {
		return ""
	}
	return fmt.Sprintf(". This node's rows don't tell whether the log went on without generation %d%s: if it did, %s "+
		"stays evicted for all that%s", e.Generation, of, e.NodeID, left)
}

// alsoCosts is what the flag costs on the other logs it goes past, EACH KIND OF PRICE ONCE: each is re-anchored by itself. done is
// whether the readmission is written.
func (e *ReadmissionRefusal) alsoCosts(done bool) (says string) {
	var stop, wait []words.Said
	for _, on := range e.Also {
		switch {
		case on.Alone():
			says += fmt.Sprintf(". On %s THAT GIVES UP FOR GOOD what was written in the generations after %d", on.Domain, on.Generation)
		case on.Lost():
			stop = append(stop, words.Said(on.Domain))
		default:
			wait = append(wait, words.Said(on.Domain))
		}
	}
	if len(stop) > 0 {
		says += fmt.Sprintf(". ON %s EVERY NODE STOPS TOO, this one as well, until %[2]s has gone on there, and what was written there since "+
			"the restore is given up: %[2]s asks about it and names it", words.And(stop), e.NodeID)
		if !done {
			says += ". Don't re-anchor there from this node before the readmission"
		}
	}
	if len(wait) > 0 {
		says += fmt.Sprintf(". Until %[1]s has re-anchored %[2]s as well, nothing is trimmed there: the re-anchor names what that gives "+
			"up, if anything", e.NodeID, words.And(wait))
	}
	left := firstWay
	if done {
		left = leftOver
	}
	for _, on := range e.Also {
		says += on.untold(" of "+on.Domain, left)
	}
	return says
}

// stops is what forcing it does to the nodes that run, as it reads after "that", "" where it stops none. EVERY TEXT THAT PRINTS THE
// COMMAND WITH THE FLAG says it beside it: who copies that never sees the refusal.
func (e *ReadmissionRefusal) stops() string {
	var on []string
	for _, r := range append([]*ReadmissionRefusal{e}, e.Also...) {
		if r.Lost() {
			on = append(on, r.Domain)
		}
	}
	switch len(on) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("stops every node that follows the %s log, with all its work, until %s has re-anchored it", on[0], e.NodeID)
	}
	said := make([]words.Said, len(on))
	for i, log := range on {
		said[i] = words.Said(log)
	}
	return fmt.Sprintf("stops every node that follows the logs %s, with all its work, until %s has re-anchored them", words.And(said), e.NodeID)
}

// without is how the node goes on without its rows. WHERE THE LOG LOST ITS GENERATION no node has gone on in a later one yet, as
// the log has it: the one that stands there re-anchors it first, or there is no snapshot to take.
func (e *ReadmissionRefusal) without() string {
	if !e.Lost() {
		return setAside(e.NodeID)
	}
	later, first := e.later(), ""
	switch {
	case len(later) > 0:
		first = fmt.Sprintf("Re-anchor the log first on %s, whose rows go on. ", words.Or(later))
	case len(e.Bound.Hidden) > 0:
		first = fmt.Sprintf("If %s stands past it, re-anchor the log there first. ", words.Or(e.Bound.Hidden))
	}
	return first + setAside(e.NodeID)
}

// further is who went past the node's generation, in what it's refused for. NOT THAT IT STANDS THERE: who opened one can have come up
// with a new database since.
func (e *ReadmissionRefusal) further() string {
	switch later := e.later(); {
	case len(later) == 1:
		return words.And(later) + " counts and went past it"
	case len(later) > 1:
		return words.And(later) + " count and went past it"
	case len(e.Bound.Hidden) > 0:
		return fmt.Sprintf("whether %s stands past it can't be told: what it reported can't be read", words.Or(e.Bound.Hidden))
	}
	return "no node that counts is known to stand past it any more"
}

// GoneFirst is who has to be evicted before the node can go on from its rows, each by its command, and what that gives up. Empty
// where the asking node is one of them: it runs.
func (e *ReadmissionRefusal) GoneFirst() (evict, gives string) {
	gone := slices.Concat(e.later(), e.Bound.Hidden)
	slices.Sort(gone)
	gone = slices.Compact(gone)
	if len(gone) == 0 || slices.Contains(gone, e.Bound.Asks) {
		return "", ""
	}
	verbs := make([]words.Said, len(gone))
	for i, node := range gone {
		verbs[i] = words.Said(fmt.Sprintf("`crewlet retention evict %s -confirm %s`", node, node))
	}
	if len(gone) == 1 {
		return fmt.Sprintf("If %s is gone for good, evict it first (%s)", words.And(gone), words.And(verbs)), "That gives up what only its rows hold"
	}
	return fmt.Sprintf("If %s are gone for good, evict them first (%s)", words.And(gone), words.And(verbs)), "That gives up what only their rows hold"
}

// setAside is how node goes on without its rows, where nothing takes it back with them. THE COST IS SAID, since a node that starts with
// its rows puts those days back on the log ([AdoptDeps.Keep]), and whoever moves them aside chose the way that can't. NOT [AsksOnce]: an
// evicted node asks nothing of what it had read by then.
func setAside(node string) string {
	return fmt.Sprintf("Stop %[1]s, %[2]s, and KEEP BOTH: what only its rows hold is in no node's rows after that, and the newest of it may be "+
		"in the `-wal` alone. Start it again, let it take the snapshot of a node that is at the log's current generation, and readmit it then. "+
		"That gives up the usage days that only its rows hold and its own event log no longer has", node, MoveAside)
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
// with no row judged at zero ([CountedSet]'s rules), but for a log that it opened a generation of after that ([wentPast]): there it's
// judged by the newest of them. One it only WROTE in isn't seen, which would take a pass over the log. A row at a HIGHER generation
// than this node runs is a re-anchor not yet applied here: [ErrUnavailable], not a refusal.
//
// FORCE GOES PAST WHAT IS [ReadmissionRefusal.Forceable] and is answered with what it went past, whose first is the refusal it would have
// been without. Such a one is told only where no other log refuses for good or can't be judged: it names a way that would be refused there.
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
		var at coord.DomainPosition
		if row != nil {
			at, refusal.Published = row.Domains[b.Domain]
			refusal.ReportedAt = row.At
		}
		if at.Unplaced {
			refusal.Unplaced = true
			return nil, refusal
		}
		if gen, by, opened := b.openedLast(nodeID); opened &&
			(!refusal.Published || wentPast(at.StreamCreatedAt, at.Generation, at.Stood, b.StreamCreatedAt, gen, by.StoredAt)) {
			at = coord.DomainPosition{Generation: gen, Seq: by.Seq, StreamCreatedAt: b.StreamCreatedAt}
			refusal.Published, refusal.ReportedAt, refusal.OpenedAt = true, time.Time{}, by.StoredAt
		}
		if !refusal.Published {
			if row == nil && !Replayable(0, b.Held()) {
				return nil, refusal
			}
			continue
		}
		refusal.Generation, refusal.Seq = at.Generation, at.Seq
		refusal.OtherStream = IdentityOf(at.StreamCreatedAt, b.StreamCreatedAt, true) == StreamRecreated
		switch {
		case refusal.Forceable():
			past = append(past, refusal)
		case refusal.back() || refusal.Lost():
			return nil, refusal
		case at.Generation > b.Generation:
			return nil, &ReanchorNotApplied{Node: nodeID, Domain: b.Domain,
				Reported: at.Generation, Runs: b.Generation}
		case !Replayable(at.Seq, b.Held()):
			return nil, refusal
		}
	}
	if len(past) == 0 {
		return nil, nil
	}
	slices.SortStableFunc(past, func(a, b *ReadmissionRefusal) int { return b.price() - a.price() })
	past[0].Also = past[1:]
	if !force {
		return nil, past[0]
	}
	return past, nil
}

// HoldsAll reports whether the node of row has everything of b's log: its rows have it, or it can still read the rest
// from the log. One of which neither is so needs a snapshot of another node's rows, which is only to be had while a
// node with everything runs.
//
// AS A READMISSION IS JUDGED ([PermitReadmission]), but that a node has nothing of a log that its row doesn't name, and
// that one whose rows are another history than the log's has no part of it to give, nor has one that can't say what it has, or that had read more than
// its rows and the log hold: it serves nothing of the log until somebody answers it ([LostRead]). An error is a position
// that this node can't compare ([ReanchorNotApplied]), one in a generation that the log lost too: it may hold what nobody else does.
// BY ITS ROW ALONE: that it opened a later generation doesn't say that it has the rows of it.
func HoldsAll(row coord.NodePositions, b ReadmissionBound) (bool, error) {
	at, runs := row.Domains[b.Domain]
	if !runs || at.Unplaced || at.LogDiverged || mayAsk(at) {
		return !runs && Replayable(0, b.Held()), nil
	}
	b.openers = nil
	_, err := PermitReadmission(row.NodeID, []coord.NodePositions{row}, []ReadmissionBound{b}, false)
	if refusal, lacks := errors.AsType[*ReadmissionRefusal](err); lacks && refusal.Lost() {
		return false, &ReanchorNotApplied{Node: row.NodeID, Domain: b.Domain, Reported: at.Generation, Runs: b.Generation}
	} else if lacks {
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
