package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A TAKE KEEPS ITS MEDIA APART ONLY ONCE EVERY READER READS IT: every node the
// executor log counts says it reads executordomain.MediaCaptureNeeds, and every
// node that may settle a run's row is at sandbox.MediaStampVersion, live on its
// presence, offline on its record; one that recorded nothing is not looked for. A
// no names the first node below; one that was removed counts no more.
// ONE THAT HAS NOT SAID IS UNKNOWN, NEVER BELOW: a presence with no status
// stands on its record, or with none is unsaid, as is a log reader with no record.
//
// Mutation: answer apart whatever, skip a node at zero, count no record or a
// node with none, read a record over a live presence, read a presence with no
// status or a log reader that has not said as below, leave out one that has recorded
// something since it was removed, or whose removal is still under way, read this node's own presence, or name a node out of order.
func TestATakeKeepsMediaApartOnlyOnceEveryReaderReadsIt(t *testing.T) {
	t.Parallel()
	all, stamp := readsAll(), sandbox.MediaStampVersion
	later := append(readsAll(), "Capture.FromANewerBuild")
	data, seats := placement.Roles(placement.RoleData, placement.RoleSeats), placement.Roles(placement.RoleSeats)
	recorded := time.Now().UTC().Add(-2 * time.Hour)
	type presence struct {
		node    string
		roles   placement.RoleSet
		version int
	}
	selfRow, self := mediaRow("data-a", all), presence{"data-a", data, stamp}
	for name, tc := range map[string]struct {
		rows   []fieldReader
		live   []presence
		gone   []string       // held presence, released it
		stamps map[string]int // recorded two hours ago
		// removed are out since an hour after the records, and removedBefore since an hour before
		// them, so that they have recorded something since. leaving are on their way out.
		removed, removedBefore, leaving []string
		apart                           bool
		below                           string // the node a definite no names
		unread                          bool
	}{
		"every node says both": {rows: []fieldReader{selfRow, mediaRow("data-b", later)},
			live: []presence{self, {"data-b", data, stamp + 1}, {"seats-c", seats, stamp}}, apart: true},
		"a live seats-only node that says no stamp": {rows: []fieldReader{selfRow},
			live: []presence{self, {"seats-c", seats, 0}}, below: "seats-c"},
		"a live node saying no status this beat, its record at the stamp": {rows: []fieldReader{
			selfRow}, live: []presence{self, {"seats-c", seats, -1}}, stamps: map[string]int{"seats-c": stamp},
			apart: true},
		"a live node saying no status this beat, its record below": {rows: []fieldReader{selfRow},
			live: []presence{self, {"seats-c", seats, -1}}, stamps: map[string]int{"seats-c": 0},
			below: "seats-c"},
		"a live node saying no status this beat, with no record": {rows: []fieldReader{selfRow},
			live: []presence{self, {"seats-c", seats, -1}}, unread: true},
		"a live data node with no position row": {rows: []fieldReader{selfRow},
			live: []presence{self, {"data-b", data, stamp}}, unread: true},
		"a node below beside one unsaid": {rows: []fieldReader{selfRow},
			live: []presence{self, {"seats-c", seats, -1}, {"seats-d", seats, 0}}, below: "seats-d"},
		"a live node whose presence says no stamp, its record one": {rows: []fieldReader{selfRow},
			live: []presence{self, {"seats-c", seats, 0}}, stamps: map[string]int{"seats-c": stamp},
			below: "seats-c"},
		"an offline seats-only node whose record says zero": {rows: []fieldReader{selfRow},
			live: []presence{self}, gone: []string{"seats-x"}, stamps: map[string]int{"seats-x": 0},
			below: "seats-x"},
		"an offline node that recorded nothing": {rows: []fieldReader{selfRow},
			live: []presence{self}, gone: []string{"seats-x"}, apart: true},
		"an offline node recorded at the stamp": {rows: []fieldReader{selfRow},
			live: []presence{self}, gone: []string{"seats-x"}, stamps: map[string]int{"seats-x": stamp},
			apart: true},
		"a recorded node at zero this store never saw present": {rows: []fieldReader{selfRow},
			live: []presence{self}, stamps: map[string]int{"seats-z": 0}, below: "seats-z"},
		"an offline node that was removed": {rows: []fieldReader{selfRow},
			live: []presence{self}, gone: []string{"seats-x"}, stamps: map[string]int{"seats-x": 0},
			removed: []string{"seats-x"}, apart: true},
		"a removed node that recorded since": {rows: []fieldReader{selfRow},
			live: []presence{self}, gone: []string{"seats-x"}, stamps: map[string]int{"seats-x": 0},
			removedBefore: []string{"seats-x"}, below: "seats-x"},
		"an offline node on its way out": {rows: []fieldReader{selfRow},
			live: []presence{self}, gone: []string{"seats-x"}, stamps: map[string]int{"seats-x": 0},
			leaving: []string{"seats-x"}, below: "seats-x"},
		"a removed node live again": {rows: []fieldReader{selfRow},
			live: []presence{self, {"seats-x", seats, 0}}, removed: []string{"seats-x"}, below: "seats-x"},
		"an offline data node the log counts, recorded at the stamp": {rows: []fieldReader{selfRow,
			mediaRow("data-e", all)}, live: []presence{self}, gone: []string{"data-e"},
			stamps: map[string]int{"data-e": stamp}, apart: true},
		"an offline data node the log counts, recorded nowhere": {rows: []fieldReader{selfRow,
			mediaRow("data-e", all)}, live: []presence{self}, apart: true},
		"a data node whose row is there and that has said nothing": {rows: []fieldReader{selfRow,
			mediaRow("data-b", nil)}, live: []presence{self, {"data-b", data, stamp}}, unread: true},
		"a log reader that does not read media": {rows: []fieldReader{selfRow,
			mediaRow("data-b", readsWithout("Capture.Media"))}, live: []presence{self, {"data-b", data, stamp}},
			below: "data-b"},
		"a log reader that does not read the archive's size": {rows: []fieldReader{selfRow,
			mediaRow("data-b", readsWithout("Capture.ArchiveBytes"))}, live: []presence{self, {"data-b", data, stamp}}, below: "data-b"},
		"the first node below in node order": {rows: []fieldReader{selfRow},
			live: []presence{self, {"seats-d", seats, 0}, {"seats-b", seats, 0}}, gone: []string{"seats-c"},
			below: "seats-b"},
		"an offline node that applies no executor log, recorded at the stamp": {rows: []fieldReader{
			selfRow, trackerRow("data-x")},
			live: []presence{self}, stamps: map[string]int{"data-x": stamp}, apart: true},
		"an offline node that applies no executor log, recorded nowhere": {rows: []fieldReader{
			selfRow, trackerRow("data-x")},
			live: []presence{self}, apart: true},
		"this node's own presence not saying": {rows: []fieldReader{selfRow},
			live: []presence{{"data-a", data, -1}}, apart: true},
		"no node the log counts": {unread: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet, leases := &rosterFleet{memoryFleet: coordmemory.NewFleet()}, coordmemory.New()
			for _, row := range tc.rows {
				row.join(t, fleet)
			}
			for _, p := range tc.live {
				sayStamp(t, leases, p.node, p.roles, p.version)
			}
			for _, node := range tc.gone {
				leaveFleet(t, leases, node)
			}
			read := mediaFleet{rosterFleet: fleet}
			for node, version := range tc.stamps {
				read.stamps = append(read.stamps, coord.CaptureStampRecord{NodeID: node,
					CaptureStampVersion: version, StoredAt: coord.StoredOn[coord.InPositions](recorded)})
			}
			for _, r := range []struct {
				at    time.Time
				step  coord.RemovalStep
				nodes []string
			}{
				{recorded.Add(time.Hour), coord.RemovalOut, tc.removed}, {recorded.Add(-time.Hour), coord.RemovalOut, tc.removedBefore},
				{recorded.Add(time.Hour), coord.RemovalStops, tc.leaving},
			} {
				for _, node := range r.nodes {
					read.removed = append(read.removed, coord.NodeRemoval{Node: node, Step: r.step,
						StoredAt: coord.StoredOn[coord.InPositions](r.at)})
				}
			}
			e := mediaNode(t, fleet, leases)
			e.backends.Fleet = read
			got := mediaPolicy(t, e)
			switch {
			case got.MediaApart != tc.apart:
				t.Errorf("media kept apart %v, want %v (%+v)", got.MediaApart, tc.apart, got)
			case (got.MediaUnread != "") != tc.unread:
				t.Errorf("the readers unread says %q, want unread %v", got.MediaUnread, tc.unread)
			case tc.below != "" && !strings.HasPrefix(got.MediaBelow, "node "+tc.below+" "):
				t.Errorf("the node below reads %q, want it to name %s", got.MediaBelow, tc.below)
			}
		})
	}
}

// AN END NAMES THE NODE THAT KEPT ITS BOX ONLY ONCE EVERY LOG READER READS
// ONE: every node the executor log counts says it reads
// executordomain.KeptOnEndNeeds, read in the media gate's pass; a reader that
// does not, or one that has not said, keeps the node off every end, so no older
// applier defers one, which lasts only a rolling upgrade.
//
// Mutation: answer the readers read whatever, tie it to the plaintext's field,
// or read a reader that has not said as reading it, and a case goes red.
func TestAnEndNamesItsKeepingNodeOnlyOnceEveryLogReaderReadsIt(t *testing.T) {
	t.Parallel()
	keptOn, stamp := executordomain.KeptOnEndNeeds(), sandbox.MediaStampVersion
	data, seats := placement.Roles(placement.RoleData, placement.RoleSeats), placement.Roles(placement.RoleSeats)
	for name, tc := range map[string]struct {
		rows []fieldReader
		want bool
	}{
		"every log reader reads it": {rows: []fieldReader{mediaRow("data-a", keptOn),
			mediaRow("data-b", readsAll())}, want: true},
		"a log reader that reads all but it": {rows: []fieldReader{mediaRow("data-a", keptOn),
			mediaRow("data-b", readsWithout(keptOn...))}},
		"a log reader that has not said": {rows: []fieldReader{mediaRow("data-a", keptOn),
			mediaRow("data-b", nil)}},
		"a live log reader with no row": {rows: []fieldReader{mediaRow("data-a", keptOn)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet, leases := &rosterFleet{memoryFleet: coordmemory.NewFleet()}, coordmemory.New()
			for _, row := range tc.rows {
				row.join(t, fleet)
			}
			sayStamp(t, leases, "data-a", data, stamp)
			sayStamp(t, leases, "data-b", data, stamp)
			sayStamp(t, leases, "seats-c", seats, stamp)
			e := mediaNode(t, fleet, leases)
			e.backends.Fleet = mediaFleet{rosterFleet: fleet}
			if got := mediaPolicy(t, e); got.KeptOnRead != tc.want {
				t.Errorf("an end names its keeping node: %v, want %v (%+v)", got.KeptOnRead, tc.want, got)
			}
		})
	}
}

// A BOX IS SEALED TO MOVE ONLY ONCE EVERY LOG READER READS ITS RECORDS: every
// node the executor log counts says it reads executordomain.BoxArchiveNeeds,
// read in the media gate's pass; a reader that lacks one of them, or one that
// has not said, seals no box, so no older applier defers the record naming one
// and leaves it unrestorable.
//
// Mutation: ask for one of the fields alone, or read a reader that has not said
// as reading them, and a case goes red.
func TestABoxIsSealedOnlyOnceEveryLogReaderReadsIt(t *testing.T) {
	t.Parallel()
	sealed, stamp := executordomain.BoxArchiveNeeds(), sandbox.MediaStampVersion
	data, seats := placement.Roles(placement.RoleData, placement.RoleSeats), placement.Roles(placement.RoleSeats)
	for name, tc := range map[string]struct {
		rows []fieldReader
		want bool
	}{
		"every log reader reads them": {rows: []fieldReader{mediaRow("data-a", sealed),
			mediaRow("data-b", readsAll())}, want: true},
		"a log reader that lacks the last of them": {rows: []fieldReader{mediaRow("data-a", sealed),
			mediaRow("data-b", readsWithout(sealed[len(sealed)-1]))}},
		"a log reader that lacks the first of them": {rows: []fieldReader{mediaRow("data-a", sealed),
			mediaRow("data-b", readsWithout(sealed[0]))}},
		"a log reader that has not said": {rows: []fieldReader{mediaRow("data-a", sealed),
			mediaRow("data-b", nil)}},
		"a live log reader with no row": {rows: []fieldReader{mediaRow("data-a", sealed)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet, leases := &rosterFleet{memoryFleet: coordmemory.NewFleet()}, coordmemory.New()
			for _, row := range tc.rows {
				row.join(t, fleet)
			}
			sayStamp(t, leases, "data-a", data, stamp)
			sayStamp(t, leases, "data-b", data, stamp)
			sayStamp(t, leases, "seats-c", seats, stamp)
			e := mediaNode(t, fleet, leases)
			e.backends.Fleet = mediaFleet{rosterFleet: fleet}
			if got := mediaPolicy(t, e); got.BoxArchiveRead != tc.want {
				t.Errorf("a box is sealed: %v, want %v (%+v)", got.BoxArchiveRead, tc.want, got)
			}
		})
	}
}

// A BOX IS SEALED ONLY INTO A BUCKET, AND ONLY ONCE EVERY LOG READER READS ITS
// RECORD: a company whose objects live on the broker seals none (a sealed
// box's gigabyte would be replicated by every node of the stream), nor a node
// with no object store. WHAT PASSES IS NO SUCH ANSWER: a log reader that does not
// read the record yet, the nodes' registers or the fleet's revision unread, and a
// revision this node has yet to apply are each an error, never sealing being off,
// for a launch that took it as off would leave the box it could restore. Else
// the seat budget is the revision's, its default where the revision sets none.
//
// Mutations, each red: seal on the nats backend, or past the reader gate; say that
// sealing is off for any of the four that pass.
func TestABoxIsSealedOnlyIntoABucketEveryLogReaderReads(t *testing.T) {
	t.Parallel()
	sealed, stamp := executordomain.BoxArchiveNeeds(), sandbox.MediaStampVersion
	data := placement.Roles(placement.RoleData, placement.RoleSeats)
	for name, tc := range map[string]struct {
		onBroker bool
		noStore  bool
		reader   []string
		fleet    func(f *fleetAnswers)
		sealed   bool
		unknown  bool
	}{
		"in a bucket, every reader reading it": {reader: sealed, sealed: true},
		"on the broker":                        {onBroker: true, reader: sealed},
		"with no object store":                 {noStore: true, reader: sealed},
		"a reader that does not read it":       {reader: readsWithout(sealed...), unknown: true},
		"the nodes' registers unread": {reader: sealed, unknown: true,
			fleet: func(f *fleetAnswers) { f.readsErr = errors.New("no answer") }},
		"the fleet's revision unread": {reader: sealed, unknown: true,
			fleet: func(f *fleetAnswers) { f.targetErr = errors.New("no answer") }},
		"a revision this node has yet to apply": {reader: sealed, unknown: true,
			fleet: func(f *fleetAnswers) { f.ahead = 1 }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet, leases := &rosterFleet{memoryFleet: coordmemory.NewFleet()}, coordmemory.New()
			mediaRow("data-a", tc.reader).join(t, fleet)
			sayStamp(t, leases, "data-a", data, stamp)
			e := mediaNode(t, fleet, leases)
			answers := fleetAnswers{mediaFleet: mediaFleet{rosterFleet: fleet}}
			if tc.fleet != nil {
				tc.fleet(&answers)
			}
			e.backends.Fleet = answers
			in := aStore{bucketNamed("files"), memobj.New()}
			if tc.onBroker {
				in.is = config.StoreObjects{}
			}
			e.backends.Objects = filesIn(t, fleet, in)
			e.router = &estate.Router{}
			if tc.noStore {
				e.objects = nil
			}
			budget, off, err := boxArchives{engine: e}.Sealing(t.Context())
			if (err != nil) != tc.unknown || (off != "") != (!tc.sealed && !tc.unknown) {
				t.Fatalf("sealing is off for %q, unknown for %v; want it on: %v, unknown: %v", off, err, tc.sealed,
					tc.unknown)
			}
			if tc.sealed && budget != config.DefaultBoxArchiveBytesPerSeat {
				t.Errorf("the seat budget is %d, want the default %d", budget, config.DefaultBoxArchiveBytesPerSeat)
			}
		})
	}
}

// A TAKE COUNTS ITS PLAINTEXT ONLY ONCE EVERY LOG READER READS IT: every node
// the executor log counts says it reads executordomain.PlainCaptureNeeds, read
// in the media gate's pass, whatever the stamp readers answer; a reader that
// does not, or one that has not said, keeps the count off every capture, so no
// older applier defers one.
//
// Mutation: answer plain whatever, read a reader that has not said as reading
// it, or tie plain to the media answer, and a case goes red.
func TestATakeCountsItsPlaintextOnlyOnceEveryLogReaderReadsIt(t *testing.T) {
	t.Parallel()
	logReaderGate(t, executordomain.PlainCaptureNeeds(), func(p sandbox.SessionPolicy) bool { return p.PlainRead })
}

// A TAKE NAMES A SHED ONLY ONCE EVERY LOG READER READS IT: every node the
// executor log counts says it reads executordomain.ShedCaptureNeeds, as the
// plaintext's gate reads them; a reader that does not, or one that has not said,
// keeps every capture of a shed pack naming none, so no older applier defers the
// capture and its seat's continuation with it.
//
// Mutation: answer shed whatever, read it off another field, or tie it to the
// media answer, and a case goes red.
func TestATakeNamesAShedOnlyOnceEveryLogReaderReadsIt(t *testing.T) {
	t.Parallel()
	logReaderGate(t, executordomain.ShedCaptureNeeds(), func(p sandbox.SessionPolicy) bool { return p.ShedRead })
}

// AN END SAYS WHOM ITS TURN WORKED FOR ONLY ONCE EVERY LOG READER READS IT, as a
// take names a shed: an older applier would defer the end, and its seat's
// releases with it.
//
// Mutation: answer workedFor whatever, or read it off another field, and a
// case goes red.
func TestAnEndSaysWhomItWorkedForOnlyOnceEveryLogReaderReadsIt(t *testing.T) {
	t.Parallel()
	logReaderGate(t, executordomain.WorkedForEndNeeds(), func(p sandbox.SessionPolicy) bool { return p.WorkedForRead })
}

// AN END SAYS WHOSE WORDS CAME WITH THAT ONLY ONCE EVERY LOG READER READS IT, A GATE OF ITS OWN: nearly every end has
// none to say, and says whom it worked for all the same.
//
// Mutation: answer the words by whom, or whom by the words, and a case goes red.
func TestAnEndSaysWhoseWordsCameOnlyOnceEveryLogReaderReadsIt(t *testing.T) {
	t.Parallel()
	logReaderGate(t, executordomain.WordsEndNeeds(), func(p sandbox.SessionPolicy) bool { return p.WordsRead })
	alone := slices.DeleteFunc(executordomain.WordsEndNeeds(), func(name string) bool {
		return slices.Contains(executordomain.WorkedForEndNeeds(), name)
	})
	fleet, leases := &rosterFleet{memoryFleet: coordmemory.NewFleet()}, coordmemory.New()
	data := placement.Roles(placement.RoleData, placement.RoleSeats)
	for node, reads := range map[string][]string{"data-a": readsAll(), "data-b": readsWithout(alone...)} {
		mediaRow(node, reads).join(t, fleet)
		sayStamp(t, leases, node, data, sandbox.MediaStampVersion)
	}
	e := mediaNode(t, fleet, leases)
	e.backends.Fleet = mediaFleet{rosterFleet: fleet}
	if policy := mediaPolicy(t, e); len(alone) == 0 || !policy.WorkedForRead || policy.WordsRead {
		t.Errorf("beside a node that does not read %q the gates answer %+v, want an end that names whom and no words", alone, policy)
	}
}

// logReaderGate holds the policy's answer got to the executor log's readers
// of needs, the fields a gated record states, whatever the stamp readers answer.
func logReaderGate(t *testing.T, needs []string, got func(sandbox.SessionPolicy) bool) {
	stamp := sandbox.MediaStampVersion
	data, seats := placement.Roles(placement.RoleData, placement.RoleSeats), placement.Roles(placement.RoleSeats)
	for name, tc := range map[string]struct {
		rows      []fieldReader
		seatStamp int
		want      bool
	}{
		"every log reader reads it": {rows: []fieldReader{mediaRow("data-a", needs),
			mediaRow("data-b", readsAll())}, seatStamp: stamp, want: true},
		"a log reader that reads all but it": {rows: []fieldReader{mediaRow("data-a", needs),
			mediaRow("data-b", readsWithout(needs...))}, seatStamp: stamp},
		"a log reader that has not said": {rows: []fieldReader{mediaRow("data-a", needs),
			mediaRow("data-b", nil)}, seatStamp: stamp},
		"every log reader reads it, a stamp reader below the media's": {rows: []fieldReader{
			mediaRow("data-a", needs), mediaRow("data-b", needs)}, seatStamp: 0, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet, leases := &rosterFleet{memoryFleet: coordmemory.NewFleet()}, coordmemory.New()
			for _, row := range tc.rows {
				row.join(t, fleet)
			}
			sayStamp(t, leases, "data-a", data, stamp)
			sayStamp(t, leases, "data-b", data, stamp)
			sayStamp(t, leases, "seats-c", seats, tc.seatStamp)
			e := mediaNode(t, fleet, leases)
			e.backends.Fleet = mediaFleet{rosterFleet: fleet}
			if policy := mediaPolicy(t, e); got(policy) != tc.want {
				t.Errorf("the gate answers %v for %q, want %v (%+v)", got(policy), needs, tc.want, policy)
			}
		})
	}
}

// THE MEDIA GATE'S READS FIT ITS ROOM AT THE FLOOR: every read the policy makes
// across a link ([executorKeep.Policy]) of a fleet at its widest
// (coord.WidestFleet nodes), the activation pointer
// ([Engine.servedFleetRevision]) and the gate's ([Engine.readMediaReaders]),
// each reply whole at the floor pace (jsapi.Crossing at objstore.MiBPace) and a
// read term for each round trip. The records of what the nodes read count one:
// few enough are read at once ([saidReadsAtOnce]) that none is asked for twice.
// The log's evictions are this node's own rows. A second at least stays spare,
// and the figure is MediaReadersRoom's doc's. [mediaFleet] holds the one listing.
//
// Mutation: drop a part, raise coord.MaxReadFieldsBytes by half, ask for every record at once, or list the clock rows too.
func TestTheMediaGatesReadsFitItsRoomAtTheFloor(t *testing.T) {
	t.Parallel()
	widest := map[string]int{}
	for _, w := range coordtest.WidestPositionsRecords() {
		widest[w.Class] = max(widest[w.Class], w.Stored())
	}
	cross := func(n int) time.Duration { return jsapi.Crossing(n, objstore.MiBPace) }
	fleet := func(class string) time.Duration {
		return time.Duration(coord.WidestFleet) * cross(widest[class])
	}
	if at, again := saidReadsAtOnce*cross(widest[coord.RecordReadsClass]),
		jsprovision.ReadTerm+jsprovision.ReAsk; at >= again {
		t.Errorf("%d records at once cross in %v at the floor, and a read is asked again after %v: "+
			"ask for fewer at once", saidReadsAtOnce, at, again)
	}
	type part struct {
		what  string
		takes time.Duration
	}
	made := []part{
		{"the activation pointer", cross(coord.MaxPointerBytes) + jsprovision.ReadTerm},
		{"the listing of live nodes", time.Duration(coord.WidestFleet)*cross(coord.SmallValueBytes) +
			jsprovision.ReadTerm},
		{"the register's listing", jsprovision.ReadTerm},
		{"what each node reads, by key", fleet(coord.RecordReadsClass) + jsprovision.ReadTerm},
	}
	for _, of := range []struct {
		what, class string
		read        bool
	}{
		{"its position rows", coord.PositionClass, mediaNodeRecords.Positions},
		{"its clock rows", coord.ClockClass, mediaNodeRecords.Clocks},
		{"its capture stamp records", coord.CaptureStampClass, mediaNodeRecords.CaptureStamps},
		{"its admissions", coord.AdmissionClass, mediaNodeRecords.Admissions},
		{"its removals", coord.NodeRemovalClass, mediaNodeRecords.Removals},
	} {
		if of.read {
			made = append(made, part{of.what, fleet(of.class)})
		}
	}
	var reads time.Duration
	var parts []string
	for _, part := range made {
		reads += part.takes
		parts = append(parts, fmt.Sprintf("%s %v", part.what, part.takes.Round(10*time.Millisecond)))
	}
	if spare := sandbox.MediaReadersRoom - reads; spare < time.Second {
		t.Errorf("the gate's reads take %v at the floor and leave %v of its room, %v, want a second at least: "+
			"make the part that grew cheaper (%s)", reads, spare, sandbox.MediaReadersRoom, strings.Join(parts, ", "))
	}
	if got := reads.Round(100 * time.Millisecond).String(); got != "28.9s" {
		t.Errorf("the gate's reads take %s at the floor (%s), and sandbox.MediaReadersRoom's doc states 28.9s: "+
			"restate it", got, strings.Join(parts, ", "))
	}
}

// EVERY UNKNOWN KEEPS MEDIA INLINE AS UNKNOWN, NEVER AS A NODE BELOW: a read
// that failed or a log nobody counted is why the readers went unread, and the
// policy names no node.
//
// Mutation: answer a failed read or an empty set as a node below, or as apart,
// and a case goes red.
func TestEveryUnknownKeepsMediaInlineAsUnknown(t *testing.T) {
	t.Parallel()
	failed := errors.New("the store did not answer")
	for name, tc := range map[string]struct {
		fleet  func(*rosterFleet) coord.Fleet
		leases func() coord.Backend
	}{
		"a position register that cannot be read": {fleet: func(f *rosterFleet) coord.Fleet {
			return unreadablePositions{f}
		}},
		"live nodes that cannot be listed": {leases: func() coord.Backend {
			return unlistedNodes{coordmemory.New()}
		}},
		"what each node reads that cannot be read": {fleet: func(f *rosterFleet) coord.Fleet {
			return mediaFleet{rosterFleet: f, readsErr: failed}
		}},
		"no node the log counts": {},
		"no coordination store":  {leases: func() coord.Backend { return nil }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet, leases := &rosterFleet{memoryFleet: coordmemory.NewFleet()}, coord.Backend(coordmemory.New())
			if tc.leases != nil {
				leases = tc.leases()
			}
			if name != "no node the log counts" {
				mediaRow("data-a", readsAll()).join(t, fleet)
			}
			e := mediaNode(t, fleet, leases)
			if tc.fleet != nil {
				e.backends.Fleet = tc.fleet(fleet)
			}
			got := mediaPolicy(t, e)
			if got.MediaUnread == "" || got.MediaBelow != "" {
				t.Errorf("the policy reads %+v, want the readers unread and no node below", got)
			}
		})
	}
}

// READERS NOT READ WITHIN THEIR ROOM KEEP MEDIA INLINE, LOGGED ONCE: a store
// that does not answer the gate's reads holds a take no longer than
// sandbox.MediaReadersRoom, which BoxReadBudget counts beside the take, and
// every take it answers says why on one line of the unread kind, not one a
// take. Exact, bubbled.
//
// Mutation: read without the room, log every answer, or log no kind, and it
// goes red.
func TestReadersNotReadWithinTheirRoomKeepMediaInline(t *testing.T) {
	logs := captureLogs(t)
	synctest.Test(t, func(t *testing.T) {
		e := &Engine{testNode: "data-a", backends: &Backends{
			Fleet: silentPositions{&rosterFleet{memoryFleet: coordmemory.NewFleet()}}, Coord: coordmemory.New()}}
		for range 2 {
			began := time.Now()
			if media := e.executorMediaRead(t.Context()); media.apart || media.unread == "" {
				t.Errorf("past the readers' room the gate answers %+v, want the readers unread", media)
			}
			if took := time.Since(began); took != sandbox.MediaReadersRoom {
				t.Errorf("the readers were read for %v, want the room's %v", took, sandbox.MediaReadersRoom)
			}
		}
	})
	var lines []map[string]any
	for _, record := range logs.records(t) {
		if record["msg"] == "executor_media_kept_inline" {
			lines = append(lines, record)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("logged %d lines for two takes kept inline for one reason, want one", len(lines))
	}
	if why, _ := lines[0]["why"].(string); !strings.Contains(why, sandbox.MediaReadersRoom.String()) ||
		lines[0]["kind"] != "unread" {
		t.Errorf("the line says %q (%v), want an unread kind naming the room the readers were not read "+
			"within", why, lines[0]["kind"])
	}
}

// A NODE BELOW KEEPS MEDIA INLINE, LOGGED ONCE NAMING IT: a definite no is
// logged as an unknown one is, once each time its sentence changes, of the
// below kind, so an operator reads which node to upgrade or retire.
//
// Mutation: log only an unknown answer, log every answer, or log no kind, and
// it goes red.
func TestANodeBelowKeepsMediaInlineLoggedOnceNamingIt(t *testing.T) {
	logs := captureLogs(t)
	fleet, leases := &rosterFleet{memoryFleet: coordmemory.NewFleet()}, coordmemory.New()
	mediaRow("data-a", readsAll()).join(t, fleet)
	sayStamp(t, leases, "seats-c", placement.Roles(placement.RoleSeats), 0)
	e := mediaNode(t, fleet, leases)
	for range 2 {
		if got := mediaPolicy(t, e); !strings.HasPrefix(got.MediaBelow, "node seats-c ") {
			t.Errorf("the policy reads %+v, want seats-c named below", got)
		}
	}
	var lines []map[string]any
	for _, record := range logs.records(t) {
		if record["msg"] == "executor_media_kept_inline" {
			lines = append(lines, record)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("logged %d lines for two takes kept inline for one node below, want one", len(lines))
	}
	if why, _ := lines[0]["why"].(string); lines[0]["kind"] != "below" || !strings.Contains(why, "seats-c") {
		t.Errorf("the line says %q (%v), want the below kind naming seats-c", why, lines[0]["kind"])
	}
}

// EVERY NODE SAYS THE CAPTURE STAMP IT ASKS AGAIN WHOLE on its presence, read
// back as a peer reads it (offline, its record says it:
// TestEveryNodeRecordsItsCaptureStampBeforeItClaimsPresence).
//
// Mutation: publish no version on the status, and it goes red.
func TestEveryNodeSaysTheCaptureStampItAsksAgainWhole(t *testing.T) {
	t.Parallel()
	meta := map[string]any{coord.StatusKey: statusOf(t.Context(), t, &Engine{}).Meta()}
	if status, ok := coord.StatusFromMeta(meta); !ok || status.CaptureStampVersion != sandbox.CaptureStampVersion {
		t.Errorf("a peer reads the node's presence as saying capture stamp %d (%v), want this build's %d",
			status.CaptureStampVersion, ok, sandbox.CaptureStampVersion)
	}
}

// fieldReader is a node the executor log counts: its position row, and the
// record it left of what it reads there, or nil for one that has not said.
type fieldReader struct {
	row   coord.NodePositions
	reads []string
}

// mediaRow is node applying the executor log, saying it reads fields.
func mediaRow(node string, fields []string) fieldReader {
	return fieldReader{row: coord.NodePositions{NodeID: node,
		Domains: map[string]coord.DomainPosition{executordomain.Domain{}.Name(): {}}}, reads: fields}
}

// trackerRow is node applying the tracker's log and no executor log.
func trackerRow(node string) fieldReader {
	return fieldReader{row: coord.NodePositions{NodeID: node,
		Domains: map[string]coord.DomainPosition{"tracker": {}}}}
}

// join puts r's row, and its record where it said one, in the fleet's store.
func (r fieldReader) join(t *testing.T, fleet coord.Fleet) {
	t.Helper()
	if err := fleet.PutPositions(t.Context(), r.row); err != nil {
		t.Fatal(err)
	}
	if r.reads == nil {
		return
	}
	if err := fleet.PutRecordReads(t.Context(), coord.RecordReads{Log: executordomain.Domain{}.Name(),
		NodeID: r.row.NodeID, Fields: slices.Sorted(slices.Values(r.reads))}); err != nil {
		t.Fatal(err)
	}
}

// readsAll is every field this build reads on the executor log.
func readsAll() []string { return executordomain.Domain{}.RecordFields().Names() }

// readsWithout is what a build reading everything but fields says.
func readsWithout(fields ...string) []string {
	return slices.DeleteFunc(readsAll(), func(name string) bool { return slices.Contains(fields, name) })
}

// leaveFleet has node hold its presence and give it back, as a node that
// stopped: it held presence once, and holds none now.
func leaveFleet(t *testing.T, leases coord.Backend, node string) {
	t.Helper()
	lease, _, err := leases.TryAcquire(t.Context(), coord.NodeResource(node), coord.AcquireOptions{
		Owner: node + ":1", TTL: time.Hour, Ungated: true})
	if err != nil || lease == nil {
		t.Fatalf("claim %s's presence: %v", node, err)
	}
	if _, err := leases.Release(t.Context(), lease.Resource, lease.Owner, lease.Epoch); err != nil {
		t.Fatal(err)
	}
}

// sayStamp has node hold its presence with roles, its status saying version
// of the capture stamp, or no status at all for -1.
func sayStamp(t *testing.T, leases coord.Backend, node string, roles placement.RoleSet, version int) {
	t.Helper()
	meta := placement.NodeProfile{ID: node, Roles: roles}.Meta()
	if version >= 0 {
		meta[coord.StatusKey] = coord.NodeStatus{CaptureStampVersion: version}.Meta()
	}
	if _, _, err := leases.TryAcquire(t.Context(), coord.NodeResource(node), coord.AcquireOptions{
		Owner: node + ":1", TTL: time.Hour, Preferred: node, Ungated: true, Meta: meta}); err != nil {
		t.Fatal(err)
	}
}

// mediaNode is node data-a serving the fleet's activation of a company that
// keeps sessions, with an object store to keep them in, reading the media's
// readers off fleet and leases: an engine whose policy reaches the gate.
func mediaNode(t *testing.T, fleet *rosterFleet, leases coord.Backend) *Engine {
	t.Helper()
	objects, err := objstore.NewStore(memobj.New())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{testNode: "data-a", objects: &objectStore{store: objects},
		backends: &Backends{Fleet: fleet, Coord: leases}}
	e.epoch.current.Store(&Company{ActivatedAt: activate(t, fleet, "rev-1").At})
	return e
}

// mediaPolicy is the engine's policy for a take, failing where it keeps
// nothing to take or says other than exactly one of apart, unread and below.
func mediaPolicy(t *testing.T, e *Engine) sandbox.SessionPolicy {
	t.Helper()
	policy, err := executorKeep{engine: e}.Policy(t.Context())
	if err != nil || !policy.Keep {
		t.Fatalf("the policy reads (%+v, %v), want one that keeps sessions", policy, err)
	}
	if said := btoi(policy.MediaApart) + btoi(policy.MediaUnread != "") + btoi(policy.MediaBelow != ""); said != 1 {
		t.Fatalf("the policy reads %+v, want exactly one of apart, unread and below", policy)
	}
	return policy
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// mediaFleet is a fleet whose capture stamp records and removals are the
// case's, each at the instant it names, and whose reads by key may fail.
type mediaFleet struct {
	*rosterFleet
	stamps   []coord.CaptureStampRecord
	removed  []coord.NodeRemoval
	readsErr error
}

func (f mediaFleet) NodeRecords(ctx context.Context, read coord.NodeRecordsRead) (coord.NodeRecords, error) {
	nodes, err := f.rosterFleet.NodeRecords(ctx, read)
	nodes.CaptureStamps, nodes.Removals = nil, nil
	if read.CaptureStamps {
		nodes.CaptureStamps = f.stamps
	}
	if read.Removals {
		nodes.Removals = f.removed
	}
	return nodes, err
}

// SEALING IS NEVER OFF FOR A READ THAT FAILED, whichever of the reads of the fleet's revision
// it was: the company's policy is read by one, and its seats' budget by another.
//
// Mutation: answer that sealing is off where the budget's read fails, and this goes red.
func TestWhicheverReadFailsSealingIsNotKnownRatherThanOff(t *testing.T) {
	t.Parallel()
	fleet, leases := &rosterFleet{memoryFleet: coordmemory.NewFleet()}, coordmemory.New()
	mediaRow("data-a", executordomain.BoxArchiveNeeds()).join(t, fleet)
	sayStamp(t, leases, "data-a", placement.Roles(placement.RoleData, placement.RoleSeats), sandbox.MediaStampVersion)
	e := mediaNode(t, fleet, leases)
	e.router = &estate.Router{}
	failed := 0
	for {
		var read int
		e.backends.Fleet = fleetAnswers{mediaFleet: mediaFleet{rosterFleet: fleet}, asked: func() error {
			if read++; read == failed+1 {
				return errors.New("no answer")
			}
			return nil
		}}
		_, off, err := boxArchives{engine: e}.Sealing(t.Context())
		if read <= failed { // THIS ONE IS READ BY NONE: every read there is has failed once
			if off != "" || err != nil {
				t.Fatalf("with every read answered sealing is off for %q, unknown for %v; want it on", off, err)
			}
			break
		}
		if failed++; off != "" || err == nil {
			t.Errorf("read %d failed: sealing is off for %q, unknown for %v; want it unknown", failed, off, err)
		}
	}
	if failed < 2 {
		t.Fatalf("the premise: the revision is read %d times, want the policy's and the budget's", failed)
	}
}

// fleetAnswers is a [mediaFleet] whose activation pointer does not answer, as asked says of
// each read where it is set, or is ahead revisions past what this node serves.
type fleetAnswers struct {
	mediaFleet
	targetErr error
	asked     func() error
	ahead     int64
}

func (f fleetAnswers) Target(ctx context.Context) (coord.Activation, bool, error) {
	if f.asked != nil {
		if err := f.asked(); err != nil {
			return coord.Activation{}, false, err
		}
	}
	target, found, err := f.mediaFleet.Target(ctx)
	// BOTH, as a later activation has: a node knows its own by the instant.
	target.Epoch, target.At = target.Epoch+f.ahead, target.At.Add(time.Duration(f.ahead)*time.Minute)
	return target, found, cmp.Or(f.targetErr, err)
}

// errListedApart refuses a listing of one class of the register: the gate reads
// the nodes' records in one, which is all its room is counted for.
var errListedApart = errors.New("the gate listed one class of the register by itself")

func (mediaFleet) ReadablePositions(context.Context) ([]coord.NodePositions, []string, error) {
	return nil, nil, errListedApart
}

func (mediaFleet) NodeRemovals(context.Context) ([]coord.NodeRemoval, error) {
	return nil, errListedApart
}

func (f mediaFleet) RecordReadsOf(ctx context.Context, log, node string) (coord.RecordReads, bool, error) {
	if f.readsErr != nil {
		return coord.RecordReads{}, false, f.readsErr
	}
	return f.rosterFleet.RecordReadsOf(ctx, log, node)
}

// unreadablePositions is a fleet whose position register cannot be read.
type unreadablePositions struct{ *rosterFleet }

func (unreadablePositions) NodeRecords(context.Context, coord.NodeRecordsRead) (coord.NodeRecords, error) {
	return coord.NodeRecords{}, errors.New("the store did not answer")
}

// silentPositions is a fleet whose position register answers no read before
// its reader stops waiting.
type silentPositions struct{ *rosterFleet }

func (silentPositions) NodeRecords(ctx context.Context, _ coord.NodeRecordsRead) (coord.NodeRecords, error) {
	<-ctx.Done()
	return coord.NodeRecords{}, ctx.Err()
}

// unlistedNodes is a coordination store whose live nodes cannot be listed.
type unlistedNodes struct{ coord.Backend }

func (unlistedNodes) ListLive(context.Context, coord.Class) ([]coord.Lease, error) {
	return nil, errors.New("the store did not answer")
}

// A TAKE KEEPS THE KEPT BOUND ONLY ONCE EVERY STAMP READER SAYS IT, read in the
// media gate's one pass and only beside media apart: every node that may
// settle a run's row, live on its presence or offline on its record, at
// sandbox.KeptStampVersion. A node at the media's version and not the kept
// bound's keeps media apart at the text bound, naming the first such node; a
// node below media, or readers unread, keep neither.
//
// Mutation: read the kept bound at the media's stamp, answer it without
// media apart, read only live nodes, or name a node out of order.
func TestATakeKeepsTheKeptBoundOnlyOnceEveryStampReaderSaysIt(t *testing.T) {
	t.Parallel()
	kept := sandbox.KeptStampVersion
	data, seats := placement.Roles(placement.RoleData, placement.RoleSeats), placement.Roles(placement.RoleSeats)
	self := mediaRow("data-a", readsAll())
	type presence struct {
		node    string
		roles   placement.RoleSet
		version int
	}
	for name, tc := range map[string]struct {
		live        []presence
		stamps      map[string]int
		apart, keep bool
		below       string
	}{
		"every stamp reader at the kept bound": {live: []presence{{"data-a", data, kept}, {"seats-c", seats, kept}},
			stamps: map[string]int{"seats-x": kept}, apart: true, keep: true},
		"a live node at the media's version": {live: []presence{{"data-a", data, kept}, {"seats-d", seats, 1},
			{"seats-c", seats, 1}}, apart: true, below: "seats-c"},
		"an offline node recorded at the media's version": {live: []presence{{"data-a", data, kept}},
			stamps: map[string]int{"seats-x": 1}, apart: true, below: "seats-x"},
		"a node below media": {live: []presence{{"data-a", data, kept}, {"seats-c", seats, 0}}},
		"readers unread":     {live: []presence{{"data-a", data, kept}, {"data-b", data, kept}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet, leases := &rosterFleet{memoryFleet: coordmemory.NewFleet()}, coordmemory.New()
			self.join(t, fleet)
			for _, p := range tc.live {
				sayStamp(t, leases, p.node, p.roles, p.version)
			}
			read := mediaFleet{rosterFleet: fleet}
			for node, version := range tc.stamps {
				read.stamps = append(read.stamps, coord.CaptureStampRecord{NodeID: node, CaptureStampVersion: version,
					StoredAt: coord.StoredOn[coord.InPositions](time.Now())})
			}
			e := mediaNode(t, fleet, leases)
			e.backends.Fleet = read
			got := mediaPolicy(t, e)
			switch {
			case got.MediaApart != tc.apart || got.KeptBound != tc.keep:
				t.Errorf("media apart %v and the kept bound %v, want %v and %v (%+v)", got.MediaApart,
					got.KeptBound, tc.apart, tc.keep, got)
			case tc.below != "" && !strings.HasPrefix(got.KeptBelow, "node "+tc.below+" says capture stamp version 1,"):
				t.Errorf("the node below the kept bound reads %q, want it to name %s", got.KeptBelow, tc.below)
			case tc.below == "" && got.KeptBelow != "":
				t.Errorf("the kept bound names %q, want no node below it", got.KeptBelow)
			}
		})
	}
}

// A NODE BELOW THE KEPT BOUND IS LOGGED ONCE NAMING IT: takes held to the text
// bound by a stamp reader at the media's version are logged once each time the
// sentence changes, so an operator reads which node to upgrade or retire.
//
// Mutation: log every answer, or share the media line's memory, and it goes
// red.
func TestANodeBelowTheKeptBoundIsLoggedOnceNamingIt(t *testing.T) {
	logs := captureLogs(t)
	fleet, leases := &rosterFleet{memoryFleet: coordmemory.NewFleet()}, coordmemory.New()
	mediaRow("data-a", readsAll()).join(t, fleet)
	sayStamp(t, leases, "seats-c", placement.Roles(placement.RoleSeats), sandbox.MediaStampVersion)
	e := mediaNode(t, fleet, leases)
	for range 2 {
		if got := mediaPolicy(t, e); !got.MediaApart || got.KeptBound || !strings.HasPrefix(got.KeptBelow,
			"node seats-c ") {
			t.Errorf("the policy reads %+v, want media apart at the text bound, seats-c named below it", got)
		}
	}
	var lines []map[string]any
	for _, record := range logs.records(t) {
		if record["msg"] == "executor_session_kept_at_text_bound" {
			lines = append(lines, record)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("logged %d lines for two takes held to the text bound by one node, want one", len(lines))
	}
	if why, _ := lines[0]["why"].(string); !strings.Contains(why, "seats-c") {
		t.Errorf("the line says %q, want it to name seats-c", why)
	}
}

// evictsUnseen has e evict away, a node that reads no media and that nobody sees there, from every log.
func evictsUnseen(t *testing.T, e *Engine, away string) {
	t.Helper()
	s := e.core.Load().log
	row := coord.NodePositions{NodeID: away, At: time.Now().UTC().Add(-time.Hour),
		Domains: map[string]coord.DomainPosition{}}
	for _, running := range identityLogs(t, s) {
		at := running.runner.Committed()
		row.Domains[running.domain.Name()] = coord.DomainPosition{Generation: at.Generation,
			Seq: at.Seq, AppliedThrough: at.Seq, StreamCreatedAt: running.runner.KeyedTo()}
	}
	fieldReader{row: row, reads: readsWithout(executordomain.MediaCaptureNeeds()...)}.join(t, e.backends.Fleet)
	res, err := e.core.Load().gate.Evict(t.Context(), GateRequest{
		Node: away, OpID: statelog.NewOpID(time.Now(), "evict"), By: gateOperator})
	if err != nil || !res.Complete() {
		t.Fatalf("evict %s: %v (%+v)", away, err, res)
	}
	waitUntil(t, 20*time.Second, "the executor log to hold the tombstone", func() bool {
		tombs, _ := logTombstones(t.Context(), e.backends.Store, executordomain.Domain{}, nil, 0, nil)
		return slices.ContainsFunc(tombs, func(tomb statelog.Tombstone) bool { return tomb.NodeID == away })
	})
}

// AN EVICTED READER IS AGED ON THE EXECUTOR LOG'S CLOCK (ADR-0210): a node an
// hour ahead of the log still counts a reader the gate evicted moments ago on
// it, so a reader that does not read media keeps it inline until
// the fence window has passed on the log; and a node that runs no executor log
// reads its clock unread, which uncounts nobody, however old the eviction.
//
// Mutation: age the tombstones on the node's clock, and this is red.
func TestTheMediaGateAgesAnEvictionOnTheExecutorLogsClock(t *testing.T) {
	t.Parallel()
	e, _ := aRunningNode(t)
	const away = "node-away"
	evictsUnseen(t, e, away)

	ahead := func() time.Time { return time.Now().Add(time.Hour) }
	onLog := &Engine{testNode: e.selfNode(), backends: e.backends, clock: ahead}
	onLog.core.Store(e.core.Load())
	blind := &Engine{testNode: e.selfNode(), backends: e.backends, clock: ahead}
	for name, node := range map[string]*Engine{
		"a node an hour ahead of the log": onLog, "a node running no executor log": blind} {
		if got := node.executorMediaReaders(t.Context()); !strings.HasPrefix(got.below, "node "+away+" ") {
			t.Errorf("%s: the media gate answers %+v, want the evicted reader still counted below "+
				"inside the window on the executor log", name, got)
		}
	}
}

// THE HARNESS FILES' GATE IS THREE-VALUED: every log reader saying it reads
// executordomain.HarnessRecordNeeds reads them; one that lacks any is below,
// named; one that has not said is unknown, never below, so its take's files are
// named for what was not known rather than for an older node that is not there.
// A late apply's asks for executordomain.HarnessLateRecordNeeds: a reader that lacks
// only what those add holds back that alone.
//
// Mutation: read a reader that has not said as below, or answer reads past one
// below, and a case goes red.
func TestTheHarnessGateTellsBelowFromUnknown(t *testing.T) {
	t.Parallel()
	needs, late := executordomain.HarnessRecordNeeds(), executordomain.HarnessLateRecordNeeds()
	data := placement.Roles(placement.RoleData, placement.RoleSeats)
	for name, tc := range map[string]struct {
		rows                 []fieldReader
		reads, below, unread bool
		lateReads            bool
	}{
		"every log reader reads them": {rows: []fieldReader{mediaRow("data-a", late),
			mediaRow("data-b", readsAll())}, reads: true, lateReads: true},
		"a log reader that lacks what a late record adds": {rows: []fieldReader{mediaRow("data-a", late),
			mediaRow("data-b", needs)}, reads: true},
		"a log reader that lacks one": {rows: []fieldReader{mediaRow("data-a", late),
			mediaRow("data-b", readsWithout(needs[len(needs)-1]))}, below: true},
		"a log reader that has not said": {rows: []fieldReader{mediaRow("data-a", late),
			mediaRow("data-b", nil)}, unread: true},
		"a log reader that lacks one beside one that has not said": {rows: []fieldReader{mediaRow("data-a", nil),
			mediaRow("data-b", readsWithout(needs[0]))}, below: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet, leases := &rosterFleet{memoryFleet: coordmemory.NewFleet()}, coordmemory.New()
			for _, row := range tc.rows {
				row.join(t, fleet)
			}
			sayStamp(t, leases, "data-a", data, sandbox.MediaStampVersion)
			sayStamp(t, leases, "data-b", data, sandbox.MediaStampVersion)
			e := mediaNode(t, fleet, leases)
			e.backends.Fleet = mediaFleet{rosterFleet: fleet}
			answer := e.executorMediaReaders(t.Context())
			got := answer.harness
			if got.reads != tc.reads || (got.below != "") != tc.below || (got.unread != "") != tc.unread {
				t.Errorf("the gate answers %+v", got)
			}
			if got = answer.late; got.reads != tc.lateReads || (got.below != "") != (!tc.lateReads && !tc.unread) ||
				(got.unread != "") != tc.unread {
				t.Errorf("the late gate answers %+v", got)
			}
		})
	}
}
