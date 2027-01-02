package statelog

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/words"
)

// RegisterRow is what the positions register says of one other node on a log, an evicted one included.
type RegisterRow struct {
	Node string

	// Held is what its rows end at, and Opener the record of their generation where they name it. Neither is known where
	// Unread, where the row is there and can't be read, nor where Rowless: only records of the log show that node.
	Held            HeldRecord
	Opener          Opener
	Unread, Rowless bool

	// Stood is where its row says that it had read to, whatever rows it has now, and Unplaced that the row can't say where those are
	// ([coord.DomainPosition.Unplaced]): Held is then Stood, and its rows read nothing on.
	Stood    coord.StoodIn
	Unplaced bool

	// Seen is where the log shows the node after what its row says, at the record SeenBy, zero where it doesn't
	// ([openedLines.caughtUp]). IT MAY HOLD WHAT EITHER SHOWS: a reanchor keeps its node's rows, and one that stopped right behind
	// its record left them as they were.
	Seen   HeldRecord
	SeenBy Opener

	// Runs is whether it runs as this is asked, and Evicted whether it stands evicted.
	Runs, Evicted bool
}

// LostRecord is what a reanchor would give up for good, as the record that rows had read UP TO, and who may still hold it. Records
// is how many go that the log doesn't hold, that one included, 0 where nothing says, and AtLeast that more may
// ([lostCount]).
type LostRecord struct {
	Held    HeldRecord
	Records uint64
	AtLeast bool
	Holders []LostHolder

	// Opened is the generation that was opened over it, 0 for a node's own rows. Of [ReanchorInputs.Voids] and [Followed.Held],
	// Untold is that nobody can tell any more whether these rows hold it. Of the former, Part is that they lack it and may have some of
	// what goes with it.
	Opened       uint32
	Untold, Part bool
}

// String is all that goes with it, NEVER THAT ONE RECORD ALONE where more do.
func (r LostRecord) String() string {
	switch {
	case r.Records == 0:
		return fmt.Sprintf("what the log lost up to %s (how many records that is isn't known)", r.Held)
	case r.AtLeast:
		return fmt.Sprintf("at least %s up to %s", words.Count(int(r.Records), "record", "records"), r.Held)
	case r.Records == 1:
		return r.Held.String()
	}
	return fmt.Sprintf("%s up to %s", words.Count(int(r.Records), "record", "records"), r.Held)
}

// lostSaid names each of lost, "" for none.
func lostSaid(lost []LostRecord) string {
	if len(lost) == 0 {
		return ""
	}
	said := make([]words.Said, len(lost))
	for i, r := range lost {
		said[i] = words.Said(r.String())
	}
	return words.And(said)
}

// LostHolder is a node whose rows hold a [LostRecord], or may: Proven is that the log says so.
type LostHolder struct {
	RegisterRow
	Proven bool

	// Before is that its eviction isn't known to be later than the loss ([Standings.evictedAfter]), so it gave up what the node alone
	// had and not this record. Not told of [ReanchorInputs.OwnTail].
	Before bool

	// OutFor is who isn't evicted and goes on in a generation that its eviction is in force in ([ReanchorInputs.goesOnIn]). Once none of
	// them is left, the next reanchor can go past the one that it was written in, and the holder counts again.
	OutFor []string
}

// consents is whether evicting it was the decision to do without what it holds.
func (h LostHolder) consents() bool { return h.Evicted && !h.Before }

// staysOut is whether it consents and goes on doing so once evicted are, whoever re-anchors the log then.
// NOT ASKED OF ONE OF evicted, whose eviction is only being asked about and is written nowhere yet, so that OutFor can't say where it
// is in force: [ReanchorInputs.goWith] has each of them as one that goes.
func (h LostHolder) staysOut(evicted []string) bool {
	return h.consents() && slices.ContainsFunc(h.OutFor, func(node string) bool { return !slices.Contains(evicted, node) })
}

// WhoHolds fills in who may still hold each record that in's rows would go on without for good ([Followed.Held]), and who
// holds what the log's newest generation was opened over and the log lost since ([ReanchorInputs.Kept]), or these rows' own last
// record ([ReanchorInputs.OwnTail]). register is every other node's row, whoever is evicted, db these rows, and gone as [WhoGaveUp]
// takes it. places judges where the rows of an evicted one stand ([ReanchorInputs.ReadOn]).
func WhoHolds(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, db store.ReplicatedReader, log StandingLog, places LogPlaces,
	in *ReanchorInputs, register []RegisterRow, gone func(ctx context.Context, node string) (bool, error)) error {

	if !in.ClaimsIdentity {
		return nil // every node re-anchors its own copy of such a log
	}
	records, err := openersOn(ctx, d, spec, enc, log, 0)
	if err != nil {
		return err
	}
	var dropped map[uint32]standingRecord
	if g, gated := gateReaderOf(d, spec, log); gated && len(records) > 0 {
		gates, foldErr := g.fold(ctx)
		if foldErr != nil {
			return foldErr
		}
		dropped = gates.dropped
	}
	lines, newest := openedLines{live: in.StreamCreatedAt, of: make(map[uint32]openedLine, len(records)), wrote: places.Wrote}, uint32(0)
	for _, r := range records {
		says, saysErr := enc.GenerationDecided(r.payload)
		if saysErr != nil {
			return fmt.Errorf("statelog: decode over which rows %s's generation %d was opened: %w", spec.Name, r.gen, saysErr)
		}
		if len(says.Rows) > 0 { // it can't name itself
			says.Rows[0].Seq, says.Rows[0].StoredAt = r.seq, AppliedInstant(r.stored)
		}
		lines.of[r.gen] = openedLine{opener: Opener{Generation: r.gen, Seq: r.seq, StoredAt: r.stored}, writer: r.writer, rows: says.Rows}
		if _, out := dropped[r.gen]; !out {
			newest = max(newest, r.gen)
		}
	}
	register = lines.caughtUp(register, in.ReanchoredPeers)
	in.Others = register
	onLog := func(ctx context.Context, held HeldRecord) (bool, error) {
		return HoldsRecord(ctx, log, held.Seq, held.StoredAt)
	}
	lost, err := lines.of[newest].lost(ctx, newest, in.StreamCreatedAt, onLog)
	if err != nil {
		return err
	}
	if loses := len(lost) > 0 || in.Followed != nil && len(in.Followed.Lost) > 0; loses && !in.unlisted() {
		if in.Rowless, err = lines.rowless(ctx, in.Node, register, gone); err != nil {
			return err
		}
	}
	// ONE READING OF THE EVICTIONS for all that is named, and none where no holder is evicted: it goes over every one that the log holds.
	standings := sync.OnceValues(func() (*Standings, error) { return NewStandings(ctx, d, spec, log, db) })
	if in.ReadOn, err = in.readOn(ctx, places); err != nil {
		return err
	}
	count := &lostCount{d: d, spec: spec, db: db, log: log, in: in}
	if f := in.Followed; f != nil && len(f.Lost) > 0 {
		for _, node := range f.Holders {
			// SEEN THERE BY WHAT IT WROTE, and no row says what became of its own.
			if !slices.ContainsFunc(register, func(row RegisterRow) bool { return row.Node == node }) {
				register = append(slices.Clip(register), RegisterRow{Node: node, Rowless: true})
			}
		}
		if f.Held, err = lostRecords(ctx, f.Lost, register, lines, onLog); err != nil {
			return err
		}
		if err = count.each(ctx, f.Lost, f.Rows, f.Held); err != nil {
			return err
		}
		if err = in.beforeLoss(ctx, lines, standings, f.Held, f.Lost); err != nil {
			return err
		}
	}
	cp, _, err := CheckpointOf(ctx, db, spec.Name)
	if err != nil {
		return err
	}
	own := RegisterRow{Node: in.Node, Held: heldBy(cp, in.StreamCreatedAt), Opener: cp.Opener}
	line, err := in.ownLine()
	if err != nil {
		return err
	}
	mine := ownRows{d: d, spec: spec, db: db, node: in.Node, ends: own.Held}
	if f := in.Followed; f != nil {
		for i, r := range f.Held {
			held, heldErr := mine.hold(ctx, r.Held)
			if heldErr != nil {
				return heldErr
			}
			f.Held[i].Untold = held != HeldAnother // it's asked about, so nothing showed that they do
		}
	}
	if in.OwnTail, err = ownTail(ctx, own.Held, register, lines, onLog); err != nil {
		return err
	}
	if t := in.OwnTail; t != nil {
		if t.Records, t.AtLeast, err = count.of(ctx, ReanchoredRows{Held: t.Held}, line, true); err != nil {
			return err
		}
		newest, found, newestErr := NewestConsumed(ctx, db, d)
		if newestErr != nil {
			return newestErr
		}
		if found {
			if in.TailGivenUp, err = WhoGaveUp(ctx, d, spec, enc, db, log, in.Node, cp, newest, gone); err != nil {
				return err
			}
		}
	}
	if len(lost) == 0 {
		return nil
	}
	if in.Kept, err = lostRecords(ctx, lost, append(slices.Clip(register), own), lines, onLog); err != nil {
		return err
	}
	if err = count.each(ctx, lost, lines.of[newest].rows, in.Kept); err != nil {
		return err
	}
	if err = in.beforeLoss(ctx, lines, standings, in.Kept, lost); err != nil {
		return err
	}
	tails, err := openedLine{rows: line}.lost(ctx, cp.At.Generation, in.StreamCreatedAt, onLog)
	if err != nil {
		return err
	}
	var read []HeldRecord
	if in.OwnTail != nil {
		read = append(read, in.OwnTail.Held)
	}
	for _, t := range tails {
		read = append(read, t.Held)
	}
	if in.Voids, err = in.voids(ctx, mine, read, lines.of[newest].rows); err != nil || in.unlisted() {
		return err
	}
	for _, row := range in.Rowless {
		for i, r := range in.Voids {
			keeps, keepsErr := row.keeps(ctx, ReanchoredRows{Held: r.Held}, lines, onLog)
			if keepsErr != nil {
				return keepsErr
			}
			if keeps == keepsNot || r.heldBy(row.Node) {
				continue
			}
			said := row // of which the log alone speaks
			said.Rowless = true
			in.Voids[i].Holders = append(slices.Clip(r.Holders), LostHolder{RegisterRow: said, Proven: keeps == keepsIt})
		}
	}
	return in.beforeLoss(ctx, lines, standings, in.Voids, lost)
}

// beforeLoss sets [LostHolder.Before] and [LostHolder.OutFor] of each evicted holder of records. lost is what a generation and each one it stands after were
// opened over, ONE RECORD OF EACH, the last that its opener's own rows had read: what others read there is no part of it. records is
// made of these, and each generation stands in a line once, so none is taken for another loss's record at the same place.
func (in ReanchorInputs) beforeLoss(ctx context.Context, lines openedLines, standings func() (*Standings, error), records []LostRecord,
	lost []ReanchoredRows) error {

	for i, r := range records {
		at := slices.IndexFunc(lost, func(l ReanchoredRows) bool { return l.Opened == r.Opened && l.Held.is(r.Held) })
		records[i].Holders = slices.Clone(r.Holders)
		for k, h := range r.Holders {
			if !h.Evicted || at < 0 {
				continue
			}
			who, err := standings()
			if err != nil {
				return err
			}
			after, err := who.evictedAfter(ctx, h.Node, lost[at])
			if err != nil {
				return fmt.Errorf("statelog: read whether %s was evicted before %s lost %s: %w", h.Node, in.Stream, r.Held, err)
			}
			records[i].Holders[k].Before = !after
			records[i].Holders[k].OutFor = nil
			for gen, nodes := range in.goesOnIn(lines, who.own()) {
				out, outErr := who.keepsOut(ctx, h.Node, gen)
				if outErr != nil {
					return fmt.Errorf("statelog: read whether %s stays evicted from %s in generation %d: %w", h.Node, in.Stream, gen, outErr)
				}
				if out {
					records[i].Holders[k].OutFor = append(records[i].Holders[k].OutFor, nodes...)
				}
			}
			slices.Sort(records[i].Holders[k].OutFor)
		}
	}
	return nil
}

// goesOnIn is who isn't evicted by the generation of the log that each goes on in, this node, whose rows stand at own, in the open one that
// it goes on over. NOT ONE WHOSE ROW CAN'T SAY IT, as where it was opened by another record than the log's of that number.
func (in ReanchorInputs) goesOnIn(lines openedLines, own uint32) map[uint32][]string {
	gens := map[uint32][]string{max(own, in.over()): {in.Node}}
	for _, row := range in.Others {
		if row.Evicted || row.Unread {
			continue
		}
		at, on := uint32(0), false
		for _, stands := range []RegisterRow{{Held: row.Held, Opener: row.Opener}, {Held: row.Seen, Opener: row.SeenBy}} {
			line, known := lines.of[stands.Held.Generation]
			if SameRecord(stands.Held.StreamCreatedAt, lines.live) && (!known || line.openedBy(stands.Opener)) {
				at, on = max(at, stands.Held.Generation), true
			}
		}
		if on {
			gens[at] = append(gens[at], row.Node)
		}
	}
	return gens
}

// seen is who opened a generation of the log or wrote in it, each in its newest, as that one's record has it where there is one. WHAT THAT
// WAS OPENED OVER ITS ROWS HAD, also where a register restored from a copy has no row of it, or an older one.
func (lines openedLines) seen() (rows []RegisterRow) {
	gens := slices.AppendSeq(slices.Collect(maps.Keys(lines.of)), maps.Keys(lines.wrote))
	slices.Sort(gens)
	for _, gen := range slices.Backward(slices.Compact(gens)) {
		line := lines.of[gen]
		for _, node := range append([]string{line.writer}, lines.wrote[gen]...) {
			if node == "" || slices.ContainsFunc(rows, func(row RegisterRow) bool { return row.Node == node }) {
				continue
			}
			rows = append(rows, RegisterRow{Node: node, Opener: line.opener,
				Held: HeldRecord{StreamCreatedAt: AppliedInstant(lines.live), Generation: gen, Seq: line.opener.Seq, StoredAt: AppliedInstant(line.opener.StoredAt)}})
		}
	}
	return rows
}

// rowless is whom the log shows ([openedLines.seen]) besides node, who knows its own rows, and register has no row of, each with what it
// had there and whether it stands evicted.
func (lines openedLines) rowless(ctx context.Context, node string, register []RegisterRow,
	gone func(ctx context.Context, node string) (bool, error)) (rows []RegisterRow, err error) {

	for _, row := range lines.seen() {
		if row.Node == node || slices.ContainsFunc(register, func(other RegisterRow) bool { return other.Node == row.Node }) {
			continue
		}
		if row.Evicted, err = gone(ctx, row.Node); err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// caughtUp is register with the newest generation that each node is seen in ([openedLines.seen]) where its row is from before that, by the
// rule that judges a readmission ([wentPast]). NOT OF ONE THAT RUNS AMONG AHEAD, the peers that re-anchored the log past this node: its row
// is its last heartbeat's, and the operator would be sent to rows that it doesn't have, where its own answer sends them back. No flag goes
// past that one, also where only its lease still shows it ([ReanchorInputs.pastRunning]). WHOEVER ELSE RUNS IS NAMED, as one that is
// evicted or that only wrote there: nothing else would say that it may hold a record.
func (lines openedLines) caughtUp(register []RegisterRow, ahead []string) []RegisterRow {
	rows := slices.Clone(register)
	for _, seen := range lines.seen() {
		i := slices.IndexFunc(rows, func(row RegisterRow) bool { return row.Node == seen.Node })
		if i < 0 || rows[i].Unread || rows[i].Runs && slices.Contains(ahead, seen.Node) ||
			!wentPast(rows[i].Held.StreamCreatedAt, rows[i].Held.Generation, rows[i].Stood, lines.live, seen.Held.Generation, seen.Held.StoredAt) {
			continue
		}
		rows[i].Seen, rows[i].SeenBy = seen.Held, seen.Opener
	}
	return rows
}

// ownRows is the rows of the node that is asked, and where they end.
type ownRows struct {
	d    Domain
	spec StreamSpec
	db   ReadEstate
	node string
	ends HeldRecord
}

// hold is whether these rows hold r: [HeldAnother] also where they end before it. NOT BY WHAT THEIR REANCHORS HELD: one they took
// over ([ReanchorDeps.followedRows]) names what its opener had, which may be less than they have, or more.
func (o ownRows) hold(ctx context.Context, r HeldRecord) (Held, error) {
	if o.ends.nothing() || SameRecord(o.ends.StreamCreatedAt, r.StreamCreatedAt) &&
		(o.ends.Generation < r.Generation || o.ends.Generation == r.Generation && o.ends.Seq < r.Seq) {
		return HeldAnother, nil
	}
	return RowsHold(ctx, o.d, o.spec, o.db, GivenUp{Node: o.node, Generation: r.Generation, Seq: r.Seq, StoredAt: r.StoredAt})
}

// ownLine is the reanchors that these rows stand after, the newest first, as a generation record says them.
func (in ReanchorInputs) ownLine() ([]ReanchoredRows, error) {
	_, stood, err := in.Reanchors.rows()
	if err != nil {
		return nil, err
	}
	line := make([]ReanchoredRows, len(stood))
	for i, r := range stood {
		line[i] = r.said()
	}
	return line, nil
}

// unlisted is whether nobody can say which other nodes there are, as the register couldn't be read at all. A damaged row is its own
// node's alone, and named.
func (in ReanchorInputs) unlisted() bool { return !in.RegisterReadable && len(in.UnreadRows) == 0 }

// voids is [ReanchorInputs.Voids], those of Kept whose generation this reanchor goes past, but for what db, these rows, holds itself.
// NOT WHAT A GENERATION WAS OPENED OVER THAT THE NEWEST LEFT: who opened that one gave it up then.
//
// THESE ROWS NAME WHAT THEY WENT THROUGH ([RowsHold]), where another node's say only what they end at. So this one is never among
// those that may hold it. Kept stays by the log and the register alone, so that two nodes asked don't send to one another.
//
// read is the last of each run of records that these rows had read and the log lost, and line the reanchors that Kept is of: SOME OF
// WHAT GOES WITH A RECORD MAY BE AMONG THOSE ([LostRecord.among]), whoever holds the record.
func (in ReanchorInputs) voids(ctx context.Context, mine ownRows, read []HeldRecord, line []ReanchoredRows) (voids []LostRecord, err error) {
	if in.served() {
		return nil, nil
	}
	if _, _, caseErr := in.Case(); caseErr != nil {
		return nil, nil //nolint:nilerr // Case's refusal is reported by Case, and nothing goes void
	}
	for _, r := range in.Kept {
		is := func(other LostRecord) bool { return other.Held.is(r.Held) }
		if !in.goesPast(in.StreamCreatedAt, r.Opened) ||
			in.Followed != nil && slices.ContainsFunc(in.Followed.Held, is) {
			continue
		}
		if own := slices.IndexFunc(r.Holders, func(h LostHolder) bool { return h.Node == in.Node }); own >= 0 {
			held, holdErr := mine.hold(ctx, r.Held)
			if holdErr != nil {
				return nil, holdErr
			}
			if held == HeldThere {
				continue
			}
			r.Untold = held == HeldUntold
			r.Holders = slices.Delete(slices.Clone(r.Holders), own, own+1)
		}
		r.Part = !r.Untold && slices.ContainsFunc(read, func(last HeldRecord) bool { return r.among(last, line) })
		voids = append(voids, r)
	}
	return voids, nil
}

// among is whether rows that had read up to last, which the log lost, may have some of what goes with r, but not r. How many go is
// counted from where the log parted from the rows that held it, which can lie below all that others lack. line is the reanchors of
// the rows that held r: WHAT GOES IS OF R'S GENERATION ALONE WHERE THE FIRST OF IT COMES AFTER THE RECORD THAT OPENED THAT ONE, and
// rows of an earlier generation have none of it. Where the first isn't known, nobody can tell.
func (r LostRecord) among(last HeldRecord, line []ReanchoredRows) bool {
	first, known := r.Held.Seq+1-min(r.Records, r.Held.Seq), r.Records > 0 && !r.AtLeast
	switch {
	case known && r.Records == 1:
		return false
	case last.StreamCreatedAt.IsZero() || r.Held.StreamCreatedAt.IsZero():
		return true
	case !SameRecord(last.StreamCreatedAt, r.Held.StreamCreatedAt) || last.Generation > r.Held.Generation:
		return false
	case !known:
		return true
	case last.Seq < first:
		return false
	case last.Generation == r.Held.Generation:
		return true
	}
	at := slices.IndexFunc(line, func(o ReanchoredRows) bool { return o.Opened == r.Held.Generation })
	return at < 0 || line[at].Seq == 0 || first <= line[at].Seq
}

// ownTail is the record that these rows end at where the log doesn't hold it, judged as any other that a log lost. A LOG THAT WAS
// DELETED LOST ALL OF ITS OWN: the join keeps such rows too until somebody gives them up, so no answer may say otherwise.
func ownTail(ctx context.Context, held HeldRecord, register []RegisterRow, lines openedLines,
	onLog func(context.Context, HeldRecord) (bool, error)) (*LostRecord, error) {

	if held.nothing() {
		return nil, nil
	}
	if SameRecord(held.StreamCreatedAt, lines.live) {
		if there, err := onLog(ctx, held); err != nil || there {
			return nil, err
		}
	}
	of, err := lostRecords(ctx, []ReanchoredRows{{Held: held}}, register, lines, onLog)
	if err != nil {
		return nil, err
	}
	return &of[0], nil
}

// lost is what the rows that opened generation gen by this line had read and the log doesn't hold, the newest first.
func (l openedLine) lost(ctx context.Context, gen uint32, live time.Time,
	standsOnLog func(context.Context, HeldRecord) (bool, error)) (lost []ReanchoredRows, err error) {

	went := wentThrough(l.rows, gen, live)
	for _, r := range l.rows {
		if !slices.Contains(went, r.Opened) || r.Held.StreamCreatedAt.IsZero() || r.Held.nothing() {
			continue
		}
		onLog := false
		if SameRecord(r.Held.StreamCreatedAt, live) {
			if onLog, err = standsOnLog(ctx, r.Held); err != nil {
				return nil, err
			}
		}
		if !onLog {
			lost = append(lost, r)
		}
	}
	return lost, nil
}

// keeping is whether rows hold what a log lost. THREE ANSWERS, since a node is left out only where the log proves that it
// lacks the record: what nobody can tell is said of it, or its rows are given up unasked.
type keeping int

const (
	keepsNot keeping = iota
	mayKeep
	keepsIt
)

// openedLines is over which rows each generation of the log created at live was opened, by its number, as far as the log
// still says so.
type openedLines struct {
	live time.Time
	of   map[uint32]openedLine

	// wrote is who wrote in each past the rows of the node that asks.
	wrote Stamps
}

type openedLine struct {
	opener Opener
	writer string // "" where the record names none
	rows   []ReanchoredRows
}

// openedBy is whether opener can be the record of it: rows that name none say nothing against that.
func (l openedLine) openedBy(opener Opener) bool {
	return opener.Seq == 0 || opener.Seq == l.opener.Seq && SameRecord(opener.StoredAt, l.opener.StoredAt)
}

// lostRecords is who may hold what each of lost was opened over. standsOnLog is whether the log holds that very record.
func lostRecords(ctx context.Context, lost []ReanchoredRows, register []RegisterRow, lines openedLines,
	standsOnLog func(context.Context, HeldRecord) (bool, error)) ([]LostRecord, error) {

	out := make([]LostRecord, len(lost))
	for i, r := range lost {
		out[i].Held, out[i].Opened = r.Held, r.Opened
		for _, row := range register {
			keeps, err := row.keeps(ctx, r, lines, standsOnLog)
			if err != nil {
				return nil, fmt.Errorf("statelog: read whether %s still holds %s: %w", row.Node, r.Held, err)
			}
			if keeps != keepsNot {
				out[i].Holders = append(out[i].Holders, LostHolder{RegisterRow: row, Proven: keeps == keepsIt})
			}
		}
	}
	return out, nil
}

// keeps is whether row's rows hold what r was opened over. BY THE ROWS THAT THEIR OWN GENERATION WAS OPENED OVER, never by its
// number: a later one can be opened from an older backup, without the record.
func (row RegisterRow) keeps(ctx context.Context, r ReanchoredRows, lines openedLines,
	standsOnLog func(context.Context, HeldRecord) (bool, error)) (keeping, error) {

	if row.Seen != (HeldRecord{}) {
		later := RegisterRow{Node: row.Node, Held: row.Seen, Opener: row.SeenBy}
		row.Seen = HeldRecord{}
		before, err := row.keeps(ctx, r, lines, standsOnLog)
		if err != nil {
			return before, err
		}
		after, err := later.keeps(ctx, r, lines, standsOnLog)
		return max(before, after), err
	}
	switch {
	case row.Unread || row.Rowless || row.Unplaced && row.Held.nothing():
		return mayKeep, nil
	case row.Held.nothing():
		return keepsNot, nil
	case row.Held.StreamCreatedAt.IsZero() || r.Held.StreamCreatedAt.IsZero():
		return mayKeep, nil
	case !SameRecord(row.Held.StreamCreatedAt, r.Held.StreamCreatedAt):
		if row.Held.StreamCreatedAt.Before(r.Held.StreamCreatedAt) {
			return keepsNot, nil // the record is of a log that came after theirs
		}
		if !SameRecord(row.Held.StreamCreatedAt, lines.live) {
			return mayKeep, nil
		}
		if row.Held.Generation == 0 {
			return keepsNot, nil // they read this log from its beginning, and came from no other
		}
	case row.Held.Generation < r.Held.Generation:
		return keepsNot, nil
	case row.Held.Generation == r.Held.Generation:
		return r.within(ctx, row.Held, row.Unplaced, standsOnLog)
	}
	line, known := lines.of[row.Held.Generation]
	if !known || len(line.rows) == 0 || !line.openedBy(row.Opener) {
		return mayKeep, nil
	}
	went := wentThrough(line.rows, row.Held.Generation, row.Held.StreamCreatedAt)
	keeps := keepsNot
	for _, before := range line.rows {
		if !slices.Contains(went, before.Opened) {
			continue
		}
		over, err := r.within(ctx, before.Held, false, standsOnLog)
		if err != nil {
			return 0, err
		}
		keeps = max(keeps, over)
	}
	return keeps, nil
}

// within is whether rows that had read up to held hold what s was opened over: they do where that is the very record, and
// may where they had read as far as s's loss begins and the log holds no such record, so they had read a tail that it lost. NOT
// where they end at another one in its very place and nothing before it was lost.
//
// unplaced is that they can't say where they end, and held is the newest record that they consumed: a read's barrier may have
// moved them on from there, up to s's own, and only where s's loss begins says that they lack it.
func (s ReanchoredRows) within(ctx context.Context, held HeldRecord, unplaced bool,
	standsOnLog func(context.Context, HeldRecord) (bool, error)) (keeping, error) {

	from := s.Held.Seq
	if s.Lacked > 0 {
		from = min(from, s.Lacked)
	} else if unplaced {
		from = 0
	}
	switch {
	case held.is(s.Held):
		return keepsIt, nil
	case held.StreamCreatedAt.IsZero():
		return mayKeep, nil
	case !SameRecord(held.StreamCreatedAt, s.Held.StreamCreatedAt) || held.Generation != s.Held.Generation || held.Seq < from:
		return keepsNot, nil
	case held.Seq == s.Held.Seq && s.Lacked == s.Held.Seq && !held.StoredAt.IsZero() && !s.Held.StoredAt.IsZero():
		return keepsNot, nil
	}
	onLog, err := standsOnLog(ctx, held)
	if err != nil || onLog {
		return keepsNot, err
	}
	return mayKeep, nil
}

// keepMost is those of nodes, and of this one, that hold the newest of what the log lost, and among them the next, and so on.
// THE SAME ON EACH NODE ASKED, since it goes by the log and the register alone: were each to go by what it lacks itself, two
// that hold different records would send their operator to one another.
func (in ReanchorInputs) keepMost(nodes []string) []string {
	most := append(slices.Clone(nodes), in.Node)
	for _, r := range in.Kept {
		keep := slices.DeleteFunc(slices.Clone(most), func(node string) bool { return !r.heldBy(node) })
		if len(keep) > 0 {
			most = keep
		}
	}
	return most
}

// heldBy is whether node holds it, or may.
func (r LostRecord) heldBy(node string) bool {
	return slices.ContainsFunc(r.Holders, func(h LostHolder) bool { return h.Node == node })
}

// laterThanSaid names the nodes that count and run and may hold some of lost, of which the log shows more than their rows in the register
// say ([RegisterRow.Seen]), "" for none. THEIR NEXT HEARTBEAT SAYS WHAT THEY HAVE, and no flag goes past one that it shows ahead. One whose
// database is new keeps a row from before that, so the same answer once more is the last.
func laterThanSaid(lost []LostRecord) string {
	var runs []string
	for _, r := range lost {
		for _, h := range r.Holders {
			if h.Runs && !h.Evicted && !h.Seen.nothing() {
				runs = eachOnce(runs, []string{h.Node})
			}
		}
	}
	if len(runs) == 0 {
		return ""
	}
	said := make([]string, len(runs))
	for i, node := range runs {
		said[i] = words.And([]string{node}) + " runs"
	}
	more, then := "it may hold more than its row in the positions register says", "its row is newer then. If the answer is still this one, its row"
	if len(runs) > 1 {
		more, then = "they may hold more than their rows in the positions register say", "their rows are newer then. If the answer is still this one, their rows"
	}
	return fmt.Sprintf("%s, and by the log %s. Re-run in a minute, before you give a flag: %s won't say more",
		strings.Join(said, ", "), more, then)
}

// holding is the rows that hold, or may hold, some of what f lacks, and that count: whoever goes on from f gives that up. NOT ONE
// THAT IS EVICTED, whose eviction was the consent, nor one that can't be read ([ReanchorInputs.UnreadRows]).
func (f *Followed) holding() []GivenUp {
	if f == nil {
		return nil
	}
	var rows []GivenUp
	for _, r := range f.Held {
		for _, h := range r.Holders {
			if !h.Evicted && !h.Unread && !h.Rowless && !slices.ContainsFunc(rows, func(g GivenUp) bool { return g.Node == h.Node }) {
				rows = append(rows, GivenUp{Node: h.Node, Generation: h.Held.Generation, Seq: h.Held.Seq, StoredAt: h.Held.StoredAt})
			}
		}
	}
	return rows
}

// everyHolder is every node whose rows may hold some of what f lacks, by the list or as seen in that generation. Whoever of
// them comes back once this node went on takes its rows.
func (f *Followed) everyHolder() []string {
	nodes := f.Holders
	for _, r := range f.Held {
		for _, h := range r.Holders {
			nodes = eachOnce(nodes, []string{h.Node})
		}
	}
	return nodes
}

// held says who may still hold what f lacks, RECORD BY RECORD, since one node seldom has all of it, and how this node takes it.
func (f *Followed) held(in ReanchorInputs) string {
	if in.unlisted() && len(f.Lost) > 0 {
		return "The positions register couldn't be read, so nobody can say which node may still hold it, nor which nodes run."
	}
	var said []string
	var nobody []LostRecord
	away, out, back, runs, unread := []string{}, []string{}, []string{}, []string{}, []string{} // of everybody named
	names := func(to *[]string, node string) {
		if !slices.Contains(*to, node) {
			*to = append(*to, node)
		}
	}
	for _, r := range f.Held {
		var nodes []string
		for _, h := range r.Holders {
			switch {
			case h.Unread:
				names(&unread, h.Node)
				continue
			case h.Evicted && h.Runs:
				names(&back, h.Node)
			case h.Evicted:
				names(&out, h.Node)
			case h.Runs:
				names(&runs, h.Node)
			default:
				names(&away, h.Node)
			}
			nodes = append(nodes, h.Node)
		}
		if len(nodes) == 0 {
			nobody = append(nobody, r)
			continue
		}
		said = append(said, fmt.Sprintf("%s may still hold %s.", words.And(nodes), r))
	}
	switch {
	case len(nobody) == len(f.Held) && len(f.Lost) > 0:
		said = append(said, "No other node is known to hold it.")
	case len(nobody) > 0:
		said = append(said, fmt.Sprintf("No other node is known to hold %s.", lostSaid(nobody)))
	}
	if f.gone() != nil {
		said = append(said, f.seenThere(in.hadReadTheTrimmed(), func(node string) {
			evicted := slices.IndexFunc(in.Others, func(row RegisterRow) bool { return row.Node == node && row.Evicted })
			switch {
			case slices.Contains(slices.Concat(out, back, runs), node):
			case evicted >= 0 && in.Others[evicted].Runs:
				names(&back, node)
			case evicted >= 0: // STARTED ALONE it stays out, and holds it for nobody
				names(&out, node)
			case in.runs(node):
				names(&runs, node)
			default:
				names(&away, node)
			}
		}))
	}
	if len(unread) > 0 {
		said = append(said, fmt.Sprintf("Whether %s may isn't known, since the register can't be read about it.", words.Or(unread)))
	}
	if later := laterThanSaid(f.Held); later != "" {
		said = append(said, later+".")
	}
	if way := in.eachWaySaid(); way != "" {
		said = append(said, way+".")
	}
	for _, nodes := range in.byGate(back) {
		said = append(said, fmt.Sprintf("Evicted and running: %s. To keep what its rows hold, %s", words.And(nodes),
			in.readmitting(nodes, "readmit it here", "")))
	}
	said = append(said, comeBack(away)...)
	for _, nodes := range in.byGate(out) {
		is, it := "is evicted. If it", "it"
		if len(nodes) > 1 {
			is, it = "are evicted. If one", "that one"
		}
		said = append(said, fmt.Sprintf("%s %s can come back, start it FIRST%s", words.And(nodes), is,
			in.readmitting(nodes, ", wait a minute, so that this node has seen "+it+", and readmit it", " and ")))
	}
	return strings.Join(said, " ")
}

// byGate is nodes in the ones about whom a gate from these rows lands ([ReanchorInputs.evicts]) and the ones about whom none does,
// without an empty one: BEHIND A TRIM'S FLOOR THAT GOES BY THE NODE, so each hears its own way.
func (in ReanchorInputs) byGate(nodes []string) (groups [][]string) {
	for _, lands := range []bool{true, false} {
		if group := slices.DeleteFunc(slices.Clone(nodes), func(node string) bool { return in.evicts(node) != lands }); len(group) > 0 {
			groups = append(groups, group)
		}
	}
	return groups
}

// readmitting is how one of nodes, a group of [ReanchorInputs.byGate], is readmitted before a re-run: here as here says, or, after
// joint, ELSEWHERE WHERE NO GATE FROM THESE ROWS LANDS, with what is left where no other node can. A node with no rows can only
// while the log holds its beginning.
func (in ReanchorInputs) readmitting(nodes []string, here, joint string) string {
	verb, can := in.readmitVerb(nodes...)
	if !can {
		return joint + "let this node take its snapshot: it can't be readmitted before it has taken one itself, since records that " +
			"it lacks are gone from the log."
	}
	verb = " (" + verb + ")"
	const other = " on another node that isn't evicted and follows the log"
	switch {
	case in.evicts(nodes[0]):
		return here + verb + ", and re-run."
	case in.FirstSeq <= 1:
		return joint + "readmit it" + verb + other + ", or on a new data node with an empty database, since this node's rows can't, and re-run."
	}
	replaced := "only this node's replaced database"
	if in.Followed != nil && in.Followed.Readmitted {
		replaced = "only this node's replaced database, if there is one,"
	}
	left := " If there's no such node, " + in.leftOf(nodes, replaced)
	return joint + "readmit it" + verb + other + ", since this node's rows can't, and re-run." + left
}

// putBackKept ends what says that the replaced database keeps something. ALSO WHERE THE PRESENT ONE HOLDS NOTHING OF THIS LOG: it holds
// the rows of every log.
const putBackKept = ": put it back, and keep the present one."

// leftOf is what is left to do about nodes where none can readmit them: whoever can read on counts again by itself, and replaced is
// what keeps the rest. WHERE THE TRIM'S ROW LEAVES THAT OPEN, the answer says so. THE REST IS SAID OF ALL OF THEM, whoever is asked
// about here: what one that can't read on holds, another that can may hold too.
func (in ReanchorInputs) leftOf(nodes []string, replaced string) string {
	var on, untold, unread []string
	for _, r := range in.ReadOn {
		switch {
		case !slices.Contains(nodes, r.Node):
		case r.Unread != nil:
			unread = append(unread, r.Node)
		default:
			on = append(on, r.Node)
			if r.Untold {
				untold = append(untold, r.Node)
			}
		}
	}
	if len(on)+len(unread) == 0 {
		if len(in.ReadOn) > 0 {
			return "what no node that reads on holds, " + replaced + " keeps" + putBackKept
		}
		return replaced + " keeps it" + putBackKept
	}
	var left string
	if len(on) > 0 {
		left += fmt.Sprintf("re-run a minute after %s started: once it has read on it counts again, and the answer then offers its "+
			"snapshot.", words.Or(on))
	}
	if len(untold) > 0 {
		left += fmt.Sprintf(" The trim's row doesn't say whether it took the record that the rows of %s end at or another one, so they "+
			"may lack some of what it took.", words.Or(untold))
	}
	if len(unread) > 0 {
		if len(on) > 0 {
			left += " But "
		}
		left += fmt.Sprintf("nothing says now whether %s can read on, since what the trim took couldn't be read. %s. If it can, it "+
			"counts again once it was started and has read on.", words.Or(unread), inAMinute)
	}
	return left + " What no node that reads on holds, " + replaced + " keeps" + putBackKept
}

// ReadsOn is an evicted node that counts again once it was started and has read on. Untold is that its rows may lack some of what a
// trim took, whose row doesn't name the record they end at: it goes on all the same ([Runner.VerifyCheckpoint]). SO DOES ONE BESIDE
// A DAMAGED ROW ([RemovedOf]). Unread is why what the trim took couldn't be read, and then nobody knows whether it can.
type ReadsOn struct {
	Node   string
	Untold bool
	Unread error
}

// LogPlaces is what the place of rows on a log is judged by: the log, what a trim took of it, and who wrote in each generation past the
// rows of the node that asks.
type LogPlaces struct {
	Log   CheckpointLog
	Trim  TrimWord
	Wrote Stamps
}

// readOn is each evicted node whose rows stand in the generation these go on over and can read on, JUDGED AS THAT NODE JUDGES THEM AT ITS
// START ([compareRecord]), so by what a trim took of the log too. SUCH A NODE COUNTS AGAIN ONCE IT READ ON, though it's evicted: its row
// then isn't the one that its eviction names ([Standings.Gone]). One that ends at a record the log lost stays where it is, however far
// the log goes since, and so does one that can't say where its rows are: it takes another node's first.
func (in ReanchorInputs) readOn(ctx context.Context, places LogPlaces) (on []ReadsOn, err error) {
	for _, row := range in.Others {
		if in.Followed == nil || !row.Evicted || row.Unread || row.Rowless || row.Unplaced || row.Held.Generation != in.Followed.Generation ||
			!SameRecord(row.Held.StreamCreatedAt, in.StreamCreatedAt) || !Replayable(row.Held.Seq, in.FirstSeq) ||
			pastEnd(row.Held.Seq, in.LastSeq) {
			continue
		}
		reads, asked := ReadsOn{Node: row.Node}, places.Trim
		if places.Trim.Of != nil {
			asked.Of = func(ctx context.Context, created time.Time, last uint64) (gone Removed, err error) {
				gone, err = places.Trim.Of(ctx, created, last)
				reads.Unread = err
				return gone, err
			}
		}
		check, _, judgeErr := compareRecord(ctx, places.Log, Checkpoint{
			At:      Position{Stream: in.Stream, Generation: row.Held.Generation, Seq: row.Held.Seq},
			KeyedTo: row.Held.StreamCreatedAt, StoredAt: row.Held.StoredAt, Opener: row.Opener,
		}, LogEnds{First: in.FirstSeq, Last: in.LastSeq}, asked)
		if judgeErr != nil && reads.Unread == nil {
			return nil, fmt.Errorf("statelog: read whether %s can read on: %w", row.Node, judgeErr)
		}
		if reads.Untold = judgeErr == nil && check == checkpointUntold; reads.Unread != nil || reads.Untold || check == checkpointSettled {
			on = append(on, reads)
		}
	}
	return on, nil
}

// readTheTrimmed is who counts and had read as far as what a trim took of the generation these rows go on over, though it was never
// seen in that one.
func (in ReanchorInputs) readTheTrimmed() (rows []GivenUp) {
	for _, row := range in.hadReadTheTrimmed() {
		if !row.Evicted {
			rows = append(rows, GivenUp{Node: row.Node, Generation: row.Held.Generation, Seq: row.Held.Seq, StoredAt: row.Held.StoredAt})
		}
	}
	return rows
}

// hadReadTheTrimmed is [ReanchorInputs.readTheTrimmed] AND WHO IS EVICTED: that one can hold it as well, so it's named, and gives
// nothing up that its eviction didn't.
func (in ReanchorInputs) hadReadTheTrimmed() (rows []RegisterRow) {
	if in.Followed == nil || in.Followed.gone() == nil {
		return nil
	}
	from := in.Followed.gone().From
	for _, row := range in.Others {
		if !row.Unread && !row.Rowless && SameRecord(row.Held.StreamCreatedAt, in.StreamCreatedAt) &&
			row.Held.Seq >= from && !slices.Contains(in.Followed.Holders, row.Node) {
			rows = append(rows, row)
		}
	}
	return rows
}

// seenThere says who may hold what a trim took of f, which no record names any more, and tells each to named. read is who was never
// seen there and had read that far.
func (f *Followed) seenThere(had []RegisterRow, named func(node string)) string {
	var read []string
	for _, row := range had {
		read = append(read, row.Node)
	}
	for _, node := range slices.Concat(f.Holders, read) {
		named(node)
	}
	if len(read) > 0 {
		said := fmt.Sprintf("%s had read as far as what the trim removed, so may still hold some of it.", words.And(read))
		if len(f.Holders) == 0 {
			return said
		}
		return f.seenThere(nil, func(string) {}) + " " + said
	}
	switch len(f.Holders) {
	case 0:
		return "No other node was seen in that generation, so none is known to hold what the trim removed."
	case 1:
		return fmt.Sprintf("%s stood in that generation, so its rows may still hold what the trim removed.", words.And(f.Holders))
	}
	return fmt.Sprintf("%s stood in that generation, so their rows may still hold what the trim removed.", words.And(f.Holders))
}

// comeBack is what to do first about the nodes that may hold it and don't run.
func comeBack(away []string) []string {
	const then = "re-run in a minute: the answer then says which rows to go on with"
	switch len(away) {
	case 0:
		return nil
	case 1:
		return []string{fmt.Sprintf("%s isn't seen running. If it can come back, start it FIRST and %s.", words.And(away), then)}
	}
	return []string{fmt.Sprintf("%s aren't seen running. If one can come back, start it FIRST and %s.", words.And(away), then)}
}
