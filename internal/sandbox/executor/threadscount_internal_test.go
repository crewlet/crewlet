//go:build unix

package executor

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// threadsFixture is a file of testdata/<dir>: a measured run's records and
// stream, reduced to the lines the script and the counts read.
func threadsFixture(t *testing.T, dir, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// threadsBox is a box on this host, its work directory made.
func threadsBox(t *testing.T) (sandbox.Sandbox, Paths) {
	t.Helper()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { box.Close(t.Context()) })
	p := PathsFor(box)
	if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	return box, p
}

// half holds, of each record, the first half of its lines: an earlier run's.
func half(records map[string][]byte) map[string]int {
	held := map[string]int{}
	for path, body := range records {
		held[path] = bytes.Count(body, []byte("\n")) / 2
	}
	return held
}

const kimiThreadsSession = "session_0b5e0000-0000-4000-8000-0000000027a2"

// kimiThreadsRuns are measured Kimi Code 2.7.2 runs, the sub-agents each
// started and the requests the stand-in model was asked, the one an end cut
// off before its answer among them (cut).
var kimiThreadsRuns = []struct {
	name          string
	agents, asked int
}{{"two", 2, 14}, {"bgtwo", 2, 18}, {"cut", 1, 7}}

// kimiThreadsCounted is a measured run collected and counted live in a real
// box ([kimiCounted]).
func kimiThreadsCounted(t *testing.T, name string, agents int, earlier func(map[string][]byte) map[string]int) (*kimiEvents, sandbox.RequestCount) {
	t.Helper()
	records := map[string][]byte{kimiMain: threadsFixture(t, "kimi/2.7.2/subagents", name+".main.wire.jsonl")}
	for i := range agents {
		agent := "agent-" + strconv.Itoa(i)
		records[agent] = threadsFixture(t, "kimi/2.7.2/subagents", name+"."+agent+".wire.jsonl")
	}
	return kimiCounted(t, records, threadsFixture(t, "kimi/2.7.2/subagents", name+".stream.jsonl"), earlier)
}

// kimiCounted is a run collected and counted live in a real box, its agents'
// records by agent, its records holding earlier's lines as its driver started:
// the collection's decoder over the stream and what the script added to it, and
// the live count off the records the script named beside the stream's count.
// A continued run's stream is the whole run's, so its live count is its
// records' alone.
func kimiCounted(t *testing.T, agents map[string][]byte, stream []byte, earlier func(map[string][]byte) map[string]int) (*kimiEvents, sandbox.RequestCount) {
	t.Helper()
	box, p := threadsBox(t)
	dir := p.KimiSessions() + "/wd_workspace/" + kimiThreadsSession + "/agents/"
	records := map[string][]byte{}
	for agent, body := range agents {
		records[dir+agent+"/wire.jsonl"] = body
	}
	streamed := &kimiEvents{}
	if earlier == nil {
		if err := eachLine(bytes.NewReader(stream), streamed, maxLineBytes); err != nil {
			t.Fatal(err)
		}
	}
	head := "s=\n"
	if earlier != nil {
		held := earlier(records)
		head = "s=" + kimiThreadsSession + "\n"
		writeLines(t, records, func(path string) int { return held[path] })
	}
	runSh(t, head+kimiLinesBefore(p))
	writeLines(t, records, func(string) int { return -1 })
	if err := os.WriteFile(p.SessionReport(), []byte(kimiThreadsSession+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runSh(t, unreadRecordShell+head+kimiThreads(p)+"crthreads\n")
	live, err := NewKimi().Count(sandbox.RunHandle{}).Read(t.Context(), box,
		sandbox.RequestCount{Requests: streamed.Requests(), Main: mainRequests(streamed)})
	if err != nil {
		t.Fatalf("the live count: %v", err)
	}
	dec := &kimiEvents{}
	added := recordsAdded(t, runSh(t, head+kimiSessionOf(p)+kimiUsage(p)))
	if err := eachLine(bytes.NewReader(append(stream, added...)), dec, maxLineBytes); err != nil {
		t.Fatal(err)
	}
	return dec, live
}

// A KIMI CODE RUN IS COUNTED WITH EVERY AGENT'S REQUESTS, live and at its
// collection alike: its stream shows the main agent's turns alone, and its cap
// holds each agent apart, so a run judged on the stream went past its cap by
// every request its sub-agents made.
//
// Mutation: name no sub-agent's record, or append none of their steps, and a
// count falls to the main agent's.
func TestAKimiRunIsCountedWithItsSubAgentsRequests(t *testing.T) {
	t.Parallel()
	for _, run := range kimiThreadsRuns {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			dec, live := kimiThreadsCounted(t, run.name, run.agents, nil)
			if dec.Requests() != run.asked || live.Requests != run.asked || live.Undecided != 0 {
				t.Errorf("collection counts %d, live %+v; want the %d the model was asked", dec.Requests(), live, run.asked)
			}
			if turns := dec.Result().Turns; turns != run.asked {
				t.Errorf("the result says %d requests, want %d", turns, run.asked)
			}
			if dec.requests() >= run.asked {
				t.Fatalf("the premise: the turns alone show %d of %d", dec.requests(), run.asked)
			}
		})
	}
}

// KIMI'S DRIVER, ITS LIVE WATCH AND ITS COLLECTION COUNT ONE COUNT ([kimiRequests]): each
// agent's steps, the larger of its stream's and its record's, and every sub-agent's; never a
// compaction's request, which is spend. The driver says it cut the run as the count passes its
// cap, or at the cap as the next request would be past it, whichever it reads first, and never
// within it. A record behind its stream (a compacted run's, its last step's beginning cut off)
// counts the steps the stream shows, and nothing for its compaction. The run's Turns, the calls
// its tokens are spread over, count every agent's compactions beside.
//
// Mutation: count a compaction at any end, a sub-agent's too, leave the
// stream's steps out of the live count, the sub-agents out of the driver's, or
// a compaction, a sub-agent's too, out of the Turns, and a case goes red.
func TestKimisDriverWatchAndCollectionCountAlike(t *testing.T) {
	t.Parallel()
	behind, stream := kimiRecordBehind(t)
	for _, c := range []struct {
		name    string
		records map[string][]byte
		stream  []byte
		want    int
		turns   int
	}{
		{"sub-agents", map[string][]byte{kimiMain: threadsFixture(t, "kimi/2.7.2/subagents", "two.main.wire.jsonl"),
			"agent-0": threadsFixture(t, "kimi/2.7.2/subagents", "two.agent-0.wire.jsonl"),
			"agent-1": threadsFixture(t, "kimi/2.7.2/subagents", "two.agent-1.wire.jsonl")},
			threadsFixture(t, "kimi/2.7.2/subagents", "two.stream.jsonl"), 14, 14},
		{"a compaction, its record behind its stream", map[string][]byte{kimiMain: behind}, stream, 2, 3},
		{"sub-agents, one of them compacting", map[string][]byte{
			kimiMain: threadsFixture(t, "kimi/2.7.2/subagents", "two.main.wire.jsonl"),
			"agent-0": append(threadsFixture(t, "kimi/2.7.2/subagents", "two.agent-0.wire.jsonl"),
				[]byte(kimiSubAgentCompaction)...),
			"agent-1": threadsFixture(t, "kimi/2.7.2/subagents", "two.agent-1.wire.jsonl")},
			threadsFixture(t, "kimi/2.7.2/subagents", "two.stream.jsonl"), 14, 15},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dec, live := kimiCounted(t, c.records, c.stream, nil)
			if dec.Requests() != c.want || live.Requests != c.want {
				t.Errorf("collection counts %d, live %+v; want %d", dec.Requests(), live, c.want)
			}
			if turns := dec.Result().Turns; turns != c.turns {
				t.Errorf("the run's Turns are %d; want its %d calls, every compaction among them", turns, c.turns)
			}
			grown := map[string]string{}
			for agent, body := range c.records {
				grown[agent] = string(body)
			}
			for _, turnCap := range []int{c.want - 1, c.want} {
				probe := &kimiProbe{t: t, idle: make(chan struct{}, 64), turnCap: turnCap, idleWhenSent: true,
					events: kimiMainFrames(c.stream), grows: []map[string]string{grown}}
				cmd, stdout := kimiDriverRun(t, probe, "")
				if code := kimiDriverEnds(t, cmd); code != 0 && code != 1 {
					t.Fatalf("the driver exited %d, want the run judged:\n%s%s", code, stdout, &probe.stderr)
				}
				cuts := 0
				for _, requests := range []int{turnCap, turnCap + 1} {
					cuts += strings.Count(stdout.String(), fmt.Sprintf(`{"type":"crewlet.turn_cap","requests":%d}`, requests))
				}
				want := map[bool]int{true: 1}[turnCap < c.want]
				if cuts != want || strings.Count(stdout.String(), `"crewlet.turn_cap"`) != want {
					t.Errorf("at a cap of %d the driver said:\n%s\nwant the run of %d requests cut %d times, at its cap or one past it",
						turnCap, stdout, c.want, want)
				}
			}
		})
	}
}

// A KIMI RECORD WRITTEN ANEW IS NO SECOND RUN'S: the live count reads a record
// that shrank from its start again, and the main agent's steps it showed before
// stay its steps, never the requests beside them. Read whole, cut back to its
// first step, then grown whole again, the compacted run's record counts what the
// run made at every read, never more than its collection.
//
// Mutation: take the steps beside the count off the record's tally as it stands
// (it restarts at the shrink) while its count holds, and a read goes past it.
func TestAKimiRecordWrittenAnewCountsNoMore(t *testing.T) {
	t.Parallel()
	whole := kimiFixture(t, kimiSupported(), "compacted.wire.jsonl")
	cut := bytes.Join(bytes.SplitAfter(whole, []byte("\n"))[:20], nil)
	if bytes.Count(cut, []byte(kimiStepNeedle)) != 1 || bytes.Contains(cut, []byte(`"usageScope":"session"`)) {
		t.Fatal("the premise: the cut record holds one step and no compaction")
	}
	stream := kimiFixture(t, kimiSupported(), "compacted.stream.jsonl")
	stream = stream[:bytes.Index(stream, []byte(`{"type":"`+kimiUsageMark+`"}`))]
	dec, _ := kimiCounted(t, map[string][]byte{kimiMain: whole}, stream, nil)
	collected := dec.Requests()

	box, p := threadsBox(t)
	record := p.KimiSessions() + "/wd_workspace/" + kimiThreadsSession + "/agents/main/wire.jsonl"
	runSh(t, "s=\n"+kimiLinesBefore(p))
	if err := os.WriteFile(p.SessionReport(), []byte(kimiThreadsSession+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	streamed := &kimiEvents{}
	if err := eachLine(bytes.NewReader(stream), streamed, maxLineBytes); err != nil {
		t.Fatal(err)
	}
	counter := NewKimi().Count(sandbox.RunHandle{})
	for i, body := range [][]byte{whole, cut, whole} {
		writeLines(t, map[string][]byte{record: body}, func(string) int { return -1 })
		runSh(t, unreadRecordShell+"s=\n"+kimiThreads(p)+"crthreads\n")
		live, err := counter.Read(t.Context(), box, sandbox.RequestCount{Requests: streamed.Requests(), Main: mainRequests(streamed)})
		if err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
		if live.Requests != collected {
			t.Errorf("read %d of the record (%d bytes): live %+v, want the %d the run made and its collection counts",
				i, len(body), live, collected)
		}
	}
}

// A CONTINUED KIMI SESSION'S EARLIER REQUESTS ARE NEVER THIS RUN'S, whichever
// agent made them.
//
// Mutation: count past no lines, live or collected, and a count holds the
// earlier run's.
func TestAContinuedKimiRunCountsNoEarlierRunsRequests(t *testing.T) {
	t.Parallel()
	before := 0
	// The stream is the whole run's, so only its records are judged here.
	dec, live := kimiThreadsCounted(t, "two", 2, func(records map[string][]byte) map[string]int {
		held := half(records)
		for path, body := range records {
			for _, line := range bytes.Split(body, []byte("\n"))[:held[path]] {
				if kimiStepBegun(line) {
					before++
				}
			}
		}
		return held
	})
	if before == 0 {
		t.Fatal("the premise: the earlier lines hold no request")
	}
	if got, want := dec.made+dec.spawned, 14-before; got != want || live.Requests != want {
		t.Errorf("the records show %d at collection, live %+v; want the %d this run made", got, live, want)
	}
}

// kimiSubAgentCompaction is a compaction's usage on a sub-agent's record, as
// the main agent's is written (compacted.wire.jsonl): spend, never a step.
const kimiSubAgentCompaction = `{"type":"usage.record","agentId":"agent-0","model":"__kimi_env_model__",` +
	`"usage":{"inputOther":900,"output":3,"inputCacheRead":0,"inputCacheCreation":0},"usageScope":"session",` +
	`"time":1795325855064}` + "\n"

// A KIMI RECORD COUNTS ITS STEPS ALONE: a compaction's usage is spend, never
// a step, and a line of another kind naming a step in its text is none.
//
// Mutation: count a compaction's usage, or any line holding the words, and it
// goes red.
func TestAKimiRecordCountsItsStepsAlone(t *testing.T) {
	t.Parallel()
	c := &kimiWireCount{}
	for line := range bytes.SplitSeq(kimiFixture(t, kimiSupported(), "compacted.wire.jsonl"), []byte("\n")) {
		c.Line(line)
	}
	c.Line([]byte(`{"type":"context.append_message","agentId":"main","message":{"content":"` +
		strings.ReplaceAll(kimiStepNeedle, `"`, `\"`) + `"}}`))
	if c.requests() != 2 {
		t.Errorf("a record of two steps and a compaction counts %d, want the 2 steps", c.requests())
	}
}

// A STEP OF A TURN KIMI'S DRIVER MAY REFUSE COUNTS ONLY ONCE THE TURN IS SEEN TO GO ON: at
// its answer, its next step or its end, never as it begins, nor where its turn was
// cancelled in its request. The live watch keeps the most it ever counted, so one
// counted for a moment ended a run that had answered as past its cap. Every other
// turn's counts as it begins, whatever its prompt's text says, and a line too long to
// decode is judged by its two ends.
//
// Mutations, each red: count each as it begins; count a cancelled one; wait for a
// turn of the run's own; take a compaction's usage for the step's; look for whose a turn
// is in its text, or at one end alone.
func TestAKimiStepOfATurnThatMayBeRefusedCountsOnceItGoesOn(t *testing.T) {
	t.Parallel()
	const compacts = `{"type":"usage.record","agentId":"main","usageScope":"session","time":1}` + "\n"
	const wake = `"origin":{"kind":"task"`
	at := time.UnixMilli(1)
	hold, hand := "crewlet-hold-1", "crewlet-checkouts-1"
	second := kimiWholeStep(kimiMain, 1, 2, "end_turn")
	cut := kimiStepEnds(kimiMain, 1, 1, "interrupted") + kimiTurnEnds(kimiMain, 1, "cancelled")
	for _, c := range []struct {
		name  string
		lines []string
		// counts is the count after each of lines.
		counts []int
	}{
		{"a task's end, answered", []string{kimiTaskTurn(1, "bash-1", "completed"), kimiStepBegins(kimiMain, 1, 1), compacts,
			kimiStepEnds(kimiMain, 1, 1, "end_turn"), kimiTurnEnds(kimiMain, 1, "completed")}, []int{0, 0, 0, 1, 1}},
		{"a task's end, cancelled", []string{kimiTaskTurn(1, "bash-1", "completed"), kimiStepBegins(kimiMain, 1, 1), cut,
			kimiTurnOpens(2, "crewlet-note-1", kimiFromClient, at), kimiStepBegins(kimiMain, 2, 1)}, []int{0, 0, 0, 0, 1}},
		{"a task's end, its step's usage not recorded", []string{kimiTaskTurn(1, "bash-1", "completed"), kimiStepBegins(kimiMain, 1, 1),
			kimiStepBegins(kimiMain, 1, 2), kimiTurnEnds(kimiMain, 1, "completed")}, []int{0, 0, 1, 2}},
		{"a cron job's fire", []string{kimiTurnOpens(1, kimiCronFire, kimiFromCron, at), kimiStepBegins(kimiMain, 1, 1), second}, []int{0, 0, 2}},
		{"the engine's note", []string{kimiTurnOpens(1, hold, kimiFromClient, at), kimiStepBegins(kimiMain, 1, 1), cut}, []int{0, 0, 0}},
		{"a checkout's hand", []string{kimiTurnOpens(1, hand, kimiFromClient, at), kimiStepBegins(kimiMain, 1, 1), cut}, []int{0, 0, 0}},
		{"a person's note", []string{kimiTurnOpens(1, "crewlet-note-1", kimiFromClient, at), kimiStepBegins(kimiMain, 1, 1), cut}, []int{0, 1, 1}},
		{"a note that quotes one", []string{strings.Replace(kimiTurnOpens(1, "crewlet-note-1", kimiFromClient, at), `"input":[]`,
			`"input":[{"type":"text","text":`+strconv.Quote(wake)+`}]`, 1), kimiStepBegins(kimiMain, 1, 1)}, []int{0, 1}},
	} {
		k, got := &kimiWireCount{}, []int(nil)
		for _, lines := range c.lines {
			for line := range strings.Lines(lines) {
				k.Line([]byte(line))
			}
			got = append(got, k.requests())
		}
		if !slices.Equal(got, c.counts) {
			t.Errorf("%s: it counts %v, want %v", c.name, got, c.counts)
		}
	}
	for _, c := range []struct {
		prompt string
		counts int
	}{{kimiTaskTurn(1, "bash-1", "completed"), 0}, {kimiTurnOpens(1, "crewlet-note-1", kimiFromClient, at), 1}} {
		long := strings.Replace(c.prompt, `"input":[]`, `"input":[{"type":"text","text":"`+strings.Repeat("x", 32<<10)+`"}]`, 1)
		k := &kimiWireCount{}
		k.Skipped(LongLine{Size: int64(len(long)), Bound: 1, Head: []byte(long[:4<<10]), Tail: []byte(long[len(long)-16<<10:])})
		k.Line([]byte(kimiStepBegins(kimiMain, 1, 1)))
		if k.requests() != c.counts {
			t.Errorf("a turn on a prompt too long to decode, ending %s: it counts %d, want %d", c.prompt[strings.Index(c.prompt, `"origin"`):],
				k.requests(), c.counts)
		}
	}
}

const claudeThreadsSession = "0b5e0000-0000-4000-8000-0000000027a2"

// claudeThreadsRuns are measured Claude Code runs: a foreground sub-agent, two of
// them, a workflow's agent, a workflow of two agents run through the runner's
// own launch, and a fork, whose transcript repeats the reply that started it,
// with what the stream names and what the stand-in model answered.
var claudeThreadsRuns = []struct {
	release, name      string
	agents             int
	workflow           bool
	streamed, answered int
}{{"2.1.310", "fg", 1, false, 6, 7}, {"2.1.310", "fgtwo", 2, false, 12, 14}, {"2.1.310", "wf", 1, true, 4, 8},
	{"2.1.330", "fork", 1, false, 6, 7}, {"2.1.330", "wftwo", 2, true, 4, 15}}

// claudeThreadsCounted is a measured run counted live and by its collection in
// a real box, its sub-agents' transcripts holding earlier's lines as its harness
// started.
func claudeThreadsCounted(t *testing.T, release, name string, agents int, workflow bool, earlier func(map[string][]byte) map[string]int) (stream, live, collected sandbox.RequestCount) {
	t.Helper()
	box := claudeThreadsBox(t, release, name, agents, workflow, earlier)
	dec := ClaudeCode{}.Events()
	if err := eachLine(bytes.NewReader(threadsFixture(t, "subagents/claude-code-"+release+"/threads", name+".stream.jsonl")), dec, maxLineBytes); err != nil {
		t.Fatal(err)
	}
	stream = decoderCount(dec)
	r := NewClaudeCode()
	var err error
	if live, err = r.Count(sandbox.RunHandle{}).Read(t.Context(), box, stream); err != nil {
		t.Fatalf("the live count: %v", err)
	}
	got, err := r.collectedRecords(t.Context(), box, stream, 1)
	if err != nil || got.unread != "" || got.unheld != "" {
		t.Fatalf("the collection's count: %+v (%v)", got, err)
	}
	return stream, live, got.count
}

// claudeThreadsBox is a real box holding a measured run's sub-agents'
// transcripts, named as its script names them, holding earlier's lines as its
// harness started.
func claudeThreadsBox(t *testing.T, release, name string, agents int, workflow bool, earlier func(map[string][]byte) map[string]int) sandbox.Sandbox {
	t.Helper()
	box, p := threadsBox(t)
	dir := p.ClaudeConfigDir() + "/projects/" + claudeProjectDir + "/" + claudeThreadsSession + "/subagents"
	if workflow {
		dir += "/workflows/wf_99dfe6f5-9b9"
	}
	records := map[string][]byte{}
	for i := 1; i <= agents; i++ {
		records[fmt.Sprintf("%s/agent-a%d.jsonl", dir, i)] = threadsFixture(t, "subagents/claude-code-"+release+"/threads",
			fmt.Sprintf("%s.agent%d.jsonl", name, i))
	}
	head := "s=" + claudeThreadsSession + "\n"
	if earlier != nil {
		held := earlier(records)
		writeLines(t, records, func(path string) int { return held[path] })
	}
	runSh(t, head+claudeThreads(p))
	writeLines(t, records, func(string) int { return -1 })
	raw, err := os.ReadFile(p.ClaudeThreadLines())
	if err != nil {
		t.Fatal(err)
	}
	// THE LAUNCH'S COUNT STANDS: naming them again counts no lines anew.
	runSh(t, head+claudeThreads(p)+"cat > "+p.ClaudeThreadLines()+" <<'LINES'\n"+string(raw)+"LINES\ncrthreads\n")
	return box
}

// A CLAUDE CODE RUN IS COUNTED WITH EVERY SUB-AGENT'S REQUESTS, live and at its
// collection alike: its stream leaves out a foreground sub-agent's last reply
// and every one of a workflow's agents, which their transcripts hold.
//
// Mutation: count the stream alone, add the transcripts to the whole stream
// rather than its main agent's, or count a fork's parent's reply, and a count is
// short or over.
func TestAClaudeRunIsCountedWithItsSubAgentsRequests(t *testing.T) {
	t.Parallel()
	for _, run := range claudeThreadsRuns {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			stream, live, collected := claudeThreadsCounted(t, run.release, run.name, run.agents, run.workflow, nil)
			if stream.Requests != run.streamed {
				t.Fatalf("the premise: the stream names %d, want %d", stream.Requests, run.streamed)
			}
			if live.Requests != run.answered || collected.Requests != run.answered || live.Undecided+collected.Undecided != 0 {
				t.Errorf("live %+v, collected %+v; want the %d the model answered", live, collected, run.answered)
			}
		})
	}
}

// A CLAUDE CODE RUN WHOSE WORKFLOW'S AGENTS GO PAST ITS CAP IS PAST IT TO THE
// WATCH: --max-turns stops none of them, so the engine's watch holds the run to
// its cap on the live count, by the one predicate its tick ends a run on
// ([sandbox.RequestCount.PastCap]). The recorded run's records as the watch
// ended it at a cap of 3 (2.1.330, through the runner's own launch): its main
// agent's three requests and one of an agent's, past a cap of 3 and within 4.
//
// Mutation: count the stream alone, and the run is within its cap to the watch.
func TestAClaudeWorkflowRunPastItsCapIsPastItToTheWatch(t *testing.T) {
	t.Parallel()
	_, live, collected := claudeThreadsCounted(t, "2.1.330", "wfcut", 2, true, nil)
	if live.Requests != 4 || collected.Requests != 4 || !live.PastCap(3) || live.PastCap(4) {
		t.Errorf("live %+v, collected %+v; want 4 each, past a cap of 3 and within 4", live, collected)
	}
}

// A CLAUDE CODE WORKFLOW RUN THE WATCH ENDED AT ITS CAP IS COLLECTED AS PAST
// IT: the run measured ended at a cap of 3 is collected under that cap, its
// agents' transcripts beside its stream, as failed past its turn cap, never
// stopped there by Claude Code, its spend cut by its agents at work.
//
// Mutation: leave the agents' requests out of the collection's count, or call
// the run's spend exact, and it goes red.
func TestAClaudeWorkflowRunEndedAtItsCapIsCollectedPastIt(t *testing.T) {
	t.Parallel()
	box := claudeThreadsBox(t, "2.1.330", "wfcut", 2, true, nil)
	p := PathsFor(box)
	out := ClaudeCode{}.Output(p)
	for path, body := range map[string][]byte{
		out.Stdout:   threadsFixture(t, "subagents/claude-code-2.1.330/threads", "wfcut.stream.jsonl"),
		out.Result:   threadsFixture(t, "subagents/claude-code-2.1.330", "wfcut.result.json"),
		p.Findings(): []byte("Outcome: succeeded"),
		p.ExitCode(): []byte("0"),
	} {
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	res, err := NewClaudeCode().Collect(t.Context(), box, sandbox.RunHandle{TurnCap: 3}, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if res.Success || !res.TurnCapExceeded || res.StoppedAtCap || res.SpendGap != types.SpendCut ||
		res.SpendGapWhy != types.SpendWhySubagentCut {
		t.Errorf("success %v, past its cap %v, stopped %v, gap %q (%q); want failed past its cap, not stopped, "+
			"cut by its agents", res.Success, res.TurnCapExceeded, res.StoppedAtCap, res.SpendGap, res.SpendGapWhy)
	}
}

// A CONTINUED CLAUDE CODE SESSION'S SUB-AGENT COUNTS ITS NEW REPLIES ALONE.
//
// Mutation: count past no lines and the earlier run's replies are this run's.
func TestAContinuedClaudeRunCountsNoEarlierRunsReplies(t *testing.T) {
	t.Parallel()
	before := &claudeAgentCount{}
	_, live, collected := claudeThreadsCounted(t, "2.1.310", "wf", 1, true, func(records map[string][]byte) map[string]int {
		held := half(records)
		for path, body := range records {
			for _, line := range bytes.Split(body, []byte("\n"))[:held[path]] {
				before.Line(line)
			}
		}
		return held
	})
	if before.requests() == 0 {
		t.Fatal("the premise: the earlier lines hold no reply")
	}
	if want := 8 - before.requests(); live.Requests != want || collected.Requests != want {
		t.Errorf("live %+v, collected %+v; want the %d this run made", live, collected, want)
	}
}

// A CLAUDE CODE SUB-AGENT'S TRANSCRIPT IS COUNTED BY THE STREAM'S RULE: an id
// once however many lines repeat it, a compaction never (its summary is spend,
// not a step), nor Claude Code's own `<synthetic>` message, a reply too long to
// decode by the id its line opens with, and one whose opening names none as
// undecided.
//
// Mutation: count lines, a compaction or a synthetic one, or pass over a long
// one, and it goes red.
func TestAClaudeSubAgentsTranscriptCountsAsTheStreamDoes(t *testing.T) {
	t.Parallel()
	reply := func(id, model string) string {
		return `{"parentUuid":null,"isSidechain":true,"message":{"id":"` + id + `","type":"message","role":"assistant","model":"` +
			model + `","content":[]},"type":"assistant"}`
	}
	c := &claudeAgentCount{}
	for _, line := range []string{reply("msg_1", "m"), reply("msg_1", "m"), reply("msg_2", "m"), reply("x", claudeSynthetic),
		`{"type":"user","message":{"role":"user","content":"the \"assistant\" said compact_boundary"}}`,
		`{"isSidechain":true,"type":"system","subtype":"compact_boundary"}`} {
		c.Line([]byte(line))
	}
	if c.requests() != 2 || c.undecided() != 0 {
		t.Fatalf("two replies and a compaction count %d, %d undecided; want the replies alone", c.requests(),
			c.undecided())
	}
	for _, head := range []string{reply("msg_2", "m"), reply("msg_4", claudeSynthetic), `{"message":{"role":"user","content":"`} {
		c.Skipped(LongLine{Size: 1 << 30, Bound: 1, Head: []byte(head)})
		if c.requests() != 2 || c.undecided() != 0 {
			t.Fatalf("a long line opening %.60q counts %d, %d undecided; want no new request", head, c.requests(), c.undecided())
		}
	}
	c.Skipped(LongLine{Size: 1 << 30, Bound: 1, Head: []byte(reply("msg_3", "m"))})
	c.Skipped(LongLine{Size: 1 << 30, Bound: 1, Head: []byte(`{"message":{"type":"message","role":"assistant","content":"`)})
	if c.requests() != 3 || c.undecided() != 1 {
		t.Errorf("a long reply and one naming no id count %d, %d undecided; want 3 and 1", c.requests(), c.undecided())
	}
}

// A SUB-AGENT'S RECORD IS COUNTED ONLY WHERE ITS HARNESS KEEPS ONE: the run can
// write the names too, so a path outside the session, one that climbs, the main
// agent's own, and a file of another name are refused.
//
// Mutation: hold a name to a prefix alone and a climbing path is read.
func TestASubAgentsRecordIsHeldToItsPlace(t *testing.T) {
	t.Parallel()
	p := Paths{Home: "/box/projects/home"}
	session := p.KimiSessions() + "/wd/session_1/agents/"
	for path, want := range map[string]bool{
		session + "agent-0/wire.jsonl":                                    true,
		session + "main/wire.jsonl":                                       false,
		session + "../agents/wire.jsonl":                                  false,
		session + "agent-0/other.jsonl":                                   false,
		session + "agent-0/x/wire.jsonl":                                  false,
		p.KimiSessions() + "/wd/session_2/agents/agent-0/wire.jsonl":      false,
		"/elsewhere" + session + "agent-0/wire.jsonl":                     false,
		p.KimiSessions() + "/wd/session_1/agents-x/agent-0/../wire.jsonl": false,
	} {
		if got := kimiAgentPlace(p, session+"main/wire.jsonl", path); got != want {
			t.Errorf("kimi holds %s: %v, want %v", path, got, want)
		}
	}
	projects := p.ClaudeConfigDir() + "/projects/crewlet/"
	for path, want := range map[string]bool{
		projects + "s1/subagents/agent-a1.jsonl":                true,
		projects + "s1/subagents/workflows/wf_1/agent-a1.jsonl": true,
		projects + "s1/subagents/other/wf_1/agent-a1.jsonl":     false,
		projects + "s1/subagents/workflows/../agent-a1.jsonl":   false,
		projects + "s1/subagents/journal.jsonl":                 false,
		projects + "s1.jsonl":                                   false,
		projects + "s1/tool-results/agent-a1.jsonl":             false,
		"/box/projects/crewlet/s1/subagents/agent-a1.jsonl":     false,
	} {
		if got := claudeAgentPlace(p, "", path); got != want {
			t.Errorf("claude holds %s: %v, want %v", path, got, want)
		}
	}
}

// A CLAUDE CODE SUB-AGENT STARTED AS THE RUN ENDS IS STILL COLLECTED: the
// script names the transcripts once more when its harness is gone, so one the
// watcher's second had not reached is counted.
//
// Mutation: leave the naming to the watcher and the transcript is not named.
func TestTheClaudeScriptNamesATranscriptWrittenAsItsHarnessExits(t *testing.T) {
	t.Parallel()
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	_, p := threadsBox(t)
	transcript := p.ClaudeConfigDir() + "/projects/" + claudeProjectDir + "/" + claudeThreadsSession + "/subagents/agent-a1.jsonl"
	bin := t.TempDir()
	// THE WATCHER'S SLEEP IS HELD until the script ends it, so only the last
	// naming can have named the transcript.
	for name, body := range map[string]string{
		"claude": `if [ "$1" = --version ]; then echo "2.1.330 (Claude Code)"; exit 0; fi
n=0; while [ ! -e ` + p.ClaudeAgentRecords() + ` ]; do [ "$n" -lt 600 ] || exit 9; /bin/sleep 0.1; n=$((n+1)); done
mkdir -p ` + filepath.Dir(transcript) + `; echo '{"type":"assistant","message":{"id":"msg_1"}}' > ` + transcript,
		"sleep": `[ "$1" = ` + spawnedRecordsPoll + ` ] && exec /bin/sleep 5; exec /bin/sleep "$@"`,
	} {
		writeHostProgram(t, filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700)
	}
	// From a file, as a box runs it: one argument holds 128 KiB at most, less
	// than Claude Code's script under a case's long paths.
	script := filepath.Join(bin, "script.sh")
	if err := os.WriteFile(script, []byte(claudeScript(sandbox.RunRequest{Brief: "x"}, Session{ID: claudeThreadsSession}, p, "",
		sandbox.JobStopGrace)), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(sh, script) //nolint:gosec // the script under test
	cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + p.Home}
	cmd.Stdin = strings.NewReader("x")
	out, err := os.Create(filepath.Join(bin, "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil {
		said, _ := os.ReadFile(out.Name())
		t.Fatalf("the script: %v\n%s", err, said)
	}
	named, err := os.ReadFile(p.ClaudeAgentRecords())
	if err != nil || string(named) != "0 "+transcript+"\n" {
		t.Errorf("the script named %q (%v), want the transcript its harness wrote last", named, err)
	}
}

// A RECORD THE SCRIPT COULD NOT NAME YET IS ASKED FOR AGAIN, never counted from
// no lines before: a count takes a record's lines once, as it first follows it.
// So of a continued session, whose record holds 3 requests of an earlier run and
// 2 of this one, nothing is counted while the first naming fails, then 2; and a
// naming that fails later leaves the count as it stood until the next.
//
// Mutation: name a record with no lines before it where those could not be read,
// and the first reading counts 5, as does every later one.
func TestARecordWhoseFirstNamingFailedIsCountedFromTheLinesItHeld(t *testing.T) {
	t.Parallel()
	muse := func(p Paths) string { return museSubagentDir(p) }
	for name, c := range map[string]struct {
		runner         *Runner
		at             func(p Paths, agent string) string
		request        func(i int) string
		launch, define func(p Paths) string
		naming         func(p Paths) string
	}{
		ClaudeCodeName: {NewClaudeCode(), func(p Paths, agent string) string {
			return p.ClaudeConfigDir() + "/projects/" + claudeProjectDir + "/" + claudeThreadsSession + "/subagents/" + agent + ".jsonl"
		}, func(i int) string {
			return fmt.Sprintf(`{"type":"assistant","message":{"id":"msg_%d"}}`, i)
		}, func(p Paths) string {
			return "s=" + claudeThreadsSession + "\n" + claudeThreads(p) + "cp " + p.ClaudeThreadLines() + " " + p.ClaudeThreadLines() + ".launch\n"
		}, func(p Paths) string {
			// THE LAUNCH'S COUNT STANDS: its definition counts the lines anew.
			return "s=" + claudeThreadsSession + "\n" + claudeThreads(p) + "cp " + p.ClaudeThreadLines() + ".launch " + p.ClaudeThreadLines() + "\n"
		}, func(Paths) string { return "crthreads" }},
		KimiName: {NewKimi(), func(p Paths, agent string) string {
			return p.KimiSessions() + "/wd_workspace/" + kimiThreadsSession + "/agents/" + agent + "/wire.jsonl"
		}, func(i int) string {
			return fmt.Sprintf(`%s,"agentId":"a",%s,"id":"%d"}}`, kimiLoopPrefix, kimiStepNeedle, i)
		}, func(p Paths) string { return "s=" + kimiThreadsSession + "\n" + kimiLinesBefore(p) }, func(p Paths) string {
			return "s=" + kimiThreadsSession + "\n" + unreadRecordShell + kimiThreads(p)
		}, func(Paths) string { return "crthreads" }},
		MuseName: {NewMuse(), func(p Paths, agent string) string { return muse(p) + "/subagent/" + agent + "/session.jsonl" }, museTrace,
			func(p Paths) string {
				before, _ := museChildUsage(p)
				return "s=" + museSubagentSession + " k=yes\n" + before + "printf '%s\\n0\\n' " + shellword.Quote(muse(p)+"/session.jsonl") + " > " + p.CountRecord() + "\n"
			}, func(p Paths) string { return unreadRecordShell + museChildrenNamed(p) },
			func(p Paths) string { return "musechildren " + shellword.Quote(muse(p)) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box, p := threadsBox(t)
			holds := func(agent string, requests int) {
				body := ""
				for i := range requests {
					body += c.request(i) + "\n"
				}
				putAt(t, c.at(p, agent), body)
			}
			// The main agents', which this run asked nothing of.
			switch name {
			case KimiName:
				holds(kimiMain, 1)
			case MuseName:
				putAt(t, muse(p)+"/session.jsonl", "{}\n")
			}
			holds("agent-a1", 3)
			runSh(t, c.launch(p))
			holds("agent-a1", 5)
			counter := c.runner.Count(sandbox.RunHandle{})
			for i, naming := range []struct {
				fails bool
				late  bool
				want  int
			}{{true, false, 0}, {false, false, 2}, {true, true, 2}, {false, true, 3}} {
				if naming.late {
					holds("agent-a2", 1)
				}
				stands := ""
				if naming.fails {
					// The lines before unread, the agents listed all the same.
					stands = `sed() { [ "$1" != -n ] || return 1; command sed "$@"; }` + "\n"
				}
				runSh(t, c.define(p)+stands+"if "+c.naming(p)+"; then :; fi\n")
				live, err := counter.Read(t.Context(), box, sandbox.RequestCount{})
				if err != nil || live.Requests != naming.want {
					t.Errorf("naming %d (failing: %v): the count reads %+v (%v), want the %d this run made and named",
						i+1, naming.fails, live, err, naming.want)
				}
			}
		})
	}
}

// WHERE A LAUNCH COULD NOT WRITE HOW MANY LINES A RECORD HELD, as on a full disk,
// NO RECORD IS NAMED, for a wrong count would charge an earlier run's requests as
// this one's for good; and the run's usage says a record went unread.
//
// Mutation: go on past a count not written, and the names stand, unsaid.
func TestLinesALaunchCouldNotWriteNameNoRecord(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		session      string
		at           func(p Paths, agent string) string
		before       func(p Paths) string
		after        func(p Paths) string
		lines, names func(p Paths) string
	}{
		ClaudeCodeName: {claudeThreadsSession, func(p Paths, agent string) string {
			return p.ClaudeConfigDir() + "/projects/" + claudeProjectDir + "/" + claudeThreadsSession + "/subagents/" + agent + ".jsonl"
		}, claudeThreads, func(Paths) string { return "crthreads || crunread\n" }, Paths.ClaudeThreadLines, Paths.ClaudeAgentRecords},
		KimiName: {kimiThreadsSession, func(p Paths, agent string) string {
			return p.KimiSessions() + "/wd_workspace/" + kimiThreadsSession + "/agents/" + agent + "/wire.jsonl"
		}, func(p Paths) string { return kimiLinesBefore(p) + kimiThreads(p) }, func(p Paths) string {
			return "crthreads || :\n" + kimiUsage(p)
		}, Paths.KimiLinesBefore, Paths.KimiAgentRecords},
	} {
		for how, full := range map[string]bool{"written": false, "not written": true} {
			t.Run(name+"/"+how, func(t *testing.T) {
				t.Parallel()
				_, p := threadsBox(t)
				putAt(t, p.SessionReport(), c.session+"\n")
				for _, agent := range []string{"agent-a1", "agent-a2", "agent-a3"} {
					putAt(t, c.at(p, agent), "{}\n{}\n{}\n")
				}
				script := "s=" + c.session + "\n"
				if full {
					script += `printf() { case "$1 $3" in '%s %s\n '*agent-a2*) return 1;; esac; command printf "$@"; }` + "\n"
				}
				said := string(runSh(t, script+c.before(p)+"unset -f printf\n"+c.after(p)))
				_, linesErr := os.Lstat(c.lines(p))
				_, namesErr := os.Lstat(c.names(p))
				if os.IsNotExist(linesErr) != full || os.IsNotExist(namesErr) != full || strings.Contains(said, unreadRecordMark) != full {
					t.Errorf("the lines read %q, the names %q and the usage %q; want no file and a record unread: %v",
						readAt(c.lines(p)), readAt(c.names(p)), said, full)
				}
			})
		}
	}
}
