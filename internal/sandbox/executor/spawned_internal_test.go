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
// read, and the commands, each a listing.
type readsBox struct {
	sandbox.Sandbox
	reads, commands atomic.Int64
}

func (b *readsBox) OpenRange(ctx context.Context, path string, off, n int64) (io.ReadCloser, int64, error) {
	b.reads.Add(1)
	return b.Sandbox.OpenRange(ctx, path, off, n)
}

func (b *readsBox) Exec(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
	b.commands.Add(1)
	return b.Sandbox.Exec(ctx, cmd, opts)
}

// spawnedRun is a real box whose run's sub-agents' transcripts a Claude Code
// count follows, and the count.
type spawnedRun struct {
	t     *testing.T
	box   *readsBox
	dir   string
	count *threadRecordsCount
}

func newSpawnedRun(t *testing.T) *spawnedRun {
	t.Helper()
	box, p := threadsBox(t)
	dir := p.ClaudeConfigDir() + "/projects/" + claudeProjectDir + "/" + claudeThreadsSession + "/subagents"
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return &spawnedRun{t: t, box: &readsBox{Sandbox: box}, dir: dir,
		count: NewClaudeCode().childCounter(ClaudeCode{}, 1<<20).children}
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
// next read.
//
// Mutation: read every record each read, or every one that grew, and a case
// goes red.
func TestALiveReadReadsOnlyTheRecordsThatGrew(t *testing.T) {
	t.Parallel()
	r := newSpawnedRun(t)
	for i := range 300 {
		r.reply(i, fmt.Sprintf("msg_%d", i))
	}
	r.name(300)
	if got, reads, _ := r.read(); got.Requests != spawnedReadsMost || reads != spawnedReadsMost {
		t.Errorf("300 grown: counted %d off %d records read, want %d off as many", got.Requests, reads,
			spawnedReadsMost)
	}
	if got, reads, _ := r.read(); got.Requests != 300 || reads != 300-spawnedReadsMost {
		t.Errorf("the next read counts %d off %d records read, want 300 off the %d left", got.Requests, reads,
			300-spawnedReadsMost)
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
