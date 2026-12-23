package shortcopy

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/machine"
)

const (
	// freshFor is how old a report may be to act on: the answers to one ask of
	// everyone, at the ticks right after it.
	freshFor = 2 * relookEvery

	// answerWait bounds one request to the group's leader, and what the watch still
	// does for a lowered stream once it is closed.
	answerWait = 5 * time.Second

	// hearWait bounds the wait for the members' answers, which take under a
	// millisecond: past it one is away, which the look then says.
	hearWait = time.Second

	// letGoWait is how long this member waits for its server to drop the copy it
	// was let go with. Measured: 6 to 54 ms.
	letGoWait = 10 * time.Second

	// raiseAfter is how long a stream stays lowered before its leader puts the
	// count back: the member that lowered it takes letGoWait at most, and is gone.
	raiseAfter = 2 * letGoWait

	// againAfter is when a refill that failed is tried again. Each try leaves the
	// group one member fewer for a moment.
	againAfter = 10 * time.Minute
)

// groupState is what one look says of all copies of a stream.
type groupState int

const (
	// groupUnknown is a member that didn't answer, or counts that decide nothing.
	groupUnknown groupState = iota
	groupWhole
	groupShort
)

// refilling is a copy being taken anew.
type refilling struct {
	stream string
	since  time.Time
}

// mender is what only the mending goroutine holds.
type mender struct {
	w *Watch
	// filling is the one copy being taken anew. The next waits until it is whole.
	filling *refilling
	// tried is when a stream's refill last failed.
	tried map[string]time.Time
	// lowered is when a stream led here was first seen lowered, short when a set
	// aside stream's group was first seen short.
	lowered, short map[string]time.Time
	ends           ends
	// heard is when everyone was last asked for a judgement here, keeping whether
	// old blocks were kept at the last look.
	heard   time.Time
	keeping bool
	// warned is when the room the old blocks take was last warned about.
	warned time.Time
}

func newMender(w *Watch) *mender {
	return &mender{w: w, tried: map[string]time.Time{}, lowered: map[string]time.Time{},
		short: map[string]time.Time{}, ends: ends{map[string]uint64{}, map[string]uint64{}}}
}

// ends is how far any copy of a stream went, at the look before and at this one.
type ends struct{ before, now map[string]uint64 }

// next begins a new look.
func (e ends) next() {
	maps.Copy(e.before, e.now)
	clear(e.now)
}

func (e ends) note(stream string, copies map[string]streamCopy) {
	for _, c := range copies {
		e.now[stream] = max(e.now[stream], c.last)
	}
}

// reachedBy is whether c goes as far as any copy of stream did at the look before.
// One still being filled doesn't, however few messages the stream has, and its
// count, lower by no more than it is behind, says nothing.
func (e ends) reachedBy(c streamCopy, stream string) bool {
	before, looked := e.before[stream]
	return looked && c.last >= before
}

// Refill lets this member take a copy that stays short anew, and lets it finish
// what another member began, until [Watch.Close]. It changes streams' replica
// counts, so it is for a node that runs publishers: none does while a capacity
// operation is open, which changes streams too. A nil watch has nothing to refill,
// and streams kept in memory have no blocks to lose.
func (w *Watch) Refill(ctx context.Context) {
	if w == nil || w.storeDir == "" {
		return
	}
	w.refill.Do(func() {
		running, stop := context.WithCancel(context.WithoutCancel(ctx))
		w.stopMending = stop
		w.mending.Go(func() {
			m := newMender(w)
			tick := time.NewTicker(relookEvery)
			defer tick.Stop()
			for {
				select {
				case <-running.Done():
					return
				case <-tick.C:
					m.mend(running, time.Now())
				}
			}
		})
	})
}

// mend does what one tick finds to do: put a lowered stream's count back, judge
// what is set aside, and take one short copy anew.
func (m *mender) mend(ctx context.Context, now time.Time) {
	if m.asks(len(m.w.Short()) > 0, now) {
		m.w.hear(ctx)
		now = time.Now()
		m.heard = now
	}
	own, ok := m.w.ownCopies()
	if !ok || ctx.Err() != nil {
		return
	}
	m.ends.next()
	m.raiseLeft(ctx, own, now)
	kept := m.keep(ctx, own, now)
	if m.filling != nil {
		if m.groupOf(ctx, m.filling.stream, own, now) != groupWhole {
			return
		}
		logging.Get("shortcopy").Info("stream_copy_refilled", "stream", m.filling.stream,
			"took", now.Sub(m.filling.since).Round(time.Second))
		m.filling = nil
	}
	for _, s := range m.w.Short() {
		held := m.takeAnew(ctx, s, own, kept[s.Stream], now)
		m.w.mu.Lock()
		m.w.record.held[s.Stream] = held
		m.w.mu.Unlock()
		if held == "" {
			return
		}
	}
}

// asks is whether to judge by new answers: always while a copy is short or filling, and
// once a minute for what is set aside. The answers to the watch's own question can be as
// old as the ends they are held against, and a stream in use would seldom look whole.
func (m *mender) asks(short bool, now time.Time) bool {
	return short || m.filling != nil || m.keeping && now.Sub(m.heard) >= lookEvery
}

// hear asks every member for its counts and waits for the answers, for a member
// that has not answered since the last ask but one no longer than hearWait.
func (w *Watch) hear(ctx context.Context) {
	at := time.Now()
	w.askEveryone()
	for time.Since(at) < hearWait {
		select {
		case <-ctx.Done():
			return
		case <-time.After(askSpacing):
		}
		w.mu.Lock()
		waiting := slices.ContainsFunc(slices.Collect(maps.Values(w.record.said)), func(r report) bool { return r.at.Before(at) })
		w.mu.Unlock()
		if !waiting {
			return
		}
	}
}

// others is the other members' copies of stream, asked for now, by member. One that
// doesn't answer in time isn't among them, and one that holds none has the zero copy.
func (w *Watch) others(ctx context.Context, stream string) map[string]streamCopy {
	at := time.Now()
	w.hear(ctx)
	out := map[string]streamCopy{}
	w.mu.Lock()
	defer w.mu.Unlock()
	for member, said := range w.record.said {
		if !said.at.Before(at) {
			out[member] = said.copies[stream]
		}
	}
	return out
}

// letGo is the members whose copy the group dropped between two reports, before
// and after: a copy never goes back, so one that is gone, or ends earlier, is a new one.
func letGo(before, after map[string]streamCopy) (members []string) {
	for member, was := range before {
		if is, answered := after[member]; answered && is.last < was.last {
			members = append(members, member)
		}
	}
	slices.Sort(members)
	return members
}

// ownCopies is this member's copies as its server counts them now.
func (w *Watch) ownCopies() (map[string]streamCopy, bool) {
	opts := asked
	info, err := w.ns.Jsz(&opts)
	if err != nil {
		return nil, false
	}
	return copiesIn(info, w.ns.Name()), true
}

// groupOf judges the group of stream. One deleted from the cluster lacks nothing.
func (m *mender) groupOf(ctx context.Context, stream string, own map[string]streamCopy, now time.Time) groupState {
	m.w.mu.Lock()
	state := m.w.record.group(stream, own, m.ends, now)
	m.w.mu.Unlock()
	if state == groupUnknown && m.w.deleted(ctx, stream, own, now) {
		return groupWhole
	}
	return state
}

// copiesOf is the copies of stream the members report now, this one's among them,
// by member.
func (r *record) copiesOf(stream string, own map[string]streamCopy, now time.Time) map[string]streamCopy {
	out := map[string]streamCopy{}
	if c, ok := own[stream]; ok {
		out[r.self] = c
	}
	for member, said := range r.said {
		if c, ok := said.copies[stream]; ok && now.Sub(said.at) <= freshFor {
			out[member] = c
		}
	}
	return out
}

// group judges all copies of stream against its leader's. The member that asks
// need not hold one: a refilled copy may be made on another.
func (r *record) group(stream string, own map[string]streamCopy, ends ends, now time.Time) groupState {
	copies := r.copiesOf(stream, own, now)
	ends.note(stream, copies)
	leader, ok := leading(copies)
	if !ok || leader.lowered || leader.moving || len(leader.members) != leader.copies {
		return groupUnknown
	}
	state := groupWhole
	for _, member := range leader.members {
		c, ok := copies[member]
		if !ok {
			return groupUnknown
		}
		if member == leader.member {
			continue
		}
		theirs, its := judge(c, leader), judge(leader, c)
		switch {
		case !theirs.compared || !its.compared:
			return groupUnknown
		case theirs.missing > 0 || its.missing > 0:
			state = groupShort
		case !ends.reachedBy(c, stream):
			return groupUnknown
		}
	}
	return state
}

func leading(copies map[string]streamCopy) (streamCopy, bool) {
	for _, member := range slices.Sorted(maps.Keys(copies)) {
		if copies[member].leads {
			return copies[member], true
		}
	}
	return streamCopy{}, false
}

// spare judges whether the group can do without this member's copy of stream for as
// long as it takes to make it anew, and answers why not. Every other member has to
// be up, whole and at the log's end: the two of three that stay are all there is
// meanwhile, and confirm each write between them.
func (r *record) spare(stream string, own map[string]streamCopy, ends ends, now time.Time) (leader streamCopy, why string) {
	mine, copies := own[stream], r.copiesOf(stream, own, now)
	ends.note(stream, copies)
	if mine.copies < 2 || mine.lowered || mine.moving || len(mine.members) != mine.copies {
		return leader, "a member is leaving or joining the stream's group"
	}
	for _, member := range mine.members {
		if c, ok := copies[member]; !ok || c.group != mine.group {
			return leader, "member " + member + " is away"
		}
	}
	leader, ok := leading(copies)
	if !ok || judge(mine, leader).missing == 0 {
		return leader, "no member that holds more leads the stream"
	}
	for _, member := range mine.members {
		c := copies[member]
		if member == r.self || member == leader.member {
			continue
		}
		if judge(leader, c).missing > 0 {
			return leader, "member " + member + " holds messages the leader doesn't"
		}
		if judge(c, leader).missing > 0 {
			return leader, "member " + member + "'s copy is short too"
		}
		if !ends.reachedBy(c, stream) {
			return leader, "member " + member + " is still catching up"
		}
	}
	return leader, ""
}

// takeAnew takes this member's copy of a stream anew: it leaves the stream's group
// with the copy it has and joins it with none, which the leader fills. Its old
// blocks are set aside first. It answers why it didn't; nothing means the copy is
// on its way.
func (m *mender) takeAnew(ctx context.Context, s Short, own map[string]streamCopy, kept *aside, now time.Time) (held string) {
	if kept != nil {
		return fmt.Sprintf("it was refilled within the last days and the old blocks are still in %s, so this volume keeps losing files", kept.dir)
	}
	if at, ok := m.tried[s.Stream]; ok && now.Sub(at) < againAfter {
		m.w.mu.Lock()
		defer m.w.mu.Unlock()
		return m.w.record.held[s.Stream]
	}
	leader, why := m.spareNow(s.Stream, own, now)
	if why != "" {
		return why
	}
	free, err := machine.FreeBytes(m.w.storeDir)
	if err != nil {
		return "the volume's free space can't be read: " + err.Error()
	}
	if needs := int64(leader.bytes) + roomLeft; free < needs {
		return fmt.Sprintf("the volume has %d MiB free, and a second copy beside the old one needs %d", free>>20, needs>>20)
	}
	log := logging.Get("shortcopy").With("stream", s.Stream, "missing", s.Missing, "from", leader.member)
	a, err := m.refill(ctx, s.Stream)
	if err != nil {
		m.tried[s.Stream] = now
		log.Warn("stream_copy_not_refilled", "error", err, "again_in", againAfter)
		return "the last try failed: " + err.Error()
	}
	delete(m.tried, s.Stream)
	m.filling = &refilling{s.Stream, now}
	log.Warn("stream_copy_set_aside", "dir", a.dir, "bytes", a.Bytes, "removed_after", a.goes(now).UTC().Format(time.RFC3339),
		"detail", "this member's copy of the stream was short, and is made anew from the leader's. Its old blocks stay until every copy has been whole for three days in a row; if something turns out to be missing before that, copy the directory")
	return ""
}

// spareNow is [record.spare] under the watch's lock.
func (m *mender) spareNow(stream string, own map[string]streamCopy, now time.Time) (streamCopy, string) {
	m.w.mu.Lock()
	defer m.w.mu.Unlock()
	return m.w.record.spare(stream, own, m.ends, now)
}

// refill sets the copy's blocks aside, and has the group let this member go and take
// it in again.
//
// THE COUNT IS LOWERED FIRST: with as many copies asked for as there are members, the
// server refuses to remove one it can't replace. The leader then picks who goes, 50 ms
// later at the earliest, and may pick a whole copy; the removal, sent once the lower
// count is answered, names this one before that. Where it comes too late the server
// refills both, one after the other, and the leader's is the only whole copy meanwhile.
// Raised again only once the old copy is gone, or the server would keep it.
func (m *mender) refill(ctx context.Context, stream string) (*aside, error) {
	w := m.w
	a, err := setAside(w.storeDir, stream, time.Now())
	if err != nil {
		return nil, err
	}
	// Judged by two new looks: setting many blocks aside can take minutes.
	why, others := "", map[string]streamCopy(nil)
	for range 2 {
		others = w.others(ctx, stream)
		own, _ := w.ownCopies()
		m.ends.next()
		_, why = m.spareNow(stream, own, time.Now())
	}
	if why != "" || ctx.Err() != nil {
		return nil, errors.Join(errors.New(cmp.Or(why, "this node is stopping")), a.remove())
	}
	// Whatever becomes of it from here, the count is put back.
	defer func() {
		late, cancel := context.WithTimeout(context.WithoutCancel(ctx), answerWait)
		defer cancel()
		if raiseErr := w.raise(late, stream); raiseErr != nil {
			logging.Get("shortcopy").Warn("stream_copies_still_lowered", "stream", stream, "error", raiseErr,
				"detail", "the stream keeps one copy fewer than it should; its leader puts the count back")
		}
	}()
	if err := w.lower(ctx, stream); err != nil {
		return nil, fmt.Errorf("shortcopy: lower stream %s to one copy fewer: %w", stream, err)
	}
	if err := w.leave(ctx, stream); err != nil {
		return nil, err
	}
	if also := letGo(others, w.others(ctx, stream)); len(also) > 0 {
		logging.Get("shortcopy").Warn("stream_copies_let_go", "stream", stream, "members", also,
			"detail", "the stream's group let these members' whole copies go too. They are filled again from the leader's, the only whole one until then")
		return a, nil
	}
	for at := time.Now(); !w.gone(stream); {
		if time.Since(at) > letGoWait || ctx.Err() != nil {
			return nil, fmt.Errorf("shortcopy: stream %s's group let this member go, and its server still keeps the copy", stream)
		}
		time.Sleep(5 * time.Millisecond)
	}
	return a, nil
}

// lower takes one off the stream's replica count, and marks the stream with the
// count it goes back to.
func (w *Watch) lower(ctx context.Context, stream string) error {
	cfg, err := w.config(ctx, stream)
	if err != nil {
		return err
	}
	if _, already := cfg.Metadata[jsprovision.RefillCopies]; already || cfg.Replicas < 2 {
		return errors.New("another member of the group is taking its copy anew")
	}
	cfg.Metadata = maps.Clone(cfg.Metadata)
	if cfg.Metadata == nil {
		cfg.Metadata = map[string]string{}
	}
	cfg.Metadata[jsprovision.RefillCopies] = fmt.Sprint(cfg.Replicas)
	cfg.Replicas--
	return w.update(ctx, cfg)
}

// raise puts a lowered stream's replica count back, from its configuration as it is
// now: what somebody else changed meanwhile stays.
func (w *Watch) raise(ctx context.Context, stream string) error {
	cfg, err := w.config(ctx, stream)
	if err != nil {
		return err
	}
	if _, lowered := cfg.Metadata[jsprovision.RefillCopies]; !lowered {
		return nil
	}
	cfg.Replicas = jsprovision.Copies(cfg.Replicas, cfg.Metadata)
	cfg.Metadata = maps.Clone(cfg.Metadata)
	delete(cfg.Metadata, jsprovision.RefillCopies)
	return w.update(ctx, cfg)
}

func (w *Watch) config(ctx context.Context, stream string) (jetstream.StreamConfig, error) {
	s, err := jsprovision.Read(ctx, func(ctx context.Context) (jetstream.Stream, error) { return w.streams.Stream(ctx, stream) }, nil)
	if err != nil {
		return jetstream.StreamConfig{}, err
	}
	return s.CachedInfo().Config, nil
}

func (w *Watch) update(ctx context.Context, cfg jetstream.StreamConfig) error {
	return jsprovision.Clustered(true).Timing().Write(ctx, func(ctx context.Context) error {
		_, err := w.streams.UpdateStream(ctx, cfg)
		return err
	}, nil)
}

// leave has the stream's group remove this member. Not being in it any more is what
// was asked for.
func (w *Watch) leave(ctx context.Context, stream string) error {
	body, err := json.Marshal(server.JSApiStreamRemovePeerRequest{Peer: w.ns.Name()})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, answerWait)
	defer cancel()
	reply, err := w.engine.RequestMsgWithContext(ctx, &nats.Msg{
		Subject: fmt.Sprintf(server.JSApiStreamRemovePeerT, stream), Data: body})
	if err != nil {
		return fmt.Errorf("shortcopy: leave the group of stream %s: %w", stream, err)
	}
	var resp server.JSApiStreamRemovePeerResponse
	if err := json.Unmarshal(reply.Data, &resp); err != nil {
		return fmt.Errorf("shortcopy: leave the group of stream %s: %w", stream, err)
	}
	if resp.Error != nil && resp.Error.ErrCode != uint16(server.JSClusterPeerNotMemberErr) {
		return fmt.Errorf("shortcopy: leave the group of stream %s: %w", stream, resp.Error)
	}
	return nil
}

// gone is whether this member's server keeps nothing of stream any more.
func (w *Watch) gone(stream string) bool {
	opts := server.JSzOptions{Account: server.DEFAULT_GLOBAL_ACCOUNT, Accounts: true, Streams: true}
	info, err := w.ns.Jsz(&opts)
	if err != nil {
		return false
	}
	for _, account := range info.AccountDetails {
		for _, s := range account.Streams {
			if s.Name == stream {
				return false
			}
		}
	}
	_, err = os.Stat(filepath.Join(streamDir(w.storeDir, stream), blocksDir))
	return errors.Is(err, fs.ErrNotExist)
}

// raiseLeft puts the count of a stream led here back where the member that lowered
// it did not.
func (m *mender) raiseLeft(ctx context.Context, own map[string]streamCopy, now time.Time) {
	maps.DeleteFunc(m.lowered, func(stream string, _ time.Time) bool { return !own[stream].leads || !own[stream].lowered })
	for stream, c := range own {
		if !c.leads || !c.lowered {
			continue
		}
		since, seen := m.lowered[stream]
		if !seen {
			m.lowered[stream] = now
			continue
		}
		if now.Sub(since) < raiseAfter {
			continue
		}
		log := logging.Get("shortcopy").With("stream", stream)
		if err := m.w.raise(ctx, stream); err != nil {
			log.Warn("stream_copies_still_lowered", "error", err, "detail", "the stream keeps one copy fewer than it should; tried again in a few seconds")
			continue
		}
		log.Warn("stream_copies_raised", "detail", "a member that took its copy of this stream anew stopped halfway, and left the stream one copy short")
	}
}

// keep judges every copy set aside by one look at its stream's group, removes the
// ones kept long enough, and answers the rest by stream.
func (m *mender) keep(ctx context.Context, own map[string]streamCopy, now time.Time) map[string]*aside {
	log := logging.Get("shortcopy")
	all, err := setAsideIn(m.w.storeDir, func(stream string) bool { return own[stream].lowered })
	if err != nil {
		log.Warn("stream_blocks_unread", "error", err, "detail", "what is set aside on this member can't be read or cleaned up; tried again in a few seconds")
	}
	out := map[string]*aside{}
	for _, a := range all {
		out[a.Stream] = a
		state := m.groupOf(ctx, a.Stream, own, now)
		switch since, seen := m.short[a.Stream]; {
		case state != groupShort:
			if state == groupWhole {
				delete(m.short, a.Stream)
			}
		case !seen:
			m.short[a.Stream], state = now, groupUnknown
		case now.Sub(since) < lookEvery:
			state = groupUnknown // Whole copies differ for a moment too.
		}
		was := a.Whole
		if a.look(state, now) {
			if err := a.remove(); err != nil {
				log.Warn("stream_blocks_unread", "error", err)
				continue
			}
			delete(out, a.Stream)
			log.Info("stream_blocks_removed", "stream", a.Stream, "dir", a.dir, "bytes", a.Bytes,
				"detail", "every copy of the stream has been whole for three days, so the blocks this member set aside are gone")
			continue
		}
		if !a.Whole.Equal(was) || a.Seen.Sub(a.noted) >= noteEvery {
			if err := a.note(); err != nil {
				log.Warn("stream_blocks_unread", "stream", a.Stream, "error", err)
			}
		}
	}
	m.keeping = len(out) > 0
	if m.keeping && now.Sub(m.warned) >= awayFor {
		if free, err := machine.FreeBytes(m.w.storeDir); err == nil && free < roomLeft {
			m.warned = now
			log.Warn("stream_blocks_hold_space", "dir", filepath.Join(m.w.storeDir, AsideDir), "streams", len(out), "free_bytes", free,
				"detail", "the volume is nearly full, and blocks set aside take some of it. They stay until every copy has been whole for three days; whether to delete them sooner is yours to decide")
		}
	}
	return out
}

// deleted is whether the stream is gone from the whole cluster, for good: its old
// blocks then go as a whole stream's do. Asked only where the members answered and
// none of them holds it.
func (w *Watch) deleted(ctx context.Context, stream string, own map[string]streamCopy, now time.Time) bool {
	w.mu.Lock()
	heard := slices.ContainsFunc(slices.Collect(maps.Values(w.record.said)), func(r report) bool { return now.Sub(r.at) <= freshFor })
	held := len(w.record.copiesOf(stream, own, now)) > 0
	w.mu.Unlock()
	if held || !heard {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, answerWait)
	defer cancel()
	_, err := w.config(ctx, stream)
	return errors.Is(err, jetstream.ErrStreamNotFound)
}
