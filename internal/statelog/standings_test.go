package statelog_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// gateLine is one gate record as a case writes it: who wrote it, in which generation, about
// whom, and whether it evicts or readmits. One that opens is a generation record instead.
type gateLine struct {
	writer string
	gen    uint32
	node   string
	evicts bool
	opens  bool

	// carries is whom a generation record brings as evicted, and from and through what its
	// opener's rows went through ([statelog.Decided]).
	carries string
	carried time.Time // the eviction's instant, zero for one of long before
	lost    bool
	from    []uint32
	through []uint32
	since   uint64
	stands  *statelog.PeerStands

	// plain is a record that is neither.
	plain bool

	// broken is one about node that nobody can read.
	broken bool
}

func evictsNode(writer, node string) gateLine {
	return gateLine{writer: writer, gen: 1, node: node, evicts: true}
}

func readmitsNode(writer, node string) gateLine {
	return gateLine{writer: writer, gen: 1, node: node}
}

// gateLog is a log of those records, the first at 1, each stored a second after the one
// before ([reanchorLog.At]).
func gateLog(lines ...gateLine) *reanchorLog { return gateLogLate(0, lines...) }

// gateLogLate is gateLog with each record stored that much later.
func gateLogLate(late time.Duration, lines ...gateLine) *reanchorLog {
	log := newReanchorLog(nil)
	log.late = late
	for i, l := range lines {
		if l.plain {
			log.put(probePrefix+".row."+l.writer, fmt.Sprintf("op-%d", i), []byte(fmt.Sprintf(`{"gen":%d,"writer":%q}`, l.gen, l.writer)))
			continue
		}
		if l.broken {
			log.put(probePrefix+".eviction."+l.node, fmt.Sprintf("op-%d", i), []byte("{"))
			continue
		}
		if l.opens {
			facts := statelog.GenerationFacts{Generation: l.gen, Writer: l.writer,
				Inputs: statelog.ReanchorInputs{Through: l.from}, Gates: statelog.DecidedGates{Through: l.through, Since: l.since}}
			if l.carries != "" {
				facts.Gates.Evicted = []statelog.CarriedEviction{{Node: l.carries, By: "ops", Lost: l.lost,
					At: cmp.Or(l.carried, reanchorCreated.Add(-time.Hour))}}
			}
			rec, _, _ := probeGeneration{keeps: true}.GenerationRecord(facts)
			log.put(probePrefix+"."+rec.Subject.String(), rec.OpID, rec.Payload)
			continue
		}
		stands, _ := json.Marshal(l.stands)
		log.put(probePrefix+".eviction."+l.node, fmt.Sprintf("op-%d", i),
			[]byte(fmt.Sprintf(`{"gen":%d,"writer":%q,"evicts":%t,"stands":%s}`, l.gen, l.writer, l.evicts, stands)))
	}
	return log
}

// rowsAt are rows whose checkpoint is generation 3 at seq, on the stream created at created,
// that name the first read records of the live one's log as read.
func rowsAt(t *testing.T, seq uint64, created time.Time, read int) store.ReplicatedHandle {
	t.Helper()
	_, estate := reanchorStore(t)
	seedCursor(t, estate, probeStream, statelog.Position{Stream: probeStream, Generation: 3, Seq: seq}, created)
	for i := 1; i <= read; i++ {
		placeCursor(t, estate, `INSERT INTO statelog_consumed (stream, position, stored_at, gate) VALUES (?, ?, ?, 1)`,
			probeStream, statelog.Position{Stream: probeStream, Generation: 3, Seq: uint64(i)}.Packed(),
			store.EncodeTime(reanchorCreated.Add(time.Duration(i)*time.Second)))
	}
	return estate
}

// said is the standing of node by the log, or that the rows answer.
func said(t *testing.T, s *statelog.Standings, node string) string {
	t.Helper()
	evicted, found, err := s.Evicted(t.Context(), node)
	if err != nil {
		t.Fatalf("Evicted(%s): %v", node, err)
	}
	since, err := s.EvictedAt(t.Context(), node)
	if err != nil || since.IsZero() == evicted {
		t.Fatalf("%s is evicted %v, since %v (%v)", node, evicted, since, err)
	}
	switch {
	case !found:
		return "the rows'"
	case evicted:
		return "evicted"
	}
	return "readmitted"
}

// listingProbe is the evicting probe whose rows can be asked whom they hold evicted: nobody.
type listingProbe struct{ evictingProbe }

func (listingProbe) Evictions(context.Context, store.ReplicatedReader) ([]statelog.EvictionRow, error) {
	return nil, nil
}

// AN EVICTION LETS A NODE PAST A PEER ONLY WHILE BOTH THE LOG AND THE REGISTER SAY THAT THE
// PEER DID NOTHING SINCE. The rows here stand at generation 3 and have read the whole log, so an
// eviction they applied themselves is judged as one they never read is.
//
// Mutations: ask the log alone, or the register alone; take an eviction that names no standing;
// take the rows' word once the log lost the record; skip the match for one the rows read; take
// a peer whose row is gone for one that never stood past these rows. Of a damaged peer: hold what it
// last read to the very place named; not to that sequence, its generation, its instant or its log; take
// no instant named for none to hold it to, or none of its own for one before it; ask nothing of what it wrote since, or of a generation that
// it opened for nothing.
func TestAnEvictionLetsNobodyPastAPeerThatWentOn(t *testing.T) {
	t.Parallel()
	stood := statelog.PeerStands{StreamCreatedAt: reanchorCreated, Generation: 4, Seq: 1, StoredAt: reanchorCreated.Add(time.Second)}
	moved, taken := stood, stood
	moved.Seq, taken.StoredAt = 2, reanchorCreated.Add(2*time.Second)
	placed := func(gen uint32, seq uint64, after time.Duration) statelog.PeerStands {
		return statelog.PeerStands{StreamCreatedAt: reanchorCreated, Generation: gen, Seq: seq, StoredAt: reanchorCreated.Add(after)}
	}
	lastRead := func(gen uint32, seq uint64, after time.Duration) statelog.PeerStands {
		at := placed(gen, seq, after)
		at.LastRead = true
		return at
	}
	// Its checkpoint on a read's barrier, two records past the last one it consumed, and with a generation record yet to consume.
	barrier, below, untimed, opener, passed := placed(4, 3, 3*time.Second), placed(4, 2, time.Second), placed(4, 3, 0), stood, placed(4, 2, 2*time.Second)
	here := placed(3, 2, 2*time.Second)
	untimed.StoredAt = time.Time{}
	opener.OpenerSeq, opener.OpenerStoredAt = 5, reanchorCreated.Add(5*time.Second)
	passed.OpenerSeq, passed.OpenerStoredAt = opener.OpenerSeq, opener.OpenerStoredAt
	elsewhere, nameless := lastRead(4, 1, time.Second), lastRead(4, 1, 0)
	nameless.StoredAt = time.Time{}
	elsewhere.StreamCreatedAt = reanchorCreated.Add(-time.Hour)
	names := func(at *statelog.PeerStands) gateLine {
		return gateLine{writer: "node-a", gen: 3, node: "node-b", evicts: true, stands: at}
	}
	theirs := gateLine{writer: "node-b", gen: 4, opens: true, from: []uint32{3}, through: []uint32{3}}
	for name, tc := range map[string]struct {
		lines []gateLine
		row   statelog.PeerStands
		trim  []uint64
		rows  bool
		below uint64
		gone  bool
	}{
		"nothing since":                                  {lines: []gateLine{names(&stood)}, row: stood, gone: true},
		"nothing since, and the rows read it":            {lines: []gateLine{names(&stood)}, row: stood, rows: true, gone: true},
		"it applied another record":                      {lines: []gateLine{names(&stood)}, row: moved},
		"it did, and the rows read the gate":             {lines: []gateLine{names(&stood)}, row: moved, rows: true},
		"it holds another at that sequence":              {lines: []gateLine{names(&stood)}, row: taken},
		"its row is gone":                                {lines: []gateLine{names(&stood)}},
		"its row is gone, and the rows read it":          {lines: []gateLine{names(&stood)}, rows: true},
		"an older build's eviction":                      {lines: []gateLine{names(nil)}, row: stood},
		"it had no row, and has none":                    {lines: []gateLine{theirs, names(&statelog.PeerStands{})}, gone: true},
		"it had no row, and has one":                     {lines: []gateLine{theirs, names(&statelog.PeerStands{})}, row: stood},
		"evicted before its record, that opened nothing": {lines: []gateLine{names(&statelog.PeerStands{}), theirs}, gone: true},
		"it wrote since":                                 {lines: []gateLine{names(&stood), evictsNode("node-b", "node-c")}, row: stood},
		"it wrote since, and its row is late":            {lines: []gateLine{names(&stood), {writer: "node-b", gen: 4, plain: true}}, row: stood},
		"it wrote only above this node's record":         {lines: []gateLine{names(&stood), {writer: "node-b", gen: 4, plain: true}}, row: stood, below: 2, gone: true},
		"it was readmitted by one evicted":               {lines: []gateLine{evictsNode("node-a", "node-c"), names(&stood), readmitsNode("node-c", "node-b")}, row: stood},
		"it was evicted again since it wrote":            {lines: []gateLine{names(&stood), evictsNode("node-b", "node-c"), names(&moved)}, row: moved, gone: true},
		"the log lost the record the rows read":          {lines: []gateLine{names(&stood), evictsNode("node-c", "node-d")}, trim: []uint64{1}, row: stood, rows: true},
		"nobody evicted it":                              {lines: []gateLine{evictsNode("node-a", "node-c")}, row: stood},
		"damaged, and it had read nothing since":         {lines: []gateLine{names(&barrier)}, row: lastRead(4, 1, time.Second), gone: true},
		"damaged, its generation record unread":          {lines: []gateLine{names(&opener)}, row: lastRead(4, 1, time.Second), gone: true},
		"damaged, and it read none of that generation":   {lines: []gateLine{names(&passed)}, row: lastRead(3, 2, 2*time.Second), gone: true},
		"damaged, and its eviction names no instant":     {lines: []gateLine{names(&untimed)}, row: lastRead(4, 1, time.Second), gone: true},
		"damaged, and it read one stored after that":     {lines: []gateLine{names(&untimed)}, row: lastRead(4, 1, 2*time.Second)},
		"damaged, and its row names no instant":          {lines: []gateLine{names(&barrier)}, row: nameless},
		"evicted beside that row":                        {lines: []gateLine{names(&nameless)}, row: nameless, gone: true},
		"damaged, and it had read on":                    {lines: []gateLine{names(&barrier)}, row: lastRead(4, 4, 3*time.Second)},
		"damaged, and it had read a generation on":       {lines: []gateLine{names(&barrier)}, row: lastRead(5, 1, 3*time.Second)},
		"damaged, and it read those sequences anew":      {lines: []gateLine{names(&barrier)}, row: lastRead(4, 2, 4*time.Second)},
		"damaged, and it had read another log":           {lines: []gateLine{names(&barrier)}, row: elsewhere},
		"damaged, and it opened a generation since": {lines: []gateLine{names(&barrier), {writer: "node-b", gen: 5, opens: true, from: []uint32{4}, through: []uint32{4}}},
			row: lastRead(4, 1, time.Second)},
		"damaged, and it opened one past these rows since": {lines: []gateLine{names(&here), {writer: "node-b", gen: 4, opens: true, from: []uint32{3}, through: []uint32{3}}},
			row: lastRead(3, 1, time.Second)},
		"it opened one past these rows since": {lines: []gateLine{names(&here), {writer: "node-b", gen: 4, opens: true, from: []uint32{3}, through: []uint32{3}}},
			row: placed(4, 2, 2*time.Second)},
		"damaged, and it wrote since":                 {lines: []gateLine{names(&barrier), {writer: "node-b", gen: 4, plain: true}}, row: lastRead(4, 1, time.Second)},
		"its row reads, and is below the place named": {lines: []gateLine{names(&barrier)}, row: below},
		"one that never stood past these rows": {lines: []gateLine{names(nil)}, rows: true, gone: true,
			row: statelog.PeerStands{StreamCreatedAt: reanchorCreated, Generation: 3, Seq: 9}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			log := gateLog(tc.lines...)
			log.forget(tc.trim...)
			seq, newest := uint64(0), 0
			var d statelog.Domain = listingProbe{}
			if tc.rows {
				seq, newest, d = 9, 9, holdingProbe{}
			}
			s := standingsOn(t, d, log, rowsAt(t, seq, reanchorCreated, newest).Reader())
			gone, err := s.Gone(t.Context(), "node-b", statelog.Register{Walks: &statelog.GoneWalks{},
				Stands: func(context.Context, string) (statelog.PeerStands, error) { return tc.row, nil }}, tc.below)
			if err != nil || gone != tc.gone {
				t.Errorf("node-b is gone: %v (%v), want %v", gone, err, tc.gone)
			}
		})
	}
	// A ROW THAT CAN'T BE READ takes no eviction back, and only what the log says since does. A reanchor goes by the same, as past
	// a row that reads as the eviction names it.
	for name, tc := range map[string]struct {
		lines []gateLine
		gone  bool
	}{
		"nothing since":                 {[]gateLine{theirs, names(&stood)}, true},
		"evicted beside that row":       {[]gateLine{theirs, names(nil)}, true},
		"it wrote since":                {[]gateLine{theirs, names(&stood), evictsNode("node-b", "node-c")}, false},
		"it was readmitted by one gone": {[]gateLine{theirs, evictsNode("node-a", "node-c"), names(&stood), readmitsNode("node-c", "node-b")}, false},
		"nobody evicted it":             {[]gateLine{theirs}, false},
	} {
		s := standingsOn(t, listingProbe{}, gateLog(tc.lines...), rowsAt(t, 0, reanchorCreated, 0).Reader())
		register := statelog.Register{Walks: &statelog.GoneWalks{}, Stands: func(context.Context, string) (statelog.PeerStands, error) {
			return statelog.PeerStands{}, fmt.Errorf("node-b's row: %w", coord.ErrPositionsUnreadable)
		}}
		if gone, err := s.Gone(t.Context(), "node-b", register, 0); err != nil || gone != tc.gone {
			t.Errorf("beside a row that can't be read, %s: node-b is gone: %v (%v), want %v", name, gone, err, tc.gone)
		}
		register.Passing = true
		as := statelog.Register{Passing: true, Walks: &statelog.GoneWalks{}, Stands: func(context.Context, string) (statelog.PeerStands, error) { return stood, nil }}
		want, err := s.Gone(t.Context(), "node-b", as, 0)
		if err != nil {
			t.Fatal(err)
		}
		if gone, err := s.Gone(t.Context(), "node-b", register, 0); err != nil || name != "evicted beside that row" && gone != want || gone && !tc.gone {
			t.Errorf("to a reanchor beside that row, %s: node-b is gone: %v (%v), want %v", name, gone, err, want)
		}
	}
	unread := errors.New("the register can't be read")
	s := standingsOn(t, listingProbe{}, gateLog(names(&stood)), rowsAt(t, 0, reanchorCreated, 0).Reader())
	if gone, err := s.Gone(t.Context(), "node-b", statelog.Register{
		Stands: func(context.Context, string) (statelog.PeerStands, error) { return statelog.PeerStands{}, unread }}, 0); gone || !errors.Is(err, unread) {
		t.Errorf("over a register nobody can read node-b is gone: %v, %v, want that error", gone, err)
	}
}

// NOR DOES AN EVICTION LET A REANCHOR PAST A PEER THAT READ WHAT THE LOG LOST SINCE, in these rows' generation or in one before it: nobody
// had given that up. It does past one that holds nothing of the kind. The rows read records 1 and 2 of another line than the log's,
// whose records are each stored half a second later, and a read's barrier last.
//
// Mutations: ask about one whose record the log holds; whose place a trim took; whose record these rows hold; about none of an earlier
// generation, or none where the log begins; about one of another log; about what it held at its eviction; ask where no reanchor does.
func TestAReanchorAsksAboutWhatAnEvictedPeerReadSince(t *testing.T) {
	t.Parallel()
	at := func(gen uint32, seq uint64, after time.Duration) statelog.PeerStands {
		return statelog.PeerStands{StreamCreatedAt: reanchorCreated, Generation: gen, Seq: seq, StoredAt: reanchorCreated.Add(after)}
	}
	before, lost := at(3, 1, time.Second), at(3, 3, 3200*time.Millisecond)
	elsewhere, damaged := lost, lost
	damaged.LastRead = true
	elsewhere.StreamCreatedAt = reanchorCreated.Add(-time.Hour)
	for name, tc := range map[string]struct {
		had, row statelog.PeerStands // as its eviction names it, and now
		trim     []uint64
		serves   bool // nobody re-anchors
		wrote    bool // since its eviction
		gone     bool
	}{
		"it read what the log lost":           {had: before, row: lost},
		"the same, and no reanchor asks":      {had: before, row: lost, serves: true, gone: true},
		"it had read that at its eviction":    {had: lost, row: lost, gone: true},
		"and it wrote since":                  {had: lost, row: lost, wrote: true, gone: true},
		"damaged since, and it wrote":         {had: at(3, 4, 3300*time.Millisecond), row: damaged, wrote: true, gone: true},
		"the log holds its record":            {had: before, row: at(3, 3, 3500*time.Millisecond), gone: true},
		"a trim took its place":               {had: before, row: lost, trim: []uint64{1, 2, 3}, gone: true},
		"a trim took all before its place":    {had: before, row: lost, trim: []uint64{1, 2}},
		"what it read is of another log":      {had: before, row: elsewhere, gone: true},
		"these rows hold its record":          {had: before, row: at(3, 2, 2*time.Second), gone: true},
		"it read that a generation back":      {had: before, row: at(2, 3, 3200*time.Millisecond)},
		"that one, and these rows hold it":    {had: before, row: at(2, 2, 2*time.Second), gone: true},
		"that one, and a trim took its place": {had: before, row: at(2, 3, 3200*time.Millisecond), trim: []uint64{1, 2, 3}, gone: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			other := gateLine{writer: "node-a", gen: 3, plain: true}
			lines := []gateLine{other, other, other, {writer: "node-a", gen: 3, node: "node-b", evicts: true, stands: &tc.had}}
			if tc.wrote {
				lines = append(lines, gateLine{writer: "node-b", gen: 3, plain: true})
			}
			log := gateLogLate(500*time.Millisecond, lines...)
			log.forget(tc.trim...)
			rows := rowsAt(t, 3, reanchorCreated, 2) // up to the trim, or no eviction above it counts
			placeCursor(t, rows, probeDDL)           // what else says which records they hold
			s := standingsOn(t, listingProbe{}, log, rows.Reader())
			gone, err := s.Gone(t.Context(), "node-b", statelog.Register{Passing: !tc.serves, Walks: &statelog.GoneWalks{},
				Stands: func(context.Context, string) (statelog.PeerStands, error) { return tc.row, nil }}, 0)
			if err != nil || gone != tc.gone {
				t.Errorf("%s: node-b is gone: %v (%v), want %v", name, gone, err, tc.gone)
			}
		})
	}
}

// rowsEvictProbe is the evicting probe whose rows hold that eviction.
type rowsEvictProbe struct {
	evictingProbe
	row statelog.EvictionRow
}

func (p rowsEvictProbe) Evictions(context.Context, store.ReplicatedReader) ([]statelog.EvictionRow, error) {
	return []statelog.EvictionRow{p.row}, nil
}

// NOR DOES A PLACE THAT THE LOG DOESN'T NAME make it one: where a reanchor brought the eviction along, these rows' own word on when that
// was says whether the peer read on.
//
// Mutations: ask about each that was brought along; about none.
func TestAReanchorAsksWhatAPeerReadSinceAnEvictionBroughtAlong(t *testing.T) {
	t.Parallel()
	row := statelog.PeerStands{StreamCreatedAt: reanchorCreated, Generation: 2, Seq: 3, StoredAt: reanchorCreated.Add(3200 * time.Millisecond)}
	for name, tc := range map[string]struct {
		from  uint64 // of generation 2
		after time.Duration
		gone  bool
	}{
		"it read nothing since": {5, 4 * time.Second, true},
		"it read on":            {2, 2500 * time.Millisecond, false},
	} {
		at := reanchorCreated.Add(tc.after)
		other := gateLine{writer: "node-a", gen: 3, plain: true}
		log := gateLogLate(500*time.Millisecond, other, gateLine{writer: "node-a", gen: 3, opens: true, from: []uint32{2}, through: []uint32{2},
			carries: "node-b", carried: at, lost: true, since: 1}, other)
		rows := rowsAt(t, 3, reanchorCreated, 1)
		placeCursor(t, rows, probeDDL)
		s := standingsOn(t, rowsEvictProbe{row: statelog.EvictionRow{NodeID: "node-b", By: "ops", At: at,
			From: uint64(statelog.Position{Stream: probeStream, Generation: 2, Seq: tc.from}.Packed())}}, log, rows.Reader())
		gone, err := s.Gone(t.Context(), "node-b", statelog.Register{Passing: true, Walks: &statelog.GoneWalks{},
			Stands: func(context.Context, string) (statelog.PeerStands, error) { return row, nil }}, 0)
		if err != nil || gone != tc.gone {
			t.Errorf("%s: node-b is gone: %v (%v), want %v", name, gone, err, tc.gone)
		}
	}
}

// THE SAME WHERE THE LOG WAS DELETED AND BUILT AGAIN, which lost every record and the eviction with them. What these rows hold of
// that says whether the peer read on: they went through all that came before it. These rows stand at 4 of generation 3 on the
// deleted log, and name 1 and 2 of it.
//
// Mutations: ask about nobody there; about one that read nothing since; go by its number alone, though it's of an earlier
// generation or another record stands there; ask about one of another log; about one whose record these rows hold.
func TestAReanchorAsksWhatAnEvictedPeerReadOfADeletedLog(t *testing.T) {
	t.Parallel()
	deleted := reanchorCreated.Add(-time.Hour)
	at := func(gen uint32, seq uint64, second int) statelog.PeerStands {
		return statelog.PeerStands{StreamCreatedAt: deleted, Generation: gen, Seq: seq, StoredAt: reanchorCreated.Add(time.Duration(second) * time.Second)}
	}
	evicts := func(gen uint32, seq uint64) statelog.EvictionRow {
		return statelog.EvictionRow{NodeID: "node-b", By: "ops", At: reanchorCreated.Add(time.Duration(seq) * time.Second),
			From: uint64(statelog.Position{Stream: probeStream, Generation: gen, Seq: seq}.Packed())}
	}
	elsewhere := at(3, 5, 5)
	elsewhere.StreamCreatedAt = deleted.Add(-time.Hour)
	for name, tc := range map[string]struct {
		evicted statelog.EvictionRow
		row     statelog.PeerStands
		serves  bool // nobody re-anchors
		gone    bool
	}{
		"it read on":                                            {evicted: evicts(3, 2), row: at(3, 5, 5)},
		"the same, and no reanchor asks":                        {evicted: evicts(3, 2), row: at(3, 5, 5), serves: true, gone: true},
		"it read nothing since":                                 {evicted: evicts(3, 4), row: at(3, 3, 3), gone: true},
		"its number is lower, on a record stored since":         {evicted: evicts(3, 4), row: at(3, 3, 9)},
		"its eviction came along from a generation before":      {evicted: evicts(2, 9), row: at(3, 5, 5)},
		"it stands a generation back, by then":                  {evicted: evicts(3, 4), row: at(2, 9, 3), gone: true},
		"it stands a generation back, on a record stored since": {evicted: evicts(3, 4), row: at(2, 9, 9)},
		"it read on, and these rows hold its record":            {evicted: evicts(3, 1), row: at(3, 2, 2), gone: true},
		"it read on, on a log that was deleted before that one": {evicted: evicts(3, 2), row: elsewhere, gone: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rows := rowsAt(t, 4, deleted, 2)
			placeCursor(t, rows, probeDDL)
			s := standingsOn(t, rowsEvictProbe{row: tc.evicted}, gateLog(), rows.Reader())
			gone, err := s.Gone(t.Context(), "node-b", statelog.Register{Passing: !tc.serves, Walks: &statelog.GoneWalks{},
				Stands: func(context.Context, string) (statelog.PeerStands, error) { return tc.row, nil }}, 0)
			if err != nil || gone != tc.gone {
				t.Errorf("%s: node-b is gone: %v (%v), want %v", name, gone, err, tc.gone)
			}
		})
	}
}

// A RESTORE GIVES THE SEQUENCES READ BEFORE IT TO OTHER RECORDS, so what was read of the log
// says nothing of them: the peer wrote below where the last question ended.
//
// Mutations: go on from there though the log ends before it; though another record is in its
// place.
func TestAPeerIsLookedForAgainOnceTheLogIsRestored(t *testing.T) {
	t.Parallel()
	stood := statelog.PeerStands{StreamCreatedAt: reanchorCreated, Generation: 4, Seq: 1, StoredAt: reanchorCreated.Add(time.Second)}
	other := gateLine{writer: "node-c", gen: 4, plain: true}
	for name, since := range map[string][]string{
		"it ends before the last record read": {"node-b"},
		"another is in that one's place":      {"node-b", "node-c"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			log := gateLog(gateLine{writer: "node-a", gen: 3, node: "node-b", evicts: true, stands: &stood}, other, other)
			register := statelog.Register{Walks: &statelog.GoneWalks{},
				Stands: func(context.Context, string) (statelog.PeerStands, error) { return stood, nil }}
			rows := rowsAt(t, 0, reanchorCreated, 0).Reader()
			asked := func(want bool) {
				t.Helper()
				if gone, err := standingsOn(t, listingProbe{}, log, rows).Gone(t.Context(), "node-b", register, 0); err != nil || gone != want {
					t.Errorf("node-b is gone: %v (%v), want %v", gone, err, want)
				}
			}
			asked(true)
			log.forget(2, 3)
			log.mu.Lock()
			log.seq, log.late = 1, time.Hour
			log.mu.Unlock()
			for i, writer := range since {
				log.put(probePrefix+".row."+writer, fmt.Sprintf("since-%d", i), []byte(fmt.Sprintf(`{"gen":4,"writer":%q}`, writer)))
			}
			asked(false)
		})
	}
}

// evictedProbe is the evicting probe whose rows hold node-b evicted at that instant.
type evictedProbe struct {
	evictingProbe
	at time.Time
}

func (p evictedProbe) Evictions(context.Context, store.ReplicatedReader) ([]statelog.EvictionRow, error) {
	return []statelog.EvictionRow{{NodeID: "node-b", By: "ops", At: p.at}}, nil
}

// A ROW THAT GOES BAD TAKES NOTHING BACK THAT IT SHOWED: the eviction it spoke against lets nobody past its node, by whichever
// record or rows that eviction is known, until the row reads again and a beat took it back. Another eviction does. Who asks beside the
// beat takes nothing back: its answer may rest on a row from before the one that showed it.
//
// Mutations: remember nothing; take it back with every answer; know the eviction by its sequence; compare the instants to the
// microsecond; hold it against every eviction.
func TestAnEvictionItsNodesRowSpokeAgainstStaysSoWhileThatRowCantBeRead(t *testing.T) {
	t.Parallel()
	stood := statelog.PeerStands{StreamCreatedAt: reanchorCreated, Generation: 3, Seq: 1, StoredAt: reanchorCreated.Add(time.Second)}
	wentOn, further := stood, stood
	wentOn.Generation, further.Generation = 4, 5
	late := 1500 * time.Microsecond
	first := reanchorCreated.Add(time.Second + late)
	names := func(at *statelog.PeerStands) gateLine {
		return gateLine{writer: "node-a", gen: 3, node: "node-b", evicts: true, stands: at}
	}
	carries := gateLine{writer: "node-c", gen: 5, opens: true, from: []uint32{3}, through: []uint32{3}, carries: "node-b", carried: first}
	unread := fmt.Errorf("node-b's row: %w", coord.ErrPositionsUnreadable)
	log := func(trim []uint64, lines ...gateLine) *reanchorLog {
		l := gateLogLate(late, lines...)
		l.forget(trim...)
		return l
	}
	rowsHold := evictedProbe{at: first.Truncate(time.Millisecond)}
	for name, tc := range map[string]struct {
		was  *statelog.PeerStands // where the eviction has it, stood where nil
		row  statelog.PeerStands  // as it last read
		then *reanchorLog         // the log once it can't be read
		by   statelog.Domain      // and whose rows
		read int                  // how much of that log they read
		beat bool                 // a beat took it back by that row
		gone bool
	}{
		"it went on":                             {row: wentOn, then: log(nil, names(&stood)), by: listingProbe{}},
		"it went on, and these rows read that":   {row: wentOn, then: log(nil, names(&stood)), by: rowsHold, read: 1},
		"it did, and the log lost the eviction":  {row: wentOn, then: log([]uint64{1}, names(&stood), evictsNode("node-c", "node-d")), by: rowsHold, read: 1},
		"it did, and a third node carries it on": {row: wentOn, then: log([]uint64{1}, names(&stood), carries), by: listingProbe{}},
		"it did, and is evicted again":           {row: wentOn, then: log(nil, names(&stood), names(nil)), by: listingProbe{}, gone: true},
		"readmitted and evicted again since": {row: wentOn, then: log(nil, names(&stood), readmitsNode("node-a", "node-b"), names(nil)),
			by: listingProbe{}, gone: true},
		"it is as the eviction names it":  {row: stood, then: log(nil, names(&stood)), by: listingProbe{}, beat: true, gone: true},
		"it is so again, past these rows": {was: &wentOn, row: wentOn, then: log(nil, names(&wentOn)), by: listingProbe{}, beat: true, gone: true},
		"somebody asked by an older row":  {row: stood, then: log(nil, names(&stood)), by: listingProbe{}},
		"by an older one past these rows": {was: &wentOn, row: wentOn, then: log(nil, names(&wentOn)), by: listingProbe{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			was := cmp.Or(tc.was, &stood)
			row, rowErr := further, error(nil)
			register := statelog.Register{Walks: &statelog.GoneWalks{}, Against: &statelog.SpokeAgainst{},
				Stands: func(context.Context, string) (statelog.PeerStands, error) { return row, rowErr }}
			asked := func(when string, d statelog.Domain, log *reanchorLog, read int, want bool) {
				t.Helper()
				s := standingsOn(t, d, log, rowsAt(t, uint64(read), reanchorCreated, 0).Reader())
				if gone, err := s.Gone(t.Context(), "node-b", register, 0); err != nil || gone != want {
					t.Errorf("%s node-b is gone: %v (%v), want %v", when, gone, err, want)
				}
			}
			asked("beside a row that shows it went on", listingProbe{}, log(nil, names(was)), 0, false)
			row = tc.row
			asked("as the row last read", listingProbe{}, log(nil, names(was)), 0, tc.row == *was)
			if tc.beat {
				register.Against.Forget(listingProbe{}.Stream().Name, "node-b")
			}
			row, rowErr = statelog.PeerStands{}, unread
			asked("once the row can't be read", tc.by, tc.then, tc.read, tc.gone)
		})
	}
}

// A ROW THAT HAS ITS NODE NOWHERE SPEAKS AGAINST NO EVICTION, whatever it says that the node had read once: it is as one that is gone.
//
// Mutation: go by all that the row says.
func TestARowWithoutAPlaceSpeaksAgainstNoEviction(t *testing.T) {
	t.Parallel()
	stood := statelog.PeerStands{StreamCreatedAt: reanchorCreated, Generation: 4, Seq: 1, StoredAt: reanchorCreated.Add(time.Second)}
	evicted := gateLog(gateLine{writer: "node-a", gen: 3, node: "node-b", evicts: true, stands: &stood})
	row, rowErr := statelog.PeerStands{Row: &statelog.RowSaid{Stood: statelog.RowStood{StreamCreatedAt: reanchorCreated, Generation: 4, Seq: 9}}}, error(nil)
	register := statelog.Register{Walks: &statelog.GoneWalks{}, Against: &statelog.SpokeAgainst{},
		Stands: func(context.Context, string) (statelog.PeerStands, error) { return row, rowErr }}
	s := standingsOn(t, listingProbe{}, evicted, rowsAt(t, 0, reanchorCreated, 0).Reader())
	if gone, err := s.Gone(t.Context(), "node-b", register, 0); err != nil || gone {
		t.Fatalf("the premise: beside a row that has it nowhere node-b, which stood past these rows, is gone: %v (%v)", gone, err)
	}
	row, rowErr = statelog.PeerStands{}, coord.ErrPositionsUnreadable
	if gone, err := s.Gone(t.Context(), "node-b", register, 0); err != nil || !gone {
		t.Errorf("once that row can't be read node-b is gone: %v (%v), want its eviction to stand", gone, err)
	}
}

// WHAT A REANCHOR TOOK OVER UNREAD IS NAMED BY THE ROWS, record by record, so that no clock
// decides it: these stand past an eviction the broker stored after everything they read. The
// list is part of the rows, so a node that takes them answers the same.
//
// Mutations: ask the broker's instant instead; take a record by its sequence alone; read an empty
// list as one that isn't known.
func TestWhatAReanchorTookOverIsReadAsTaken(t *testing.T) {
	t.Parallel()
	at := reanchorCreated.Add(2 * time.Second)
	for name, tc := range map[string]struct{ list, want string }{
		"named":                {list: fmt.Sprintf(`[{"seq":2,"stored_at":%d}]`, store.EncodeTime(at)), want: "the rows'"},
		"another in its place": {list: fmt.Sprintf(`[{"seq":2,"stored_at":%d}]`, store.EncodeTime(at.Add(time.Second))), want: "evicted"},
		"none taken over":      {list: `[]`, want: "evicted"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			estate := rowsAt(t, 2, reanchorCreated, 1)
			placeReanchor(t, estate, 3, 2, 0, statelog.Opener{})
			placeCursor(t, estate, `UPDATE statelog_reanchored SET taken_over = ?`, tc.list)
			log := gateLog(evictsNode("node-c", "node-a"), evictsNode("node-c", "node-b"))
			if got := said(t, standingsOn(t, listingProbe{}, log, estate.Reader()), "node-b"); got != tc.want {
				t.Errorf("node-b's standing is %s, want %s", got, tc.want)
			}
		})
	}
}

// holdingProbe is the evicting probe whose rows hold node-b evicted.
type holdingProbe struct{ evictingProbe }

func (holdingProbe) Evictions(context.Context, store.ReplicatedReader) ([]statelog.EvictionRow, error) {
	return []statelog.EvictionRow{{NodeID: "node-b", By: "ops", At: reanchorCreated.Add(time.Second)}}, nil
}

// THE ROWS ANSWER FOR A GATE THEY SETTLED, and the log for every other.
//
// The last record on a node's eviction subject can apply nowhere, its writer evicted before
// it or its generation abandoned. A node standing on the log drops it, so taking the log's
// word there says of a counted node that it is out, also to a node that has yet to read it.
// A node a peer re-anchored past must go by it: that is how it evicts the peer that evicted
// it first.
//
// Mutations: take the log's word though the rows read it; judge a gate read by its position
// alone; ask no reanchor; ask one of a log built again; let the rows answer until the record
// that opened their own generation is read; take an unread gate whatever its writer's standing;
// ask that of a peer passed too; take there a void gate; place one behind what the trim took.
func TestTheRowsAnswerForAGateTheySettled(t *testing.T) {
	t.Parallel()
	live, deleted := reanchorCreated, reanchorCreated.Add(-time.Hour)
	mutual := []gateLine{evictsNode("node-a", "node-b"), evictsNode("node-b", "node-a")}
	passed := []gateLine{{writer: "node-a", gen: 4, opens: true, from: []uint32{3}, through: []uint32{3}},
		{writer: "node-a", gen: 4, node: "node-b", evicts: true}, {writer: "node-b", gen: 3, node: "node-a", evicts: true}}
	barred := []gateLine{passed[0], {writer: "node-c", gen: 3, node: "node-b", evicts: true}, passed[2]}
	abandoned := []gateLine{{writer: "node-b", gen: 2, node: "node-a", evicts: true}}
	for name, tc := range map[string]struct {
		lines     []gateLine
		trim      []uint64
		rows      func(t *testing.T) store.ReplicatedHandle
		reanchors bool
		want      string
	}{
		"no rows":                             {lines: mutual, want: "the rows'"},
		"no rows, on a log that was trimmed":  {lines: mutual, trim: []uint64{1}, want: "evicted"},
		"no rows, by what a reanchor carried": {lines: []gateLine{{writer: "node-z", gen: 3, opens: true, carries: "node-a"}}, want: "evicted"},
		"rows that read it": {lines: mutual, want: "the rows'",
			rows: func(t *testing.T) store.ReplicatedHandle { return rowsAt(t, 2, live, 2) }},
		"rows that have yet to read it": {lines: mutual, want: "the rows'",
			rows: func(t *testing.T) store.ReplicatedHandle { return rowsAt(t, 1, live, 1) }},
		"rows a peer re-anchored past": {lines: passed, want: "evicted",
			rows: func(t *testing.T) store.ReplicatedHandle { return rowsAt(t, 0, live, 0) }},
		"rows a peer re-anchored past, by a gate of a node evicted before": {lines: barred, want: "readmitted",
			rows: func(t *testing.T) store.ReplicatedHandle { return rowsAt(t, 0, live, 0) }},
		"rows a peer re-anchored past, by a gate that record makes void": {want: "readmitted",
			lines: []gateLine{{writer: "node-b", gen: 5, opens: true, from: []uint32{3}, through: []uint32{3}},
				{writer: "node-c", gen: 4, node: "node-a", evicts: true}},
			rows: func(t *testing.T) store.ReplicatedHandle { return rowsAt(t, 0, live, 0) }},
		"rows the trim went past": {lines: mutual, trim: []uint64{1}, want: "the rows'",
			rows: func(t *testing.T) store.ReplicatedHandle { return rowsAt(t, 0, live, 0) }},
		"a log built again and trimmed, whose next opener says who stood": {want: "evicted",
			lines: []gateLine{{writer: "node-b", gen: 1, opens: true}, evictsNode("node-b", "node-c"),
				{writer: "node-b", gen: 2, opens: true, from: []uint32{1}, through: []uint32{1}, since: 2},
				{writer: "node-b", gen: 2, node: "node-a", evicts: true}},
			trim: []uint64{1}, rows: func(t *testing.T) store.ReplicatedHandle { return rowsAt(t, 0, deleted, 0) }},
		"the same, trimmed past what it says": {want: "readmitted",
			lines: []gateLine{{writer: "node-b", gen: 1, opens: true}, evictsNode("node-b", "node-c"), evictsNode("node-b", "node-d"),
				{writer: "node-b", gen: 2, opens: true, from: []uint32{1}, through: []uint32{1}, since: 2},
				{writer: "node-b", gen: 2, node: "node-a", evicts: true}},
			trim: []uint64{1, 2}, rows: func(t *testing.T) store.ReplicatedHandle { return rowsAt(t, 0, deleted, 0) }},
		"rows re-anchored by a record they have yet to read": {
			lines: []gateLine{{writer: "node-z", gen: 3, opens: true, carries: "node-a"}}, want: "evicted",
			rows: func(t *testing.T) store.ReplicatedHandle { return rowsAt(t, 0, live, 0) }},
		"rows that read what opened their generation": {
			lines: []gateLine{{writer: "node-z", gen: 3, opens: true, carries: "node-a"}}, want: "the rows'",
			rows: func(t *testing.T) store.ReplicatedHandle { return rowsAt(t, 1, live, 1) }},
		"rows a restore put another record under": {lines: []gateLine{mutual[0], evictsNode("node-c", "node-a")}, want: "evicted",
			rows: func(t *testing.T) store.ReplicatedHandle { return rowsAt(t, 2, live, 1) }},
		"a generation the rows abandoned, unread": {lines: abandoned, reanchors: true, want: "the rows'",
			rows: func(t *testing.T) store.ReplicatedHandle { return rowsAt(t, 0, live, 0) }},
		"the same number on a log built again": {lines: abandoned, reanchors: true, want: "evicted",
			rows: func(t *testing.T) store.ReplicatedHandle { return rowsAt(t, 0, deleted, 0) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var db store.ReplicatedReader
			if tc.rows != nil {
				estate := tc.rows(t)
				if db = estate.Reader(); tc.reanchors {
					placeReanchor(t, estate, 3, 1, 0, statelog.Opener{})
				}
			}
			log := gateLog(tc.lines...)
			log.forget(tc.trim...)
			if got := said(t, standingsOn(t, listingProbe{}, log, db), "node-a"); got != tc.want {
				t.Errorf("node-a's standing is %s, want %s", got, tc.want)
			}
		})
	}
}

// A READMISSION HIDES NO EVICTION from rows that have read neither: once they have, they remember both. So only an eviction that
// they will hold is named, and one that never applied isn't.
//
// Mutations: take the log's last word alone; take the newest eviction whatever became of it; answer where the rows do.
func TestAReadmissionHidesNoEvictionThatTheRowsHaveYetToRead(t *testing.T) {
	t.Parallel()
	unread := func(t *testing.T) store.ReplicatedHandle { return rowsAt(t, 0, reanchorCreated, 0) }
	out, back := evictsNode("node-b", "node-a"), readmitsNode("node-b", "node-a")
	for name, tc := range map[string]struct {
		lines []gateLine
		trim  []uint64
		rows  func(t *testing.T) store.ReplicatedHandle
		want  time.Duration // after the log was created, 0 for none
	}{
		"evicted":                            {lines: []gateLine{out}, rows: unread, want: time.Second},
		"evicted and taken back":             {lines: []gateLine{out, back}, rows: unread, want: time.Second},
		"evicted twice and taken back":       {lines: []gateLine{out, out, back}, rows: unread, want: 2 * time.Second},
		"evicted, taken back, and once more": {lines: []gateLine{out, back, out}, rows: unread, want: 3 * time.Second},
		"taken back without an eviction":     {lines: []gateLine{back}, rows: unread},
		"taken back, and the rows read both": {lines: []gateLine{out, back}, rows: func(t *testing.T) store.ReplicatedHandle { return rowsAt(t, 2, reanchorCreated, 2) }},
		"taken back, by a log without rows":  {lines: []gateLine{out, back}, want: time.Second},
		"by a node that was out, taken back": {lines: []gateLine{evictsNode("node-b", "node-c"), evictsNode("node-c", "node-a"), back}, rows: unread},
		"before one by a node that was out":  {lines: []gateLine{out, evictsNode("node-b", "node-c"), evictsNode("node-c", "node-a"), back}, rows: unread, want: time.Second},
		"on a log without its beginning":     {lines: []gateLine{{writer: "node-b", plain: true}, out, back}, trim: []uint64{1}, rows: unread},
		"one of its writer can't be read":    {lines: []gateLine{{node: "node-b", broken: true}, out, readmitsNode("node-c", "node-b"), back}, rows: unread},
		"one of another can't be read":       {lines: []gateLine{out, {node: "node-c", broken: true}, back}, rows: unread},
		"and it was never taken back":        {lines: []gateLine{out, {node: "node-c", broken: true}}, rows: unread, want: time.Second},
		"another node's":                     {lines: []gateLine{evictsNode("node-b", "node-c"), readmitsNode("node-b", "node-c"), back}, rows: unread},
		"void by the reanchor that came next": {lines: []gateLine{{writer: "node-c", gen: 4, node: "node-a", evicts: true},
			{writer: "node-b", gen: 5, opens: true, from: []uint32{3}, through: []uint32{3}}, {writer: "node-b", gen: 5, node: "node-a"}}, rows: unread},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var db store.ReplicatedReader
			if tc.rows != nil {
				db = tc.rows(t).Reader()
			}
			log := gateLog(tc.lines...)
			log.forget(tc.trim...)
			at, err := standingsOn(t, listingProbe{}, log, db).LastEvictedAt(t.Context(), "node-a")
			var want time.Time
			if tc.want > 0 {
				want = reanchorCreated.Add(tc.want)
			}
			if err != nil || !at.Equal(want) {
				t.Errorf("node-a was last evicted at %v (%v), want %v", at, err, want)
			}
		})
	}
}

// ON A LOG BUILT AGAIN, A GATE COUNTS WHERE ITS WRITER STOOD AS IT WROTE.
//
// A node left behind has no rows of that log, and every node on it dropped the gates evicted
// nodes wrote. The writer's standing AT the gate decides, not its last, and it chains: a void
// eviction puts nobody out, so what that node wrote next counts.
//
// Mutations: count every gate; judge a writer by its last standing; let an evicted node
// readmit itself; on a log that lost its beginning, count an eviction by a node left behind,
// or let the rows answer; carry an eviction over what the log says; void only the generations
// right below an opener, or one a trimmed log merely lost the record of.
func TestAGateOnALogBuiltAgainCountsWhereItsWriterStood(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lines []gateLine
		trim  []uint64
		want  map[string]string
	}{
		"a pair": {
			lines: []gateLine{evictsNode("node-a", "node-b"), evictsNode("node-b", "node-a")},
			want:  map[string]string{"node-a": "the rows'", "node-b": "evicted"},
		},
		"a chain": {
			lines: []gateLine{evictsNode("node-a", "node-b"), evictsNode("node-b", "node-c"), evictsNode("node-c", "node-a")},
			want:  map[string]string{"node-a": "evicted", "node-b": "evicted", "node-c": "the rows'"},
		},
		"a writer taken back before it wrote": {
			lines: []gateLine{evictsNode("node-a", "node-b"), readmitsNode("node-a", "node-b"), evictsNode("node-b", "node-c")},
			want:  map[string]string{"node-b": "readmitted", "node-c": "evicted"},
		},
		"a writer evicted after it wrote": {
			lines: []gateLine{evictsNode("node-b", "node-c"), evictsNode("node-a", "node-b")},
			want:  map[string]string{"node-b": "evicted", "node-c": "evicted"},
		},
		"an evicted node taking itself back": {
			lines: []gateLine{evictsNode("node-a", "node-b"), readmitsNode("node-b", "node-b")},
			want:  map[string]string{"node-b": "evicted"},
		},
		"one carried over a readmission": {
			lines: []gateLine{readmitsNode("node-d", "node-a"), {writer: "node-z", gen: 3, opens: true, carries: "node-a"}},
			want:  map[string]string{"node-a": "readmitted"},
		},
		"a generation an earlier reanchor of the opener's passed": {
			lines: []gateLine{{writer: "node-x", gen: 1, opens: true}, evictsNode("node-x", "node-a"),
				{writer: "node-b", gen: 2, opens: true, from: []uint32{0}},
				{writer: "node-b", gen: 3, opens: true, from: []uint32{0, 2}, through: []uint32{2}}},
			want: map[string]string{"node-a": "readmitted"},
		},
		"a generation the opener stood at, whose record a trim took": {
			lines: []gateLine{{writer: "node-x", gen: 1, opens: true}, {writer: "node-x", gen: 1, node: "node-a"},
				{writer: "node-b", gen: 2, opens: true, from: []uint32{0}, through: []uint32{1}, carries: "node-a"}},
			trim: []uint64{1},
			want: map[string]string{"node-a": "readmitted"},
		},
		"a generation the opener stood at, whose record a restore took": {
			lines: []gateLine{{writer: "node-c", gen: 1, node: "node-a", evicts: true},
				{writer: "node-c", gen: 2, opens: true, from: []uint32{0}, through: []uint32{1}, since: 1}},
			want: map[string]string{"node-a": "evicted"},
		},
		"one the log holds another's record of": {
			lines: []gateLine{{writer: "node-d", gen: 1, opens: true}, {writer: "node-d", gen: 1, node: "node-a", evicts: true},
				{writer: "node-c", gen: 2, opens: true, from: []uint32{0}, through: []uint32{1}, since: 1}},
			want: map[string]string{"node-a": "readmitted"},
		},
		"one an earlier reanchor of the opener's passed, whose record a restore took": {
			lines: []gateLine{{writer: "node-x", gen: 1, node: "node-a", evicts: true},
				{writer: "node-c", gen: 3, opens: true, from: []uint32{0}, through: []uint32{2}, since: 1}},
			want: map[string]string{"node-a": "readmitted"},
		},
		"a writer whose eviction a restore lost": {
			lines: []gateLine{{writer: "node-x", gen: 1, opens: true}, evictsNode("node-c", "node-a"),
				{writer: "node-x", gen: 2, opens: true, from: []uint32{0, 1}, through: []uint32{1}, since: 2, carries: "node-c", lost: true},
				evictsNode("node-c", "node-b")},
			want: map[string]string{"node-a": "evicted", "node-b": "readmitted", "node-c": "evicted"},
		},
		"a log that lost its beginning": {
			lines: []gateLine{evictsNode("node-d", "node-a"), evictsNode("node-a", "node-b"),
				{writer: "node-b", node: "node-c", evicts: true}, readmitsNode("node-d", "node-e"),
				{writer: "node-b", node: "node-e", evicts: true}},
			trim: []uint64{1},
			want: map[string]string{"node-a": "readmitted", "node-b": "readmitted", "node-c": "readmitted", "node-e": "readmitted"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			log := gateLog(tc.lines...)
			log.forget(tc.trim...)
			s := standingsOn(t, evictingProbe{}, log, rowsAt(t, 9, reanchorCreated.Add(-time.Hour), 9).Reader())
			for node, want := range tc.want {
				if got := said(t, s, node); got != want {
					t.Errorf("%s's standing is %s, want %s", node, got, want)
				}
			}
		})
	}
}

// A BUILD WITHOUT [statelog.PeerStands.SaidAt] READS THE PLACE BESIDE IT AS IT ALWAYS DID, as a rolling upgrade has both on one log. Each
// domain's own reader is held to that with any key it doesn't know (statelogtest).
//
// Mutation: say the last word's place under other keys than a row's that read.
func TestAPlaceSaidLastIsReadByABuildThatDoesntKnowTheMark(t *testing.T) {
	t.Parallel()
	at := statelog.PeerStands{StreamCreatedAt: reanchorCreated, Generation: 4, Seq: 9, StoredAt: reanchorCreated.Add(time.Second),
		OpenerSeq: 7, OpenerStoredAt: reanchorCreated.Add(time.Minute), SaidAt: reanchorCreated.Add(time.Hour)}
	wire, err := json.Marshal(at)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(wire), `"said_at"`) {
		t.Fatalf("the place is written as %s, without its mark", wire)
	}
	var older struct {
		StreamCreatedAt time.Time `json:"stream_created_at,omitzero"`
		Generation      uint32    `json:"generation,omitempty"`
		Seq             uint64    `json:"seq,omitempty"`
		StoredAt        time.Time `json:"stored_at,omitzero"`
		OpenerSeq       uint64    `json:"opener_seq,omitempty"`
		OpenerStoredAt  time.Time `json:"opener_stored_at,omitzero"`
	}
	if err := json.Unmarshal(wire, &older); err != nil {
		t.Fatalf("a build without the mark refuses the place: %v", err)
	}
	read := statelog.PeerStands{StreamCreatedAt: older.StreamCreatedAt, Generation: older.Generation, Seq: older.Seq,
		StoredAt: older.StoredAt, OpenerSeq: older.OpenerSeq, OpenerStoredAt: older.OpenerStoredAt}
	if !read.Same(at) {
		t.Errorf("a build without the mark reads %+v, want the place %+v", read, at)
	}
}

// backProbe is the evicting probe whose rows hold node-b's eviction, and its readmission where back says so.
type backProbe struct {
	evictingProbe
	back bool
}

func (p backProbe) Evictions(context.Context, store.ReplicatedReader) ([]statelog.EvictionRow, error) {
	return []statelog.EvictionRow{{NodeID: "node-b", By: "ops", At: reanchorCreated.Add(time.Second), Back: p.back}}, nil
}

// ROWS THAT CAN'T SAY WHERE THEY STAND GIVE NOBODY UP BY THEIR OWN WORD: the log's eviction counts, one that they alone
// hold doesn't, and a readmission that they hold ends the log's.
//
// Mutations: take the rows' eviction; leave out their readmission; refuse to say anything over such rows.
func TestRowsOfNoKnownPlaceAreJudgedByTheLogsWord(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		lines   []gateLine
		back    bool
		evicted bool
		gone    bool
	}{
		"the log evicts":                    {lines: []gateLine{evictsNode("node-a", "node-b")}, evicted: true, gone: true},
		"it evicts, and the rows say after": {lines: []gateLine{evictsNode("node-a", "node-b")}, back: true, gone: true},
		"it readmitted since":               {lines: []gateLine{evictsNode("node-a", "node-b"), readmitsNode("node-a", "node-b")}},
		"the rows alone evict":              {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			estate, d := rowsAt(t, 9, reanchorCreated, 9), backProbe{back: c.back}
			placeCursor(t, estate, `UPDATE statelog_cursor SET generation = 'g' WHERE stream = ?`, probeStream)
			log := gateLog(c.lines...)
			if _, err := statelog.NewStandings(t.Context(), d, specOf(d), log, estate.Reader()); err == nil {
				t.Fatal("premise: the rows say where they stand")
			}
			s := statelog.StandingsByLog(d, specOf(d), log, estate.Reader())
			if gave, stands, err := s.EvictedPast(t.Context(), "node-b", time.Time{}, time.Time{}); err != nil || gave != c.evicted || stands != c.evicted {
				t.Errorf("node-b's rows are given up: %v, and an eviction stands: %v (%v), want %v of both", gave, stands, err, c.evicted)
			}
			gone, err := s.Gone(t.Context(), "node-b", statelog.Register{
				Stands: func(context.Context, string) (statelog.PeerStands, error) { return statelog.PeerStands{}, nil }}, 0)
			if err != nil || gone != c.gone {
				t.Errorf("this node goes on without node-b: %v (%v), want %v", gone, err, c.gone)
			}
		})
	}
}
