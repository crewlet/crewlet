package shortcopy

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/words"
)

const (
	// freshFor is how old a report may be to act on: the answers to one ask of
	// everyone, at the ticks right after it.
	freshFor = 2 * relookEvery

	// answerWait bounds one request to the group's leader. Once the watch is closed it
	// bounds what is left of a refill, and then the count's way back.
	answerWait = 5 * time.Second

	// askWait bounds each request for the removal while the count is lowered: one that
	// met the metadata group without a leader is never answered, and an election takes
	// a few seconds.
	askWait = time.Second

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

	// settledFor is how long every other member of the group has to have been up
	// before a copy is taken anew. The guide has an operator wait as long before the
	// next restart, and until no alarm stands (docs/guides/deployment.md, A member
	// whose copy is short): one who only goes too fast never meets a refill.
	settledFor = 2 * time.Minute

	// lastLookWithin bounds the wait for the last looks at a mailbox's copies before this member's goes: one that goes on when
	// they are asked for, one of their own, and once more where that couldn't tell. Past it nothing goes, and it is tried again.
	lastLookWithin = 3*closeFor + relookEvery

	// inARow is how soon after the last one a start after a crash counts as in a row with it, from start to start: whoever
	// is refused for such a node is offered a way past it. TWICE THE FIVE MINUTES that what starts a node again waits at
	// most between two tries (internal/engineparent, and Kubernetes), so one that crashes within five each time counts on. BY
	// LESS, two that crash every few minutes out of step would each be on a first one for hours.
	inARow = 10 * time.Minute

	// unledFor is how long a stream has nobody that leads it, with every member there,
	// before that is said. An election takes 9 s at most, nats-server's longest timeout,
	// and one that nobody wins is followed by the next.
	unledFor = 30 * time.Second

	// leaveEvery is how soon the group is asked again to remove this member: well
	// within the 50 ms after which the leader picks one itself.
	leaveEvery = time.Millisecond
)

// groupState is what one look says of all copies of a stream.
type groupState int

const (
	// groupUnknown is a member that didn't answer, or counts that decide nothing.
	groupUnknown groupState = iota
	groupWhole
	groupShort
)

// mender is what only the mending goroutine holds.
type mender struct {
	w *Watch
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

func (e ends) note(stream string, copies map[peerID]streamCopy) {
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

// ahead is whether any copy of stream went further than c at the look before.
func (e ends) ahead(c streamCopy, stream string) bool {
	return c.last < e.before[stream]
}

// Refill lets this member take a copy that stays short anew, and lets it finish
// what another member began, until [Watch.Close]. It changes streams' replica
// counts, so it is for a node that runs publishers: none does while a capacity
// operation is open, which changes streams too. settled is how long the others have to have
// been up, zero for [settledFor]. A nil watch has nothing to refill, and streams kept in
// memory have no blocks to lose.
func (w *Watch) Refill(ctx context.Context, settled time.Duration) {
	if w == nil || w.storeDir == "" {
		return
	}
	w.refill.Do(func() {
		if settled > 0 {
			w.mu.Lock()
			w.record.settled = settled
			w.mu.Unlock()
		}
		running, stop := context.WithCancel(context.WithoutCancel(ctx))
		w.stopMending = stop
		w.mending.Go(func() {
			m := newMender(w)
			w.judging.Lock()
			w.mends = true // What a member that refills nothing judges, [Watch.tidy] does.
			w.judging.Unlock()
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
	now = m.hears(ctx, len(m.w.Short()) > 0, now)
	own, err := m.w.ownCopies()
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		m.halts(nil, now) // What the others say of a stream still holds.
		return
	}
	m.ends.next()
	m.raiseLeft(ctx, own, now)
	kept, err := m.keep(ctx, own, now)
	m.halts(own, now)
	m.takeNext(ctx, own, kept, err, now)
}

// hears asks everyone where it is time to ([mender.asks]), and answers what time it is then.
func (m *mender) hears(ctx context.Context, short bool, now time.Time) time.Time {
	if !m.asks(short, now) {
		return now
	}
	asked := m.w.hear(ctx)
	m.w.mu.Lock()
	m.w.record.asked = asked
	m.w.mu.Unlock()
	m.heard = time.Now()
	return m.heard
}

// tidies judges what is set aside on a member that refills nothing, as one does for as long as a
// maintenance mode lasts: a copy that was on its way when it started gets whole all the same,
// and nothing else ends its alarm.
func (m *mender) tidies(ctx context.Context, now time.Time) {
	m.w.judging.Lock()
	defer m.w.judging.Unlock()
	if m.w.mends || m.w.storeDir == "" {
		return
	}
	now = m.hears(ctx, m.filling() != "", now)
	own, err := m.w.ownCopies()
	if err != nil || ctx.Err() != nil {
		return
	}
	m.ends.next()
	_, _ = m.keep(ctx, own, now) // It logs what it can't read, and tries again.
}

// halts notes which of the short streams take no writes now, and without whom.
func (m *mender) halts(own map[string]streamCopy, now time.Time) {
	m.w.mu.Lock()
	defer m.w.mu.Unlock()
	r := m.w.record
	clear(r.halted)
	unled := map[string]time.Time{}
	for stream := range r.lacking() {
		without, halted := r.haltedBy(stream, own, now)
		if !halted {
			continue
		}
		if len(without.away) == 0 {
			// Counted from when all are there: one that is just back is being elected with.
			since, seen := r.unled[stream]
			if !seen {
				since = now
			}
			if unled[stream] = since; now.Sub(since) < unledFor {
				continue
			}
		}
		r.halted[stream] = without
	}
	r.unled = unled
}

// haltedBy is whether nobody leads stream, and which members of its group it does without.
// A leader that a copy names is believed unless that member says otherwise: one whose raft
// log closed goes on naming the leader it had last. Where nobody answers, it may be this
// member that is cut off, and the others may write.
func (r *record) haltedBy(stream string, own map[string]streamCopy, now time.Time) (without lacks, halted bool) {
	copies := r.copiesOf(stream, own, now)
	var members []peerID
	for member, c := range copies {
		if c.leader != "" && (copies[c.leader].leads || c.leader != r.self && r.away(c.leader, now)) {
			return lacks{}, false
		}
		halted = halted || member != r.self
		members = append(members, c.members...)
	}
	slices.Sort(members)
	for _, member := range slices.Compact(members) {
		switch {
		case member == r.self:
		case r.away(member, now):
			without.away = append(without.away, member)
		case r.said[member].off:
			without.off, halted = append(without.off, member), true
		case copies[member].writes == writingStopped:
			without.stopped = append(without.stopped, member)
		}
	}
	if !halted {
		return lacks{}, false
	}
	return without, true
}

// takeNext takes one short copy anew, unless another is still being filled, and
// notes of every other why it isn't. unread is why kept may lack what was set aside,
// and with it that a copy was taken anew already.
func (m *mender) takeNext(ctx context.Context, own map[string]streamCopy, kept map[string][]*aside, unread error, now time.Time) {
	filling := m.filling()
	for _, s := range m.w.Short() {
		if s.Stream == filling {
			continue
		}
		var held string
		switch {
		case filling != "":
			held = "stream " + filling + " is refilled first"
		case unread != nil:
			held = "what this member set aside before can't be read or cleaned up: " + unread.Error()
		default:
			held = m.takeAnew(ctx, s, own, kept[s.Stream], now)
		}
		if held == "" {
			filling = s.Stream
			continue
		}
		m.w.mu.Lock()
		m.w.record.held[s.Stream] = held
		m.w.mu.Unlock()
	}
}

// filling is a stream whose new copy hasn't been seen whole, or none.
func (m *mender) filling() string {
	m.w.mu.Lock()
	defer m.w.mu.Unlock()
	streams := slices.Sorted(maps.Keys(m.w.record.filling))
	if len(streams) == 0 {
		return ""
	}
	return streams[0]
}

// asks is whether to judge by new answers: always while a copy is short or filling, and
// once a minute for what is set aside. The answers to the watch's own question can be as
// old as the ends they are held against, and a stream in use would seldom look whole.
func (m *mender) asks(short bool, now time.Time) bool {
	return short || m.keeping && now.Sub(m.heard) >= lookEvery
}

// hear asks every member for its counts and waits for the answers ([record.awaits]), those
// of also among them, for one that gives none no longer than hearWait. It answers when it
// asked.
func (w *Watch) hear(ctx context.Context, also ...peerID) (asked time.Time) {
	own, _ := w.ownCopies()
	asked = time.Now()
	w.askEveryone()
	for time.Since(asked) < hearWait {
		select {
		case <-ctx.Done():
			return asked
		case <-time.After(askSpacing):
		}
		w.mu.Lock()
		waiting := w.record.awaits(own, also, asked)
		w.mu.Unlock()
		if !waiting {
			return asked
		}
	}
	return asked
}

// awaits is whether a member has yet to answer what was asked at asked: one that answered
// before, is in the group of a stream held here, or is one of also. A member that has just
// started has heard nobody, and would take the others for silent at once.
func (r *record) awaits(own map[string]streamCopy, also []peerID, asked time.Time) bool {
	late := func(member peerID) bool { return member != r.self && r.said[member].at.Before(asked) }
	return slices.ContainsFunc(slices.Collect(maps.Keys(r.said)), late) || slices.ContainsFunc(also, late) ||
		slices.ContainsFunc(slices.Collect(maps.Values(own)), func(c streamCopy) bool { return slices.ContainsFunc(c.members, late) })
}

// others is the other members' copies of stream, asked for now, by member. One that
// doesn't answer in time isn't among them, nor one that has its streams off, and one that
// holds none has the zero copy.
func (w *Watch) others(ctx context.Context, stream string) map[peerID]streamCopy {
	asked := w.hear(ctx)
	out := map[peerID]streamCopy{}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.record.asked = asked
	for member, said := range w.record.said {
		if !said.at.Before(asked) && !said.off {
			c := said.copies[stream]
			c.server = said.server
			out[member] = c
		}
	}
	return out
}

// letGo is the members whose copy the group dropped between two reports, before
// and after: a copy never goes back, so one that is gone, or ends earlier, is a new one.
// A server that started in between may not have opened its copy yet, which says nothing.
func letGo(before, after map[peerID]streamCopy) (members []peerID) {
	for member, was := range before {
		if is, answered := after[member]; answered && is.server == was.server && is.last < was.last {
			members = append(members, member)
		}
	}
	slices.Sort(members)
	return members
}

// errSwitchedOff is a member that shows no copy of its own until it is started again.
var errSwitchedOff = errors.New("its server has switched its streams off")

// ownCopies is this member's copies as its server counts them now, each written unless it is
// known not to be. A server that has switched its streams off counts none, and what they
// lacked they still lack.
func (w *Watch) ownCopies() (map[string]streamCopy, error) {
	opts := asked
	info, err := w.ns.Jsz(&opts)
	if err == nil && info.Disabled {
		err = errSwitchedOff
	}
	if err != nil {
		return nil, fmt.Errorf("shortcopy: read this member's copies: %w", err)
	}
	own, told := copiesIn(info, w.ns.Name())
	stops, _ := w.stopped() // What was known stands where this look can't tell.
	word := health{server: info.ID, told: true}
	if word.stopped, word.list = stoppedOf(stops); word.list {
		word.told, word.runs = false, w.runsHere(own)
	}
	word.mark(own)
	w.mu.Lock()
	defer w.mu.Unlock()
	maps.Copy(w.record.names, told)
	return own, nil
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
func (r *record) copiesOf(stream string, own map[string]streamCopy, now time.Time) map[peerID]streamCopy {
	out := map[peerID]streamCopy{}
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

// against is c, a copy of stream, judged against other: this member's own by what it held before
// everybody was asked too ([compare]). By the later counts alone a copy that lacks a few messages
// waits for minutes to be made anew while its stream is written, and a new one can pass for whole.
func (r *record) against(stream string, c, other streamCopy) verdict {
	before := c
	if c.member == r.self {
		before = r.before[stream]
	}
	return compare(c, before, other)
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
		theirs, its := r.against(stream, c, leader), r.against(stream, leader, c)
		switch {
		case !theirs.compared || !its.compared:
			return groupUnknown // One that is no longer written among them.
		case theirs.missing > 0 || its.missing > 0:
			state = groupShort
		case theirs.unsure || !ends.reachedBy(c, stream):
			return groupUnknown
		}
	}
	return state
}

// refilled judges the copy of stream made in the place of the one that a held the blocks
// of: this member's own, or where the cluster had a member to spare the one that got it,
// which wasn't in the group then.
func (r *record) refilled(a *aside, own map[string]streamCopy, ends ends, now time.Time) groupState {
	if _, held := own[a.Stream]; held {
		return r.filled(a.Stream, r.self, own, ends, now)
	}
	leader, _ := leading(r.copiesOf(a.Stream, own, now))
	state := groupUnknown
	for _, member := range leader.members {
		if _, was := a.Members[member]; was {
			continue
		}
		if state = r.filled(a.Stream, member, own, ends, now); state != groupWhole {
			break
		}
	}
	return state
}

// filled judges member's new copy of stream: whole once it goes as far as the log did and
// lacks nothing that a member which answers holds. What another one lacks is that one's to
// refill.
func (r *record) filled(stream string, member peerID, own map[string]streamCopy, ends ends, now time.Time) groupState {
	copies := r.copiesOf(stream, own, now)
	made := copies[member]
	ends.note(stream, copies)
	if _, led := leading(copies); !led || made.lowered || made.moving || len(made.members) != made.copies || !ends.reachedBy(made, stream) {
		return groupUnknown
	}
	state := groupUnknown
	for other, c := range copies {
		if other == member {
			continue
		}
		v := r.against(stream, made, c)
		if v.missing > 0 {
			return groupShort
		}
		if v.compared && !v.unsure {
			state = groupWhole
		}
	}
	return state
}

// leading is the copy that leads. One that stands still leads nothing, whatever its server says.
func leading(copies map[peerID]streamCopy) (streamCopy, bool) {
	for _, member := range slices.Sorted(maps.Keys(copies)) {
		if copies[member].leads && copies[member].writes != writingStopped {
			return copies[member], true
		}
	}
	return streamCopy{}, false
}

// spare judges whether the group can do without this member's copy of stream for as
// long as it takes to make it anew, and answers why not. Every other member has to
// be up, whole and at the log's end: the two of three that stay are all there is
// meanwhile, and confirm each write between them. So each has to have answered the last
// question: what one said before it stopped still looks whole. An answer that waits for a
// person says what to do about which member, the one thing that is to be done to any other
// meanwhile. OF A MAILBOX THE CLOSER LOOKS SAY WHO IS SHORT AND WHO IS WHOLE ([record.spareMail]): single ones call one
// whole copy in five short, and broke off three tries of four (measured).
func (r *record) spare(stream string, own map[string]streamCopy, ends ends, now time.Time) (leader streamCopy, why string) {
	mine, copies := own[stream], r.copiesOf(stream, own, now)
	ends.note(stream, copies)
	if mine.copies < 2 || mine.lowered || mine.moving || len(mine.members) != mine.copies {
		return leader, "a member is leaving or joining the stream's group"
	}
	passing := ""
	for _, member := range mine.members {
		if member == r.self {
			continue
		}
		held, passes := r.holdsUp(stream, member, mine, copies[member], ends, now)
		if held != "" && !passes {
			return leader, held
		}
		passing = cmp.Or(passing, held)
	}
	if passing != "" {
		return leader, passing
	}
	if _, looked := ends.before[stream]; !looked {
		return leader, "the copies are compared once more first"
	}
	leader, ok := leading(copies)
	if mine.dropsOnAcks && ok && leader.member != r.self {
		if short, why := r.spareMail(stream, mine, leader, now); why != "" {
			return leader, why
		} else if len(short) > 1 {
			return leader, r.restartFirst(stream, short, copies)
		}
		return leader, r.refused(now)
	}
	if !ok || r.against(stream, mine, leader).missing == 0 {
		return leader, "no member that holds more leads the stream"
	}
	short := []peerID{r.self}
	for _, member := range mine.members {
		c := copies[member]
		if member == r.self || member == leader.member {
			continue
		}
		if judge(leader, c).missing > 0 {
			return leader, r.names.member(member) + " holds messages the leader doesn't"
		}
		if judge(c, leader).missing > 0 {
			short = append(short, member)
			continue
		}
		if ends.ahead(c, stream) {
			return leader, r.names.member(member) + " is still catching up"
		}
	}
	if len(short) > 1 {
		return leader, r.restartFirst(stream, short, copies)
	}
	return leader, r.refused(now)
}

// spareMail is who holds a short copy of a mailbox, this member among them, by the closer looks at every copy beside leader's,
// and at that beside every other. BOTH WAYS, for a refill fills this copy from the leader's and leaves the two that stay with
// nothing but each other: one that isn't proven yet, or holds what the leader lacks, holds it up, and why says so.
func (r *record) spareMail(stream string, mine, leader streamCopy, now time.Time) (short []peerID, why string) {
	switch own := (versus{pair{stream, r.self}, leader.member}); {
	case r.rows[own].stands():
	case r.shortHere(stream):
		return nil, "no member that holds more leads the stream"
	default:
		return nil, "the copies are compared more closely first" + r.unclear(own, now)
	}
	short = []peerID{r.self}
	open := ""
	for _, member := range mine.members {
		if member == r.self || member == leader.member {
			continue
		}
		its, theirs := versus{pair{stream, member}, leader.member}, versus{pair{stream, leader.member}, member}
		switch {
		case r.rows[theirs].stands():
			return nil, r.names.member(member) + " holds messages the leader doesn't"
		case r.proofs[theirs].stands() && r.rows[its].stands():
			short = append(short, member)
		case !r.proofs[its].stands():
			open = cmp.Or(open, r.names.member(member)+"'s copy is compared with the leader's first"+r.unclear(its, now))
		case !r.proofs[theirs].stands():
			open = cmp.Or(open, "the leader's copy is compared with that of "+r.names.of(member)+" first"+r.unclear(theirs, now))
		}
	}
	return short, open
}

// restartFirst is which of short, the members with short copies, a person is to restart.
func (r *record) restartFirst(stream string, short []peerID, copies map[peerID]streamCopy) string {
	names := make([]string, len(short))
	slices.SortFunc(short, func(a, b peerID) int { return cmp.Compare(r.names.of(a), r.names.of(b)) })
	for i, member := range short {
		names[i] = r.names.of(member)
	}
	return "members " + words.And(names) + " have short copies: restart member " + r.names.of(r.poorest(stream, short, copies)) +
		", which is then filled at its start, and no other until its copy is whole"
}

// refused is why the cluster would refuse to change who holds a copy, or nothing. ONE THAT NO LONGER WRITES ITS LIST OF
// STREAMS, in the stream's group or not, refuses every change of a group at once, and whoever asks sees that alone. It can't be
// restarted first where it holds what this copy lacks: that would leave the stream to a short one ([Others.Fuller]).
func (r *record) refused(now time.Time) string {
	refusing := r.refusing(now)
	if len(refusing) == 0 {
		return ""
	}
	return r.names.member(refusing[0]) + "'s broker no longer writes its list of streams, so the cluster can't change who holds a copy: " +
		"restart this member, which is then filled at its start"
}

// poorest is which of the members with short copies is restarted first. Each of them names the
// same one, and THE ONE THAT THE OTHERS CAN DO WITHOUT: whoever stops a member asks first
// whether another copy lacks what that one holds ([Watch.OthersLack]). So one that lacks what
// another short one holds goes before it, and only where none does the first by name.
func (r *record) poorest(stream string, short []peerID, copies map[peerID]streamCopy) peerID {
	for _, member := range short {
		if !slices.ContainsFunc(short, func(other peerID) bool { return r.against(stream, copies[other], copies[member]).missing > 0 }) {
			return member
		}
	}
	return short[0]
}

// holdsUp is why member, whose copy is c, can't be left alone with the others, and whether
// that passes by itself. What waits for a person is said first ([record.spare]): a member
// that is just back must not hide that another one is stopped.
func (r *record) holdsUp(stream string, member peerID, mine, c streamCopy, ends ends, now time.Time) (why string, passes bool) {
	said, itself := r.said[member], r.names.member(member)
	stood := said.stood[stream]
	start, restart := again(r.copyFirst(stream, member, now))
	switch {
	case r.away(member, now):
		return itself + " is stopped or can't be reached: " + start, false
	case said.off:
		return itself + "'s broker switched its streams off: " + restart, false
	case said.at.Before(r.asked):
		return fmt.Sprintf("%s gave no answer within %s, and is asked again", itself, hearWait), true
	case now.Sub(said.since) < r.settled:
		return itself + " has been up for less than two minutes", true
	case c.group != mine.group:
		return itself + " doesn't show its copy yet", true
	case c.writes == writingStopped:
		return itself + "'s broker" + notWritten + restart, false
	case c.writes == writingUntold:
		return itself + "'s broker can't say yet whether it writes its copy", true
	case ends.ahead(c, stream) && now.Sub(stood) >= lookEvery:
		return itself + "'s copy has stood still since " + stood.UTC().Format(time.RFC3339) + ": " + restart, false
	}
	return "", false
}

// takeAnew takes this member's copy of a stream anew: it leaves the stream's group
// with the copy it has and joins it with none, which the leader fills. Its old
// blocks are set aside first. It answers why it didn't; nothing means the copy is
// on its way.
func (m *mender) takeAnew(ctx context.Context, s Short, own map[string]streamCopy, kept []*aside, now time.Time) (held string) {
	if at, ok := m.tried[s.Stream]; ok && now.Sub(at) < againAfter {
		m.w.mu.Lock()
		defer m.w.mu.Unlock()
		return m.w.record.held[s.Stream]
	}
	if why := refusal(kept); why != "" {
		return why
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
	m.w.mu.Lock()
	k, from := m.w.record.noteOf(s, own), m.w.record.names.of(leader.member)
	m.w.mu.Unlock()
	log := logging.Get("shortcopy").With("stream", s.Stream, "missing", s.Missing, "from", from)
	gone := false
	a, err := setAside(m.w.storeDir, k, time.Now())
	if err == nil {
		// The alarm stands from here on, whatever becomes of either copy.
		m.w.fills(a)
		why, err = m.refill(ctx, a)
		// Somebody else may have had it let go meanwhile: these blocks are all that is left
		// then, and may be where the copy can't be looked at.
		used, unread := a.inUse(m.w.storeDir)
		gone = unread == nil && !used
		if why != "" && used {
			err = a.discard(m.w.storeDir)
		} else if why != "" {
			err = unread
		}
	}
	m.w.mu.Lock()
	defer m.w.mu.Unlock()
	if why != "" && !gone && err == nil {
		// Nothing was asked of the group, so it was no try.
		delete(m.w.record.filling, s.Stream)
		return why
	}
	if err != nil && !gone {
		delete(m.w.record.filling, s.Stream)
		m.tried[s.Stream] = now
		log.Warn("stream_copy_not_refilled", "error", err, "again_in", againAfter)
		return "the last try failed: " + err.Error()
	}
	// The copy went, whatever answer was lost or whoever had it let go: what was found of
	// it says nothing about the new one.
	m.w.record.drop(func(stream string) bool { return stream == s.Stream })
	delete(m.tried, s.Stream)
	if err != nil {
		log = log.With("error", err)
	}
	log.Warn("stream_copy_set_aside", "dir", a.dir, "bytes", a.Bytes, "removed_after", a.goes(now).UTC().Format(time.RFC3339),
		"detail", "this member's copy of the stream was short, and is made anew from the leader's. Its old blocks stay until every copy has been whole for three days in a row; if something turns out to be missing before that, copy the directory")
	return ""
}

// fills notes that a's stream is being refilled, for [Watch.Short].
func (w *Watch) fills(a *aside) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.record.filling[a.Stream] = a.short()
	delete(w.record.known, a.Stream)
}

// unwritten is why this member's broker couldn't fill a new copy: the volume that lost
// part of the old one failed a write too, of whatever stream, or it can't be told.
func (w *Watch) unwritten() string {
	stops, err := w.stopped()
	switch {
	case len(stops) > 0:
		return "this node's broker has stopped writing (stream_writes_stopped): restart this node once its volume is well"
	case err != nil:
		return "this node's broker can't say whether it still writes its streams"
	}
	return ""
}

// spareNow is whether this member can take the stream's copy anew now, for its own broker
// and the group ([record.spare]). One known to be short from the last run is compared for as
// long as any other first.
func (m *mender) spareNow(stream string, own map[string]streamCopy, now time.Time) (streamCopy, string) {
	if why := m.w.unwritten(); why != "" {
		return streamCopy{}, why
	}
	m.w.mu.Lock()
	defer m.w.mu.Unlock()
	leader, why := m.w.record.spare(stream, own, m.ends, now)
	if why == "" && !m.w.record.shortHere(stream) {
		why = "the copies are compared for a minute first"
	}
	return leader, why
}

// refill gives the copy a holds the blocks of away, where the others still can do without,
// and answers why they can't.
//
// A MEMBER THAT CAN'T WRITE ITS LOG ANY MORE MAY SHOW ONLY AFTERWARDS, on a stream nobody
// writes: this one's leaving is the next entry, and the stream halts ([record.haltedBy]).
// Nothing asks for an entry before. The one that would change nothing is a purge up to
// message 1, and the same request short of its fields empties the stream.
func (m *mender) refill(ctx context.Context, a *aside) (why string, err error) {
	w, stream := m.w, a.Stream
	if why = m.looksLast(ctx, stream); why != "" {
		return why, nil
	}
	// Judged by two new looks, since setting many blocks aside can take minutes, and each of
	// them has every other member's own answer ([record.spare]).
	var others map[peerID]streamCopy
	for range 2 {
		others = w.others(ctx, stream)
		own, unread := w.ownCopies()
		m.ends.next()
		_, why = m.spareNow(stream, own, time.Now())
		if unread != nil {
			why = "this node's own copy can't be read"
		}
		if ctx.Err() != nil {
			why = "this node is stopping" // The look was cut short, and what it says with it.
		}
		if why != "" {
			return why, nil
		}
	}
	if err := w.giveAway(ctx, a); err != nil {
		return "", err
	}
	if also := letGo(others, w.others(ctx, stream)); len(also) > 0 {
		w.mu.Lock()
		members := make([]string, len(also))
		for i, member := range also {
			members[i] = w.record.names.of(member)
		}
		w.mu.Unlock()
		logging.Get("shortcopy").Warn("stream_copies_let_go", "stream", stream, "members", members,
			"detail", "the stream's group let these members' whole copies go too. They are filled again from the leader's, the only whole one until then")
	}
	return "", nil
}

// looksLast has every copy of a mailbox looked at closely once more, from now on: the looks that found this member's short and the
// others' whole are older than the blocks set aside. IT WAITS FOR THOSE THAT CAN TELL, or until one proof is gone, and what
// they found [record.spare] says after it. This member's copy is in the group meanwhile, and serves.
func (m *mender) looksLast(ctx context.Context, stream string) (why string) {
	w, began := m.w, time.Now()
	w.mu.Lock()
	defer w.mu.Unlock()
	r := w.record
	leader, led := leading(r.copiesOf(stream, r.own, began))
	if !led || !r.own[stream].dropsOnAcks {
		return ""
	}
	r.lasts[stream] = lastLook{began, leader.member}
	defer delete(r.lasts, stream)
	for r.waitsLast(stream, leader) && time.Since(began) < lastLookWithin {
		looking := r.looking(time.Now())
		w.closely(time.Now())
		w.mu.Unlock()
		if !looking {
			w.asksCloser((*record).proving)
		}
		select {
		case <-ctx.Done():
		case <-time.After(closeEvery):
		}
		w.mu.Lock()
		if ctx.Err() != nil {
			return "this node is stopping"
		}
	}
	if r.waitsLast(stream, leader) {
		// WHAT WAS PROVEN BEFORE GOES WITH THAT, and is proven anew by looks that rest: standing, it would have this
		// tried again at once and for as long as nobody can tell, with every look asked for without a rest.
		maps.DeleteFunc(r.proofs, func(of versus, _ proof) bool { return of.member != r.self && r.asksLast(of) })
		return "the copies are compared more closely once more first"
	}
	return ""
}

// waitsLast is whether a look that the refill of stream needs isn't over, and none that is showed that it can't go on.
func (r *record) waitsLast(stream string, leader streamCopy) bool {
	waits := r.asksLast(versus{pair{stream, r.self}, leader.member})
	for _, member := range leader.members {
		if member == r.self || member == leader.member {
			continue
		}
		for _, of := range []versus{{pair{stream, member}, leader.member}, {pair{stream, leader.member}, member}} {
			if !r.proofs[of].stands() {
				return false
			}
			waits = waits || r.asksLast(of)
		}
	}
	return waits
}

// giveAway has the group let this member go with the copy a holds the blocks of, and
// take it in again with none.
//
// WHERE THE CLUSTER HAS A MEMBER TO SPARE, the server gives it the copy as soon as
// this one leaves, and no count changes. Without one it refuses (10075) while the
// stream asks for as many copies as there are members, so the count goes down by one.
//
// THE REMOVAL IS ASKED FOR FROM BEFORE THE COUNT IS LOWERED, again and again: 50 ms
// after it is, the leader picks who goes, and may pick a whole copy. Where the removal
// comes too late the server refills both, and the leader's is the only whole copy
// meanwhile. The count goes up only once the old copy is gone, or the server keeps it.
func (w *Watch) giveAway(ctx context.Context, a *aside) error {
	stream := a.Stream
	// A stop of this member waits for it, milliseconds as a rule: a server that stops
	// before it dropped the copy may leave its raft log behind ([outcomeCut]).
	ctx, done := outlast(ctx, answerWait)
	defer done()
	err := w.leave(ctx, stream, answerWait)
	if errors.Is(err, errNoneToSpare) {
		// Whatever becomes of it from here, the count is put back.
		defer func() {
			late, cancel := context.WithTimeout(context.WithoutCancel(ctx), answerWait)
			defer cancel()
			if raiseErr := w.raise(late, stream); raiseErr != nil {
				logging.Get("shortcopy").Warn("stream_copies_still_lowered", "stream", stream, "error", raiseErr,
					"detail", "the stream keeps one copy fewer than it should; its leader puts the count back")
			}
		}()
		err = w.leaveLowered(ctx, stream)
	}
	if err != nil {
		return err
	}
	for at := time.Now(); !a.left(w.storeDir); {
		if time.Since(at) > letGoWait || ctx.Err() != nil {
			return fmt.Errorf("shortcopy: stream %s's group let this member go, and its server still keeps the copy", stream)
		}
		time.Sleep(5 * time.Millisecond)
	}
	return nil
}

// outlast is a context that ends the given time after ctx.
func outlast(ctx context.Context, by time.Duration) (context.Context, func()) {
	longer, end := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(by, end) })
	return longer, func() {
		stop()
		end()
	}
}

// leaveLowered lowers the stream's count and has its group remove this member, which
// it asks for from before the count is lowered until it is done: an answer that doesn't
// come, as while the metadata group elects a leader, leaves the count lowered all the same.
func (w *Watch) leaveLowered(ctx context.Context, stream string) error {
	asking, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	left := make(chan error, 1)
	var asks sync.WaitGroup
	asks.Go(func() {
		err := w.leave(asking, stream, askWait)
		for (errors.Is(err, errNoneToSpare) || errors.Is(err, errUnanswered)) && asking.Err() == nil {
			time.Sleep(leaveEvery)
			err = w.leave(asking, stream, askWait)
		}
		left <- err
	})
	if err := w.lower(ctx, stream); err != nil {
		stop(nil)
		asks.Wait() // Nothing asks for it any more once the count is back.
		return fmt.Errorf("shortcopy: lower stream %s to one copy fewer: %w", stream, err)
	}
	late := time.AfterFunc(answerWait, func() { stop(errUnanswered) })
	defer late.Stop()
	return <-left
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

var (
	// errNoneToSpare is the server's refusal to remove a member it can't replace.
	errNoneToSpare = errors.New("no other member of the cluster can take the copy")
	errUnanswered  = errors.New("the cluster gave no answer")
)

// leave has the stream's group remove this member, and waits for the answer that long.
// Not being in it any more is what was asked for.
func (w *Watch) leave(ctx context.Context, stream string, wait time.Duration) error {
	body, err := json.Marshal(server.JSApiStreamRemovePeerRequest{Peer: w.ns.Name()})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	reply, err := w.engine.RequestMsgWithContext(ctx, &nats.Msg{
		Subject: fmt.Sprintf(server.JSApiStreamRemovePeerT, stream), Data: body})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(context.Cause(ctx), errUnanswered) {
			err = errUnanswered
		}
		return fmt.Errorf("shortcopy: leave the group of stream %s: %w", stream, err)
	}
	var resp server.JSApiStreamRemovePeerResponse
	if err := json.Unmarshal(reply.Data, &resp); err != nil {
		return fmt.Errorf("shortcopy: leave the group of stream %s: %w", stream, err)
	}
	switch {
	case resp.Error == nil, resp.Error.ErrCode == uint16(server.JSClusterPeerNotMemberErr):
		return nil
	case resp.Error.ErrCode == uint16(server.JSPeerRemapErr):
		return errNoneToSpare
	case resp.Error.ErrCode == uint16(server.JSClusterNotAvailErr):
		return fmt.Errorf("shortcopy: leave the group of stream %s: %w: %w", stream, errUnanswered, resp.Error)
	}
	return fmt.Errorf("shortcopy: leave the group of stream %s: %w", stream, resp.Error)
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
// ones kept long enough, and answers the rest by stream, with what couldn't be read. A
// stream whose new copy hasn't been seen whole counts as short until it is, a restart of
// this member included.
func (m *mender) keep(ctx context.Context, own map[string]streamCopy, now time.Time) (map[string][]*aside, error) {
	log := logging.Get("shortcopy")
	all, err := setAsideIn(m.w.storeDir, func(stream string) bool { return own[stream].lowered }, now)
	if err != nil {
		log.Warn("stream_blocks_unread", "error", err, "detail", "what is set aside on this member can't be read or cleaned up; tried again in a few seconds")
	}
	out, filling := map[string][]*aside{}, map[string]Short{}
	for _, a := range all {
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
		was, open := a.Whole, a.Outcome == outcomeOpen && !a.used
		if open {
			a.Outcome = m.outcome(a, state, own, now)
		}
		if a.Outcome == outcomeOpen && !a.used {
			filling[a.Stream] = a.short()
		}
		if a.look(state, now) {
			if removeErr := a.remove(); removeErr != nil {
				log.Warn("stream_blocks_unread", "error", removeErr)
				out[a.Stream] = append(out[a.Stream], a)
				continue
			}
			log.Info("stream_blocks_removed", "stream", a.Stream, "dir", a.dir, "bytes", a.Bytes,
				"detail", "every copy of the stream has been whole for three days, so the blocks this member set aside are gone")
			continue
		}
		out[a.Stream] = append(out[a.Stream], a)
		if !a.Whole.Equal(was) || a.Seen.Sub(a.noted) >= noteEvery || open && a.Outcome != outcomeOpen {
			if noteErr := a.note(); noteErr != nil {
				log.Warn("stream_blocks_unread", "stream", a.Stream, "error", noteErr)
			}
		}
	}
	m.w.mu.Lock()
	for stream, s := range m.w.record.filling {
		if _, read := out[stream]; err != nil && !read {
			filling[stream] = s // Not known is not whole.
		}
	}
	m.w.record.filling = filling
	m.w.record.keeps(out, err != nil, now)
	m.w.record.settle(own, now)
	m.w.mu.Unlock()
	m.w.remember()
	m.keeping = len(out) > 0
	if m.keeping && now.Sub(m.warned) >= awayFor {
		if free, freeErr := machine.FreeBytes(m.w.storeDir); freeErr == nil && free < roomLeft {
			m.warned = now
			log.Warn("stream_blocks_hold_space", "dir", filepath.Join(m.w.storeDir, AsideDir), "streams", len(out), "free_bytes", free,
				"detail", "the volume is nearly full, and blocks set aside take some of it. They stay until every copy has been whole for three days; whether to delete them sooner is yours to decide")
		}
	}
	return out, err
}

// settle drops what was known of copies that are being filled, and of ones that the
// leader's group no longer counts and this member no longer holds.
func (r *record) settle(own map[string]streamCopy, now time.Time) {
	maps.DeleteFunc(r.known, func(stream string, _ known) bool {
		if _, filling := r.filling[stream]; filling {
			return true
		}
		_, held := own[stream]
		leader, led := leading(r.copiesOf(stream, own, now))
		return !held && led && !slices.Contains(leader.members, r.self)
	})
}

// outcome is what became of the copy made in the place of a's, by one look. It is judged
// alone ([record.refilled]), so that another short copy, which may stay so, holds up neither
// this alarm nor the next refill. state is the group's, which a deleted stream's is whole
// by. A copy is short once it has been for a minute, as any is.
func (m *mender) outcome(a *aside, state groupState, own map[string]streamCopy, now time.Time) outcome {
	w := m.w
	w.mu.Lock()
	if _, held := own[a.Stream]; held || state != groupWhole {
		state = w.record.refilled(a, own, m.ends, now)
	}
	if _, known := w.record.filling[a.Stream]; !known {
		// It went after the try for it was given up: what was found is of the old one.
		w.record.drop(func(stream string) bool { return stream == a.Stream })
	}
	short := w.record.shortHere(a.Stream)
	w.mu.Unlock()
	log := logging.Get("shortcopy").With("stream", a.Stream, "took", now.Sub(a.At).Round(time.Second))
	switch {
	case state == groupWhole:
		log.Info("stream_copy_refilled")
		return outcomeWhole
	case short && a.onOldLog(w.storeDir):
		log.Warn("stream_copy_refilled_short", "dir", a.dir,
			"detail", "the copy this member made anew was made on the old one's raft log, so it is short like that one, whose blocks stay. It is tried again")
		return outcomeCut
	case short:
		log.Warn("stream_copy_refilled_short", "dir", a.dir,
			"detail", "the copy this member made anew is short like the one before it, whose blocks stay. It is tried once more")
		return outcomeShort
	}
	return outcomeOpen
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
