package shortcopy

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/shortcopy/lastwhole"
)

// Kept is the files that this member keeps of copies as they were when all were last whole, and that its server
// doesn't have too: blocks that it dropped, and copies (internal/shortcopy/lastwhole).
type Kept struct {
	// Streams is how many streams have any, and Bytes how much room those take.
	Streams int
	Bytes   int64
	// Dirs is where they are: under [lastwhole.Dir] while a copy is away or short, and once all are whole again under
	// [AsideDir], where nobody could tell why the blocks went.
	Dirs []string
	// Goes is the earliest that the last of those set aside is removed, zero where none is, and of all of them on a node that runs
	// alone.
	Goes time.Time
	// GivenUp is of how many streams there are none for want of room.
	GivenUp int
}

// letters is what tells whether letters may have been dropped unread since a look: the start of each member's
// server, and who led each consumer that keeps something.
type letters struct {
	starts  map[peerID]string
	readers map[string]string
}

// firstWhole is when a look found every copy of a stream whole, and what each member's server was then.
type firstWhole struct {
	at   time.Time
	runs map[peerID]heardRun
}

// heardRun is a start of a member's server, by its id, and since when that has answered every regular question.
type heardRun struct {
	server string
	since  time.Time
}

// wholes is what [Watch] knows of the sets. The one that judges what is set aside holds it ([mender.keep]).
type wholes struct {
	sets *lastwhole.Sets
	// at is when each set was renewed last in this run, and letters what a mailbox's was renewed by.
	at      map[string]time.Time
	letters map[string]letters
	// first is the look that the next renewal of each set counts from ([record.allWhole]).
	first map[string]firstWhole
	// settled is the sets that end at their look ([lastwhole.Sets.Settle]).
	settled map[string]bool
	// counted is when the blocks that are kept were last read and counted, owes what those set aside were owed then ([gapsOwed]), and
	// failed whether the last look couldn't renew a set.
	counted time.Time
	owes    int64
	failed  bool
	// needs is what the volume has to have free, by what [Watch.LeaveFree] was told at weighed, and wanted
	// what a copy that is to be refilled found missing since the last look ([Watch.lacksRoom]).
	needs, wanted int64
	weighed       time.Time
	// asked is when the cluster was last asked for streams that nobody has a copy of.
	asked time.Time
	// until is when all of it goes on a node that runs alone ([mender.looksAlone]).
	until time.Time
}

// open reads what the last run kept, once.
func (k *wholes) open(storeDir string) {
	if k.sets != nil {
		return
	}
	var err error
	if k.sets, err = lastwhole.Open(storeDir); err != nil {
		logging.Get("shortcopy").Warn("whole_copies_unread", "error", err,
			"detail", "what this member kept of copies that were whole can't be read; it is kept anew once all are seen whole")
	}
	k.at, k.letters, k.settled, k.first = map[string]time.Time{}, map[string]letters{}, map[string]bool{}, map[string]firstWhole{}
}

// blocksAt is where the server at storeDir has the blocks of a stream.
func blocksAt(storeDir string) func(stream string) string {
	return func(stream string) string { return filepath.Join(streamDir(storeDir, stream), blocksDir) }
}

// roomOn is what the volume of storeDir has for the sets where others need leave of it, and owes what the blocks set aside that
// go before any of them ([gapsIn]) are owed.
func roomOn(storeDir string, leave, owes int64) (lastwhole.Way, error) {
	free, err := machine.FreeBytes(storeDir)
	return lastwhole.Way{Free: free, Leave: leave, Live: blocksAt(storeDir), Owes: owes,
		First: func() ([]lastwhole.Extra, error) { return gapsIn(storeDir) }}, err
}

// copiesBlocks has the sets outlast the start of this member's server, as far as the volume has room for them beside it and leave
// ([lastwhole.BeforeStart]).
func copiesBlocks(storeDir string, leave int64) {
	log := logging.Get("shortcopy")
	var did lastwhole.Started
	owes, err := gapsOwed(storeDir)
	way, unread := roomOn(storeDir, leave, owes)
	if err = errors.Join(err, unread); err == nil {
		logOf := func(group string) string { return GroupDir(storeDir, group) }
		did, err = lastwhole.BeforeStart(storeDir, way, logOf)
		blocks, bytes, uncopied := gapsOwn(storeDir, logOf)
		did.Copied, did.Bytes, err = did.Copied+blocks, did.Bytes+bytes, errors.Join(err, uncopied)
	}
	if err != nil {
		log.Warn("whole_copies_unread", "error", err,
			"detail", "the blocks that this member kept of whole copies may change with this start, for its server writes some of them too")
	}
	if did.Copied > 0 {
		log.Info("whole_copies_copied", "blocks", did.Copied, "bytes", did.Bytes,
			"detail", "the server that starts goes on writing the last block of each stream, and after a crash it may cut others")
	}
	saysGivenUp(storeDir, did.Given.Streams, did.Given.Bytes)
	if did.Given.Short {
		if _, err = untoldGo(storeDir); err != nil {
			log.Warn("stream_blocks_unread", "error", err, "detail", "what is set aside on this member can't be read or removed, and its volume is nearly full")
		}
	}
}

// untoldGo removes what was set aside of blocks that nobody can tell why they went, for others lack the room they take. It answers
// whether anything went.
func untoldGo(storeDir string) (went bool, err error) {
	streams, bytes, err := removesUntold(storeDir)
	saysGivenUp(storeDir, streams, bytes)
	return len(streams) > 0, err
}

func removesUntold(storeDir string) (streams []string, bytes int64, err error) {
	untold, err := untoldIn(storeDir)
	for i, a := range untold {
		took, unread := a.room(storeDir, untold[i+1:])
		if unread = errors.Join(unread, a.remove()); unread != nil {
			err = errors.Join(err, unread)
			continue
		}
		streams, bytes = append(streams, a.Stream), bytes+took.Taken
	}
	return streams, bytes, err
}

// room is what a takes of the volume, and owes for the blocks that the server has too: it may drop them, and a start copies them.
// OF WHAT IS GONE FROM THERE a takes only what neither the stream's set nor another of newer has, by the very file.
func (a *aside) room(storeDir string, newer []*aside) (lastwhole.Room, error) {
	at := func(a *aside) string { return filepath.Join(a.dir, blocksDir) }
	live := blocksAt(storeDir)(a.Stream)
	others := []string{live, filepath.Join(storeDir, lastwhole.Dir, a.Stream, blocksDir)}
	for _, other := range newer {
		if other.Stream == a.Stream {
			others = append(others, at(other))
		}
	}
	named, gone, err := lastwhole.Beside(at(a), live)
	if err != nil {
		return lastwhole.Room{}, err
	}
	_, taken, err := lastwhole.Beside(at(a), others...)
	return lastwhole.Room{Named: named, Taken: taken, Owed: named - gone}, err
}

// gapsIn is what is set aside of blocks that the server had all of still ([aside.Gap]), the oldest first, which give way before
// any set does.
func gapsIn(storeDir string) ([]lastwhole.Extra, error) {
	untold, err := untoldIn(storeDir)
	slices.SortStableFunc(untold, func(a, b *aside) int { return a.At.Compare(b.At) })
	var out []lastwhole.Extra
	for i, a := range untold {
		if !a.Gap {
			continue
		}
		room, unread := a.room(storeDir, untold[i+1:])
		if unread != nil {
			err = errors.Join(err, unread)
			continue
		}
		out = append(out, lastwhole.Extra{Taken: room.Taken, Owed: room.Owed, Go: func() error {
			if failed := a.remove(); failed != nil {
				return failed
			}
			logging.Get("shortcopy").Info("stream_blocks_removed", "stream", a.Stream, "dir", a.dir, "bytes", room.Taken,
				"detail", "the volume under stream.store_dir hasn't room for all that this member keeps of whole copies, and these blocks go first: "+
					"the server had each of them when they were set aside, and fewer messages than anybody can tell of")
			return nil
		}})
	}
	return out, err
}

// gapsOwed is what all of them are owed.
func gapsOwed(storeDir string) (owed int64, err error) {
	gaps, err := gapsIn(storeDir)
	for _, gap := range gaps {
		owed += gap.Owed
	}
	return owed, err
}

// gapsOwn has them outlast the start of this member's server like the sets ([lastwhole.Own]).
func gapsOwn(storeDir string, logOf func(group string) string) (blocks int, bytes int64, err error) {
	untold, err := untoldIn(storeDir)
	for _, a := range untold {
		if !a.Gap {
			continue // The server has none of them.
		}
		n, size, uncopied := lastwhole.Own(filepath.Join(a.dir, blocksDir), logOf(a.Group), blocksAt(storeDir)(a.Stream))
		if lastwhole.NoRoom(uncopied) {
			uncopied = a.remove()
		}
		blocks, bytes, err = blocks+n, bytes+size, errors.Join(err, uncopied)
	}
	return blocks, bytes, err
}

// StreamsBeside is the streams of which a member keeps files beside its server's own, whatever for: of whole copies, and of those that it
// took anew. BY THE DIRECTORIES ALONE, so none is missing where what was noted of them can't be read.
func StreamsBeside(storeDir string) ([]string, error) {
	kept, err := os.ReadDir(filepath.Join(storeDir, lastwhole.Dir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("shortcopy: read which streams are kept beside the server's own: %w", err)
	}
	dirs, err := filepath.Glob(filepath.Join(storeDir, AsideDir, "*", "*"))
	var streams []string
	for _, set := range kept {
		if set.IsDir() {
			streams = append(streams, set.Name())
		}
	}
	for _, dir := range dirs {
		streams = append(streams, filepath.Base(filepath.Dir(dir)))
	}
	slices.Sort(streams)
	return slices.Compact(streams), err
}

// KeptBeside is how much of the volume the files take, before the member's server starts, that it keeps of whole copies and
// the server doesn't have too, what was set aside of them included. They give way as the volume fills ([Watch.LeaveFree]).
func KeptBeside(storeDir string) (bytes int64, err error) {
	sets, err := lastwhole.Open(storeDir)
	for _, stream := range sets.Streams() {
		_, taken, unread := lastwhole.Beside(sets.Blocks(stream), blocksAt(storeDir)(stream))
		bytes, err = bytes+taken, errors.Join(err, unread)
	}
	untold, unread := untoldIn(storeDir)
	err = errors.Join(err, unread)
	for i, a := range untold {
		room, unread := a.room(storeDir, untold[i+1:])
		bytes, err = bytes+room.Taken, errors.Join(err, unread)
	}
	return bytes, err
}

// Kept is what [Kept] says, by the last look. A nil watch keeps none.
func (w *Watch) Kept() Kept {
	if w == nil {
		return Kept{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.kept
}

// LeaveFree tells the watch how much of its volume others need, before the blocks it keeps may take any
// ([Kept]). Until then that is [roomLeft].
func (w *Watch) LeaveFree(bytes func() (int64, error)) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.needed = bytes
}

// renews makes the set of each stream whose copies are all there and whole now that of this member's, once a
// minute, by the last answers of the others, and ends the others at their last look ([mender.settles]).
//
// WHAT THE SERVER HAS DROPPED SINCE THE LAST TIME may be gone from every copy, so its names go only where
// it is accounted for ([wholes.accounted]). Else they are set aside, for as long as a short copy's blocks are.
func (m *mender) renews(ctx context.Context, own map[string]streamCopy, now time.Time) {
	w, k, log := m.w, &m.w.wholes, logging.Get("shortcopy")
	k.open(w.storeDir)
	errs := []error{m.followsStreams(ctx, own, now)}
	w.mu.Lock()
	w.marks(now)
	all := w.record.allWhole(own, k, m.ends, now)
	w.mu.Unlock()
	errs = append(errs, m.makesRoom(all, own, now), m.settles(ctx, all, now))
	read := w.readersOf(all)
	var untold Kept
	for _, stream := range slices.Sorted(maps.Keys(all)) {
		if ctx.Err() != nil {
			break // As in [mender.settles].
		}
		is := all[stream]
		live := blocksAt(w.storeDir)(stream)
		was, kept := k.sets.Of(stream)
		gone, err := k.sets.Gone(stream, live)
		if is.letters != nil {
			is.letters.readers = read[stream]
		}
		if err == nil && kept && !k.accounted(stream, was, is) {
			var bytes int64
			if bytes, err = m.keepsMissed(stream, was, is, gone.Names, now); bytes > 0 {
				untold.Streams, untold.Bytes = untold.Streams+1, untold.Bytes+bytes
				k.counted = time.Time{}
			}
		}
		switch {
		case err != nil:
		case is.named():
			err = k.sets.Renew(stream, is.Copy, live, gone)
		case kept:
			err = k.sets.Drop(stream) // The others' to keep, or nobody's.
		}
		if err != nil && (kept || !errors.Is(err, fs.ErrNotExist)) { // One kept in memory has no blocks.
			errs = append(errs, err)
			continue
		}
		k.at[stream], k.first[stream] = now, firstWhole{at: now, runs: is.runs}
		delete(k.settled, stream)
		if delete(k.letters, stream); is.letters != nil {
			k.letters[stream] = *is.letters
		}
	}
	k.says(errors.Join(append(errs, k.sets.Note())...))
	if untold.Streams > 0 {
		log.Info("whole_copies_set_aside", "streams", untold.Streams, "bytes", untold.Bytes, "dir", filepath.Join(w.storeDir, AsideDir),
			"detail", "the broker dropped messages of these streams while a member was away or another one began to lead, and nobody can tell "+
				"whether all of them were read or replaced. The blocks that held them stay until every copy has been whole for three days")
	}
	m.counts(now)
}

// marks notes on each set what this member heard since it was renewed after which a copy may have lost messages, though the next
// looks find all alike ([lastwhole.Copy.Doubt]). w.mu is held.
//
//   - A START AFTER ANYTHING BUT THE CLEAN STOP OF THE RUN KNOWN HERE: a crash, a block file gone, a new store or an older one put
//     back, or a run in between that this member didn't hear of.
//   - A MEMBER THAT ANSWERS AGAIN on the run it had, so it or this one was cut off.
//   - TWO COPIES THAT DIFFER, for however short a time ([record.parts]).
//
// WHERE ONE WAS SHOWN TO LACK SOMETHING, that is noted too ([lastwhole.Copy.Short]): of this member's as soon as a person is told, of
// another's once looks at it are given up for a minute. One look alone shows nothing, though it calls a log's copy short.
func (w *Watch) marks(now time.Time) {
	k, r := &w.wholes, w.record
	r.givesUp(now)
	for _, stream := range k.sets.Streams() {
		of, _ := k.sets.Of(stream)
		shown, strayed := r.strayed[stream]
		short := !shown.IsZero()
		for p, d := range r.differs {
			_, tell := d.told()
			short = short || p.stream == stream && tell
		}
		runs, doubt := maps.Clone(of.Runs), strayed || r.saysShort(stream) && !r.looksOn(stream)
		for member, run := range of.Runs {
			is, said := r.runs[peerID(member)], r.said[peerID(member)]
			if is.server == "" || peerID(member) != r.self && said.server != is.server {
				continue // Not heard yet.
			}
			doubt = doubt || run != is.server && (run != is.after || is.differed(stream)) || said.since.After(said.came) && said.since.After(k.at[stream])
			runs[member] = is.server
		}
		k.sets.Follow(stream, runs, doubt, short)
	}
}

// marksLast is that for what came since the last look, on a member that stops: the next run knows nothing of it.
func (w *Watch) marksLast() {
	if w.storeDir == "" {
		return
	}
	w.wholes.open(w.storeDir)
	w.mu.Lock()
	w.marks(time.Now())
	w.mu.Unlock()
	w.wholes.says(w.wholes.sets.Note())
}

// parting is two copies of a stream that differed at a look, this member's and another's, until both are counted behind one entry: since
// when, the other member's run, which of the two held fewer, and how often they differed there too.
type parting struct {
	at     time.Time
	server string
	fewer  []peerID
	apart  int
}

// readsApart is how often in a row, a quarter of a second apart, two copies of a mailbox differ as by what was just read before one of
// them lacks letters ([streamCopy.readApart]). Measured on whole copies at 33 letters a second: at 19 of 289 such counts, by one letter
// or two. A LOST FIRST BLOCK LOOKS THE SAME, and it stays, so the third count finds it.
const readsApart = 3

// parts notes that p's copy and this member's differ, and that member holds fewer. THAT SAYS NOTHING YET while the stream is written or
// read, since one member drops a message a moment before the other does: measured on whole copies at 33 letters a second, one look
// in ten, and one in 850 on a bucket. So the look goes on ([record.itself]) until both were counted behind the same entry of their
// log, where they are alike or one lacks something.
func (r *record) parts(p pair, member peerID, now time.Time) {
	d, open := r.parted[p]
	if !open {
		d.at, d.server = now, r.said[p.member].server
	}
	d.fewer = append(d.fewer, member)
	r.parted[p] = d
	if member == r.self {
		delete(r.shorter, p)
		return
	}
	s, found := r.shorter[p]
	if !found || now.Sub(s.last) > 2*lookEvery {
		s.since = now
	}
	s.last = now
	r.shorter[p] = s
}

// strays ends that look at p's copy with one of the two in doubt: whoever leads steps over what its member's copy lacks, and once the
// others dropped that too no look tells it. short is whether the look showed, at now, that one of them lacks something.
func (r *record) strays(p pair, short bool, now time.Time) {
	if !short {
		now = r.strayed[p.stream]
	}
	r.strayed[p.stream] = now
	delete(r.parted, p)
}

// levels ends it where the two were counted behind one entry: they are alike, or one lacks something, which is known at once unless it
// may have been read ([readsApart]). WHAT ONE LOOK SAID OF ANY STREAM BUT A MAILBOX goes with it, which says short at once where a
// mailbox's has to stand ([record.fullest]). NOT WHERE THIS MEMBER'S OWN LACKS SOMETHING TOO: one that is alike is as short as that.
func (r *record) levels(p pair, alike, read bool, now time.Time) {
	d, open := r.parted[p]
	d.apart++
	short := !alike && (!read || d.apart == readsApart)
	switch {
	case !open:
		return
	case d.server != r.said[p.member].server, short:
		r.strays(p, short, now)
		return
	case !alike:
		r.parted[p] = d
		return
	}
	delete(r.parted, p)
	delete(r.shorter, p)
	if !r.own[p.stream].dropsOnAcks && r.mends(p, false, now) {
		delete(r.differs, p)
		if r.told(p) == copyLacking && !r.runs[p.member].crashed && !r.lacks(p.stream, r.self) {
			r.weighed(p, copyWhole, lack{})
		}
	}
}

// levelling is whether that look at p's copy goes on still.
func (r *record) levelling(p pair, now time.Time) bool {
	d, open := r.parted[p]
	return open && now.Sub(d.at) < closeFor
}

// leads has two copies of stream strayed where member, which held fewer, begins to lead it or a reader before that look is over.
func (r *record) leads(stream string, member peerID) {
	for p, d := range r.parted {
		if p.stream == stream && slices.Contains(d.fewer, member) {
			r.strays(p, false, time.Time{})
		}
	}
}

// givesUp ends every such look that goes on for longer than it may, as where the stream is too busy. Nothing can tell any more, BUT THE
// OTHER ONE'S COPY IS SHORT WHERE IT HELD FEWER FOR A MINUTE, at every look and count that could tell. Of whole ones in use none did
// for longer than 1.6 s, measured on 3,339 that differed.
func (r *record) givesUp(now time.Time) {
	for p, d := range r.parted {
		if now.Sub(d.at) > closeFor+closeGap {
			r.strays(p, r.shorter[p].stands(), now)
		}
	}
}

// looksOn is whether such a look at stream goes on.
func (r *record) looksOn(stream string) bool {
	return slices.ContainsFunc(slices.Collect(maps.Keys(r.parted)), func(p pair) bool { return p.stream == stream })
}

// looksAtNone is what is left to do for the sets where the server doesn't tell of its streams, as once it has switched them off:
// they end at their last look, and give way like any time. Both need the files alone.
func (m *mender) looksAtNone(ctx context.Context, now time.Time) {
	m.unreadWholes(m.settlesByFiles(ctx, now))
	m.counts(now)
}

func (m *mender) settlesByFiles(ctx context.Context, now time.Time) error {
	k := &m.w.wholes
	k.open(m.w.storeDir)
	return errors.Join(m.makesRoom(nil, nil, now), m.settles(ctx, nil, now), k.sets.Note())
}

// says logs once that the sets couldn't be renewed, or their note not written.
func (k *wholes) says(err error) {
	if err != nil && !k.failed {
		logging.Get("shortcopy").Warn("whole_copies_unkept", "error", err, "detail", "the blocks of this member's whole copies get no second name, "+
			"or it isn't noted what they are of, so a copy that is cut down to a short one's may leave nothing behind; tried again in a few seconds")
	}
	k.failed = err != nil
}

// unreadWholes says once that such a look failed.
func (m *mender) unreadWholes(err error) {
	k := &m.w.wholes
	if err != nil && !k.failed {
		logging.Get("shortcopy").Warn("whole_copies_unread", "error", err, "detail", "what this member keeps of whole copies can't be read or "+
			"copied while its server tells of no stream; tried again within a minute")
	}
	k.failed = err != nil
}

// settleAfter is how long after its last renewal a set ends at that, its last block copied. NOT AT THE FIRST LOOK THAT FINDS NO
// WHOLE GROUP: a mailbox written 50 times a second counted as anything else at 147 of 180 looks, and each such stretch would
// copy a block of up to 8 MiB. By two minutes, three mailboxes of three members were renewed 74 times in ten minutes, and one
// block was copied. A member's restart keeps the others from two whole looks for longer, so they copy the last block of each
// stream once: up to 4 MiB of one, measured. NOR LATER, though what the server writes behind the noted end isn't copied, and a
// start doesn't wait ([lastwhole.BeforeStart]): a server that sets a stream up anew while it runs, as after it was cut off, cuts
// the last block in place, and takes what it cut off from the set too.
const settleAfter = 2 * lookEvery

// settles ends each set that wasn't renewed for settleAfter at its last look, but those in renews.
//
// ONCE ITS LOOP IS TO END, A LOOK STOPS BETWEEN TWO STREAMS. The engine's start waits for it ([Watch.Refill]) and so does a node's stop
// ([Watch.Close]), and up to 8 MiB are copied for one stream, for all of them at the same look. NOTHING SAYS OF THE REST THAT IT WAS
// DONE, so the next loop does it, or the next start ([lastwhole.BeforeStart]).
func (m *mender) settles(ctx context.Context, renews map[string]wholeCopy, now time.Time) error {
	k := &m.w.wholes
	var errs []error
	for _, stream := range k.sets.Streams() {
		if ctx.Err() != nil {
			break
		}
		if _, is := renews[stream]; is || k.settled[stream] || now.Sub(k.at[stream]) < settleAfter {
			continue
		}
		_, err := k.sets.Settle(stream, blocksAt(m.w.storeDir)(stream))
		if lastwhole.NoRoom(err) {
			if err = k.sets.GiveUp(stream, lastwhole.Copy{}); err == nil {
				m.gaveUp([]string{stream}, now)
				saysGivenUp(m.w.storeDir, []string{stream}, 0)
			}
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		k.settled[stream], k.counted = true, time.Time{}
	}
	return errors.Join(errs...)
}

// followsStreams keeps the sets to the streams they are of. One whose raft group got another name is found by that at the
// next start ([lastwhole.BeforeStart]), and one whose stream somebody deleted goes at once, which a member asks for once
// a minute where nobody has a copy. SO DOES ONE THAT HOLDS NOTHING BUT WHAT SOMEBODY HAD THE STREAM LET GO OF ([streamCopy.letGo]),
// a loss before that or not, and whoever is away: that was to make room, of as much as the broker had.
func (m *mender) followsStreams(ctx context.Context, own map[string]streamCopy, now time.Time) (err error) {
	k := &m.w.wholes
	asks := now.Sub(k.asked) >= lookEvery
	for _, stream := range k.sets.Streams() {
		is, held := own[stream]
		was, _ := k.sets.Of(stream)
		same := held && !is.remade(was.Group, was.Created)
		switch {
		case same && was.Messages > 0 && is.letGo(was.Last):
			err = errors.Join(err, m.drops(ctx, stream, was, slog.LevelInfo, "somebody had the stream let go of all that it held then, so what this member "+
				"kept of its whole copy is gone too"))
		case same && is.group != was.Group:
			k.sets.Regroup(stream, is.group)
		case !held && asks:
			k.asked = now
			if !m.w.deleted(ctx, stream, own, now) {
				continue
			}
			err = errors.Join(err, m.drops(ctx, stream, was, slog.LevelWarn, "the cluster has no such stream any more, so what this member kept of its whole "+
				"copy is gone too: somebody deleted the stream, or this node joined another cluster, whose servers drop each stream that one doesn't know"))
		}
	}
	return err
}

// drops removes stream's set, which was of was, and says why.
func (m *mender) drops(ctx context.Context, stream string, was lastwhole.Copy, level slog.Level, why string) error {
	if err := m.w.wholes.sets.Drop(stream); err != nil {
		return err
	}
	logging.Get("shortcopy").Log(ctx, level, "whole_copies_dropped", "stream", stream, "messages", was.Messages, "bytes", was.Bytes,
		"store_dir", m.w.storeDir, "detail", why)
	return nil
}

// letGo is whether c has let go of every message up to last because somebody had the stream do so ([jsprovision.EmptiedThrough]). THAT
// ITS FIRST ONE LIES BEHIND THEM ISN'T ENOUGH: so it does once a server has lost its only file.
func (c streamCopy) letGo(last uint64) bool { return last <= c.emptied && last < c.first }

// wholeCopy is this member's copy of a stream whose copies are all whole, or of one it has none of the leader's.
type wholeCopy struct {
	lastwhole.Copy
	members []peerID
	runs    map[peerID]heardRun // Of members.
	letters *letters            // A mailbox's.
	held    bool                // By this member.
	// replaces is whether a message replaces the last one of its subject ([streamCopy]).
	replaces bool
}

// named is whether this member keeps a set of it: not of what it has no copy of, nor of what nobody else has.
func (c wholeCopy) named() bool { return c.held && len(c.members) > 1 }

// allWhole is the streams of own, and of the sets, whose copies are all there and whole at now, and were a minute ago or more.
//
// EVERY COPY COUNTS, and by more than one look at the counts: one whose server started after a crash once it is
// proven ([record.proves]), and one that was away once it was seen whole since ([record.doubts]). Of a stream this member
// has no copy of any more, the counts of now decide.
//
// AND AT TWO LOOKS A MINUTE APART, each by its own answers ([freshFor]), with no start of any server in between and none
// cut off. What a set is renewed as is what the next look judges by ([wholes.accounted]), so a short copy that is called whole
// once, as one just started may be, has everybody throw away what the server then drops. A look in between that can't tell
// changes nothing, since a mailbox that is read counts as whole at one look in five. ONE THAT SHOWS A LOSS BEGINS ANEW, by answers
// from after it. Of a mailbox's short copy the counts say no more than that they can't tell, so that is noted ([record.strays]).
func (r *record) allWhole(own map[string]streamCopy, k *wholes, ends ends, now time.Time) map[string]wholeCopy {
	out := map[string]wholeCopy{}
	streams := slices.Sorted(maps.Keys(own))
	for _, stream := range k.sets.Streams() {
		if _, held := own[stream]; !held {
			streams = append(streams, stream)
		}
	}
	maps.DeleteFunc(k.first, func(stream string, _ firstWhole) bool { return !slices.Contains(streams, stream) })
	for _, stream := range streams {
		mine, held := own[stream]
		state := r.group(stream, own, ends, now)
		if held && r.saysShort(stream) || !held && state == groupShort {
			delete(k.first, stream)
			continue
		}
		leader, _ := leading(r.copiesOf(stream, own, now))
		if state != groupWhole || held && !r.staysWhole(stream, leader.members) || r.looksOn(stream) {
			continue
		}
		runs := r.runsOf(leader.members)
		first, seen := k.first[stream]
		if !seen || !maps.Equal(first.runs, runs) || !first.at.After(r.strayed[stream].Add(freshFor)) {
			k.first[stream] = firstWhole{at: now, runs: runs}
			continue
		}
		// As looks are, give or take: 57.5 s. By the full minute, one that came a moment early put a renewal off by a minute.
		if apart := lookEvery - relookEvery/2; now.Sub(first.at) < apart || now.Sub(k.at[stream]) < apart {
			continue
		}
		if !held {
			mine = leader
		}
		c := wholeCopy{members: leader.members, runs: runs, held: held, replaces: leader.replaces, Copy: lastwhole.Copy{Group: leader.group, Created: mine.created, At: now.UTC(),
			Runs: map[string]string{}, Leader: string(leader.member), Server: leader.server, Led: leader.ledSince, Messages: mine.msgs, First: mine.first, Last: mine.last}}
		for member, run := range runs {
			c.Runs[string(member)] = run.server
		}
		delete(r.strayed, stream)
		if leader.dropsOnAcks {
			c.letters = &letters{starts: map[peerID]string{}}
			for member, of := range r.copiesOf(stream, own, now) {
				c.letters.starts[member] = of.server
			}
		}
		out[stream] = c
	}
	return out
}

// saysShort is whether this member's copy of stream, or another's, was found to lack something.
func (r *record) saysShort(stream string) bool {
	if _, short := r.fullest(stream); short {
		return true
	}
	return slices.ContainsFunc(slices.Collect(maps.Keys(r.full[stream])), func(member peerID) bool {
		return r.told(pair{stream, member}) == copyLacking
	})
}

// runsOf is the start of each of members' servers that was heard last.
func (r *record) runsOf(members []peerID) map[peerID]heardRun {
	out := map[peerID]heardRun{}
	for _, member := range members {
		if out[member] = (heardRun{server: r.said[member].server, since: r.said[member].since}); member == r.self {
			out[member] = heardRun{server: r.runs[member].server}
		}
	}
	return out
}

// staysWhole is whether no look since may have found a copy of stream cut down, this member's or another's of members.
func (r *record) staysWhole(stream string, members []peerID) bool {
	if _, short := r.fullest(stream); short || r.runs[r.self].crashed && !r.proven(stream, members) {
		return false
	}
	return !slices.ContainsFunc(members, func(member peerID) bool {
		return member != r.self && !r.countsWhole(pair{stream, member})
	})
}

// accounted is whether what the server dropped of stream since its copies were was is accounted for now that
// they are is, without a look at what the blocks held.
//
//   - ANOTHER STREAM OF THAT NAME: somebody deleted this one, or put a backup in its place.
//   - NO COPY IN DOUBT SINCE THEN, and the members it had ([Watch.marks]): whoever led had a whole copy, so what it had the others
//     drop was read, replaced, expired or over a limit.
//   - NO LEADER ACCOUNTS FOR ANYTHING ONCE A COPY WAS SHOWN TO BE SHORT ([lastwhole.Copy.Short]): it may have been the leader's own.
//   - THE SAME LEADER SINCE BEFORE THEN ([lastwhole.Copy.SameLead]): its copy was whole, so what it dropped had expired,
//     was replaced or was over a limit.
//   - A MAILBOX'S LETTERS are dropped by whoever leads the consumers, each of which steps over what its member's
//     copy lacks. So every one has to have the leader it had, and no server to have started since, or no letter
//     to have waited. A run of this member that is new knows of neither.
func (k *wholes) accounted(stream string, was lastwhole.Copy, is wholeCopy) bool {
	if was.At.IsZero() {
		return false // Of what, nobody noted.
	}
	if (streamCopy{group: is.Group, created: is.Created}).remade(was.Group, was.Created) {
		return true
	}
	if !was.Doubt && maps.Equal(was.Runs, is.Runs) {
		return true
	}
	if was.Short {
		return was.Messages == 0
	}
	if is.letters == nil {
		return was.SameLead(is.Copy)
	}
	before, known := k.letters[stream]
	return was.Messages == 0 || known && maps.Equal(before.starts, is.letters.starts) &&
		!slices.ContainsFunc(slices.Collect(maps.Keys(before.readers)), func(reader string) bool {
			leads := before.readers[reader]
			return leads == "" || is.letters.readers[reader] != leads
		})
}

// mayLack is the blocks of stream's set that the server has still, and that may have held messages which it dropped since its copies
// were was, now that they are is. gone is those that it hasn't.
//
// A MESSAGE GOES WITHOUT ITS BLOCK TOO, and the set is renewed by that block without it: measured with 8 letters of 64 that a
// short leader had dropped, no file had them any more. THE COUNT SAYS HOW MANY WENT, of what the copy held and what was
// written since, not which. Where only the first ones did, the lowest block that is left had them, else any one may have. In a
// bucket each write drops a value, so there only fewer keys than before are any. A COUNT IS TOO HIGH after a
// file was lost until the broker reads it again: until then nothing is noticed here.
func (k *wholes) mayLack(stream string, was lastwhole.Copy, is wholeCopy, gone []string) ([]string, error) {
	dropped := was.Dropped(is.Copy)
	if is.replaces {
		dropped = was.Messages - min(is.Messages, was.Messages)
	}
	if dropped == 0 {
		return nil, nil
	}
	names, err := k.sets.Names(stream)
	left := slices.DeleteFunc(names, func(name string) bool { return slices.Contains(gone, name) })
	if was.Dense() && is.Dense() {
		left = left[:min(1, len(left))]
	}
	return left, err
}

// readersOf is who leads each consumer of the mailboxes among all, by stream, as this member's server knows it. ONE THAT KEEPS
// NOTHING IS LEFT OUT, neither a name to come back to nor an acknowledgement: no letter waits for it.
func (w *Watch) readersOf(all map[string]wholeCopy) map[string]map[string]string {
	if !slices.ContainsFunc(slices.Collect(maps.Values(all)), func(c wholeCopy) bool { return c.letters != nil }) {
		return nil
	}
	opts := asked
	opts.Consumer = true
	info, err := w.ns.Jsz(&opts)
	if err != nil {
		return nil
	}
	out := map[string]map[string]string{}
	for _, account := range info.AccountDetails {
		if account == nil || account.Id != server.DEFAULT_GLOBAL_ACCOUNT {
			continue
		}
		for _, s := range account.Streams {
			out[s.Name] = map[string]string{}
			for _, c := range s.Consumer {
				if c == nil || c.Config == nil || c.Config.Durable == "" && c.Config.AckPolicy == server.AckNone {
					continue
				}
				if out[s.Name][c.Name] = ""; c.Cluster != nil {
					out[s.Name][c.Name] = c.Cluster.Leader
				}
			}
		}
	}
	return out
}

// keepsMissed sets aside, as of was, what stream's set has of messages that the server dropped until its copies were is and nobody
// can tell why: the blocks of gone, which it hasn't any more, and beside those the ones that it has without them
// ([wholes.mayLack]). Both or neither, so that a look that failed can be done again.
func (m *mender) keepsMissed(stream string, was lastwhole.Copy, is wholeCopy, gone []string, now time.Time) (bytes int64, err error) {
	w, k := m.w, &m.w.wholes
	left, err := k.mayLack(stream, was, is, gone)
	if err != nil || len(gone)+len(left) == 0 {
		return 0, err
	}
	if _, err = k.sets.Settle(stream, blocksAt(w.storeDir)(stream)); err != nil {
		return 0, err
	}
	var made []*aside
	for i, names := range [][]string{gone, left} {
		if len(names) == 0 {
			continue
		}
		a, failed := w.keepsUntold(stream, was, names, i == 1, now.Add(time.Duration(i)*time.Millisecond)) // Each has a name of its own.
		if failed != nil {
			for _, a := range made {
				failed = errors.Join(failed, a.remove())
			}
			return 0, failed
		}
		made, bytes = append(made, a), bytes+a.Bytes
	}
	m.untold[stream] = append(m.untold[stream], made...)
	return bytes, nil
}

// keepsUntold sets the blocks of names aside that stream's set has as of was. gap is whether the server has them too.
func (w *Watch) keepsUntold(stream string, was lastwhole.Copy, names []string, gap bool, now time.Time) (*aside, error) {
	a := known{Stream: stream, Group: was.Group, Created: was.Created, Since: was.At,
		Held: &counts{Messages: was.Messages, First: was.First, Last: was.Last, At: was.At}}.aside(w.storeDir, now)
	a.Outcome, a.Gap = outcomeUntold, gap
	dir := a.dir
	a.dir += unfinished
	err := a.fill(w.wholes.sets.Blocks(stream), names, "")
	if err == nil {
		err = a.named(w.storeDir, dir)
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("shortcopy: set blocks of stream %s aside of which its server dropped messages: %w", stream, err), os.RemoveAll(a.dir))
	}
	a.dir = dir
	return a, nil
}

// makesRoom has whole sets go, the one that names most first, until the volume has free what others need there, what copies that
// have no set are still to be sent, and what the rest may still take ([lastwhole.Sets.GiveWay]). One of renews that is to go gets
// no names. Where that isn't enough, what was set aside goes too ([untoldGo]).
func (m *mender) makesRoom(renews map[string]wholeCopy, own map[string]streamCopy, now time.Time) error {
	w, k := m.w, &m.w.wholes
	leads, sent := map[string]int64{}, int64(0)
	w.mu.Lock()
	needed := w.needed
	for _, stream := range slices.Concat(k.sets.Streams(), slices.Collect(maps.Keys(own))) {
		leader, led := leading(w.record.copiesOf(stream, own, now))
		_, kept := k.sets.Of(stream)
		_, renewed := renews[stream]
		switch {
		case led && (kept || renewed):
			leads[stream] = int64(leader.bytes)
		case led:
			sent += max(int64(leader.bytes)-int64(own[stream].bytes), 0)
		}
	}
	w.mu.Unlock()
	if now.Sub(k.weighed) >= lookEvery {
		needs, err := int64(roomLeft), error(nil)
		if needed != nil {
			needs, err = needed()
		}
		if err == nil {
			k.needs, k.weighed = needs, now
		} else { // Until it can be told, what was so, and no less than at a start.
			k.needs = max(k.needs, roomLeft)
		}
	}
	owes, err := k.owes, error(nil)
	if k.counted.IsZero() {
		owes, err = gapsOwed(w.storeDir)
	}
	way, unread := roomOn(w.storeDir, max(k.needs, k.wanted)+sent, owes)
	if err = errors.Join(err, unread); err != nil {
		clear(renews) // Nobody can tell whether they fit.
		return err
	}
	var lacked []string
	for _, stream := range k.sets.Streams() {
		if of, _ := k.sets.Of(stream); of.Lacks {
			lacked = append(lacked, stream)
		}
	}
	way.Leads, way.Renews = leads, map[string]lastwhole.Copy{}
	for stream, is := range renews {
		if is.named() {
			way.Renews[stream] = is.Copy
		}
	}
	given, err := k.sets.GiveWay(way)
	k.wanted = 0
	for _, stream := range given.Streams {
		delete(renews, stream)
	}
	m.gaveUp(given.Streams, now)
	saysGivenUp(w.storeDir, slices.DeleteFunc(given.Streams, func(stream string) bool { return slices.Contains(lacked, stream) }), given.Bytes)
	went := given.First > 0
	if given.Short {
		more, unremoved := untoldGo(w.storeDir)
		went, err = went || more, errors.Join(err, unremoved)
	}
	if went {
		for stream, all := range m.untold {
			m.untold[stream] = slices.DeleteFunc(all, func(a *aside) bool { _, gone := os.Stat(a.dir); return errors.Is(gone, fs.ErrNotExist) })
		}
		k.counted = time.Time{}
	}
	return err
}

// gaveUp notes that the sets of streams went for want of room, which are made again no sooner than a copy that lacked room is
// tried again.
func (m *mender) gaveUp(streams []string, now time.Time) {
	k := &m.w.wholes
	for _, stream := range streams {
		k.at[stream], k.settled[stream] = now.Add(againAfter-lookEvery), true
		delete(k.letters, stream)
		k.counted = time.Time{}
	}
}

// saysGivenUp logs that what was kept of streams went for want of room, if anything did. Once for each, though a set that found
// no room is tried again every ten minutes.
func saysGivenUp(storeDir string, streams []string, bytes int64) {
	if len(streams) == 0 {
		return
	}
	logging.Get("shortcopy").Warn("whole_copies_given_up", "streams", streams, "bytes", bytes, "store_dir", storeDir,
		"detail", "the volume under stream.store_dir hasn't room for what this member keeps of these streams' whole copies beside what the node "+
			"needs there, so that is gone. A copy of them that is cut down to a short one's leaves nothing behind until there is room and all are "+
			"seen whole again")
}

// counts notes once a minute what is kept beside the server's own blocks.
func (m *mender) counts(now time.Time) {
	w, k := m.w, &m.w.wholes
	if now.Sub(k.counted) < lookEvery {
		return
	}
	k.counted = now
	var kept Kept
	streams := map[string]bool{}
	for _, stream := range k.sets.Streams() {
		if of, _ := k.sets.Of(stream); of.Lacks {
			kept.GivenUp++
		}
		if !k.at[stream].Equal(now) && k.sets.Read(stream, blocksAt(w.storeDir)(stream)) != nil {
			continue // The next look that needs it says why.
		}
		if taken := k.sets.Taken(stream); taken > 0 {
			streams[stream], kept.Bytes = true, kept.Bytes+taken
		}
	}
	if len(streams) > 0 {
		kept.Dirs = append(kept.Dirs, filepath.Join(w.storeDir, lastwhole.Dir))
	}
	if len(m.untold) > 0 {
		kept.Dirs = append(kept.Dirs, filepath.Join(w.storeDir, AsideDir))
	}
	k.owes = 0
	for stream, all := range m.untold {
		for i, a := range all {
			if room, err := a.room(w.storeDir, all[i+1:]); err == nil {
				kept.Bytes += room.Taken
				k.owes += room.Owed
			}
			streams[stream] = true
			if goes := a.goes(now); goes.After(kept.Goes) {
				kept.Goes = goes
			}
		}
	}
	if kept.Streams = len(streams); kept.Streams > 0 && !k.until.IsZero() {
		kept.Goes = k.until
	}
	w.mu.Lock()
	w.kept = kept
	w.mu.Unlock()
}
