package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// readsBox is a box that counts the reads of a file's range, each a record's
// read, the records they read, and the commands, each a listing; a command
// runs after before, and answers what answer makes of its answer, where set.
// A read of fail fails.
type readsBox struct {
	homeBox
	reads, commands atomic.Int64
	before          string
	answer          func(string) string
	fail            string
	// failOnce fails the one next range read of its path at its offset.
	failOnce struct {
		path string
		off  int64
	}
	// failRange fails every range read of its path at its offset of its
	// length, and failed counts them.
	failRange struct {
		path   string
		off, n int64
		failed int
	}
	mu     sync.Mutex
	opened map[string]bool
}

func (b *readsBox) OpenRange(ctx context.Context, path string, off, n int64) (io.ReadCloser, int64, error) {
	b.reads.Add(1)
	b.mu.Lock()
	if b.opened == nil {
		b.opened = map[string]bool{}
	}
	b.opened[path] = true
	once := b.failOnce.path == path && b.failOnce.off == off
	if once {
		b.failOnce.path = ""
	}
	if b.failRange.path == path && b.failRange.off == off && b.failRange.n == n {
		once = true
		b.failRange.failed++
	}
	b.mu.Unlock()
	if path == b.fail || once {
		return nil, 0, errors.New("the box could not be read")
	}
	return b.homeBox.OpenRange(ctx, path, off, n)
}

// records is how many records the reads since reset read.
func (b *readsBox) records() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.opened)
}

// reset forgets the reads, the records and the commands so far.
func (b *readsBox) reset() {
	b.reads.Store(0)
	b.commands.Store(0)
	b.mu.Lock()
	b.opened = nil
	b.mu.Unlock()
}

func (b *readsBox) Exec(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
	b.commands.Add(1)
	res, err := b.homeBox.Exec(ctx, b.before+cmd, opts)
	if b.answer != nil {
		res.Stdout = b.answer(res.Stdout)
	}
	return res, err
}

// spawnedRun is a real box whose run's sub-agents' transcripts a Claude Code
// count follows, and the count: counter's, as the watch reads it, of which
// count is the sub-agents' part.
type spawnedRun struct {
	t       *testing.T
	box     *readsBox
	dir     string
	counter childCounter
	count   *threadRecordsCount
}

func newSpawnedRun(t *testing.T) *spawnedRun {
	t.Helper()
	return newSpawnedRunReading(t, 1<<20)
}

// newSpawnedRunReading is a [spawnedRun] whose count reads at most readBytes of
// a record at a time.
func newSpawnedRunReading(t *testing.T, readBytes int64) *spawnedRun {
	t.Helper()
	box, p := threadsBox(t)
	dir := p.ClaudeConfigDir() + "/projects/" + claudeProjectDir + "/" + claudeThreadsSession + "/subagents"
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	counter := NewClaudeCode().childCounter(ClaudeCode{}, readBytes)
	return &spawnedRun{t: t, box: &readsBox{homeBox: asHomeBox(box)}, dir: dir, counter: counter, count: counter.children}
}

// agent is the transcript of the run's i-th sub-agent.
func (r *spawnedRun) agent(i int) string { return fmt.Sprintf("%s/agent-a%d.jsonl", r.dir, i) }

// name has the script name the run's first n sub-agents.
func (r *spawnedRun) name(n int) {
	r.t.Helper()
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "0 %s\n", r.agent(i))
	}
	if err := os.WriteFile(PathsFor(r.box).ClaudeAgentRecords(), []byte(b.String()), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// reply has the i-th sub-agent's transcript record one more reply, its id id.
func (r *spawnedRun) reply(i int, id string) {
	r.t.Helper()
	f, err := os.OpenFile(r.agent(i), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		r.t.Fatal(err)
	}
	_, err = fmt.Fprintf(f, `{"isSidechain":true,"message":{"id":%q,"type":"message","role":"assistant","model":"m","content":[]},"type":"assistant"}`+"\n", id)
	if err = errors.Join(err, f.Close()); err != nil {
		r.t.Fatal(err)
	}
}

// read is one live read: its count, and the records it read and the commands
// it ran.
func (r *spawnedRun) read() (count sandbox.RequestCount, reads, commands int64) {
	r.t.Helper()
	r.box.reset()
	count, err := r.count.Read(r.t.Context(), r.box)
	if err != nil {
		r.t.Fatalf("the live count: %v", err)
	}
	return count, r.box.reads.Load(), r.box.commands.Load()
}

// watched is one live read as the watch makes it, beside a stream that counted
// none: the run's count, and the records it read.
func (r *spawnedRun) watched() (count sandbox.RequestCount, reads int64) {
	r.t.Helper()
	r.box.reads.Store(0)
	count, err := r.counter.Read(r.t.Context(), r.box, sandbox.RequestCount{})
	if err != nil {
		r.t.Fatalf("the live count: %v", err)
	}
	return count, r.box.reads.Load()
}

// A LIVE COUNT FOLLOWS EVERY AGENT A RUN STARTS, however many it starts over its
// life: one whose workflows start 300 agents, 150 and then 150 more, each of
// which made one request, is counted 300, live as at its collection.
//
// Mutation: stop following at 256 records, and it counts 256.
func TestALiveCountFollowsEveryAgentARunStarts(t *testing.T) {
	t.Parallel()
	r := newSpawnedRun(t)
	for i := range 300 {
		r.reply(i, fmt.Sprintf("msg_%d", i))
	}
	r.name(150)
	if got, _, _ := r.read(); got.Requests != 150 {
		t.Fatalf("the first 150 agents are counted %d", got.Requests)
	}
	r.name(300)
	if got, _, _ := r.read(); got.Requests != 300 || got.Undecided != 0 {
		t.Errorf("300 agents are counted %+v live, want 300 decided", got)
	}
}

// A RUN NAMING MORE RECORDS THAN A LIVE COUNT FOLLOWS is counted each one past
// as a request it may hide, never as none: the count's cap is a bound on what
// a run that writes the names itself costs its node, not on what it is judged.
//
// Mutation: count nothing past the bound, and the run is judged within a cap
// its records may pass.
func TestARunNamingMoreRecordsThanACountFollowsMayHideRequests(t *testing.T) {
	t.Parallel()
	r := newSpawnedRun(t)
	r.reply(0, "msg_0")
	r.name(spawnedRecordsMost + 3)
	got, _, _ := r.read()
	if got.Requests != 1 || got.Undecided != 3 || !got.PastCap(3) {
		t.Errorf("a run naming %d records is counted %+v, want 1 and 3 that may hide one each, past a cap of 3",
			spawnedRecordsMost+3, got)
	}
}

// A FINISHED AGENT'S COUNT STANDS UNREAD, AND A RESUMED ONE'S GROWTH IS COUNTED:
// a read after nothing grew reads no record, and once one agent's transcript
// grows again (SendMessage resumed it) the next read reads that one alone and
// counts its new request.
//
// Mutation: drop a record that stopped growing from the count, or never read
// it again, and a case goes red.
func TestAResumedAgentsGrowthIsCounted(t *testing.T) {
	t.Parallel()
	r := newSpawnedRun(t)
	r.reply(0, "msg_a")
	r.reply(1, "msg_b")
	r.name(2)
	if got, _, _ := r.read(); got.Requests != 2 {
		t.Fatalf("two agents' requests are counted %d", got.Requests)
	}
	if got, reads, _ := r.read(); got.Requests != 2 || reads != 0 {
		t.Errorf("with nothing grown the count is %d off %d records read, want 2 off none", got.Requests, reads)
	}
	r.reply(1, "msg_c")
	if got, reads, _ := r.read(); got.Requests != 3 || reads != 1 {
		t.Errorf("a resumed agent's request: the count is %d off %d records read, want 3 off its one", got.Requests,
			reads)
	}
}

// A LIVE READ READS ONLY THE RECORDS THAT GREW, after one listing of their
// sizes: of 300 agents, 2 growing cost one command and two reads, and all 300
// growing at once cost at most [spawnedReadsMost] reads, the rest read by the
// next read and counted as unread by the first alone.
//
// Mutation: read every record each read, or every one that grew, or count the
// records a read left past it, and a case goes red.
func TestALiveReadReadsOnlyTheRecordsThatGrew(t *testing.T) {
	t.Parallel()
	r := newSpawnedRun(t)
	for i := range 300 {
		r.reply(i, fmt.Sprintf("msg_%d", i))
	}
	r.name(300)
	if got, reads, _ := r.read(); got.Requests != spawnedReadsMost || got.Unread != 300-spawnedReadsMost ||
		reads != spawnedReadsMost {
		t.Errorf("300 grown: counted %+v off %d records read, want %d and %d unread off as many", got, reads,
			spawnedReadsMost, 300-spawnedReadsMost)
	}
	if got, reads, _ := r.read(); got.Requests != 300 || got.Unread != 0 || reads != 300-spawnedReadsMost {
		t.Errorf("the next read counts %+v off %d records read, want 300 and none unread off the %d left", got,
			reads, 300-spawnedReadsMost)
	}
	r.reply(7, "msg_x")
	r.reply(250, "msg_y")
	if got, reads, commands := r.read(); got.Requests != 302 || reads != 2 || commands != 1 {
		t.Errorf("2 grown of 300: counted %d off %d records read and %d commands, want 302 off 2 and 1",
			got.Requests, reads, commands)
	}
}

// THE LISTING NAMES EACH RECORD ONCE, by its path, whatever directory the
// records share, and none that is no regular file: a pipe in a record's place
// is not listed, so no read waits on it. An answer that does not end as the
// listing ends (cut, or from a box that ran nothing) is not whole, so what it
// leaves out is read.
//
// Mutation: take a listing's answer as whole whatever its end, and the last
// case goes red.
func TestTheListingSizesEachRecordByItsPath(t *testing.T) {
	t.Parallel()
	box, _ := threadsBox(t)
	dir := t.TempDir()
	a, b, pipe := filepath.Join(dir, "x", "a.jsonl"), filepath.Join(dir, "y", "z", "b.jsonl"), filepath.Join(dir, "p.jsonl")
	for path, body := range map[string]string{a: "12345", b: ""} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	sizes, whole, err := spawnedSizes(t.Context(), box, []string{a, b, pipe, filepath.Join(dir, "gone.jsonl")})
	if err != nil {
		t.Fatal(err)
	}
	if !whole || len(sizes) != 2 || sizes[a] != 5 || sizes[b] != 0 {
		t.Errorf("sizes %v (whole %v), want %s 5 and %s 0 alone, whole", sizes, whole, a, b)
	}
	if _, whole, err = spawnedSizes(t.Context(), box, []string{filepath.Join(dir, "gone.jsonl")}); err != nil || !whole {
		t.Errorf("a listing of nothing there is whole %v (%v), want whole", whole, err)
	}
	if _, whole, err = spawnedSizes(t.Context(), sandbox.NewFakeSandbox("box-1"), []string{a}); err != nil || whole {
		t.Errorf("an answer with no end is whole %v (%v), want not whole", whole, err)
	}
}

// write appends body to the i-th sub-agent's transcript.
func (r *spawnedRun) write(i int, body string) {
	r.t.Helper()
	f, err := os.OpenFile(r.agent(i), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		r.t.Fatal(err)
	}
	_, err = f.WriteString(body)
	if err = errors.Join(err, f.Close()); err != nil {
		r.t.Fatal(err)
	}
}

// A LISTING WHOSE ls NEVER RAN IS NO LISTING: the answer is not whole, and every
// record it named none of is read, so a box with no ls (or one killed) leaves
// no agent's request uncounted.
//
// Mutation: end the answer as a listing's whatever ls did, or skip a record
// the listing did not name, and a case goes red.
func TestAListingWhoseLsNeverRanReadsEveryRecord(t *testing.T) {
	t.Parallel()
	r := newSpawnedRun(t)
	r.box.before = "PATH=/nonexistent; "
	for i := range 3 {
		r.reply(i, fmt.Sprintf("msg_%d", i))
	}
	r.name(3)
	if _, whole, err := spawnedSizes(t.Context(), r.box, []string{r.agent(0)}); err != nil || whole {
		t.Errorf("with no ls the listing is whole %v (%v), want not whole", whole, err)
	}
	if got, _, _ := r.read(); got.Requests != 3 {
		t.Errorf("with no ls 3 agents are counted %d", got.Requests)
	}
	r.reply(1, "msg_more")
	if got, _, _ := r.read(); got.Requests != 4 {
		t.Errorf("with no ls an agent's new request is counted %d, want 4", got.Requests)
	}
}

// THE BOX'S OWN SETTINGS OF HOW ls QUOTES AND SIZES MOVE NO LISTING: a box
// whose environment has ls quote every name and size files for a person still
// lists each record by its path and its size in bytes.
//
// Mutation: list without unsetting them, and the record is not named.
func TestTheBoxsLsSettingsMoveNoListing(t *testing.T) {
	t.Parallel()
	r := newSpawnedRun(t)
	r.box.before = "QUOTING_STYLE=shell-always BLOCK_SIZE=human-readable LS_BLOCK_SIZE=human-readable " +
		"TIME_STYLE=long-iso; export QUOTING_STYLE BLOCK_SIZE LS_BLOCK_SIZE TIME_STYLE; "
	r.write(0, strings.Repeat("x", 2000))
	sizes, whole, err := spawnedSizes(t.Context(), r.box, []string{r.agent(0)})
	if err != nil || !whole || sizes[r.agent(0)] != 2000 {
		t.Errorf("listed %v (whole %v, %v), want %s at 2000 bytes", sizes, whole, err, r.agent(0))
	}
}

// A RECORD WHOSE LISTED SIZE CANNOT BE READ IS READ: a listing line whose size
// is no count of bytes names nothing, and the record's growth is counted.
//
// Mutation: skip a record a whole listing did not name, and it goes red.
func TestARecordWhoseListedSizeCannotBeReadIsRead(t *testing.T) {
	t.Parallel()
	r := newSpawnedRun(t)
	r.box.answer = func(out string) string {
		lines := strings.Split(out, "\n")
		for i, line := range lines {
			if fields := strings.Fields(line); len(fields) > 5 && strings.HasPrefix(fields[0], "-") {
				lines[i] = strings.Replace(line, " "+fields[4]+" ", " 1,2K ", 1)
			}
		}
		return strings.Join(lines, "\n")
	}
	r.reply(0, "msg_a")
	r.name(1)
	if got, _, _ := r.read(); got.Requests != 1 {
		t.Fatalf("the agent is counted %d", got.Requests)
	}
	r.reply(0, "msg_b")
	if got, _, _ := r.read(); got.Requests != 2 {
		t.Errorf("its new request is counted %d, want 2", got.Requests)
	}
}

// A RECORD NAMED IN A LATER LISTING COMMAND IS LISTED THERE: of 2,000 records,
// three commands' worth, the last growing costs those three commands and a
// read of it alone.
//
// Mutation: run the first command alone, and the others are read unlisted.
func TestARecordInALaterListingCommandIsListedThere(t *testing.T) {
	t.Parallel()
	r := newSpawnedRun(t)
	const agents = 2000
	for i := range agents {
		r.write(i, "")
	}
	r.name(agents)
	if got, reads, _ := r.read(); got.Requests != 0 || reads != 0 {
		t.Fatalf("%d empty records: counted %d off %d reads", agents, got.Requests, reads)
	}
	r.reply(agents-1, "msg_last")
	if got, reads, commands := r.read(); got.Requests != 1 || reads != 1 || commands != 3 {
		t.Errorf("the last record grown: counted %d off %d reads and %d commands, want 1 off 1 and 3",
			got.Requests, reads, commands)
	}
}

// A LIVE COUNT HOLDS BOUNDED UNFINISHED LINES: its records' readers keep no
// more than its room between reads, however many unfinished lines they read,
// and every line is counted once it ends.
//
// Mutation: hold every record's line whatever the room, and it goes red.
func TestALiveCountHoldsBoundedUnfinishedLines(t *testing.T) {
	t.Parallel()
	const room = 64 << 10
	r := newSpawnedRun(t)
	r.count.spawned.heldBytes = room
	for i := range 4 {
		r.write(i, unfinished(i, 24<<10))
	}
	r.name(4)
	for range 8 {
		r.read()
		if kept := r.keptBytes(); kept > room {
			t.Fatalf("the records' readers keep %d bytes, want at most %d", kept, room)
		}
	}
	for i := range 4 {
		r.write(i, finished)
	}
	var got sandbox.RequestCount
	for range 32 {
		if got, _, _ = r.read(); got.Requests == 4 {
			break
		}
		if kept := r.keptBytes(); kept > room {
			t.Fatalf("the records' readers keep %d bytes, want at most %d", kept, room)
		}
	}
	if got.Requests != 4 {
		t.Errorf("once their lines end, 4 agents are counted %d", got.Requests)
	}
}

// keptBytes is the bytes the count keeps between reads, its main record's
// and its own bookkeeping among them, measured off what it holds.
func (r *spawnedRun) keptBytes() int {
	n := int(heldBytes(&r.count.spawned))
	if r.count.root != nil {
		n += int(heldBytes(r.count.root))
	}
	return n
}

// linesKept is the bytes the count's records' readers keep in their buffers.
func (r *spawnedRun) linesKept() int {
	n := 0
	for _, rec := range r.count.spawned.records {
		n += cap(rec.lines.held) + cap(rec.lines.head) + cap(rec.lines.tail)
	}
	return n
}

// due is how many of the records the count follows hold more than it has read
// of them: those a live read is due to read, every one named.
func (r *spawnedRun) due() int {
	r.t.Helper()
	n := 0
	for _, rec := range r.count.spawned.records {
		info, err := os.Stat(rec.path)
		if err != nil {
			r.t.Fatal(err)
		}
		if info.Size() != rec.lines.taken {
			n++
		}
	}
	return n
}

// readWithin is one live read, failed where the records' readers keep more
// than room after it or a record it was due to read was neither read nor
// counted as one it left.
func (r *spawnedRun) readWithin(room int) sandbox.RequestCount {
	r.t.Helper()
	due := r.due()
	got, _, _ := r.read()
	if kept := r.keptBytes(); kept > room {
		r.t.Fatalf("the records keep %d bytes between reads, want at most %d", kept, room)
	}
	if read := r.box.records(); read+got.Unread != due {
		r.t.Fatalf("of %d records due, a read read %d and counted %d left", due, read, got.Unread)
	}
	return got
}

// nameThese has the script name exactly the run's sub-agents in agents.
func (r *spawnedRun) nameThese(agents []int) {
	r.t.Helper()
	var b strings.Builder
	for _, i := range agents {
		fmt.Fprintf(&b, "0 %s\n", r.agent(i))
	}
	if err := os.WriteFile(PathsFor(r.box).ClaudeAgentRecords(), []byte(b.String()), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// unfinished is the start of the i-th sub-agent's reply, n bytes of its text
// and no end; finished ends it.
func unfinished(i, n int) string {
	return fmt.Sprintf(`{"isSidechain":true,"message":{"id":"msg_long_%d","type":"message","role":"assistant",`+
		`"model":"m","content":[{"type":"text","text":"%s`, i, strings.Repeat("x", n))
}

const finished = `"}]},"type":"assistant"}` + "\n"

// A LIVE COUNT DROPS A LINE IT HAS NO ROOM FOR: with one record's unfinished
// line holding a third of the room and growing no more, three others whose
// unfinished lines grow are each read, a line past the room left dropped to
// its ends. The records keep no more than the room at any read, and once the
// lines end each record is read to its end and every reply counted.
//
// Mutation: read a record whatever its read may keep, and it goes red.
func TestALiveCountDropsALineItHasNoRoomFor(t *testing.T) {
	t.Parallel()
	const room = 128 << 10
	r := newSpawnedRun(t)
	r.count.spawned.heldBytes = room
	r.write(0, unfinished(0, 40<<10))
	for i := 1; i <= 3; i++ {
		r.write(i, "")
	}
	r.name(4)
	r.read()
	for i := 1; i <= 3; i++ {
		r.write(i, unfinished(i, 50<<10))
	}
	got, dropped := r.readWithin(room), 0
	for _, rec := range r.count.spawned.records[1:] {
		if rec.lines.over > 0 {
			dropped++
		}
	}
	if dropped == 0 {
		t.Fatalf("the premise: three 50 KiB lines beside a 40 KiB one in %d bytes of room: none dropped (%+v)",
			room, got)
	}
	for i := 1; i <= 3; i++ {
		r.write(i, finished)
		r.reply(i, fmt.Sprintf("msg_after_%d", i))
	}
	for range 8 {
		if got = r.readWithin(room); got.Requests == 6 {
			break
		}
	}
	for i := 1; i <= 3; i++ {
		info, err := os.Stat(r.agent(i))
		if err != nil {
			t.Fatal(err)
		}
		if taken := r.count.spawned.records[i].lines.taken; taken != info.Size() {
			t.Errorf("record %d was read to %d of its %d bytes", i, taken, info.Size())
		}
	}
	if got.Requests != 6 || got.Undecided != 0 || got.Unread != 0 {
		t.Errorf("three records' two replies each, one of them a line dropped: counted %+v, want 6 decided", got)
	}
}

// A LIVE COUNT KEEPS WITHIN ITS BUDGET AT EVERY RECORD IT FOLLOWS: with as many
// sub-agents as it follows, each writing one long line, whole or unfinished
// (grown past what was held of it, so lines are dropped), the bytes its
// records keep between reads, their tallies' among them, stay within
// spawnedHeldBytes at every read, and every record due is read or counted as
// a request it may hide. A whole line keeps nothing once read, so every one is
// read in as many reads as reading all of them takes; once every line ends,
// every reply is counted.
//
// Mutation: keep a reader's emptied buffer, charge a line's ends nothing, or
// charge a record's tally nothing, and a case goes red.
func TestALiveCountKeepsWithinItsBudgetAtEveryRecordItFollows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		line  int
		whole bool
	}{
		{name: "whole lines", line: 12 << 10, whole: true},
		{name: "unfinished lines", line: 24 << 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSpawnedRun(t)
			for i := range spawnedRecordsMost {
				r.write(i, "")
			}
			r.name(spawnedRecordsMost)
			r.readWithin(spawnedHeldBytes)
			for i := range spawnedRecordsMost {
				if body := unfinished(i, tc.line); tc.whole {
					r.write(i, body+finished)
				} else {
					r.write(i, body)
				}
			}
			var got sandbox.RequestCount
			for range spawnedRecordsMost / spawnedReadsMost {
				got = r.readWithin(spawnedHeldBytes)
			}
			if tc.whole {
				if kept := r.linesKept(); kept != 0 || got.Requests != spawnedRecordsMost || got.Unread != 0 ||
					got.Unjudgeable {
					t.Fatalf("%d whole lines read in %d reads: readers keep %d bytes, counted %+v; want none "+
						"kept, every one counted", spawnedRecordsMost, spawnedRecordsMost/spawnedReadsMost, kept, got)
				}
				return
			}
			for i := range spawnedRecordsMost {
				r.write(i, strings.Repeat("y", 4<<10))
			}
			for range spawnedRecordsMost / spawnedReadsMost {
				r.readWithin(spawnedHeldBytes)
			}
			dropped := 0
			for _, rec := range r.count.spawned.records {
				if rec.lines.over > 0 {
					dropped++
				}
			}
			if dropped == 0 {
				t.Fatalf("the premise: %d lines grown past what was held of them, none dropped", spawnedRecordsMost)
			}
			for i := range spawnedRecordsMost {
				r.write(i, finished)
			}
			for range 64 {
				if got = r.readWithin(spawnedHeldBytes); got.Requests == spawnedRecordsMost {
					break
				}
			}
			if got.Requests != spawnedRecordsMost || got.Undecided != 0 || got.Unread != 0 || got.Unjudgeable {
				t.Errorf("once %d lines end: counted %+v, want every one decided", spawnedRecordsMost, got)
			}
		})
	}
}

// A RECORD A LIVE READ LEFT UNREAD MAY HIDE A REQUEST: with more records due
// than one read reads, each one left to the next read is counted, by that read
// alone, as a request it may hide, in the run's count as the watch reads it,
// so a capped run is not judged within its cap on what was not read. One the
// listing does not name, waiting behind 300 named records that grow at every
// read, is counted so at each read it waits, and the collection, which reads
// every record, counts none so.
//
// Mutation: leave the records past a read's reads out of its count or out of
// the run's, or count them past the read that left them, and it goes red.
func TestARecordALiveReadLeftUnreadMayHideARequest(t *testing.T) {
	t.Parallel()
	r := newSpawnedRun(t)
	const named = 300
	unnamed := " " + filepath.Base(r.agent(named))
	r.box.answer = func(out string) string {
		var kept []string
		for line := range strings.SplitSeq(out, "\n") {
			if !strings.HasSuffix(line, unnamed) {
				kept = append(kept, line)
			}
		}
		return strings.Join(kept, "\n")
	}
	for i := range named + 1 {
		r.write(i, "")
	}
	r.name(named + 1)
	r.read()
	const left = named + 1 - spawnedReadsMost
	for read := range 3 {
		for i := range named + 1 {
			r.reply(i, fmt.Sprintf("msg_%d_%d", read, i))
		}
		got, reads := r.watched()
		if reads != spawnedReadsMost || got.Unread != left || !got.PastCap(got.Requests) {
			t.Fatalf("read %d of %d grown records: read %d, counted %+v; want %d read and %d that may hide one "+
				"each, past a cap of its requests", read, named+1, reads, got, spawnedReadsMost, left)
		}
	}
	got, err := r.counter.read(t.Context(), r.box, sandbox.RequestCount{}, true)
	if err != nil || got.Requests != 3*(named+1) || got.Undecided != 0 || got.Unread != 0 {
		t.Errorf("the collection, which reads every record: counted %+v (%v), want %d decided", got, err,
			3*(named+1))
	}
}

// THE RECORD HOLDING THE MOST IS READ FIRST: with more records due than a read
// reads, the record whose unfinished line holds the most is read at every
// read, wherever it stands among them, so the read its line ends in counts it
// and frees the room it held.
//
// Mutation: order the due records by when they were read alone, or cut them to
// a read's reads before ordering them, and it is left to a later read.
func TestTheRecordHoldingTheMostIsReadFirst(t *testing.T) {
	t.Parallel()
	r := newSpawnedRun(t)
	r.count.spawned.heldBytes = 1 << 20
	const others = spawnedReadsMost + 44
	for i := range others {
		r.write(i, "")
	}
	r.write(others, unfinished(others, 48<<10))
	r.name(others + 1)
	r.read()
	held := r.count.spawned.records[others]
	if len(held.lines.held) < 48<<10 {
		t.Fatalf("the premise: the last record holds %d bytes of its unfinished line", len(held.lines.held))
	}
	for i := range others {
		r.reply(i, fmt.Sprintf("msg_%d", i))
	}
	r.write(others, finished)
	if r.read(); held.most.Requests != 1 {
		t.Errorf("the line holding the most ended beside %d records grown, and its record counts %d requests "+
			"after the read: it was left to a later one", others, held.most.Requests)
	}
}

// A SMALL GROWTH IS READ BESIDE A HELD LINE: a reply beside one record's
// unfinished line is read at once, however much a whole read of its record
// could add.
//
// Mutation: leave a record unread where a whole read of it could pass the
// room left, and the reply waits.
func TestASmallGrowthIsReadBesideAHeldLine(t *testing.T) {
	t.Parallel()
	r := newSpawnedRunReading(t, 64<<10)
	r.count.spawned.heldBytes = lineEndsBytes + 4<<10
	r.write(0, unfinished(0, 1<<10))
	r.write(1, "")
	r.name(2)
	r.read()
	r.reply(1, "msg_a")
	if got, _, _ := r.read(); got.Requests != 1 || got.Undecided != 0 {
		t.Errorf("a reply beside a 1 KiB unfinished line: counted %+v, want 1 decided", got)
	}
}

// A RECORD THE LISTING NAMED GROWN IS READ BEFORE ONES IT DID NOT NAME: of 300
// names given before it of records that are not there, none waits a record
// that grew.
//
// Mutation: order due records by when they were read alone, and the record
// waits behind the names.
func TestARecordTheListingNamedGrownIsReadFirst(t *testing.T) {
	t.Parallel()
	r := newSpawnedRun(t)
	const junk = 300
	agents := make([]int, 0, junk+1)
	for i := range junk {
		agents = append(agents, 1000+i)
	}
	r.reply(0, "msg_real")
	r.nameThese(append(agents, 0))
	if got, _, _ := r.read(); got.Requests != 1 {
		t.Errorf("the grown record behind %d names of none is counted %d, want 1", junk, got.Requests)
	}
}

// holdLines has the run's first n sub-agents each write an unfinished line of
// size bytes, named and read once, so each holds it.
func (r *spawnedRun) holdLines(n, size int) {
	r.t.Helper()
	for i := range n {
		r.write(i, unfinished(i, size))
	}
	r.write(n, "")
	r.name(n + 1)
	r.read()
	for i := range n {
		if held := len(r.count.spawned.records[i].lines.held); held < size {
			r.t.Fatalf("the premise: record %d holds %d bytes of its line", i, held)
		}
	}
}

// A LIVE COUNT DROPS THE LINES OF THE RECORDS IT WILL NOT READ BEFORE IT LEAVES
// ONE FOR ROOM: with two records whose unfinished lines grow no more holding
// most of the room, a third that grows is read once their lines are dropped to
// their ends, and the read judges it; once their lines end, each is read
// again whole and counted.
//
// Mutation: drop only the record just read, and the third is left, the read
// unjudged.
func TestALiveCountDropsTheLinesOfRecordsItWillNotReadBeforeLeavingOne(t *testing.T) {
	t.Parallel()
	const room = 80 << 10
	r := newSpawnedRun(t)
	r.count.spawned.heldBytes = room
	r.holdLines(2, 30<<10)
	r.reply(2, "msg_a")
	if got := r.readWithin(room); got.Requests != 1 || got.Unread != 0 || got.Unjudgeable {
		t.Fatalf("a reply beside two stalled 30 KiB lines in %d bytes of room: counted %+v, want it read", room, got)
	}
	for i := range 2 {
		r.write(i, finished)
	}
	if got := r.readWithin(room); got.Requests != 3 || got.Undecided != 0 || got.Unread != 0 {
		t.Errorf("once the stalled lines end: counted %+v, want 3 decided", got)
	}
}

// A ROOM THE RECORDS IT WILL NOT READ KEEP LEAVES THE READ UNJUDGED: with two
// records whose unfinished lines grow no more holding more of the room than a
// third's read leaves, and less each than their ends would, nothing a read
// frees makes room for the third, so the read judges nothing and the run is
// past a cap far above its count.
//
// Mutation: count the third as one request it may hide alone, and the run is
// judged within the cap.
func TestARoomTheRecordsItWillNotReadKeepLeavesTheReadUnjudged(t *testing.T) {
	t.Parallel()
	const room = 40 << 10
	r := newSpawnedRun(t)
	r.count.spawned.heldBytes = room
	r.holdLines(2, 10<<10)
	r.reply(2, "msg_a")
	got, _ := r.watched()
	if !got.Unjudgeable || !got.PastCap(got.Requests+1000) {
		t.Errorf("a reply beside two stalled 10 KiB lines in %d bytes of room: counted %+v, want it unjudged, "+
			"past a cap 1000 above its count", room, got)
	}
}

// A RECORD THE GROUPS STARVE IS READ WITHIN THE WAIT BOUND: one the listing
// does not name, behind 300 named records that grow at every read, is read
// within spawnedWaitMost reads, every read judged.
//
// Mutation: leave the overdue to the groups' order, and it is never read.
func TestARecordTheGroupsStarveIsReadWithinTheWaitBound(t *testing.T) {
	t.Parallel()
	r := newSpawnedRun(t)
	const named = 300
	unnamed := " " + filepath.Base(r.agent(named))
	r.box.answer = func(out string) string {
		var kept []string
		for line := range strings.SplitSeq(out, "\n") {
			if !strings.HasSuffix(line, unnamed) {
				kept = append(kept, line)
			}
		}
		return strings.Join(kept, "\n")
	}
	for i := range named + 1 {
		r.write(i, "")
	}
	r.name(named + 1)
	r.read()
	r.reply(named, "msg_starved")
	starved := r.count.spawned.records[named]
	for read := range spawnedWaitMost {
		for i := range named {
			r.reply(i, fmt.Sprintf("msg_%d_%d", read, i))
		}
		if got, _, _ := r.read(); got.Unjudgeable {
			t.Fatalf("read %d: counted %+v, want it judged", read, got)
		}
		if starved.most.Requests == 1 {
			return
		}
	}
	t.Errorf("the record the listing does not name was not read in %d reads", spawnedWaitMost)
}

// A RECORD DUE PAST THE WAIT BOUND LEAVES THE READ UNJUDGED: with two records'
// dropped lines growing at every read and filling the room with their ends, a
// third that grew once is left for room at every read, judged as one it may
// hide until it has waited spawnedWaitMost reads, and then the read judges
// nothing.
//
// Mutation: count a record however long it waits as one it may hide, and the
// run is judged within a cap far above its count.
func TestARecordDuePastTheWaitBoundLeavesTheReadUnjudged(t *testing.T) {
	t.Parallel()
	const room = 60 << 10
	r := newSpawnedRun(t)
	r.count.spawned.heldBytes = room
	for i := range 2 {
		r.write(i, unfinished(i, 30<<10))
	}
	r.write(2, "")
	r.name(3)
	r.read()
	r.reply(2, "msg_a")
	for read := range spawnedWaitMost + 1 {
		for i := range 2 {
			r.write(i, "x")
		}
		got, _ := r.watched()
		if read < spawnedWaitMost && (got.Unjudgeable || got.Unread != 1) {
			t.Fatalf("read %d: counted %+v, want the third record left as one it may hide", read, got)
		}
		if read == spawnedWaitMost && (!got.Unjudgeable || !got.PastCap(got.Requests+1000)) {
			t.Errorf("read %d: counted %+v, want it unjudged, past a cap 1000 above its count", read, got)
		}
	}
}

// A RECORD WHOSE READS FAIL WAITS AS AN UNREAD ONE DOES: a growing record whose
// every read fails is judged on what could be read until it has waited
// spawnedWaitMost reads, and then the read judges nothing.
//
// Mutation: end a record's wait at a read that failed, and the run is judged
// within a cap far above its count however long its record goes unread.
func TestARecordWhoseReadsFailWaitsAsAnUnreadOneDoes(t *testing.T) {
	t.Parallel()
	r := newSpawnedRun(t)
	r.write(0, "")
	r.name(1)
	r.read()
	r.box.fail = r.agent(0)
	for read := range spawnedWaitMost + 1 {
		r.reply(0, fmt.Sprintf("msg_%d", read))
		got, err := r.counter.Read(t.Context(), r.box, sandbox.RequestCount{})
		if err == nil {
			t.Fatalf("read %d: the premise: the record's read did not fail", read)
		}
		if read < spawnedWaitMost && got.Unjudgeable {
			t.Fatalf("read %d: counted %+v, want it judged on what could be read", read, got)
		}
		if read == spawnedWaitMost && (!got.Unjudgeable || !got.PastCap(got.Requests+1000)) {
			t.Errorf("read %d: counted %+v, want it unjudged, past a cap 1000 above its count", read, got)
		}
	}
}

// A LIVE READ THAT FAILS IS JUDGED ON WHAT IT COULD READ: of two records that
// grew, the one whose read fails adds nothing it may hide, so a run at its cap
// is not ended for one read the box did not answer.
//
// Mutation: count a failed read as one that may hide a request, and the run
// is past its cap.
func TestALiveReadThatFailsIsJudgedOnWhatItCouldRead(t *testing.T) {
	t.Parallel()
	r := newSpawnedRun(t)
	r.write(0, "")
	r.write(1, "")
	r.name(2)
	r.read()
	r.reply(0, "msg_a")
	r.reply(1, "msg_b")
	r.box.fail = r.agent(1)
	got, err := r.counter.Read(t.Context(), r.box, sandbox.RequestCount{})
	if err == nil || got.Requests != 1 || got.Unread != 0 || got.Unjudgeable || got.PastCap(got.Requests) {
		t.Errorf("two grown records, one whose read failed: counted %+v (%v), want 1 and within a cap of 1",
			got, err)
	}
}

// A RECORD REFUSED FOR WHAT IT IS LEAVES THE READ UNJUDGED: a record whose
// place now holds a pipe, which no read of the box will read, makes the read
// that finds it judge nothing, past any cap.
//
// Mutation: judge such a read on what it could read, and the run is within a
// cap far above its count.
func TestARecordRefusedForWhatItIsLeavesTheReadUnjudged(t *testing.T) {
	t.Parallel()
	r := newSpawnedRun(t)
	r.reply(0, "msg_a")
	r.reply(1, "msg_b")
	r.name(2)
	r.read()
	if err := os.Remove(r.agent(1)); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(r.agent(1), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := r.counter.Read(t.Context(), r.box, sandbox.RequestCount{})
	if err == nil || !got.Unjudgeable || !got.PastCap(got.Requests+1000) {
		t.Errorf("a record's place holding a pipe: counted %+v (%v), want it unjudged, past a cap 1000 above "+
			"its count", got, err)
	}
}

// A DROPPED LINE COUNTS AS A WHOLE LINE DOES: a reply naming its id only
// past its opening, or the line a fork's transcript opens with, dropped to its
// ends for room, is read again whole at its end and counted as it would have
// been: the reply as a step, the fork's parent's reply as none of its own.
//
// Mutation: judge a dropped line by its ends, as a line past the bound, and
// the reply is left undecided, the parent's reply counted.
func TestADroppedLineCountsAsAWholeLineDoes(t *testing.T) {
	t.Parallel()
	const room = 72 << 10
	pad := strings.Repeat("x", 24<<10)
	for _, tc := range []struct {
		name, opening, rest string
		want                int
	}{
		{name: "reply", opening: `{"message":{"role":"assistant","model":"m","content":"` + pad,
			rest: `","id":"msg_late"},"type":"assistant"}` + "\n", want: 3},
		{name: "fork", opening: `{"type":"` + claudeForkRef + `","pad":"` + pad,
			rest: `"}` + "\n" + `{"message":{"id":"msg_parent","role":"assistant","model":"m"},"type":"assistant"}` + "\n" +
				`{"message":{"role":"user","content":"go"},"type":"user"}` + "\n" +
				`{"message":{"id":"msg_own","role":"assistant","model":"m"},"type":"assistant"}` + "\n", want: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newSpawnedRun(t)
			r.count.spawned.heldBytes = room
			r.write(0, tc.opening)
			r.write(1, unfinished(1, 24<<10))
			r.write(2, "")
			r.name(3)
			r.read()
			r.reply(2, "msg_a")
			r.readWithin(room)
			if r.count.spawned.records[0].lines.over == 0 {
				t.Fatalf("the premise: the first record's line dropped for room")
			}
			r.write(0, tc.rest)
			r.write(1, finished)
			if got := r.readWithin(room); got.Requests != tc.want || got.Undecided != 0 {
				t.Errorf("counted %+v, want %d decided", got, tc.want)
			}
		})
	}
}

// A DROPPED LINE IS READ AGAIN ONLY WITHIN THE ROOM: a compaction's boundary
// dropped as it grew past the room is too long to read again within it at its
// end, so its ends, which show no request, count it as one it may hide.
//
// Mutation: read a dropped line again whatever the room, and it is decided.
func TestADroppedLineIsReadAgainOnlyWithinTheRoom(t *testing.T) {
	t.Parallel()
	const room = 72 << 10
	r := newSpawnedRun(t)
	r.count.spawned.heldBytes = room
	r.write(0, `{"type":"system","subtype":"`+subtypeCompactBoundary+`","content":"`+strings.Repeat("x", 24<<10))
	r.name(1)
	r.read()
	r.write(0, strings.Repeat("x", 60<<10))
	r.readWithin(room)
	if r.count.spawned.records[0].lines.over == 0 {
		t.Fatalf("the premise: the line dropped as it grew past the room")
	}
	r.write(0, `"}`+"\n")
	if got := r.readWithin(room); got.Requests != 0 || got.Undecided != 1 {
		t.Errorf("a dropped compaction too long to read again: counted %+v, want one undecided", got)
	}
}

// THE MAIN RECORD IS KEPT WITHIN THE COUNT'S BUDGET: its unfinished line is
// charged beside the sub-agents', so a sub-agent's line past what is left is
// dropped, and dropped to its ends itself before a sub-agent's reply is left
// for room.
//
// Mutation: leave the main record's line out of the charge, or out of what is
// dropped, and it goes red.
func TestTheMainRecordIsKeptWithinTheCountsBudget(t *testing.T) {
	t.Parallel()
	const room = 64 << 10
	r := newSpawnedRun(t)
	r.count.spawned.heldBytes = room
	r.withMain(unfinished(9, 30<<10))
	r.write(0, unfinished(0, 30<<10))
	r.write(1, "")
	r.name(2)
	r.read()
	if r.count.root.lines.kept() <= lineEndsBytes {
		t.Fatalf("the premise: the main record holds %d bytes of its line", r.count.root.lines.kept())
	}
	if kept := r.keptBytes(); kept > room {
		t.Errorf("the records keep %d bytes beside the main record's line, want at most %d", kept, room)
	}
	r.reply(1, "msg_a")
	if got, _, _ := r.read(); got.Requests != 1 || got.Unread != 0 || got.Unjudgeable {
		t.Errorf("a reply beside the main record's line: counted %+v, want it read", got)
	}
	if kept := r.keptBytes(); kept > room {
		t.Errorf("the records keep %d bytes, want at most %d", kept, room)
	}
	r.write(1, unfinished(1, 30<<10))
	r.read()
	if kept := r.keptBytes(); kept > room {
		t.Errorf("a sub-agent's line grown beside the main record's held one: the records keep %d bytes, want "+
			"at most %d", kept, room)
	}
}

// withMain gives the run's count a main record whose transcript holds body.
func (r *spawnedRun) withMain(body string) string {
	r.t.Helper()
	main := filepath.Dir(r.dir) + "/main.jsonl"
	if err := os.WriteFile(main, []byte(body), 0o600); err != nil {
		r.t.Fatal(err)
	}
	r.count.root = &recordCount{harness: claudeAgentRecord{}, path: main, bound: r.count.as.bound,
		readBytes: r.count.as.readBytes}
	return main
}

// A MAIN RECORD LEFT FOR ROOM LEAVES THE READ UNJUDGED: with two sub-agents'
// unfinished lines that grow no more keeping the room a main record's read
// needs, the read that leaves the main record judges nothing, however many
// replies it holds.
//
// Mutation: count the main record left as one request it may hide alone, and
// the run is within a cap far above its count.
func TestAMainRecordLeftForRoomLeavesTheReadUnjudged(t *testing.T) {
	t.Parallel()
	const room = 40 << 10
	r := newSpawnedRun(t)
	r.count.spawned.heldBytes = room
	main := r.withMain("")
	r.holdLines(2, 10<<10)
	f, err := os.OpenFile(main, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		fmt.Fprintf(f, `{"message":{"id":"msg_main_%d","role":"assistant","model":"m"},"type":"assistant"}`+"\n", i)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	got, _ := r.watched()
	if !got.Unjudgeable || !got.PastCap(got.Requests+1000) {
		t.Errorf("five replies in a main record with no room to read it: counted %+v, want it unjudged, past a "+
			"cap 1000 above its count", got)
	}
}

// A MAIN RECORD WHOSE READS FAIL WAITS AS A SUB-AGENT'S DOES: judged on what
// could be read until it has gone spawnedWaitMost reads unread, and then the
// read judges nothing.
//
// Mutation: end the main record's wait at a read that failed, or leave it out
// of the wait bound, and the run stays judged.
func TestAMainRecordWhoseReadsFailWaitsAsASubAgentsDoes(t *testing.T) {
	t.Parallel()
	r := newSpawnedRun(t)
	r.box.fail = r.withMain("")
	r.name(0)
	for read := range spawnedWaitMost + 1 {
		got, err := r.counter.Read(t.Context(), r.box, sandbox.RequestCount{})
		if err == nil {
			t.Fatalf("read %d: the premise: the main record's read did not fail", read)
		}
		if read < spawnedWaitMost && got.Unjudgeable {
			t.Fatalf("read %d: counted %+v, want it judged on what could be read", read, got)
		}
		if read == spawnedWaitMost && !got.Unjudgeable {
			t.Errorf("read %d: counted %+v, want it unjudged", read, got)
		}
	}
}

// A RECORD NAMED DURING A READ IS CHARGED FROM THAT READ: with 512 records
// named in the read that finds another's unfinished line, what following them
// keeps leaves the line no room, so the count keeps no more than the room or
// the read judges nothing.
//
// Mutation: charge the records a read names from the next read, and the line
// is kept past the room by a read judged.
func TestARecordNamedDuringAReadIsChargedFromThatRead(t *testing.T) {
	t.Parallel()
	r := newSpawnedRun(t)
	r.write(0, "")
	r.name(1)
	r.read()
	room := r.keptBytes() + 32<<10 + 200<<10
	r.count.spawned.heldBytes = room
	r.write(0, unfinished(0, 30<<10))
	for i := 1; i <= 512; i++ {
		r.write(i, "")
	}
	r.name(513)
	got, _ := r.watched()
	if kept := r.keptBytes(); kept > room && !got.Unjudgeable {
		t.Errorf("512 records named beside a 30 KiB line: the count keeps %d bytes of %d room, counted %+v; "+
			"want it within the room or unjudged", kept, room, got)
	}
}

// THE COUNT'S OWN BOOKKEEPING IS CHARGED: with as many records as it follows,
// what it keeps to follow them (their order, waits and paths' index) is held
// within the room with their lines and tallies.
//
// Mutation: charge the bookkeeping nothing, and the count keeps more than the
// room.
func TestTheCountsOwnBookkeepingIsCharged(t *testing.T) {
	t.Parallel()
	r := newSpawnedRun(t)
	for i := range spawnedRecordsMost {
		r.write(i, "")
	}
	r.name(spawnedRecordsMost)
	r.read()
	booked := r.keptBytes()
	for _, rec := range r.count.spawned.records {
		booked -= int(heldBytes(rec))
	}
	r.count.spawned.heldBytes = r.keptBytes() + 64<<10 - booked/2
	r.write(0, unfinished(0, 60<<10))
	got, _ := r.watched()
	if kept, room := r.keptBytes(), r.count.spawned.heldBytes; kept > room && !got.Unjudgeable {
		t.Errorf("a 60 KiB line beside %d records: the count keeps %d bytes of %d room, counted %+v; want it "+
			"within the room or unjudged", spawnedRecordsMost, kept, room, got)
	}
}

// thousandReplies is a thousand replies, each with an id of its own.
func thousandReplies() string {
	var b strings.Builder
	for i := range 1000 {
		fmt.Fprintf(&b, `{"message":{"id":"msg_many_%04d","role":"assistant","model":"m"},"type":"assistant"}`+"\n", i)
	}
	return b.String()
}

// A COUNT PAST ITS ROOM BY WHAT A TALLY GREW JUDGES NOTHING: a record read
// within the room whose tally grows past it by the ids of a thousand replies
// leaves the count over the room. Another record's line is dropped to its ends
// to bring it back within the room, and with no line to drop, or the room
// still passed, the read is unjudged.
//
// Mutation: judge a read on its records alone however far past the room
// their tallies took it, and the count keeps more than the room, judged; drop
// no line past the room at a read's end, and a read the drop brings within it
// is unjudged.
func TestACountPastItsRoomByWhatATallyGrewJudgesNothing(t *testing.T) {
	t.Parallel()
	// grown is what a thousand replies add to a count of two records.
	twin := newSpawnedRun(t)
	twin.write(0, "")
	twin.write(1, "")
	twin.name(2)
	twin.read()
	was := twin.keptBytes()
	twin.write(0, thousandReplies())
	twin.read()
	grown := twin.keptBytes() - was
	const line = 60 << 10
	if grown <= line-lineEndsBytes {
		t.Fatalf("the premise: a thousand replies grow the count by %d bytes, no more than a line's drop frees",
			grown)
	}
	for _, tc := range []struct {
		name   string
		held   int
		room   func(kept int) int
		judged bool
	}{
		{name: "with no line to drop", room: func(kept int) int { return kept + lineEndsBytes + 4<<10 }},
		{name: "with another's line to drop", held: line, judged: true,
			room: func(kept int) int { return kept + grown - (line-lineEndsBytes)/2 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newSpawnedRun(t)
			r.write(0, "")
			if tc.held > 0 {
				r.write(1, unfinished(1, tc.held))
			} else {
				r.write(1, "")
			}
			r.name(2)
			r.read()
			room := tc.room(r.keptBytes())
			r.count.spawned.heldBytes = room
			r.write(0, thousandReplies())
			got, _ := r.watched()
			if got.Requests != 1000 {
				t.Fatalf("the premise: a thousand replies read, counted %+v", got)
			}
			kept := r.keptBytes()
			if tc.judged && (kept > room || got.Unjudgeable) {
				t.Errorf("a thousand ids grown past %d bytes of room beside a %d-byte line: the count keeps %d, "+
					"counted %+v; want the line dropped and the read judged within the room", room, tc.held, kept, got)
			}
			if !tc.judged && (kept <= room || !got.Unjudgeable) {
				t.Errorf("a thousand ids grown past %d bytes of room: the count keeps %d, counted %+v; want it past "+
					"the room and unjudged", room, kept, got)
			}
		})
	}
}

// A LINE PAST THE ROOM DROPS ONLY ITSELF: a record whose line grows past the
// room as it is read has that line dropped to its ends, and another's line
// that fits keeps its place.
//
// Mutation: keep a line past the room, and the read drops every line.
func TestALinePastTheRoomDropsOnlyItself(t *testing.T) {
	t.Parallel()
	// grown is what the growing record's tally takes as it reads its line.
	twin := newSpawnedRun(t)
	twin.holdLines(1, 30<<10)
	was := twin.count.spawned.records[1].measured
	twin.write(1, unfinished(1, 60<<10))
	twin.read()
	grown := twin.count.spawned.records[1].measured - was
	r := newSpawnedRun(t)
	r.holdLines(1, 30<<10)
	room := r.keptBytes() + lineEndsBytes + grown
	r.count.spawned.heldBytes = room
	r.write(1, unfinished(1, 60<<10))
	got, _ := r.watched()
	if kept := r.keptBytes(); kept > room || got.Unjudgeable {
		t.Fatalf("a 60 KiB line past %d bytes of room: the count keeps %d, counted %+v; want it within the room",
			room, kept, got)
	}
	if held := len(r.count.spawned.records[0].lines.held); held < 30<<10 {
		t.Errorf("another record's 30 KiB line that fits: kept %d bytes of it, want it whole", held)
	}
}

// A DROPPED LINE WHOSE RE-READ FAILS IS READ AGAIN: the read fails, counting
// nothing of the line and nothing it may hide, and the next read counts it
// whole.
//
// Mutation: judge the line by its ends when its re-read fails, and the read
// does not fail, counting one it may hide.
func TestADroppedLineWhoseReReadFailsIsReadAgain(t *testing.T) {
	t.Parallel()
	const room = 72 << 10
	r := newSpawnedRun(t)
	r.count.spawned.heldBytes = room
	r.write(0, `{"message":{"role":"assistant","model":"m","content":"`+strings.Repeat("x", 24<<10))
	r.write(1, unfinished(1, 24<<10))
	r.write(2, "")
	r.name(3)
	r.read()
	r.reply(2, "msg_a")
	r.readWithin(room)
	if r.count.spawned.records[0].lines.over == 0 {
		t.Fatalf("the premise: the first record's line dropped for room")
	}
	r.write(0, `","id":"msg_late"},"type":"assistant"}`+"\n")
	r.write(1, finished)
	r.box.mu.Lock()
	r.box.failOnce.path, r.box.failOnce.off = r.agent(0), 0
	r.box.mu.Unlock()
	got, err := r.counter.Read(t.Context(), r.box, sandbox.RequestCount{})
	r.box.mu.Lock()
	missed := r.box.failOnce.path != ""
	r.box.mu.Unlock()
	if missed {
		t.Fatalf("the premise: no read of the line's start was made")
	}
	if err == nil || got.Undecided != 0 || got.Unjudgeable {
		t.Fatalf("a dropped line whose re-read failed: counted %+v (%v), want the read failed, nothing undecided",
			got, err)
	}
	if got, _, _ := r.read(); got.Requests != 3 || got.Undecided != 0 || got.Unjudgeable {
		t.Errorf("the read after: counted %+v, want the reply counted whole beside the other two", got)
	}
}

// reReadFailingGrowth is what a record grows by each read: a line no tally
// counts.
const reReadFailingGrowth = `{"message":{"role":"user","content":"go"},"type":"user"}` + "\n"

// reReadFailingLine is a line just past two reads of 16 KiB.
var reReadFailingLine = `{"type":"system","subtype":"` + subtypeCompactBoundary + `","content":"` +
	strings.Repeat("x", 32<<10+64) + `"}` + "\n"

// newReReadFailingRun is a run reading 16 KiB a read whose record at path, the
// main one or a sub-agent's, holds [reReadFailingLine], every re-read of which
// fails, and whose room drops the line as the record grower, read after it, is
// read beside its first two reads' buffer, and holds it read again whole:
// measured in a twin. The caller has grower grow before each read.
func newReReadFailingRun(t *testing.T, main bool) (r *spawnedRun, path string, grower int) {
	t.Helper()
	start := func() (*spawnedRun, string, func() *recordCount, int) {
		r := newSpawnedRunReading(t, 16<<10)
		if main {
			path := r.withMain(reReadFailingLine)
			r.write(0, reReadFailingGrowth)
			r.name(1)
			return r, path, func() *recordCount { return r.count.root }, 0
		}
		r.write(0, reReadFailingLine)
		r.write(1, reReadFailingGrowth)
		r.name(2)
		return r, r.agent(0), func() *recordCount { return r.count.spawned.records[0] }, 1
	}
	twin, _, holder, grower := start()
	for range 2 {
		twin.write(grower, reReadFailingGrowth)
		twin.read()
	}
	held := holder().lines.kept()
	if held <= len(reReadFailingLine) {
		t.Fatalf("the premise: two reads of the line keep %d bytes, no more than its %d", held,
			len(reReadFailingLine))
	}
	room := twin.keptBytes() - held + lineEndsBytes + (len(reReadFailingLine)+held)/2
	r, path, _, _ = start()
	r.count.spawned.heldBytes = room
	r.box.mu.Lock()
	r.box.failRange.path, r.box.failRange.n = path, int64(len(reReadFailingLine))
	r.box.mu.Unlock()
	return r, path, grower
}

// reReadsFailed is how many re-reads of the run's line have failed.
func (r *spawnedRun) reReadsFailed() int {
	r.box.mu.Lock()
	defer r.box.mu.Unlock()
	return r.box.failRange.failed
}

// A RECORD WHOSE RE-READ FAILS ON EVERY PASS WAITS ON: a line just past two
// reads, the main record's or a sub-agent's, dropped for room as another
// record is read after it, is read again and fails every time, the reads
// between it succeeding, and the read that finds the record waiting
// spawnedWaitMost reads judges nothing.
//
// Mutation: end the record's wait on any read that did not fail, and every
// read is judged with the rest of the record never read.
func TestARecordWhoseReReadFailsOnEveryPassWaitsOn(t *testing.T) {
	t.Parallel()
	for _, main := range []bool{false, true} {
		t.Run(map[bool]string{false: "a sub-agent's record", true: "the main record"}[main], func(t *testing.T) {
			t.Parallel()
			r, _, grower := newReReadFailingRun(t, main)
			for read := range spawnedWaitMost + 3 {
				r.write(grower, reReadFailingGrowth)
				if got, _ := r.count.Read(t.Context(), r.box); got.Unjudgeable {
					if failed := r.reReadsFailed(); failed < 2 || read < spawnedWaitMost {
						t.Fatalf("the premise: unjudged at read %d, the line read again %d times; want it "+
							"read again every pass, and the read judged until the record has waited", read, failed)
					}
					return
				}
			}
			t.Errorf("a record whose re-read failed every pass: judged for %d reads, want it unjudged within %d",
				spawnedWaitMost+3, spawnedWaitMost)
		})
	}
}

// A RECORD WRITTEN ANEW ENDS THE WAIT OF A LINE IT READ AGAIN: once the
// record whose re-read failed is written anew, shorter than where it was read
// to or than where the line ended, and then grows by short lines, every read
// is judged: written anew right after the failed re-read, the record's place
// is the line's start, below which the new record never is.
//
// Mutation: keep where the re-read left the record across its writing anew,
// or judge the record written anew by its place alone, and the read that finds
// it waiting spawnedWaitMost reads judges nothing.
func TestARecordWrittenAnewEndsTheWaitOfALineItReadAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reads int
		// within is whether the record's place is past the line's start.
		within bool
	}{
		{name: "read on into the line", reads: 4, within: true},
		{name: "right after the failed re-read", reads: 3, within: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, path, grower := newReReadFailingRun(t, false)
			for range tc.reads {
				r.write(grower, reReadFailingGrowth)
				_, _ = r.count.Read(t.Context(), r.box)
			}
			if taken := r.count.spawned.records[0].lines.taken; r.reReadsFailed() != 1 || (taken > 0) != tc.within {
				t.Fatalf("the premise: after %d reads %d re-reads failed, the record read to %d; want one, and "+
					"the record past the line's start %v", tc.reads, r.reReadsFailed(), taken, tc.within)
			}
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			for read := range spawnedWaitMost + 3 {
				r.write(0, reReadFailingGrowth)
				r.write(grower, reReadFailingGrowth)
				if got, err := r.count.Read(t.Context(), r.box); err != nil || got.Unjudgeable {
					t.Fatalf("read %d of the record written anew: counted %+v (%v), want it judged", read, got, err)
				}
			}
		})
	}
}

// A ROOM THE COUNT'S BOOKKEEPING KEEPS LEAVES THE READ UNJUDGED: with the
// bookkeeping of a thousand records leaving no room for a grown record's
// ends, and nothing else held that a read frees, the read that leaves the
// record judges nothing.
//
// Mutation: leave the bookkeeping out of what no read frees, and the read is
// judged with the record left unread.
func TestARoomTheCountsBookkeepingKeepsLeavesTheReadUnjudged(t *testing.T) {
	t.Parallel()
	r := newSpawnedRun(t)
	for i := range 1024 {
		r.write(i, "")
	}
	r.name(1024)
	r.read()
	if book := r.count.spawned.booked(); book <= lineEndsBytes/2 {
		t.Fatalf("the premise: the bookkeeping of 1,024 records is %d bytes, no more than half a line's ends", book)
	}
	room := r.keptBytes() + lineEndsBytes/2
	r.count.spawned.heldBytes = room
	r.reply(0, "msg_a")
	got, _ := r.watched()
	if kept := r.keptBytes(); kept > room || got.Unread != 1 {
		t.Fatalf("the premise: the count keeps %d bytes of %d room and left %d record unread, want the grown "+
			"one left within the room", kept, room, got.Unread)
	}
	if !got.Unjudgeable {
		t.Errorf("a record left for the room the bookkeeping keeps: counted %+v, want it unjudged", got)
	}
}
