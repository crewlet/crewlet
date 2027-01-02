package shortcopy

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

const (
	// answersIn is how long a regular question to a member stands in the way of the next one to it. One that is lost, or put to a
	// server that is gone, holds up that member's alone, and until the tick after ([relookEvery]) at most.
	answersIn = relookEvery - time.Second

	// questionsKept is how many regular questions are remembered with what this member held before each, those that everybody answered
	// forgotten first: one election may ask one member fifty times while another's answer is on its way. A server that far behind gets
	// twelve a minute, so its answers count for a minute and a half. One to an older question decides nothing.
	questionsKept = 20
)

// asking is one regular question: this member's copies just before it was put, which are what its answers are held against, however
// late they come. AFTERWARDS IS TOO LATE: every letter read since is gone from them and still counted in the answer.
type asking struct {
	number uint64
	own    map[string]streamCopy
	// stood is up to where a server, by its id, had applied each group's log before it counted.
	stood map[string]map[string]uint64
	// due is who hasn't answered it yet, [everyServer] among them where that was asked: nobody knows how many that are.
	due map[peerID]bool
}

// waiting is a regular question that a member hasn't answered: which, since when, and whether something came up meanwhile that asks
// for one more.
type waiting struct {
	number uint64
	at     time.Time
	again  bool
}

// heardOf is a server that a member runs, and when it was last heard of.
type heardOf struct {
	id string
	at time.Time
}

// undecidedLook is when the latest look at a copy decided nothing ([verdict.asAsked]), and when a closer one was last begun for that.
type undecidedLook struct{ last, closer time.Time }

// isThere notes the server that member runs. One question to the server before it holds up none to this one.
func (r *record) isThere(member peerID, id string, now time.Time) {
	if member == r.self || id == "" {
		return
	}
	if r.servers[member].id != id {
		delete(r.waits, member)
	}
	r.servers[member] = heardOf{id, now}
}

// mayBeAsked is whom a regular question is put to now. ONE AT A TIME FOR EACH MEMBER: whatever comes up while its answer is on the way
// is one more question after it ([record.isDone]). Asked at every lead that is won, a busy server would answer later each time, and a
// member that never answers would hold up those that do if the question were one for all.
//
// EVERYBODY where a member of a group isn't known yet, no more often than one that doesn't answer is asked.
func (r *record) mayBeAsked(now time.Time) (whom []string) {
	maps.DeleteFunc(r.servers, func(_ peerID, s heardOf) bool { return now.Sub(s.at) > 2*lookEvery })
	unknown := len(r.groups) == 0
	for _, members := range r.groups {
		unknown = unknown || slices.ContainsFunc(members, func(m peerID) bool { return m != r.self && r.servers[m].id == "" })
	}
	if unknown && now.Sub(r.everyone) >= answersIn {
		r.everyone = now
		return []string{everyServer}
	}
	for member, s := range r.servers {
		if r.isFree(member, now) {
			whom = append(whom, s.id)
		}
	}
	slices.Sort(whom)
	return whom
}

// isFree is whether no answer of member's is waited for, so that it may be asked now. Else what asks for it is one more question after
// that answer.
func (r *record) isFree(member peerID, now time.Time) bool {
	q, asked := r.waits[member]
	if !asked || now.Sub(q.at) >= answersIn {
		return true
	}
	q.again = true
	r.waits[member] = q
	return false
}

// asksNow notes a regular question that is put to whom now, and own, this member's copies just before, and is its number.
func (r *record) asksNow(whom []string, own map[string]streamCopy, now time.Time) uint64 {
	r.numbered++
	r.notesUnfilled(own, now)
	due, everyone := map[peerID]bool{}, slices.Contains(whom, everyServer)
	if everyone {
		due[everyServer] = true
	}
	for member, s := range r.servers {
		if everyone || slices.Contains(whom, s.id) {
			r.waits[member], due[member] = waiting{number: r.numbered, at: now}, true
		}
	}
	if len(r.questions) >= questionsKept {
		answered := slices.IndexFunc(r.questions, func(q asking) bool { return len(q.due) == 0 })
		r.questions = slices.Delete(r.questions, max(0, answered), max(0, answered)+1)
	}
	r.questions = append(r.questions, asking{r.numbered, own, map[string]map[string]uint64{}, due})
	return r.numbered
}

// question is the one of that number; one that isn't kept any more is empty.
func (r *record) question(number uint64) asking {
	i := slices.IndexFunc(r.questions, func(q asking) bool { return q.number == number })
	if i < 0 {
		return asking{}
	}
	return r.questions[i]
}

// isDone ends the wait for member's answer to the question of that number, and is whether one more is due.
func (r *record) isDone(member peerID, number uint64) (again bool) {
	delete(r.question(number).due, member)
	q, asked := r.waits[member]
	if !asked || q.number != number {
		return false
	}
	delete(r.waits, member)
	return q.again
}

// overdue is whether a member is to be asked once more whose answer isn't waited for any longer.
func (r *record) overdue(now time.Time) bool {
	return slices.ContainsFunc(slices.Collect(maps.Values(r.waits)), func(q waiting) bool { return q.again && now.Sub(q.at) >= answersIn })
}

// numberIn is the number of the question that an answer to subject is for, 0 for none.
func (w *Watch) numberIn(subject string) uint64 {
	rest, _ := strings.CutPrefix(subject, w.answers+".")
	number, _, _ := strings.Cut(rest, ".")
	n, err := strconv.ParseUint(number, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// ask puts a regular question to whom: servers by their ids, or [everyServer].
//
// THE LOGS OF THE MAILBOXES BEFORE THE COUNTS, and this member's own after its counts ([verdict.asAsked]).
func (w *Watch) ask(whom ...string) {
	if len(whom) == 0 {
		return
	}
	own, err := w.ownCopies()
	groups := []string{}
	if err == nil {
		groups = w.endsIn(own)
	}
	w.mu.Lock()
	inbox := w.answers + "." + strconv.FormatUint(w.record.asksNow(whom, own, time.Now()), 10)
	clear(w.record.lagged)
	w.mu.Unlock()
	for _, id := range whom {
		w.unasked(w.asksOne(id, inbox, groups))
	}
}

// asksAgain asks member, which runs the server of that id, once more after an answer. NOT BESIDE A QUESTION THAT IS ON ITS WAY, as where
// the answer was a late one: each of the two would lead to the next, for as long as they leave something open.
func (w *Watch) asksAgain(member peerID, id string) {
	w.mu.Lock()
	free := w.record.isFree(member, time.Now())
	w.mu.Unlock()
	if free {
		w.ask(id)
	}
}

func (w *Watch) asksOne(whom, inbox string, groups []string) error {
	for _, group := range groups {
		if err := askLog(w.system, whom, inbox, standsSaid, group); err != nil {
			return err
		}
	}
	if err := askWrites(w.system, whom, inbox); err != nil {
		return err
	}
	return askCounts(w.system, whom, inbox+countsSaid)
}

// endsIn notes in own, which was just counted, the entry of its log past which nothing is in each mailbox's copy, and is their groups.
func (w *Watch) endsIn(own map[string]streamCopy) (groups []string) {
	for _, c := range own {
		if c.dropsOnAcks {
			groups = append(groups, c.group)
		}
	}
	slices.Sort(groups)
	logs := w.ownLogs(groups)
	for stream, c := range own {
		if log := logs[c.group]; c.dropsOnAcks && log.runs() {
			c.most = log.Committed
			own[stream] = c
		}
	}
	return groups
}

// stood takes a server's word on how far it had applied a mailbox's log before it counted.
func (w *Watch) stood(m *nats.Msg) {
	from, group, log, ok := logIn(m, standsSaid)
	if !ok || !log.runs() {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	q := w.record.question(w.numberIn(m.Subject))
	if q.stood == nil {
		return
	}
	if q.stood[from.ID] == nil {
		q.stood[from.ID] = map[string]uint64{}
	}
	q.stood[from.ID][group] = log.Applied
}

// fills fills in what else the server of that id said to q about copies, its answer.
func (q asking) fills(id string, copies map[string]streamCopy) {
	for stream, c := range copies {
		c.least = q.stood[id][c.group]
		copies[stream] = c
	}
}

// asAsked is v, what a look says of mine, this member's own copy, beside other. A LACK COUNTS ONLY WHERE before HAD IT TOO, the own
// copy as it was before the question: what was read since looks the same, and moved the leads of whole copies' consumers by the thousand.
//
// A MAILBOX'S BY ITS LOG, since one member drops a letter a moment before the other. Where other had applied all that was in before
// (least and most), every write and every drop in it was made there too, but for what each drops for its age, and other may hold what came
// since and no more, but for letters that no other copy holds, just after a crash.
// WHAT ELSE A LOOK SEES DECIDES NOTHING: letters dropped in between hide a lack as large, so a closer look follows ([record.wonders]).
func (v verdict) asAsked(mine, before, other streamCopy) verdict {
	if v.missing == 0 {
		return v
	}
	nothing := verdict{compared: true, open: true, undecided: true, unsure: v.unsure, hides: v.hides}
	if !mine.dropsOnAcks {
		return v.sinceAsked(mine, before, other, nothing)
	}
	if before.group != other.group || before.most == 0 || other.least < before.most || other.last < before.last ||
		other.msgs <= before.msgs+other.last-before.last+before.agedBeside(other) {
		return nothing
	}
	v.missing = other.msgs - before.msgs - (other.last - before.last) - before.agedBeside(other)
	return v
}

// sinceAsked is that of a stream that is no mailbox: v, or nothing where the lack may have come since the question. WHERE before CAN'T TELL,
// since other took in as many messages after it as seem missing, the later reading does, but for as many as mine got smaller by: a purge or
// an expiry in between looks the same. A bucket that is written all the time would else keep a short leader.
func (v verdict) sinceAsked(mine, before, other streamCopy, nothing verdict) verdict {
	b, smaller := judge(before, other), before.msgs-min(before.msgs, mine.msgs)
	switch {
	case !b.compared || b.missing > 0:
		return v
	case !b.open || v.missing <= smaller:
		return nothing
	}
	v.missing -= smaller
	return v
}

// wonders notes that a look at p's copy decided nothing, though this member's own seemed to lack something. THE NEXT ONE COMES AT THE NEXT
// TICK, and a closer one begins at once: it asks four times a second, and where both were counted behind one entry a single letter
// shows. ONCE A MINUTE, for whole copies in use look like this too ([record.restsFor]).
func (r *record) wonders(p pair, now time.Time) {
	is := r.undecided[p]
	if is.last = now; now.Sub(is.closer) >= r.restsFor(versus{pair{p.stream, r.self}, p.member}, now) {
		is.closer = now
		r.parts(p, r.self, now)
	}
	r.undecided[p] = is
}

// leavesNoted leaves a difference that a look at now could tell nothing of as it is: it neither lapses for that nor stands sooner.
func (r *record) leavesNoted(p pair, now time.Time) {
	if d, found := r.differs[p]; found {
		d.kept = now
		r.differs[p] = d
	}
}

// lacksCloser is whether a closer look finds that this member's own copy, mine and before the question before, lacks messages beside p's,
// other: its consumers go then as at a regular look, and the lead of its stream where hand says so. A MAILBOX'S LEAD goes once two
// askings showed the loss by the log ([streamCopy.trails], [record.loses]), to a copy in no doubt: whoever leads is whose state a member
// that starts takes on, so letters that only the others hold are gone after their next restart. Its consumers go then too, if no one
// asking told it of what was there before the question.
//
// HERE ANY STREAM GOES BY ITS LOG: other had applied what was in before, or both were counted behind one entry. Judged by the counts, as at
// a regular look, one that gets smaller all the time hides a small lack ([verdict.sinceAsked]), and forty askings call whole copies short.
func (r *record) lacksCloser(p pair, mine, before, other streamCopy, now time.Time) (hand []handOver, lacks bool) {
	if before.most == 0 || other.least < before.most {
		return nil, false
	}
	if !before.isStill(mine) {
		return nil, false // The answer would be held against a copy that is gone.
	}
	v, twice := judge(before, other), false
	switch {
	case mine.dropsOnAcks:
		of := versus{pair{p.stream, r.self}, p.member}
		before = r.ages(of, before, other)
		mine.keepsFor = before.keepsFor
		by := before.trails(other, mine)
		r.loses(of, by, now)
		v = compare(mine, before, other).asAsked(mine, before, other)
		if twice = by.least > 0 && r.fewer[of].again && r.doubtOf(p.stream, p.member) == doubtNone; twice && v.missing == 0 {
			v = verdict{compared: true, missing: by.least, unsure: v.unsure}
		}
	case mine.level(other):
		v = judge(mine, other)
	}
	if v.missing == 0 {
		return nil, false
	}
	delete(r.undecided, p)
	d := r.finds(p, v, mine, other, now)
	if mine.dropsOnAcks {
		if !twice {
			return nil, true
		}
		v.settles = false
	}
	return r.handsOver(p, v, d, mine, other, now), true
}
