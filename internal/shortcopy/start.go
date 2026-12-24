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
	// everyLog asks every server how far its raft logs go.
	everyLog = "$SYS.REQ.SERVER.PING.RAFTZ"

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
// Where a copy stays as it is, the alarm says why. It fails no start.
func BeforeStart(ctx context.Context, storeDir, self string, join Join) {
	log := logging.Get("shortcopy")
	unread := func(err error) {
		if err != nil {
			log.Warn("short_copies_unread", "error", err,
				"detail", "what this member knew of its short copies can't be read or cleaned up; they are found again within a minute of its start")
		}
	}
	unread(undoHalves(storeDir))
	kept, err := setAsideIn(storeDir, func(string) bool { return true }, time.Now())
	unread(err)
	short, err := readKnown(storeDir)
	unread(err)
	for _, a := range kept {
		_, known := short[a.Stream]
		switch {
		case a.used && !known:
			short[a.Stream] = a.known()
		case a.Outcome == outcomeOpen && !a.used:
			delete(short, a.Stream) // On its way, and the leader goes on with it.
		}
	}
	lost, err := lostFiles(storeDir, time.Now())
	unread(err)
	for stream, k := range lost {
		log.Warn("stream_files_missing", "stream", stream,
			"detail", "block files of this member's copy went missing while it was stopped, so look at the volume under stream.store_dir")
		if was, known := short[stream]; known {
			was.Stopped, k = k.Stopped, was
		}
		short[stream] = k
	}
	if len(short) == 0 {
		return
	}
	// First of all, for a start that ends in the middle of this.
	unnoted := func(err error) {
		if err != nil {
			log.Warn("short_copies_unnoted", "error", err, "detail", "the alarm for this member's short copies is raised once they are found again")
		}
	}
	unnoted(writeKnown(storeDir, short))
	left := fill(storeDir, short, kept, ask(ctx, self, short, join), time.Now())
	unnoted(writeKnown(storeDir, left))
}

// known is what a start is told of a copy whose refill the last run had only begun.
func (a *aside) known() known {
	return known{Stream: a.Stream, Group: a.Group, Member: a.Member, Missing: a.Missing, Since: a.Since}
}

// found is what asking the others said of one short copy.
type found struct {
	// may is whether it may be emptied, and gone whether the group let this member go. Why
	// is why neither.
	may, gone bool
	leader    streamCopy
	why       string
}

// fill empties what may be, the smallest first, and answers the copies that stay short,
// each with its reason.
func fill(storeDir string, short map[string]known, kept []*aside, asked map[string]found, now time.Time) map[string]known {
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
			if err := letLogGo(storeDir, olds); err != nil {
				log.Warn("stream_blocks_unread", "stream", stream, "error", err)
			}
			left[stream] = k
			continue
		}
		var a *aside
		if k.Why = f.why; f.may {
			a, k.Why = k.empty(storeDir, olds, f.leader.members, needs+int64(f.leader.bytes), now)
		}
		if a == nil {
			log.Warn("stream_copy_left_short", "stream", stream, "why", k.Why,
				"detail", "this member starts with a copy that lacks messages; it is looked at again while it runs")
			left[stream] = k
			continue
		}
		needs += int64(f.leader.bytes)
		log.Warn("stream_copy_set_aside", "stream", stream, "dir", a.dir, "bytes", a.Bytes, "from", f.leader.member,
			"detail", "this member's copy of the stream was short, and starts empty, to be filled from the leader's. Its old blocks stay until every copy has been whole for three days in a row; if something turns out to be missing before that, copy the directory")
	}
	return left
}

// empty sets the copy aside, in a group of members, needs bytes being what the volume has
// to have free, and answers why it didn't.
func (k known) empty(storeDir string, olds []*aside, members []string, needs int64, now time.Time) (*aside, string) {
	begun := func(a *aside) bool { return a.used }
	if why := refusal(slices.DeleteFunc(slices.Clone(olds), begun)); why != "" {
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
	a := &aside{Stream: k.Stream, At: now.UTC(), Since: k.Since, Missing: k.Missing, Member: k.Member, Group: k.Group, Members: members,
		dir: asideName(storeDir, k.Stream, now)}
	if err == nil {
		err = a.moveIn(storeDir)
	}
	if err != nil {
		return nil, "its blocks couldn't be set aside: " + err.Error()
	}
	return a, ""
}

// moveIn moves the raft log and the blocks of a copy whose server doesn't run into a's
// directory, which has its note first. The blocks go last: a copy is emptied once they
// have, and [undoHalves] puts the log back where they haven't. Blocks without their log
// would do no harm, a log without its blocks would: the new copy, made on it, is as short.
func (a *aside) moveIn(storeDir string) error {
	stream, group := streamDir(storeDir, a.Stream), groupDir(storeDir, a.Group)
	blocks := filepath.Join(stream, blocksDir)
	sizes, err := blockSizes(blocks)
	if errors.Is(err, fs.ErrNotExist) {
		err = os.MkdirAll(blocks, 0o700) // Lost as a whole, and the log is as harmful.
	}
	if err != nil {
		return err
	}
	for _, size := range sizes {
		a.Bytes += size
	}
	if err = os.MkdirAll(a.dir, 0o700); err == nil {
		err = a.note()
	}
	sync := func(dirs ...string) {
		for _, dir := range dirs {
			if err == nil {
				err = hostbox.SyncDir(dir)
			}
		}
	}
	sync(a.dir, filepath.Dir(a.dir), filepath.Join(storeDir, AsideDir), storeDir)
	if err == nil {
		if err = os.Rename(group, filepath.Join(a.dir, logDir)); errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
	}
	sync(filepath.Dir(group), a.dir)
	if err == nil {
		err = os.Rename(blocks, filepath.Join(a.dir, blocksDir))
	}
	if err != nil {
		return errors.Join(err, a.undo(storeDir))
	}
	sync(stream, a.dir)
	if err != nil {
		logging.Get("shortcopy").Warn("stream_blocks_unread", "stream", a.Stream, "error", err,
			"detail", "the copy was emptied, and a power cut could undo that")
	}
	return nil
}

// undo gives a copy whose blocks never went its raft log back.
func (a *aside) undo(storeDir string) error {
	log, group := filepath.Join(a.dir, logDir), groupDir(storeDir, a.Group)
	err := os.Rename(log, group)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrExist) {
		err = nil // It never went, or a server that knows nothing of this ran since.
	}
	if err == nil {
		err = hostbox.SyncDir(filepath.Dir(group))
	}
	if err != nil {
		return fmt.Errorf("shortcopy: put the raft log of stream %s back: %w", a.Stream, err)
	}
	return a.remove()
}

// undoHalves undoes what a start that was cut off in [aside.moveIn] left.
func undoHalves(storeDir string) error {
	notes, err := filepath.Glob(filepath.Join(storeDir, AsideDir, "*", "*", noteFile))
	if err != nil {
		return err
	}
	var errs []error
	for _, note := range notes {
		a := &aside{dir: filepath.Dir(note)}
		_, err := os.Stat(filepath.Join(a.dir, blocksDir))
		if !errors.Is(err, fs.ErrNotExist) || strings.HasSuffix(a.dir, unfinished) {
			continue
		}
		body, err := os.ReadFile(note) //nolint:gosec // the node's own store directory
		if err == nil {
			err = json.Unmarshal(body, a)
		}
		if err == nil && a.Stream == filepath.Base(filepath.Dir(a.dir)) {
			err = a.undo(storeDir)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// letLogGo moves the raft log of a copy that the group let go, and that this member was
// stopped with, beside the blocks set aside then: its server drops the copy at its start
// and leaves the log, on which the new copy would come out as short.
func letLogGo(storeDir string, olds []*aside) error {
	for _, a := range olds {
		if !a.used || !a.onOldLog(storeDir) {
			continue
		}
		group := groupDir(storeDir, a.Group)
		return errors.Join(os.Rename(group, filepath.Join(a.dir, logDir)), hostbox.SyncDir(filepath.Dir(group)), hostbox.SyncDir(a.dir))
	}
	return nil
}

// answers is what every member that answered one look said, by member, and off the ones
// whose servers switched their streams off.
type answers struct {
	copies map[string]map[string]streamCopy
	logs   map[string]map[string]raftLog
	off    map[string]bool
}

// raftLog is how far a member's log of a raft group goes, as its server tells.
type raftLog struct {
	ID         string `json:"id"`
	State      string `json:"state"`
	Leader     string `json:"leader"`
	Term       uint64 `json:"term"`
	PTerm      uint64 `json:"pterm"`
	PIndex     uint64 `json:"pindex"`
	CatchingUp bool   `json:"catching_up"`
}

// ask asks the other members, until each copy in short may be emptied or askFor is over.
func ask(ctx context.Context, self string, short map[string]known, join Join) map[string]found {
	ctx, cancel := context.WithTimeout(ctx, askFor)
	defer cancel()
	out := map[string]found{}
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
		now, err := look(ctx, system, self, short)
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

// look puts one question to every member, and waits until all that matter have answered.
func look(ctx context.Context, system *nats.Conn, self string, short map[string]known) (answers, error) {
	got := answers{copies: map[string]map[string]streamCopy{}, logs: map[string]map[string]raftLog{}, off: map[string]bool{}}
	ctx, cancel := context.WithTimeout(ctx, lookFor)
	defer cancel()
	in := system.NewInbox()
	sub, err := system.SubscribeSync(in + ".*")
	if err != nil {
		return got, err
	}
	defer func() { _ = sub.Unsubscribe() }()
	body, err := json.Marshal(asked)
	if err == nil {
		err = system.PublishRequest(everyServer, in+".copies", body)
	}
	for _, k := range short {
		if err == nil {
			body, err = json.Marshal(server.RaftzOptions{AccountFilter: server.DEFAULT_GLOBAL_ACCOUNT, GroupFilter: k.Group})
		}
		if err == nil {
			err = system.PublishRequest(everyLog, in+".logs", body)
		}
	}
	for err == nil && !got.all(self, short) {
		var m *nats.Msg
		if m, err = sub.NextMsgWithContext(ctx); err == nil {
			got.take(m, strings.HasSuffix(m.Subject, ".copies"))
		}
	}
	if ctx.Err() != nil {
		err = nil // Who didn't answer is named by what is missing.
	}
	return got, err
}

func (a answers) take(m *nats.Msg, copies bool) {
	var from struct {
		Server struct {
			Name string `json:"name"`
		} `json:"server"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(m.Data, &from) != nil || from.Server.Name == "" {
		return
	}
	if copies {
		var info server.JSInfo
		if json.Unmarshal(from.Data, &info) != nil {
			return
		}
		if a.off[from.Server.Name] = info.Disabled; !info.Disabled {
			a.copies[from.Server.Name] = copiesIn(&info, from.Server.Name)
		}
		return
	}
	var logs map[string]map[string]raftLog
	if json.Unmarshal(from.Data, &logs) != nil {
		return
	}
	if a.logs[from.Server.Name] == nil {
		a.logs[from.Server.Name] = map[string]raftLog{}
	}
	maps.Copy(a.logs[from.Server.Name], logs[server.DEFAULT_GLOBAL_ACCOUNT])
}

// of is the copies of stream that the members told of.
func (a answers) of(stream string) map[string]streamCopy {
	out := map[string]streamCopy{}
	for member, copies := range a.copies {
		if c, ok := copies[stream]; ok {
			out[member] = c
		}
	}
	return out
}

// all is whether every member but self has answered for the streams in short.
func (a answers) all(self string, short map[string]known) bool {
	for stream, k := range short {
		copies := a.of(stream)
		leader, led := leading(copies)
		if !led {
			return false
		}
		for _, member := range leader.members {
			_, counted := copies[member]
			_, logged := a.logs[member][k.Group]
			if member != self && (!counted || !logged) {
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
func (k known) judge(self string, before, now answers) found {
	copies := now.of(k.Stream)
	leader, led := leading(copies)
	if !led {
		return found{why: "no member that answers leads the stream"}
	}
	f := found{leader: leader}
	was, head := before.of(k.Stream)[leader.member], before.logs[leader.member][k.Group]
	switch {
	case leader.group != k.Group:
		f.why = "the stream was made anew or moved since"
	case !slices.Contains(leader.members, self):
		f.gone = true
	case leader.lowered || leader.moving || len(leader.members) != leader.copies:
		f.why = "a member is leaving or joining the stream's group"
	case !was.leads || was.server != leader.server || head.State != server.Leader.String() || head.PTerm != head.Term:
		f.why = "the stream's leader has only just been elected"
	default:
		f.why = k.behind(self, leader, was.last, head, now)
	}
	f.may = f.why == "" && !f.gone
	return f
}

// behind is why the group can't do without what this member acknowledged: every other
// member's log has to go as far as the leader's did at the look before, head, its stream
// as far as last, and nobody may hold what the leader lacks.
func (k known) behind(self string, leader streamCopy, last uint64, head raftLog, now answers) string {
	copies := now.of(k.Stream)
	others := slices.DeleteFunc(slices.Clone(leader.members), func(m string) bool { return m == self || m == leader.member })
	for _, member := range others { // First what waits for a person ([record.holdsUp]).
		_, answered := copies[member]
		_, logged := now.logs[member][k.Group]
		start, restart := "start it", "restart that member, once its volume is well"
		if member == k.Member { // It may be the only one that holds the stream whole.
			start = "copy its stream.store_dir, then start it"
			restart = "once its volume is well, stop that member, copy its stream.store_dir, then start it"
		}
		switch {
		case now.off[member]:
			return "member " + member + "'s broker switched its streams off: " + restart
		case !answered || !logged:
			return "member " + member + " is stopped or can't be reached: " + start
		}
	}
	for _, member := range others {
		c, l := copies[member], now.logs[member][k.Group]
		switch {
		case l.Leader != head.ID || l.Term != head.Term || l.PTerm != head.Term || l.PIndex < head.PIndex || l.CatchingUp || c.last < last:
			return "member " + member + " is still catching up"
		case judge(leader, c).missing > 0:
			return "member " + member + " holds messages the leader doesn't"
		case judge(leader, c).open:
			return "it can't be told whether member " + member + " holds messages the leader doesn't"
		}
	}
	if k.Stopped != nil {
		s := *k.Stopped
		mine := judge(leader, streamCopy{member: self, group: k.Group, msgs: s.Messages, first: s.First, last: s.Last, firstAt: s.FirstAt, at: s.At})
		if mine.missing > 0 && !mine.settles {
			return "this node's copy held messages that the leader doesn't"
		}
	}
	return ""
}
