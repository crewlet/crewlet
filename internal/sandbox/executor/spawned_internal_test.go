package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// readsBox is a box that counts the reads of a file's range, each a record's
// read, and the commands, each a listing; a command runs after before, and
// answers what answer makes of its answer, where set.
type readsBox struct {
	sandbox.Sandbox
	reads, commands atomic.Int64
	before          string
	answer          func(string) string
}

func (b *readsBox) OpenRange(ctx context.Context, path string, off, n int64) (io.ReadCloser, int64, error) {
	b.reads.Add(1)
	return b.Sandbox.OpenRange(ctx, path, off, n)
}

func (b *readsBox) Exec(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
	b.commands.Add(1)
	res, err := b.Sandbox.Exec(ctx, b.before+cmd, opts)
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
	return &spawnedRun{t: t, box: &readsBox{Sandbox: box}, dir: dir, counter: counter, count: counter.children}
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
	r.box.reads.Store(0)
	r.box.commands.Store(0)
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

// A LIVE COUNT HOLDS BOUNDED UNFINISHED LINES: its records' unfinished last
// lines, but the longest one's, which reads on to its end, stay within its
// bound together, a record that would pass it dropping its line, and every
// line is counted once it ends.
//
// Mutation: hold every record's line whatever the room, and it goes red.
func TestALiveCountHoldsBoundedUnfinishedLines(t *testing.T) {
	t.Parallel()
	const readBytes, bound = 1 << 10, 4 << 10
	r := newSpawnedRunReading(t, readBytes)
	r.count.spawned.heldBytes = bound
	head := func(i int) string {
		return fmt.Sprintf(`{"isSidechain":true,"message":{"id":"msg_%d","type":"message","role":"assistant",`+
			`"model":"m","content":[{"type":"text","text":"%s`, i, strings.Repeat("x", 3<<10))
	}
	for i := range 4 {
		r.write(i, head(i))
	}
	r.name(4)
	held := r.heldButTheLongest
	for range 8 {
		r.read()
		if got := held(); got > bound {
			t.Fatalf("the records but the longest hold %d bytes of unfinished lines, want at most %d", got, bound)
		}
	}
	for i := range 4 {
		r.write(i, `"}]},"type":"assistant"}`+"\n")
	}
	var got sandbox.RequestCount
	for range 32 {
		if got, _, _ = r.read(); got.Requests == 4 {
			break
		}
		if n := held(); n > bound {
			t.Fatalf("the records but the longest hold %d bytes of unfinished lines, want at most %d", n, bound)
		}
	}
	if got.Requests != 4 {
		t.Errorf("once their lines end, 4 agents are counted %d", got.Requests)
	}
}

// heldButTheLongest is the bytes of unfinished lines the count's records hold,
// but the longest one's.
func (r *spawnedRun) heldButTheLongest() int {
	n, longest := 0, 0
	for _, rec := range r.count.spawned.records {
		n += len(rec.lines.held)
		longest = max(longest, len(rec.lines.held))
	}
	return n - longest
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

// A LIVE COUNT READS EVERY RECORD HOWEVER LITTLE ROOM IS LEFT: with one
// record's unfinished line holding past the count's bound and growing no more,
// three others whose unfinished lines grow are read all the same at every read,
// each line past the room left judged as a line too long is, by its opening;
// the records but the longest hold no more than the bound at any read, and
// once the lines end each record is read to its end and every reply counted.
//
// Mutation: read a record only where its line fits, or hold its line whatever
// the room, and it goes red.
func TestALiveCountReadsEveryRecordHoweverLittleRoomIsLeft(t *testing.T) {
	t.Parallel()
	const bound = 4 << 10
	r := newSpawnedRunReading(t, 1<<10)
	r.count.spawned.heldBytes = bound
	r.write(0, unfinished(0, 6<<10))
	for i := 1; i <= 3; i++ {
		r.write(i, "")
	}
	r.name(4)
	for range 8 {
		r.read()
	}
	for i := 1; i <= 3; i++ {
		r.write(i, unfinished(i, 2<<10))
	}
	for range 4 {
		r.read()
		if n := r.heldButTheLongest(); n > bound {
			t.Fatalf("the records but the longest hold %d bytes of unfinished lines, want at most %d", n, bound)
		}
	}
	for i := 1; i <= 3; i++ {
		r.write(i, finished)
		r.reply(i, fmt.Sprintf("msg_after_%d", i))
	}
	got, _, _ := r.read()
	for i := 1; i <= 3; i++ {
		info, err := os.Stat(r.agent(i))
		if err != nil {
			t.Fatal(err)
		}
		if taken := r.count.spawned.records[i].lines.taken; taken != info.Size() {
			t.Errorf("record %d was read to %d of its %d bytes", i, taken, info.Size())
		}
	}
	if got.Requests != 6 || got.Undecided != 0 {
		t.Errorf("three records' two replies each, one of them a line past the room left: counted %+v, "+
			"want 6 decided", got)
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
	r := newSpawnedRunReading(t, 1<<10)
	r.count.spawned.heldBytes = 4 << 10
	const others = spawnedReadsMost + 44
	for i := range others {
		r.write(i, "")
	}
	r.write(others, unfinished(others, 6<<10))
	r.name(others + 1)
	for range 8 {
		r.read()
	}
	held := r.count.spawned.records[others]
	if len(held.lines.held) < 6<<10 {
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
	r := newSpawnedRunReading(t, 4<<10)
	r.count.spawned.heldBytes = 4 << 10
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
