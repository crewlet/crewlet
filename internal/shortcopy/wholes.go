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

// Kept is the blocks this member keeps of copies as they were when all were last whole, and that its server
// no longer has (internal/shortcopy/lastwhole).
type Kept struct {
	// Streams is how many streams have any, and Bytes how much room those take.
	Streams int
	Bytes   int64
	// Dirs is where they are: under [lastwhole.Dir] while a copy is away or short, and once all are whole again under
	// [AsideDir], where nobody could tell why the blocks went.
	Dirs []string
	// Goes is the earliest that the last of those set aside is removed. Zero where none is.
	Goes time.Time
	// GivenUp is of how many streams some went for want of room.
	GivenUp int
}

// letters is what tells whether letters may have been dropped unread since a look: the start of each member's
// server, and who led each consumer that keeps something.
type letters struct {
	starts  map[peerID]string
	readers map[string]string
}

// wholes is what [Watch] knows of the sets. The one that judges what is set aside holds it ([mender.keep]).
type wholes struct {
	sets *lastwhole.Sets
	// at is when each set was renewed last in this run, and letters what a mailbox's was renewed by.
	at      map[string]time.Time
	letters map[string]letters
	// counted is when the blocks that are kept were last counted, tight whether the volume lacked room at
	// the last look and said whether that was logged since, and failed whether that look couldn't renew a set.
	counted             time.Time
	tight, said, failed bool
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
	k.at, k.letters = map[string]time.Time{}, map[string]letters{}
}

// copiesBlocks has the kept names outlast the start of this member's server ([lastwhole.BeforeStart]).
func copiesBlocks(storeDir string) {
	log := logging.Get("shortcopy")
	n, bytes, err := lastwhole.BeforeStart(storeDir, func(group string) string { return GroupDir(storeDir, group) },
		func(stream string) string { return filepath.Join(streamDir(storeDir, stream), blocksDir) })
	if err != nil {
		log.Warn("whole_copies_unread", "error", err,
			"detail", "the last blocks that this member kept of whole copies may be cut by this start, where its last run ended with a crash")
	}
	if n > 0 {
		log.Info("whole_copies_copied", "blocks", n, "bytes", bytes,
			"detail", "this member's last run didn't end with a clean stop, so its server may cut these blocks as it starts")
	}
}

// forgetWholes removes the sets of a member that runs alone from now on, but one that has what the server no longer does.
func forgetWholes(storeDir string) error {
	sets, err := lastwhole.Open(storeDir)
	for _, stream := range sets.Streams() {
		gone, unread := sets.Gone(stream, filepath.Join(streamDir(storeDir, stream), blocksDir))
		if unread == nil && len(gone.Names) == 0 {
			unread = sets.Drop(stream)
		}
		err = errors.Join(err, unread)
	}
	return errors.Join(err, sets.Note())
}

// KeptBeside is how much of the volume the blocks take, before the member's server starts, that it keeps of whole copies and
// the server has done with. They give way as the volume fills ([Watch.LeaveFree]).
func KeptBeside(storeDir string) (bytes int64, err error) {
	sets, err := lastwhole.Open(storeDir)
	for _, stream := range sets.Streams() {
		gone, unread := sets.Gone(stream, filepath.Join(streamDir(storeDir, stream), blocksDir))
		bytes, err = bytes+gone.Bytes, errors.Join(err, unread)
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
// minute, by the last answers of the others.
//
// WHAT THE SERVER HAS DROPPED SINCE THE LAST TIME may be gone from every copy, so its names go only where
// it is accounted for ([wholes.accounted]). Else they are set aside, for as long as a short copy's blocks are.
func (m *mender) renews(ctx context.Context, own map[string]streamCopy, now time.Time) {
	w, k, log := m.w, &m.w.wholes, logging.Get("shortcopy")
	k.open(w.storeDir)
	m.makesRoom(now)
	errs := []error{m.followsStreams(ctx, own, now)}
	w.mu.Lock()
	all := w.record.allWhole(own, k, m.ends, now)
	w.mu.Unlock()
	read := w.readersOf(all)
	var untold Kept
	for _, stream := range slices.Sorted(maps.Keys(all)) {
		is := all[stream]
		live := filepath.Join(streamDir(w.storeDir, stream), blocksDir)
		was, kept := k.sets.Of(stream)
		gone, err := k.sets.Gone(stream, live)
		if is.letters != nil {
			is.letters.readers = read[stream]
		}
		if err == nil && len(gone.Names) > 0 && !k.accounted(stream, was, is) {
			if err = w.keepsUntold(stream, was, gone.Names, k.sets.Blocks(stream), now); err == nil {
				untold.Streams, untold.Bytes = untold.Streams+1, untold.Bytes+gone.Bytes
			}
		}
		_, held := own[stream]
		switch {
		case err != nil:
		case held && len(is.members) > 1:
			err = k.sets.Renew(stream, is.Copy, live, gone)
		case kept:
			err = k.sets.Drop(stream) // The others' to keep, or nobody's.
		}
		if err != nil && (kept || !errors.Is(err, fs.ErrNotExist)) { // One kept in memory has no blocks.
			errs = append(errs, err)
			continue
		}
		k.at[stream] = now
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
	letters *letters // A mailbox's.
}

// allWhole is the streams of own, and of the sets, whose copies are all there and whole at now, but those
// renewed within the last minute.
//
// EVERY COPY COUNTS, and by more than one look at the counts: one whose server started after a crash once it is
// proven ([record.proves]), and one that was away once it was seen whole since ([record.doubts]). A set is what is
// left when such a word was wrong. Of a stream this member has no copy of any more, the counts of now decide.
func (r *record) allWhole(own map[string]streamCopy, k *wholes, ends ends, now time.Time) map[string]wholeCopy {
	out := map[string]wholeCopy{}
	streams := slices.Sorted(maps.Keys(own))
	for _, stream := range k.sets.Streams() {
		if _, held := own[stream]; !held {
			streams = append(streams, stream)
		}
	}
	for _, stream := range streams {
		if at, renewed := k.at[stream]; renewed && now.Sub(at) < lookEvery-relookEvery/2 || r.group(stream, own, ends, now) != groupWhole {
			continue
		}
		leader, _ := leading(r.copiesOf(stream, own, now))
		mine, held := own[stream]
		if held && !r.staysWhole(stream, leader.members) {
			continue
		}
		if !held {
			mine = leader
		}
		heard := now
		if leader.member != r.self {
			heard = r.said[leader.member].at
		}
		c := wholeCopy{members: leader.members, Copy: lastwhole.Copy{Group: leader.group, Created: mine.created, At: now.UTC(),
			Leader: string(leader.member), Led: heard.Add(-leader.ledFor).UTC(), Messages: mine.msgs, First: mine.first, Last: mine.last}}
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
//   - THE SAME LEADER SINCE BEFORE THEN: its copy was whole, so what it dropped had expired, was replaced or was
//     over a limit.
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
		return was.Leader == is.Leader && !is.Led.After(was.At)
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

// makesRoom gives up what is kept beside the server's own blocks where the volume has less free than others
// need there, so that none of it ever is why they lack room. What was set aside goes at the next look
// ([mender.keep]).
func (m *mender) makesRoom(now time.Time) {
	w, k := m.w, &m.w.wholes
	if now.Sub(k.weighed) >= lookEvery {
		w.mu.Lock()
		needed := w.needed
		w.mu.Unlock()
		needs, err := int64(roomLeft), error(nil)
		if needed != nil {
			needs, err = needed()
		}
		if err != nil {
			return // Until it can be told, whatever was so.
		}
		k.needs, k.weighed = needs, now
	}
	free, err := machine.FreeBytes(w.storeDir)
	if err != nil {
		return
	}
	k.tight, k.wanted = free < max(k.needs, k.wanted), 0
	if !k.tight {
		k.said = false
		return
	}
	streams, bytes := 0, int64(0)
	for _, stream := range k.sets.Streams() {
		gone, err := k.sets.Gone(stream, filepath.Join(streamDir(w.storeDir, stream), blocksDir))
		if err != nil || len(gone.Names) == 0 {
			continue
		}
		if err = k.sets.GiveUp(stream, gone); err == nil {
			streams, bytes = streams+1, bytes+gone.Bytes
		}
	}
	m.givenUp(streams, bytes)
}

// givenUp says once, until there is room again, that blocks went for want of it.
func (m *mender) givenUp(streams int, bytes int64) {
	k := &m.w.wholes
	if streams == 0 {
		return
	}
	k.counted = time.Time{}
	if k.said {
		return
	}
	k.said = true
	logging.Get("shortcopy").Warn("whole_copies_given_up", "streams", streams, "bytes", bytes, "store_dir", m.w.storeDir,
		"detail", "the volume under stream.store_dir is nearly full, so blocks that this member kept of whole copies are gone. "+
			"A copy of these streams that is cut down to a short one's leaves nothing behind until all are seen whole again")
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
		gone, err := k.sets.Gone(stream, filepath.Join(streamDir(w.storeDir, stream), blocksDir))
		if err == nil && len(gone.Names) > 0 {
			streams[stream], kept.Bytes = true, kept.Bytes+gone.Bytes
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
