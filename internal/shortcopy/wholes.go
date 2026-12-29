package shortcopy

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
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
	// Goes is the earliest that the last of those set aside is removed. Zero where none is.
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
	// counted is when the blocks that are kept were last counted, and failed whether the last look couldn't renew a set.
	counted time.Time
	failed  bool
	// needs is what the volume has to have free, by what [Watch.LeaveFree] was told at weighed, and wanted
	// what a copy that is to be refilled found missing since the last look ([Watch.lacksRoom]).
	needs, wanted int64
	weighed       time.Time
	// asked is when the cluster was last asked for streams that nobody has a copy of.
	asked time.Time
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

// roomOn is what the volume of storeDir has for the sets where others need leave of it.
func roomOn(storeDir string, leave int64) (lastwhole.Way, error) {
	is, err := machine.StatVolume(storeDir)
	return lastwhole.Way{Free: is.Available, Used: int64(is.Blocks-is.Free) * is.Block, Leave: leave, Live: blocksAt(storeDir)}, err
}

// copiesBlocks has the sets outlast the start of this member's server, as far as the volume has room for them beside it and leave
// ([lastwhole.BeforeStart]).
func copiesBlocks(storeDir string, leave int64) {
	log := logging.Get("shortcopy")
	var did lastwhole.Started
	way, err := roomOn(storeDir, leave)
	if err == nil {
		did, err = lastwhole.BeforeStart(storeDir, way, func(group string) string { return GroupDir(storeDir, group) })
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
	for _, a := range untold {
		took, unread := a.takes(storeDir)
		if unread = errors.Join(unread, a.remove()); unread != nil {
			err = errors.Join(err, unread)
			continue
		}
		streams, bytes = append(streams, a.Stream), bytes+took
	}
	return streams, bytes, err
}

// takes is the size of the blocks that a has and the server doesn't.
func (a *aside) takes(storeDir string) (int64, error) {
	_, taken, err := lastwhole.Beside(filepath.Join(a.dir, blocksDir), blocksAt(storeDir)(a.Stream))
	return taken, err
}

// forgetWholes removes all that a member kept of whole copies which runs alone from now on. NOBODY IS LEFT TO COMPARE IT WITH, so
// no look would ever renew it, have it give way or find that it has been kept for long enough.
func forgetWholes(storeDir string) error {
	bytes, err := KeptBeside(storeDir)
	sets, unread := lastwhole.Open(storeDir)
	err = errors.Join(err, unread)
	streams := sets.Streams()
	for _, stream := range streams {
		err = errors.Join(err, sets.Drop(stream))
	}
	untold, _, unread := removesUntold(storeDir)
	if err = errors.Join(err, unread, sets.Note()); bytes > 0 {
		logging.Get("shortcopy").Info("whole_copies_removed", "streams", slices.Compact(slices.Sorted(slices.Values(slices.Concat(streams, untold)))),
			"bytes", bytes, "store_dir", storeDir, "detail", "this node runs alone now, and one that does keeps nothing of the copies that were whole in its fleet")
	}
	return err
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
	for _, a := range untold {
		taken, unread := a.takes(storeDir)
		bytes, err = bytes+taken, errors.Join(err, unread)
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
	all := w.record.allWhole(own, k, m.ends, now)
	w.mu.Unlock()
	errs = append(errs, m.makesRoom(all, own, now), m.settles(all, now))
	read := w.readersOf(all)
	var untold Kept
	for _, stream := range slices.Sorted(maps.Keys(all)) {
		is := all[stream]
		live := blocksAt(w.storeDir)(stream)
		was, kept := k.sets.Of(stream)
		gone, err := k.sets.Gone(stream, live)
		if is.letters != nil {
			is.letters.readers = read[stream]
		}
		if err == nil && len(gone.Names) > 0 && !k.accounted(stream, was, is) {
			if _, err = k.sets.Settle(stream, live); err == nil {
				err = w.keepsUntold(stream, was, gone.Names, k.sets.Blocks(stream), now)
			}
			if err == nil {
				untold.Streams, untold.Bytes = untold.Streams+1, untold.Bytes+gone.Bytes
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
	err := errors.Join(append(errs, k.sets.Note())...)
	if err != nil && !k.failed {
		log.Warn("whole_copies_unkept", "error", err, "detail", "the blocks of this member's whole copies get no second name, so a copy "+
			"that is cut down to a short one's leaves nothing behind; tried again in a few seconds")
	}
	k.failed = err != nil
	if untold.Streams > 0 {
		log.Info("whole_copies_set_aside", "streams", untold.Streams, "bytes", untold.Bytes, "dir", filepath.Join(w.storeDir, AsideDir),
			"detail", "the broker dropped blocks of these streams while a member was away or another one began to lead, and nobody can tell "+
				"whether all they held was read or replaced. They stay until every copy has been whole for three days")
	}
	m.counts(now)
}

// looksAtNone is what is left to do for the sets where the server doesn't tell of its streams, as once it has switched them off:
// they end at their last look, and give way like any time. Both need the files alone.
func (m *mender) looksAtNone(now time.Time) {
	k := &m.w.wholes
	k.open(m.w.storeDir)
	err := errors.Join(m.makesRoom(nil, nil, now), m.settles(nil, now), k.sets.Note())
	if err != nil && !k.failed {
		logging.Get("shortcopy").Warn("whole_copies_unread", "error", err, "detail", "what this member keeps of whole copies can't be read or "+
			"copied while its server tells of no stream; tried again in a few seconds")
	}
	k.failed = err != nil
	m.counts(now)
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
func (m *mender) settles(renews map[string]wholeCopy, now time.Time) error {
	k := &m.w.wholes
	var errs []error
	for _, stream := range k.sets.Streams() {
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
// a minute where nobody has a copy.
func (m *mender) followsStreams(ctx context.Context, own map[string]streamCopy, now time.Time) (err error) {
	k := &m.w.wholes
	asks := now.Sub(k.asked) >= lookEvery
	for _, stream := range k.sets.Streams() {
		is, held := own[stream]
		was, _ := k.sets.Of(stream)
		switch {
		case held && is.group != was.Group && !is.remade(was.Group, was.Created):
			k.sets.Regroup(stream, is.group)
		case !held && asks:
			k.asked = now
			if m.w.deleted(ctx, stream, own, now) {
				err = errors.Join(err, k.sets.Drop(stream))
			}
		}
	}
	return err
}

// wholeCopy is this member's copy of a stream whose copies are all whole, or of one it has none of the leader's.
type wholeCopy struct {
	lastwhole.Copy
	members []peerID
	runs    map[peerID]heardRun // Of members.
	letters *letters            // A mailbox's.
	held    bool                // By this member.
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
// changes nothing, since a mailbox that is read counts as whole at one look in five. One that says a copy is short begins anew.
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
		if state != groupWhole || held && !r.staysWhole(stream, leader.members) {
			continue
		}
		runs := r.runsOf(leader.members)
		first, seen := k.first[stream]
		if !seen || !maps.Equal(first.runs, runs) {
			k.first[stream] = firstWhole{at: now, runs: runs}
			continue
		}
		if apart := lookEvery - relookEvery/2; now.Sub(first.at) < apart || now.Sub(k.at[stream]) < apart { // As looks are, give or take.
			continue
		}
		if !held {
			mine = leader
		}
		c := wholeCopy{members: leader.members, runs: runs, held: held, Copy: lastwhole.Copy{Group: leader.group, Created: mine.created, At: now.UTC(),
			Leader: string(leader.member), Server: leader.server, Led: leader.ledSince, Messages: mine.msgs, First: mine.first, Last: mine.last}}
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
		out[member] = heardRun{server: r.said[member].server, since: r.said[member].since}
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

// keepsUntold sets the blocks of names aside that stream's set, in from, has as of was.
func (w *Watch) keepsUntold(stream string, was lastwhole.Copy, names []string, from string, now time.Time) error {
	a := known{Stream: stream, Group: was.Group, Created: was.Created, Since: was.At,
		Held: &counts{Messages: was.Messages, First: was.First, Last: was.Last, At: was.At}}.aside(w.storeDir, now)
	a.Outcome = outcomeUntold
	dir := a.dir
	a.dir += unfinished
	err := a.fill(from, names, "")
	if err == nil {
		err = a.named(w.storeDir, dir)
	}
	if err != nil {
		return errors.Join(fmt.Errorf("shortcopy: set blocks of stream %s aside that its server no longer has: %w", stream, err), os.RemoveAll(a.dir))
	}
	return nil
}

// makesRoom has whole sets go, the one that names most first, until the volume has free what others need there and what the
// rest may still take ([lastwhole.Sets.GiveWay]), so that none of them ever is why somebody lacks room. One of renews that is to
// go gets no names. Where that isn't enough, what was set aside goes too ([untoldGo]).
func (m *mender) makesRoom(renews map[string]wholeCopy, own map[string]streamCopy, now time.Time) error {
	w, k := m.w, &m.w.wholes
	leads := map[string]int64{}
	w.mu.Lock()
	needed := w.needed
	for _, stream := range slices.Concat(k.sets.Streams(), slices.Collect(maps.Keys(renews))) {
		if leader, led := leading(w.record.copiesOf(stream, own, now)); led {
			leads[stream] = int64(leader.bytes)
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
	way, err := roomOn(w.storeDir, max(k.needs, k.wanted))
	if err != nil {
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
	if given.Short {
		went, unremoved := untoldGo(w.storeDir)
		if err = errors.Join(err, unremoved); went {
			m.untold, k.counted = nil, time.Time{}
		}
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
		_, taken, err := lastwhole.Beside(k.sets.Blocks(stream), blocksAt(w.storeDir)(stream))
		if err == nil && taken > 0 {
			streams[stream], kept.Bytes = true, kept.Bytes+taken
		}
	}
	if len(streams) > 0 {
		kept.Dirs = append(kept.Dirs, filepath.Join(w.storeDir, lastwhole.Dir))
	}
	if len(m.untold) > 0 {
		kept.Dirs = append(kept.Dirs, filepath.Join(w.storeDir, AsideDir))
	}
	for stream, all := range m.untold {
		for _, a := range all {
			streams[stream], kept.Bytes = true, kept.Bytes+a.Bytes
			if goes := a.goes(now); goes.After(kept.Goes) {
				kept.Goes = goes
			}
		}
	}
	kept.Streams = len(streams)
	w.mu.Lock()
	w.kept = kept
	w.mu.Unlock()
}
