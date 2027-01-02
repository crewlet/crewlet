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
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/machine"
)

const (
	// logsAsked asks a server, or everyone, about one of its raft groups: whether it runs it, and
	// how far its log goes. logSaid and the group's name end the subject of the answer, which
	// doesn't name a group that the server doesn't run.
	logsAsked = "$SYS.REQ.SERVER.%s.RAFTZ"
	logSaid   = ".group-"

	// askFor bounds the asking server's start and both questions. Three members of one
	// host answered within 0.1 s; past this the member starts with the copy it has, and its
	// alarm. The server's stop takes a second more at most, a dial's length, so a start
	// waits for five seconds in all.
	askFor = 4 * time.Second

	// lookFor bounds one look's wait for the answers. A member whose route comes up after
	// the question never hears it, so the question is put again soon.
	lookFor = 500 * time.Millisecond

	// lookAgain is the pause between two looks: one that is still catching up, or an
	// election, takes no longer than a few of them.
	lookAgain = 50 * time.Millisecond

	// logDir is the raft log of a copy emptied at a start, beside its blocks.
	logDir = "log"
)

// Join starts a server of this member's cluster that holds no stream, and answers a
// connection to its system account and what ends both.
type Join func(ctx context.Context) (system *nats.Conn, leave func(), err error)

// BeforeStart empties the copies known to be short, for a member called self whose server
// starts right after: the stream's leader then fills them (the package doc has the rule).
// Where a copy stays as it is, the alarm says why. It fails no start, and answers how the
// store's last run ended, which that server tells the others ([Begun]).
func BeforeStart(ctx context.Context, storeDir, self string, join Join) (last Ended) {
	log := logging.Get("shortcopy")
	unread := func(err error) {
		if err != nil {
			log.Warn("short_copies_unread", "error", err,
				"detail", "what this member knew of its short copies can't be read or cleaned up; they are found again within a minute of its start")
		}
	}
	copiesBlocks(storeDir, roomLeft) // What others need there, nobody knows yet.
	unread(removeState(storeDir, aloneFile))
	unread(finishHalves(storeDir))
	kept, err := setAsideIn(storeDir, nil, func(string) bool { return true }, time.Now())
	unread(err)
	short, err := readKnown(storeDir)
	unread(err)
	onTheirWay := false // One that the note still calls short.
	for _, a := range kept {
		_, known := short[a.Stream]
		switch {
		case a.used && !known:
			short[a.Stream] = a.known()
		case a.Outcome == outcomeOpen && !a.used:
			onTheirWay = onTheirWay || known
			delete(short, a.Stream) // On its way, and the leader goes on with it.
		}
	}
	stopped, err := readList(storeDir)
	unread(err)
	if last.Clean = endedCleanly(storeDir, stopped); stopped == nil {
		stopped = &stopList{}
	}
	if last.Clean {
		last.Run = stopped.Run
		which := func(is func(c stoppedCopy) bool) string {
			return strings.Join(slices.DeleteFunc(slices.Sorted(maps.Keys(stopped.Copies)), func(stream string) bool { return !is(stopped.Copies[stream]) }), " ")
		}
		last.Differed, last.Unmet = which(func(c stoppedCopy) bool { return c.Differs }), which(func(c stoppedCopy) bool { return c.Unmet })
	}
	then := map[string]rosterThen{}
	for stream, was := range stopped.Copies {
		then[stream] = rosterThen{Group: was.Group, Members: slices.Sorted(maps.Keys(was.Members)), Owed: was.Owed, Arrived: was.Arrived}
	}
	unread(writeState(storeDir, thenFile, then))
	for stream, was := range stopped.Copies {
		k, isKnown := short[stream]
		if was.lost {
			log.Warn("stream_files_missing", "stream", stream,
				"detail", "block files of this member's copy went missing while it was stopped, so look at the volume under stream.store_dir")
			if !isKnown {
				k = known{Stream: stream, Since: time.Now().UTC()}
			}
		} else if !isKnown {
			continue
		}
		k.Group, k.Created, k.Held, k.Members = was.Group, was.Created, &was.counts, was.Members // Newer than the last look's.
		short[stream] = k
	}
	unnoted := func(err error) {
		if err != nil {
			log.Warn("short_copies_unnoted", "error", err, "detail", "the alarm for this member's short copies is raised once they are found again")
		}
	}
	if len(short) > 0 || onTheirWay {
		// First of all, for a start that ends in the middle of this.
		unnoted(writeKnown(storeDir, short))
	}
	if len(short) == 0 {
		return last
	}
	left := fill(storeDir, idOf(self), short, kept, ask(ctx, idOf(self), short, join), time.Now())
	unnoted(writeKnown(storeDir, left))
	return last
}

// found is what asking the others said of one short copy.
type found struct {
	// may is whether it may be emptied, and gone whether the group let this member go. Why
	// is why neither.
	may, gone bool
	why       string
	// leader is the stream's leader's copy, from the server called from, and members its
	// group by all answers.
	leader  streamCopy
	from    string
	members roster
}

// fill empties what may be, the smallest first, and answers the copies that stay short,
// each with its reason.
func fill(storeDir string, self peerID, short map[string]known, kept []*aside, asked map[string]found, now time.Time) map[string]known {
	log := logging.Get("shortcopy")
	left := map[string]known{}
	bySize := slices.SortedFunc(maps.Keys(short), func(a, b string) int {
		return cmp.Or(cmp.Compare(asked[a].leader.bytes, asked[b].leader.bytes), strings.Compare(a, b))
	})
	needs := int64(roomLeft)
	for _, stream := range bySize {
		k, f := short[stream], asked[stream]
		olds := slices.DeleteFunc(slices.Clone(kept), func(a *aside) bool { return a.Stream != stream })
		if f.gone {
			k.Why = ""
			if err := letLogGo(storeDir, self, olds, f.leader); err != nil {
				log.Warn("stream_blocks_unread", "stream", stream, "error", err)
			}
			left[stream] = k
			continue
		}
		var a *aside
		if k.Why = f.why; f.may {
			k.Members = f.members
			a, k.Why = k.empty(storeDir, olds, f.leader, needs+int64(f.leader.bytes), now)
		}
		if a == nil {
			log.Warn("stream_copy_left_short", "stream", stream, "why", k.Why,
				"detail", "this member starts with a copy that lacks messages; it is looked at again while it runs")
			left[stream] = k
			continue
		}
		needs += int64(f.leader.bytes)
		log.Warn("stream_copy_set_aside", "stream", stream, "dir", a.dir, "bytes", a.Bytes, "from", f.from,
			"detail", "this member's copy of the stream was short, and starts empty, to be filled from the leader's. Its old blocks stay until every copy has been whole for three days in a row; if something turns out to be missing before that, copy the directory")
	}
	return left
}

// empty sets the copy aside, needs bytes being what the volume has to have free, and answers
// why it didn't.
func (k known) empty(storeDir string, olds []*aside, leader streamCopy, needs int64, now time.Time) (*aside, string) {
	begun := func(a *aside) bool { return a.used }
	if why := refusal(slices.DeleteFunc(slices.Clone(olds), begun), leader); why != "" {
		return nil, why
	}
	free, err := machine.FreeBytes(storeDir)
	if err != nil {
		return nil, "the volume's free space can't be read: " + err.Error()
	}
	if free < needs {
		return nil, fmt.Sprintf("the volume has %d MiB free, and a second copy beside the old one needs %d", free>>20, needs>>20)
	}
	for _, a := range olds {
		if begun(a) { // Second names of the very blocks that go aside now.
			err = errors.Join(err, a.discard(storeDir))
		}
	}
	a := k.aside(storeDir, now)
	if err == nil {
		err = a.moveIn(storeDir)
	}
	if err != nil {
		return nil, "its blocks couldn't be set aside: " + err.Error()
	}
	return a, ""
}

// moveIn moves the blocks and then the raft log of a copy whose server doesn't run into a's
// directory, which has its note first. THE BLOCKS GO FIRST, and a copy is emptied once they
// have: left without their log they would stay as short as they were, for good, while on a log
// without its blocks the server fills the copy before it lets it be elected (the package doc
// has the measurement). So where the log stays, a start may go on. [finishHalves] takes it
// after the blocks where a start was cut off in between.
func (a *aside) moveIn(storeDir string) error {
	stream, group := streamDir(storeDir, a.Stream), GroupDir(storeDir, a.Group)
	blocks := filepath.Join(stream, blocksDir)
	sizes, err := blockSizes(blocks)
	if errors.Is(err, fs.ErrNotExist) {
		err = os.MkdirAll(blocks, 0o700) // Lost as a whole, and the log is of no more use.
	}
	if err != nil {
		return err
	}
	for _, size := range sizes {
		a.Bytes += size
	}
	a.Emptying = true
	// Under its own name only with the note in it: nobody could tell whose one without is.
	part := *a
	part.dir += unfinished
	if err = os.MkdirAll(part.dir, 0o700); err == nil {
		err = part.note()
	}
	sync := func(dirs ...string) {
		for _, dir := range dirs {
			if err == nil {
				err = hostbox.SyncDir(dir)
			}
		}
	}
	sync(part.dir)
	if err == nil {
		err = os.Rename(part.dir, a.dir)
	}
	if err != nil {
		return errors.Join(err, part.remove())
	}
	sync(filepath.Dir(a.dir), filepath.Join(storeDir, AsideDir), storeDir)
	if err == nil {
		if err = a.mark(group); errors.Is(err, fs.ErrNotExist) {
			err = nil // It has no log.
		}
	}
	if err == nil {
		err = os.Rename(blocks, filepath.Join(a.dir, blocksDir))
	}
	if err != nil {
		return errors.Join(err, a.discard(storeDir)) // Nothing has moved.
	}
	// The log only once the blocks are sure to have gone, through a power cut too.
	sync(stream, a.dir)
	a.takeLog(storeDir, err)
	return nil
}

// takeLog takes the raft log of an emptied copy after its blocks, unless their move failed with
// err. One that stays, stays for good, since the server goes on with it: the copy is filled on
// it, as short as the old one if that one's last snapshot was, and is then made anew
// ([outcomeCut]).
func (a *aside) takeLog(storeDir string, err error) {
	if err == nil {
		err = a.moveLog(storeDir)
	}
	if err == nil {
		return
	}
	a.Emptying = false
	logging.Get("shortcopy").Warn("stream_log_left", "stream", a.Stream, "dir", a.dir, "error", errors.Join(err, a.note()),
		"detail", "the blocks of this member's short copy were set aside and its raft log couldn't be, so the copy is filled on that log, and may come out short once more")
}

// moveLog moves the raft log beside the blocks set aside.
func (a *aside) moveLog(storeDir string) error {
	group := GroupDir(storeDir, a.Group)
	if err := os.Rename(group, filepath.Join(a.dir, logDir)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	return errors.Join(hostbox.SyncDir(filepath.Dir(group)), hostbox.SyncDir(a.dir))
}

// finishHalves finishes what a start that was cut off in [aside.moveIn] left: nothing of a copy
// whose blocks never went, and the raft log after those that did. NOT WHERE A SERVER HAS RUN ON
// THAT LOG SINCE, which has blocks again: the log says what it acknowledged.
func finishHalves(storeDir string) error {
	notes, err := filepath.Glob(filepath.Join(storeDir, AsideDir, "*", "*", noteFile))
	if err != nil {
		return err
	}
	var errs []error
	for _, note := range notes {
		a := &aside{dir: filepath.Dir(note)}
		if strings.HasSuffix(a.dir, unfinished) {
			continue // [setAsideIn] removes it.
		}
		body, err := os.ReadFile(note) //nolint:gosec // the node's own store directory
		if err == nil {
			err = json.Unmarshal(body, a)
		}
		if err != nil || !a.Emptying || a.Stream != filepath.Base(filepath.Dir(a.dir)) {
			errs = append(errs, err)
			continue
		}
		switch {
		case gone(filepath.Join(a.dir, blocksDir)):
			errs = append(errs, a.discard(storeDir))
		case a.onOldLog(storeDir) && gone(filepath.Join(streamDir(storeDir, a.Stream), blocksDir)):
			a.takeLog(storeDir, nil)
		}
	}
	return errors.Join(errs...)
}

// gone is whether path is known not to be there.
func gone(path string) bool {
	_, err := os.Stat(path)
	return errors.Is(err, fs.ErrNotExist)
}

// letLogGo moves the raft log of a copy that the group let go, and that this member was
// stopped with, beside the blocks set aside then: its server drops the copy at its start
// and leaves the log, on which the new copy would come out as short. ONLY ON THE WORD OF THE
// GROUP'S LEADER, whose copy is leader: one that is still counted needs its log, which is all
// that says what it acknowledged.
func letLogGo(storeDir string, self peerID, olds []*aside, leader streamCopy) error {
	for _, a := range olds {
		if !a.used || !a.onOldLog(storeDir) || !leader.countsOut(a.Group, self) {
			continue
		}
		return a.moveLog(storeDir)
	}
	return nil
}

// answers is what every member that answered one look said, by member, off the ones whose
// servers switched their streams off, settling those that started after a crash less than settledFor
// ago ([record.proves]), healths what they write, and names those of all the looks and the notes.
type answers struct {
	copies        map[peerID]map[string]streamCopy
	logs          map[peerID]map[string]raftLog
	off, settling map[peerID]bool
	healths       map[peerID]health
	names         names
}

func noAnswers(known names) answers {
	return answers{copies: map[peerID]map[string]streamCopy{}, logs: map[peerID]map[string]raftLog{}, off: map[peerID]bool{},
		settling: map[peerID]bool{}, healths: map[peerID]health{}, names: known}
}

// raftLog is how far a member's log of a raft group goes, as its server tells.
type raftLog struct {
	ID         string `json:"id"`
	State      string `json:"state"`
	Leader     string `json:"leader"`
	Term       uint64 `json:"term"`
	PTerm      uint64 `json:"pterm"`
	PIndex     uint64 `json:"pindex"`
	Committed  uint64 `json:"committed"`
	Applied    uint64 `json:"applied"`
	CatchingUp bool   `json:"catching_up"`
}

// runs is whether the server runs the group. It says nothing of one that it doesn't, and one whose
// log failed is closed for a moment before.
func (l raftLog) runs() bool { return l.State != "" && l.State != server.Closed.String() }

// askLog asks whom about group, and logIn reads the answer to that, whose subject has the group's name behind said: the
// name, and what the server from says of it. False is an answer to another question, or one that says nothing.
func askLog(system *nats.Conn, whom, inbox, said, group string) error {
	return askServer(system, logsAsked, whom, inbox+said+group,
		server.RaftzOptions{AccountFilter: server.DEFAULT_GLOBAL_ACCOUNT, GroupFilter: group})
}

func logIn(m *nats.Msg, said string) (from server.ServerInfo, group string, log raftLog, ok bool) {
	_, group, is := strings.Cut(m.Subject, said)
	var resp struct {
		Server *server.ServerInfo            `json:"server"`
		Data   map[string]map[string]raftLog `json:"data"`
	}
	if !is || json.Unmarshal(m.Data, &resp) != nil || resp.Server == nil || resp.Data == nil {
		return from, group, log, false
	}
	return *resp.Server, group, resp.Data[server.DEFAULT_GLOBAL_ACCOUNT][group], true
}

// ask asks the other members, until each copy in short may be emptied or askFor is over.
func ask(ctx context.Context, self peerID, short map[string]known, join Join) map[string]found {
	ctx, cancel := context.WithTimeout(ctx, askFor)
	defer cancel()
	out, noted := map[string]found{}, names{}
	for _, k := range short {
		for member, m := range k.Members {
			if m.Name != "" {
				noted[member] = m.Name
			}
		}
	}
	system, leave, err := join(ctx)
	if err != nil {
		for stream := range short {
			out[stream] = found{why: "this node couldn't ask the other members: " + err.Error()}
		}
		return out
	}
	defer leave()
	var before answers
	for {
		now, err := look(ctx, system, self, short, noted)
		open := false
		for stream, k := range short {
			if err != nil {
				out[stream] = found{why: "this node couldn't ask the other members: " + err.Error()}
			} else if _, judged := out[stream]; ctx.Err() == nil || !judged { // The last look may be cut short.
				out[stream] = k.judge(self, before, now)
			}
			open = open || !out[stream].may && !out[stream].gone
		}
		before = now
		if !open || err != nil {
			return out
		}
		select {
		case <-ctx.Done():
			return out
		case <-time.After(lookAgain):
		}
	}
}

// look puts one question to every member, and waits until all that matter have answered. The
// names they tell are added to those known.
func look(ctx context.Context, system *nats.Conn, self peerID, short map[string]known, known names) (answers, error) {
	got := noAnswers(known)
	ctx, cancel := context.WithTimeout(ctx, lookFor)
	defer cancel()
	in := system.NewInbox()
	sub, err := system.SubscribeSync(in + ".*")
	if err != nil {
		return got, err
	}
	defer func() { _ = sub.Unsubscribe() }()
	err = askWrites(system, everyServer, in)
	if err == nil {
		err = askCounts(system, everyServer, in+countsSaid)
	}
	for _, k := range short {
		if err == nil {
			err = askLog(system, everyServer, in, logSaid, k.Group)
		}
	}
	for err == nil && !got.all(self, short) {
		var m *nats.Msg
		if m, err = sub.NextMsgWithContext(ctx); err == nil {
			got.take(m)
		}
	}
	if ctx.Err() != nil {
		err = nil // Who didn't answer is named by what is missing.
	}
	return got, err
}

func (a answers) take(m *nats.Msg) {
	if from, group, log, ok := logIn(m, logSaid); ok {
		a.logged(idOf(from.Name), group, log)
		return
	}
	var from struct {
		Server struct {
			Name     string            `json:"name"`
			ID       string            `json:"id"`
			Metadata map[string]string `json:"metadata"`
			Time     time.Time         `json:"time"`
		} `json:"server"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(m.Data, &from) != nil || from.Server.Name == "" {
		return
	}
	member := idOf(from.Server.Name)
	switch {
	case strings.HasSuffix(m.Subject, writesSaid):
		var check server.HealthStatus
		if json.Unmarshal(from.Data, &check) == nil {
			a.healths[member] = healthOf(from.Server.ID, &check, a.healths[member])
		}
		return
	case strings.HasSuffix(m.Subject, countsSaid):
		var info server.JSInfo
		if json.Unmarshal(from.Data, &info) != nil {
			return
		}
		held, told := copiesIn(&info, from.Server.Name)
		maps.Copy(a.names, told)
		word := a.healths[member]
		word.mark(held)
		a.healths[member] = word
		if a.off[member] = info.Disabled; !info.Disabled {
			a.copies[member] = held
		}
		now := time.Now()
		is := runOf(from.Server.ID, from.Server.Metadata, from.Server.Time, now)
		a.settling[member] = is.crashed && now.Sub(is.began) < settledFor || is.crashed && is.began.IsZero()
	}
}

// logged takes what member's server says of group, after it said what its copies hold. It is its word
// on that copy too, where its check ended before the streams ([health.runs]).
func (a answers) logged(member peerID, group string, log raftLog) {
	word := a.healths[member]
	word.runs = map[string]bool{group: log.runs()}
	for stream, c := range a.copies[member] {
		if c.group == group && c.writes == writingUntold {
			c.writes = word.of(stream, c)
			a.copies[member][stream] = c
		}
	}
	if !log.runs() {
		return
	}
	if a.logs[member] == nil {
		a.logs[member] = map[string]raftLog{}
	}
	a.logs[member][group] = log
}

// of is the copies of stream that the members told of.
func (a answers) of(stream string) map[peerID]streamCopy {
	out := map[peerID]streamCopy{}
	for member, copies := range a.copies {
		if c, ok := copies[stream]; ok {
			out[member] = c
		}
	}
	return out
}

// all is whether every member but self has answered for the streams in short.
func (a answers) all(self peerID, short map[string]known) bool {
	for stream, k := range short {
		copies := a.of(stream)
		leader, led := leading(copies)
		if !led {
			return false
		}
		for _, member := range leader.members {
			c, counted := copies[member]
			_, logged := a.logs[member][k.Group]
			if member != self && (!counted || !logged && c.writes != writingStopped) {
				return false
			}
		}
	}
	return true
}

// judge is whether the copy k of member self, whose server doesn't run, may be emptied, by
// two looks one after the other. EVERY OTHER MEMBER HAS TO HOLD WHATEVER THIS ONE EVER
// ACKNOWLEDGED: it forgets that with its log, and one that only the leader and this member
// have would be the leader's alone. The streams' ends don't tell, since a write is in the
// leader's stream only once it is confirmed. The logs' do: what this member acknowledged
// was in the leader's by the first look, and a log that ends as far as that one, in the
// same term, holds the same.
func (k known) judge(self peerID, before, now answers) found {
	copies := now.of(k.Stream)
	leader, led := leading(copies)
	if !led {
		return found{why: "no member that answers leads the stream"}
	}
	f := found{leader: leader, from: now.names.of(leader.member), members: roster{}}
	was, head := before.of(k.Stream)[leader.member], before.logs[leader.member][k.Group]
	switch {
	case leader.group != k.Group:
		f.why = "the stream was made anew or moved since"
	case !was.leads || was.server != leader.server || head.State != server.Leader.String() || head.PTerm != head.Term:
		f.why = "the stream's leader has only just been elected"
	case leader.countsOut(k.Group, self):
		f.gone = true
	case now.settling[leader.member]:
		f.why = now.names.member(leader.member) + ", which leads the stream, has been up for less than two minutes after a stop that wasn't clean"
	case leader.lowered || leader.moving || len(leader.members) != leader.copies:
		f.why = "a member is leaving or joining the stream's group"
	default:
		f.why = k.behind(self, leader, was.last, head, now)
	}
	for _, m := range leader.members {
		n := noted{Name: now.names[m], Copy: copies[m].fullness(judge(copies[m], leader), copyUnseen)}
		if n.Copy == copyLacking {
			n.Lack = lackOf(judge(copies[m], leader), copies[m], leader)
		}
		f.members[m] = n
	}
	f.members[leader.member] = noted{Name: f.from, Copy: copyWhole}
	f.may = f.why == "" && !f.gone
	return f
}

// behind is why the group can't do without what this member acknowledged: every other
// member's log has to go as far as the leader's did at the look before, head, its stream
// as far as last, and nobody may hold what the leader lacks.
func (k known) behind(self peerID, leader streamCopy, last uint64, head raftLog, now answers) string {
	copies, full, doubted := now.of(k.Stream), map[peerID]fullness{}, map[peerID]bool{}
	for member, m := range k.Members {
		full[member], doubted[member] = m.Copy, m.Lack.Unlikely || member == k.Member
		if c, v := copies[member], judge(copies[member], k.mine(self)); c.writes == writingStopped || v.missing > 0 {
			full[member], doubted[member] = c.fullness(v, m.Copy), false // It lacks what even this copy held, or stands still.
		}
	}
	others := slices.DeleteFunc(slices.Clone(leader.members), func(m peerID) bool { return m == self || m == leader.member })
	for _, member := range others { // First what waits for a person ([record.holdsUp]).
		c, answered := copies[member]
		_, logged := now.logs[member][k.Group]
		start, restart := again(copyFirst(member, full, doubted[member], func(other peerID) bool { return copies[other].group != "" }))
		switch {
		case now.off[member]:
			return now.names.member(member) + "'s broker switched its streams off: " + restart
		case c.writes == writingStopped: // Its server keeps no log of it any more.
			return now.names.member(member) + "'s broker" + notWritten + restart
		case !answered || !logged:
			return now.names.member(member) + " is stopped or can't be reached: " + start
		}
	}
	for _, member := range others {
		c, l := copies[member], now.logs[member][k.Group]
		switch {
		case l.Leader != head.ID || l.Term != head.Term || l.PTerm != head.Term || l.PIndex < head.PIndex || l.CatchingUp || c.last < last:
			return now.names.member(member) + " is still catching up"
		case judge(leader, c).missing > 0:
			return now.names.member(member) + " holds messages the leader doesn't"
		case judge(leader, c).open:
			return "it can't be told whether " + now.names.member(member) + " holds messages the leader doesn't"
		}
	}
	return k.heldMore(self, leader)
}

// heldMore is why this member's own copy may hold what the leader lacks: the fullest one there
// is may be a short one. ITS COUNTS ARE A CLEAN STOP'S, OR AFTER A CRASH THOSE OF THE LAST LOOK,
// seconds before: what it took on after that, it acknowledged, and the logs tell of that. A
// difference no larger than what the leader took on since can't be told, and no difference at
// all is one that as many new ones make up for: for that one there is only what the last look
// saw of the leader's copy. A mailbox's letters are read meanwhile, so its counts decide
// nothing: the old blocks are kept for that.
func (k known) heldMore(self peerID, leader streamCopy) string {
	if k.Held == nil {
		return "this node has no note of how many messages its copy held, so it can't be told whether the leader holds them all"
	}
	switch v := judge(leader, k.mine(self)); {
	case v.missing > 0 && !v.settles:
		return "this node's copy held messages that the leader doesn't"
	case v.open && !leader.dropsOnAcks:
		return "it can't be told whether this node's copy held messages that the leader doesn't"
	case k.Members[leader.member].Copy == copyLacking:
		return "the leader's copy lacked messages when it was last compared with this node's"
	}
	return ""
}

// mine is the copy of the member called self as noted, or none.
func (k known) mine(self peerID) streamCopy {
	if k.Held == nil {
		return streamCopy{}
	}
	h := *k.Held
	return streamCopy{member: self, group: k.Group, msgs: h.Messages, first: h.First, last: h.Last, firstAt: h.FirstAt, at: h.At}
}
